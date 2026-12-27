package bus

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
)

const commentSendPrefix = "dispatch-send:v1:"

// CommentSendMsgID is the base of the Nats-Msg-Id of a comment's send that delivery describes. key
// is the send's raw key, which an unmarked send keeps.
//
// A marked send is named by its comment, target and mode in place of the comment's key, behind
// whatever key puts in front of the comment, or behind the whole of a key that does not name it. So
// the stream takes each try of a send for a repeat, also under a later attempt or with an edited
// text. A person's Retry that has a number is named by the number and its version of the text too,
// so the stream keeps it beside the send before it.
//
// It refuses a mark that is incomplete, or whose ids are not the ones Dispatch makes of its other
// members, and a comment or target that is not UTF-8, since JSON gives two such names one spelling.
// It does not know who wrote the mark: a caller passes only what Dispatch sent.
func CommentSendMsgID(key string, delivery contracts.DispatchCommentDelivery) (string, error) {
	if delivery.EventKey == "" {
		if delivery.EventID != "" || delivery.Retry || delivery.RetryKey != "" || delivery.RetryNumber != nil {
			return "", fmt.Errorf("comment send %q has marks and no event key", delivery.CommentID)
		}
		return key, nil
	}
	version, err := commentSendVersion(delivery)
	if err != nil {
		return "", err
	}
	parts := append(make([]any, 0, 5), delivery.CommentID, delivery.Target, delivery.Mode)
	if delivery.RetryNumber != nil {
		parts = append(parts, *delivery.RetryNumber, version)
	}
	send, err := commentTupleID(commentSendPrefix, parts...)
	if err != nil {
		return "", err
	}
	path, _, named := strings.Cut(key, delivery.CommentID)
	if named {
		return path + send, nil
	}
	if key == "" {
		return send, nil
	}
	return key + "." + send, nil
}

func commentSendVersion(delivery contracts.DispatchCommentDelivery) (string, error) {
	event, fromDispatch := strings.CutPrefix(delivery.EventKey, "dispatch-")
	if id, canonical := canonicalInt(event); !fromDispatch || !canonical || id < 1 {
		return "", fmt.Errorf("comment send's event key %q names no Dispatch event", delivery.EventKey)
	}
	if delivery.Attempt < 1 {
		return "", fmt.Errorf("comment send's attempt %d is not positive", delivery.Attempt)
	}
	if delivery.CommentID == "" || delivery.Target == "" || !utf8.ValidString(delivery.CommentID) || !utf8.ValidString(delivery.Target) {
		return "", fmt.Errorf("comment send names comment %q and target %q", delivery.CommentID, delivery.Target)
	}
	switch delivery.Mode {
	case "aside", "btw", "steer":
	default:
		return "", fmt.Errorf("comment send's mode %q is not a delivery mode", delivery.Mode)
	}

	identity, prefix := delivery.EventID, contracts.DispatchCommentEventIDPrefix
	var version string
	parts := []any{nil, nil, nil, nil, &version}
	if delivery.Retry {
		identity, prefix = delivery.RetryKey, contracts.DispatchCommentRetryKeyPrefix
		parts = []any{nil, nil, nil, &version, nil}
	}
	encoded, marked := strings.CutPrefix(identity, prefix)
	if !marked {
		return "", fmt.Errorf("comment send identity %q does not open with %q", identity, prefix)
	}
	tuple, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode comment send identity %q: %w", identity, err)
	}
	if err := json.Unmarshal(tuple, &parts); err != nil {
		return "", fmt.Errorf("read the parts of comment send identity %q: %w", identity, err)
	}
	if _, canonical := canonicalInt(version); version != "" && !canonical {
		return "", fmt.Errorf("comment send's event id %q holds the text version %q", delivery.EventID, version)
	}
	eventID, err := commentTupleID(contracts.DispatchCommentEventIDPrefix, delivery.CommentID, delivery.Target, delivery.Attempt, delivery.Mode, version)
	if err != nil {
		return "", err
	}
	if delivery.EventID != eventID {
		return "", fmt.Errorf("comment send's event id %q does not match its members", delivery.EventID)
	}

	if !delivery.Retry {
		if delivery.RetryKey != "" || delivery.RetryNumber != nil {
			return "", fmt.Errorf("comment send %q has a retry key or number and is no Retry", delivery.EventID)
		}
		return version, nil
	}
	if delivery.RetryNumber != nil && *delivery.RetryNumber < 1 {
		return "", fmt.Errorf("comment send's retry number %d is not positive", *delivery.RetryNumber)
	}
	retryKey, err := commentTupleID(contracts.DispatchCommentRetryKeyPrefix, delivery.EventKey, delivery.Target, delivery.Mode, version, delivery.RetryNumber)
	if err != nil {
		return "", err
	}
	if delivery.RetryKey != retryKey {
		return "", fmt.Errorf("comment send's retry key %q does not match its members", delivery.RetryKey)
	}
	return version, nil
}

func commentTupleID(prefix string, parts ...any) (string, error) {
	tuple, err := json.Marshal(parts)
	if err != nil {
		return "", fmt.Errorf("encode the parts of a %s id: %w", prefix, err)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(tuple), nil
}

func canonicalInt(text string) (int64, bool) {
	number, err := strconv.ParseInt(text, 10, 64)
	return number, err == nil && strconv.FormatInt(number, 10) == text
}
