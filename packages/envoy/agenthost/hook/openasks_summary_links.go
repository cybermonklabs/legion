package hook

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agenthost/hookkit"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const summaryStandIn = "http://dispatch.invalid"

// LinkBaseOf is linkBaseOf(url): url when it is a plain http(s) URL, else "" (no base).
func LinkBaseOf(url string) string {
	if hookkit.IsCleanURL(url) {
		return url
	}
	return ""
}

// LinkFor is linkFor(href, linkBase) as the text JavaScript prints for it; linkBase "" stands for no
// base. Where JavaScript throws (LinkForJS gives that throw), it gives "".
func LinkFor(href any, linkBase string) string {
	link, err := LinkForJS(href, linkBase)
	if err != nil {
		return ""
	}
	return link
}

// LinkForJS is linkFor(href, linkBase) turned into text, as a template string does; linkBase "" stands
// for no base. The error is what JavaScript throws: a URIError for a document page whose slug does not
// decode, or the TypeError of an href that does not turn into a string.
func LinkForJS(href any, linkBase string) (string, error) {
	raw, err := summaryText(href)
	if err != nil {
		return "", err
	}
	if linkBase != "" {
		base, err := hookkit.ParseURL(linkBase, nil)
		if err != nil {
			return raw, nil
		}
		resolved, err := hookkit.ParseURL(raw, base)
		if err != nil {
			return raw, nil
		}
		return resolved.Href(), nil
	}
	standIn, _ := hookkit.ParseURL(summaryStandIn, nil)
	page, err := hookkit.ParseURL(raw, standIn)
	if err != nil {
		return raw, nil
	}
	ref, ok, err := summaryDispatchRef(page.Href(), summaryStandIn)
	if err != nil || !ok {
		return raw, err
	}
	return ref, nil
}

var (
	summaryIssueKey     = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*$`)
	summaryVersion      = regexp.MustCompile(`^[1-9][0-9]*$`)
	summaryAgentPage    = regexp.MustCompile(`^/agents/([^/]+)/artifacts/([^/]+)/?$`)
	summaryDocumentPage = regexp.MustCompile(`^/projects/([A-Z][A-Z0-9]{1,9})/documents/([^/]+)/?$`)
)

type summaryIssuePage struct {
	key, page, artifact, ask, comment, message           string
	hasPage, hasArtifact, hasAsk, hasComment, hasMessage bool
}

func summaryDispatchRef(value, server string) (string, bool, error) {
	url, err := hookkit.ParseURL(value, nil)
	if err != nil {
		return "", false, nil
	}
	serverURL, err := hookkit.ParseURL(server, nil)
	if err != nil || url.Origin() != serverURL.Origin() {
		return "", false, nil
	}
	params := url.SearchParams()
	param := func(name string) (string, bool) {
		for _, pair := range params {
			if pair[0] == name {
				return pair[1], true
			}
		}
		return "", false
	}
	versionOf := func(name string) string {
		if value, ok := param(name); ok && summaryVersion.MatchString(value) {
			return "@v" + value
		}
		return ""
	}
	blockOf := func(versionName string) string {
		hash, isBlock := strings.CutPrefix(url.Hash(), "#b-")
		if !isBlock {
			return ""
		}
		id, ok := summaryDecodeBlockID(hash)
		if !ok {
			return ""
		}
		if versionName != "" {
			if value, ok := param(versionName); ok && value != "" {
				return ""
			}
		}
		return "#b-" + text.EncodeBlockID(id)
	}
	if issue, ok := summaryMatchIssuePage(url.Pathname()); ok {
		ref := "dispatch://" + issue.key
		version := versionOf("v")
		if issue.page == "spec" || issue.hasArtifact {
			kind, id, found, refused := summaryItemFromSearch(url.Search())
			if refused {
				return "", false, nil
			}
			if found {
				return ref + "/" + kind + "/" + id, true, nil
			}
		}
		switch {
		case issue.page == "spec" && version != "":
			return ref + "/artifact/spec" + version, true, nil
		case issue.page == "spec":
			return ref + "/spec" + blockOf("v"), true, nil
		case issue.hasPage:
			reference := issue.page
			if _, tab, ok := text.IssueTab(issue.page, false); ok && issue.page != "log" {
				reference = tab
			}
			return ref + "/" + reference, true, nil
		case issue.hasArtifact:
			slug, err := summaryDecodeURIComponent(issue.artifact)
			if err != nil {
				return "", false, err
			}
			return ref + "/artifact/" + slug + version + blockOf("v"), true, nil
		case issue.hasAsk:
			return ref + "/ask/" + issue.ask + blockOf(""), true, nil
		case issue.hasComment:
			return ref + "/comment/" + issue.comment + blockOf(""), true, nil
		case issue.hasMessage:
			return ref + "/message/" + issue.message + blockOf(""), true, nil
		}
		return ref, true, nil
	}
	if agent := summaryAgentPage.FindStringSubmatch(url.Pathname()); agent != nil {
		session, err := summaryDecodeURIComponent(agent[1])
		if err != nil {
			return "", false, nil
		}
		slug, err := summaryDecodeURIComponent(agent[2])
		if err != nil {
			return "", false, nil
		}
		return "dispatch://agent/" + session + "/artifact/" + slug + versionOf("v"), true, nil
	}
	document := summaryDocumentPage.FindStringSubmatch(url.Pathname())
	if document == nil {
		return "", false, nil
	}
	slug, err := summaryDecodeURIComponent(document[2])
	if err != nil {
		return "", false, err
	}
	ref := "dispatch://" + document[1] + "/artifact/" + slug
	kind, id, found, refused := summaryItemFromSearch(url.Search())
	switch {
	case refused:
		return "", false, nil
	case found:
		return ref + "/" + kind + "/" + id, true, nil
	}
	return ref + versionOf("version") + blockOf("version"), true, nil
}

func summaryMatchIssuePage(pathname string) (summaryIssuePage, bool) {
	rest, ok := strings.CutPrefix(pathname, "/issues/")
	if !ok {
		return summaryIssuePage{}, false
	}
	key, tail, _ := strings.Cut(rest, "/")
	if !summaryIssueKey.MatchString(key) {
		return summaryIssuePage{}, false
	}
	issue := summaryIssuePage{key: key}
	if !strings.Contains(rest, "/") {
		return issue, true
	}
	tail = strings.TrimSuffix(tail, "/")
	if tail == "" {
		return issue, !strings.HasSuffix(rest, "//")
	}
	segment, item, several := strings.Cut(tail, "/")
	if segment == "" {
		return summaryIssuePage{}, false
	}
	if !several {
		if _, _, tab := text.IssueTab(segment, false); tab || segment == "spec" || segment == "decisions" || segment == "log" {
			issue.page, issue.hasPage = segment, true
			return issue, true
		}
		return summaryIssuePage{}, false
	}
	if item == "" || strings.Contains(item, "/") {
		return summaryIssuePage{}, false
	}
	switch {
	case text.IsIssueDocumentSegment(segment):
		issue.artifact, issue.hasArtifact = item, true
	case segment == "asks":
		issue.ask, issue.hasAsk = item, true
	case segment == "comments":
		issue.comment, issue.hasComment = item, true
	case segment == "messages":
		issue.message, issue.hasMessage = item, true
	default:
		return summaryIssuePage{}, false
	}
	return issue, true
}

func summaryItemFromSearch(search string) (kind, id string, found, refused bool) {
	var ask, comment string
	hasAsk, hasComment := false, false
	for _, pair := range hookkit.ParseSearchParams(strings.TrimPrefix(search, "?")) {
		switch {
		case pair[0] == "ask" && !hasAsk:
			ask, hasAsk = pair[1], true
		case pair[0] == "comment" && !hasComment:
			comment, hasComment = pair[1], true
		}
	}
	if !hasAsk && !hasComment {
		return "", "", false, false
	}
	if hasAsk && hasComment {
		return "", "", false, true
	}
	raw, kind := ask, "ask"
	if !hasAsk {
		raw, kind = comment, "comment"
	}
	if raw == "" || strings.Contains(raw, "/") {
		return "", "", false, true
	}
	id, err := summaryDecodeURIComponent(raw)
	if err != nil || summaryHasControl(id) {
		return "", "", false, true
	}
	return kind, id, true, false
}

func summaryDecodeBlockID(encoded string) (string, bool) {
	if encoded == "" || strings.Contains(encoded, "@") {
		return "", false
	}
	id, err := summaryDecodeURIComponent(encoded)
	if err != nil || id == "" || summaryHasControl(id) {
		return "", false
	}
	return id, true
}

func summaryHasControl(value string) bool {
	return strings.ContainsFunc(value, func(r rune) bool { return unicode.Is(unicode.Cc, r) })
}

var summaryURIError = &JSError{Class: "URIError", Message: "URI error"}

func summaryDecodeURIComponent(value string) (string, error) {
	if !strings.Contains(value, "%") {
		return value, nil
	}
	var out strings.Builder
	for at := 0; at < len(value); {
		if value[at] != '%' {
			out.WriteByte(value[at])
			at++
			continue
		}
		first, ok := summaryEscapedByte(value, at)
		if !ok {
			return "", summaryURIError
		}
		at += 3
		if first < 0x80 {
			out.WriteByte(first)
			continue
		}
		size := 0
		switch {
		case first&0xe0 == 0xc0:
			size = 2
		case first&0xf0 == 0xe0:
			size = 3
		case first&0xf8 == 0xf0:
			size = 4
		default:
			return "", summaryURIError
		}
		sequence := []byte{first}
		for len(sequence) < size {
			next, ok := summaryEscapedByte(value, at)
			if !ok || next&0xc0 != 0x80 {
				return "", summaryURIError
			}
			sequence = append(sequence, next)
			at += 3
		}
		if !utf8.Valid(sequence) {
			return "", summaryURIError
		}
		out.Write(sequence)
	}
	return out.String(), nil
}

func summaryEscapedByte(value string, at int) (byte, bool) {
	if at+2 >= len(value) || value[at] != '%' {
		return 0, false
	}
	high, okHigh := summaryHexDigit(value[at+1])
	low, okLow := summaryHexDigit(value[at+2])
	return high<<4 | low, okHigh && okLow
}

func summaryHexDigit(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}
