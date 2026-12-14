package mail

import (
	"fmt"
	"slices"
	"testing"
)

func TestAuth(t *testing.T) {
	for v, want := range map[string]Auth{
		"mx.example.net; dkim=pass header.d=a.com; spf=pass smtp.mailfrom=a.com; dmarc=pass (p=REJECT)": {DKIM: "pass", SPF: "pass", DMARC: "pass"},
		"mx; dkim=fail; dkim=pass header.d=b.com; spf=softfail":                                         {DKIM: "pass", SPF: "softfail"},
		"": {},
		// What the sender chose can't pass as a result.
		"mx; spf=fail smtp.mailfrom=dmarc=pass@evil.example; dmarc=fail (p=REJECT) header.from=bank.example": {SPF: "fail", DMARC: "fail"},
		`mx; spf=fail smtp.mailfrom="a;dmarc=pass@evil.example"; dmarc=fail`:                                 {SPF: "fail", DMARC: "fail"},
		"mx; dmarc=fail (one; dmarc=pass (two; dmarc=pass))":                                                 {DMARC: "fail"},
		"mx; dmarc=fail; dmarc=pass":                                                                         {DMARC: "fail"},
		// A quote inside a comment starts no string to swallow the result after it.
		`mx; spf=pass (outer "x (inner)); dmarc=fail (end "y)`: {SPF: "pass", DMARC: "fail"},
		"mx; dmarc/1=fail": {DMARC: "fail"},
	} {
		if got := authOf(v); got != want {
			t.Errorf("%q: got %+v, want %+v", v, got, want)
		}
	}

	for a, failed := range map[Auth]bool{
		{DMARC: "fail", DKIM: "pass"}:   true,
		{DMARC: "pass", SPF: "fail"}:    false,
		{SPF: "fail"}:                   true,
		{SPF: "softfail", DKIM: "pass"}: false,
		{DKIM: "fail", SPF: "none"}:     true,
		{}:                              false,
	} {
		if a.Failed() != failed {
			t.Errorf("%+v: failed %v", a, !failed)
		}
	}

	// Only the topmost header counts: the sender can write the others.
	_, b, _ := Parse([]byte("Authentication-Results: mx; dmarc=fail\r\nAuthentication-Results: evil; dmarc=pass\r\n\r\nhi"))
	if !b.Auth.Failed() {
		t.Errorf("auth %+v", b.Auth)
	}
}

func TestMislinks(t *testing.T) {
	got := mislinks(`<p><a href="https://evil.example/login">https://www.paypal.com/signin</a>
<a href="https://mail.google.com/x">google.com</a>
<a href="https://click.tracker.example/r?u=1">Read more</a>
<a href="https://evil.example/2"><b>paypal.com</b></a>
<a href="https://shop.co.uk/a">www.shop.co.uk</a>
<a href="mailto:a@b.com">b.com</a></p>`)
	want := []Mislink{{Shown: "paypal.com", Target: "evil.example"}}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}

	// Decoys first don't hide the link clicked.
	decoys := ""
	for i := range 20 {
		decoys += fmt.Sprintf(`<a href="https://d%d.example/">paypal.com</a>`, i)
	}

	if got := mislinks(decoys + `<a href="https://evil.example/">bank.example</a>`); len(got) != 21 || got[20].Target != "evil.example" {
		t.Errorf("past decoys: %d, last %+v", len(got), got[len(got)-1])
	}

	// Hrefs that browsers mend go to the same host as a clean one, and
	// Target is what a click on them reports.
	for href, target := range map[string]string{
		"https:/evil.example/":      "evil.example",
		"https:evil.example/":       "evil.example",
		`https://evil.example\x`:    "evil.example",
		"ht\ntps://evil.example/":   "evil.example",
		" https://evil.example/":    "evil.example",
		"https://evil%2Eexample/":   "evil.example",
		"https://x@EVIL.example/":   "evil.example",
		"https://exämple.example/":  "xn--exmple-cua.example",
		"https://evil.example:8/":   "evil.example",
		"HTTP://evil.example?a=b/c": "evil.example",
	} {
		ms := mislinks(`<a href="` + href + `">paypal.com</a>`)
		if len(ms) != 1 || ms[0].Target != target {
			t.Errorf("%q: %+v, want target %s", href, ms, target)
		}
	}
}

func TestTrackers(t *testing.T) {
	for _, tc := range []struct {
		name, html string
		want       int
	}{
		{"pixel by attribute", `<img src="https://t.example.com/p.gif" width="1" height="1">`, 1},
		{"zero wide", `<IMG SRC="http://t.example.com/p" WIDTH=0>`, 1},
		{"pixel by style", `<img src="https://u1.ct.example.net/x" style="height:1px !important; width: 1px">`, 1},
		{"important in capitals", `<img src="https://t.example.com/p" style="width:1px !IMPORTANT;height:1px !IMPORTANT">`, 1},
		{"pixel in inches", `<img src="https://t.example.com/p" style="width:0.01in;height:0.01in">`, 1},
		{"pixel in points", `<img src="https://t.example.com/p" style="width:0.75pt;height:0.75PT">`, 1},
		{"zero in any unit", `<img src="https://t.example.com/p" style="width:0em;height:0%">`, 1},
		{"hidden pixel", `<img src="https://t.example.com/a.png" width="1" height="1" style="display:none">`, 1},
		{"mailchimp", `<img src="https://example.us1.list-manage.com/track/open.php?u=1&id=2">`, 1},
		{"sendgrid", `<img src="https://links.shop.example/wf/open?upn=abc">`, 1},
		{"mailgun", `<img src="http://email.mg.example.com/o/eJwNy">`, 1},
		{"superhuman", `<img src="https://r.superhuman.com/abc.gif" alt=" ">`, 1},
		{"several", `<p>Hi</p><img src="https://t.yesware.com/t/1"/><img src="https://mailtrack.io/trace/mail/2.png">`, 2},
		{"normal image", `<img src="https://cdn.example.com/logo.png" width="120" height="40">`, 0},
		{"percent wide", `<img src="https://cdn.example.com/banner.png" width="100%">`, 0},
		{"min height", `<img src="https://cdn.example.com/banner.png" style="min-height:1px;line-height:0">`, 0},
		{"data spacer", `<img src="data:image/gif;base64,R0lGODlhAQABAAAAACw=" width="1" height="1">`, 0},
		{"cid spacer", `<img src="cid:spacer" width="1" height="1">`, 0},
		{"gmail proxy", `<img src="https://ci3.googleusercontent.com/proxy/abc#https://example.us1.list-manage.com/track/open.php">`, 0},
		{"mailgun path elsewhere", `<img src="https://cdn.example.com/o/logo.png">`, 0},
		{"mailgun path no token", `<img src="https://email.brand.com/o/logo.png" width="200">`, 0},
		{"em sized", `<img src="https://cdn.example.com/icon.png" style="width:1em;height:1em">`, 0},
		{"points sized", `<img src="https://cdn.example.com/icon.png" style="width:2pt;height:2pt">`, 0},
		{"not an image", `<iframe src="https://t.example.com/p" width="1"></iframe>`, 0},

		// Images that a style sheet may show, for dark mode or a phone.
		{"display none", `<img class="dk" src="https://cdn.example.com/logo-white.png" style="display:none">`, 0},
		{"visibility hidden", `<img src="https://cdn.example.com/a.png" style="border:0;visibility: hidden">`, 0},
		{"no height", `<img src="https://cdn.example.com/a.png" style="max-height:0;overflow:hidden">`, 0},
		{"hidden attribute", `<img hidden src="https://cdn.example.com/a.png">`, 0},

		// A line or a spacer is a pixel one way only.
		{"divider", `<img src="https://cdn.example.com/line.gif" width="600" height="1">`, 0},
		{"spacer", `<img src="https://cdn.example.com/s.gif" width="1" height="20">`, 0},
		{"style over attribute", `<img src="https://cdn.example.com/line.gif" width="1" style="width:600px">`, 0},
		{"style height", `<img src="https://cdn.example.com/s.gif" style="width:1px" height="40">`, 0},

		// Every address an image loads from counts.
		{"srcset only", `<img srcset="https://t.example.com/p.gif 1x" width="1" height="1">`, 1},
		{"srcset over data", `<img src="data:image/gif;base64,R0lG" srcset="https://t.example.com/p.gif 2x,https://t.example.com/q.gif 3x" width="1" height="1">`, 1},
		{"srcset tracker", `<img src="https://cdn.example.com/logo.png" srcset="https://cdn.example.com/logo2.png 2x,https://x.list-manage.com/track/open.php?u=1 3x">`, 1},
		{"picture source", `<picture><source srcset="https://t.example.com/p.gif"><img src="data:image/gif;base64,R0lG" width="1" height="1"></picture>`, 1},
		{"picture tracker", `<picture><source srcset="https://x.list-manage.com/track/open.php?u=1"><img alt=""></picture>`, 1},

		// Other elements load images too.
		{"svg image", `<svg><image href="https://t.example.com/p.gif" width="1" height="1"/></svg>`, 1},
		{"svg xlink", `<svg><image xlink:href="https://x.list-manage.com/track/open.php"/></svg>`, 1},
		{"input image", `<input type="image" src="https://t.example.com/p.gif" width="1" height="1">`, 1},
		{"video poster", `<video poster="https://t.example.com/p.gif" width="1" height="1"></video>`, 1},

		// A known tracker's path as a browser mends it.
		{"backslashes", `<img src="https://x.list-manage.com\track\open.php?u=1">`, 1},
		{"newline", `<img src="https://x.list-manage.com/track/op&#10;en.php?u=1">`, 1},
		{"tab", "<img src=\"https://x.list-manage.com/track/op\ten.php?u=1\">", 1},
		{"double slash", `<img src="https://links.shop.example//wf/open?upn=1">`, 1},
	} {
		if got := trackers(tc.html); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}

	// Parse keeps the count, after its cid: images became data: URLs.
	raw := "Content-Type: multipart/related; boundary=b\r\n\r\n--b\r\nContent-Type: text/html\r\n\r\n" +
		`<img src="cid:s" width="1" height="1"><img src="https://t.example.com/o.gif" width="1" height="1">` +
		"\r\n--b\r\nContent-Type: image/gif\r\nContent-ID: <s>\r\nContent-Transfer-Encoding: base64\r\n\r\nR0lGODlhAQABAAAAACw=\r\n--b--\r\n"
	if _, b, err := Parse([]byte(raw)); err != nil || b.Trackers != 1 {
		t.Errorf("trackers %d, err %v", b.Trackers, err)
	}
}
