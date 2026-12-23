// Package browser opens URLs in the user's web browser.
package browser

import (
	"os/exec"
	"runtime"
	"strings"
)

// Open tries the platform's opener (xdg-open on Linux, open on macOS).
// Callers should also show the URL, in case it fails.
func Open(url string) error {
	cmd := "xdg-open"
	if runtime.GOOS == "darwin" {
		cmd = "open"
	}
	return exec.Command(cmd, url).Start()
}

// policy keeps a mail's page to what mail may do: no scripts, frames or forms;
// pictures, styles and fonts load as the mail asks (as in Gmail).
const policy = `<meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'none'; ` +
	`img-src * data:; style-src * 'unsafe-inline'; font-src * data:; form-action 'none'; base-uri 'none'">`

// Page makes an HTML mail safe to open from a file: the policy comes before
// everything in it but the doctype it starts with (without which it would show
// in quirks mode), so it holds before anything else is read, and so does the
// charset (the text was already decoded to UTF-8). Any other place in the
// mail could be one the policy does nothing in: a comment, or after a script.
func Page(html string) string {
	html = strings.TrimLeft(html, " \t\r\n\f\ufeff")
	at, doctype := 0, "<!doctype"
	if len(html) >= len(doctype) && strings.EqualFold(html[:len(doctype)], doctype) {
		at = strings.IndexByte(html, '>') + 1
	}
	return html[:at] + policy + html[at:]
}
