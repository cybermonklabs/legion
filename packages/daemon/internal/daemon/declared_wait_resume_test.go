package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// An implementer that declared a wait and whose process then ends is down while its wait's time
// passes. The wait's timer (wait_due) runs in the outbox once the time has passed, the start it
// queues relaunches the claim in its own session, and once the agent is up again its first
// prompt is its next check: the task that says its wait's time came, which the supervisor's send
// guards let through (WaitHolds, WaitTaskCurrent), wired as the daemon wires them.
func TestAWorkerDownAtItsWaitsTimeIsWokenInItsSessionWithItsNextCheck(t *testing.T) {
	t.Parallel()
	const session = "ses-implementer-ci"
	r := newLeftRig(t)
	w := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, handlers: []intake.Handler{r.engine, r.admission},
		log: quietLogger()}
	r.sup.deps.WaitHolds = w.waitHolds
	r.sup.deps.WaitTaskCurrent = w.waitTaskCurrent
	token := r.implementing(session)

	var run record.Run
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = r.records.RunOfClaim(ctx, tx, leftRoot, 1, token)
		if err == nil && (!found || run.Mark != record.RunOpen) {
			t.Fatalf("the implementer works %+v (found %t), want its open run", run, found)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	declared := r.clock.Now().UTC()
	r.apply("wait-declared:ci", intake.WaitDeclared{Run: run.Ref, Claim: token, Session: session, ID: "ci-wait",
		WaitingOn: "CI on the head", At: declared, WakeAt: declared.Add(time.Hour), TakenEntry: run.Entry.Entry})
	sent := len(r.conns[token].Prompts())

	machine := r.machine(token)
	if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: r.clock.Now()}}); err != nil {
		t.Fatalf("end the implementer's process: %v", err)
	}
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
	r.clock.advance(2 * time.Hour)
	r.drain()
	r.bringUp(token, session)
	r.settle()

	prompts := r.conns[token].Prompts()[sent:]
	if len(prompts) == 0 {
		t.Fatalf("the relaunched implementer was sent nothing; it holds %#v", r.machine(token).Claim().Pending)
	}
	if first := prompts[0]; !strings.Contains(first.Message, "The time of your wait ci-wait came.") {
		t.Fatalf("the relaunched implementer's first prompt is %s: %q, want its wait's next check", first.DeliveryID, first.Message)
	}
	if got := r.machine(token).Claim(); got.Session != session || got.Role != claim.RoleImplementer {
		t.Fatalf("the relaunched claim records session %q, role %s; want %s, the session it waited in", got.Session, got.Role, session)
	}
}
