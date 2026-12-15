package workflowcore_test

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Dropping an OwnerNotice must fail: a due work point queues the owner selected
// when the obligation opened, with its exact identity, in the same transaction.
func TestWorkPointQueuesTheBoundOwnersNotice(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	runner := workflowcore.Runner(r.pool, r.adapter()).WithClock(r.clock)
	if _, err := runner.Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report))); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(120 * time.Second)
	if n, err := runner.Sweep(t.Context()); err != nil || n != 1 {
		t.Fatalf("the work point delivered = %d, %v; want 1, nil", n, err)
	}
	var owners []record.Notice
	for _, notice := range payloads[record.Notice](r, record.OutboxKindNotice) {
		if notice.Kind == record.CoreObligationOwnerNotice {
			owners = append(owners, notice)
		}
	}
	want := record.ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1}
	if len(owners) != 1 || owners[0].Claim != claim.Token("legion-legion-legion-208-architect") || owners[0].Obligation == nil || *owners[0].Obligation != want {
		t.Fatalf("owner notices = %+v, want one for the original owner and %+v", owners, want)
	}
}

// Dropping a ControllerNotice must fail independently of the owner notice.
func TestControllerPointQueuesTheControllerNotice(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	runner := workflowcore.Runner(r.pool, r.adapter()).WithClock(r.clock)
	if _, err := runner.Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report))); err != nil {
		t.Fatal(err)
	}
	// Controller point: 120s work + 3770s budget - 1890s = 2000s.
	r.clock.Advance(2000 * time.Second)
	if n, err := runner.Sweep(t.Context()); err != nil || n != 2 {
		t.Fatalf("the work and controller points delivered = %d, %v; want 2, nil", n, err)
	}
	var controllers []record.ControllerNotice
	for _, notice := range payloads[record.ControllerNotice](r, record.OutboxKindControllerNotice) {
		if notice.Kind == record.CoreObligationControllerNotice {
			controllers = append(controllers, notice)
		}
	}
	want := record.ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1}
	if len(controllers) != 1 || controllers[0].Obligation == nil || *controllers[0].Obligation != want {
		t.Fatalf("controller notices = %+v, want one for %+v", controllers, want)
	}
}

// A lack of an actual start failure is not a reason to suppress an outage join.
func TestNoRecordedStartFailureStillJoinsTheOutage(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	runner := workflowcore.Runner(r.pool, r.adapter()).WithClock(r.clock)
	if _, err := runner.Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report))); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(3880 * time.Second)
	if n, err := runner.Sweep(t.Context()); err != nil || n != 3 {
		t.Fatalf("the three points delivered = %d, %v; want 3, nil", n, err)
	}
	got := payloads[record.CoreOutage](r, record.OutboxKindCoreOutage)
	want := record.ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1}
	if len(got) != 1 || got[0].Action != "join" || got[0].Project != "LEGION" || got[0].Item != 1 ||
		got[0].Obligation == nil || *got[0].Obligation != want || got[0].LastError != "no start error is recorded" {
		t.Fatalf("outage joins = %+v, want one for %+v with no start error recorded", got, want)
	}
}
