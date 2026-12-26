//go:build odatrace

package catchup_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// seamCopy stores a copy alone on ENVOY_CONTROL's pass subject that names predecessor, or the
// subject's last sequence where predecessor is 0, and names catchuptest.CopyProject private at
// revision.
func seamCopy(w *catchuptest.Writer, predecessor, revision uint64) uint64 {
	return w.PassCopy(listenerwire.CatchupPassRecord{PredecessorSeq: predecessor, Projects: []listenerwire.CatchupPassProject{
		{Project: catchuptest.CopyProject, Outcome: listenerwire.CatchupPassSucceeded, Visibility: native.ProjectVisibilityPrivate, VisibilityRevision: &revision},
	}})
}

// Row C6's seam: ControlWalkerForFaultCase runs a replica's own walk of ENVOY_CONTROL's pass subject
// against an applied position of its own. ENVOY_CONTROL holds copy k-1 and copy k, which names it;
// the walker's first Walk starts from the newest copy, as a replica's start does, and applies copy k.
// The owner's validation record then names copy k, and copy k+1 names that validation record; the
// second Walk walks on from copy k, past the validation record, to copy k+1, and answers the
// validation record's sequence as skipped. A replica of the same cluster, whose follower is held
// off its reads, reads the subject itself after each Walk and applies the copies that Walk applied.
func TestForcedOrderControlWalkSeamResolvesTheReplicasChain(t *testing.T) {
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: time.Minute})
	catchuptest.CreateStores(t, cluster)
	writer := catchuptest.NewWriter(t, cluster)

	var mu sync.Mutex
	var applied []uint64
	replica := catchuptest.NewWith(t, cluster, func(c *catchup.Config) {
		catchup.SetHooks(c, catchup.Hooks{
			PassApplied: func(_ string, seq uint64) {
				mu.Lock()
				defer mu.Unlock()
				applied = append(applied, seq)
			},
			PassReading: func(ctx context.Context) { <-ctx.Done() },
		})
	})
	if err := replica.Start(testnats.Context(t)); err != nil {
		t.Fatalf("start the replica: %v", err)
	}
	replicaReads := func() []uint64 {
		t.Helper()
		mu.Lock()
		from := len(applied)
		mu.Unlock()
		if _, _, err := catchup.NewestPassForTest(testwait.Context(t), replica); err != nil {
			t.Fatalf("the replica's read of %s: %v", native.ControlPassSubject, err)
		}
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(applied[from:])
	}
	check := func(what string, got catchup.ControlWalk, err error, want catchup.ControlWalk) {
		t.Helper()
		if err != nil || got.Identity != want.Identity || got.Newest != want.Newest || got.Resolved != want.Resolved ||
			!slices.Equal(got.Applied, want.Applied) || !slices.Equal(got.Skipped, want.Skipped) {
			t.Fatalf("%s answered %+v (%v), want %+v", what, got, err, want)
		}
		if read := replicaReads(); !slices.Equal(read, got.Applied) {
			t.Errorf("after %s, which applied %v, the replica's own read applied %v", what, got.Applied, read)
		}
	}

	identity := writer.ControlIdentity()
	seamCopy(writer, 0, 10)
	k := seamCopy(writer, 0, 20)
	walker := catchup.NewControlWalkerForFaultCase(&bus.Client{Conn: cluster.Connect(t, 0, cluster.Writer)})

	walk, err := walker.Walk(testwait.Context(t))
	check("the first walk", walk, err, catchup.ControlWalk{Identity: identity, Newest: k, Resolved: k, Applied: []uint64{k}})

	validation := writer.ValidationRecord(native.ControlPassSubject, k)
	next := seamCopy(writer, validation, 30)
	walk, err = walker.Walk(testwait.Context(t))
	check("the second walk", walk, err, catchup.ControlWalk{Identity: identity, Newest: next, Resolved: next, Applied: []uint64{next}, Skipped: []uint64{validation}})
}
