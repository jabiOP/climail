package gmail

import (
	"encoding/base64"
	"html"
	"io"
	"mime"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"

	gmailapi "google.golang.org/api/gmail/v1"

	"golang.org/x/text/encoding/htmlindex"

	"github.com/jabiOP/climail/internal/model"
)

// FromAPI converts a message fetched with format "full".
func FromAPI(account string, m *gmailapi.Message) model.Message {
	headers := map[string]string{}
	if m.Payload != nil {
		for _, h := range m.Payload.Headers {
			headers[strings.ToLower(h.Name)] = h.Value
		}
	}
	labels := slices.Clone(m.LabelIds)
	slices.Sort(labels)
	from := parseAddresses(headers["from"])
	out := model.Message{
		Account: account, ID: m.Id, ThreadID: m.ThreadId, HistoryID: m.HistoryId,
		Date:       time.UnixMilli(m.InternalDate),
		To:         parseAddresses(headers["to"]),
		Cc:         parseAddresses(headers["cc"]),
		Bcc:        parseAddresses(headers["bcc"]),
		ReplyTo:    parseAddresses(headers["reply-to"]),
		Subject:    decodeHeader(headers["subject"]),
		Snippet:    strings.TrimSpace(html.UnescapeString(m.Snippet)), // Gmail escapes snippets ("&#39;")
		Labels:     labels,
		MessageID:  headers["message-id"],
		InReplyTo:  headers["in-reply-to"],
		References: headers["references"],
	}
	if len(from) > 0 {
		out.From = from[0]
	}
	var htmlBody string
	out.Body, htmlBody, out.Attachments = body(m.Payload)
	if out.Has(model.Draft) {
		out.HTML = htmlBody
	}
	return out
}

var wordDecoder = mime.WordDecoder{CharsetReader: charsetReader}

func decodeHeader(s string) string {
	if d, err := wordDecoder.DecodeHeader(s); err == nil {
		return oneLine(d)
	}
	return oneLine(s)
}

var lineBreaks = regexp.MustCompile(`[\r\n]+`)

// oneLine takes out the line breaks an encoded header can hold: a reply's
// draft would read what follows them as headers of its own ("Bcc: …").
func oneLine(s string) string { return lineBreaks.ReplaceAllString(s, " ") }

func parseAddresses(s string) []model.Address {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parser := mail.AddressParser{WordDecoder: &wordDecoder}
	list, err := parser.ParseList(s)
	if err != nil { // malformed: keep what was there rather than nothing
		return []model.Address{{Email: strings.TrimSpace(s)}}
	}
	out := make([]model.Address, len(list))
	for i, a := range list {
		out[i] = model.Address{Name: oneLine(a.Name), Email: oneLine(a.Address)}
	}
	return out
}

// body picks the text to show, preferring a text/plain part to converting
// HTML, and returns the HTML part too, and the attachments.
func body(root *gmailapi.MessagePart) (string, string, []model.Attachment) {
	var atts []model.Attachment
	for _, p := range attachmentParts(root) {
		a := model.Attachment{Filename: fileName(p), MimeType: p.MimeType, ContentID: contentID(p)}
		if p.Body != nil {
			a.ID, a.Size = p.Body.AttachmentId, p.Body.Size
		}
		atts = append(atts, a)
	}
	plain, htmlText := text(root)
	if strings.TrimSpace(plain) != "" {
		return strings.TrimSpace(strings.ReplaceAll(plain, "\r\n", "\n")), htmlText, atts
	}
	return HTMLToText(htmlText), htmlText, atts
}

// text is what a part says, plain and as HTML. Alternatives say the same
// thing: one of them is taken. Otherwise the parts follow one another (Apple
// Mail splits the text around a file, mailing lists add a footer).
func text(p *gmailapi.MessagePart) (plain, htmlText string) {
	if p == nil || isFile(p) {
		return "", ""
	}
	mediaType, params, _ := mime.ParseMediaType(header(p, "Content-Type"))
	if mediaType == "" {
		mediaType = strings.ToLower(p.MimeType)
	}
	switch mediaType {
	case "text/plain":
		return decodePart(p, params["charset"]), ""
	case "text/html":
		return "", decodePart(p, params["charset"])
	}
	add := func(all *string, s string, attached bool) {
		switch {
		case strings.TrimSpace(s) == "":
		case strings.TrimSpace(*all) == "":
			*all = s
		case mediaType != "multipart/alternative" && !attached:
			*all = strings.TrimRight(*all, "\r\n") + "\n\n" + strings.TrimLeft(s, "\r\n")
		}
	}
	for _, c := range p.Parts {
		cPlain, cHTML := text(c)
		attached := strings.EqualFold(c.MimeType, "message/rfc822") // the mail a bounce returns: only if there's nothing else
		add(&plain, cPlain, attached)
		add(&htmlText, cHTML, attached)
	}
	return plain, htmlText
}

// isFile is whether a part is a file: one with a name, or a picture the
// HTML shows inline, which some mail programs send without one.
func isFile(p *gmailapi.MessagePart) bool {
	media := strings.ToLower(p.MimeType)
	return p.Filename != "" || contentID(p) != "" && !strings.HasPrefix(media, "text/") && !strings.HasPrefix(media, "multipart/")
}

func contentID(p *gmailapi.MessagePart) string {
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(header(p, "Content-ID")), "<"), ">")
}

// fileName is a file part's name; one without is named by its type: "image.png".
func fileName(p *gmailapi.MessagePart) string {
	if p.Filename != "" {
		return p.Filename
	}
	kind, sub, _ := strings.Cut(strings.ToLower(p.MimeType), "/")
	sub, _, _ = strings.Cut(sub, "+") // svg+xml
	if sub == "jpeg" {
		sub = "jpg"
	}
	if kind == "" || sub == "" {
		return "attachment"
	}
	return kind + "." + sub
}

// attachmentParts are a message's file parts (see isFile), in order: the
// order of model.Message.Attachments, which downloads go by.
func attachmentParts(root *gmailapi.MessagePart) []*gmailapi.MessagePart {
	var out []*gmailapi.MessagePart
	var walk func(p *gmailapi.MessagePart)
	walk = func(p *gmailapi.MessagePart) {
		if p == nil {
			return
		}
		if isFile(p) {
			out = append(out, p)
			return
		}
		for _, c := range p.Parts {
			walk(c)
		}
	}
	walk(root)
	return out
}

// decodeBase64 reads Gmail's base64url, with or without padding.
func decodeBase64(s string) ([]byte, error) {
	if data, err := base64.URLEncoding.DecodeString(s); err == nil {
		return data, nil
	}
	return base64.RawURLEncoding.DecodeString(s)
}

func header(p *gmailapi.MessagePart, name string) string {
	for _, h := range p.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

// decodePart returns a part's text as UTF-8. Gmail has already undone the
// transfer encoding (quoted-printable, base64) but not the charset.
func decodePart(p *gmailapi.MessagePart, charset string) string {
	if p.Body == nil || p.Body.Data == "" {
		return ""
	}
	data, err := decodeBase64(p.Body.Data)
	if err != nil {
		return ""
	}
	r, err := charsetReader(charset, strings.NewReader(string(data)))
	if err != nil {
		return string(data)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		return string(data)
	}
	return string(out)
}

func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(charset) {
	case "", "utf-8", "utf8", "us-ascii":
		return input, nil
	}
	enc, err := htmlindex.Get(charset)
	if err != nil {
		return nil, err
	}
	return enc.NewDecoder().Reader(input), nil
}

// LabelFromAPI converts a label from labels.list.
func LabelFromAPI(account string, l *gmailapi.Label) model.Label {
	out := model.Label{Account: account, ID: l.Id, Name: l.Name, System: l.Type == "system"}
	if l.Color != nil {
		out.Color, out.TextColor = l.Color.BackgroundColor, l.Color.TextColor
	}
	return out
}
