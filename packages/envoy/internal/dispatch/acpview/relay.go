package acpview

import (
	"context"
	"errors"
	"io"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

const answersACP = "acp"

// Sessions reads the registration of a live session.
type Sessions interface {
	Session(ctx context.Context, sessionID string) (envoy.Session, error)
}

// OverRelay dials an agent through Envoy's relay, with dial, when its registration says that it answers
// ACP, and no other session.
func OverRelay(dial Dial, sessions Sessions) Dial {
	return func(ctx context.Context, sessionID string) (io.ReadWriteCloser, error) {
		session, err := sessions.Session(ctx, sessionID)
		if err != nil || !slices.Contains(session.Capabilities, answersACP) {
			return nil, agentstream.ErrNoResponder
		}
		agent, err := dial(ctx, sessionID)
		if nobodyOnRelay(err) {
			return nil, agentstream.ErrNoResponder
		}
		if errors.Is(err, acprelay.ErrTooManyViewers) {
			return nil, agentstream.ErrTooManyViews
		}
		return agent, err
	}
}

// OnEachSet dials the relay on each set of NATS servers at once, one dial for each set, as the plugins' stream
// asks each set: an agent serves its relay on the set that its own connection reaches. The first agent that
// answers is kept, and one that answers later on another set is closed. The dial says that nobody serves the
// session only when each set says so; else its error is that of the first set that said something else.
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
			got := <-answers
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

// setAnswer is the answer of the dial on one set of servers.
type setAnswer struct {
	set   int
	agent io.ReadWriteCloser
	err   error
}

// closeLater closes the agent of each of the n dials that answer after the one that was kept.
func closeLater(answers <-chan setAnswer, n int) {
	for range n {
		if got := <-answers; got.err == nil {
			_ = got.agent.Close()
		}
	}
}

// nobodyOnRelay: the relay says that no program serves the session, or the connection to NATS was closed
// because its login may not reach the relay's subjects.
func nobodyOnRelay(err error) bool {
	return errors.Is(err, acprelay.ErrNobody) || errors.Is(err, nats.ErrConnectionClosed)
}
