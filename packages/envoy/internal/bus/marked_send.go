package bus

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

var commentSendMarks = []string{"event_key", "event_id", "retry", "retry_key", "retry_number"}

func commentSendMembers(item contracts.Envelope) (delivery contracts.DispatchCommentDelivery, marked bool, err error) {
	if item.Source != "dispatch" || !strings.Contains(item.Payload, `"delivery"`) {
		return delivery, false, nil
	}
	var frame, members map[string]json.RawMessage
	if json.Unmarshal([]byte(item.Payload), &frame) != nil || json.Unmarshal(frame["delivery"], &members) != nil ||
		!slices.ContainsFunc(commentSendMarks, func(mark string) bool { return members[mark] != nil }) {
		return delivery, false, nil
	}
	if err := json.Unmarshal(frame["delivery"], &delivery); err != nil {
		return contracts.DispatchCommentDelivery{}, false, fmt.Errorf("read the marks of a comment send: %w", err)
	}
	return delivery, true, nil
}

// CommentSendOf is the delivery part of the marked comment send that item carries, and whether it
// carries one. Dispatch alone marks a send, so an item of any other source carries none. An error
// is a mark of Dispatch's that CommentSendMsgID refuses.
func CommentSendOf(item contracts.Envelope) (contracts.DispatchCommentDelivery, bool, error) {
	delivery, marked, err := commentSendMembers(item)
	if err != nil || !marked {
		return contracts.DispatchCommentDelivery{}, false, err
	}
	if _, err := CommentSendMsgID("", delivery); err != nil {
		return contracts.DispatchCommentDelivery{}, false, err
	}
	return delivery, delivery.EventKey != "", nil
}

// CommentSendKey is key as CommentSendMsgID names the marked send that item carries. It is key
// itself for an item that carries none, or whose marks CommentSendMsgID refuses.
func CommentSendKey(item contracts.Envelope, key string) string {
	delivery, marked, err := commentSendMembers(item)
	if err != nil || !marked {
		return key
	}
	named, err := CommentSendMsgID(key, delivery)
	if err != nil {
		return key
	}
	return named
}

// CommentSendBehind is the whole of key with the marked send that item carries behind it, so
// CutCommentSend gives key back. It is key itself where CommentSendKey is.
func CommentSendBehind(item contracts.Envelope, key string) string {
	send := CommentSendKey(item, "")
	if send == "" {
		return key
	}
	return key + "." + send
}

// CutCommentSend is id without the marked send that CommentSendBehind put behind it, and whether
// it held one.
func CutCommentSend(id string) (string, bool) {
	at := strings.LastIndex(id, "."+commentSendPrefix)
	if at < 0 {
		return id, false
	}
	return id[:at], true
}
