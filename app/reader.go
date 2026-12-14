package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"courrier/app/locales"
	courrier "courrier/mail"
	"courrier/store"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"
)

// The web view's guard: no script-src means no script runs, images come
// only from the message unless the user allows remote ones, and forms go
// nowhere.
const (
	csp       = "default-src 'none'; img-src data: cid:; style-src 'unsafe-inline'; font-src data:; form-action 'none'; base-uri 'none'"
	cspRemote = "default-src 'none'; img-src data: cid: https: http:; style-src 'unsafe-inline'; font-src data:; form-action 'none'; base-uri 'none'"
)

// sandbox puts the CSP at the very top of a message's HTML, where the
// parser takes it into the head before anything in the message. The
// doctype goes first: without it the page renders in quirks mode, where
// tables don't inherit the text color.
func sandbox(html string, remote bool) string {
	p := csp
	if remote {
		p = cspRemote
	}

	return `<!doctype html><meta http-equiv="Content-Security-Policy" content="` + p + `"><meta charset="utf-8">` + html
}

// remoteRef matches an address a page loads: absolute or
// protocol-relative, in a src, srcset, background or poster attribute or
// a CSS url().
var remoteRef = regexp.MustCompile(`(?i)(?:\b(?:src|srcset|background|poster)\s*=\s*["']?|url\(\s*["']?)\s*(?:https?:)?//`)

// hasRemote guesses whether HTML loads anything from the network. What it
// misses gets no banner offering images, and the CSP still blocks it.
func hasRemote(html string) bool { return remoteRef.MatchString(html) }

// guardNavigation keeps the message's page in place: links open in the
// browser, everything else is dropped.
func (a *app) guardNavigation(e *mygo.NavigateEvent) {
	if strings.HasPrefix(e.URL, "about:") { // the page LoadHTML shows
		return
	}

	e.PreventDefault()
	a.followLink(e.URL, e.UserInitiated)
}

// guardWindowOpen takes the target="_blank" links, which guardNavigation
// doesn't see, the same way; no window opens.
func (a *app) guardWindowOpen(r mygo.WindowOpenRequest) *mygo.WindowOptions {
	a.followLink(r.URL, r.UserInitiated)
	return nil
}

// followLink acts on a link of the message's page, if the user clicked it.
func (a *app) followLink(raw string, clicked bool) {
	u, err := url.Parse(raw)
	if err != nil || !clicked {
		return
	}

	switch {
	case u.Scheme == "courrier":
		a.update(func() { a.pageLink(u) })

	case u.Scheme == "mailto": // written here, not in another mail app
		a.update(func() { a.openMailto(raw) })

	case a.openURL != nil && (u.Scheme == "http" || u.Scheme == "https"):
		a.update(func() { a.openLink(raw, u.Hostname()) })
	}
}

// imagesTrusted tells whether m's sender was allowed remote images. After
// a failed sender check, anyone could have written that address.
func (a *app) imagesTrusted(m store.Message, b courrier.Body) bool {
	k := imagesPref(m.FromAddr)
	return k != "" && !b.Auth.Failed() && a.st.Pref(k) == "1"
}

// imagesPref is the preference that lets mail from addr load remote
// images; "" for no address, which anyone could send as.
func imagesPref(addr string) string {
	if addr = strings.ToLower(strings.TrimSpace(addr)); addr == "" {
		return ""
	}

	return "images:" + addr
}

func (a *app) messageView(c *ui.Context, narrow bool) {
	t := c.Theme()
	r := a.cur
	if r == nil && a.chosen.Len() > 1 {
		a.manyChosen(c)
		return
	}

	if r == nil {
		ui.Column(c).Fill().Center().Children(func() {
			ui.Text(c, locales.ReaderNoneSelected()).TextColor(t.TextMuted)
		})
		return
	}

	m := r.m
	html := false
	for _, b := range r.bodies {
		html = html || b.HTML != ""
	}

	ui.Column(c).Fill().Children(func() {
		// Keyed by the message, so each one opened enters anew.
		ui.Column(c.Key(m.ID)).Gap(6).Padding(18, 24, 10, 24).Transition(openFade).Children(func() {
			ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
				if narrow && ui.Button(c, "").Label(locales.ReaderBack()).Padding(4).Children(func() { ui.Icon(c, backIcon).FontSize(16) }).Clicked() {
					a.cur, a.msgRow = nil, -1
					a.chosen.Clear()
				}

				ui.Spacer(c)

				if m.Special == "drafts" {
					if ui.Button(c, locales.ReaderEditDraft()).Clicked() {
						a.editDraft(m)
					}
					return
				}

				if iconButton(c, replyIcon, locales.ActionReply(), locales.ReaderReplyTip()).Disabled(!canReply(m, r.body, false, r.mine)).Clicked() {
					a.respond("reply")
				}

				if iconButton(c, replyAllIcon, locales.ActionReplyAll(), locales.ReaderReplyAllTip()).Disabled(!canReply(m, r.body, true, r.mine)).Clicked() {
					a.respond("all")
				}

				if iconButton(c, forwardIcon, locales.ActionForward(), locales.ReaderForwardTip()).Clicked() {
					a.respond("forward")
				}

				ui.Divider(c).Vertical().Height(18).Margin(0, 6)
				a.actionButtons(c)

				if a.blockable(m) {
					block := a.blockLabel(m)
					if iconButton(c, a.blockIcon(m), block, block).Clicked() {
						a.toggleBlock(m)
					}
				}
			})

			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, subject(r.thread[0].Subject)).FontSize(18).Bold().LetterSpacing(-0.3).Wrap().Selectable().Shrink(1)

				if n := len(r.thread); n > 1 {
					ui.Text(c, strconv.Itoa(n)).FontSize(11).TextColor(t.TextMuted).Padding(1, 6).Radius(4).Background(a.pal.sidebar).Label(locales.ReaderThreadCount(n))
				}
			})

			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if html {
					segmented(c, &r.view, locales.SettingsOpenAsText(), locales.SettingsOpenAsHTML())
				}

				label := locales.ReaderShowHeaders()
				if a.allHeaders {
					label = locales.ReaderHideHeaders()
				}

				if ui.Button(c, label).Tooltip(locales.ReaderHeadersTip(author(m), longDate(m.Date))).Clicked() {
					a.allHeaders = !a.allHeaders
					if a.allHeaders {
						a.loadFields(r)
					}
				}
			})

			if a.allHeaders {
				a.headerFields(c, r)
			}
		})

		if r.err != "" {
			ui.Column(c).Padding(0, 24, 10, 24).Children(func() { notice(c, r.err, t.Danger) })
		}

		ui.Divider(c)

		// One slot for banners that come and go, so the reply below keeps its state.
		ui.Column(c).Children(func() {
			a.unsubscribeBanner(c, r)
			a.muteBanner(c, r)
		})
		a.reminderNote(c, r)

		if cm := a.reply; cm != nil && a.replyTo == r.thread[0].ID {
			ui.SplitVerticalPercent(c, &a.replyPct, func() {
				ui.Column(c).Fill().Children(func() { a.messageBody(c, r) })
			}, func() {
				ui.Column(c).Fill().Padding(0, 0, 24, 0).Background(a.pal.card).Children(func() { cm.form(c, true) })
			}).Grow(1)

			return
		}

		a.messageBody(c, r)

		if m.Special != "drafts" && a.web == nil { // the web view's page has its own
			a.replyBar(c)
		}
	})
}

// replyBar offers to answer the message shown, under it.
func (a *app) replyBar(c *ui.Context) {
	t, r := c.Theme(), a.cur
	ui.Divider(c)
	ui.Row(c).Gap(8).Wrap().Padding(12, 24).Children(func() {
		for _, b := range []struct {
			icon        *ui.SVG
			label, kind string
		}{{replyIcon, locales.ActionReply(), "reply"}, {replyAllIcon, locales.ActionReplyAll(), "all"}, {forwardIcon, locales.ActionForward(), "forward"}} {
			if b.kind != "forward" && !canReply(r.m, r.body, b.kind == "all", r.mine) {
				continue
			}

			btn := ui.Button(c.Key(b.kind), "").Label(b.label).Padding(7, 16).Radius(18).Border(1, t.Border).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, b.icon).FontSize(14).TextColor(t.TextMuted)
					ui.Text(c, b.label).FontWeight(500)
				})
			})
			if btn.Clicked() {
				a.respond(b.kind)
			}
		}
	})
}

// messageBody is the conversation of r: in the web view, else as cards.
func (a *app) messageBody(c *ui.Context, r *reader) {
	t := c.Theme()
	switch {
	case r.pending > 0 && a.web != nil:
		ui.Column(c).Grow(1).Center().Children(func() { ui.Spinner(c).Label(locales.ReaderLoadingConversation()) })

	case a.web != nil:
		a.trustNotes(c, r)

		if !r.remote && r.view == 1 {
			var blocked []store.Message
			for _, x := range r.thread {
				if b := r.bodies[x.ID]; hasRemote(b.HTML) && !a.imagesTrusted(x, b) {
					blocked = append(blocked, x)
				}
			}

			if len(blocked) > 0 {
				ui.Row(c).Gap(10).AlignItems(ui.Center).Padding(8, 24).Background(t.Warning.Alpha(0.12)).Children(func() {
					ui.Text(c, locales.ReaderImagesBlocked()).TextColor(t.Text).Grow(1)

					if ui.Button(c, locales.ReaderLoadImages()).Clicked() {
						r.remote = true

						for _, x := range blocked {
							if k := imagesPref(x.FromAddr); k != "" && !r.bodies[x.ID].Auth.Failed() {
								a.st.SetPref(k, "1")
							}
						}
					}
				})
			}
		}

		theme := pageTheme(t, a.pal, a.set.DarkMail)
		if key := r.pageKey(theme); key != a.webShown {
			a.webShown = key
			a.web.SetBackgroundColor(fmt.Sprintf("#%02x%02x%02x", t.Background.R, t.Background.G, t.Background.B)) // no white flash as it loads
			a.web.Page().LoadHTML(sandbox(r.conversationPage(theme), r.remote), "")
		}

		if z := a.zoom(); z != a.webZoom {
			a.webZoom = z
			a.web.Page().SetZoomFactor(z)
		}

		ui.WebView(c, a.web).Grow(1)

	default:
		a.conversationCards(c, r)
	}
}

// loadFields reads all of a message's header fields: from the stored
// copy for POP3, else from the server.
func (a *app) loadFields(r *reader) {
	if r.fields != nil || r.fieldsBusy {
		return
	}

	r.fieldsErr = ""
	set := func(raw []byte, err error) {
		if err == nil {
			r.fields, err = courrier.Fields(raw)
		}

		if err != nil {
			r.fieldsErr = locales.ReaderHeadersFailed(err.Error())
		}
	}
	if raw, err := a.st.Raw(r.m.ID); err == nil {
		set(raw, nil)
		return
	}

	s := a.syncer(r.m.AccountID)
	if s == nil {
		r.fieldsErr = locales.ReaderHeadersOffline()
		return
	}

	r.fieldsBusy = true
	id := r.m.ID
	s.Header(r.m.Path, r.m.UID, func(raw []byte, err error) {
		a.update(func() {
			r.fieldsBusy = false
			if r.m.ID == id {
				set(raw, err)
			} else if a.allHeaders && a.cur == r { // another message shown meanwhile
				a.loadFields(r)
			}
		})
	})
}

func (a *app) headerFields(c *ui.Context, r *reader) {
	t := c.Theme()
	switch {
	case r.fieldsBusy:
		ui.Spinner(c).Label(locales.ReaderLoadingHeaders()).AlignSelf(ui.Start)
	case r.fieldsErr != "":
		notice(c, r.fieldsErr, t.Danger)

	default:
		ui.Scroll(c).MaxHeight(220).Radius(8).Background(a.pal.sidebar).Children(func() {
			ui.Column(c).Gap(3).Padding(10, 12).Selectable().Children(func() {
				for i, f := range r.fields {
					ui.Row(c.Key(i)).Gap(8).Children(func() {
						ui.Text(c, f.Key+":").FontSize(12).TextColor(t.TextMuted).Shrink(0)
						ui.Text(c, f.Value).FontSize(12).Wrap().Grow(1)
					})
				}
			})
		})
	}
}

// humanSize is a size in bytes as the language shown writes it: "1.5 MB",
// "1,5 Mo" in French.
func humanSize(n int64) string {
	one := i18n.NumberOptions{MinFractionDigits: 1, MaxFractionDigits: 1}
	num := func(v any, o i18n.NumberOptions) string { return i18n.FormatNumber(i18n.Locale(), v, o) }

	switch {
	case n >= 1<<30:
		return locales.SizeGB(num(float64(n)/(1<<30), one))
	case n >= 1<<20:
		return locales.SizeMB(num(float64(n)/(1<<20), one))
	case n >= 1<<10:
		return locales.SizeKB(num(n>>10, i18n.NumberOptions{}))
	}

	return locales.SizeBytes(num(n, i18n.NumberOptions{}))
}

// saveAttachment asks where to save a part, and fetches it unless the
// message is stored whole (POP3).
func (a *app) saveAttachment(m store.Message, at courrier.Attachment) {
	a.saveMessage(m, locales.DialogSaveAttachment(), attachmentName(at.Filename), func(raw []byte) ([]byte, error) { return courrier.Part(raw, at.Part) })
}

// openAttachment writes a part to the attachments folder and opens it in
// the system's app for its type. What isn't a known document is only
// saved: a program run from mail is how most malware starts, and a
// warning before it is clicked through by habit.
func (a *app) openAttachment(m store.Message, at courrier.Attachment) {
	name := attachmentName(at.Filename)
	if a.openPath == nil || !canOpen(name) {
		a.saveAttachment(m, at)
		return
	}

	key := fmt.Sprint(m.ID, "/", at.Part)
	if a.opening[key] { // clicked again while it's fetched
		return
	}

	if a.opening == nil {
		a.opening = map[string]bool{}
	}

	a.opening[key] = true
	fetch, dir, open, update := a.rawFetcher(m), a.attDir, a.openPath, a.update
	go fetch(func(raw []byte, err error) {
		var path string
		if err == nil {
			var data []byte
			if data, err = courrier.Part(raw, at.Part); err == nil {
				path, err = writeAttachment(dir, name, data)
			}
		}

		if err == nil {
			err = open(path)
		}

		update(func() {
			delete(a.opening, key)
			if err != nil {
				a.toast = locales.ToastOpenAttachmentFailed(name, err.Error())
			}
		})
	})
}

// attachmentName makes a part's file name, which the sender chose, safe to
// write: its last element only, without what a system refuses or what
// hides the real extension, and never empty.
func attachmentName(s string) string {
	s = strings.Map(func(r rune) rune {
		// Right-to-left overrides and zero-width spaces, but not the joiners Persian and emoji need.
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || strings.ContainsRune("\u200b\u2060\u2061\u2062\u2063\u2064\ufeff", r) {
			return -1
		}
		return r
	}, fileName(s[strings.LastIndexAny(s, `/\`)+1:]))

	// Windows drops the dots and spaces at the end, which would hide the real extension.
	if s = strings.Trim(s, " ."); s == "" {
		return "attachment"
	}

	if dev, _, _ := strings.Cut(s, "."); slices.Contains(windowsDevices, strings.ToUpper(strings.TrimRight(dev, " "))) {
		s = "_" + s
	}

	return s
}

// windowsDevices are the names Windows keeps for devices, whatever the
// extension: it writes no con.pdf.
var windowsDevices = strings.Fields(`CON PRN AUX NUL CONIN$ CONOUT$
	COM0 COM1 COM2 COM3 COM4 COM5 COM6 COM7 COM8 COM9 COM¹ COM² COM³
	LPT0 LPT1 LPT2 LPT3 LPT4 LPT5 LPT6 LPT7 LPT8 LPT9 LPT¹ LPT² LPT³`)

// opensSafely lists the types Open hands to the system: documents, images,
// audio and video, whose usual apps run no code from the file. The rest,
// and names with no extension, which some systems type by their content,
// are only saved: a list of what runs code is never complete. Left out on
// purpose: Word, Excel and PowerPoint's older and macro formats and the
// OpenDocument ones, which carry macros, and HTML, SVG and XML, which a
// browser opens with scripts.
var opensSafely = strings.Fields(`
	.pdf .txt .md .csv .rtf .docx .xlsx .pptx .pages .numbers .key
	.png .jpg .jpeg .gif .webp .heic .heif .avif .bmp .tif .tiff
	.mp3 .m4a .aac .wav .flac .ogg .opus .mp4 .m4v .mov .webm .mkv .avi`)

// canOpen tells whether Open may hand a file named name to the system.
func canOpen(name string) bool {
	return slices.Contains(opensSafely, strings.ToLower(filepath.Ext(name)))
}

// writeAttachment writes a part, marked as downloaded, to a folder of dir
// named by its content, for the system to open, and returns its path. A
// part written there already is opened as it is: an app may have it open.
func writeAttachment(dir, name string, data []byte) (string, error) {
	sum := sha256.Sum256(data)
	sub := filepath.Join(dir, hex.EncodeToString(sum[:16])) // not by message: SQLite reuses a deleted one's ID
	path := filepath.Join(sub, name)
	if filepath.Dir(path) != sub || !filepath.IsLocal(name) { // a path, or a device name on Windows
		return "", errors.New(locales.ErrFileName())
	}

	attMu.Lock()
	defer attMu.Unlock()

	if err := os.MkdirAll(sub, 0o700); err != nil {
		return "", err
	}

	now := time.Now()
	os.Chtimes(sub, now, now) // opened again: kept from the sweep a day more

	if _, err := os.Stat(path); err == nil {
		return path, nil
	}

	// Written whole and marked under another name first, so the name never
	// shows a partial or unmarked file.
	f, err := os.CreateTemp(sub, ".open-*")
	if err != nil {
		return "", err
	}

	defer os.Remove(f.Name()) // there still only if renaming failed
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}

	if err == nil {
		err = quarantine(f.Name())
	}

	if err == nil { // read-only, as an app's edits saved here would be swept: it asks to save elsewhere
		err = os.Chmod(f.Name(), 0o400)
	}

	if err == nil {
		err = os.Rename(f.Name(), path)
	}

	if err != nil {
		return "", err
	}

	return path, nil
}

// attMu keeps the sweep from deleting a folder an attachment is written
// to or opened from just then.
var attMu sync.Mutex

// sweepAttachments deletes what openAttachment wrote once a day passes
// with no change to its folder or to a file in it.
func sweepAttachments(dir string, now time.Time) {
	attMu.Lock()
	defer attMu.Unlock()

	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		sub := filepath.Join(dir, e.Name())
		files, _ := os.ReadDir(sub)
		var last time.Time
		for _, f := range append(files, e) {
			if info, err := f.Info(); err == nil && info.ModTime().After(last) {
				last = info.ModTime()
			}
		}

		if !last.IsZero() && now.Sub(last) > 24*time.Hour {
			os.RemoveAll(sub)
		}
	}
}

// quarantine marks a file from mail as downloaded, so the system checks it
// before it runs and Office opens it in Protected View. Linux has no such
// mark.
func quarantine(path string) error {
	var err error
	switch runtime.GOOS {
	case "darwin":
		err = exec.Command("/usr/bin/xattr", "-w", "com.apple.quarantine", fmt.Sprintf("0081;%x;Courrier;", time.Now().Unix()), path).Run()
	case "windows":
		err = os.WriteFile(path+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0o644)
	}

	if err != nil {
		return errors.New(locales.ErrMarkDownloaded(err.Error()))
	}

	return nil
}

// saveEML saves a message whole, as a .eml file.
func (a *app) saveEML(m store.Message) {
	a.saveMessage(m, locales.DialogSaveMessage(), fileName(cmp.Or(m.Subject, "message"))+".eml", func(raw []byte) ([]byte, error) { return raw, nil })
}

// print prints the conversation shown, as its page shows it.
func (a *app) print() {
	switch {
	case a.cur == nil:
		a.toast = locales.ToastChoosePrint()
	case a.web == nil:
		a.toast = locales.ToastPrintNeedsWebView()
	default:
		a.web.Page().Print()
	}
}

// saveMessage asks where to save what part makes of a message, and
// fetches it unless the cache keeps it whole.
func (a *app) saveMessage(m store.Message, title, name string, part func(raw []byte) ([]byte, error)) {
	if a.saveFile == nil {
		return
	}

	fetch, update, saveFile := a.rawFetcher(m), a.update, a.saveFile
	report := func(msg string) { update(func() { a.toast = msg }) }
	go func() {
		path, err := saveFile(title, name)
		if err != nil || path == "" {
			if err != nil {
				report(locales.CommonSaveFailed(err.Error()))
			}
			return
		}

		write := func(raw []byte, err error) {
			if err == nil {
				var data []byte
				if data, err = part(raw); err == nil {
					err = os.WriteFile(path, data, 0o644)
				}
			}

			if err == nil {
				quarantine(path) // a saved file stays without it: its file system may not keep marks
			}

			if err != nil {
				report(locales.CommonSaveFailed(err.Error()))
			} else {
				report(locales.ToastSaved(filepath.Base(path)))
			}
		}
		fetch(write)
	}()
}

// rawFetcher returns how to get m whole, off the UI thread: from the cache
// when it keeps it whole, else from the server.
func (a *app) rawFetcher(m store.Message) func(done func(raw []byte, err error)) {
	st, s := a.st, a.syncer(m.AccountID)
	return func(done func(raw []byte, err error)) {
		if raw, err := st.Raw(m.ID); err == nil {
			done(raw, nil)
		} else if s == nil {
			done(nil, errors.New(locales.ErrNotConnected()))
		} else {
			s.Raw(m.Path, m.UID, done)
		}
	}
}
