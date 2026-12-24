package record

import (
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

func ParseOutboxKey(key string) (id int64, createdAt time.Time, ok bool) {
	rest, found := strings.CutPrefix(key, outboxKeyPrefix)
	if !found {
		return 0, time.Time{}, false
	}
	return parseRowAt(rest)
}

const AnswerKeyPrefix = "legion-answer:"

func IsDaemonSendKey(key string) bool {
	return strings.HasPrefix(key, outboxKeyPrefix) || strings.HasPrefix(key, AnswerKeyPrefix) || strings.HasPrefix(key, updateAskKeyPrefix)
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
