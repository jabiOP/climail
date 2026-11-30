package compose

import (
	"bytes"
	"html"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/util"

	"github.com/jabiOP/climail/internal/model"
)

// markdown renders a body as Gmail's compose window would send it: line
// breaks kept as typed, bare links linked, and no font, size or colour set,
// so the reader's Gmail shows its default formatting. HTML typed in the body
// stays text.
var markdown = goldmark.New(
	goldmark.WithExtensions(extension.Strikethrough, extension.Linkify),
	goldmark.WithRendererOptions(gmhtml.WithHardWraps(),
		renderer.WithNodeRenderers(util.Prioritized(literalHTML{}, 100))),
)

// Gmail's own quote style, so quoted mail looks as it does in Gmail.
const gmailQuote = `<blockquote class="gmail_quote" style="margin:0px 0px 0px 0.8ex;border-left:1px solid rgb(204,204,204);padding-left:1ex">`

// HTML renders a Markdown body as the HTML part of a mail.
func HTML(body string) (string, error) {
	var b bytes.Buffer
	if err := markdown.Convert([]byte(body), &b); err != nil {
		return "", err
	}
	return `<div dir="ltr">` + strings.ReplaceAll(b.String(), "<blockquote>", gmailQuote) + "</div>\n", nil
}

// literalHTML renders HTML typed in a body as the text it is, and keeps the
// brackets of "<maya@x.com>" visible around the link, as Gmail shows them.
type literalHTML struct{}

func (literalHTML) RegisterFuncs(r renderer.NodeRendererFuncRegisterer) {
	r.Register(ast.KindAutoLink, func(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		l := n.(*ast.AutoLink)
		label := string(l.Label(src))
		url := string(l.URL(src))
		if l.AutoLinkType == ast.AutoLinkEmail && !strings.HasPrefix(strings.ToLower(url), "mailto:") {
			url = "mailto:" + url
		}
		link := `<a href="` + html.EscapeString(string(util.URLEscape([]byte(url), false))) + `">` + html.EscapeString(label) + "</a>"
		if bracketed(n, src) {
			link = "&lt;" + link + "&gt;"
		}
		w.WriteString(link)
		return ast.WalkSkipChildren, nil
	})
	r.Register(ast.KindRawHTML, func(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			segs := n.(*ast.RawHTML).Segments
			for i := 0; i < segs.Len(); i++ {
				s := segs.At(i)
				w.WriteString(html.EscapeString(string(s.Value(src))))
			}
		}
		return ast.WalkSkipChildren, nil
	})
	r.Register(ast.KindHTMLBlock, func(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		b := n.(*ast.HTMLBlock)
		var text strings.Builder
		for i := 0; i < b.Lines().Len(); i++ {
			s := b.Lines().At(i)
			text.Write(s.Value(src))
		}
		if b.HasClosure() {
			text.Write(b.ClosureLine.Value(src))
		}
		w.WriteString("<p>" + strings.ReplaceAll(html.EscapeString(strings.TrimRight(text.String(), "\n")), "\n", "<br>\n") + "</p>\n")
		return ast.WalkSkipChildren, nil
	})
}

// bracketed reports whether a link was typed in angle brackets: the source
// just before it, where the text before it ends (or its paragraph starts),
// is "<". A bare link found by Linkify isn't.
func bracketed(n ast.Node, src []byte) bool {
	pos := -1
	if prev, ok := n.PreviousSibling().(*ast.Text); ok {
		pos = prev.Segment.Stop
	} else if p := n.Parent(); n.PreviousSibling() == nil && p != nil && p.Type() == ast.TypeBlock && p.Lines().Len() > 0 {
		pos = p.Lines().At(0).Start
	}
	return pos >= 0 && pos < len(src) && src[pos] == '<'
}

// quoteStart begins the quoted original in a mail's HTML. HTML typed in a
// body stays text, so what's written above can't contain it.
const quoteStart = `<br><div class="gmail_quote">`

// quoted is the original as text and as Gmail sends it: attribution (its
// lines: "On …, … wrote:" or the forward's headers) above the original.
func quoted(text, attribution, original string) Quoted {
	lines := strings.Split(strings.TrimRight(attribution, "\n"), "\n")
	for i, l := range lines {
		lines[i] = html.EscapeString(l)
	}
	return Quoted{Text: text, HTML: strings.TrimPrefix(quoteStart, "<br>") +
		`<div dir="ltr" class="gmail_attr">` + strings.Join(lines, "<br>") + "<br></div>" + original + "</div>"}
}

// originalHTML is a message's HTML to include in another: its body's
// content, the styles in its head kept; its text when it has no HTML.
func originalHTML(m model.Message) string {
	if m.HTML == "" {
		return strings.ReplaceAll(html.EscapeString(strings.TrimRight(m.Body, "\n")), "\n", "<br>")
	}
	lower := strings.ToLower(m.HTML)
	open := strings.Index(lower, "<body")
	if open < 0 {
		return m.HTML
	}
	var styles strings.Builder
	for head, at := lower[:open], 0; ; {
		i := strings.Index(head[at:], "<style")
		if i < 0 {
			break
		}
		end := strings.Index(head[at+i:], "</style>")
		if end < 0 {
			break
		}
		styles.WriteString(m.HTML[at+i : at+i+end+len("</style>")])
		at += i + end + len("</style>")
	}
	start := open + strings.IndexByte(lower[open:], '>') + 1
	end := strings.LastIndex(lower, "</body")
	if start <= open || end < start {
		end = len(m.HTML)
	}
	return styles.String() + m.HTML[start:end]
}

// html is the draft's HTML part: its Markdown rendered, and the original it
// quotes or forwards with its own formatting, unless that text was edited
// (quoted says which).
func (d Draft) html() (html string, quoted bool, err error) {
	if own, ok := strings.CutSuffix(trimLines(d.Body), trimLines(d.Quoted.Text)); ok && d.Quoted.HTML != "" {
		h, err := HTML(own)
		return strings.TrimSuffix(h, "\n") + quoteStart + strings.TrimPrefix(d.Quoted.HTML, strings.TrimPrefix(quoteStart, "<br>")) + "\n", true, err
	}
	html, err = HTML(d.Body)
	return html, false, err
}

// quotedIn finds the original a draft climail saved quotes, with its
// formatting, so it's sent the same when the draft is continued.
func quotedIn(m model.Message) (Quoted, bool) {
	page, body := strings.ReplaceAll(m.HTML, "\r\n", "\n"), strings.ReplaceAll(m.Body, "\r\n", "\n")
	i := strings.Index(page, quoteStart)
	if i < 0 {
		return Quoted{}, false
	}
	own, q := page[:i], Quoted{HTML: strings.TrimSuffix(page[i+len("<br>"):], "\n")}
	lines := strings.SplitAfter(body, "\n")
	for k := len(lines); k >= 0; k-- {
		if h, err := HTML(trimLines(strings.Join(lines[:k], ""))); err == nil && strings.TrimSuffix(h, "\n") == own {
			q.Text = strings.Join(lines[k:], "")
			return q, true
		}
	}
	return Quoted{}, false
}

// trimLines drops the spaces editors strip at line ends, and the blank lines at the end.
func trimLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}
