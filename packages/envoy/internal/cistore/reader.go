package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

// Reader reads the listener's CI record bucket (bus.CIStateBucket), one head at a time: it
// holds no watcher and writes nothing. Dispatch's merge window reads failed checks through it
// (delivery.WindowReconcile).
type Reader struct{ bucket bus.KeyValue }

// OpenReader binds the CI record bucket on conn and js. The logger is the one a Writer's caller
// passes (OpenWriter); a read logs nothing of its own, and answers its failures instead.
func OpenReader(conn *nats.Conn, js nats.JetStreamContext, _ *logging.Logger) (*Reader, error) {
	bucket, err := bus.OpenKeyValue(context.Background(), conn, js, bus.CIStateBucket)
	if err != nil {
		return nil, err
	}
	return &Reader{bucket: bucket}, nil
}

// Head answers the record of one pull request head (Key(owner, repo, number, sha)), and false
// where the bucket holds none. An error is a read that failed, never an absent record: a record
// that names another head, or one that overflowed, is an error too, since neither says what
// failed at this head. It reads from the stream's leader, so a record a replica has not caught
// up with is not answered as absent.
func (r *Reader) Head(ctx context.Context, owner, repo, number, sha string) (State, bool, error) {
	entry, err := r.bucket.GetFromLeader(ctx, Key(owner, repo, number, sha))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	var state State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		return State{}, false, fmt.Errorf("decode the CI record of %s/%s#%s at %s: %w", owner, repo, number, sha, err)
	}
	if state.Owner != owner || state.Repo != repo || state.Number != number || state.SHA != sha || state.Overflowed {
		return State{}, false, fmt.Errorf("the CI record of %s/%s#%s at %s names another head or overflowed", owner, repo, number, sha)
	}
	return state, true, nil
}
