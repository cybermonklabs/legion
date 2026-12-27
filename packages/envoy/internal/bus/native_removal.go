package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var ErrNativeRemovalTimeout = errors.New("catch-up did not answer before the removal deadline")
var ErrNativeRemovalPermission = errors.New("NATS refused the removal request or reply inbox")

// NativeRemovalClient owns the connection used for Dispatch's native removals.
type NativeRemovalClient struct{ client *Client }

// ConnectNativeRemoval opens a connection dedicated to native removal operations.
func ConnectNativeRemoval(urls []string, options ...ConnectOption) (*NativeRemovalClient, error) {
	client, err := Connect(urls, options...)
	if err != nil {
		return nil, err
	}
	return &NativeRemovalClient{client: client}, nil
}

// Close closes the native removal connection.
func (c *NativeRemovalClient) Close() { c.client.Close() }

// DispatchUnfollow sends the request under a fresh request id, without validating it, and decodes
// catch-up's answer.
func (c *NativeRemovalClient) DispatchUnfollow(ctx context.Context, identity string, request listenerwire.CatchupDispatchUnfollowRequest) (listenerwire.CatchupDispatchUnfollowAnswer, error) {
	subject, err := listenerwire.CatchupDispatchUnfollowSubject(identity)
	if err != nil {
		return listenerwire.CatchupDispatchUnfollowAnswer{}, err
	}
	request.RequestID = id.New()
	data, err := json.Marshal(request)
	if err != nil {
		return listenerwire.CatchupDispatchUnfollowAnswer{}, err
	}
	msg, err := c.client.APIRequester().RequestWithContext(ctx, subject, data)
	if err != nil {
		switch {
		case errors.Is(err, nats.ErrPermissionViolation):
			err = fmt.Errorf("%w: %w", ErrNativeRemovalPermission, err)
		case errors.Is(err, nats.ErrNoResponders):
			err = fmt.Errorf("%w: %w", ErrNoResponders, err)
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout):
			err = fmt.Errorf("%w: %w", ErrNativeRemovalTimeout, err)
		}
		return listenerwire.CatchupDispatchUnfollowAnswer{}, err
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowAnswer](msg.Data)
	if err != nil {
		return listenerwire.CatchupDispatchUnfollowAnswer{}, err
	}
	if answer.RequestID != request.RequestID || answer.Result != nil && answer.Result.Change != request.Change {
		return listenerwire.CatchupDispatchUnfollowAnswer{}, errors.New("catch-up answered another removal request")
	}
	return answer, nil
}

// TransferState reads the session's guarded transfer record at the stream leader.
func (c *NativeRemovalClient) TransferState(ctx context.Context, sid string) (native.TransferState, bool, error) {
	subject, err := native.TransferKeySubject(sid)
	if err != nil {
		return "", true, nil
	}
	read, err := ReadSubject(ctx, JetStreamAPI{Requests: c.client.APIRequester()}, "KV_"+native.TransfersBucket, subject, "dispatch")
	if errors.Is(err, nats.ErrStreamNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", true, fmt.Errorf("bus: read session transfer at the stream leader: %w", err)
	}
	if !read.Listed || read.Marker {
		return "", true, nil
	}
	record, err := native.DecodeTransfer(read.Data)
	if err != nil {
		return "", true, fmt.Errorf("bus: decode session transfer: %w", err)
	}
	if record.SessionID != sid {
		return "", true, errors.New("bus: the transfer record names another session")
	}
	return record.State, true, nil
}

// TransferBucket reads the creation time of the transfer stream.
func (c *NativeRemovalClient) TransferBucket(ctx context.Context) (time.Time, bool, error) {
	msg, err := c.client.APIRequester().RequestWithContext(ctx, "$JS.API.STREAM.INFO.KV_"+native.TransfersBucket, nil)
	if err != nil {
		return time.Time{}, false, err
	}
	page, err := decodeSubjectsPage(msg.Data)
	if errors.Is(err, nats.ErrStreamNotFound) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	if page.Created.IsZero() {
		return time.Time{}, false, errors.New("the transfer stream's info holds no creation time")
	}
	return page.Created, true, nil
}
