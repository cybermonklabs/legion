package api

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldReadAnswerer is a model that writes text while one of its run's reads still holds its
// connection, as when the answerer's search waits for a meaning slot while agentloop's drain sends
// the model's first words: it opens a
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

// A run's frame is stored while another of its goroutines holds a connection of the pool. The stream's text is sent from agentloop's drain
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

// stoppedReadAnswerer is heldReadAnswerer for a run another process stops: with its read holding
// the run's connection it says so on holding, waits for the test to store the stop's ending on
// stopped, and then sends a text frame from another goroutine, saying what storing it answered on
// emitted.
type stoppedReadAnswerer struct {
	pool             *store.Pool
	holding, stopped chan struct{}
	emitted          chan error
}

func (a *stoppedReadAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	read, err := a.pool.Begin(ctx)
	if err != nil {
		a.emitted <- err
		return err
	}
	defer func() { _ = read.Rollback(context.WithoutCancel(ctx)) }()
	a.holding <- struct{}{}
	<-a.stopped
	sent := make(chan error, 1)
	go func() { sent <- emit(going.Text("Looking up ")) }()
	err = <-sent
	a.emitted <- err
	return err
}

// Blocks says the model's blocks are not yet known, as an answerer that never asked for one does.
func (a *stoppedReadAnswerer) Blocks() (blocks, known bool) { return false, false }

// A frame refused because another process stored the run's stop under it reads that stop while a
// read of the run still holds the run's connection: the read of the stored ending takes the frame
// store's own mark too (stoppedUnder), so the refusal carries the stop (going.Stop), and the
// answer logs a stopped run rather than a failure.
func TestAFrameRefusedUnderAHeldReadCarriesTheStop(t *testing.T) {
	t.Parallel()
	answerer := &stoppedReadAnswerer{holding: make(chan struct{}, 1), stopped: make(chan struct{}), emitted: make(chan error, 1)}
	rig := newGoingRoutesRig(t, answerer)
	answerer.pool = rig.database.Pool
	createTestIssue(t, rig.handler, "HRS", "Polish the telescope")

	id := askRun(t, rig, "alice", map[string]any{"words": "how is the work on the telescope going?", "project": "HRS"})
	testwait.Receive(t, "the answer's read holding the run's connection", answerer.holding)
	if _, err := rig.server.cancelGoingRun(context.Background(), id, contracts.GoingErrorAnswerStopped); err != nil {
		t.Fatalf("store the run's stop as another process does: %v", err)
	}
	close(answerer.stopped)
	err := testwait.Receive(t, "the refusal of the text frame sent after the stop", answerer.emitted)
	var stop going.Stop
	if !errors.Is(err, pgx.ErrNoRows) || !errors.As(err, &stop) || stop.Code != contracts.GoingErrorAnswerStopped {
		t.Fatalf("the frame stored after the stop answered %v, want pgx.ErrNoRows carrying the stop %s", err, contracts.GoingErrorAnswerStopped)
	}
}
