package record

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type MessagePost struct {
	Body        string                  `json:"body"`
	Artifact    *MessageArtifact        `json:"artifact,omitempty"`
	HookPrompts *UndeliveredHookPrompts `json:"hook_prompts,omitempty"`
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

func rowAt(row int64, createdAt time.Time) string {
	return strconv.FormatInt(row, 10) + ":" + strconv.FormatInt(createdAt.UnixMicro(), 10)
}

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

func (m MessagePost) Posted(id int64) string {
	return m.Body + messageSeparator + MessageMarker(id)
}

func LongestPost(body string) string {
	return MessagePost{Body: body}.Posted(math.MaxInt64)
}
