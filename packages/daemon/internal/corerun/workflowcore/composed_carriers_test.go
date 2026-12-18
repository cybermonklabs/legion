package workflowcore_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	runner := r.daemon()
	if _, err := runner.Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report))); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(time.Duration(limits.WorkDeliver) * time.Millisecond)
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
	runner := r.daemon()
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

// A step whose start the engine refused or failed has its start error on record against its owed
// start (core_start_errors: the engine's refusal of a lost role or model, item 8, or a failed
// start). The controller point tells the controller that error with the obligation, so the
// controller reads why the step stands without an agent, not only that it remains open. With no
// error recorded, the notice says the obligation remains open, as before.
func TestTheControllerPointCarriesTheRecordedStartError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, recorded, want string
	}{
		{name: "a start error recorded", recorded: "step 2 names the role implementer, which the deployment no longer defines",
			want: "Obligation step LEGION-208/default/2/implementer/1 episode 1 remains open at its controller point. Its start failed: step 2 names the role implementer, which the deployment no longer defines."},
		{name: "none recorded", want: "Obligation step LEGION-208/default/2/implementer/1 episode 1 remains open at its controller point."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, report := planned(t)
			runner := r.daemon()
			if _, err := runner.Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report))); err != nil {
				t.Fatal(err)
			}
			if tc.recorded != "" {
				r.write(func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `insert into core_start_errors (project, issue, generation, owed_effect, last_error)
						select project, issue, generation, episode, $1 from core_live_obligations where subject = $2`,
						tc.recorded, "LEGION-208/default/2/implementer/1")
					return err
				})
			}
			r.clock.Advance(2000 * time.Second)
			if n, err := runner.Sweep(t.Context()); err != nil || n != 2 {
				t.Fatalf("the work and controller points delivered = %d, %v; want 2, nil", n, err)
			}
			var reasons []string
			for _, notice := range payloads[record.ControllerNotice](r, record.OutboxKindControllerNotice) {
				if notice.Kind == record.CoreObligationControllerNotice {
					reasons = append(reasons, notice.Reason)
				}
			}
			if len(reasons) != 1 || reasons[0] != tc.want {
				t.Fatalf("controller notices' reasons = %q, want exactly %q", reasons, tc.want)
			}
		})
	}
}

// A lack of an actual start failure is not a reason to suppress an outage join.
func TestNoRecordedStartFailureStillJoinsTheOutage(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	runner := r.daemon()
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
