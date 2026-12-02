package api

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldReadAnswerer is a model that writes text while one of its run's reads still holds its
// connection, as on the real-model preview of INFRA-1588 at 51710ad8, where the answerer's search
// waited for a meaning slot while agentloop's drain sent the model's first words: it opens a
// transaction under the run's own context, sends a text frame from another goroutine before that
// transaction ends, and says what storing the frame answered on emitted.
type heldReadAnswerer struct {
	pool    *store.Pool
	emitted chan error
}

func (a *heldReadAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	read, err := a.pool.Begin(ctx)
	if err != nil {
		a.emitted <- err
		return err
	}
	sent := make(chan error, 1)
	go func() { sent <- emit(going.Text("Looking up ")) }()
	err = <-sent
	a.emitted <- err
	if rollback := read.Rollback(context.WithoutCancel(ctx)); err == nil {
		err = rollback
	}
	if err != nil {
		return err
	}
	return emit(going.End(2, 0))
}

// Blocks says the model's blocks are not yet known, as an answerer that never asked for one does.
func (a *heldReadAnswerer) Blocks() (blocks, known bool) { return false, false }

// The tester's red test (INFRA-1588, at 51710ad8): a run's frame is stored while another of its
// goroutines holds a connection of the pool. The stream's text is sent from agentloop's drain
// while a read of the run is still open, and both work under the run's one context, so a frame
// store that takes its connection under that context's mark is refused as a nested acquisition
// (store.ErrNestedAcquire), the run stores no ending, and its reader waits out the run's window
// and is told Dispatch restarted. The frame must be stored, and the run end with its answer.
func TestAFrameIsStoredWhileARunsReadHoldsItsConnection(t *testing.T) {
	t.Parallel()
	answerer := &heldReadAnswerer{emitted: make(chan error, 1)}
	rig := newGoingRoutesRig(t, answerer)
	answerer.pool = rig.database.Pool
	createTestIssue(t, rig.handler, "HRD", "Polish the telescope")

	id := askRun(t, rig, "alice", map[string]any{"words": "how is the work on the telescope going?", "project": "HRD"})
	if err := testwait.Receive(t, "the answer's text frame, sent while its read holds a connection", answerer.emitted); err != nil {
		t.Fatalf("storing a text frame while the run's read holds its connection answered %v, want it stored", err)
	}
	got := frameNames(storedGoingFrames(t, rig, id))
	if !slices.Contains(got, contracts.GoingEventText) || got[len(got)-1] != contracts.GoingEventEnd {
		t.Fatalf("the run stored %v, want its text and then its end", got)
	}
}
