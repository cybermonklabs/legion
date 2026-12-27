package api

import (
	"net/http"
	"testing"
)

func TestADeliverToAClaimAStopFencedIsRefusedWithAConflictAndTheControlIsQueued(t *testing.T) {
	t.Parallel()
	h := freshSessionHarness(t, &phaseRestarter{})
	fenced, control := stoppedPair(t, h)
	c := h.stored(fenced)
	if err := h.store.Pool().QueryRow(h.ctx, `select nextval(pg_get_serial_sequence('outbox', 'id'))`).Scan(&c.StoppedStartRow); err != nil {
		t.Fatalf("take the outbox row of the stop: %v", err)
	}
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatalf("record the stop of %s: %v", fenced, err)
	}
	h.supervisor.restart(t, fenced)
	spawns := len(h.runtime.CallsOf("Spawn"))

	for _, tc := range []struct {
		name   string
		token  string
		status int
	}{
		{name: "the claim the stop fenced", token: string(fenced), status: http.StatusConflict},
		{name: "control: the claim stopped with no fence", token: string(control), status: http.StatusOK},
	} {
		recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+tc.token+"/deliver", DeliverRequest{Task: "Carry on."})
		if recorder.Code != tc.status {
			t.Fatalf("the deliver to %s = %d, want %d; body %s", tc.name, recorder.Code, tc.status, recorder.Body)
		}
	}
	if pending := h.stored(fenced).Pending; pending != nil {
		t.Fatalf("the refused deliver left the task %+v on the claim the stop fenced", pending)
	}
	if pending := h.stored(control).Pending; pending == nil || pending.Task != "Carry on." {
		t.Fatalf("the control's deliver left the pending task %+v, want the task queued", pending)
	}
	if got := len(h.runtime.CallsOf("Spawn")); got != spawns {
		t.Fatalf("the delivers made %d launches, want none", got-spawns)
	}
	if got := h.stored(fenced).StoppedStartRow; got != c.StoppedStartRow {
		t.Fatalf("the claim's stop row is %d after the refused deliver, want %d", got, c.StoppedStartRow)
	}
}
