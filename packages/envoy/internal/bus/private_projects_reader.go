package bus

import (
	"context"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"
)

// ErrPrivateProjectsUnsynced means the bucket has no live completion marker.
var ErrPrivateProjectsUnsynced = fmt.Errorf("the bucket holds no %q completion marker", PrivateProjectsSyncedKey)

// OpenPrivateProjectsSnapshot opens the listener's provisioned private-projects bucket.
func OpenPrivateProjectsSnapshot(ctx context.Context, conn *nats.Conn) (KeyValue, error) {
	js, err := JetStreamOn(conn, nats.MaxWait(RequestTimeout))
	if err != nil {
		return KeyValue{}, fmt.Errorf("open the private projects' JetStream: %w", err)
	}
	return OpenKeyValue(ctx, conn, js, PrivateProjectsBucket)
}

// ReadPrivateProjectsSnapshot returns the complete, sorted list of private projects and the
// stream state used to list its keys. It returns no list if the read or its completion check fails.
func ReadPrivateProjectsSnapshot(ctx context.Context, kv KeyValue) (StreamState, []string, error) {
	listed, entries, err := kv.HeldEntries(ctx, ">")
	if err != nil {
		return StreamState{}, nil, err
	}
	projects := make([]string, 0, len(entries))
	synced := false
	for _, entry := range entries {
		if entry.Key() == PrivateProjectsSyncedKey {
			synced = true
			continue
		}
		projects = append(projects, entry.Key())
	}
	if !synced {
		return StreamState{}, nil, ErrPrivateProjectsUnsynced
	}
	slices.Sort(projects)
	return listed, slices.Compact(projects), nil
}
