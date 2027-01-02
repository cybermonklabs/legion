package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAPromptReachesAnAgentWhileAModelTotalsReadOfAnotherFactIsHeld(t *testing.T) {
	t.Parallel()
	var watch atomic.Pointer[eventProgressRequest]
	r := newEventProgressRig(t, &watch, nil)
	worker := r.worker(claim.RoleArchitect)
	worker.awaitAlone(1)
	var launch uint64
	testwait.Eventually(t, "the architect to be free for an operator task after its startup turn", func() bool {
		held := r.d.claim(worker.token)
		launch = held.Generation
		return freeForAnOperatorTask(held)
	})
	clock := holdReadClock(r.stepRecordsRig)
	held := watchEventProgress(&watch, worker)
	close(held.release)
	defer func() {
		watch.Store(nil)
		clock.fire(streamDrainBound)
	}()

	change, applied := eventProgressTitle(r, r.key, "Title whose fact reads the architect's model totals")
	read := testwait.Receive(t, "the fact's model totals request", held.started)
	frame := testwait.Receive(t, "the architect to hold its model totals reply", held.frames)
	if read.generation != launch {
		t.Fatalf("the held request used worker generation %d, want %d", read.generation, launch)
	}
	waitEventProgress(r, held, read.ctx, change)
	requireEventProgressApply(t, applied)

	before := worker.workedAlone()
	const task = "A prompt delivered while the architect holds its model totals reply"
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(worker.token)+"/deliver", api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("the operator's delivery to %s = %d; body %s", worker.token, status, body)
	}
	var queued api.OperatorClaim
	if err := json.Unmarshal(body, &queued); err != nil {
		t.Fatalf("decode the delivery's answer %s: %v", body, err)
	}
	if queued.Pending == nil || queued.Pending.Task != task {
		t.Fatalf("the delivery to %s answered %s, with no pending delivery of the operator's task", worker.token, body)
	}
	delivery := queued.Pending.ID
	worker.awaitAlone(before + 1)
	worker.mu.Lock()
	worked := slices.Clone(worker.alone)
	worker.mu.Unlock()
	if !slices.Contains(worked, delivery) {
		t.Fatalf("%s worked deliveries %v, want the operator's delivery %s among them", worker.token, worked, delivery)
	}
	if err := held.pending(read.ctx); err != nil {
		t.Fatalf("the operator's delivery %s reached %s only after the fact's model totals read ended: %v", delivery, worker.token, err)
	}
	t.Logf("%s took and confirmed delivery %s at %s while its model totals reply %s stayed held",
		worker.token, delivery, time.Now().UTC().Format(time.RFC3339Nano), frame.ID)

	worker.send(frame)
	got := testwait.Receive(t, "the held model totals request to finish after the prompt", held.responded)
	if got.err != nil || got.totals.Generation != launch {
		t.Fatalf("the held request after the prompt returned %+v, want a successful read of generation %d", got, launch)
	}
}
