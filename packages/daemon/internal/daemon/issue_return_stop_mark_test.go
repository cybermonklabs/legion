package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type returnedIssueRig struct {
	*readmitTaskRig
	token claim.Token
}

func newReturnedIssueRig(t *testing.T) *returnedIssueRig {
	t.Helper()
	r := &returnedIssueRig{readmitTaskRig: newReadmitTaskRig(t)}
	r.take()
	r.launch()
	c := r.worker().Claim()
	r.token = c.Token
	readyClaimAs(t, r.sup, r.token, c.Role, "ses-returned-worker")
	return r
}

func (r *returnedIssueRig) endRow() record.OutboxRow {
	r.t.Helper()
	var row record.OutboxRow
	if err := r.st.Pool().QueryRow(r.ctx, `select id, kind, issue, payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'end_session' and payload->>'role' = 'implementer'`, r.root).Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
		r.t.Fatalf("the premise: read the row by which the leave of %s ends its worker's session: %v", r.root, err)
	}
	return row
}

func (r *returnedIssueRig) runEndRow(row record.OutboxRow) {
	r.t.Helper()
	runner := &outbox{pool: r.st.Pool(), records: record.NewStore(), trees: r.st, supervisor: r.sup, project: "legion", dispatchProject: "LEGION",
		now: time.Now, log: quietLogger()}
	if err := runner.runRow(pg.Worker(r.ctx, pg.ClassOutbox), row); err != nil {
		r.t.Fatalf("run the end row %d: %v", row.ID, err)
	}
	var left bool
	if err := r.st.Pool().QueryRow(r.ctx, `select exists (select from outbox where id = $1)`, row.ID).Scan(&left); err != nil || left {
		r.t.Fatalf("the end row %d is still in the outbox: %t, error %v; want it done and removed after its one run", row.ID, left, err)
	}
}

func (r *returnedIssueRig) returnByPerson() {
	r.t.Helper()
	r.stopByPerson()
	if c := r.worker().Claim(); !c.RunsNothing() {
		r.t.Fatalf("the premise: the release of the stopped issue's task left its worker %s with process %+v, want no process", c.State, c.Locator)
	}
	r.todoByPerson()
	r.take()
	before := len(launchesOf(r.rt, r.token))
	r.launch()
	if started := len(launchesOf(r.rt, r.token)) - before; started != 1 {
		r.t.Fatalf("the premise: the pass after the return started the worker %d times, want once", started)
	}
	c := r.worker().Claim()
	readyClaimAs(r.t, r.sup, r.token, c.Role, "ses-returned-worker")
}

func (r *returnedIssueRig) stored() supervise.Claim {
	r.t.Helper()
	c, found, err := r.st.ReadClaim(r.ctx, r.token)
	if err != nil || !found {
		r.t.Fatalf("read the stored worker %s: found %t, error %v", r.token, found, err)
	}
	return c
}

func (r *returnedIssueRig) processDies() {
	r.t.Helper()
	machine := r.worker()
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *machine.Claim().Locator,
		Kind: runtime.Gone, At: r.sup.deps.Clock.Now()}}); err != nil {
		r.t.Fatalf("observe the worker's process gone: %v", err)
	}
	testwait.Returns(r.t, "the worker's decisions in flight to end", machine.Wait)
	if c := machine.Claim(); c.State != supervise.StateQueued || c.ProcessEndedAt().IsZero() {
		r.t.Fatalf("the premise: after its process died the worker is %s with end %+v, want it queued with the observed end", c.State, c.ProcessEnded)
	}
}

func (r *returnedIssueRig) restart() {
	r.t.Helper()
	booted := newIssueRig(r.t)
	booted.sup.store, booted.sup.deps = r.st, r.sup.deps
	r.sup, r.w.outbox = booted.sup, &outbox{supervisor: booted.sup}
}

// TestAWorkerThatAnIssuesReturnStartedIsStartedAgainAfterItsProcessDies: the leave that a person makes also marks the
// worker's claim stopped, and the mark is written to the store alone. The start that the return makes is a start after
// that stop. So the roster starts the worker again when its process dies, also in a daemon that has read the claim from
// the store since. That second start is of the same attempt, and it moves no mark.
func TestAWorkerThatAnIssuesReturnStartedIsStartedAgainAfterItsProcessDies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		restart bool
	}{
		{name: "control: in the same daemon"},
		{name: "after a restart of the daemon", restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newReturnedIssueRig(t)
			r.returnByPerson()
			r.processDies()
			if tc.restart {
				r.restart()
			}
			before, starts := r.stored(), len(launchesOf(r.rt, r.token))

			r.launch()

			after := r.stored()
			if started := len(launchesOf(r.rt, r.token)) - starts; started != 1 {
				t.Fatalf("the pass after the death of the process started the worker %d times, want once: the worker is %s, its stop mark %d, its last start row %d, and the stop holds: %t",
					started, after.State, after.StoppedStartRow, after.LastStartRow, after.StopHolds())
			}
			if after.LastStartRow != before.LastStartRow {
				t.Fatalf("the second start of the same attempt moved the last start row from %d to %d, want it kept", before.LastStartRow, after.LastStartRow)
			}
		})
	}
}

// TestTheEndRowOfAnIssuesLeaveEndsTheWorkerWhenNoReturnComes: the attempt's own start moved the claim's last start row,
// and the row of a leave after it still ends the session, also when the outbox runs it late.
func TestTheEndRowOfAnIssuesLeaveEndsTheWorkerWhenNoReturnComes(t *testing.T) {
	t.Parallel()
	r := newReturnedIssueRig(t)
	applyReadmitTaskMove(t, r.queue, r.board, r.root, "backlog")
	row := r.endRow()
	if c := r.worker().Claim(); c.RunsNothing() {
		t.Fatalf("the premise: before the row runs the worker is %s with process %+v, want it running", c.State, c.Locator)
	}

	r.runEndRow(row)

	machine := r.worker()
	testwait.Returns(t, "the worker's decisions in flight to end", machine.Wait)
	if c := machine.Claim(); !c.RunsNothing() {
		t.Fatalf("the late end row of an issue that is still out left its worker %s with process %+v, want the session ended", c.State, c.Locator)
	}
}
