package topology

import (
	"context"
	"sync"

	"github.com/nats-io/nats.go"
)

type acquisitionStateKey struct{}

type acquisitionState struct {
	mu            sync.Mutex
	interruptible bool
	abandoned     bool
}

func acquisitionPhase(ctx context.Context, interruptible bool) error {
	state, _ := ctx.Value(acquisitionStateKey{}).(*acquisitionState)
	if state == nil {
		return ctx.Err()
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.abandoned {
		return ctx.Err()
	}
	state.interruptible = interruptible
	return ctx.Err()
}

func waitForAcquisition(ctx context.Context, servers, seedFile string, readToken func(context.Context, bool) (string, error), handler nats.Option) (*nats.Conn, error) {
	state := &acquisitionState{}
	ctx = context.WithValue(ctx, acquisitionStateKey{}, state)
	type result struct {
		conn *nats.Conn
		err  error
	}
	returned := make(chan result, 1)
	go func() {
		conn, err := connect(ctx, servers, seedFile, readToken, handler, true)
		state.mu.Lock()
		if state.abandoned {
			state.mu.Unlock()
			if conn != nil {
				conn.Close()
			}
			returned <- result{err: err}
			return
		}
		returned <- result{conn: conn, err: err}
		state.mu.Unlock()
	}()
	select {
	case answer := <-returned:
		return answer.conn, answer.err
	case <-ctx.Done():
		state.mu.Lock()
		state.abandoned = true
		join := state.interruptible
		state.mu.Unlock()
		if join {
			answer := <-returned
			if answer.conn != nil {
				answer.conn.Close()
			}
		} else {
			select {
			case answer := <-returned:
				if answer.conn != nil {
					answer.conn.Close()
				}
			default:
			}
		}
		return nil, ctx.Err()
	}
}
