package pmdoc

import "strings"

const htmlCommentOpener = "<!--"

const htmlCommentDashes = "--"

func bodyRawHTML(value string) string {
	return strings.TrimFunc(withoutHTMLComments(value), jsWhitespace)
}

func withoutHTMLComments(value string) string {
	if indexHTMLComment(value, htmlCommentOpener) < 0 {
		return value
	}
	kept := make([]byte, 0, len(value))
	at := 0
	for {
		taken := htmlCommentOpenerKept(kept, value[at:])
		if taken == 0 {
			opener := indexHTMLComment(value[at:], htmlCommentOpener)
			if opener < 0 {
				break
			}
			kept = append(kept, value[at:at+opener]...)
			at += opener
		}
		kept = kept[:len(kept)-taken]
		closed := htmlCommentEnd(value, at+len(htmlCommentOpener)-taken)
		if closed < 0 {
			return string(kept)
		}
		at = closed
	}
	kept = append(kept, value[at:]...)
	return string(kept)
}

func htmlCommentOpenerKept(kept []byte, rest string) int {
	for taken := len(htmlCommentOpener) - 1; taken > 0; taken-- {
		if len(kept) >= taken && string(kept[len(kept)-taken:]) == htmlCommentOpener[:taken] &&
			strings.HasPrefix(rest, htmlCommentOpener[taken:]) {
			return taken
		}
	}
	return 0
}

func htmlCommentEnd(value string, at int) int {
	if strings.HasPrefix(value[at:], ">") {
		return at + 1
	}
	if strings.HasPrefix(value[at:], "->") {
		return at + 2
	}
	for from := at; ; {
		found := indexHTMLComment(value[from:], htmlCommentDashes)
		if found < 0 {
			return -1
		}
		dashes := from + found
		switch after := value[dashes+len(htmlCommentDashes):]; {
		case strings.HasPrefix(after, ">"):
			return dashes + 3
		case strings.HasPrefix(after, "!>"):
			return dashes + 4
		}
		from = dashes + 1
	}
}

func indexHTMLComment(value, needle string) int {
	found := strings.Index(value, needle)
	scanWork.Add(indexWork(len(value), found, len(needle)))
	return found
}

func readAsBody(node *Node) {
	var kept []*Node
	for index, child := range node.Children {
		if child.Type != "html" {
			readAsBody(child)
			if kept != nil {
				kept = append(kept, child)
			}
			continue
		}
		value := attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value()
		shown := bodyRawHTML(value)
		if shown == "" {
			if kept == nil {
				kept = append(make([]*Node, 0, len(node.Children)), node.Children[:index]...)
			}
			continue
		}
		if shown != value {
			child.Attrs.Core = HTMLAttrs{Value: Some(shown)}
		}
		if kept != nil {
			kept = append(kept, child)
		}
	}
	if kept != nil {
		node.Children = joinTexts(kept)
	}
}
