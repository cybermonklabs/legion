package bus

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"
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
		if operation := msg.Header.Get("KV-Operation"); operation == "" || operation == "PUT" {
			if len(msg.Data) == 0 {
				return nil, fmt.Errorf("session mark is empty")
			}
			return msg.Data, nil
		}
		return nil, nil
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
