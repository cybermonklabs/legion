package record

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// MessagePost is a Dispatch message body. The runner posts it as Posted: the body, then its outbox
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

// SendKey is the dedupe key the outbox publishes the next attempt of row, whose payload is
// payload, under, and the one place that key is made: a notice's (Notice.PublishKey), an update
// ask's, which names the claim it asks (UpdateAskKey, the claim named in project, the daemon's
// project token, as UpdateAsk.ClaimOf names it), or every other row's own (OutboxPublishKey), after
// the refusals the row met (AfterRefusals, OutboxRow.Refusals).
func SendKey(row OutboxRow, payload OutboxPayload, project string) (string, error) {
	key := OutboxPublishKey(row.ID, row.CreatedAt)
	switch payload := payload.(type) {
	case Notice:
		key = payload.PublishKey(row)
	case UpdateAsk:
		token, err := payload.ClaimOf(project, row.Issue)
		if err != nil {
			return "", fmt.Errorf("the key of outbox row %d: the %s of %s: %w", row.ID, payload.Role, row.Issue, err)
		}
		key = UpdateAskKey(token, row.ID, row.CreatedAt)
	}
	return AfterRefusals(key, row.Refusals), nil
}

// ParseOutboxKey is the row id, the created_at and the count of refusals an outbox key names, and
// whether key is one: the id and the created_at, in UTC, of a key OutboxPublishKey writes, with the
// count AfterRefusals put after it, 0 where it put none, and the id alone, with the zero time and
// no count, of one OutboxKey writes, the form of a release before OutboxPublishKey, which a row in
// flight across that upgrade still names. Each number is read only in the one form
// strconv.FormatInt writes a positive int64, so one attempt of one row has one key.
func ParseOutboxKey(key string) (id int64, createdAt time.Time, refusals int, ok bool) {
	base, refusals := cutRefusals(key)
	rest, found := strings.CutPrefix(base, outboxKeyPrefix)
	if !found {
		return 0, time.Time{}, 0, false
	}
	id, createdAt, ok = parseRowAt(rest)
	if !ok || (refusals > 0 && createdAt.IsZero()) {
		return 0, time.Time{}, 0, false
	}
	return id, createdAt, refusals, true
}

// refusalsMark parts the key of a message from the count of the listener's refusals of it that
// AfterRefusals puts after that key.
const refusalsMark = ":r"

// AfterRefusals is the dedupe key an attempt to send a message goes out under once the listener
// has refused refusals earlier attempts of it: key itself before any refusal, and key, then :r and
// the count, from the first on. The role service a listener hands the daemon's sends to answers a
// publication id with the outcome it recorded for that id for 72 hours, a refusal included, so an
// attempt under a key it refused would meet that refusal however soon a session that takes the
// message holds the role. Each refusal raises the count, so no attempt after a refusal goes out
// under a key an earlier attempt sent. Every other retry sends the key its last attempt sent, so a
// message the listener may have taken is recognised as the same message.
func AfterRefusals(key string, refusals int) string {
	if refusals <= 0 {
		return key
	}
	return key + refusalsMark + strconv.Itoa(refusals)
}

// cutRefusals is key without the count of refusals AfterRefusals put after it, and that count:
// key itself and 0 where it carries none, the count read only in the one form strconv.Itoa writes
// a positive int.
func cutRefusals(key string) (string, int) {
	at := strings.LastIndex(key, refusalsMark)
	if at < 0 {
		return key, 0
	}
	count, ok := keyNumber(key[at+len(refusalsMark):])
	if !ok {
		return key, 0
	}
	return key[:at], int(count)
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

// Posted is the message the runner posts for row id: the body, then the row's marker.
func (m MessagePost) Posted(id int64) string {
	return m.Body + messageSeparator + MessageMarker(id)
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
