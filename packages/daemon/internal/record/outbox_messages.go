package record

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchbody"
	"github.com/sjawhar/envoy/dispatchbody/lineending"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type MessagePost struct {
	Body             string                   `json:"body"`
	Artifact         *MessageArtifact         `json:"artifact,omitempty"`
	HookPrompts      *UndeliveredHookPrompts  `json:"hook_prompts,omitempty"`
	NoticeFallback   bool                     `json:"notice_fallback,omitempty"`
	AssigneeDelivery *AssigneeMessageDelivery `json:"assignee_delivery,omitempty"`
}

// AssigneeMessageDelivery sends a message's body to the issue's assignee, or the project's default assignee, as an
// issue message with notify_assignee. DefectID names a closed root's check defect the message asks about,
// ProjectQuestion a project's upgrade question, and RootRanOut the claim of a tree root architect that ended with a
// failure budget spent and that the daemon does not start again.
type AssigneeMessageDelivery struct {
	DefectID        int64       `json:"defect_id,omitempty"`
	ProjectQuestion bool        `json:"project_question,omitempty"`
	RootRanOut      claim.Token `json:"root_ran_out,omitempty"`
	FirstAttemptAt  *time.Time  `json:"first_attempt_at,omitempty"`
}

type UndeliveredHookPrompts struct {
	Role       claim.Role `json:"role"`
	Paragraphs []string   `json:"paragraphs"`
}

type MessageArtifact struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

const MaxMessageArtifactBytes = 1 << 20

func (MessagePost) OutboxKind() OutboxKind { return OutboxKindDispatchMessage }

const (
	messageSeparator   = "\n\n"
	messageMarkerOpen  = "<!-- legion-outbox:"
	messageMarkerClose = " -->"
)

func MessageMarker(id int64) string {
	return messageMarkerOpen + strconv.FormatInt(id, 10) + messageMarkerClose
}

const outboxKeyPrefix = "legion-outbox:"

func OutboxKey(id int64) string {
	return outboxKeyPrefix + strconv.FormatInt(id, 10)
}

func OutboxPublishKey(id int64, createdAt time.Time) string {
	return outboxKeyPrefix + rowAt(id, createdAt)
}

// LegacyNoticeCopySource marks each notice copy that an earlier release queued under a key with no timestamp, by the copy's row id.
const LegacyNoticeCopySource = "outbox-notice-legacy-copy"

// SendKey names an attempt, preserving an id-only copied key until its first recorded refusal.
func SendKey(row OutboxRow, payload OutboxPayload, project string, legacyCopy bool) (string, error) {
	key := OutboxPublishKey(row.ID, row.CreatedAt)
	switch payload := payload.(type) {
	case Notice:
		if legacyCopy && payload.ResendOf != 0 && row.Refusals == 0 {
			return OutboxKey(payload.ResendOf), nil
		}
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

func ParseOutboxKey(key string) (id int64, createdAt time.Time, refusals int, ok bool) {
	rest, found := strings.CutPrefix(key, outboxKeyPrefix)
	if !found {
		return 0, time.Time{}, 0, false
	}
	return parseRowAt(rest)
}

const AnswerKeyPrefix = "legion-answer:"

func IsDaemonSendKey(key string) bool {
	return strings.HasPrefix(key, outboxKeyPrefix) || strings.HasPrefix(key, AnswerKeyPrefix) || strings.HasPrefix(key, updateAskKeyPrefix)
}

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

func rowAt(row int64, createdAt time.Time) string {
	return strconv.FormatInt(row, 10) + ":" + strconv.FormatInt(createdAt.UnixMicro(), 10)
}

func parseRowAt(part string) (row int64, createdAt time.Time, refusals int, ok bool) {
	part, refusals = cutRefusals(part)
	digits, micros, timed := strings.Cut(part, ":")
	if row, ok = keyNumber(digits); !ok {
		return 0, time.Time{}, 0, false
	}
	if !timed && refusals > 0 {
		return 0, time.Time{}, 0, false
	}
	if !timed {
		return row, time.Time{}, 0, true
	}
	at, ok := keyNumber(micros)
	if !ok {
		return 0, time.Time{}, 0, false
	}
	return row, time.UnixMicro(at).UTC(), refusals, true
}

func keyNumber(digits string) (int64, bool) {
	if digits == "" || digits[0] < '1' || digits[0] > '9' {
		return 0, false
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	return n, err == nil
}

func (m MessagePost) Posted(id int64) string {
	return dispatchbody.EscapeNoticeParties(m.Body) + messageSeparator + MessageMarker(id)
}

func (m MessagePost) RawPost(id int64) string {
	return lineending.ToLF(m.Body + messageSeparator + MessageMarker(id))
}

func LongestPost(body string) string {
	return MessagePost{Body: body}.Posted(math.MaxInt64)
}
