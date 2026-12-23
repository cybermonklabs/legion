package bus

import (
	"context"
	"encoding/json"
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
			return msg.Data, nil
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("session mark lookup returned status %s", status)
	}
}

// SessionSuspendedSince does not return the host or title. Obtain those through a roster
// request whose viewer is allowed to see the session.
func (c *Client) SessionSuspendedSince(ctx context.Context, id string) (string, error) {
	data, err := ReadSessionMark(ctx, c.requestConfirmed, id)
	if err != nil {
		return "", err
	}
	var record native.SessionMarkState
	if json.Unmarshal(data, &record) != nil {
		return "", nil
	}
	return record.StandingTime(), nil
}
