package compose

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/html"

	"github.com/jabiOP/climail/internal/model"
)

// DraftBody is the Markdown to continue a draft with. One climail saved is
// as it was typed (its HTML is what that text renders to); one written in
// Gmail is converted from its HTML, and lossy says formatting is dropped.
func DraftBody(m model.Message) (body string, lossy bool) {
	if m.HTML == "" {
		return m.Body, false
	}
	if ours, err := HTML(m.Body); err == nil && strings.TrimSpace(ours) == strings.TrimSpace(m.HTML) {
		return m.Body, false
	}
	if _, _, ok := formattedIn(m); ok {
		return m.Body, false
	}
	if body, _, _, lossy, ok := gmailParts(m.HTML); ok {
		return body, lossy
	}
	return MarkdownFromHTML(m.HTML)
}

// gmailParts splits a draft written in Gmail at the signature and quote
// its compose window marks: they're kept as written (sig, q), and only the
// rest is converted, so lossy is about what was written.
func gmailParts(src string) (body string, sig Signature, q Quoted, lossy, ok bool) {
	own := src
	if start, _, _, end, found := element(src, "div", "gmail_quote"); found {
		q.HTML, own = src[start:end], src[:start]+src[end:]
		md, _ := MarkdownFromHTML(q.HTML)
		q.Text = strings.TrimSpace(md) + "\n"
	}
	if start, inner, innerEnd, end, found := element(own, "div", "gmail_signature"); found {
		if p, _, _, _, ok := element(own[:start], "span", "gmail_signature_prefix"); ok {
			start = p
		}
		sig.HTML, own = own[inner:innerEnd], own[:start]+own[end:]
		sig.Text = signatureText(sig.HTML)
	}
	if q.HTML == "" && sig.HTML == "" {
		return "", Signature{}, Quoted{}, false, false
	}
	md, lossy := MarkdownFromHTML(own)
	body = strings.TrimSpace(md) + "\n"
	if sig.Text != "" {
		body += "\n-- \n" + sig.Text + "\n"
	}
	if q.HTML != "" {
		body += "\n" + q.Text
	}
	return body, sig, q, lossy, true
}

// element finds the first tag element whose class list has class: where it
// starts, its content's start and end, and where it ends.
func element(src, tag, class string) (start, inner, innerEnd, end int, ok bool) {
	z := html.NewTokenizer(strings.NewReader(src))
	at, depth := 0, 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return 0, 0, 0, 0, false
		}
		n := len(z.Raw())
		name, hasAttr := z.TagName()
		switch {
		case tt == html.StartTagToken && string(name) == tag && depth > 0:
			depth++
		case tt == html.StartTagToken && string(name) == tag && hasAttr && hasClass(z, class):
			start, inner, depth = at, at+n, 1
		case tt == html.EndTagToken && string(name) == tag && depth > 0:
			if depth--; depth == 0 {
				return start, inner, at, at + n, true
			}
		}
		at += n
	}
}

func hasClass(z *html.Tokenizer, class string) bool {
	for {
		k, v, more := z.TagAttr()
		if string(k) == "class" && slices.Contains(strings.Fields(string(v)), class) {
			return true
		}
		if !more {
			return false
		}
	}
}

// MarkdownFromHTML turns a mail's HTML (Gmail's compose window writes a
// <div> per line) into the Markdown climail edits: bold, italics,
// strikethrough, code, links, lists, headings and quotes. lossy reports
// formatting Markdown can't hold (fonts, colours, sizes, alignment,
// underline, tables, images), which is dropped, its text kept.
func MarkdownFromHTML(src string) (md string, lossy bool) {
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return "", true
	}
	w := &mdWriter{}
	w.children(doc)
	return w.finish(), w.lossy
}

type mdWriter struct {
	lines   []string // finished lines
	cur     strings.Builder
	started bool   // cur has content
	pre     string // what lines start with here: "> " in a quote, spaces in a list item
	marker  bool   // cur is just a list item's marker: its text goes on that line
	list    int    // list depth
	lossy   bool
}

func (w *mdWriter) children(n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.node(c)
	}
}

func (w *mdWriter) node(n *html.Node) {
	switch n.Type {
	case html.TextNode:
		w.write(escape(collapse(n.Data)), true)
		return
	case html.DocumentNode:
		w.children(n)
		return
	case html.ElementNode:
	default:
		return
	}
	tag := n.Data
	if attr(n, "style") != "" && tag != "blockquote" { // Gmail's quote style is put back on sending
		w.lossy = true
	}
	switch tag {
	case "head", "script", "style", "title":
	case "br":
		w.newline()
	case "b", "strong", "i", "em", "s", "strike", "del", "code", "a":
		if hasBlock(n) { // Markdown's bold stays within a paragraph: the lines matter more
			w.lossy = true
			w.children(n)
			return
		}
		w.write(w.inline(n), false)
	case "p":
		w.blank()
		w.children(n)
		w.blank()
	case "h1", "h2", "h3", "h4", "h5", "h6":
		w.blank()
		level, _ := strconv.Atoi(tag[1:])
		w.write(strings.Repeat("#", level)+" ", false)
		w.children(n)
		w.blank()
	case "ul", "ol":
		w.listBlock(n, tag == "ol")
	case "blockquote":
		w.lineBreak()
		outside := w.pre
		w.pre += "> "
		w.children(n)
		w.lineBreak()
		w.pre = outside
	case "pre":
		w.blank()
		w.write("```", false)
		w.newline()
		for _, line := range strings.Split(strings.TrimRight(text(n), "\n"), "\n") {
			w.write(line, false)
			w.newline()
		}
		w.write("```", false)
		w.blank()
	case "hr":
		w.blank()
		w.write("---", false)
		w.blank()
	case "img", "font", "u", "table", "center", "iframe", "video", "audio":
		w.lossy = true
		if tag != "img" {
			w.lineBreakIf(tag == "table" || tag == "center")
			w.children(n)
			w.lineBreakIf(tag == "table" || tag == "center")
		}
	case "td", "th":
		w.children(n)
		w.write(" ", false)
	default:
		block := blockTags[tag]
		w.lineBreakIf(block)
		w.children(n)
		w.lineBreakIf(block)
	}
}

var blockTags = map[string]bool{
	"div": true, "tr": true, "section": true, "article": true, "header": true, "footer": true,
	"li": true, "dl": true, "dt": true, "dd": true, "address": true, "figure": true, "main": true, "nav": true,
}

func (w *mdWriter) listBlock(n *html.Node, ordered bool) {
	if w.list == 0 {
		w.blank()
	} else {
		w.lineBreak()
	}
	w.list++
	outside, inside := w.pre, w.pre // inside: under the last item's text
	i := 1
	if start, err := strconv.Atoi(attr(n, "start")); err == nil && start >= 0 {
		i = start
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode || c.Data != "li" { // Gmail puts a nested list beside the item it's under
			w.pre = inside
			w.node(c)
			w.pre = outside
			continue
		}
		w.lineBreak()
		marker := "- "
		if ordered {
			marker = strconv.Itoa(i) + ". "
		}
		i++
		w.write(marker, false)
		w.marker = true
		w.pre += strings.Repeat(" ", len(marker))
		inside = w.pre
		w.children(c)
		w.marker = false
		w.lineBreak()
		w.pre = outside
	}
	w.list--
	if w.list == 0 {
		w.blank()
	} else {
		w.lineBreak()
	}
}

// hasBlock says whether n holds elements that start lines of their own.
func hasBlock(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			switch c.Data {
			case "p", "ul", "ol", "blockquote", "pre", "hr", "table", "h1", "h2", "h3", "h4", "h5", "h6":
				return true
			}
			if blockTags[c.Data] || hasBlock(c) {
				return true
			}
		}
	}
	return false
}

// codeSpan is text as Markdown code, in more backticks than it holds in a row.
func codeSpan(s string) string {
	s = collapse(s)
	if strings.TrimSpace(s) == "" {
		return s
	}
	fence := "`"
	for strings.Contains(s, fence) {
		fence += "`"
	}
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") {
		s = " " + s + " "
	}
	return fence + s + fence
}

// linkTarget is an address as Markdown's link target, in <> when it has
// characters that would end it.
func linkTarget(href string) string {
	href = strings.NewReplacer("\n", "", "\r", "", "<", "%3C", ">", "%3E", `\`, "%5C").Replace(href)
	if strings.ContainsAny(href, " \t()") {
		return "<" + href + ">"
	}
	return href
}

// inline renders an inline element as Markdown, its text escaped.
func (w *mdWriter) inline(n *html.Node) string {
	if n.Data == "code" {
		return codeSpan(text(n))
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch {
		case c.Type == html.TextNode:
			b.WriteString(escape(collapse(c.Data)))
		case c.Type != html.ElementNode:
		case c.Data == "br":
			b.WriteString("\n")
		case c.Data == "img":
			w.lossy = true
		default:
			if attr(c, "style") != "" || c.Data == "font" || c.Data == "u" {
				w.lossy = true
			}
			join(&b, w.inline(c))
		}
	}
	inner := b.String()
	marker := map[string]string{"b": "**", "strong": "**", "i": "*", "em": "*", "s": "~~", "strike": "~~", "del": "~~"}[n.Data]
	trimmed := strings.TrimSpace(inner)
	if marker == "" && n.Data != "a" || trimmed == "" {
		return inner
	}
	// "<b>Maya </b>" is "**Maya** ": Markdown's markers hug the text.
	lead, trail := "", ""
	if strings.HasPrefix(inner, " ") {
		lead = " "
	}
	if strings.HasSuffix(inner, " ") {
		trail = " "
	}
	if n.Data == "a" {
		href, shown := strings.TrimSpace(attr(n, "href")), strings.TrimSpace(text(n))
		if href == "" || href == "mailto:"+shown || href == shown && webAddress.FindString(href) == href {
			return inner // a bare link: linked again when sent
		}
		return lead + "[" + strings.Join(strings.Fields(trimmed), " ") + "](" + linkTarget(href) + ")" + trail
	}
	lines := strings.Split(trimmed, "\n")
	for i, l := range lines { // it can't run on over a blank line
		if l = strings.TrimSpace(l); l != "" {
			lines[i] = marker + l + marker
		}
	}
	return lead + strings.Join(lines, "\n") + trail
}

// write adds s (lines split at "\n") to the output. Text that would read as
// Markdown block syntax at the start of a line ("- not a list") is escaped
// when escapeStart.
func (w *mdWriter) write(s string, escapeStart bool) {
	for i, part := range strings.Split(s, "\n") {
		if i > 0 {
			w.newline()
		}
		if !w.started {
			if escapeStart || strings.TrimLeft(part, " ") == "" { // leading space means nothing here
				part = strings.TrimLeft(part, " ")
			}
			if part == "" {
				continue
			}
			w.cur.WriteString(w.prefix())
			if escapeStart {
				part = escapeBlock(part)
			}
			w.started = true
		} else if w.marker && escapeStart {
			if part = strings.TrimLeft(part, " "); part == "" {
				continue
			}
			part = escapeBlock(part)
		}
		if w.marker && part != "" && w.cur.Len() > 0 {
			w.marker = false
		}
		join(&w.cur, part)
	}
}

// join appends s to b. A link right after "!" would read as an image, and one
// right after a web address as part of that address.
func join(b *strings.Builder, s string) {
	if strings.HasPrefix(s, "[") {
		before := b.String()
		if text, ok := strings.CutSuffix(before, "!"); ok {
			b.Reset()
			b.WriteString(text + `\!`)
		} else if m := webAddress.FindAllStringIndex(before, -1); len(m) > 0 && m[len(m)-1][1] == len(before) {
			b.WriteString(" ")
		}
	}
	b.WriteString(s)
}

var (
	blockStart  = regexp.MustCompile(`^(#{1,6}(\s|$)|>|[-+](\s|$)|(-\s*){3,}$)`)
	numberStart = regexp.MustCompile(`^(\d{1,9})([.)](\s|$))`)
)

// escapeBlock keeps the start of a line of text from reading as a heading,
// a quote, a list or a rule.
func escapeBlock(line string) string {
	if blockStart.MatchString(line) {
		return `\` + line
	}
	return numberStart.ReplaceAllString(line, `$1\$2`) // a backslash before a digit would show
}

func (w *mdWriter) prefix() string { return w.pre }

// newline ends the line; an empty one in a quote is ">".
func (w *mdWriter) newline() {
	line := w.cur.String()
	if !w.started {
		line = w.prefix()
	}
	w.lines = append(w.lines, strings.TrimRight(line, " "))
	w.cur.Reset()
	w.started = false
}

func (w *mdWriter) lineBreak() {
	if w.started && !w.marker {
		w.newline()
	}
}

func (w *mdWriter) lineBreakIf(cond bool) {
	if cond {
		w.lineBreak()
	}
}

// blank puts a blank line before what comes next.
func (w *mdWriter) blank() {
	if w.marker {
		return
	}
	w.lineBreak()
	if len(w.lines) > 0 && !isBlank(w.lines[len(w.lines)-1]) {
		w.newline()
	}
}

func isBlank(line string) bool { return strings.Trim(line, "> ") == "" }

// finish joins the lines, without blank ones at either end or two in a row.
func (w *mdWriter) finish() string {
	w.lineBreak()
	var out []string
	for _, l := range w.lines {
		l = strings.TrimRight(l, " ")
		if isBlank(l) && (len(out) == 0 || isBlank(out[len(out)-1])) {
			continue
		}
		out = append(out, l)
	}
	for len(out) > 0 && isBlank(out[len(out)-1]) {
		out = out[:len(out)-1]
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}

var spaces = regexp.MustCompile(`[ \t\r\n\f\x{00a0}]+`)

func collapse(s string) string { return spaces.ReplaceAllString(s, " ") }

// webAddress is a web address that is linked again when sent (goldmark's
// Linkify), so it's left as it is.
var webAddress = regexp.MustCompile("https?://[-a-zA-Z0-9@:%._+~#=]{1,256}\\.[a-z]+(?::\\d+)?(?:[/#?][-a-zA-Z0-9@:%_+.~#$!?&/=();,'^{}\\[\\]]*)?")

// escape backslashes what Markdown would read as formatting, but in web
// addresses starting a word, which it doesn't read.
func escape(s string) string {
	var b strings.Builder
	at := 0
	for _, m := range webAddress.FindAllStringIndex(s, -1) {
		if m[0] > 0 && !strings.ContainsRune(" \n(<", rune(s[m[0]-1])) {
			continue
		}
		b.WriteString(escapeText(s[at:m[0]]) + s[m[0]:m[1]])
		at = m[1]
	}
	return b.String() + escapeText(s[at:])
}

// entity is what Markdown would read as a character written in HTML.
var entity = regexp.MustCompile(`&(#\d+|#[xX][0-9a-fA-F]+|[A-Za-z][A-Za-z0-9]*);`)

// escapeText is escape for the rest. An underscore inside a word
// (file_name) is left alone: Markdown doesn't read it.
func escapeText(s string) string {
	var b strings.Builder
	r := []rune(s)
	for i, c := range r {
		switch {
		case strings.ContainsRune("\\*`[]~", c), c == '<' && i < len(r)-1 && r[i+1] == '!': // "<!--": escapes don't work in a comment
			b.WriteRune('\\')
		case c == '_' && !(i > 0 && i < len(r)-1 && isWordRune(r[i-1]) && isWordRune(r[i+1])):
			b.WriteRune('\\')
		}
		b.WriteRune(c)
	}
	return entity.ReplaceAllString(b.String(), `\$0`)
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// text is all the text under n, as is.
func text(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(text(c))
	}
	return b.String()
}
