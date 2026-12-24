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

const sessionMarkGet = "$JS.API.DIRECT.GET.KV_" + native.SessionMarksBucket + ".$KV." + native.SessionMarksBucket + "." + native.SessionMarkKeyPrefix

type SessionMarkRequest func(context.Context, string, []byte) (*nats.Msg, error)

// ReadSessionMark requests one literal key. It needs neither a bucket handle nor a write grant.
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

// SessionSuspension reads the standing state and display time, not a host or title.
func (c *Client) SessionSuspension(ctx context.Context, id string) (standing bool, markedAt string, err error) {
	data, err := ReadSessionMark(ctx, c.requestConfirmed, id)
	if err != nil || data == nil {
		return false, "", err
	}
	mark, err := native.DecodeSessionMark(data)
	return mark.Standing, mark.MarkedAt, err
}

// SessionSuspensionAtLeader reads the mark at the stream's leader, for a write that its absence
// or end permits: a direct get can come from a replica that has not yet stored the mark.
func (c *Client) SessionSuspensionAtLeader(ctx context.Context, id string) (bool, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.ownBucketReadTimeout())
		defer cancel()
	}
	return readSessionMarkAtLeader(ctx, JetStreamAPI{Requests: confirmedRequests{c}}, id)
}

type confirmedRequests struct{ client *Client }

func (r confirmedRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return r.client.requestConfirmed(ctx, subject, data)
}

// readSessionMarkAtLeader takes a leader's "no message" as an absent mark only where the leader's
// index of exactly that subject lists none; where it lists one it cannot read, the mark may stand.
func readSessionMarkAtLeader(ctx context.Context, api JetStreamAPI, id string) (bool, error) {
	if !native.ValidNativeSessionID(id) {
		return false, nil
	}
	stream := "KV_" + native.SessionMarksBucket
	subject := "$KV." + native.SessionMarksBucket + "." + native.SessionMarkKeyPrefix + id
	request, err := json.Marshal(lastStoredMessageRequest{LastFor: subject})
	if err != nil {
		return false, err
	}
	answer, err := api.Requests.RequestWithContext(ctx, api.subject("STREAM.MSG.GET", stream), request)
	if err != nil {
		return false, fmt.Errorf("read session mark %s at the stream leader: %w", id, err)
	}
	var got struct {
		Error   *jetstream.APIError `json:"error,omitempty"`
		Message *struct {
			Header []byte `json:"hdrs,omitempty"`
			Data   []byte `json:"data,omitempty"`
		} `json:"message,omitempty"`
	}
	if err := json.Unmarshal(answer.Data, &got); err != nil {
		return false, fmt.Errorf("decode the leader's answer for session mark %s: %w", id, err)
	}
	if got.Error != nil && got.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound {
		listed, err := subjectListed(ctx, api, stream, subject)
		if err != nil {
			return false, fmt.Errorf("read the stream leader's index of session mark %s: %w", id, err)
		}
		if listed {
			return false, &UnreadableSubjectError{Stream: stream, Subject: subject}
		}
		return false, nil
	}
	if got.Error != nil {
		return false, fmt.Errorf("read session mark %s at the stream leader: %w", id, got.Error)
	}
	if got.Message == nil {
		return false, fmt.Errorf("the leader's answer for session mark %s holds no message", id)
	}
	var operation string
	if len(got.Message.Header) > 0 {
		header, err := nats.DecodeHeadersMsg(got.Message.Header)
		if err != nil {
			return false, fmt.Errorf("decode the headers of session mark %s: %w", id, err)
		}
		operation = header.Get(kvOperationHeader)
	}
	data, err := sessionMarkBody(operation, got.Message.Data)
	if err != nil || data == nil {
		return false, err
	}
	mark, err := native.DecodeSessionMark(data)
	return mark.Standing, err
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
