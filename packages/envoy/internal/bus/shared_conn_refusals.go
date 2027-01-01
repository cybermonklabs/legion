package bus

import (
	"context"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsconn"
)

// This file gives a connection that the bus does not open the bus's rule for a refusal of a publish:
// a send hears only a refusal of its subject that came in while it was open, such a refusal makes the
// send uncertain (ErrPublishUncertain), since the server's refusal names the subject alone and can be
// another send's on the connection, and only a connection of the send's own gives a definite refusal
// (ErrPublishDenied).

// ErrNoDefiniteAnswer is the outcome of DefiniteOn where its connection answered nothing: it did not
// open, it was lost, or ctx ended first. The send's earlier outcome stands.
var ErrNoDefiniteAnswer = errNoDefiniteAnswer

// HearingPublishRefusals is the error handler of a connection that the bus does not open, whose calls
// run open to refusals (RefusedOn): it tells each call open on the connection of each refusal of a
// publish, and then passes every error to report, where report is not nil.
func HearingPublishRefusals(report nats.ErrHandler) nats.ErrHandler {
	return hearingPublishRefusals(report)
}

// RefusedOn runs send, a call on conn, open to refusals of subjects. conn's error handler must be
// HearingPublishRefusals. send gives its publishes to nats.go as it starts, and a refusal that came in
// before that stops nothing. A refusal of one of subjects while the call is open ends send's context at
// once, and the outcome is ErrPublishUncertain: an answer that came first wins. A call that is safe to
// send twice gets its definite answer from DefiniteOn.
func RefusedOn[T any](ctx context.Context, conn *nats.Conn, subjects []string, send func(ctx context.Context) (T, error)) (T, error) {
	return refusedByContext(nil, ctx, conn, func() []string { return subjects }, func(ctx context.Context) (T, error) {
		armOpenPublish(ctx)
		return send(ctx)
	})
}

// DefiniteOn runs call on a connection of its own that dial opens, which carries call's publishes
// alone, so a refusal of a publish on it is call's own: ErrPublishDenied, returned only after the answer
// to a PING behind the publishes. ctx bounds every wait, and the connection closes when call ends. Where
// the connection answers nothing, the outcome matches ErrNoDefiniteAnswer.
func DefiniteOn[T any](ctx context.Context, dial DefiniteDial, call func(context.Context, *nats.Conn) (T, error)) (T, error) {
	if err := ctx.Err(); err != nil {
		var none T
		return none, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
	}
	return definiteOn(ctx, dial, call)
}

// DialLike is a DefiniteDial of conn's own options: its servers, its login and its dialer. It reads
// conn's options when it dials; nats.go changes them only in its setters, so conn's owner sets conn's
// handlers before it hands conn over. A dial ends with ctx, and a connection that opens after that is
// closed.
func DialLike(conn *nats.Conn) DefiniteDial {
	return func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
		if conn == nil {
			return nil, errNoDefiniteDial
		}
		opts := conn.Opts
		opts.Servers = slices.Clone(opts.Servers)
		type dialed struct {
			nc  *nats.Conn
			err error
		}
		done := make(chan dialed, 1)
		go func() {
			nc, err := natsconn.Connect("", func(o *nats.Options) error {
				*o = opts
				return nil
			}, settings)
			done <- dialed{nc: nc, err: err}
		}()
		select {
		case got := <-done:
			return got.nc, got.err
		case <-ctx.Done():
			go func() {
				if got := <-done; got.nc != nil {
					got.nc.Close()
				}
			}()
			return nil, ctx.Err()
		}
	}
}

// SendsSafelyTwice reports whether msg has the outcome of one send when it goes out twice, so
// DefiniteOn may send it again (sendsSafelyTwice names which).
func SendsSafelyTwice(msg *nats.Msg) bool { return sendsSafelyTwice(msg) }

// AskDefinitely sends msg on nc, a connection of DefiniteOn, with a reply subject of nc's inbox and a
// PING behind it, and returns the first reply; a refusal before the PING's answer is ErrPublishDenied.
func AskDefinitely(ctx context.Context, nc *nats.Conn, msg *nats.Msg) (*nats.Msg, error) {
	return askDefinitely(ctx, nc, msg, nil)
}
