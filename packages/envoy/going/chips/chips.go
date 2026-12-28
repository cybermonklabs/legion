package chips

import (
	"cmp"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type Items interface {
	IssueChip(key string) (status, title string, found bool)
	DocumentName(owner, slug string) (string, bool)
	ItemText(kind, issue, id string) (string, bool)
}

const pageOrigin = "http://dispatch.invalid"

var pageOrigins = text.ServerOrigins(pageOrigin, nil, nil)

var issueTabLink = regexp.MustCompile(`^(dispatch://|/issues/)(` + text.IssueKeyShape + `)/([a-z]+)$`)

type Target struct {
	ref         text.Ref
	tab, tabRef string
}

func ParseTarget(href string) (Target, bool) {
	value, origins := href, text.Origins{}
	switch {
	case strings.HasPrefix(href, "dispatch://"):
	case strings.HasPrefix(href, "/"):
		value, origins = pageOrigin+href, pageOrigins
	default:
		return Target{}, false
	}
	page := href
	if !strings.HasPrefix(href, "dispatch://") {
		page, _, _ = strings.Cut(page, "#")
		page, _, _ = strings.Cut(page, "?")
	}
	if match := issueTabLink.FindStringSubmatch(page); match != nil {
		if tab, tabRef, ok := text.IssueTab(match[3], match[1] == "dispatch://"); ok {
			return Target{ref: text.Ref{Kind: "issue", IssueKey: match[2], ID: match[2]}, tab: tab, tabRef: tabRef}, true
		}
	}
	ref, ok := text.ParseRef(value, origins)
	if !ok || (ref.Kind != "issue" && ref.Kind != "artifact" && ref.Kind != "ask" && ref.Kind != "comment" &&
		ref.Kind != "message" && ref.Kind != "block") {
		return Target{}, false
	}
	return Target{ref: ref}, true
}

func (t Target) Words(items Items) string {
	words, _, _ := t.drawn(items)
	return words
}

func (t Target) drawn(items Items) (string, string, string) {
	ref := t.ref
	switch {
	case ref.Kind == "issue":
		status, title, found := items.IssueChip(ref.IssueKey)
		switch {
		case !found:
		case t.tab != "":
			return title, ref.IssueKey, title
		default:
			return ref.IssueKey + " · " + statusText(status) + " · " + title, ref.IssueKey, title
		}
	case ref.Kind == "artifact" && ref.Session == "" && ref.IssueKey != "" && ref.ID == "spec":
		if _, title, found := items.IssueChip(ref.IssueKey); found {
			return title, ref.IssueKey, title
		}
	case ref.Kind == "artifact" && ref.Session == "":
		if name, found := items.DocumentName(ref.IssueKey+ref.Project, ref.ID); found {
			return name, "", ""
		}
	case ref.Kind == "ask" || ref.Kind == "comment" || ref.Kind == "message":
		if written, found := items.ItemText(ref.Kind, ref.IssueKey, ref.ID); found {
			return itemHeadline(ref.Kind, written), "", ""
		}
	}
	return t.Reference(), "", ""
}

func (t Target) Reference() string {
	ref := t.ref
	kind := ref.Kind
	if kind == "block" {
		kind = cmp.Or(ref.Item, "artifact")
	}
	var written string
	switch kind {
	case "issue":
		written = ref.IssueKey
		if t.tab != "" {
			written += "/" + t.tab
		}
	case "artifact":
		switch {
		case ref.Session != "":
			written = "agent/" + ref.Session + "/artifact/" + ref.ID
		case ref.IssueKey != "" && ref.ID == "spec":
			written = ref.IssueKey + "/spec"
		default:
			written = ref.IssueKey + ref.Project + "/artifact/" + ref.ID
		}
	default:
		switch {
		case ref.Document != "":
			written = ref.Project + "/artifact/" + ref.Document + "/" + kind + "/" + ref.ID
		case ref.Session != "":
			written = "agent/" + ref.Session + "/" + kind + "/" + ref.ID
		case ref.Role != "":
			written = "role/" + ref.Role + "/" + kind + "/" + ref.ID
		default:
			written = ref.IssueKey + "/" + kind + "/" + ref.ID
		}
	}
	if ref.Kind == "block" {
		written += "#b-" + ref.Block
		if ref.Pin > 0 {
			written += "@v" + strconv.Itoa(ref.Pin)
		}
	}
	return written
}

func (t Target) Short() string {
	ref := t.ref
	kind := ref.Kind
	if kind == "block" {
		kind = cmp.Or(ref.Item, "artifact")
	}
	var written string
	switch {
	case kind == "issue" && t.tab != "":
		written = ref.IssueKey + " " + t.tabRef
	case kind == "issue":
		written = ref.IssueKey
	case kind == "artifact" && ref.Session != "":
		return "agent/" + shortSessionID(ref.Session) + "/" + ref.ID
	case kind == "artifact" && ref.Project != "":
		written = ref.Project + "/" + ref.ID
	case kind == "artifact":
		written = ref.IssueKey + " " + ref.ID
	case ref.Document != "":
		written = ref.Project + "/" + ref.Document + " " + kind
	case ref.Session != "":
		written = "agent/" + shortSessionID(ref.Session) + " " + kind
	case ref.Role != "":
		written = "role/" + ref.Role + " " + kind
	default:
		written = ref.IssueKey + " " + kind
	}
	if ref.Kind == "block" {
		written += " block"
		if ref.Pin > 0 {
			written += " v" + strconv.Itoa(ref.Pin)
		}
	}
	return written
}

func shortSessionID(id string) string {
	if strings.HasPrefix(id, "legion-daemon:") {
		return id
	}
	runes := []rune(id)
	return "session:" + string(runes[:min(len(runes), 8)]) + "…"
}

var StatusWords = map[string]string{
	"triage": "Triage", "icebox": "Icebox", "backlog": "Backlog", "todo": "Todo", "in_progress": "In progress",
	"testing": "Testing", "needs_review": "Needs review", "retro": "Retro", "done": "Done",
}

func statusText(status string) string {
	if words, ok := StatusWords[status]; ok {
		return words
	}
	return status
}

const titleHeadlineMax = 60

func itemHeadline(kind, markdown string) string {
	var words strings.Builder
	plainWords(&words, pmdoc.ReadForDisplay(markdown, texttrees.ModeOfKind(kind)), false)
	line := strings.Join(strings.Fields(words.String()), " ")
	runes := []rune(line)
	if len(runes) <= titleHeadlineMax {
		return line
	}
	head := runes[:titleHeadlineMax+1]
	end := titleHeadlineMax
	for at := len(head) - 1; at >= 0; at-- {
		if unicode.IsSpace(head[at]) {
			if at >= titleHeadlineMax/2 {
				end = at
			}
			break
		}
	}
	return strings.TrimRightFunc(string(runes[:end]), unicode.IsSpace) + "…"
}

func plainWords(out *strings.Builder, node *pmdoc.Node, code bool) {
	for _, child := range node.Children {
		switch child.Type {
		case "text":
			if code || hasMark(child.Marks, "inlineCode") {
				out.WriteString(child.Text)
			} else {
				out.WriteString(shortenReferences(child.Text))
			}
		case "html":
			attrs, _ := child.Attrs.Core.(pmdoc.HTMLAttrs)
			value := attrs.Value.Value()
			out.WriteString(value)
		default:
			out.WriteString(" ")
		}
		plainWords(out, child, code || child.Type == "code_block")
	}
}

func hasMark(marks []pmdoc.Mark, name string) bool {
	for _, mark := range marks {
		if mark.Type == name {
			return true
		}
	}
	return false
}

func shortenReferences(written string) string {
	spans := text.DispatchSpans(written)
	if len(spans) == 0 {
		return written
	}
	var out strings.Builder
	out.Grow(len(written))
	last := 0
	for _, span := range spans {
		named, ok := ParseTarget(written[span[0]:span[1]])
		if !ok {
			continue
		}
		out.WriteString(written[last:span[0]])
		out.WriteString(named.Short())
		last = span[1]
	}
	out.WriteString(written[last:])
	return out.String()
}
