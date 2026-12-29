package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheResumeOfAnAnsweredRootIsSentBeforeAnUnconfirmedTaskOfALowerEntry(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	initialStart := r.queuedArchitectStart(1, 1)
	r.runStarts()
	r.bringUp()
	held := r.recordedStartDelivery(initialStart)
	if !held.ConfirmedAt.IsZero() {
		t.Fatalf("the architect's first task = %#v, want delivery %q still unconfirmed", held, held.ID)
	}
	initial := r.prompts()
	if len(initial) != 1 || initial[0].DeliveryID != held.ID || initial[0].SendID == "" {
		t.Fatalf("before stopping the architect was prompted %+v, want one send of delivery %q from start row %d",
			initial, held.ID, initialStart.row.ID)
	}
	machine := r.machine()
	if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		t.Fatalf("end the architect's process: %v", err)
	}
	r.waitMachine()

	root := r.issue()
	root.Phase = phase.AwaitingPerson
	root.Awaiting = &record.Awaiting{Ask: mainPathAsk, Since: record.EventMark{Seq: r.nextSeq()}}
	r.put(root)
	r.recordClaim()
	r.apply("ask-answered", intake.DispatchAskClosed{Key: r.key, Ask: mainPathAsk, Kind: record.AskQuestion, State: "answered",
		Actor: alice, Mark: record.EventMark{Seq: r.nextSeq()}})
	if got := r.issue(); got.Phase != phase.Admitted || got.Awaiting != nil || got.Generation != 1 {
		t.Fatalf("the answered root = %+v, want it admitted again in generation 1 on the resume's handout", got)
	}
	start := r.queuedArchitectStart(1, 2)
	if waiting := start.request.Awaiting; waiting == nil || waiting.Ask != mainPathAsk || waiting.AnsweredBy != record.AnsweredByAsk {
		t.Fatalf("architect resume row %d records answer %+v, want an answer to %q", start.row.ID, waiting, mainPathAsk)
	}
	sent := len(r.prompts())
	r.runStarts()
	resume := r.recordedStartDelivery(start)
	r.bringUp()

	prompts := r.prompts()[sent:]
	if len(prompts) == 0 {
		t.Fatalf("the relaunched architect was sent no prompts, want resume delivery %q from start row %d", resume.ID, start.row.ID)
	}
	first := prompts[0]
	if first.DeliveryID == held.ID || first.DeliveryID != resume.ID {
		t.Fatalf("the relaunched architect's first delivery was %q, want resume delivery %q from start row %d of generation %d entry %d, before any delivery of %q",
			first.DeliveryID, resume.ID, start.row.ID, resume.Generation, resume.Entry, held.ID)
	}
	if firstFixtureMarker(first.Message, mainPathAsk) != mainPathAsk {
		t.Fatalf("first delivery %q of the relaunched architect was %q, want it to name ask %q",
			first.DeliveryID, first.Message, mainPathAsk)
	}
	if pending := r.machine().Claim().Pending; pending == nil || pending.Entry != 2 {
		t.Fatalf("the architect holds %#v, want the resume's task of entry 2", pending)
	}
}

func TestADecisionASupersededTaskNamedIsToldToTheReadmittedArchitect(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	ref := r.decide(mainPathAsk)
	r.admitPass()
	r.runStarts()
	r.bringUp()
	held := r.machine().Claim().Pending
	if held == nil || held.Generation != 1 || !strings.Contains(held.Task, ref) || !held.Prompted || !held.ConfirmedAt.IsZero() {
		t.Fatalf("the architect's task before the park = %#v, want its generation-1 task naming %s, sent and unconfirmed", held, ref)
	}
	if kept := keptDecisions(t, r.pool, r.records, r.key); len(kept) != 1 || kept[0].HeldBy.Delivery != held.ID {
		t.Fatalf("%s keeps %#v, want %s held by %s", r.key, kept, ref, held.ID)
	}

	r.park()
	r.runSuspend()
	r.handBack()
	r.runStarts()

	pending := r.machine().Claim().Pending
	if pending == nil || pending.Generation != 2 || strings.Contains(pending.Task, ref) {
		t.Fatalf("the re-admitted architect holds %#v, want generation 2's task, which names nothing %s's first task held", pending, held.ID)
	}
	kept := keptDecisions(t, r.pool, r.records, r.key)
	if len(kept) != 1 || kept[0].Ref != ref || kept[0].HeldBy.Claim != "" || kept[0].ClaimedBy != 0 {
		t.Fatalf("%s keeps %#v, want %s standing, neither held nor claimed, once the task that held it was retired", r.key, kept, ref)
	}

	sent := len(r.prompts())
	r.bringUp()
	if prompts := r.prompts()[sent:]; len(prompts) == 0 || prompts[0].DeliveryID != pending.ID {
		t.Fatalf("the re-admitted architect was prompted %+v, want generation 2's task %s first", prompts, pending.ID)
	}
	ready := r.machine().Claim()
	w := &workflowRuntime{pool: r.pool, records: r.records, handlers: r.runner.handlers}
	if err := w.applyTerminal(r.ctx, ready, supervise.StateReady); err != nil {
		t.Fatalf("apply the ready of launch %d: %v", ready.Generation, err)
	}

	catchUps := catchUpRows(t, r.pool, r.key)
	if len(catchUps) == 0 {
		t.Fatalf("the ready of launch %d wrote no catch-up of %s", ready.Generation, r.key)
	}
	catchUp := catchUps[len(catchUps)-1]
	payload, err := record.DecodeOutboxPayload(catchUp)
	if err != nil {
		t.Fatalf("decode the catch-up %d: %v", catchUp.ID, err)
	}
	if notice := payload.(record.Notice); notice.CatchUp == nil || !strings.Contains(notice.CatchUp.Decided, ref) {
		t.Fatalf("the catch-up of launch %d is %#v, want it naming %s", ready.Generation, payload, ref)
	}
	if kept := keptDecisions(t, r.pool, r.records, r.key); len(kept) != 1 || kept[0].ClaimedBy != catchUp.ID {
		t.Fatalf("%s keeps %#v, want %s claimed by the catch-up %d", r.key, kept, ref, catchUp.ID)
	}

	catchUp.LeaseToken = leaseOutboxRow(t, r.pool, catchUp.ID)
	if err := r.runner.execute(r.ctx, catchUp); err != nil {
		t.Fatalf("run the catch-up %d: %v", catchUp.ID, err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.FinishOutbox(r.ctx, tx, catchUp.ID, catchUp.LeaseToken)
	}); err != nil {
		t.Fatalf("finish the catch-up %d: %v", catchUp.ID, err)
	}
	told := false
	publisher := r.runner.notices.(*outboxPublisher)
	for _, published := range publisher.publishes() {
		notice, ok := published.payload.(record.Notice)
		told = told || (ok && notice.CatchUp != nil && strings.Contains(notice.CatchUp.Decided, ref) &&
			strings.HasSuffix(published.topic, strings.ToLower(string(r.token))))
	}
	if !told {
		t.Fatalf("the architect was published %+v, want a catch-up to %s naming %s", publisher.publishes(), r.token, ref)
	}
	if kept := keptDecisions(t, r.pool, r.records, r.key); len(kept) != 0 {
		t.Fatalf("%s keeps %#v after the catch-up told it, want nothing left to tell", r.key, kept)
	}
}
