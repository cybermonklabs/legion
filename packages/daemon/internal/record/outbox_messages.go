package record

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// MessagePost is the body of a notice the daemon posts as a comment on its issue, the payload of an
// outbox row of kind dispatch_message. The runner posts it as Posted: the body, then its outbox
// marker. Artifact, when set, is a document the body links (dispatch://<issue>/artifact/<name>):
// the runner puts it on the issue before it posts the body, so the link never comes before its
// document. No message of this release sets Artifact: its one producer was the pod rescue's
// message, removed with the rescue. The field stays because the outbox decodes a
// payload strictly and refuses an unknown field, so a row an older daemon queued with an artifact
// must still decode and still put its document up. It, MessageArtifact and the outbox's upload
// can go once no daemon of a release before this one shares the database and no unsent
// dispatch_message row holds an artifact.
//
// HookPrompts, when set, makes the message the one that names the undelivered hook prompts to one
// role of the issue (UndeliveredHookPrompts), and Body is the text the daemon rendered from it at
// its last write. A release before this field refuses a row that carries it
// (DisallowUnknownFields), so a rollback strips it first (docs/rollbacks/sections/rolling-back-the-release-that-names-undelivered-hook-prompts-on-the-issue.md, "Rolling back the
// release that names undelivered hook prompts on the issue"); Body then posts as it stands.
type MessagePost struct {
	Body        string                  `json:"body"`
	Artifact    *MessageArtifact        `json:"artifact,omitempty"`
	HookPrompts *UndeliveredHookPrompts `json:"hook_prompts,omitempty"`
}

// UndeliveredHookPrompts is what the message on an issue that names its undelivered hook prompts
// to one role holds as data (Store.NameUndeliveredHookPrompt): the role, which is how that role's
// open message is found, and one paragraph for each prompt it names (HookPrompt.Undelivered), in
// the order they ended. Message renders the row's Body from it each time the row is written, so
// the row posts as any message posts.
type UndeliveredHookPrompts struct {
	Role       claim.Role `json:"role"`
	Paragraphs []string   `json:"paragraphs"`
}

// MessageArtifact is the markdown document a message links. Name is the slug Dispatch files it
// under, so the message can link it before it exists: a name that is no slug is refused, since
// Dispatch would file it under another (its artifactSlug). Content is the markdown, at most
// MaxMessageArtifactBytes.
type MessageArtifact struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// MaxMessageArtifactBytes is the most bytes a message's artifact may hold: Dispatch's own bound on
// one markdown document (pmdoc.MaxDocumentBytes), past which it refuses the upload.
const MaxMessageArtifactBytes = 1 << 20

func (MessagePost) OutboxKind() OutboxKind { return OutboxKindDispatchMessage }

// The outbox marker closes every message the runner posts. It names the row, so a retried row
// finds the post it already made instead of posting twice.
const (
	messageSeparator   = "\n\n"
	messageMarkerOpen  = "<!-- legion-outbox:"
	messageMarkerClose = " -->"
)

// MessageMarker is the marker of outbox row id.
func MessageMarker(id int64) string {
	return messageMarkerOpen + strconv.FormatInt(id, 10) + messageMarkerClose
}

// outboxKeyPrefix begins the dedupe key the runner publishes a row under.
const outboxKeyPrefix = "legion-outbox:"

// OutboxKey is the key of outbox row id within its own store, which the daemon keeps its own marks
// of the row's publish under (processed_events: a told catch-up, a parked decision, a disk notice
// handed to the controller, a re-hold).
func OutboxKey(id int64) string {
	return outboxKeyPrefix + strconv.FormatInt(id, 10)
}

// OutboxPublishKey is the dedupe key the runner publishes outbox row id under,
// legion-outbox:<id>:<createdAt in integer microseconds since the epoch>, so the listener and the
// plugin recognise a retried publish of the row as the same message. createdAt is the row's
// created_at as Postgres stored it (OutboxRow.CreatedAt), never a clock read at the publish, so
// every attempt of the row builds one key. The id alone does not tell rows apart: a store made
// afresh, restored from a backup or cloned counts its ids on from a number another store already
// published, and the stream drops a second message under one message id inside its 72-hour
// duplicate window. Two such rows share a key only where the second store's clock read, at the
// row's write, the very microsecond the first store's row of that id was written.
func OutboxPublishKey(id int64, createdAt time.Time) string {
	return outboxKeyPrefix + rowAt(id, createdAt)
}

// ParseOutboxKey is the row id and the created_at an outbox key names, and whether key is one: the
// id and the created_at, in UTC, of a key OutboxPublishKey writes, and the id alone, with the zero
// time, of one OutboxKey writes, the form of a release before OutboxPublishKey, which a row in
// flight across that upgrade still names. Each number is read only in the one form
// strconv.FormatInt writes a positive int64, so one row has one key.
func ParseOutboxKey(key string) (id int64, createdAt time.Time, ok bool) {
	rest, found := strings.CutPrefix(key, outboxKeyPrefix)
	if !found {
		return 0, time.Time{}, false
	}
	return parseRowAt(rest)
}

// rowAt is the part of a key that names a row and its created_at:
// <row>:<createdAt in integer microseconds since the epoch> (OutboxPublishKey, UpdateAskKey).
func rowAt(row int64, createdAt time.Time) string {
	return strconv.FormatInt(row, 10) + ":" + strconv.FormatInt(createdAt.UnixMicro(), 10)
}

// parseRowAt is the row and the created_at, in UTC, of the part rowAt writes, and the row alone,
// with the zero time, of a part that names no created_at, the form of a release before rowAt.
func parseRowAt(part string) (row int64, createdAt time.Time, ok bool) {
	digits, micros, timed := strings.Cut(part, ":")
	if row, ok = keyNumber(digits); !ok {
		return 0, time.Time{}, false
	}
	if !timed {
		return row, time.Time{}, true
	}
	at, ok := keyNumber(micros)
	if !ok {
		return 0, time.Time{}, false
	}
	return row, time.UnixMicro(at).UTC(), true
}

func keyNumber(digits string) (int64, bool) {
	if digits == "" || digits[0] < '1' || digits[0] > '9' {
		return 0, false
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	return n, err == nil
}

// Posted is the post the runner makes for row id: the body, a backslash before the colon of each
// party address it writes (escapeParties), then the row's marker.
func (m MessagePost) Posted(id int64) string {
	return escapeParties(m.Body) + messageSeparator + MessageMarker(id)
}

// referenceSpan is a reference span as Dispatch's text reader finds one (referencePattern and
// referenceEnd in packages/envoy/internal/dispatch/text/refs.go, which this module cannot import):
// a `dispatch://` or `http(s)://` address up to the first whitespace, angle or square bracket,
// quote, backtick or pipe. A `dispatch://` inside an `http(s)://` span is part of that URL.
var referenceSpan = regexp.MustCompile("(?:dispatch://|https?://(?:\\[[0-9A-Fa-f:.]+\\])?)[^\t\n\f\r \\p{Z}<>\"'`\\[\\]|]+")

// escapeParties writes `dispatch\://` for the scheme of each party address in body: an agent's
// with nothing under its session, a role's and a person's (the party kinds of Dispatch's
// references, text.Ref.IsParty), each read as Dispatch reads a reference (partyAddress). Dispatch
// reads a party in a comment's body as a delivery to it, and an address it cannot route as a
// refusal of the whole post, and a notice names a party only to say who acted. A reference to an
// agent's document names no party, and stays a link. A reader of the rendered comment sees the
// address, since markdown drops a backslash before punctuation.
//
// An escape can split a span Dispatch reads as one: a link's address and the address written
// right after the link's `)` are one span, which reads as the link's party alone, and once the
// link's address is escaped the address after it is a span of its own. So the escape passes over
// its own text again until a pass finds no party. Each pass that finds one escapes a `dispatch://`
// for good, so the passes end.
func escapeParties(body string) string {
	for {
		escaped := escapePartiesOnce(body)
		if escaped == body {
			return body
		}
		body = escaped
	}
}

// escapePartiesOnce is one pass of escapeParties over the spans Dispatch reads in body.
func escapePartiesOnce(body string) string {
	var escaped strings.Builder
	last := 0
	for _, span := range referenceSpan.FindAllStringIndex(body, -1) {
		if !partyAddress(body, span[0], span[1]) {
			continue
		}
		escaped.WriteString(body[last:span[0]])
		escaped.WriteString(`dispatch\://`)
		last = span[0] + len("dispatch://")
	}
	if last == 0 {
		return body
	}
	escaped.WriteString(body[last:])
	return escaped.String()
}

// partyAddress is whether the reference span [start, end) of body names a party, read as
// Dispatch's SpanReference reads it: a span that is an inline link's address ends at the link's
// own `)` (linkAddress), and what is left drops the punctuation that trails it in prose
// (trimReference). What is left names a party as Dispatch's parseDispatch reads one: an agent by
// its session with nothing after it, a role by its token or a person by their login.
func partyAddress(body string, start, end int) bool {
	raw, dispatch := strings.CutPrefix(body[start:end], "dispatch://")
	if !dispatch {
		return false
	}
	if strings.HasSuffix(body[:start], "](") {
		raw = linkAddress(raw)
	}
	raw = trimReference(raw)
	kind, id, _ := strings.Cut(raw, "/")
	if len(id) > maxTargetBytes {
		return false
	}
	switch kind {
	case "agent":
		return sessionID(id)
	case "role":
		return roleToken.MatchString(id)
	case "person":
		return personLogin.MatchString(id)
	}
	return false
}

// maxTargetBytes, roleToken and personLogin are the bound of a reference's target and the forms a
// role and a person take in one, as Dispatch reads them (MaxTargetBytes, roleTokenPattern and
// personLoginPattern in packages/envoy/internal/dispatch/text/refs.go): an address past the bound
// or of another form names nobody to Dispatch, and stays as written.
const maxTargetBytes = 2048

var (
	roleToken   = regexp.MustCompile(`^[a-z0-9-]+$`)
	personLogin = regexp.MustCompile(`^[a-z0-9._%+'-]+@[a-z0-9-]+(\.[a-z0-9-]+)+$`)
)

// sessionID is whether value names an agent, as Dispatch's text.IsSessionID reads one: not empty,
// with no `/`, `?` or `#`, no character that ends a reference in text, no whitespace and no
// control character. One with a `/` is a reference to what the agent's conversation owns.
func sessionID(value string) bool {
	return value != "" && !strings.ContainsFunc(value, func(r rune) bool {
		return strings.ContainsRune(`/?#<>"'`+"`"+`[]|`, r) || r == '\ufeff' ||
			unicode.IsSpace(r) || unicode.Is(unicode.Z, r) || unicode.IsControl(r)
	})
}

// linkAddress is raw cut at the first `)` that no `(` in it opened, where CommonMark ends a link's
// address (Dispatch's text.linkAddress).
func linkAddress(raw string) string {
	depth := 0
	for at := range len(raw) {
		switch raw[at] {
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return raw[:at]
			}
			depth--
		}
	}
	return raw
}

// trimReference is raw without the sentence punctuation, emphasis closers and unopened `)` that
// trail it (Dispatch's text.trimReference).
func trimReference(raw string) string {
	opened, closed := strings.Count(raw, "("), strings.Count(raw, ")")
	end := len(raw)
walk:
	for ; end > 0; end-- {
		switch raw[end-1] {
		case '.', ',', ';', ':', '!', '?', '*', '_', '~':
		case ')':
			if opened >= closed {
				break walk
			}
			closed--
		default:
			break walk
		}
	}
	return raw[:end]
}

// LongestPost is the longest text the runner could ever post for body: the post Posted composes,
// for the largest row id a row can carry (outbox ids are a bigserial, so math.MaxInt64 is the
// longest marker there is). A caller that must know, before anything is recorded, whether
// Dispatch would take the post holds this text to Dispatch's bounds rather than the body alone
// (api's closeRoot and the merger's READY completion): the marker is a block of its own after a
// body that ends in a paragraph, and it is code inside a body that ends in an open fence, so a
// body that passes a bound can be a post that does not. It is built by Posted, the function the
// runner itself posts with, so the text checked and the text posted cannot be composed by two
// different rules.
func LongestPost(body string) string {
	return MessagePost{Body: body}.Posted(math.MaxInt64)
}
