package compose

import (
	"bytes"
	"html"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/jabiOP/climail/internal/model"
)

// markdown renders a body as Gmail's compose window would send it: line
// breaks kept as typed, bare links linked, and no font, size or colour set,
// so the reader's Gmail shows its default formatting. HTML typed in the body
// stays text. A line of dashes under another is a sign-off ("Thanks", "--",
// "Bob"), not Markdown's underlined heading; and one starting with a tag is
// text like any other, not a block whose Markdown is left alone.
var markdown = goldmark.New(
	goldmark.WithParser(parser.NewParser(
		parser.WithBlockParsers(slices.DeleteFunc(parser.DefaultBlockParsers(), func(p util.PrioritizedValue) bool {
			t := reflect.TypeOf(p.Value)
			return t == reflect.TypeOf(parser.NewSetextHeadingParser()) || t == reflect.TypeOf(parser.NewHTMLBlockParser())
		})...),
		parser.WithInlineParsers(parser.DefaultInlineParsers()...),
		parser.WithParagraphTransformers(parser.DefaultParagraphTransformers()...),
		parser.WithASTTransformers(util.Prioritized(unusedReferences{}, 100)))),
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
	r.Register(ast.KindLinkReferenceDefinition, renderReference)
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
}

// unusedReferences marks the link definitions ("[a]: https://…") that no link
// uses. Markdown leaves definitions out: a link carries the address of the one
// it uses, but another, typed as a footnote, would vanish from the mail.
type unusedReferences struct{}

const unusedAttr = "unused"

func (unusedReferences) Transform(doc *ast.Document, _ gmtext.Reader, _ parser.Context) {
	used := map[string]bool{}
	var defs []*ast.LinkReferenceDefinition
	ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		var ref *ast.ReferenceLink
		switch n := n.(type) {
		case *ast.Link:
			ref = n.Reference
		case *ast.Image:
			ref = n.Reference
		case *ast.LinkReferenceDefinition:
			defs = append(defs, n)
		}
		if ref != nil {
			used[util.ToLinkReference(ref.Value)] = true
		}
		return ast.WalkContinue, nil
	})
	for _, d := range defs {
		if !used[util.ToLinkReference(d.Label)] {
			d.SetAttributeString(unusedAttr, true)
		}
	}
}

// renderReference shows an unused definition as typed; those on lines
// following each other share a paragraph.
func renderReference(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	unused := func(n ast.Node) bool {
		if n == nil || n.Kind() != ast.KindLinkReferenceDefinition {
			return false
		}
		_, ok := n.AttributeString(unusedAttr)
		return ok
	}
	if !entering || !unused(n) {
		return ast.WalkSkipChildren, nil
	}
	if unused(n.PreviousSibling()) && !n.HasBlankPreviousLines() {
		w.WriteString("<br>\n")
	} else {
		w.WriteString("<p>")
	}
	typed := strings.TrimSpace(string(n.Lines().Value(src)))
	w.WriteString(strings.ReplaceAll(linkify(typed), "\n", "<br>\n"))
	if next := n.NextSibling(); !unused(next) || next.HasBlankPreviousLines() {
		w.WriteString("</p>\n")
	}
	return ast.WalkSkipChildren, nil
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
		return strings.ReplaceAll(linkify(strings.TrimRight(m.Body, "\n")), "\n", "<br>")
	}
	lower := lowerASCII(m.HTML)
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

// lowerASCII lower-cases A to Z only: strings.ToLower can change a text's
// length, and a position found in one wouldn't be the same in the other.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// sigStart begins a signature in a mail's HTML (Gmail's markup for it).
const sigStart = `<br><span class="gmail_signature_prefix">-- </span><br><div dir="ltr" class="gmail_signature">`

// plainLink is a web address in plain text.
var plainLink = regexp.MustCompile(`https?://[^\s<>"]+`)

// TrimURL takes off a web address found in text the punctuation it ends
// with, which is the sentence's, not its own; ")" stays if it closes a "(" in it.
func TrimURL(url string) string {
	for {
		short := strings.TrimRight(url, ".,;:!?'")
		if strings.HasSuffix(short, ")") && strings.Count(short, ")") > strings.Count(short, "(") {
			short = strings.TrimSuffix(short, ")")
		}
		if short == url {
			return url
		}
		url = short
	}
}

// linkify is plain text as HTML, its web addresses links.
func linkify(text string) string {
	var b strings.Builder
	at := 0
	for _, m := range plainLink.FindAllStringIndex(text, -1) {
		url := TrimURL(text[m[0]:m[1]])
		b.WriteString(html.EscapeString(text[at:m[0]]))
		b.WriteString(`<a href="` + html.EscapeString(url) + `">` + html.EscapeString(url) + "</a>")
		at = m[0] + len(url)
	}
	b.WriteString(html.EscapeString(text[at:]))
	return b.String()
}

// html is the draft's HTML part: its Markdown rendered, with the signature
// and the original it quotes or forwards in their own formatting, each
// unless its text was edited (quoted says whether the original is in).
func (d Draft) html() (html string, quoted bool, err error) {
	text, sig := trimLines(d.Body), ""
	if d.Quoted.HTML != "" {
		text, quoted = cutBlock(text, d.Quoted.Text)
	}
	if d.Signature.HTML != "" {
		var signed bool
		if text, signed = cutBlock(text, "-- \n"+d.Signature.Text); signed {
			sig = sigStart + d.Signature.HTML + "</div>"
		}
	}
	if !quoted && sig == "" {
		html, err = HTML(d.Body)
		return html, false, err
	}
	h, err := HTML(text)
	html = strings.TrimSuffix(h, "\n") + sig
	if quoted {
		html += "<br>" + d.Quoted.HTML
	}
	return html + "\n", quoted, err
}

// cutBlock cuts block (whole lines) off the end of text, if it's there as it was written.
func cutBlock(text, block string) (string, bool) {
	own, ok := strings.CutSuffix(text, trimLines(block))
	if !ok || own != "" && !strings.HasSuffix(own, "\n") {
		return text, false
	}
	return trimLines(own), true
}

// formattedIn finds the signature and the original a draft climail saved
// sends in their own formatting, so they're sent the same when it's continued.
func formattedIn(m model.Message) (sig Signature, q Quoted, ok bool) {
	page, body := strings.ReplaceAll(m.HTML, "\r\n", "\n"), strings.ReplaceAll(m.Body, "\r\n", "\n")
	if i := strings.Index(page, strings.TrimSuffix(quoteStart, `">`)); i >= 0 { // Gmail's may have more classes
		page, q.HTML = page[:i], strings.TrimSuffix(page[i+len("<br>"):], "\n")
	}
	if i := strings.Index(page, sigStart); i >= 0 {
		page, sig.HTML = page[:i], strings.TrimSuffix(page[i+len(sigStart):], "</div>")
		sig.Text = signatureText(sig.HTML)
	}
	if q.HTML == "" && sig.HTML == "" {
		return Signature{}, Quoted{}, false
	}
	page = strings.TrimSuffix(page, "\n")
	lines := strings.SplitAfter(body, "\n")
	for k := len(lines); k >= 0; k-- {
		if h, err := HTML(trimLines(strings.Join(lines[:k], ""))); err != nil || strings.TrimSuffix(h, "\n") != page {
			continue
		}
		rest := strings.TrimLeft(strings.Join(lines[k:], ""), "\n")
		if sig.HTML != "" {
			block := trimLines("-- \n" + sig.Text)
			n := strings.Count(block, "\n") + 1
			sigLines := strings.SplitAfter(rest, "\n")
			if len(sigLines) < n || trimLines(strings.Join(sigLines[:n], "")) != block {
				return Signature{}, Quoted{}, false
			}
			rest = strings.Join(sigLines[n:], "")
		}
		if q.HTML != "" {
			q.Text = rest
		}
		return sig, q, true
	}
	return Signature{}, Quoted{}, false
}

// trimLines drops the spaces editors strip at line ends, and the blank lines at the end.
func trimLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}
