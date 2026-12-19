package record

import (
	"math"
	"strconv"
	"strings"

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
// (DisallowUnknownFields), so a rollback strips it first (docs/kubernetes.md, "Rolling back the
// release that names undelivered hook prompts on the issue"); Body then posts as it stands.
//
// Notice, when set, makes the message the one the notice core writes a moved notice on its issue
// as (the daemon's noticeOnIssue): the core's id of that notice. Dispatch refusing such a message for
// good queues no message-refused notice, which the core would write on the same issue in turn; the
// notice's one alert has gone to the alert route already. A release before this field refuses a row
// that carries it, so a rollback strips it first (docs/rollbacks/sections, "Rolling back the
// release whose notice core writes a notice its recipient cannot take on its issue").
type MessagePost struct {
	Body        string                  `json:"body"`
	Artifact    *MessageArtifact        `json:"artifact,omitempty"`
	HookPrompts *UndeliveredHookPrompts `json:"hook_prompts,omitempty"`
	Notice      string                  `json:"notice,omitempty"`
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

// OutboxKey is the dedupe key the runner publishes outbox row id under, so the listener and the
// plugin recognise a retried publish of the row as the same message.
func OutboxKey(id int64) string {
	return outboxKeyPrefix + strconv.FormatInt(id, 10)
}

// ParseOutboxKey is the row id OutboxKey names, and whether key is a key OutboxKey writes.
func ParseOutboxKey(key string) (int64, bool) {
	digits, found := strings.CutPrefix(key, outboxKeyPrefix)
	id, err := strconv.ParseInt(digits, 10, 64)
	return id, found && err == nil && id > 0 && OutboxKey(id) == key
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
