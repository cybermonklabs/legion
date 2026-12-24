package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// userInfoSubject is the server's request for the connection's own user, which answers the time
// left before that user expires.
const userInfoSubject = "$SYS.REQ.USER.INFO"

// ErrReplyRefused is UserExpiry's refusal by the server of the subscription of its reply subject,
// which the server reports on the connection and in no answer. It wraps the server's own text.
var ErrReplyRefused = errors.New("bus: the server refused the subscription of the reply subject")

// UserExpiry asks the server how long the user of the client's connection has left before it
// expires: one request on $SYS.REQ.USER.INFO, whose answer comes to reply, a subject under the
// client's inbox prefix (WithInboxPrefix). It subscribes reply and flushes first, so a refusal of
// that subscription, which the server reports on the connection, is ErrReplyRefused with nothing
// asked. It answers when it sent the request, the moment the time left counts from, and the time
// left as the answer's data.expires states it, 0 for a user that does not expire. Once the answer
// is in it removes the subscription and flushes, so no later message to reply reaches the
// connection. ctx bounds the flushes and the wait for the answer.
func (c *Client) UserExpiry(ctx context.Context, reply string) (time.Time, time.Duration, error) {
	named := func(err error) error { return fmt.Errorf("bus: read the expiry of the connection's user: %w", err) }
	conn, err := c.liveConnection()
	if err != nil {
		return time.Time{}, 0, named(err)
	}
	before := conn.LastError()
	sub, err := conn.SubscribeSync(reply)
	if err != nil {
		return time.Time{}, 0, named(Reconnecting(err))
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := c.Flush(ctx); err != nil {
		return time.Time{}, 0, named(err)
	}
	if after := conn.LastError(); after != nil && after != before {
		return time.Time{}, 0, named(fmt.Errorf("%w %s: %w", ErrReplyRefused, reply, after))
	}
	asked := time.Now()
	if err := conn.PublishRequest(userInfoSubject, reply, nil); err != nil {
		return time.Time{}, 0, named(Reconnecting(err))
	}
	msg, err := sub.NextMsgWithContext(ctx)
	if err != nil {
		return time.Time{}, 0, named(err)
	}
	var info struct {
		Data struct {
			Expires time.Duration `json:"expires"`
		} `json:"data"`
	}
	if err := json.Unmarshal(msg.Data, &info); err != nil {
		return time.Time{}, 0, named(err)
	}
	if err := sub.Unsubscribe(); err != nil {
		return time.Time{}, 0, named(err)
	}
	if err := c.Flush(ctx); err != nil {
		return time.Time{}, 0, named(err)
	}
	return asked, info.Data.Expires, nil
}
