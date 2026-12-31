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
		if errors.Is(err, acprelay.ErrNobody) || errors.Is(err, nats.ErrConnectionClosed) {
			return nil, agentstream.ErrNoResponder
		}
		if errors.Is(err, acprelay.ErrTooManyViewers) {
			return nil, agentstream.ErrTooManyViews
		}
		return agent, err
	}
}
