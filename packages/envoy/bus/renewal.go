package bus

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

// RenewalMark is where the planned renewals of the login of a client's connection stood as a call
// began (Client.RenewalMark), so that the caller can ask after the call whether one cut it
// (AgainAfterRenewal).
type RenewalMark struct {
	conn    *nats.Conn
	renewal natscred.Renewal
}

// RenewalMark reads the planned renewals of the login of c's connection so far (natscred.Renewals),
// before a call on that connection. It reads no state of nats.go's. A nil c, or one with no
// connection, gives a mark that AgainAfterRenewal answers false for.
func (c *Client) RenewalMark() RenewalMark {
	if c == nil {
		return RenewalMark{}
	}
	conn := c.Connection()
	if conn == nil {
		return RenewalMark{}
	}
	return RenewalMark{conn: conn, renewal: natscred.Renewals(conn)}
}

// AgainAfterRenewal reports whether a call that began at m and answered err may be made once more,
// and waits within ctx for the connection to be back first. It answers true only where err is the
// call's loss with its connection (ErrRequestLostWithConnection) or its refusal while the connection
// reconnected (ErrReconnecting), a planned renewal of that connection's login began after m or was
// under way at m (natscred.Renewal.Since), and the connection is connected again before ctx ends.
// Any other error, a cut that no planned renewal explains, and a ctx that has ended or ends in the
// wait answer false.
func (m RenewalMark) AgainAfterRenewal(ctx context.Context, err error) bool {
	if m.conn == nil || ctx.Err() != nil || !cutWithConnection(err) || !natscred.Renewals(m.conn).Since(m.renewal) {
		return false
	}
	return awaitConnectedFor(ctx, m.conn, nil) == nil && ctx.Err() == nil
}

func cutWithConnection(err error) bool {
	return errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, ErrReconnecting)
}

// OnceMoreAfterRenewal answers call, made once more where a planned renewal of the login of c's
// connection cut it (RenewalMark.AgainAfterRenewal). The second call starts once the connection is
// back and ctx, the caller's own budget, has not ended, and its answer is the answer. In every other
// case the first call's answer is the answer. call is for a call that only reads, or whose repeat
// writes the same thing.
func OnceMoreAfterRenewal[T any](ctx context.Context, c *Client, call func() (T, error)) (T, error) {
	mark := c.RenewalMark()
	value, err := call()
	if err == nil || !mark.AgainAfterRenewal(ctx, err) {
		return value, err
	}
	return call()
}
