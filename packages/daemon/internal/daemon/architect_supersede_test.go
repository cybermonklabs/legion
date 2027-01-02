package daemon

import (
	"context"
	"fmt"
	"slices"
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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestTheResumeOfAnAnsweredRootReachesItsArchitectInPlaceOfAWaitingTaskOfALowerEntry(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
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
	r.runStarts()

	r.bringUp()

	resume := fmt.Sprintf("A person answered your ask %s on %s", mainPathAsk, r.key)
	if heard := r.hears(); len(heard) != 1 || !strings.Contains(heard[0], resume) {
		t.Fatalf("the relaunched architect heard %q, want the resume's task alone, naming %q: the task of entry 1 waited as the root left it", heard, resume)
	}
	if given := r.machine().Claim().GivenEntry; given != 2 {
		t.Fatalf("the relaunched architect was given entry %d, want the resume's 2", given)
	}
}

func TestADecisionThatAStartOfTheRunBeforeNamedIsToldToTheReadmittedArchitect(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	ref := r.decide(mainPathAsk)
	r.admitPass()
	r.runStarts()
	r.bringUp()
	if heard := r.hears(); len(heard) != 1 || strings.Contains(heard[0], ref) {
		t.Fatalf("the architect heard %q, want its first task alone without %s: a catch-up tells a kept decision", heard, ref)
	}
	if kept := keptDecisions(t, r.pool, r.records, r.key); len(kept) != 1 || kept[0].Ref != ref {
		t.Fatalf("%s keeps %#v, want %s, which no catch-up told yet", r.key, kept, ref)
	}

	r.park()
	r.runSuspend()
	r.handBack()
	r.runStarts()

	kept := keptDecisions(t, r.pool, r.records, r.key)
	if len(kept) != 1 || kept[0].Ref != ref || kept[0].HeldBy.Claim != "" {
		t.Fatalf("%s keeps %#v, want %s standing, held by no start, once the run whose start named it ended", r.key, kept, ref)
	}

	before := len(r.said)
	r.bringUp()
	if heard := r.hears()[before:]; len(heard) != 1 || !strings.Contains(heard[0], workflow.ArchitectFreshTreeLabel+" 2") || strings.Contains(heard[0], ref) {
		t.Fatalf("the re-admitted architect heard %q, want generation 2's task alone without %s", heard, ref)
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
	kept = keptDecisions(t, r.pool, r.records, r.key)
	if len(kept) != 1 || kept[0].ClaimedBy == 0 {
		t.Fatalf("%s keeps %#v, want %s claimed by a catch-up", r.key, kept, ref)
	}
	telling := slices.IndexFunc(catchUps, func(row record.OutboxRow) bool { return row.ID == kept[0].ClaimedBy })
	if telling < 0 {
		t.Fatalf("row %d claims %s, want one of the catch-ups %+v", kept[0].ClaimedBy, ref, catchUps)
	}
	catchUp := catchUps[telling]
	payload, err := record.DecodeOutboxPayload(catchUp)
	if err != nil {
		t.Fatalf("decode the catch-up %d: %v", catchUp.ID, err)
	}
	if notice := payload.(record.Notice); notice.CatchUp == nil || !strings.Contains(notice.CatchUp.Decided, ref) {
		t.Fatalf("the catch-up of launch %d is %#v, want it naming %s", ready.Generation, payload, ref)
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
