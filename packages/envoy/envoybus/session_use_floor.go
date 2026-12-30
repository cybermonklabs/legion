package envoybus

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

// SessionUseFloor carries Dispatch's opaque session-use record on its own connection.
type SessionUseFloor struct {
	client *bus.Client
}

// SessionUseFloorEntry classifies the stored floor. Only PrivacyAnswerPut carries a client value.
type SessionUseFloorEntry struct {
	Kind     PrivacyAnswerKind
	Revision uint64
	Value    []byte
}

// ConnectSessionUseFloor starts a background connection for the session-use floor.
func ConnectSessionUseFloor(name string, urls []string, environment func(string) (string, bool)) (*SessionUseFloor, error) {
	client, err := connectInBackground(name, urls, environment)
	if err != nil {
		return nil, err
	}
	return &SessionUseFloor{client: client}, nil
}

// Read reads the leader's floor without creating storage. A former leader can return an old
// value or empty index; a listed but persistently unreadable floor is an error, not absence.
func (f *SessionUseFloor) Read(ctx context.Context) (SessionUseFloorEntry, error) {
	entry, err := bus.ReadSessionUseFloor(ctx, f.client)
	return SessionUseFloorEntry{Kind: PrivacyAnswerKind(entry.Kind), Revision: entry.Revision, Value: entry.Value}, err
}

// Write stores opaque bytes only at previous, with zero requiring an absent key rather than a marker.
func (f *SessionUseFloor) Write(ctx context.Context, value []byte, previous uint64) (uint64, error) {
	return bus.WriteSessionUseFloor(ctx, f.client, value, previous)
}

// Close ends the connection and its pending requests.
func (f *SessionUseFloor) Close() { f.client.Close() }

// SessionUseFloorMoved reports whether a wrapped Write error is a revision conflict.
func SessionUseFloorMoved(err error) bool { return bus.IsCASConflict(err) }
