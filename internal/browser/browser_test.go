package browser_test

import (
	"strings"
	"testing"

	"github.com/jabiOP/climail/internal/browser"
)

func TestPage_BlocksScriptsAndSetsTheCharsetFirst(t *testing.T) {
	tests := []struct{ name, html, before string }{
		{"in its head", `<!DOCTYPE html><html><head lang="en"><meta charset="iso-8859-1"><title>x</title></head><body>Hi</body></html>`,
			`<meta charset="iso-8859-1">`},
		{"in its HEAD", `<HTML><HEAD><TITLE>x</TITLE></HEAD><BODY>Hi</BODY></HTML>`, `<TITLE>`},
		{"no head", `<div dir="ltr">Hi</div>`, `<div dir="ltr">`},
	}
	for _, tt := range tests {
		got := browser.Page(tt.html)
		csp := strings.Index(got, `http-equiv="Content-Security-Policy"`)
		charset := strings.Index(got, `<meta charset="utf-8">`)
		if csp < 0 || charset < 0 || !strings.Contains(got, "script-src 'none'") {
			t.Errorf("%s: no policy or charset:\n%s", tt.name, got)
			continue
		}
		if at := strings.Index(got, tt.before); charset > at || csp > at {
			t.Errorf("%s: the policy and charset come after %s:\n%s", tt.name, tt.before, got)
		}
		if strings.Contains(tt.html, "<!DOCTYPE") && !strings.HasPrefix(got, "<!DOCTYPE") {
			t.Errorf("%s: the doctype must stay first (else quirks mode):\n%s", tt.name, got)
		}
	}
}

// A mail can put the tag the policy goes after where the policy does
// nothing: in a comment, or after a script.
func TestPage_PolicyCannotBeSidestepped(t *testing.T) {
	for _, html := range []string{
		`<!-- <head> --><script>evil()</script>`,
		`<script>evil()</script><head></head>`,
		`<script>evil()</script><!doctype html>`,
		"<p title='\xff\xff\xff\xff\xff\xff\xff\xff'></p><script>evil()</script><head>",
		`<!-- --><!doctype html><script>evil()</script>`,
	} {
		got := browser.Page(html)
		csp := strings.Index(got, `<meta http-equiv="Content-Security-Policy"`)
		if csp > strings.Index(got, "<script") || strings.Contains(got[:csp], "<!--") {
			t.Errorf("Page(%q) = %q", html, got)
		}
	}
}

func TestPage_InvalidUTF8DoesNotPanic(t *testing.T) {
	browser.Page(strings.Repeat("\xff", 100) + "<head>") // lower-casing it makes it longer
}
