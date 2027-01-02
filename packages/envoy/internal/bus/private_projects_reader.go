package bus

import (
	"context"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"
)

// ErrPrivateProjectsUnsynced means that the bucket of private projects holds no completion marker.
var ErrPrivateProjectsUnsynced = fmt.Errorf("the bucket holds no %q completion marker", PrivateProjectsSyncedKey)

// ErrPrivateProjectsMarker means that the bucket's completion marker is none that Dispatch wrote
// (PrivateProjectsMarker).
var ErrPrivateProjectsMarker = fmt.Errorf("the bucket's %q entry is no completion marker that Dispatch wrote", PrivateProjectsSyncedKey)

// OpenPrivateProjects opens the bucket of private projects on conn. It creates nothing, so a missing
// bucket is an error (BucketMissing).
func OpenPrivateProjects(ctx context.Context, conn *nats.Conn) (KeyValue, error) {
	js, err := JetStreamOn(conn, nats.MaxWait(RequestTimeout))
	if err != nil {
		return KeyValue{}, fmt.Errorf("open the private projects' JetStream: %w", err)
	}
	return OpenKeyValue(ctx, conn, js, PrivateProjectsBucket)
}

// ReadPrivateProjects reads each key of the bucket of private projects that the stream's leader lists at
// state (KeyValue.HeldEntriesFrom), and returns the private projects, sorted and each once, with what it
// read. The list is whole only where the completion marker is there and counts (PrivateProjectsMarker);
// otherwise the answer is ErrPrivateProjectsUnsynced or ErrPrivateProjectsMarker, and no list. Every other
// key is a private project, whatever its value says. A whole list with no private project is empty, not
// nil. The listener and envoybus.PrivateProjectsReader both read the list by this rule.
func ReadPrivateProjects(ctx context.Context, kv KeyValue, state StreamState) ([]string, Held, error) {
	held, err := kv.HeldEntriesFrom(ctx, ">", state)
	if err != nil {
		return nil, Held{}, err
	}
	switch found, counts := PrivateProjectsMarker(held); {
	case !found:
		return nil, Held{}, ErrPrivateProjectsUnsynced
	case !counts:
		return nil, Held{}, ErrPrivateProjectsMarker
	}
	projects := make([]string, 0, len(held.Entries))
	for _, entry := range held.Entries {
		if entry.Key() != PrivateProjectsSyncedKey {
			projects = append(projects, entry.Key())
		}
	}
	slices.Sort(projects)
	return slices.Compact(projects), held, nil
}
