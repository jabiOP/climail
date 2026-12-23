// Package compose turns what the user writes in their editor into a mail:
// draft templates for new mail, replies and forwards, the draft file format,
// and the MIME message Gmail sends.
package compose

import (
	"errors"
	"fmt"
	"net/mail"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jabiOP/climail/internal/model"
	"github.com/jabiOP/climail/internal/output"
)

// Draft is a mail being written. To, Cc and Bcc are as typed:
// "Maya <maya@example.com>, tom@example.com".
type Draft struct {
	Account     string // sent from this address
	To, Cc, Bcc string
	Subject     string
	Body        string
	Attach      []string // file paths
	Plain       bool     // send the body as typed; otherwise its Markdown is also sent formatted

	// A reply keeps these, so Gmail files it in the conversation.
	ThreadID, InReplyTo, References string

	// DraftID is the message ID of the Gmail draft this continues: saving
	// replaces that draft, sending removes it.
	DraftID string

	// Quoted is what a reply quotes or a forward includes, sent with its
	// original formatting while its text in Body is left as it was.
	Quoted Quoted

	// Signature is the sender's Gmail signature, sent with its own
	// formatting while its text in Body is left as it was.
	Signature Signature

	// From is the address it goes from when not the account's own: another
	// of its "Send mail as" addresses. In a parsed draft, From as typed: an
	// account or an address, which the service resolves.
	From string
}

// Quoted is the original of a reply or forward: Text as it is in the
// draft's body, and the HTML sent in its place (Gmail's quote, the
// original's own formatting inside).
type Quoted struct {
	Text, HTML string
	Inline     []Inline // the pictures its HTML shows, sent with it
}

// Signature is a Gmail signature: Text, the Markdown in the body under
// "-- ", and its HTML as set in Gmail.
type Signature struct {
	Text, HTML string
}

// Inline is a picture an HTML part shows ("cid:" ContentID), from a file.
type Inline struct {
	ContentID, Path string
}

// Sender is the address the draft goes from.
func (d Draft) Sender() string {
	if d.From != "" {
		return d.From
	}
	return d.Account
}

// ReplyTarget is the message a reply answers: the conversation's latest
// from someone else, else its latest sent. sendAs are the account's other
// addresses.
func ReplyTarget(t model.Thread, account string, sendAs ...string) model.Message {
	for i := len(t.Messages) - 1; i >= 0; i-- {
		if !mine(t.Messages[i].From.Email, account, sendAs) {
			return t.Messages[i]
		}
	}
	return Finished(t.Messages)[len(Finished(t.Messages))-1]
}

// Finished are a conversation's messages without its unsent drafts; just
// drafts, as they are.
func Finished(msgs []model.Message) []model.Message {
	out := slices.DeleteFunc(slices.Clone(msgs), func(m model.Message) bool { return m.Has(model.Draft) })
	if len(out) == 0 {
		return msgs
	}
	return out
}

// Reply drafts a reply to orig, one of the conversation's messages (usually
// its ReplyTarget), quoting it; all replies to everyone on it. sendAs are
// the addresses the account sends from, the default first: the reply goes
// from the one orig was sent to, else the default, as Gmail does.
func Reply(t model.Thread, orig model.Message, account string, all bool, now time.Time, sendAs ...string) Draft {
	var to, cc []model.Address
	switch {
	case mine(orig.From.Email, account, sendAs): // replying to my own message: to its recipients
		to = orig.To
	case len(orig.ReplyTo) > 0:
		to = orig.ReplyTo
	default:
		to = []model.Address{orig.From}
	}
	if all {
		to = append(to, orig.To...)
		cc = orig.Cc
	}
	from := ""
	if len(sendAs) > 0 {
		from = sendAs[0]
	}
	for _, a := range slices.Concat(orig.To, orig.Cc, orig.Bcc, []model.Address{orig.From}) {
		if mine(a.Email, account, sendAs) {
			from = a.Email
			break
		}
	}
	if strings.EqualFold(from, account) {
		from = ""
	}
	to = others(to, account, sendAs, nil)
	cc = others(cc, account, sendAs, to)
	if len(to) == 0 && len(cc) == 0 { // a note to myself
		to = []model.Address{orig.From}
	}
	attr := fmt.Sprintf("On %s, %s wrote:", output.MessageDate(orig.Date, now), orig.From)
	text := attr + "\n" + quote(orig.Body)
	return Draft{
		Account: account, From: from, To: recipients(to), Cc: recipients(cc),
		Subject:  prefixed("Re: ", orig.Subject),
		Body:     "\n\n" + text,
		ThreadID: t.ID, InReplyTo: orig.MessageID,
		References: strings.TrimSpace(orig.References + " " + orig.MessageID),
		Quoted:     quoted(text, attr, gmailQuote+originalHTML(orig)+"</blockquote>"),
	}
}

// Forward drafts a forward of messages of a conversation, oldest first:
// one, or all of it (Gmail's "Forward all"), each under its own header.
// attach are their attachments, downloaded, to send along.
func Forward(origs []model.Message, account string, attach []string, now time.Time) Draft {
	var texts, htmls []string
	for _, orig := range origs {
		header := fmt.Sprintf("---------- Forwarded message ---------\nFrom: %s\nDate: %s\nSubject: %s\nTo: %s\n",
			orig.From, output.MessageDate(orig.Date, now), orig.Subject, addresses(orig.To))
		if len(orig.Cc) > 0 {
			header += "Cc: " + addresses(orig.Cc) + "\n"
		}
		text := header + "\n" + strings.TrimRight(orig.Body, "\n") + "\n"
		texts, htmls = append(texts, text), append(htmls, quoted(text, header, "<br><br>"+originalHTML(orig)).HTML)
	}
	text := strings.Join(texts, "\n")
	return Draft{Account: account, Subject: prefixed("Fwd: ", origs[0].Subject), Attach: attach,
		Body: "\n\n" + text, Quoted: Quoted{Text: text, HTML: strings.Join(htmls, "<br><br>")}}
}

// WithSignature adds sig (Markdown) under the line where the message is
// written, after a "-- " line, above what's quoted or forwarded (Gmail's
// place for it).
func WithSignature(d Draft, sig string) Draft {
	if sig = strings.TrimSpace(sig); sig != "" {
		d.Body = "\n\n-- \n" + sig + "\n" + strings.TrimPrefix(d.Body, "\n")
	}
	return d
}

// WithGmailSignature adds a signature set in Gmail (HTML), as Markdown
// (see WithSignature); sent, it keeps its own formatting unless changed.
func WithGmailSignature(d Draft, html string) Draft {
	md := signatureText(html)
	if md == "" {
		return d
	}
	d = WithSignature(d, md)
	d.Signature = Signature{Text: md, HTML: html}
	return d
}

// signatureText is a Gmail signature as Markdown; one that's only a
// picture is "[image]" (as Gmail writes pictures in plain text), so it's
// there to keep or delete.
func signatureText(html string) string {
	md, _ := MarkdownFromHTML(html)
	if md = strings.TrimSpace(md); md == "" && strings.Contains(strings.ToLower(html), "<img") {
		return "[image]"
	}
	return md
}

// FromDraft continues a draft saved in Gmail, its formatting as Markdown
// (see DraftBody). attach are its attachments, downloaded.
func FromDraft(m model.Message, account string, attach []string) Draft {
	body, _ := DraftBody(m)
	sig, q, ok := formattedIn(m)
	if !ok {
		_, sig, q, _, _ = gmailParts(m.HTML)
	}
	var files []string
	for i, path := range attach { // the pictures the quote shows stay inline
		if i < len(m.Attachments) && m.Attachments[i].ContentID != "" && model.ShowsInline(q.HTML, m.Attachments[i].ContentID) {
			q.Inline = append(q.Inline, Inline{ContentID: m.Attachments[i].ContentID, Path: path})
		} else {
			files = append(files, path)
		}
	}
	d := Draft{Account: account, To: recipients(m.To), Cc: recipients(m.Cc), Bcc: recipients(m.Bcc), Subject: m.Subject,
		Body: body, Attach: files, DraftID: m.ID, InReplyTo: m.InReplyTo, References: m.References, Quoted: q, Signature: sig}
	if m.From.Email != "" && !strings.EqualFold(m.From.Email, account) { // written to go from another of its addresses
		d.From = m.From.Email
	}
	if d.InReplyTo != "" || d.References != "" { // a reply: it goes in the conversation
		d.ThreadID = m.ThreadID
	}
	return d
}

// mine says whether email is one of the account's addresses.
func mine(email, account string, sendAs []string) bool {
	return strings.EqualFold(email, account) || slices.ContainsFunc(sendAs, func(a string) bool { return strings.EqualFold(a, email) })
}

// others drops the account itself and addresses already in skip, and duplicates.
func others(as []model.Address, account string, sendAs []string, skip []model.Address) []model.Address {
	var out []model.Address
	for _, a := range as {
		seen := func(b model.Address) bool { return strings.EqualFold(a.Email, b.Email) }
		if !mine(a.Email, account, sendAs) && !slices.ContainsFunc(skip, seen) && !slices.ContainsFunc(out, seen) {
			out = append(out, a)
		}
	}
	return out
}

// addresses are as shown, in a forward's header.
func addresses(as []model.Address) string { return output.Addresses(as) }

// recipients are addresses as a draft's To, Cc or Bcc, which Parse reads back.
func recipients(as []model.Address) string {
	out := make([]string, len(as))
	for i, a := range as {
		out[i] = formatAddress(a)
	}
	return strings.Join(out, ", ")
}

// prefixed adds "Re: " or "Fwd: " unless the subject already starts with it.
func prefixed(prefix, subject string) string {
	if strings.HasPrefix(strings.ToLower(subject), strings.ToLower(prefix)) {
		return subject
	}
	return prefix + subject
}

func quote(body string) string {
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, ">") {
			lines[i] = ">" + l
		} else {
			lines[i] = "> " + l
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// oneLine keeps a header on its line: what a mail put after a line break
// would be read as headers of its own ("Bcc: …").
var oneLine = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

// Text is the draft as the file the user edits: headers, From first, a blank line, the body.
func (d Draft) Text() string {
	var b strings.Builder
	for _, h := range [][2]string{{"From", d.Sender()}, {"To", d.To}, {"Cc", d.Cc}, {"Bcc", d.Bcc}, {"Subject", d.Subject}} {
		fmt.Fprintf(&b, "%s: %s\n", h[0], oneLine.Replace(h[1]))
	}
	if len(d.Attach) == 0 {
		b.WriteString("Attach: \n")
	}
	for _, a := range d.Attach {
		fmt.Fprintf(&b, "Attach: %s\n", a)
	}
	b.WriteString("\n" + d.Body)
	return b.String()
}

// Parse reads an edited draft file. base gives what the file doesn't hold:
// how a reply is threaded, and the account when there's no From. From is as
// typed (an account's address or its start); a reply, or a draft continued,
// stays in its account.
func Parse(text string, base Draft) (Draft, error) {
	d := Draft{Account: base.Account, ThreadID: base.ThreadID, InReplyTo: base.InReplyTo, References: base.References,
		DraftID: base.DraftID, Quoted: base.Quoted, Signature: base.Signature}
	head, body, _ := strings.Cut(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n")
	for _, line := range strings.Split(head, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return Draft{}, fmt.Errorf("the headers at the top need a blank line after them (%q isn't a header)", line)
		}
		value = strings.TrimSpace(value)
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "from":
			if !strings.EqualFold(value, d.Account) {
				d.From = value
			}
		case "to":
			d.To = joined(d.To, value)
		case "cc":
			d.Cc = joined(d.Cc, value)
		case "bcc":
			d.Bcc = joined(d.Bcc, value)
		case "subject":
			d.Subject = value
		case "attach":
			if value != "" {
				d.Attach = append(d.Attach, value)
			}
		default:
			return Draft{}, fmt.Errorf("unknown header %q (use From, To, Cc, Bcc, Subject or Attach)", name)
		}
	}
	d.Body = strings.TrimRight(body, " \t\n") + "\n"
	return d, nil
}

// joined adds a second To, Cc or Bcc line's recipients to the first's.
func joined(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return strings.TrimRight(a, ", ") + ", " + b
}

// Check finds what would stop the draft from being sent.
func (d Draft) Check() error {
	n := 0
	for name, list := range map[string]string{"To": d.To, "Cc": d.Cc, "Bcc": d.Bcc} {
		as, err := parseList(list)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		n += len(as)
	}
	if n == 0 {
		return errors.New("no recipients: fill in To")
	}
	for _, path := range d.Attach {
		if _, err := os.Stat(expandHome(path)); err != nil {
			return fmt.Errorf("can't attach %s: %w", path, err)
		}
	}
	return nil
}

func parseList(s string) ([]*mail.Address, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	as, err := mail.ParseAddressList(s)
	if err != nil {
		return nil, fmt.Errorf("can't read %q as addresses: %w", s, err)
	}
	return as, nil
}

func expandHome(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return path
}

// Summary says what is about to be sent: "“Re: Plan” to Maya Chen, tom"
// (just "“Re: Plan”" for a draft without recipients).
func (d Draft) Summary() string {
	var names []string
	for _, list := range []string{d.To, d.Cc, d.Bcc} {
		as, _ := parseList(list)
		for _, a := range as {
			names = append(names, model.Address{Name: a.Name, Email: a.Address}.Short())
		}
	}
	s := fmt.Sprintf("“%s”", output.Subject(d.Subject))
	if len(names) > 0 {
		s += " to " + strings.Join(names, ", ")
	}
	if n := len(d.Attach); n > 0 {
		s += fmt.Sprintf(" (%d attached)", n)
	}
	return s
}

// StartLine is the line the editor should open on: the body's first, when
// the recipients are already there (a reply, a draft continued); 0, the top,
// when To is still to be written.
func StartLine(d Draft) int {
	if d.To == "" {
		return 0
	}
	head, _, _ := strings.Cut(d.Text(), "\n\n")
	return strings.Count(head, "\n") + 3 // the headers, the blank line after them, then the body
}

// EditorCmd opens path in the user's editor: $VISUAL, else $EDITOR, else vi.
// The variable may hold arguments ("code --wait"). With line (from 1), it
// opens there, in the editors known to take a line.
func EditorCmd(path string, line int) *exec.Cmd {
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	args := strings.Fields(editor)
	if len(args) == 0 {
		args = []string{"vi"}
	}
	if line > 0 {
		switch filepath.Base(args[0]) {
		case "vi", "vim", "nvim", "nano", "emacs", "emacsclient", "micro", "kak", "mg":
			args = append(args, fmt.Sprintf("+%d", line))
		case "hx", "helix":
			path = fmt.Sprintf("%s:%d", path, line)
		}
	}
	return exec.Command(args[0], append(args[1:], path)...)
}

// WriteDraft saves a draft's text in dir, private to the user, and returns
// its path. The .eml name makes editors treat it as mail.
func WriteDraft(dir string, d Draft, now time.Time) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "draft-"+now.Format("20060102-150405.000")+".eml")
	return path, os.WriteFile(path, []byte(d.Text()), 0o600)
}

// Resolve replaces each recipient typed without an @ ("maya") with the one
// person lookup finds for it. A name that matches no one, or several, is an
// error that lists who it could be.
func Resolve(d Draft, lookup func(query string) []model.Address) (Draft, error) {
	return resolve(d, lookup, true)
}

// ResolveWhatCan is Resolve for a draft being kept: names that match no
// one, or several, stay as typed.
func ResolveWhatCan(d Draft, lookup func(query string) []model.Address) Draft {
	d, _ = resolve(d, lookup, false)
	return d
}

func resolve(d Draft, lookup func(query string) []model.Address, strict bool) (Draft, error) {
	for _, h := range []struct {
		name string
		list *string
	}{{"To", &d.To}, {"Cc", &d.Cc}, {"Bcc", &d.Bcc}} {
		parts := splitRecipients(*h.list)
		changed := false
		for i, p := range parts {
			if strings.Contains(p, "@") {
				continue
			}
			a, err := pick(p, lookup(p))
			if err != nil && !strict {
				continue
			}
			if err != nil {
				return Draft{}, fmt.Errorf("%s: %w", h.name, err)
			}
			parts[i], changed = formatAddress(a), true
		}
		if changed {
			*h.list = strings.Join(parts, ", ")
		}
	}
	return d, nil
}

// pick chooses the one match for query; with several, one whose name,
// address or the part before its @ is exactly query.
func pick(query string, matches []model.Address) (model.Address, error) {
	if len(matches) == 1 {
		return matches[0], nil
	}
	for _, a := range matches {
		local, _, _ := strings.Cut(a.Email, "@")
		if strings.EqualFold(a.Name, query) || strings.EqualFold(a.Email, query) || strings.EqualFold(local, query) {
			return a, nil
		}
	}
	if len(matches) == 0 {
		return model.Address{}, fmt.Errorf("no one matches %q (write the address)", query)
	}
	var names []string
	for _, a := range matches[:min(len(matches), 4)] {
		names = append(names, a.String())
	}
	more := ""
	if len(matches) > 4 {
		more = fmt.Sprintf(" and %d more", len(matches)-4)
	}
	return model.Address{}, fmt.Errorf("%q could be %s%s: write more of it", query, strings.Join(names, ", "), more)
}

// formatAddress writes an address the way Parse reads it back, quoting
// names with characters that would split it.
func formatAddress(a model.Address) string {
	a.Name = strings.Join(strings.Fields(output.Clean(a.Name)), " ")
	if strings.ContainsAny(a.Name, `,;:<>@"()[]\.`) {
		a.Name = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(a.Name) + `"`
	}
	return a.String()
}

// splitRecipients splits a header's recipients at commas outside quotes and
// angle brackets, trimmed, empty ones dropped.
func splitRecipients(s string) []string {
	var parts []string
	var cur strings.Builder
	quoted, angled, escaped := false, false, false
	flush := func() {
		if p := strings.TrimSpace(cur.String()); p != "" {
			parts = append(parts, p)
		}
		cur.Reset()
	}
	for _, r := range s {
		switch {
		case escaped:
			escaped = false
		case r == '\\' && quoted:
			escaped = true
		case r == '"':
			quoted = !quoted
		case r == '<' && !quoted:
			angled = true
		case r == '>' && !quoted:
			angled = false
		case r == ',' && !quoted && !angled:
			flush()
			continue
		}
		cur.WriteRune(r)
	}
	flush()
	return parts
}
