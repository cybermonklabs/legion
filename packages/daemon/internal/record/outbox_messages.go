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
	return escapeParties(m.Body) + messageSeparator + MessageMarker(id)
}

var referenceSpan = regexp.MustCompile("(?:dispatch://|https?://(?:\\[[0-9A-Fa-f:.]+\\])?)[^\t\n\f\r \\p{Z}<>\"'`\\[\\]|]+")

func escapeParties(body string) string {
	for {
		escaped := escapePartiesOnce(body)
		if escaped == body {
			return body
		}
		body = escaped
	}
}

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

func partyAddress(body string, start, end int) bool {
	if namesParty(body, start, end) {
		return true
	}
	if end == len(body) || body[end] != '\'' || !strings.HasSuffix(body[:start], "](") ||
		!strings.HasPrefix(body[start:end], "dispatch://person/") {
		return false
	}
	width := strings.IndexAny(body[end:], "():/ \t\r\n\\<>{}[]\"")
	return width >= 0 && body[end+width] == ')' && namesParty(body, start, end+width)
}

func namesParty(body string, start, end int) bool {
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

const maxTargetBytes = 2048

var (
	roleToken   = regexp.MustCompile(`^[a-z0-9-]+$`)
	personLogin = regexp.MustCompile(`^[a-z0-9._%+'-]+@[a-z0-9-]+(\.[a-z0-9-]+)+$`)
)

func sessionID(value string) bool {
	return value != "" && !strings.ContainsFunc(value, func(r rune) bool {
		return strings.ContainsRune(`/?#<>"'`+"`"+`[]|`, r) || r == '\ufeff' ||
			unicode.IsSpace(r) || unicode.Is(unicode.Z, r) || unicode.IsControl(r)
	})
}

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

func LongestPost(body string) string {
	return MessagePost{Body: body}.Posted(math.MaxInt64)
}
