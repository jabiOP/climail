package compose_test

import (
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/jabiOP/climail/internal/compose"
	"github.com/jabiOP/climail/internal/model"
)

const me = "me@x.com"

var now = time.Date(2026, 11, 20, 15, 0, 0, 0, time.UTC)

var (
	alice = model.Address{Name: "Alice", Email: "alice@x.com"}
	bob   = model.Address{Email: "bob@x.com"}
	carol = model.Address{Name: "Carol", Email: "carol@x.com"}
	self  = model.Address{Email: me}
)

func thread(msgs ...model.Message) model.Thread {
	return model.Thread{Account: me, ID: "t1", Messages: msgs}
}

func TestReply_ToSenderQuoted(t *testing.T) {
	orig := model.Message{From: alice, To: []model.Address{self, bob}, Cc: []model.Address{carol}, Subject: "Plan",
		Body: "Line one\n> older", MessageID: "<a@x>", References: "<z@x>", Date: now.Add(-time.Hour)}

	d := reply(thread(orig), me, false, now)

	want := compose.Draft{Account: me, To: "Alice <alice@x.com>", Subject: "Re: Plan", ThreadID: "t1",
		InReplyTo: "<a@x>", References: "<z@x> <a@x>",
		Body: "\n\nOn Fri 20 Nov 14:00, Alice <alice@x.com> wrote:\n> Line one\n>> older\n"}
	if diff := cmp.Diff(want, d, cmpopts.IgnoreFields(compose.Draft{}, "Quoted")); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestReply_AllSkipsMeAndDuplicates(t *testing.T) {
	orig := model.Message{From: alice, To: []model.Address{self, bob, alice}, Cc: []model.Address{carol, bob}, Subject: "Re: Plan"}

	d := reply(thread(orig), me, true, now)

	if d.To != "Alice <alice@x.com>, bob@x.com" || d.Cc != "Carol <carol@x.com>" || d.Subject != "Re: Plan" {
		t.Errorf("To %q, Cc %q, Subject %q", d.To, d.Cc, d.Subject)
	}
}

func TestReply_SkipsMyOwnLatestMessage(t *testing.T) {
	d := reply(thread(
		model.Message{From: alice, To: []model.Address{self}, Subject: "Plan"},
		model.Message{From: self, To: []model.Address{alice}, Subject: "Re: Plan"},
	), me, false, now)

	if d.To != "Alice <alice@x.com>" {
		t.Errorf("To = %q", d.To)
	}
}

func TestReply_ToMyOwnMessageGoesToItsRecipients(t *testing.T) {
	d := reply(thread(model.Message{From: self, To: []model.Address{bob}, Subject: "Hi"}), me, false, now)

	if d.To != "bob@x.com" {
		t.Errorf("To = %q", d.To)
	}
}

func TestReply_UsesReplyTo(t *testing.T) {
	d := reply(thread(model.Message{From: alice, ReplyTo: []model.Address{bob}, Subject: "List"}), me, false, now)

	if d.To != "bob@x.com" {
		t.Errorf("To = %q", d.To)
	}
}

func TestForward(t *testing.T) {
	orig := model.Message{From: alice, To: []model.Address{self}, Subject: "Report", Body: "See attached.", Date: now}

	d := compose.Forward([]model.Message{orig}, me, []string{"/tmp/r.pdf"}, now)

	if d.Subject != "Fwd: Report" || d.To != "" || d.ThreadID != "" || len(d.Attach) != 1 {
		t.Errorf("draft = %+v", d)
	}
	if !strings.Contains(d.Body, "---------- Forwarded message ---------\nFrom: Alice <alice@x.com>") ||
		!strings.HasSuffix(d.Body, "\nSee attached.\n") {
		t.Errorf("body = %q", d.Body)
	}
}

func TestTextAndParse_RoundTrip(t *testing.T) {
	d := compose.Draft{Account: me, To: "a@x.com", Cc: "b@x.com", Subject: "Hi", Body: "Hello\n",
		Attach: []string{"/tmp/a", "/tmp/b"}, ThreadID: "t1", InReplyTo: "<a>", References: "<a>"}

	got, err := compose.Parse(d.Text(), compose.Draft{Account: me, ThreadID: "t1", InReplyTo: "<a>", References: "<a>"})

	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(d, got); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestText_SaysWhoItIsFrom(t *testing.T) {
	d := compose.Draft{Account: me, To: "a@x.com"}

	if !strings.HasPrefix(d.Text(), "From: "+me+"\nTo: a@x.com\n") {
		t.Errorf("Text() = %q, want From first", d.Text())
	}
	if alias := (compose.Draft{Account: me, From: "me@domain.com"}); !strings.HasPrefix(alias.Text(), "From: me@domain.com\n") {
		t.Errorf("Text() = %q, want the address it goes from", alias.Text())
	}
	// What From names is resolved later (an account, or an address one sends from).
	got, err := compose.Parse(strings.Replace(d.Text(), me, "other", 1), d)
	if err != nil || got.Account != me || got.From != "other" {
		t.Errorf("From edited: Account %q, From %q, %v", got.Account, got.From, err)
	}
	for _, text := range []string{strings.Replace(d.Text(), "From: "+me+"\n", "", 1), strings.Replace(d.Text(), me, "ME@x.com", 1)} {
		if got, err := compose.Parse(text, d); err != nil || got.Account != me || got.From != "" {
			t.Errorf("no From, or the account's own: Account %q, From %q, %v", got.Account, got.From, err)
		}
	}
}

func TestReply_FromTheAddressItWasSentTo(t *testing.T) {
	work := model.Address{Email: "me@domain.com"}
	toWork := model.Message{From: alice, To: []model.Address{work, bob}, Subject: "Plan"}
	toMe := model.Message{From: alice, To: []model.Address{self, bob}, Subject: "Plan"}

	d := compose.Reply(thread(toWork), toWork, me, true, now, "me@domain.com", me)
	if d.From != "me@domain.com" || d.To != "Alice <alice@x.com>, bob@x.com" {
		t.Errorf("From %q, To %q; want the alias it came to, and it left out of To", d.From, d.To)
	}
	if d := compose.Reply(thread(toMe), toMe, me, false, now, "me@domain.com", me); d.From != "" {
		t.Errorf("From %q; want the account's own, the address it came to", d.From)
	}
	other := model.Message{From: alice, To: []model.Address{bob}, Subject: "Plan"} // e.g. Bcc'd
	if d := compose.Reply(thread(other), other, me, false, now, "me@domain.com", me); d.From != "me@domain.com" {
		t.Errorf("From %q; want the default", d.From)
	}
}

func TestParse_Errors(t *testing.T) {
	for _, text := range []string{"To: a@x.com\nnot a header\n\nbody", "To: a@x.com\nFrm: b\n\nbody"} {
		if _, err := compose.Parse(text, compose.Draft{}); err == nil {
			t.Errorf("Parse(%q): want an error", text)
		}
	}
}

func TestCheck(t *testing.T) {
	tests := []struct {
		name string
		d    compose.Draft
		want string
	}{
		{"no recipients", compose.Draft{Subject: "x"}, "no recipients"},
		{"bad address", compose.Draft{To: "not an address"}, "To:"},
		{"missing attachment", compose.Draft{To: "a@x.com", Attach: []string{"/no/such/file"}}, "can't attach"},
	}
	for _, tt := range tests {
		if err := tt.d.Check(); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
}

func TestBuild_PlainText(t *testing.T) {
	d := compose.Draft{Account: me, To: "Zoë <zoe@x.com>", Bcc: "b@x.com", Subject: "Café ☕", Body: "Ça va?\n",
		InReplyTo: "<a@x>", References: "<a@x>"}

	raw, err := d.Build(now)
	if err != nil {
		t.Fatal(err)
	}

	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	to, _ := msg.Header.AddressList("To")
	if subject != "Café ☕" || to[0].Name != "Zoë" || msg.Header.Get("Bcc") != "<b@x.com>" ||
		msg.Header.Get("In-Reply-To") != "<a@x>" || msg.Header.Get("From") != me {
		t.Errorf("headers = %v (subject %q)", msg.Header, subject)
	}
	body, _ := io.ReadAll(msg.Body)
	if !strings.Contains(string(body), "=C3=87a va?") {
		t.Errorf("body not quoted-printable UTF-8: %q", body)
	}
}

func TestBuild_WithAttachment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.txt")
	os.WriteFile(path, []byte("attached text"), 0o600)
	d := compose.Draft{Account: me, To: "a@x.com", Subject: "Notes", Body: "See file.\n", Attach: []string{path}}

	raw, err := d.Build(now)
	if err != nil {
		t.Fatal(err)
	}

	msg, _ := mail.ReadMessage(strings.NewReader(string(raw)))
	_, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	r := multipart.NewReader(msg.Body, params["boundary"])
	r.NextPart() // the text
	part, err := r.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(part) // multipart decodes quoted-printable, not base64
	if part.FileName() != "notes.txt" || !strings.HasPrefix(string(data), "YXR0YWNoZWQgdGV4dA==") ||
		!strings.HasPrefix(part.Header.Get("Content-Type"), "text/plain") {
		t.Errorf("attachment %q = %q", part.FileName(), data)
	}
}

func TestSummary(t *testing.T) {
	d := compose.Draft{To: "Alice <a@x.com>, bob@x.com", Subject: "Hi", Attach: []string{"x"}}

	if got := d.Summary(); got != "“Hi” to Alice, bob (1 attached)" {
		t.Errorf("Summary = %q", got)
	}
}

func TestEditorCmd(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "code --wait")

	c := compose.EditorCmd("/tmp/d.eml", 0)

	if diff := cmp.Diff([]string{"code", "--wait", "/tmp/d.eml"}, c.Args); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestWithFrom_ReplacesOrAddsTheSender(t *testing.T) {
	me := model.Address{Name: "José Díaz", Email: "me@example.com"}
	cases := map[string]string{
		"From: me@example.com\r\nTo: b@x.com\r\n\r\nhi": "From: =?utf-8?q?Jos=C3=A9_D=C3=ADaz?= <me@example.com>\r\nTo: b@x.com\r\n\r\nhi",
		"To: b@x.com\r\n\r\nhi":                         "From: =?utf-8?q?Jos=C3=A9_D=C3=ADaz?= <me@example.com>\r\nTo: b@x.com\r\n\r\nhi",
	}
	for raw, want := range cases {
		if got := string(compose.WithFrom([]byte(raw), me)); got != want {
			t.Errorf("WithFrom(%q) = %q, want %q", raw, got, want)
		}
	}
	if got := string(compose.WithFrom([]byte("From: me@example.com\r\n\r\nhi"), model.Address{Email: "me@example.com"})); got != "From: me@example.com\r\n\r\nhi" {
		t.Errorf("without a name: %q", got)
	}
}

func TestResolve_TurnsShortNamesIntoAddresses(t *testing.T) {
	people := []model.Address{
		{Name: "Maya Chen", Email: "maya@work.example"},
		{Name: "Tom Okafor", Email: "tom@work.example"},
		{Name: "Tomás Ruiz", Email: "truiz@home.example"},
		{Name: "Chen, Wei", Email: "wei@x.example"},
	}
	lookup := func(q string) []model.Address {
		var out []model.Address
		for _, p := range people {
			if strings.Contains(strings.ToLower(p.Name+" "+p.Email), strings.ToLower(q)) {
				out = append(out, p)
			}
		}
		return out
	}
	d, err := compose.Resolve(compose.Draft{To: "maya, bob@x.com", Cc: "Tom", Bcc: "wei"}, lookup)
	if err != nil {
		t.Fatal(err)
	}
	want := compose.Draft{To: "Maya Chen <maya@work.example>, bob@x.com", Cc: "Tom Okafor <tom@work.example>",
		Bcc: `"Chen, Wei" <wei@x.example>`}
	if diff := cmp.Diff(want, d); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
	if err := d.Check(); err != nil {
		t.Errorf("resolved draft doesn't check: %v", err)
	}

	_, err = compose.Resolve(compose.Draft{To: "o"}, lookup)
	if err == nil || !strings.Contains(err.Error(), "Maya Chen <maya@work.example>") {
		t.Errorf("ambiguous: %v", err)
	}
	_, err = compose.Resolve(compose.Draft{Cc: "nobody"}, lookup)
	if err == nil || !strings.Contains(err.Error(), `Cc: no one matches "nobody"`) {
		t.Errorf("unknown: %v", err)
	}
	// A quoted name with a comma is one recipient, left alone.
	d, err = compose.Resolve(compose.Draft{To: `"Chen, Wei" <wei@x.example>`}, lookup)
	if err != nil || d.To != `"Chen, Wei" <wei@x.example>` {
		t.Errorf("quoted: %q, %v", d.To, err)
	}
}

func TestFromDraft_ContinuesAGmailDraft(t *testing.T) {
	reply := model.Message{ID: "d1", ThreadID: "t1", Subject: "Re: Plan", Body: "Half written\n",
		To: []model.Address{{Name: "Maya", Email: "maya@x.com"}}, Bcc: []model.Address{{Email: "boss@x.com"}},
		InReplyTo: "<m1@x>", References: "<m0@x> <m1@x>", Labels: []string{model.Draft}}

	d := compose.FromDraft(reply, me, []string{"/tmp/a.pdf"})

	want := compose.Draft{Account: me, To: "Maya <maya@x.com>", Bcc: "boss@x.com", Subject: "Re: Plan", Body: "Half written\n",
		Attach: []string{"/tmp/a.pdf"}, DraftID: "d1", ThreadID: "t1", InReplyTo: "<m1@x>", References: "<m0@x> <m1@x>"}
	if diff := cmp.Diff(want, d); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
	if back, err := compose.Parse(d.Text(), d); err != nil || !cmp.Equal(back, d) {
		t.Errorf("Parse(Text()) = %+v, %v", back, err)
	}

	// A new mail's draft is in a conversation of its own: sent, it starts one.
	if d := compose.FromDraft(model.Message{ID: "d2", ThreadID: "t2"}, me, nil); d.ThreadID != "" {
		t.Errorf("ThreadID = %q", d.ThreadID)
	}
}

func TestBuildDraft_TakesUnfinishedRecipients(t *testing.T) {
	raw, err := compose.Draft{Account: me, To: "maya, bob@x.com", Body: "todo\n"}.BuildDraft(now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "\r\nTo: maya, bob@x.com\r\n") {
		t.Errorf("raw:\n%s", raw)
	}
	if _, err := (compose.Draft{Account: me, Attach: []string{"/no/such/file"}}).BuildDraft(now); err == nil {
		t.Error("a missing attachment: want an error")
	}
}

// reply is compose.Reply to the conversation's ReplyTarget, as r does.
func reply(t model.Thread, account string, all bool, now time.Time) compose.Draft {
	return compose.Reply(t, compose.ReplyTarget(t, account), account, all, now)
}

// A reply opens the editor on the line to write on: the first of the body.
func TestStartLine_ReplyStartsAtTheMessage(t *testing.T) {
	reply := compose.Draft{Account: me, To: "a@x.com", Subject: "Re: Hi", Body: "\n\nOn …, A wrote:\n> hi\n"}

	line := compose.StartLine(reply)

	if lines := strings.Split(reply.Text(), "\n"); line != 8 || lines[line-2] != "" || lines[line-1] != "" {
		t.Errorf("line %d; want 8, the body's first (empty) line after the headers' blank one", line)
	}
	if n := compose.StartLine(compose.Draft{Account: me, Body: "\n"}); n != 0 {
		t.Errorf("a new mail starts at line %d, want 0 (the top, for To)", n)
	}
}

func TestEditorCmd_OpensAtTheLine(t *testing.T) {
	for _, tc := range []struct{ editor, want string }{
		{"vim", "vim +8 /d.eml"},
		{"nvim -u NONE", "nvim -u NONE +8 /d.eml"},
		{"/usr/bin/nano", "/usr/bin/nano +8 /d.eml"},
		{"hx", "hx /d.eml:8"},
		{"code --wait", "code --wait /d.eml"}, // unknown: as before
	} {
		t.Setenv("VISUAL", tc.editor)

		if got := strings.Join(compose.EditorCmd("/d.eml", 8).Args, " "); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.editor, got, tc.want)
		}
	}
	t.Setenv("VISUAL", "vim")
	if got := strings.Join(compose.EditorCmd("/d.eml", 0).Args, " "); got != "vim /d.eml" {
		t.Errorf("line 0: %q", got)
	}
}

func TestWithSignature_GoesUnderWhereYouWrite(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"new mail", "\n", "\n\n-- \nAlice Smith\nAcme\n"},
		{"reply", "\n\nOn Fri, Alice wrote:\n> hi\n", "\n\n-- \nAlice Smith\nAcme\n\nOn Fri, Alice wrote:\n> hi\n"},
	} {
		d := compose.WithSignature(compose.Draft{Body: tc.body}, "Alice Smith\nAcme")
		if d.Body != tc.want {
			t.Errorf("%s: body = %q, want %q", tc.name, d.Body, tc.want)
		}
	}
	if d := compose.WithSignature(compose.Draft{Body: "\n"}, ""); d.Body != "\n" {
		t.Errorf("no signature: body = %q", d.Body)
	}
}

func TestWithSignature_SentAsItsOwnLines(t *testing.T) {
	d := compose.WithSignature(compose.Draft{Body: "\n"}, "Alice Smith\nAcme")
	html, err := compose.HTML("Thanks!" + d.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, "<p>--<br>") || !strings.Contains(html, "Alice Smith<br>") {
		t.Errorf("HTML = %q", html)
	}
}

// htmlPart is the text/html part of a built mail ("" if none).
func htmlPart(t *testing.T, raw []byte) string {
	t.Helper()
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var walk func(ctype string, body io.Reader) string
	walk = func(ctype string, body io.Reader) string {
		media, params, _ := mime.ParseMediaType(ctype)
		if media == "text/html" {
			data, _ := io.ReadAll(body)
			return string(data)
		}
		if !strings.HasPrefix(media, "multipart/") {
			return ""
		}
		r := multipart.NewReader(body, params["boundary"])
		for {
			p, err := r.NextPart()
			if err != nil {
				return ""
			}
			if h := walk(p.Header.Get("Content-Type"), p); h != "" {
				return h
			}
		}
	}
	return walk(msg.Header.Get("Content-Type"), msg.Body)
}

func TestReply_SendsTheOriginalsFormatting(t *testing.T) {
	orig := model.Message{From: alice, To: []model.Address{self}, Subject: "Plan", Body: "Hi there\n-- \nAlice\n",
		HTML: `<html><head><style>.x{color:red}</style></head><body><div class="x"><b>Hi</b> there</div><img src="https://x/sig.png"></body></html>`,
		Date: now.Add(-time.Hour)}
	d := reply(thread(orig), me, false, now)
	d.To = "alice@x.com"

	edited, err := compose.Parse(strings.Replace(d.Text(), "\n\n\nOn ", "\n\nSounds good\n\nOn ", 1), d)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := edited.Build(now)
	if err != nil {
		t.Fatal(err)
	}

	html := htmlPart(t, raw)
	for _, want := range []string{"Sounds good", `<div class="gmail_quote">`, "Alice &lt;alice@x.com&gt; wrote:",
		`<style>.x{color:red}</style>`, `<div class="x"><b>Hi</b> there</div><img src="https://x/sig.png">`} {
		if !strings.Contains(html, want) {
			t.Errorf("HTML lacks %q:\n%s", want, html)
		}
	}
	if strings.Contains(html, "&gt; Hi there") || strings.Contains(html, "<body") {
		t.Errorf("HTML has the quoted text or a nested document:\n%s", html)
	}
}

func TestReply_QuoteEditedIsSentAsEdited(t *testing.T) {
	orig := model.Message{From: alice, Subject: "Plan", Body: "Keep this\nDrop this\n", HTML: "<b>Keep this</b><br>Drop this",
		Date: now.Add(-time.Hour)}
	d := reply(thread(orig), me, false, now)

	edited, _ := compose.Parse(strings.Replace(d.Text(), "> Drop this\n", "", 1), d)
	raw, err := edited.Build(now)
	if err != nil {
		t.Fatal(err)
	}

	if html := htmlPart(t, raw); strings.Contains(html, "Drop this") || strings.Contains(html, "<b>Keep this</b>") {
		t.Errorf("HTML:\n%s", html)
	}
}

func TestForward_SendsTheOriginalsFormatting(t *testing.T) {
	orig := model.Message{From: alice, To: []model.Address{self}, Subject: "Plan", Body: "Hi there\n",
		HTML: `<div style="color:blue">Hi there</div>`, Date: now.Add(-time.Hour)}
	d := compose.Forward([]model.Message{orig}, me, nil, now)
	d.To = "bob@x.com"

	raw, err := d.Build(now)
	if err != nil {
		t.Fatal(err)
	}

	html := htmlPart(t, raw)
	for _, want := range []string{"---------- Forwarded message ---------<br>", "From: Alice &lt;alice@x.com&gt;<br>",
		`<div style="color:blue">Hi there</div>`} {
		if !strings.Contains(html, want) {
			t.Errorf("HTML lacks %q:\n%s", want, html)
		}
	}
}

func TestFromDraft_KeepsTheQuotedFormatting(t *testing.T) {
	orig := model.Message{From: alice, Subject: "Plan", Body: "Hi there\n", HTML: "<i>Hi</i> there", Date: now.Add(-time.Hour)}
	d := reply(thread(orig), me, false, now)
	d.Body = "Half written\n" + d.Body
	raw, err := d.BuildDraft(now)
	if err != nil {
		t.Fatal(err)
	}
	saved := model.Message{ID: "d1", Body: d.Body, HTML: htmlPart(t, raw), Labels: []string{model.Draft}}

	if body, lossy := compose.DraftBody(saved); body != d.Body || lossy {
		t.Errorf("DraftBody = %q, lossy %v", body, lossy)
	}
	again, err := compose.FromDraft(saved, me, nil).BuildDraft(now)
	if err != nil {
		t.Fatal(err)
	}
	if html := htmlPart(t, again); !strings.Contains(html, "<i>Hi</i> there") || strings.Count(html, "gmail_quote\">") != 1 {
		t.Errorf("continued draft HTML:\n%s", html)
	}
}

func TestReply_SendsTheOriginalsPicturesInline(t *testing.T) {
	logo := filepath.Join(t.TempDir(), "logo.png")
	os.WriteFile(logo, []byte("png data"), 0o600)
	orig := model.Message{From: alice, Subject: "Plan", Body: "Hi\n", HTML: `Hi<img src="cid:ii_1">`, Date: now.Add(-time.Hour)}
	d := reply(thread(orig), me, false, now)
	d.Quoted.Inline = []compose.Inline{{ContentID: "ii_1", Path: logo}}

	raw, err := d.BuildDraft(now)
	if err != nil {
		t.Fatal(err)
	}

	msg, _ := mail.ReadMessage(strings.NewReader(string(raw)))
	media, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if media != "multipart/related" {
		t.Fatalf("Content-Type %q", msg.Header.Get("Content-Type"))
	}
	r := multipart.NewReader(msg.Body, params["boundary"])
	r.NextPart() // the text and HTML
	img, err := r.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if img.Header.Get("Content-ID") != "<ii_1>" || !strings.HasPrefix(img.Header.Get("Content-Disposition"), "inline") ||
		!strings.HasPrefix(img.Header.Get("Content-Type"), "image/png") {
		t.Errorf("picture headers %v", img.Header)
	}
	if !strings.Contains(htmlPart(t, raw), `<img src="cid:ii_1">`) {
		t.Errorf("HTML:\n%s", htmlPart(t, raw))
	}

	// Continued, the picture stays inline: it isn't an attachment.
	saved := model.Message{ID: "d1", Body: d.Body, HTML: htmlPart(t, raw), Labels: []string{model.Draft},
		Attachments: []model.Attachment{{Filename: "logo.png", ContentID: "ii_1"}}}
	again := compose.FromDraft(saved, me, []string{logo})
	if len(again.Attach) != 0 || len(again.Quoted.Inline) != 1 || again.Quoted.Inline[0] != (compose.Inline{ContentID: "ii_1", Path: logo}) {
		t.Errorf("continued: attach %v, inline %v", again.Attach, again.Quoted.Inline)
	}

	// The quote edited, the pictures aren't sent.
	edited, _ := compose.Parse(strings.Replace(d.Text(), "> Hi\n", "> Hello\n", 1), d)
	raw, _ = edited.BuildDraft(now)
	if strings.Contains(string(raw), "ii_1") {
		t.Errorf("edited quote still sends the picture:\n%s", raw)
	}
}

const gmailSig = `<div dir="ltr"><font color="#888">Alice Smith</font><br><img src="https://x/logo.png"></div>`

func TestWithGmailSignature_SentWithItsFormatting(t *testing.T) {
	d := compose.WithGmailSignature(compose.Draft{Account: me, To: "bob@x.com", Body: "\n"}, gmailSig)
	if !strings.Contains(d.Body, "-- \nAlice Smith\n") {
		t.Fatalf("body %q", d.Body)
	}

	edited, _ := compose.Parse(strings.Replace(d.Text(), "\n\n\n-- ", "\n\nHello\n\n-- ", 1), d)
	raw, err := edited.Build(now)
	if err != nil {
		t.Fatal(err)
	}

	html := htmlPart(t, raw)
	for _, want := range []string{"Hello", `<div dir="ltr" class="gmail_signature">` + gmailSig + "</div>"} {
		if !strings.Contains(html, want) {
			t.Errorf("HTML lacks %q:\n%s", want, html)
		}
	}
	if strings.Count(html, "Alice Smith") != 1 {
		t.Errorf("signature twice:\n%s", html)
	}

	// Changed in the editor, it's sent as changed.
	changed, _ := compose.Parse(strings.Replace(d.Text(), "Alice Smith", "Alice S.", 1), d)
	raw, _ = changed.Build(now)
	if html := htmlPart(t, raw); strings.Contains(html, "logo.png") || !strings.Contains(html, "Alice S.") {
		t.Errorf("changed signature:\n%s", html)
	}
}

func TestReplyWithGmailSignature_ContinuedKeepsBoth(t *testing.T) {
	orig := model.Message{From: alice, Subject: "Plan", Body: "Hi there\n", HTML: "<i>Hi</i> there", Date: now.Add(-time.Hour)}
	d := compose.WithGmailSignature(reply(thread(orig), me, false, now), gmailSig)
	d.Body = "Half written\n" + d.Body
	raw, err := d.BuildDraft(now)
	if err != nil {
		t.Fatal(err)
	}
	if html := htmlPart(t, raw); !strings.Contains(html, "gmail_signature\">"+gmailSig) || !strings.Contains(html, "<i>Hi</i> there") {
		t.Fatalf("HTML:\n%s", html)
	}
	saved := model.Message{ID: "d1", Body: d.Body, HTML: htmlPart(t, raw), Labels: []string{model.Draft}}

	if body, lossy := compose.DraftBody(saved); body != d.Body || lossy {
		t.Errorf("DraftBody = %q, lossy %v", body, lossy)
	}
	again, err := compose.FromDraft(saved, me, nil).BuildDraft(now)
	if err != nil {
		t.Fatal(err)
	}
	if html := htmlPart(t, again); html != htmlPart(t, raw) {
		t.Errorf("continued draft HTML:\n%s\nwant:\n%s", html, htmlPart(t, raw))
	}
}

func TestWithGmailSignature_OnlyAPicture(t *testing.T) {
	sig := `<div dir="ltr"><img width="420" src="https://x/logo.png"><br></div>`
	d := compose.WithGmailSignature(compose.Draft{Account: me, To: "bob@x.com", Body: "\n"}, sig)
	if !strings.Contains(d.Body, "-- \n[image]\n") {
		t.Fatalf("body %q", d.Body)
	}

	raw, err := d.Build(now)
	if err != nil {
		t.Fatal(err)
	}
	if html := htmlPart(t, raw); !strings.Contains(html, sig) || strings.Contains(html, "[image]") {
		t.Errorf("HTML:\n%s", html)
	}
}

func TestForward_AllTheConversation(t *testing.T) {
	first := model.Message{From: alice, To: []model.Address{self}, Subject: "Plan", Body: "First\n", HTML: "<b>First</b>",
		Date: now.Add(-2 * time.Hour)}
	second := model.Message{From: bob, To: []model.Address{alice}, Subject: "Re: Plan", Body: "Second\n", Date: now.Add(-time.Hour)}
	d := compose.Forward([]model.Message{first, second}, me, nil, now)
	d.To = "carol@x.com"

	if d.Subject != "Fwd: Plan" {
		t.Errorf("subject %q", d.Subject)
	}
	if i, j := strings.Index(d.Body, "From: Alice"), strings.Index(d.Body, "From: bob@x.com"); i < 0 || j < i ||
		strings.Count(d.Body, "---------- Forwarded message ---------") != 2 || !strings.Contains(d.Body, "First\n\n----------") {
		t.Errorf("body:\n%s", d.Body)
	}
	raw, err := d.Build(now)
	if err != nil {
		t.Fatal(err)
	}
	html := htmlPart(t, raw)
	if i, j := strings.Index(html, "<b>First</b>"), strings.Index(html, "Second"); i < 0 || j < i ||
		strings.Count(html, "---------- Forwarded message ---------<br>") != 2 {
		t.Errorf("HTML:\n%s", html)
	}
}

func TestReply_PlainOriginalsLinksStayLinks(t *testing.T) {
	orig := model.Message{From: alice, Subject: "Plan", Body: "See https://x.com/a?b=1&c=2. Or (http://y.org/p).\n", Date: now.Add(-time.Hour)}
	d := reply(thread(orig), me, false, now)
	d.To = "alice@x.com"

	raw, err := d.Build(now)
	if err != nil {
		t.Fatal(err)
	}

	html := htmlPart(t, raw)
	for _, want := range []string{`<a href="https://x.com/a?b=1&amp;c=2">https://x.com/a?b=1&amp;c=2</a>.`,
		`(<a href="http://y.org/p">http://y.org/p</a>).`} {
		if !strings.Contains(html, want) {
			t.Errorf("HTML lacks %q:\n%s", want, html)
		}
	}
}

// webDraft is a reply drafted in Gmail on the web: what was written, the signature and the quote, in Gmail's markup.
const webDraft = `<div dir="ltr">Sounds <b>good</b><br clear="all"><div><br></div><span class="gmail_signature_prefix">-- </span><br>` +
	`<div dir="ltr" class="gmail_signature" data-smartmail="gmail_signature"><div dir="ltr"><font color="#888">Alice</font><br>` +
	`<img src="https://x/logo.png"></div></div></div><br><div class="gmail_quote gmail_quote_container"><div dir="ltr" class="gmail_attr">` +
	`On Fri, Bob &lt;bob@x.com&gt; wrote:<br></div><blockquote class="gmail_quote" style="margin:0px 0px 0px 0.8ex">` +
	`<div dir="ltr"><table><tr><td>Old news</td></tr></table></div></blockquote></div>`

func TestFromDraft_WebDraftKeepsItsSignatureAndQuote(t *testing.T) {
	m := model.Message{ID: "d1", To: []model.Address{bob}, Subject: "Re: Plan", Body: "Sounds good\n-- \nAlice\n\nOn Fri, Bob wrote:\n> Old news\n",
		HTML: webDraft, Labels: []string{model.Draft}}

	body, lossy := compose.DraftBody(m)
	if lossy || !strings.HasPrefix(body, "Sounds **good**\n") || !strings.Contains(body, "\n-- \nAlice\n") ||
		!strings.Contains(body, "Old news") {
		t.Fatalf("lossy %v, body:\n%s", lossy, body)
	}

	d := compose.FromDraft(m, me, nil)
	edited, _ := compose.Parse(strings.Replace(d.Text(), "Sounds **good**", "Sounds **great**", 1), d)
	raw, err := edited.Build(now)
	if err != nil {
		t.Fatal(err)
	}
	html := htmlPart(t, raw)
	for _, want := range []string{"<strong>great</strong>", `<font color="#888">Alice</font><br><img src="https://x/logo.png">`,
		"<table><tr><td>Old news</td></tr></table>", "On Fri, Bob &lt;bob@x.com&gt; wrote:"} {
		if !strings.Contains(html, want) {
			t.Errorf("HTML lacks %q:\n%s", want, html)
		}
	}
	if strings.Count(html, "Old news") != 1 || strings.Count(html, "Alice") != 1 {
		t.Errorf("parts twice:\n%s", html)
	}
}

func TestFromDraft_WebDraftsOwnFormattingIsWhatsLost(t *testing.T) {
	m := model.Message{ID: "d1", Body: "x", HTML: `<div dir="ltr"><font color="red">Red</font></div><br>` +
		`<div class="gmail_quote"><blockquote class="gmail_quote"><table><tr><td>Old</td></tr></table></blockquote></div>`,
		Labels: []string{model.Draft}}

	if _, lossy := compose.DraftBody(m); !lossy {
		t.Error("lossy = false: the colour is dropped")
	}
	m.HTML = `<div dir="ltr">Plain</div><br><div class="gmail_quote"><blockquote class="gmail_quote"><font color="red">Old</font></blockquote></div>`
	if _, lossy := compose.DraftBody(m); lossy {
		t.Error("lossy = true: only the quote is formatted, and it's kept")
	}
}
