package gmail_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	gmailapi "google.golang.org/api/gmail/v1"

	"github.com/jabiOP/climail/internal/gmail"
)

// A big mail takes longer than a small request to go over a slow
// connection; it must not time out every time and never be sent.
func TestSend_BigMailGetsTheTimeItNeeds(t *testing.T) {
	defer func(d time.Duration) { gmail.RequestTimeout = d }(gmail.RequestTimeout)
	gmail.RequestTimeout = 100 * time.Millisecond
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		writeJSON(w, map[string]any{"id": "m1"})
	})

	if err := c.Send(context.Background(), make([]byte, 200_000), ""); err != nil {
		t.Errorf("Send: %v", err)
	}
	if err := c.SaveDraft(context.Background(), "", make([]byte, 200_000), ""); err != nil {
		t.Errorf("SaveDraft: %v", err)
	}
	if _, err := c.Labels(context.Background()); err == nil {
		t.Error("a small request should still time out")
	}
}

func TestAttachmentData_BigOneGetsTheTimeItNeeds(t *testing.T) {
	defer func(d time.Duration) { gmail.RequestTimeout = d }(gmail.RequestTimeout)
	gmail.RequestTimeout = 100 * time.Millisecond
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gmail/v1/users/me/messages/m1" {
			writeJSON(w, map[string]any{"id": "m1", "payload": map[string]any{
				"filename": "big.bin", "body": map[string]any{"attachmentId": "a", "size": 200_000}}})
			return
		}
		time.Sleep(300 * time.Millisecond)
		writeJSON(w, map[string]any{"data": b64("contents")})
	})

	data, err := c.AttachmentData(context.Background(), "m1", 0)

	if err != nil || string(data) != "contents" {
		t.Errorf("%q, %v", data, err)
	}
}

func TestHTMLToText_LeftOutTagsAndPreformattedText(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"head never closed", "<html><head><title>x</title><meta charset=utf-8><body><p>Hello</p></body></html>", "Hello"},
		{"self-closing script", `<script src="x"/>var a = 1;</script>text`, "text"},
		{"pre keeps its lines", "<p>Log:</p><pre>func f() {\n\treturn  1\n}</pre>", "Log:\n\nfunc f() {\n\treturn  1\n}"},
	}
	for _, tt := range tests {
		if got := gmail.HTMLToText(tt.in); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// Apple Mail splits the text around an attachment; mailing lists add a footer part.
func TestFromAPI_JoinsTheTextAroundAnAttachment(t *testing.T) {
	pdf := &gmailapi.MessagePart{MimeType: "application/pdf", Filename: "a.pdf", Body: &gmailapi.MessagePartBody{AttachmentId: "x"}}
	mixed := func(parts ...*gmailapi.MessagePart) *gmailapi.Message {
		return &gmailapi.Message{Payload: &gmailapi.MessagePart{MimeType: "multipart/mixed", Parts: parts}}
	}
	plain := func(s string) *gmailapi.MessagePart { return part("text/plain", "text/plain; charset=utf-8", s) }
	html := func(s string) *gmailapi.MessagePart { return part("text/html", "text/html; charset=utf-8", s) }

	if got := gmail.FromAPI("a", mixed(plain("before"), pdf, plain("after"))).Body; got != "before\n\nafter" {
		t.Errorf("plain: %q", got)
	}
	if got := gmail.FromAPI("a", mixed(html("<p>before</p>"), pdf, html("<p>after</p>"))).Body; got != "before\n\nafter" {
		t.Errorf("html: %q", got)
	}
	alt := &gmailapi.MessagePart{MimeType: "multipart/alternative", Parts: []*gmailapi.MessagePart{plain("one"), plain("two"), html("<p>x</p>")}}
	if got := gmail.FromAPI("a", mixed(alt)).Body; got != "one" {
		t.Errorf("alternatives are one text: %q", got)
	}
	bounce := &gmailapi.MessagePart{MimeType: "message/rfc822", Parts: []*gmailapi.MessagePart{plain("what you sent")}}
	if got := gmail.FromAPI("a", mixed(plain("Not delivered"), bounce)).Body; got != "Not delivered" {
		t.Errorf("bounce: %q", got)
	}
}

// Encoded headers can carry line breaks: they'd add headers to a reply's draft.
func TestFromAPI_HeadersAreOneLine(t *testing.T) {
	m := &gmailapi.Message{Payload: &gmailapi.MessagePart{Headers: []*gmailapi.MessagePartHeader{
		{Name: "Subject", Value: "=?utf-8?q?Hi=0ABcc:_evil@x.com?="},
		{Name: "From", Value: "=?utf-8?q?Maya=0D=0ABcc:_evil@x.com?= <maya@x.com>"},
	}}}

	got := gmail.FromAPI("a", m)

	if got.Subject != "Hi Bcc: evil@x.com" || strings.ContainsAny(got.From.String(), "\r\n") {
		t.Errorf("subject %q, from %q", got.Subject, got.From.Name)
	}
}
