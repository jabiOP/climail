package compose_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/jabiOP/climail/internal/compose"
	"github.com/jabiOP/climail/internal/gmail"
	"github.com/jabiOP/climail/internal/model"
)

var when = time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)

// A mail can't add recipients to its reply.
func TestReply_MailCannotAddHeadersToTheDraft(t *testing.T) {
	orig := model.Message{ID: "m", From: model.Address{Name: "Eve\nBcc: spy@x.com", Email: "eve@x.com"}, To: []model.Address{{Email: "me@x.com"}},
		Subject: "Hi\nBcc: spy@x.com", Body: "x"}
	d := compose.Reply(model.Thread{ID: "t", Messages: []model.Message{orig}}, orig, "me@x.com", false, when)

	got, err := compose.Parse(d.Text(), d)

	if err != nil || got.Bcc != "" {
		t.Errorf("Bcc = %q, %v", got.Bcc, err)
	}
}

// Names with commas or quotes come back from the editor as one recipient.
func TestReply_NamesThatNeedQuoting(t *testing.T) {
	orig := model.Message{ID: "m", From: model.Address{Name: `Smith, John "JS"`, Email: "js@x.com"},
		Cc: []model.Address{{Name: "Doe, Jane (Sales)", Email: "jane@x.com"}}, Subject: "Hi", Body: "x"}
	d := compose.Reply(model.Thread{ID: "t", Messages: []model.Message{orig}}, orig, "me@x.com", true, when)

	got, err := compose.Parse(d.Text(), d)
	if err != nil {
		t.Fatal(err)
	}
	if err := got.Check(); err != nil {
		t.Error(err)
	}
	if s := got.Summary(); s != `“Re: Hi” to Smith, John "JS", Doe, Jane (Sales)` {
		t.Errorf("Summary = %s", s)
	}
}

func TestReply_ToMyselfHasARecipient(t *testing.T) {
	orig := model.Message{ID: "m", From: model.Address{Email: "me@x.com"}, To: []model.Address{{Email: "me@x.com"}}, Subject: "Note"}

	if d := compose.Reply(model.Thread{ID: "t", Messages: []model.Message{orig}}, orig, "me@x.com", true, when); d.To != "me@x.com" {
		t.Errorf("To = %q", d.To)
	}
}

func TestReplyTarget_NotMyUnsentDraft(t *testing.T) {
	sent := model.Message{ID: "sent", From: model.Address{Email: "me@x.com"}}
	draft := model.Message{ID: "draft", From: model.Address{Email: "me@x.com"}, Labels: []string{model.Draft}}

	if got := compose.ReplyTarget(model.Thread{Messages: []model.Message{sent, draft}}, "me@x.com"); got.ID != "sent" {
		t.Errorf("target = %s", got.ID)
	}
}

// Lower-casing can change a text's length: positions in one don't fit the other.
func TestReply_HTMLWithInvalidOrOddCharacters(t *testing.T) {
	for _, junk := range []string{strings.Repeat("\xff", 50), strings.Repeat("İ", 50), strings.Repeat("Ⱥ", 50)} {
		orig := model.Message{ID: "m", From: model.Address{Email: "a@x.com"}, HTML: "<html><head><title>" + junk + "</title></head><body><p>Hello</p></body></html>"}
		d := compose.Reply(model.Thread{ID: "t", Messages: []model.Message{orig}}, orig, "me@x.com", false, when)
		if !strings.Contains(d.Quoted.HTML, "<p>Hello</p></blockquote>") {
			t.Errorf("quoted %q", d.Quoted.HTML)
		}
	}
}

func TestParse_RecipientsOnSeveralLinesAddUp(t *testing.T) {
	d, err := compose.Parse("To: a@x.com\nTo: b@x.com\nSubject: s\n\nhi\n", compose.Draft{Account: "me@x.com"})

	if err != nil || d.To != "a@x.com, b@x.com" {
		t.Errorf("To = %q, %v", d.To, err)
	}
}

// "--" above a name is a sign-off, not a heading.
func TestHTML_SignOffIsNotAHeading(t *testing.T) {
	for _, body := range []string{"Thanks\n--\nBob\n", "Thanks\n-- \nBob\n", "Total\n=====\n12\n"} {
		if h, _ := compose.HTML(body); strings.Contains(h, "<h") {
			t.Errorf("HTML(%q) = %s", body, h)
		}
	}
}

func TestBuild_CRLFBodyKeepsItsLines(t *testing.T) {
	raw, err := compose.Draft{Account: "me@x.com", To: "a@x.com", Body: "one\r\ntwo\r\n", Plain: true}.Build(when)

	if err != nil || !strings.Contains(string(raw), "one\r\ntwo\r\n") {
		t.Errorf("%q, %v", raw, err)
	}
}

func TestLinks_KeepBalancedParentheses(t *testing.T) {
	orig := model.Message{From: model.Address{Email: "a@x.com"}, Body: "See (https://en.example/wiki/Foo_(bar)) and https://x.example/a."}
	d := compose.Forward([]model.Message{orig}, "me@x.com", nil, when)

	for _, want := range []string{`href="https://en.example/wiki/Foo_(bar)"`, `href="https://x.example/a"`} {
		if !strings.Contains(d.Quoted.HTML, want) {
			t.Errorf("no %s in %s", want, d.Quoted.HTML)
		}
	}
}

// What a draft written in Gmail says is what climail sends after editing it.
func TestMarkdownFromHTML_SaysTheSameWhenSent(t *testing.T) {
	text := func(h string) string {
		s, _, _ := strings.Cut(gmail.HTMLToText(h), "\n\n[1] ") // without the links' addresses
		return strings.Join(strings.Fields(strings.ReplaceAll(s, "[1]", "")), " ")
	}
	for _, src := range []string{
		`<div>1. one thing</div><div>2) two</div>`,
		`<div>1986. A great year</div>`,
		`<div>Title</div><div>===</div><div>x</div>`,
		`<div>Title</div><div>---</div><div>x</div>`,
		`<div>Run <code>a_b*c*[d]</code> now</div>`,
		"<div><code>a`b</code></div>",
		`<div><a href="https://x.example/~bob/a_b_/*c*">https://x.example/~bob/a_b_/*c*</a></div>`,
		`<div>https://x.example/~bob/_a_ and more</div>`,
		`<div>see <a href="https://x.example/a b(c">this</a>, ok</div>`,
		`<b><div>one</div><div>two</div></b>`,
		`<div><b>one<br><br>two</b></div>`,
		`<ol><li>a<ul><li>b</li><li>c</li></ul></li><li>d</li></ol>`,
		`<div>foo<a href="https://x.example"> bar </a>baz</div>`,
		`<div>-- --</div><div>&lt;/div&gt;</div><div>1. [x]</div>`,
		`<div>AT&amp;amp;T &amp;copy; 5 &lt; 6 &lt;b&gt;</div>`,
		`<div>&nbsp;&nbsp;&nbsp;&nbsp;indented</div>`,
		`<div>Hi!<a href="https://x.example">one</a></div><div><i>Oh!<a href="https://x.example">two</a></i></div>`,
		`<div><i> </i># hash</div>`,
		`<div>+ plus</div><div># hash</div><div>&gt; quote</div><div>***</div><div>___</div>`,
	} {
		md, _ := compose.MarkdownFromHTML(src)
		out, err := compose.HTML(md)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := text(out), text(src); got != want {
			t.Errorf("%s\n  markdown %q\n  sends    %q\n  want     %q", src, md, got, want)
		}
	}
}

func TestMarkdownFromHTML_NestedListUnderANumberedOne(t *testing.T) {
	md, _ := compose.MarkdownFromHTML(`<ol><li>a<ul><li>b</li></ul></li><li>c</li></ol>`)
	out, _ := compose.HTML(md)
	flat := regexp.MustCompile(`\s+`).ReplaceAllString(out, "")
	if flat != `<divdir="ltr"><ol><li>a<ul><li>b</li></ul></li><li>c</li></ol></div>` {
		t.Errorf("%q becomes %s", md, out)
	}
	if _, err := html.Parse(strings.NewReader(out)); err != nil {
		t.Error(err)
	}
}

// Markdown drops link definitions. One a link uses is in that link; the rest
// (footnotes, mostly) must not vanish from the mail.
func TestHTML_UnusedLinkDefinitionsStay(t *testing.T) {
	for body, want := range map[string]string{
		"See below.\n\n[1]: https://x.com/a\n[2]: https://x.com/b": `<p>See below.</p>
<p>[1]: <a href="https://x.com/a">https://x.com/a</a><br>
[2]: <a href="https://x.com/b">https://x.com/b</a></p>`,
		"[1]: https://x.com/a\n\n[2]: https://x.com/b \"<b>\"": `<p>[1]: <a href="https://x.com/a">https://x.com/a</a></p>
<p>[2]: <a href="https://x.com/b">https://x.com/b</a> &#34;&lt;b&gt;&#34;</p>`,
		"[TODO]: call\nSam":                      "<p>[TODO]: call</p>\n<p>Sam</p>",
		"The [plan][P].\n\n[p]: https://x.com/a": `<p>The <a href="https://x.com/a">plan</a>.</p>`,
	} {
		got, err := compose.HTML(body)
		if got = strings.TrimSuffix(strings.TrimPrefix(got, `<div dir="ltr">`), "\n</div>\n"); err != nil || got != want {
			t.Errorf("%q:\n%s\nwant\n%s (%v)", body, got, want, err)
		}
	}
}

func TestMarkdownFromHTML_LinkRightAfterAnAddress(t *testing.T) {
	md, _ := compose.MarkdownFromHTML(`<div>https://x.example/a<a href="https://y.example">more</a></div>`)
	if want := "https://x.example/a [more](https://y.example)\n"; md != want {
		t.Errorf("got %q, want %q", md, want)
	}
}
