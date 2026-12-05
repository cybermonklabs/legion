package daemon

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/supervise/supervisetest"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

func TestAFailedConfirmationTellLeavesTheDecisionKeptAndToldAgain(t *testing.T) {
	t.Parallel()
	values, log := supervisetest.NewTaskValues(), new(testlog.Buffer)
	clock := &heldClock{at: time.Now()}
	r := newHeldTaskRig(t, func(r *heldTaskRig) {
		r.sup.deps.TaskTakeContract = r.sup.deps.PluginContract
		r.sup.deps.TaskValues = values
		r.sup.deps.Clock = clock
		r.sup.deps.Log = slog.New(slog.NewJSONHandler(log, nil))
	})
	m, ok := r.sup.Machine(r.token)
	if !ok {
		t.Fatal("the architect has no supervised machine")
	}
	c := m.Claim()
	handleTaskEvent(t, m, supervise.RequestRegister{Claim: r.token, Generation: c.Generation, Session: c.Session,
		SessionFile: c.SessionFile, PluginContract: r.sup.deps.PluginContract})
	ref := "dispatch://" + heldTaskRoot + "/ask/ask-told"
	keepDecision(t, r.pool, r.records, heldTaskRoot, ref, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	r.runRow(r.enqueueStart())
	if m.Claim().Pending == nil || !strings.Contains(m.Claim().Pending.Task, ref) {
		t.Fatal("the architect did not hold a task naming the decision")
	}
	exec := func(statements ...string) {
		t.Helper()
		for _, sql := range statements {
			if _, err := r.pool.Exec(t.Context(), sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
	}
	exec(`create table told_decisions (ref text not null)`,
		`create function count_the_tell() returns trigger language plpgsql as $$
			begin insert into told_decisions (ref) values (old.ref); return old; end $$`,
		`create trigger count_the_tell after delete on parked_decisions for each row execute function count_the_tell()`,
		`create function refuse_the_tell() returns trigger language plpgsql as $$
			begin raise exception 'the confirmation did not commit'; end $$`,
		`create trigger refuse_the_tell before delete on parked_decisions for each row execute function refuse_the_tell()`)
	told := func() int {
		t.Helper()
		var count int
		if err := r.pool.QueryRow(t.Context(), `select count(*) from told_decisions where ref = $1`, ref).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	old := takeRequest(t, m, values)
	if a, err := m.Take(t.Context(), old); a.Outcome != "" || err == nil || !strings.Contains(err.Error(), "the confirmation did not commit") {
		t.Fatalf("take whose confirmation write failed = %+v, %v; want the write error alone", a, err)
	}
	if got := told(); got != 0 || !strings.Contains(keptRefs(keptDecisions(t, r.pool, r.records, heldTaskRoot)), ref) {
		t.Fatalf("after the failed write the decision was told %d times or not kept", got)
	}
	exec(`drop trigger refuse_the_tell on parked_decisions`)
	// A definite Postgres refusal makes the machine read its row again and pause writes for
	// one probe interval. The sweep after that interval can offer the same task again.
	observe := func() {
		handleTaskEvent(t, m, supervise.RuntimeObservation{Observation: runtime.Observation{
			Locator: *m.Claim().Locator, Kind: runtime.Alive, At: clock.Now()}})
		m.Wait()
	}
	observe()
	if value, _ := values.Value(r.token); value.Number != old.Number || value.Epoch != old.Revision.Epoch || value.Revision != old.Revision.Revision {
		t.Fatalf("the sweep offered %+v inside the write pause, want revision %+v unchanged", value, old.Revision)
	}
	clock.advance(r.sup.deps.Timeouts.Probe)
	observe()
	if value, _ := values.Value(r.token); value.Number != old.Number || value.Revision <= old.Revision.Revision {
		t.Fatalf("the sweep left value %+v at the old revision %+v; want the same number at a new revision\n%s", value, old.Revision, log.String())
	}
	var causes []string
	for _, row := range loggedLines(t, log.String(), "supervise: a task value was written") {
		if row["task"] == float64(old.Number) {
			cause, _ := row["cause"].(string)
			causes = append(causes, cause)
		}
	}
	if !slices.Equal(causes, []string{supervise.TaskValueQueued, supervise.TaskValueTakeFailed}) {
		t.Fatalf("writes of task %d logged causes %v, want queued then take-failed", old.Number, causes)
	}
	if a := takeValue(t, m, values); a.Outcome != supervise.TakeOutcomeAccepted || !strings.Contains(a.Text, ref) || told() != 1 {
		t.Fatalf("retried take = %+v, decision told %d times; want accepted with the decision told once", a, told())
	}
	r.readmit()
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		task, _, err := r.engine.ParkedDecisionTask(ctx, tx, r.root)
		if strings.Contains(task, ref) {
			t.Errorf("the next start named %s again: %q", ref, task)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := told(); got != 1 {
		t.Fatalf("the next start told the decision again: %d tells", got)
	}
}

func TestConfirmationEventIDKeepsPushIDsAndDistinguishesNumberedDeliveries(t *testing.T) {
	t.Parallel()
	c := supervise.Claim{Token: "claim-a", Generation: 9}
	if id := confirmationEventID(c); id != "task-confirmed:claim-a:9" {
		t.Fatalf("no-delivery ID = %q", id)
	}
	c.Pending = &supervise.Delivery{ID: "outbox:10"}
	if id := confirmationEventID(c); id != "task-confirmed:claim-a:outbox:10" {
		t.Fatalf("push delivery ID = %q", id)
	}
	c.Pending.Number = 1
	id := confirmationEventID(c)
	if id != "task-confirmed:claim-a:outbox:10:task-1" {
		t.Fatalf("take delivery ID = %q", id)
	}
	c.Generation++
	if retried := confirmationEventID(c); retried != id {
		t.Fatalf("same take at another launch got %q, want %q", retried, id)
	}
	c.Pending.ID = "outbox:20"
	if next := confirmationEventID(c); next == id {
		t.Fatalf("new delivery reusing the number got the previous fact ID %q", next)
	}
}
