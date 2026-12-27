package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	sessionMarkStream  = "KV_" + native.MarksBucket
	sessionMarkSubject = "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix
	sessionMarkGet     = "$JS.API.DIRECT.GET." + sessionMarkStream + "." + sessionMarkSubject
)

// ErrUnreadableSessionMark is a stored mark.<sid> that the native mark contract refuses. Such a
// mark may stand, so no reader takes it for an absent or an ended one.
var ErrUnreadableSessionMark = errors.New("the session mark does not decode under the native mark contract")

// SessionMarkRequest sends one JetStream API request. The direct read and the leader read of a
// mark take the same one.
type SessionMarkRequest func(context.Context, string, []byte) (*nats.Msg, error)

// RequestWithContext lets a SessionMarkRequest serve as a JetStreamAPI's requests.
func (r SessionMarkRequest) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return r(ctx, subject, data)
}

// DecodeSessionMark decodes mark.<sid> under the native mark contract, the one grammar every
// reader of the key shares. A record the contract refuses answers ErrUnreadableSessionMark.
func DecodeSessionMark(id string, data []byte) (native.MarkRecord, error) {
	record, err := native.DecodeMarkRecord(data)
	if err != nil {
		return native.MarkRecord{}, fmt.Errorf("%w: mark.%s: %w", ErrUnreadableSessionMark, id, err)
	}
	return record, nil
}

// ReadSessionMark requests one literal key by direct get, which any replica can answer. It needs
// neither a bucket handle nor a write grant.
func ReadSessionMark(ctx context.Context, request SessionMarkRequest, id string) ([]byte, error) {
	if !native.ValidNativeSessionID(id) {
		return nil, nil
	}
	msg, err := request(ctx, sessionMarkGet+id, nil)
	if err != nil {
		return nil, err
	}
	switch status := msg.Header.Get("Status"); status {
	case "404":
		return nil, nil
	case "":
		return sessionMarkBody(msg.Header.Get(kvOperationHeader), msg.Data)
	default:
		return nil, fmt.Errorf("session mark lookup returned status %s", status)
	}
}

// SessionSuspension reads the standing state and the stored display time, not a host or title.
// A direct get can come from a replica, so this read is for display alone.
func (c *Client) SessionSuspension(ctx context.Context, id string) (standing bool, markedAt string, err error) {
	data, err := ReadSessionMark(ctx, c.requestConfirmed, id)
	if err != nil || data == nil {
		return false, "", err
	}
	record, err := DecodeSessionMark(id, data)
	if err != nil || record.Ended != nil {
		return false, "", err
	}
	return true, record.MarkedAtText(), nil
}

// SessionSuspensionAtLeader reads the mark at the stream's leader, for a write that its absence
// or end permits: a direct get can come from a replica that has not yet stored the mark.
func (c *Client) SessionSuspensionAtLeader(ctx context.Context, id string) (bool, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.ownBucketReadTimeout())
		defer cancel()
	}
	return readSessionMarkAtLeader(ctx, JetStreamAPI{Requests: SessionMarkRequest(c.requestConfirmed)}, id)
}

// ReadSessionMarkAtLeader reads one mark at the stream's leader: nil where the leader holds no
// value for it, the stored bytes where it holds one. A direct get can come from a replica that has
// not yet stored the mark's newest value, so only this read shows that a mark does not stand.
func ReadSessionMarkAtLeader(ctx context.Context, request SessionMarkRequest, id string) ([]byte, error) {
	return sessionMarkAtLeader(ctx, JetStreamAPI{Requests: request}, id)
}

// readSessionMarkAtLeader is the claim's read: whether the mark stands at the stream's leader. An
// answer that is neither a record the contract reads nor a confirmed absence is an error, and an
// error frees no claim.
func readSessionMarkAtLeader(ctx context.Context, api JetStreamAPI, id string) (bool, error) {
	data, err := sessionMarkAtLeader(ctx, api, id)
	if err != nil || data == nil {
		return false, err
	}
	record, err := DecodeSessionMark(id, data)
	return err == nil && record.Ended == nil, err
}

// sessionMarkAtLeader takes a leader's "no message" as an absent mark only where the leader's
// index of exactly that subject lists none; where it lists one it cannot read, the mark may stand.
func sessionMarkAtLeader(ctx context.Context, api JetStreamAPI, id string) ([]byte, error) {
	if !native.ValidNativeSessionID(id) {
		return nil, nil
	}
	stream, subject := sessionMarkStream, sessionMarkSubject+id
	request, err := json.Marshal(lastStoredMessageRequest{LastFor: subject})
	if err != nil {
		return nil, err
	}
	answer, err := api.Requests.RequestWithContext(ctx, api.subject("STREAM.MSG.GET", stream), request)
	if err != nil {
		return nil, fmt.Errorf("read session mark %s at the stream leader: %w", id, err)
	}
	var got struct {
		Error   *jetstream.APIError `json:"error,omitempty"`
		Message *struct {
			Header []byte `json:"hdrs,omitempty"`
			Data   []byte `json:"data,omitempty"`
		} `json:"message,omitempty"`
	}
	if err := json.Unmarshal(answer.Data, &got); err != nil {
		return nil, fmt.Errorf("decode the leader's answer for session mark %s: %w", id, err)
	}
	if got.Error != nil && got.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound {
		listed, err := subjectListed(ctx, api, stream, subject)
		if err != nil {
			return nil, fmt.Errorf("read the stream leader's index of session mark %s: %w", id, err)
		}
		if listed {
			return nil, &UnreadableSubjectError{Stream: stream, Subject: subject}
		}
		return nil, nil
	}
	if got.Error != nil {
		return nil, fmt.Errorf("read session mark %s at the stream leader: %w", id, got.Error)
	}
	if got.Message == nil {
		return nil, fmt.Errorf("the leader's answer for session mark %s holds no message", id)
	}
	var operation string
	if len(got.Message.Header) > 0 {
		header, err := nats.DecodeHeadersMsg(got.Message.Header)
		if err != nil {
			return nil, fmt.Errorf("decode the headers of session mark %s: %w", id, err)
		}
		operation = header.Get(kvOperationHeader)
	}
	return sessionMarkBody(operation, got.Message.Data)
}

func sessionMarkBody(operation string, data []byte) ([]byte, error) {
	switch operation {
	case "", "PUT":
		if len(data) == 0 {
			return nil, errors.New("session mark is empty")
		}
		return data, nil
	case kvDeleteMarker, kvPurgeMarker:
		return nil, nil
	default:
		return nil, fmt.Errorf("session mark has the unknown KV operation %q", operation)
	}
}
