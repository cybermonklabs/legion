package contracts

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// NoticeNamingForm is how a sender notice names the message that it is about.
type NoticeNamingForm string

// The forms of a naming: a message's first line, a Dispatch comment or message by its reference,
// and any other Dispatch event by its event id alone.
const (
	NoticeNamingSummary       NoticeNamingForm = "summary"
	NoticeNamingDispatchPost  NoticeNamingForm = "dispatch_post"
	NoticeNamingDispatchEvent NoticeNamingForm = "dispatch_event"
)

const (
	noticeNamingRunes = 160
	noticeNamingBytes = 960
)

// NoticeNaming is what a sender notice needs to name its message once the message's payload is
// gone. A summary holds the first line that OneLineSummary gives, which can be empty. A Dispatch
// post holds its kind, message or comment, its id, and its owner: an issue key, or a project key
// and an artifact slug for a comment on a project document. A Dispatch event holds nothing more.
type NoticeNaming struct {
	Form         NoticeNamingForm
	Summary      string
	PostKind     string
	PostID       string
	IssueKey     string
	ProjectKey   string
	ArtifactSlug string
}

var dispatchPostKinds = map[string]string{
	"message":    "message",
	"comment":    "comment",
	"suggestion": "comment",
}

// NoticeNamingOf returns the naming of item. A message from any source but dispatch is named by its
// first line. No Dispatch frame is quoted, because its author can edit or delete the post: a
// comment's or a message's frame is named by its reference, and every other frame, one whose
// payload names no reference among them, is an event. So is a post whose id, counted at each of its
// two places in the notice, and owner come to more than 160 runes or 960 JSON-escaped bytes, since
// a cut reference would point nowhere.
func NoticeNamingOf(item Envelope) NoticeNaming {
	if item.Source != "dispatch" {
		return NoticeNaming{Form: NoticeNamingSummary, Summary: OneLineSummary(item.PayloadSummary)}
	}
	var event struct {
		Type     string `json:"type"`
		IssueKey string `json:"issue_key"`
		Payload  struct {
			ID           string `json:"id"`
			ProjectKey   string `json:"project_key"`
			ArtifactSlug string `json:"artifact_slug"`
		} `json:"payload"`
	}
	eventOnly := NoticeNaming{Form: NoticeNamingDispatchEvent}
	if json.Unmarshal([]byte(item.Payload), &event) != nil {
		return eventOnly
	}
	prefix, _, _ := strings.Cut(event.Type, ".")
	post := NoticeNaming{Form: NoticeNamingDispatchPost, PostKind: dispatchPostKinds[prefix], PostID: event.Payload.ID, IssueKey: event.IssueKey}
	if post.IssueKey == "" {
		post.ProjectKey, post.ArtifactSlug = event.Payload.ProjectKey, event.Payload.ArtifactSlug
	}
	if post.Validate(item.Source) != nil {
		return eventOnly
	}
	return post
}

// Validate refuses a naming that NoticeNamingOf gives no message of source.
func (n NoticeNaming) Validate(source string) error {
	dispatch := source == "dispatch"
	switch n.Form {
	case NoticeNamingSummary:
		if dispatch || n != (NoticeNaming{Form: n.Form, Summary: n.Summary}) || OneLineSummary(n.Summary) != n.Summary {
			return fmt.Errorf("a message from %q is not named by the first line %q alone", source, n.Summary)
		}
		return nil
	case NoticeNamingDispatchEvent:
		if !dispatch || n != (NoticeNaming{Form: n.Form}) {
			return fmt.Errorf("a message from %q is not named by its event id alone", source)
		}
		return nil
	case NoticeNamingDispatchPost:
	default:
		return fmt.Errorf("%q is no naming form", n.Form)
	}
	onIssue := n.IssueKey != "" && n.ProjectKey == "" && n.ArtifactSlug == ""
	onDocument := n.IssueKey == "" && n.ProjectKey != "" && n.ArtifactSlug != "" && n.PostKind == "comment"
	switch {
	case !dispatch || n.Summary != "" || n.PostKind != "message" && n.PostKind != "comment" || n.PostID == "" || !onIssue && !onDocument:
		return fmt.Errorf("the naming %+v of a message from %q is no Dispatch post on one owner", n, source)
	}
	parts := []string{n.PostID, n.PostID, n.IssueKey, n.ProjectKey, n.ArtifactSlug}
	runes, bytes := 0, 0
	for _, part := range parts {
		runes += utf8.RuneCountInString(part)
	}
	if runes > noticeNamingRunes {
		return fmt.Errorf("the Dispatch post's reference takes %d runes, past %d", runes, noticeNamingRunes)
	}
	for _, part := range parts {
		bytes += escapedLen(part)
	}
	if bytes > noticeNamingBytes {
		return fmt.Errorf("the Dispatch post's reference takes %d escaped bytes, past %d", bytes, noticeNamingBytes)
	}
	return nil
}

var asciiEscaped = func() (n [utf8.RuneSelf]int) {
	for c := range n {
		encoded, _ := json.Marshal(string(rune(c)))
		n[c] = len(encoded) - 2
	}
	return n
}()

// escapedRune returns the bytes that json.Marshal writes for the first rune of s, and its size in s.
func escapedRune(s string) (escaped, size int) {
	r, size := utf8.DecodeRuneInString(s)
	switch {
	case r < utf8.RuneSelf:
		return asciiEscaped[r], size
	case r == utf8.RuneError && size == 1, r == '\u2028', r == '\u2029':
		return len(`\ufffd`), size
	}
	return size, size
}

// escapedLen returns the bytes that json.Marshal writes for s between its quotes.
func escapedLen(s string) int {
	n := 0
	for i := 0; i < len(s); {
		escaped, size := escapedRune(s[i:])
		n += escaped
		i += size
	}
	return n
}
