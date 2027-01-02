package acpview

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

const (
	answersACP          = "acp"
	registrationTimeout = time.Second
)

// errUnread is a registration that could not be read, which does not say that nobody serves the session.
var errUnread = errors.New("the agent's registration could not be read")

// Sessions reads the registration of a live session.
type Sessions interface {
	Session(ctx context.Context, sessionID string) (envoy.Session, error)
}

// OverRelay dials an agent through Envoy's relay, with dial, when its registration says that it answers
// ACP, and no other session. A registration that cannot be read, or does not come within one second of clk, is
// errUnread.
func OverRelay(dial Dial, sessions Sessions, clk clock.Clock) Dial {
	return func(ctx context.Context, sessionID string) (io.ReadWriteCloser, error) {
		reading, cancel := clk.WithTimeout(ctx, registrationTimeout)
		session, err := sessions.Session(reading, sessionID)
		cancel()
		if err != nil && !errors.Is(err, envoy.ErrNotFound) {
			return nil, fmt.Errorf("%w: session %s: %w", errUnread, sessionID, err)
		}
		if !slices.Contains(session.Capabilities, answersACP) {
			return nil, agentstream.ErrNoResponder
		}
		agent, err := dial(ctx, sessionID)
		if nobodyOnRelay(err) {
			return nil, agentstream.ErrNoResponder
		}
		return agent, err
	}
}

// OnEachSet dials the relay on each set of NATS servers at once, one dial for each set, as the plugins' stream
// asks each set: an agent serves its relay on the set that its own connection reaches. The first agent that
// answers is kept, and one that answers later on another set is closed. The dial says that nobody serves the
// session only when each set says so; else its error is that of the first set that said something else. When
// ctx ends first, it answers ctx's error at once, and closes the agent of each dial that answers after that.
func OnEachSet(dials ...Dial) Dial {
	if len(dials) == 1 {
		return dials[0]
	}
	return func(ctx context.Context, sessionID string) (io.ReadWriteCloser, error) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		answers := make(chan setAnswer, len(dials))
		for set, dial := range dials {
			go func() {
				agent, err := dial(ctx, sessionID)
				answers <- setAnswer{set, agent, err}
			}()
		}
		errs := make([]error, len(dials))
		for asked := range dials {
			var got setAnswer
			select {
			case got = <-answers:
			case <-ctx.Done():
				go closeLater(answers, len(dials)-asked)
				return nil, ctx.Err()
			}
			if got.err == nil {
				go closeLater(answers, len(dials)-asked-1)
				return got.agent, nil
			}
			errs[got.set] = got.err
		}
		for _, err := range errs {
			if !nobodyOnRelay(err) {
				return nil, err
			}
		}
		return nil, errs[0]
	}
}

// WhileUp dials with dial while up says that the plugins' stream reaches the servers of the set. While it does
// not, the set is down: WhileUp answers nats.ErrDisconnected at once, as the plugins' stream does, and does not
// dial. A dial on a set that is down waits until its time ends, and OnEachSet would wait for it where no other
// set has the agent. up must answer at once: the dial waits for it.
func WhileUp(up func() bool, dial Dial) Dial {
	return func(ctx context.Context, sessionID string) (io.ReadWriteCloser, error) {
		if !up() {
			return nil, nats.ErrDisconnected
		}
		return dial(ctx, sessionID)
	}
}

type setAnswer struct {
	set   int
	agent io.ReadWriteCloser
	err   error
}

func closeLater(answers <-chan setAnswer, n int) {
	for range n {
		if got := <-answers; got.err == nil {
			_ = got.agent.Close()
		}
	}
}

func nobodyOnRelay(err error) bool {
	return errors.Is(err, acprelay.ErrNobody) || errors.Is(err, nats.ErrConnectionClosed)
}
