package main

import (
	"bytes"
	"fmt"
	"mime"
	"net/http"
	netmail "net/mail"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"courrier/app/locales"
	courrier "courrier/mail"
	"courrier/store"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"
)

// The waits of compose: the undo window of Send, and how long after the
// last edit a draft is saved here and on the server.
var (
	undoWindow = 5 * time.Second
	localSave  = 2 * time.Second
	serverSave = 30 * time.Second
)

// sizeWarning is the total of attachments most servers refuse.
const sizeWarning = 25 << 20

// compose is a message being written, in a window of its own.
type compose struct {
	a           *app
	d           store.Draft
	from        string // the From select's choice
	to, cc, bcc []string
	showBcc     bool
	fresh       bool // made here, not reopened: closing it unedited discards it
	edited      bool // since the window opened
	snap        string
	gen         int // edits, which the save timers check
	savedAt     time.Time
	saveErr     string
	errs        map[string]string
	askSubject  bool
	askFile     bool // the text speaks of an attachment, and there is none
	askClose    bool
	done        bool // sent, kept or discarded: the window goes
	closing     bool // in the window's close event, which closes it
	titled      string
	serverBusy  bool
	serverAgain bool
	suggest     []string
	toast       string
	doc         *richtext.Document
	shown       richtext.Text // the text at the last check for edits
	linkOpen    bool
	linkURL     string
	sig         string // the signature block as inserted, as text, which a new From swaps; "" for none
	sigPos      int    // where an empty sig is, while the text is sigText; -1 when unknown
	sigText     string
	at          time.Time // Send later's time; zero to send now
	later       laterAsk

	// Set by whoever opens the window.
	update    func(func()) // runs a function on the main thread and redraws the window
	close     func()       // closes the window without asking
	setTitle  func(string)
	pickFiles func() ([]string, error)
}

func splitList(s string) []string {
	var out []string
	for _, a := range courrier.Addrs(s) {
		out = append(out, courrier.FormatAddr(a))
	}

	return out
}

// fromOf is the From of an account's own address.
func (a *app) fromOf(id int64) string {
	for _, acc := range a.accounts {
		if acc.ID == id {
			return courrier.FormatAddr(&netmail.Address{Name: acc.DisplayName, Address: acc.Email})
		}
	}
	return ""
}

// identsOf returns the addresses an account sends as: its own first,
// then its others.
func (a *app) identsOf(acc store.Account) []store.Identity {
	out := []store.Identity{{AccountID: acc.ID, Name: acc.DisplayName, Email: acc.Email, Signature: acc.Signature}}
	for _, id := range a.idents {
		if id.AccountID == acc.ID {
			out = append(out, id)
		}
	}

	return out
}

func identFrom(id store.Identity) string {
	return courrier.FormatAddr(&netmail.Address{Name: id.Name, Address: id.Email})
}

// identFor finds the identity a From choice is.
func (a *app) identFor(from string) (store.Identity, bool) {
	for _, acc := range a.accounts {
		for _, id := range a.identsOf(acc) {
			if identFrom(id) == from {
				return id, true
			}
		}
	}
	return store.Identity{}, false
}

// replyIdent picks the identity a message was sent to, of those of its
// account: the first of its To, Cc, then Delivered-To addresses that is
// one, else the account's own.
func replyIdent(ids []store.Identity, to, cc string, delivered []string) store.Identity {
	addrs := append(courrier.Addrs(to), courrier.Addrs(cc)...)
	for _, d := range delivered {
		addrs = append(addrs, &netmail.Address{Address: strings.Trim(strings.TrimSpace(d), "<>")})
	}

	for _, ad := range addrs {
		for _, id := range ids {
			if strings.EqualFold(id.Email, ad.Address) {
				return id
			}
		}
	}

	return ids[0]
}

// deliveredTo returns a message's Delivered-To addresses, which name the
// address it came to when it came by Bcc or a list.
func deliveredTo(raw []byte) []string {
	m, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil
	}

	return m.Header["Delivered-To"]
}

// openCompose opens d in a window: saved first when new, so a crash
// keeps it. It returns d's compose, nil when it isn't in a window.
func (a *app) openCompose(d store.Draft, fresh bool) *compose { return a.newCompose(d, fresh, false) }

// newCompose makes d's compose, in a window unless inline, where the
// caller shows it.
func (a *app) newCompose(d store.Draft, fresh, inline bool) *compose {
	if cm := a.composes[d.ID]; d.ID != 0 && cm != nil {
		return cm // open already
	}

	if d.AccountID == 0 && len(a.accounts) > 0 {
		d.AccountID = a.accounts[0].ID
	}

	if id, ok := a.identFor(d.From); !ok || id.AccountID != d.AccountID {
		d.From = a.fromOf(d.AccountID)
	}

	d.Open = !inline // a reply under its message doesn't reopen as a window
	text := draftText(d)
	setBody(&d, text)

	if err := a.st.SaveDraft(&d); err != nil {
		a.toast = locales.ToastSaveDraftFailed(err.Error())
		return nil
	}

	cm := &compose{a: a, d: d, fresh: fresh, from: d.From, to: splitList(d.To), cc: splitList(d.Cc), bcc: splitList(d.Bcc),
		showBcc: d.Bcc != "", doc: richtext.NewDocument(text), shown: text, update: a.update, close: func() {}, sigPos: -1}
	if sig := mdText(a.sigBlock(d.From)).String(); fresh && sigAt(text.String(), sig) >= 0 {
		cm.sig = sig
	}

	cm.d.Open = true // until sent or discarded
	cm.suggest, _ = a.st.Contacts(500)
	cm.snap = cm.snapshot()
	a.composes[d.ID] = cm

	if !inline && a.openWindow != nil {
		a.openWindow(cm)
	}

	return cm
}

// replyUnder shows cm under the message of the conversation thread, in
// place of the reply there before.
func (a *app) replyUnder(cm *compose, thread int64) {
	if cm == nil {
		return
	}

	a.closeReply()
	cm.update, cm.pickFiles = a.update, a.pickFiles
	cm.close = func() {
		if a.reply == cm {
			a.reply = nil
		}
	}
	a.reply, a.replyTo = cm, thread
}

// closeReply puts the reply under a message away: kept as a draft when
// written in, else discarded.
func (a *app) closeReply() {
	if cm := a.reply; cm != nil {
		a.reply = nil // requestClose doesn't call close
		cm.requestClose()

		if cm.askClose { // edited: keep it, rather than ask
			cm.askClose = false
			cm.keep()
		}
	}
}

// popOut moves the reply under a message to a window of its own.
func (a *app) popOut() {
	cm := a.reply
	if cm == nil || a.openWindow == nil {
		return
	}

	a.reply = nil
	a.st.SetDraftOpen(cm.d.ID, true)
	a.openWindow(cm)
}

// noSigAt records where the signature would be in a new message whose
// identity has none, for a From picked before any edit to put one there.
func (cm *compose) noSigAt(pos int) {
	if cm != nil && cm.sig == "" {
		cm.sigPos, cm.sigText = pos, cm.doc.Text().String()
	}
}

// reopenDrafts opens the drafts that were open when courrier last quit
// or crashed.
func (a *app) reopenDrafts() {
	ds, err := a.st.OpenDrafts()
	if err != nil {
		a.toast = locales.ToastReadDraftsFailed(err.Error())
	}

	for _, d := range ds {
		a.openCompose(d, false)
	}
}

func (a *app) newMessage() { a.compose(courrier.Draft{}) }

// sigAt finds a signature block in text as inserted: at its end, or
// above a quote; -1 when it isn't, or sig is "".
func sigAt(text, sig string) int {
	if sig == "" {
		return -1
	}

	if strings.HasSuffix(text, sig) {
		return len(text) - len(sig)
	}

	return strings.Index(text, sig+"\n\n")
}

// sigBlock is what the signature of the identity from adds to a message,
// after the "-- " line that tells other clients where it starts; "" for none.
func (a *app) sigBlock(from string) string {
	if id, ok := a.identFor(from); ok && strings.TrimSpace(id.Signature) != "" {
		return "\n\n-- \n" + strings.TrimSpace(id.Signature)
	}
	return ""
}

// compose opens a new message, from the account of the mailbox shown,
// else the first.
func (a *app) compose(m courrier.Draft) {
	if len(a.accounts) == 0 {
		a.toast = locales.ToastAddAccountToWrite()
		return
	}

	d := store.Draft{Draft: m}
	id, _ := a.mailbox()
	if f, ok := a.folder(id); ok {
		d.AccountID = f.AccountID
	} else {
		d.AccountID = a.accounts[0].ID
	}

	d.From = a.fromOf(d.AccountID)
	d.Text += a.sigBlock(d.From)
	a.openCompose(d, true).noSigAt(len(mdText(d.Text).String()))
}

func (cm *compose) title() string {
	if s := strings.TrimSpace(cm.d.Subject); s != "" {
		return s
	}
	return locales.ComposeNewMessage()
}

func (cm *compose) snapshot() string {
	return fmt.Sprintf("%q %q %q %q %q %d", cm.from, cm.to, cm.cc, cm.bcc, cm.d.Subject, len(cm.d.Attached))
}

// syncFields copies the window's choices into the draft.
func (cm *compose) syncFields() {
	if id, ok := cm.a.identFor(cm.from); ok && cm.from != cm.d.From {
		if id.AccountID != cm.d.AccountID {
			if cm.d.ServerUID != 0 { // its copy is in the other account's Drafts
				if s := cm.a.syncer(cm.d.AccountID); s != nil {
					s.DeleteDraft(cm.d.ServerUID, func(error) {})
				}

				cm.d.ServerUID = 0
			}

			cm.d.AccountID = id.AccountID
		}

		text := cm.doc.Text().String()
		i := sigAt(text, cm.sig)
		if cm.sig == "" && text == cm.sigText {
			i = cm.sigPos
		}

		if i >= 0 { // not edited: the new identity's takes its place
			sig := mdText(cm.a.sigBlock(cm.from))
			start := utf8.RuneCountInString(text[:i])
			end := start + utf8.RuneCountInString(cm.sig)
			cm.doc.Edit(func(e *richtext.Edit) { e.Replace(start, end, sig) })
			cm.sig = sig.String()
			cm.sigPos, cm.sigText = i, cm.doc.Text().String()
		}
	}

	setBody(&cm.d, cm.doc.Text())
	cm.d.To, cm.d.Cc, cm.d.Bcc = strings.Join(cm.to, ", "), strings.Join(cm.cc, ", "), strings.Join(cm.bcc, ", ")
	cm.d.From = cm.from
}

// track notices edits and schedules the saves after the last one.
func (cm *compose) track() {
	s, text := cm.snapshot(), cm.doc.Text()
	if s == cm.snap && text.Same(cm.shown) {
		return
	}

	cm.snap, cm.shown, cm.edited = s, text, true
	cm.gen++
	gen := cm.gen
	time.AfterFunc(localSave, func() {
		cm.update(func() {
			if cm.gen == gen && !cm.done {
				cm.saveLocal()
			}
		})
	})

	time.AfterFunc(serverSave, func() {
		cm.update(func() {
			if cm.gen == gen && !cm.done {
				cm.saveServer(nil)
			}
		})
	})
}

func (cm *compose) saveLocal() {
	cm.syncFields()

	err := cm.a.st.SaveDraft(&cm.d)
	if err == nil && cm.a.reply == cm {
		err = cm.a.st.SetDraftOpen(cm.d.ID, false)
	}

	if err != nil {
		cm.saveErr = locales.ToastSaveDraftFailed(err.Error())
		return
	}

	cm.saveErr, cm.savedAt = "", time.Now()
}

// saveServer saves the draft in the IMAP Drafts folder in place of its
// last copy, then calls done (when not nil) with the outcome. POP3 drafts
// stay here.
func (cm *compose) saveServer(done func(error)) {
	a := cm.a
	s := a.syncer(cm.d.AccountID)
	if s == nil || a.syncers[cm.d.AccountID].pop3 {
		if done != nil {
			done(errNotConnected)
		}
		return
	}

	if cm.serverBusy { // one at a time, or both would replace the same copy
		cm.serverAgain = true

		if done != nil {
			done(errNotConnected)
		}

		return
	}

	cm.syncFields()
	m := cm.d.Mail()
	m.From = cm.from
	raw, _, err := courrier.Build(m, time.Now())
	if err != nil {
		if done != nil {
			done(err)
		}
		return
	}

	cm.serverBusy = true
	s.ReplaceDraft(raw, cm.d.ServerUID, func(uid uint32, err error) {
		cm.update(func() {
			cm.serverBusy = false

			switch {
			case err != nil:
			case cm.done && !cm.d.Open && done == nil: // sent or discarded meanwhile
				s.DeleteDraft(uid, func(error) {})

			default:
				cm.d.ServerUID = uid
				a.st.SetDraftUID(cm.d.ID, uid)
			}

			if done != nil {
				done(err)
			} else if cm.serverAgain && !cm.done {
				cm.serverAgain = false
				cm.saveServer(nil)
			}
		})
	})
}

var errNotConnected = fmt.Errorf("not connected")

// requestClose answers the window's close button: true keeps it open,
// to ask what to do with the draft.
func (cm *compose) requestClose() bool {
	cm.closing = true
	defer func() { cm.closing = false }()

	switch {
	case cm.done:
		return false

	case cm.a.quitting: // kept here as it is, to reopen next launch
		cm.saveLocal()
		cm.done = true
		return false

	case cm.fresh && !cm.edited || cm.empty():
		cm.discard()
		return false

	case !cm.edited:
		cm.keep()
		return false
	}

	cm.askClose = true

	return true
}

func (cm *compose) empty() bool {
	return len(cm.to)+len(cm.cc)+len(cm.bcc)+len(cm.d.Attached) == 0 && strings.TrimSpace(cm.d.Subject+cm.doc.Text().String()) == ""
}

func (cm *compose) finish() {
	cm.done = true
	delete(cm.a.composes, cm.d.ID)

	if !cm.closing {
		cm.close()
	}

	cm.a.update(func() {}) // the main window shows the outbox and toasts
}

// keep closes the window and keeps the draft: in the IMAP Drafts folder,
// in the local one for POP3, or here, reopening next launch, when the
// server can't be reached.
func (cm *compose) keep() {
	a := cm.a
	cm.saveLocal()

	if cm.saveErr != "" {
		cm.toast = cm.saveErr
		return
	}

	id := cm.d.ID
	if !cm.edited && cm.d.ServerUID != 0 { // the server's copy is this draft
		a.st.DeleteDraft(id)
		cm.finish()
		return
	}

	if sy := a.syncers[cm.d.AccountID]; sy != nil && sy.pop3 {
		m := cm.d.Mail()
		m.From = cm.from

		if raw, _, err := courrier.Build(m, time.Now()); err == nil && a.st.AddLocal(cm.d.AccountID, "drafts", raw) == nil {
			a.st.DeleteDraft(id)
			a.reloadMail()
		}

		cm.finish()
		return
	}

	cm.saveServer(func(err error) {
		if err == nil { // the server holds it now
			a.st.DeleteDraft(id)
		}
	})

	cm.finish()
}

// discard closes the window and deletes the draft, with its server copy.
func (cm *compose) discard() {
	a := cm.a
	a.st.DeleteDraft(cm.d.ID)

	if s := a.syncer(cm.d.AccountID); s != nil && cm.d.ServerUID != 0 {
		s.DeleteDraft(cm.d.ServerUID, func(error) {})
	}

	cm.d.Open = false
	cm.finish()
}

// invalid returns the tokens that aren't addresses.
func invalid(tokens []string) []string {
	var out []string
	for _, t := range tokens {
		if _, err := netmail.ParseAddress(t); err != nil {
			out = append(out, t)
		}
	}

	return out
}

func (cm *compose) validate() map[string]string {
	errs := map[string]string{}
	if len(cm.to)+len(cm.cc)+len(cm.bcc) == 0 {
		errs["to"] = locales.ComposeAddRecipient()
	}

	for key, list := range map[string][]string{"to": cm.to, "cc": cm.cc, "bcc": cm.bcc} {
		if bad := invalid(list); len(bad) > 0 {
			errs[key] = locales.ComposeNotAnAddress(strings.Join(bad, ", "))
		}
	}

	return errs
}

// fileWords speak of an attachment, in each language courrier has: one
// writes mail in any of them, whatever the app's.
var fileWords = []string{"attach", "enclosed", "pièce jointe", "pièces jointes", "piece jointe", "pieces jointes", "ci-joint", "adjunt", "添付", "첨부", "附件", "附上"}

// mentionsFile reports whether t, but for its quotes and the message it
// forwards, speaks of an attachment.
func mentionsFile(t richtext.Text) bool {
	for _, p := range t.Paragraphs() {
		if p.Style.Quote {
			continue
		}

		var b strings.Builder
		for _, r := range p.Runs {
			b.WriteString(r.Text)
		}

		if strings.TrimSpace(b.String()) == courrier.ForwardLine {
			return false
		}

		line := strings.ToLower(b.String())
		if slices.ContainsFunc(fileWords, func(w string) bool { return strings.Contains(line, w) }) {
			return true
		}
	}

	return false
}

// sendAt sends the message at at, or with zero now.
func (cm *compose) sendAt(at time.Time) {
	cm.at = at
	cm.send(false, false)
}

// send checks the message and puts it in the outbox. okSubject and okFile
// are the sender's Send to the questions about a missing subject and a
// missing attachment.
func (cm *compose) send(okSubject, okFile bool) {
	cm.syncFields()

	if cm.errs = cm.validate(); len(cm.errs) > 0 {
		return
	}

	if !okSubject && strings.TrimSpace(cm.d.Subject) == "" {
		cm.askSubject = true
		return
	}

	if !okFile && len(cm.d.Attached) == 0 && mentionsFile(cm.doc.Text()) {
		cm.askFile = true
		return
	}

	if err := cm.a.send(cm); err != nil {
		cm.errs["send"] = locales.ComposeSendFailed(err.Error())
	}
}

// send puts a message in the outbox in place of its draft, and closes its
// window; it goes once the undo window has passed, or at cm.at.
func (a *app) send(cm *compose) error {
	m := cm.d.Mail()
	m.From = cm.from
	raw, rcpts, err := courrier.Build(m, time.Now())
	if err != nil {
		return err
	}

	after := time.Now().Add(undoWindow)
	if !cm.at.IsZero() {
		after = cm.at
	}

	o := courrier.Outgoing{Raw: raw, Rcpts: rcpts, SendAfter: after, ReplyPath: cm.d.ReplyPath, ReplyUID: cm.d.ReplyUID, DraftUID: cm.d.ServerUID}
	id, err := a.st.Enqueue(cm.d.AccountID, cm.d.ID, o, strings.Join([]string{m.To, m.Cc, m.Bcc}, ", "))
	if err != nil {
		return err
	}

	cm.d.Open = false
	cm.finish()

	if s := a.syncer(cm.d.AccountID); s != nil {
		s.SendNow()
	}

	if cm.at.IsZero() {
		a.undoID = id
	} else {
		a.toast = locales.ToastScheduledFor(laterLabel(cm.at, time.Now()))
	}

	a.reloadMail()

	return nil
}

// saveTemplate keeps a copy of the message to start others from.
func (cm *compose) saveTemplate() {
	cm.syncFields()
	d := store.Draft{AccountID: cm.d.AccountID, Draft: cm.d.Draft, Rich: cm.d.Rich, Template: true}
	d.InReplyTo, d.References = "", ""

	for _, f := range cm.d.Attached {
		d.Attached = append(d.Attached, store.DraftFile{File: f.File})
	}

	if err := cm.a.st.SaveDraft(&d); err != nil {
		cm.toast = locales.ComposeSaveTemplateFailed(err.Error())
		return
	}

	cm.a.templates = append(cm.a.templates, d)
	cm.toast = locales.ComposeSavedTemplate()
}

// templatesMenu starts a new message from a template, or deletes one.
func (a *app) templatesMenu(m *ui.Menu) {
	for _, t := range a.templates {
		if m.Item(subject(t.Subject)).Chosen() {
			a.fromTemplate(t)
		}
	}

	m.Separator()

	m.Submenu(locales.ComposeDeleteTemplate(), func(sub *ui.Menu) {
		for _, t := range a.templates {
			if sub.Item(subject(t.Subject)).Chosen() {
				if err := a.st.DeleteDraft(t.ID); err != nil {
					a.toast = locales.ToastDeleteItFailed(err.Error())
				}

				a.reload()
			}
		}
	})
}

// fromTemplate opens a new message, a copy of template t.
func (a *app) fromTemplate(t store.Draft) {
	d := t
	d.ID, d.Template, d.Attached = 0, false, nil
	for _, f := range t.Attached {
		d.Attached = append(d.Attached, store.DraftFile{File: f.File})
	}

	a.openCompose(d, true)
}

// takeBack moves a message of the outbox back into a compose window.
func (a *app) takeBack(id int64) {
	o, ok, err := a.st.TakeOutgoing(id)
	switch {
	case err != nil:
		a.toast = locales.ToastTakeBackFailed(err.Error())
		return

	case !ok:
		a.toast = locales.ToastSentAlready()
		return
	}

	a.reloadMail()
	md, err := courrier.DraftFrom(o.Raw)
	if err != nil {
		a.toast = locales.ToastReadBackFailed(err.Error())
		return
	}

	shown := map[string]bool{}
	for _, ad := range courrier.Addrs(md.To + ", " + md.Cc) {
		shown[strings.ToLower(ad.Address)] = true
	}

	var bcc []string
	for _, r := range o.Rcpts { // the envelope's other recipients were Bcc
		if !shown[strings.ToLower(r)] {
			bcc = append(bcc, r)
		}
	}

	md.Bcc = strings.Join(bcc, ", ")
	d := store.Draft{AccountID: o.AccountID, Draft: md, ReplyPath: o.ReplyPath, ReplyUID: o.ReplyUID, ServerUID: o.DraftUID}
	for _, f := range md.Files {
		d.Attached = append(d.Attached, store.DraftFile{File: f})
	}

	d.Files = nil
	a.openCompose(d, false)
}

// fileType names a file's MIME type from its extension, else its content.
func fileType(name string, data []byte) string {
	t := mime.TypeByExtension(filepath.Ext(name))
	if t == "" {
		t = http.DetectContentType(data)
	}

	if mt, _, err := mime.ParseMediaType(t); err == nil {
		return mt
	}

	return "application/octet-stream"
}

// attach copies files into the draft, read off the main thread.
func (cm *compose) attach(paths []string) {
	go func() {
		var files []courrier.File
		var failed []string
		for _, p := range paths {
			data, err := os.ReadFile(p)
			if err != nil {
				failed = append(failed, filepath.Base(p))
				continue
			}

			name := filepath.Base(p)
			files = append(files, courrier.File{Name: name, MIMEType: fileType(name, data), Data: data})
		}

		cm.update(func() {
			if cm.done {
				return
			}

			for _, f := range files {
				id, err := cm.a.st.AddDraftFile(cm.d.ID, f)
				if err != nil {
					failed = append(failed, f.Name)
					continue
				}

				cm.d.Attached = append(cm.d.Attached, store.DraftFile{ID: id, File: f})
			}

			if len(failed) > 0 {
				cm.toast = locales.ComposeAttachFailed(strings.Join(failed, ", "))
			}
		})
	}()
}

func (cm *compose) pick() {
	if cm.pickFiles == nil {
		return
	}

	pickFiles := cm.pickFiles
	go func() {
		paths, err := pickFiles()
		if err != nil {
			cm.update(func() { cm.toast = locales.ComposeOpenFilesFailed(err.Error()) })
			return
		}

		if len(paths) > 0 {
			cm.attach(paths)
		}
	}()
}

func (cm *compose) unattach(id int64) {
	if err := cm.a.st.DeleteDraftFile(id); err != nil {
		cm.toast = locales.ComposeRemoveFailed(err.Error())
		return
	}

	for i, f := range cm.d.Attached {
		if f.ID == id {
			cm.d.Attached = append(cm.d.Attached[:i:i], cm.d.Attached[i+1:]...)
			break
		}
	}
}

// tidy splits pasted lists into one token per address.
func tidy(tokens *[]string) {
	var out []string
	changed := false
	for _, t := range *tokens {
		if strings.ContainsAny(t, ",;") {
			if as := splitList(strings.ReplaceAll(t, ";", ",")); len(as) > 0 {
				out, changed = append(out, as...), true
				continue
			}
		}

		out = append(out, strings.TrimSpace(t))
	}

	if changed {
		*tokens = out
	}
}

func (cm *compose) view(c *ui.Context) {
	a := cm.a
	t, pal := styled(c.Theme(), a.set.Appearance, float32(a.set.FontSize))
	c.SetTheme(t)

	if cm.toast != "" {
		c.Toast(cm.toast)
		cm.toast = ""
	}

	if title := cm.title(); title != cm.titled && cm.setTitle != nil {
		cm.titled = title
		cm.setTitle(title)
	}

	ui.Column(c).Fill().Background(pal.card).Children(func() {
		titleBar(c, cm.title(), pal.card, nil)
		cm.form(c, false)
	})
}

// form is the message's fields, text and send buttons; inline, under the
// message it answers, without the subject.
func (cm *compose) form(c *ui.Context, inline bool) {
	a := cm.a
	t := c.Theme()
	if inline && cm.toast != "" {
		c.Toast(cm.toast)
		cm.toast = ""
	}

	tidy(&cm.to)
	tidy(&cm.cc)
	tidy(&cm.bcc)
	cm.track()

	var froms []string
	for _, acc := range a.accounts {
		for _, id := range a.identsOf(acc) {
			froms = append(froms, identFrom(id))
		}
	}

	errs := cm.errs
	live := map[string]string{} // invalid tokens show as they are typed
	for key, list := range map[string][]string{"to": cm.to, "cc": cm.cc, "bcc": cm.bcc} {
		if bad := invalid(list); len(bad) > 0 {
			live[key] = locales.ComposeNotAnAddress(strings.Join(bad, ", "))
		} else if errs[key] != "" && len(list) == 0 {
			live[key] = errs[key]
		}
	}

	root := ui.Column(c).Fill().Children(func() {
		c.OnShortcut(ui.Cmd, ui.KeyEnter, func() { cm.sendAt(time.Time{}) })

		if inline {
			ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(10, 12, 0, 18).Children(func() {
				ui.Icon(c, replyIcon).FontSize(14).TextColor(t.TextMuted)
				ui.Text(c, cm.title()).FontWeight(600).SingleLine().Grow(1).Shrink(1).Margin(0, 0, 0, 6)

				if a.openWindow != nil && iconButton(c, popOutIcon, locales.ComposePopOut(), locales.ComposePopOutTip()).Clicked() {
					a.popOut()
				}

				if iconButton(c, closeIcon, locales.ComposeDiscard(), locales.ComposeDiscardTip()).Clicked() {
					cm.discard()
				}
			})
		}

		ui.Form(c, func() {
			if (!inline || len(froms) > 1) && ui.Field(c, locales.ComposeFrom(), func() { dropdown(c, &cm.from, froms).Label(locales.ComposeFrom()) }).Changed() {
				cm.syncFields() // swaps the signature at once
			}

			ui.Field(c.Key("to"), locales.ComposeTo(), func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.TokenField(c, &cm.to, cm.suggest).Label(locales.ComposeTo()).Grow(1)

					bcc := locales.ComposeBcc()
					if inline && len(cm.cc) == 0 {
						bcc = locales.ComposeCcBcc()
					}

					if !cm.showBcc && ui.Button(c, bcc).Label(locales.ComposeShow(bcc)).Clicked() {
						cm.showBcc = true
					}
				})
			}).Error(live["to"])

			if !inline || cm.showBcc || len(cm.cc) > 0 { // inline, Bcc shows it
				ui.Field(c.Key("cc"), locales.ComposeCc(), func() { ui.TokenField(c, &cm.cc, cm.suggest).Label(locales.ComposeCc()) }).Error(live["cc"])
			}

			if cm.showBcc {
				ui.Field(c.Key("bcc"), locales.ComposeBcc(), func() { ui.TokenField(c, &cm.bcc, cm.suggest).Label(locales.ComposeBcc()) }).Error(live["bcc"])
			}

			if !inline {
				ui.Field(c, locales.ComposeSubject(), func() { ui.TextInput(c, &cm.d.Subject).Label(locales.ComposeSubject()) })
			}
		}).Gap(8).Padding(14, 18, 12, 18)

		ui.Divider(c)
		cm.editor(c)
		var total int64
		for _, f := range cm.d.Attached {
			total += int64(len(f.Data))
		}

		if len(cm.d.Attached) > 0 {
			ui.Divider(c)

			ui.Row(c).Gap(8).Wrap().Padding(10, 18).Children(func() {
				for _, f := range cm.d.Attached {
					ui.Row(c.Key(f.ID)).Gap(6).AlignItems(ui.Center).Padding(4, 6, 4, 10).Radius(7).Background(t.Surface).Children(func() {
						ui.Icon(c, paperclipIcon).FontSize(12).TextColor(t.TextMuted)
						ui.Text(c, f.Name+" · "+humanSize(int64(len(f.Data)))).FontSize(12).SingleLine()

						if ui.Button(c, "✕").Label(locales.ComposeRemoveNamed(f.Name)).Padding(0, 4).Clicked() {
							cm.unattach(f.ID)
						}
					})
				}
			})
		}

		ui.Column(c).Gap(8).Padding(10, 18, 14, 18).Children(func() {
			if total > sizeWarning {
				notice(c, locales.ComposeTooLarge(), t.Warning)
			}

			if errs["send"] != "" {
				notice(c, errs["send"], t.Danger)
			}

			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				status := ""
				switch {
				case cm.saveErr != "":
					status = cm.saveErr
				case !cm.savedAt.IsZero():
					status = locales.ComposeDraftSaved(localDate(cm.savedAt, "Hm"))
				}

				ui.Text(c, status).FontSize(11).TextColor(t.TextMuted).SingleLine().Grow(1)

				if ui.Button(c, locales.ComposeAttach()).Clicked() {
					cm.pick()
				}

				if ui.PrimaryButton(c, locales.ComposeSend()).Tooltip(locales.ComposeSendTip()).Padding(8, 22).Clicked() {
					cm.sendAt(time.Time{})
				}

				buttonMenu(c, ui.Button(c, "▾").Label(locales.ComposeMoreOptions()), func(m *ui.Menu) {
					m.Submenu(locales.ComposeSendLater(), func(sub *ui.Menu) { laterMenu(sub, &cm.later, locales.ComposeSendAt(), cm.sendAt) })
					m.Separator()

					if m.Item(locales.ComposeSaveAsTemplate()).Chosen() {
						cm.saveTemplate()
					}
				})
			})
		})
	})
	if files := root.DroppedFiles(); len(files) > 0 {
		cm.attach(files)
	}

	laterDialog(c, &cm.later, 360)

	if ui.AlertDialog(c, &cm.askSubject, locales.ComposeNoSubjectTitle(), "", locales.CommonCancel(), locales.ComposeSend()) == 1 {
		cm.send(true, false)
	}

	if ui.AlertDialog(c, &cm.askFile, locales.ComposeNoFileTitle(), locales.ComposeNoFileBody(), locales.CommonCancel(), locales.ComposeSend()) == 1 {
		cm.send(true, true)
	}

	switch ui.AlertDialog(c, &cm.askClose, locales.ComposeKeepDraft(), "", locales.CommonCancel(), locales.ComposeDiscard(), locales.ComposeSaveDraft()) {
	case 1:
		cm.discard()
	case 2:
		cm.keep()
	}
}

// myAddrs are every account's addresses, which Reply all leaves out.
func (a *app) myAddrs() []string {
	var out []string
	for _, acc := range a.accounts {
		for _, id := range a.identsOf(acc) {
			out = append(out, id.Email)
		}
	}

	return out
}

func withFiles(d store.Draft) store.Draft {
	for _, f := range d.Files {
		d.Attached = append(d.Attached, store.DraftFile{File: f})
	}

	d.Files = nil

	return d
}

// respond opens a reply ("reply", "all") to the message shown, or a
// forward of it ("forward"). The header block gives Reply-To and
// References, the whole message the attachments forwarded: from the
// stored copy (POP3), else the server, else, offline, the cache alone.
func (a *app) respond(kind string) {
	r := a.cur
	if r == nil || len(a.accounts) == 0 {
		return
	}

	m, body := r.m, r.body
	open := func(raw []byte) {
		o := courrier.NewOriginal(m.Header, body, raw)
		d := store.Draft{AccountID: m.AccountID, ReplyPath: m.Path, ReplyUID: m.UID}
		if kind == "forward" {
			var files []courrier.File
			if raw != nil {
				files = courrier.Files(raw)
			}

			d.Draft, d.ReplyPath, d.ReplyUID = courrier.Forward(o, files), "", 0
		} else {
			d.Draft = courrier.Reply(o, a.myAddrs(), kind == "all")
			if d.To == "" && d.Cc == "" { // no From, Reply-To or other recipient with an address
				a.toast = locales.ToastNoReplyAddress()
				if body.NoReply {
					a.toast = locales.ToastNoReplies()
				}

				return
			}
		}

		for _, acc := range a.accounts {
			if acc.ID == m.AccountID {
				d.From = identFrom(replyIdent(a.identsOf(acc), m.To, m.Cc, deliveredTo(raw)))
			}
		}

		d.Rich = richJSON(tidyBlanks(richtext.ParseHTML(d.HTML)).Insert(0, mdText(a.sigBlock(d.From)+"\n\n"))) // above the quote
		cm := a.newCompose(withFiles(d), true, true)
		cm.noSigAt(0)
		a.replyUnder(cm, r.thread[0].ID)
	}
	if raw, err := a.st.Raw(m.ID); err == nil {
		open(raw)
		return
	}

	sy := a.syncers[m.AccountID]
	whole := kind == "forward"
	if whole && !m.HasAttach {
		open(nil)
		return
	}

	if sy == nil || sy.s == nil || sy.status.Err != nil {
		if whole {
			a.toast = locales.ToastOfflineAttachments()
		}

		open(nil)
		return
	}

	done := func(raw []byte, err error) {
		a.update(func() {
			if err != nil {
				a.toast = locales.ToastFetchOriginalFailed(err.Error())
				raw = nil
			}

			open(raw)
		})
	}
	if whole {
		sy.s.Raw(m.Path, m.UID, done)
	} else {
		sy.s.Header(m.Path, m.UID, done)
	}
}

// editDraft opens a message of a Drafts folder in compose: the draft it
// came from when it is still here, else the message read back. A local
// folder's message moves into the draft.
func (a *app) editDraft(m store.Message) {
	f, _ := a.folder(m.FolderID)
	if !f.Local {
		if d, ok, err := a.st.DraftByUID(m.AccountID, m.UID); err == nil && ok {
			a.openCompose(d, false)
			return
		}
	}

	load := func(raw []byte, err error) {
		var md courrier.Draft
		if err == nil {
			md, err = courrier.DraftFrom(raw)
		}

		if err != nil {
			a.toast = locales.ToastOpenDraftFailed(err.Error())
			return
		}

		d := store.Draft{AccountID: m.AccountID, Draft: md}
		if !f.Local {
			d.ServerUID = m.UID
		}

		if a.openCompose(withFiles(d), false) != nil && f.Local {
			a.st.DeleteMessage(m.ID)
			a.reloadMail()
		}
	}
	if raw, err := a.st.Raw(m.ID); err == nil {
		load(raw, nil)
		return
	}

	s := a.syncer(m.AccountID)
	if s == nil {
		a.toast = locales.ToastOpenDraftOffline()
		return
	}

	s.Raw(m.Path, m.UID, func(raw []byte, err error) { a.update(func() { load(raw, err) }) })
}

// outgoingSummary reads a message's subject and recipients for the Outbox.
func outgoingSummary(raw []byte) (subj, to string) {
	fs, _ := courrier.Fields(raw)
	for _, f := range fs {
		switch strings.ToLower(f.Key) {
		case "subject":
			subj = f.Value
		case "to":
			to = f.Value
		}
	}

	return subj, to
}

func (a *app) retryOutgoing(o store.Outgoing) {
	if err := a.st.RetryOutgoing(o.ID); err != nil {
		a.toast = locales.ToastRetryFailed(err.Error())
	}

	if s := a.syncer(o.AccountID); s != nil {
		s.SendNow()
	}

	a.reloadMail()
}

func (a *app) reschedule(o store.Outgoing, at time.Time) {
	if err := a.st.Reschedule(o.ID, at); err != nil {
		a.toast = locales.ToastChangeTimeFailed(err.Error())
	}

	if s := a.syncer(o.AccountID); s != nil {
		s.SendNow()
	}

	a.reloadMail()
}

func (a *app) dropOutgoing(id int64) {
	o, ok, err := a.st.TakeOutgoing(id)
	switch {
	case err != nil:
		a.toast = locales.CommonDeleteFailed(err.Error())
	case !ok:
		a.toast = locales.ToastSentAlready()

	case o.DraftUID != 0:
		if s := a.syncer(o.AccountID); s != nil {
			s.DeleteDraft(o.DraftUID, func(error) {})
		}
	}

	a.reloadMail()
}

func (a *app) outboxView(c *ui.Context) {
	t := c.Theme()
	a.page(c, 12, func() {
		header(c, locales.SideUnified(), locales.MailboxOutbox(), locales.OutboxSub())

		if len(a.outbox) == 0 {
			ui.Text(c, locales.OutboxEmpty()).TextColor(t.TextMuted)
		}

		now := time.Now()
		for _, o := range a.outbox {
			subj, to := outgoingSummary(o.Raw)
			scheduled := !o.Sent && o.LastError == "" && o.SendAfter.Sub(now) > undoWindow
			ui.Row(c.Key(o.ID)).Gap(12).AlignItems(ui.Center).Padding(12, 14).Radius(12).Background(a.pal.card).Border(1, t.Border).Children(func() {
				ui.Column(c).Grow(1).Gap(3).Children(func() {
					ui.Text(c, subject(subj)).FontWeight(500).SingleLine()
					ui.Text(c, locales.OutboxToFrom(to, a.fromOf(o.AccountID))).FontSize(12).TextColor(t.TextMuted).SingleLine()

					switch {
					case o.Sent:
						ui.Text(c, locales.OutboxSaving()).FontSize(12).TextColor(t.TextMuted)
					case o.LastError != "":
						ui.Text(c, o.LastError).FontSize(12).TextColor(t.Danger).Wrap()
					case scheduled:
						ui.Text(c, locales.OutboxSends(laterLabel(o.SendAfter, now))).FontSize(12).TextColor(t.Accent)
					case o.SendAfter.After(now):
						ui.Text(c, locales.OutboxSending()).FontSize(12).TextColor(t.TextMuted)
					default:
						ui.Text(c, locales.OutboxWaiting()).FontSize(12).TextColor(t.TextMuted)
					}
				})

				if o.Sent {
					return
				}

				if o.LastError != "" && ui.Button(c, locales.ListRetry()).Clicked() {
					a.retryOutgoing(o)
				}

				if scheduled {
					if ui.Button(c, locales.OutboxSendNow()).Clicked() {
						a.retryOutgoing(o)
					}

					buttonMenu(c, ui.Button(c, locales.OutboxChangeTime()), func(m *ui.Menu) {
						laterMenu(m, &a.later, locales.ComposeSendAt(), func(at time.Time) { a.reschedule(o, at) })
					})
				}

				if ui.Button(c, locales.CommonEdit()).Clicked() {
					a.takeBack(o.ID)
				}

				if ui.Button(c, locales.CommonDelete()).TextColor(t.Danger).Clicked() {
					a.dropAsk, a.dropID = true, o.ID
				}
			})
		}
	})

	if ui.AlertDialog(c, &a.dropAsk, locales.OutboxDeleteTitle(), locales.OutboxDeleteBody(), locales.CommonCancel(), locales.CommonDelete()) == 1 {
		a.dropOutgoing(a.dropID)
	}
}
