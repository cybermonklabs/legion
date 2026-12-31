package writerhold

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
)

const deniedPoll = 20 * time.Millisecond

type requester interface {
	streams.Requester
	LastError() error
}

type deniable struct{ requester }

func (d deniable) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	var answer *nats.Msg
	err := untilDenied(ctx, d, subject, func(ctx context.Context) (err error) {
		answer, err = d.requester.RequestWithContext(ctx, subject, data)
		return err
	})
	return answer, err
}

func untilDenied(ctx context.Context, conn interface{ LastError() error }, subject string, request func(context.Context) error) error {
	before := conn.LastError()
	within, end := context.WithCancelCause(ctx)
	defer end(nil)
	go func() {
		// nats.go hands the server's refusal of a publish to the connection and never to the request
		// that made it, which waits out its own bound for an answer that cannot come.
		poll := time.NewTicker(deniedPoll)
		defer poll.Stop()
		for {
			select {
			case <-within.Done():
				return
			case <-poll.C:
			}
			last := conn.LastError()
			if bus.SameError(last, before) || !loginDenied(last) {
				continue
			}
			if denied, ok := bus.RefusedPublishSubject(last); ok && denied == subject {
				end(fmt.Errorf("this login has no right to send it, and a broker copy that does not know the hold may have decided the login: %w", last))
				return
			}
		}
	}()
	err := request(within)
	if cause := context.Cause(within); err != nil && loginDenied(cause) {
		return cause
	}
	return err
}

func loginDenied(err error) bool { return errors.Is(err, nats.ErrPermissionViolation) }
