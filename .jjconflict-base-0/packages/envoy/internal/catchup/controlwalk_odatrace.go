//go:build odatrace

package catchup

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

// ControlWalkerForFaultCase is a replica's walk of ENVOY_CONTROL's pass subject (learnPass), the one
// the follower and a request's own read run, against an applied position of its own, for the
// hooked-server harness's case of fan-out's row C6: a validation record on that subject whose
// writer's read of the subject's tip found no message hides a skip that shows only in this walk.
// No image build sets this file's tag, so no published program holds the seam.
type ControlWalkerForFaultCase struct {
	s    *Service
	conn *bus.Client
}

// ControlWalk is what one Walk read and applied: the identity of ENVOY_CONTROL it read under, the
// newest message of the pass subject it read and the copy that message resolves to, 0 for none,
// each copy it applied, oldest first, and each message it passed over on its way to the copies it
// read, a validation record or a race write.
type ControlWalk struct {
	Identity string
	Newest   uint64
	Resolved uint64
	Applied  []uint64
	Skipped  []uint64
}

// NewControlWalkerForFaultCase is a walker that reads at ENVOY_CONTROL's leader on conn and has
// applied no copy yet.
func NewControlWalkerForFaultCase(conn *bus.Client) *ControlWalkerForFaultCase {
	registry := metrics.New()
	s := &Service{logger: slog.Default(), registry: registry, unreadable: bus.RegisterUnreadableSubjects(registry), passStarts: newPassStarts(registry)}
	return &ControlWalkerForFaultCase{s: s, conn: conn}
}

// Walk reads the pass subject once and applies what it read: the first call starts from the newest
// copy, as a replica's start does, and each later one walks on from the position that the earlier
// calls applied.
func (w *ControlWalkerForFaultCase) Walk(ctx context.Context) (ControlWalk, error) {
	walk, err := w.s.learnPass(ctx, w.conn)
	if err != nil {
		return ControlWalk{}, err
	}
	return ControlWalk{Identity: walk.identity, Newest: walk.newest.Newest, Resolved: walk.newest.Seq, Applied: walk.applied, Skipped: walk.passed}, nil
}
