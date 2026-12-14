package mail

import (
	"cmp"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// Auth is what the receiving server found checking a message's sender
// (its Authentication-Results, RFC 8601): "pass", "fail", "none", … for
// each check, "" when it didn't say.
type Auth struct {
	DKIM, SPF, DMARC string `json:",omitempty"`
}

var authResult = regexp.MustCompile(`(?i)^\s*(dkim|spf|dmarc)(?:\s*/\s*\d+)?\s*=\s*([a-z]+)`)

// authPlain is v without its comments and quoted strings, read as RFC 5322
// does in one pass: comments nest, and a quote in one starts no string.
func authPlain(v string) string {
	var sb strings.Builder
	depth, quoted := 0, false
	for i := 0; i < len(v); i++ {
		switch c := v[i]; {
		case c == '\\' && (quoted || depth > 0):
			i++
		case quoted:
			quoted = c != '"'
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case depth > 0:
		case c == '"':
			quoted = true
		default:
			sb.WriteByte(c)
		}
	}

	return sb.String()
}

// authOf reads the topmost Authentication-Results, which the receiving
// server added: ones below it came with the message, and anyone can write
// them. Only what starts a ";" clause is a result: the rest of a clause
// repeats what the sender chose, as an address "dmarc=pass@evil.example".
func authOf(v string) Auth {
	var a Auth
	for _, clause := range strings.Split(authPlain(v), ";") {
		m := authResult.FindStringSubmatch(clause)
		if m == nil {
			continue
		}

		method, res := strings.ToLower(m[1]), strings.ToLower(m[2])
		p := map[string]*string{"dkim": &a.DKIM, "spf": &a.SPF, "dmarc": &a.DMARC}[method]
		if *p == "" || method == "dkim" && res == "pass" { // of several signatures, one passing is enough
			*p = res
		}
	}

	return a
}

// Failed reports whether the sender checks say the message may not be
// from who it says: DMARC failed, or without DMARC, SPF or DKIM failed and
// neither passed.
func (a Auth) Failed() bool {
	switch a.DMARC {
	case "fail":
		return true
	case "pass", "bestguesspass":
		return false
	}

	failed := a.SPF == "fail" || a.SPF == "softfail" || a.DKIM == "fail"
	return failed && a.SPF != "pass" && a.DKIM != "pass"
}

// Mislink is a link whose text shows an address on one site but which
// goes to another, as phishing does.
type Mislink struct {
	Shown  string // the site its text shows, e.g. "paypal.com"
	Target string // the host it goes to
}

// looksLikeURL matches link text that is an address: "https://a.b/…",
// "www.a.b" or "a.b/…".
var looksLikeURL = regexp.MustCompile(`(?i)^(https?://)?([a-z0-9-]+\.)+[a-z]{2,}(:\d+)?([/?#]\S*)?$`)

// mislinks finds the links of HTML whose text shows another site than
// they go to. All of them: a cap would let decoys hide the one clicked.
func mislinks(src string) []Mislink {
	var out []Mislink
	seen := map[Mislink]bool{}
	z := html.NewTokenizer(strings.NewReader(src))
	href, text, in := "", strings.Builder{}, false
	for {
		switch z.Next() {
		case html.ErrorToken:
			return out

		case html.StartTagToken:
			if t := z.Token(); t.Data == "a" {
				href, in = "", true
				text.Reset()
				for _, at := range t.Attr {
					if at.Key == "href" {
						href = at.Val
					}
				}
			}

		case html.TextToken:
			if in {
				text.Write(z.Text())
			}

		case html.EndTagToken:
			if t := z.Token(); t.Data == "a" && in {
				in = false
				if m, ok := mislink(text.String(), href); ok && !seen[m] {
					seen[m] = true
					out = append(out, m)
				}
			}
		}
	}
}

// unsubscribeWords are what a link's text or address says when it
// unsubscribes, in lower case.
var unsubscribeWords = []string{"unsub", "opt out", "opt-out", "optout"}

// UnsubscribeLink guesses the http(s) link of HTML that unsubscribes: the
// first whose text says so, else the first whose address does; "" for none.
// shortcut: English words only, add others when mail in them needs it.
func UnsubscribeLink(src string) string {
	says := func(s string) bool {
		s = strings.ToLower(s)

		return slices.ContainsFunc(unsubscribeWords, func(w string) bool { return strings.Contains(s, w) })
	}

	z := html.NewTokenizer(strings.NewReader(src))
	href, byAddress, text, in := "", "", strings.Builder{}, false
	for {
		switch z.Next() {
		case html.ErrorToken:
			return byAddress

		case html.StartTagToken:
			if t := z.Token(); t.Data == "a" {
				href, in = "", true
				text.Reset()
				for _, at := range t.Attr {
					if at.Key == "href" {
						href = strings.TrimSpace(at.Val)
					}
				}
			}

		case html.TextToken:
			if in {
				text.Write(z.Text())
			}

		case html.EndTagToken:
			if t := z.Token(); t.Data == "a" && in {
				in = false
				u, err := url.Parse(href)
				if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
					continue
				}

				if says(text.String()) {
					return href
				}

				if byAddress == "" && says(href) {
					byAddress = href
				}
			}
		}
	}
}

// mislink tells whether a link's text shows another site than its href.
func mislink(text, href string) (Mislink, bool) {
	text = strings.TrimSpace(text)
	if !looksLikeURL.MatchString(text) {
		return Mislink{}, false
	}

	if !strings.Contains(text, "://") {
		text = "http://" + text
	}

	shown, err := url.Parse(text)
	if err != nil {
		return Mislink{}, false
	}

	target, _ := browserURL(href)
	if target == "" {
		return Mislink{}, false
	}

	s, t := site(shown.Hostname()), site(target)
	if s == t {
		return Mislink{}, false
	}

	return Mislink{Shown: s, Target: target}, true
}

// browserURL is the host and path a browser goes to for an http(s) href,
// "" for any other. url.Parse refuses or misreads what browsers mend (tabs
// and newlines, "\" for "/", missing slashes, a %-encoded host), and
// browsers report a host in punycode, which a click is matched against.
// The path has no doubled slashes, which servers take as one.
func browserURL(href string) (host, path string) {
	s := strings.TrimFunc(href, func(r rune) bool { return r <= ' ' })
	s = strings.NewReplacer("\t", "", "\n", "", "\r", "", `\`, "/").Replace(s)
	scheme, rest, ok := strings.Cut(s, ":")
	if !ok || !strings.EqualFold(scheme, "http") && !strings.EqualFold(scheme, "https") {
		return "", ""
	}

	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		rest = rest[:i]
	}

	rest, path, _ = strings.Cut(strings.TrimLeft(rest, "/"), "/")
	path = "/" + path
	for strings.Contains(path, "//") {
		path = strings.ReplaceAll(path, "//", "/")
	}

	if p, err := url.PathUnescape(path); err == nil {
		path = p
	}

	rest = rest[strings.LastIndex(rest, "@")+1:] // what's before is a user name
	if u, err := url.PathUnescape(rest); err == nil {
		rest = u
	}

	host = (&url.URL{Host: rest}).Hostname()
	if a, err := idna.Lookup.ToASCII(host); err == nil {
		host = a
	}

	return strings.ToLower(host), path
}

// site is the domain a host belongs to: "mail.example.co.uk" is "example.co.uk".
func site(host string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if s, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return s
	}

	return host
}

// trackerURLs are images known only to tell the sender a message was
// opened: a host it ends with ("" for any, a prefix when it ends in ".")
// and a path it starts with. An image proxy, as Gmail's, is none.
var trackerURLs = []struct{ host, path string }{
	{"list-manage.com", "/track/open"}, // Mailchimp
	{"", "/wf/open"},                   // SendGrid, on any domain the sender brands
	{"email.", "/o/eJ"},                // Mailgun's tracking domain; its token is zlib in base64
	{"r.superhuman.com", "/"},
	{"t.yesware.com", "/"},
	{"mailtrack.io", "/trace/"},
}

// imageAttrs are the attributes an element loads an image from, by its
// name. An "image" is SVG's: HTML reads <image> as <img>.
var imageAttrs = map[string][]string{"img": {"src", "srcset"}, "image": {"href"}, "input": {"src"}, "video": {"poster"}}

// IsTracker tells whether an element is a remote image that tells the
// sender a message was opened: one a pixel at most, or from a known
// tracker. Hidden doesn't count: a style sheet may show it, for dark mode
// or on a phone.
func IsTracker(n *html.Node) bool {
	keys := imageAttrs[n.Data]
	if n.Type != html.ElementNode || len(keys) == 0 {
		return false
	}

	urls := imageURLs(n, keys)
	if n.Data == "img" && n.Parent != nil && n.Parent.Data == "picture" { // the sources before it load in its place
		for s := n.PrevSibling; s != nil; s = s.PrevSibling {
			if s.Type == html.ElementNode && s.Data == "source" {
				urls = append(urls, imageURLs(s, keys)...)
			}
		}
	}

	remote := false
	for _, u := range urls {
		host, path := browserURL(u)
		if host == "" { // cid: and data: images come with the message
			continue
		}

		if knownTracker(host, path) {
			return true
		}

		remote = true
	}

	return remote && tinyBox(n.Attr)
}

// imageURLs are the addresses an element loads from its attributes keys
// (xlink:href is an href), each of a srcset's among them.
func imageURLs(n *html.Node, keys []string) []string {
	var out []string
	for _, at := range n.Attr {
		switch {
		case !slices.Contains(keys, at.Key):

		case at.Key == "srcset": // a comma in an address only cuts it short: its host and the start of its path stay
			out = append(out, strings.FieldsFunc(at.Val, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })...)

		default:
			out = append(out, at.Val)
		}
	}

	return out
}

// knownTracker tells whether trackerURLs has an address.
func knownTracker(host, path string) bool {
	return slices.ContainsFunc(trackerURLs, func(t struct{ host, path string }) bool {
		onHost := t.host == "" || host == t.host || strings.HasSuffix(host, "."+t.host) ||
			strings.HasSuffix(t.host, ".") && strings.HasPrefix(host, t.host)

		return onHost && strings.HasPrefix(path, t.path)
	})
}

// tinyBox tells whether attributes size an element a pixel at most each
// way, or one way with the other left to the image: a 600×1 line or a
// 1×20 spacer isn't one. Its inline style wins over width and height.
func tinyBox(attrs []html.Attribute) bool {
	attr, style := map[string]string{}, map[string]string{}
	for _, at := range attrs {
		switch at.Key {
		case "width", "height":
			attr[at.Key] = strings.TrimSpace(at.Val)

		case "style":
			for _, d := range strings.Split(at.Val, ";") {
				prop, val, _ := strings.Cut(d, ":")
				if prop = strings.ToLower(strings.TrimSpace(prop)); prop == "width" || prop == "height" {
					style[prop] = strings.TrimSpace(val)
				}
			}
		}
	}

	w, h := cmp.Or(style["width"], attr["width"]), cmp.Or(style["height"], attr["height"])

	return (tinySize(w) || tinySize(h)) && (w == "" || tinySize(w)) && (h == "" || tinySize(h))
}

// pixels are how many pixels a CSS absolute unit of length is, by its
// name; a number alone is in pixels.
var pixels = map[string]float64{"": 1, "px": 1, "in": 96, "cm": 96 / 2.54, "mm": 96 / 25.4, "q": 96 / 101.6, "pt": 96.0 / 72, "pc": 16}

// tinySize tells a CSS or HTML length of at most one pixel: "0", "1px",
// "0.01in", or 0 in any unit.
func tinySize(v string) bool {
	v = strings.TrimSpace(strings.TrimSuffix(strings.ToLower(v), "!important"))
	num := strings.TrimRight(v, "abcdefghijklmnopqrstuvwxyz%")
	n, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
	px, ok := pixels[v[len(num):]]

	return err == nil && (n == 0 || ok && n*px <= 1)
}

// trackers counts the images of HTML that tell the sender it was opened.
func trackers(src string) int {
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return 0
	}

	n := 0
	for d := range doc.Descendants() {
		if IsTracker(d) {
			n++
		}
	}

	return n
}

// withoutTrackers is HTML without its images that tell the sender it was
// opened, so a reply or a forward doesn't carry them on.
func withoutTrackers(src string) string {
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return src
	}

	var drop []*html.Node
	for d := range doc.Descendants() {
		if IsTracker(d) {
			drop = append(drop, d)
		}
	}

	if len(drop) == 0 {
		return src
	}

	for _, d := range drop {
		d.Parent.RemoveChild(d)
	}

	var b strings.Builder
	html.Render(&b, doc)

	return b.String()
}
