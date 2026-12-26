package dispatchbody

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const noticeBaseBytes = 1 << 20

// ErrNoticeTooLarge identifies a raw notice whose canonical request exceeds its byte bound.
var ErrNoticeTooLarge = errors.New("canonical notice request exceeds 1048576 bytes")

// ArtifactRefusal carries only the bounded facts of a supplementary artifact refusal.
type ArtifactRefusal struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
}

// Validate checks the status and ASCII code token without interpreting the refusal's meaning.
func (refusal ArtifactRefusal) Validate() error {
	if refusal.Status < 400 || refusal.Status > 599 {
		return errors.New("artifact refusal status must be an integer from 400 through 599")
	}
	if len(refusal.Code) == 0 || len(refusal.Code) > 128 || refusal.Code[0] < 'A' || refusal.Code[0] > 'Z' {
		return errors.New("artifact refusal code must match [A-Z][A-Z0-9_]{0,127}")
	}
	for _, char := range []byte(refusal.Code) {
		if !(char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_') {
			return errors.New("artifact refusal code must match [A-Z][A-Z0-9_]{0,127}")
		}
	}
	return nil
}

// EscapeNoticeParties exposes the receiver's source-party transform to notice acceptance.
func EscapeNoticeParties(body string) string {
	return text.EscapeNoticeParties(body)
}

var noticeMarker = regexp.MustCompile(`\n\n<!-- legion-outbox:([1-9][0-9]*) -->$`)

func noticeMarkerStart(body string) (int, error) {
	match := noticeMarker.FindStringSubmatchIndex(body)
	if match == nil {
		return 0, errors.New("notice must end with a positive int64 legion-outbox row marker")
	}
	if _, err := strconv.ParseInt(body[match[2]:match[3]], 10, 64); err != nil {
		return 0, errors.New("notice row marker must fit a positive int64")
	}
	return match[0], nil
}

// NoticeSource normalizes raw notice intent and requires a final row marker after nonempty text.
func NoticeSource(body string) (normalized string, err error) {
	normalized = lineending.ToLF(body)
	marker, err := noticeMarkerStart(normalized)
	if err != nil {
		return normalized, err
	}
	if strings.TrimSpace(normalized[:marker]) == "" {
		return normalized, errors.New("notice body before its row marker is required")
	}
	return normalized, nil
}

// NoticeInput normalizes raw notice intent and validates its marker, source and canonical bytes.
func NoticeInput(body, session string) (normalized string, err error) {
	normalized, err = NoticeSource(body)
	if err != nil {
		return normalized, err
	}
	if err := Check(normalized); err != nil {
		return normalized, err
	}
	return normalized, CheckNoticeRequest(normalized, session)
}

// CheckNoticeRequest checks the canonical raw body-and-session request against its byte bound.
// The body must be the unchanged output of NoticeSource and have passed Check.
// Call it before adding receiver-generated party escapes or artifact-refusal text.
func CheckNoticeRequest(body, session string) error {
	request := struct {
		Body  string `json:"body"`
		Actor struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"actor"`
	}{Body: body}
	request.Actor.Kind, request.Actor.ID = "session", session
	encoded, err := json.Marshal(request)
	if err != nil {
		return err
	}
	if len(encoded) > noticeBaseBytes {
		return ErrNoticeTooLarge
	}
	return nil
}

const noticeRefusalPrefix = "\n\nDispatch refused the full list that this comment links, with status "

var noticeRefusalSentence = regexp.MustCompile(`\n\nDispatch refused the full list that this comment links, with status [45][0-9]{2} and code [A-Z][A-Z0-9_]{0,127}\.`)

// AppendNoticeRefusal inserts the fixed supplementary sentence before the final row marker.
func AppendNoticeRefusal(body string, refusal ArtifactRefusal) (string, error) {
	if err := refusal.Validate(); err != nil {
		return "", err
	}
	marker, err := noticeMarkerStart(body)
	if err != nil {
		return "", err
	}
	return body[:marker] + fmt.Sprintf("%s%d and code %s.", noticeRefusalPrefix, refusal.Status, refusal.Code) + body[marker:], nil
}

// NoticeMeasuredBody removes only generated party escapes and the last valid refusal sentence.
func NoticeMeasuredBody(body string) string {
	offsets := text.NoticePartyEscapeOffsets(body)
	if len(offsets) != 0 {
		var measured strings.Builder
		measured.Grow(len(body) - len(offsets))
		last := 0
		for _, offset := range offsets {
			measured.WriteString(body[last:offset])
			last = offset + 1
		}
		measured.WriteString(body[last:])
		body = measured.String()
	}
	matches := noticeRefusalSentence.FindAllStringIndex(body, -1)
	if len(matches) == 0 {
		return body
	}
	last := matches[len(matches)-1]
	return body[:last[0]] + body[last[1]:]
}
