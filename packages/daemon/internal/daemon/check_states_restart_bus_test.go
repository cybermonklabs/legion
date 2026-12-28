package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const statesHeadOne = "1111111111111111111111111111111111111111"

func (r *busRig) passedState(key, check string, serial int64) busEvent {
	r.t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-events", "check-state-changed.json"))
	if err != nil {
		r.t.Fatalf("read the shared fixture of check.state_changed: %v", err)
	}
	var fixture struct {
		Type      string         `json:"type"`
		Actor     map[string]any `json:"actor"`
		CheckForm map[string]any `json:"check_form"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil || fixture.Type == "" || fixture.CheckForm == nil {
		r.t.Fatalf("the shared fixture of check.state_changed = %+v, %v; want its type and its check form", fixture, err)
	}
	payload := fixture.CheckForm
	payload["issue"], payload["repo"], payload["head"], payload["serial"] = key, liveRepo, statesHeadOne, serial
	payload["checks"], payload["check"], payload["state"], payload["reason"] = []string{check}, check, "yes", ""
	return r.storeNext(key, func(seq int64) busEvent { return r.event(key, fixture.Type, seq, fixture.Actor, payload) })
}

func TestTheDaemonIsReadyWithoutReadingAnIssuesCheckStateEvents(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	key := r.key(1)
	r.seedRoot(r.rootAt(key, phase.Testing))
	r.board.feed(key, 1)
	var last busEvent
	for serial, check := range []string{"k1", "k2", "k3"} {
		last = r.passedState(key, check, int64(serial+1))
	}
	r.seed("the end of the root's own catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return r.records.SetCaughtUp(ctx, tx, key, last.Seq)
	})

	r.board.startCountingReads()
	beforeReady := make(chan int, 1)
	r.boot(func(o *overrides) {
		o.beforeServingLatched = func(context.Context) {
			beforeReady <- r.board.pathReads("/api/v1/issues/" + key + "/events")
		}
	})
	if reads := <-beforeReady; reads != 0 {
		t.Fatalf("the daemon read the event log of %s %d times before it was Ready, want none: the log holds only check states past the root's own catch-up", key, reads)
	}
}

func TestACheckStatePublishedWhileTheDaemonIsDownAppliesAfterItsRestart(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	key := r.key(1)
	r.waitingOnAsk(key, "ask-"+key)
	r.board.feed(key, 1)
	r.boot()

	var missed busEvent
	var published uint64
	r.restart(func() {
		missed = r.passedState(key, "k1", 1)
		published = r.publish(missed)
	})
	r.waitProcessed(missed.ID)
	r.handled(published)

	var held record.HeadStates
	r.seed("a read of the check states of "+key, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.records.HeadStates(ctx, tx, key, liveRepo, statesHeadOne)
		return err
	})
	if state := held.States["k1"]; !slices.Equal(held.Checks, []string{"k1"}) || state.State != "yes" || state.Seq != missed.Seq {
		t.Fatalf("%s holds %+v after the restart, want k1's yes at sequence %d: the durable consumer delivers what Dispatch published while the daemon was down", key, held, missed.Seq)
	}
}
