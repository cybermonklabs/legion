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

// alertsAndMessages is the alert route's rows (alert-class controller notices of an obligation at
// its alert point), the controller's rows of an obligation notice, and the issue's messages the
// outbox holds.
func alertsAndMessages(r *rig) (alerts, controllers []record.ControllerNotice, messages []record.MessagePost) {
	for _, notice := range payloads[record.ControllerNotice](r, record.OutboxKindControllerNotice) {
		switch notice.Kind {
		case record.CoreObligationAlertNotice:
			alerts = append(alerts, notice)
		case record.CoreObligationControllerNotice:
			controllers = append(controllers, notice)
		}
	}
	return alerts, controllers, payloads[record.MessagePost](r, record.OutboxKindDispatchMessage)
}

// The alert point (R7: the deadline minus 2r) writes the obligation still
// open there on its issue as a Dispatch message and gives the alert route one alert of it, in the
// same transaction; the controller is told nothing. Dropping either write, or telling the
// controller instead, fails here.
func TestAlertPointQueuesTheIssueMessageAndOneAlert(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	runner := r.daemon()
	if _, err := runner.Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report))); err != nil {
		t.Fatal(err)
	}
	// Alert point: 120 s work + 1900 s budget - 20 s = 2000 s.
	r.clock.Advance(2000 * time.Second)
	if n, err := runner.Sweep(t.Context()); err != nil || n != 2 {
		t.Fatalf("the work and alert points delivered = %d, %v; want 2, nil", n, err)
	}
	alerts, controllers, messages := alertsAndMessages(r)
	want := record.ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1}
	if len(alerts) != 1 || alerts[0].Obligation == nil || *alerts[0].Obligation != want {
		t.Fatalf("alerts = %+v, want one for %+v", alerts, want)
	}
	if class, _ := record.ControllerNoticeClass(alerts[0].Kind); class != record.ClassAlert {
		t.Fatalf("the alert's class = %q, want %q: the outbox gives it the alert route, never the controller", class, record.ClassAlert)
	}
	if len(controllers) != 0 {
		t.Fatalf("controller notices = %+v, want none: the alert point tells no controller", controllers)
	}
	if len(messages) != 1 || messages[0].Body != alerts[0].Reason {
		t.Fatalf("issue messages = %+v, want one whose body is the alert's text %q", messages, alerts[0].Reason)
	}
}

// A step whose start the engine refused or failed has its start error on record against its owed
// start (core_start_errors: the engine's refusal of a lost role or model, item 8, or a failed
// start). The alert point writes that error with the obligation on the issue and in the alert, so a
// person reads why the step stands without an agent, not only that it remains open. With no error
// recorded, they say the obligation remains open.
func TestTheAlertPointCarriesTheRecordedStartError(t *testing.T) {
	t.Parallel()
	const open = "Obligation step LEGION-208/default/2/implementer/1 episode 1 remains open at its alert point; no agent carries it, and it joins the project's outage item if it is still open at its outage point."
	for _, tc := range []struct {
		name, recorded, want string
	}{
		{name: "a start error recorded", recorded: "step 2 names the role implementer, which the deployment no longer defines",
			want: open + " Its start failed: step 2 names the role implementer, which the deployment no longer defines."},
		{name: "none recorded", want: open},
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
				t.Fatalf("the work and alert points delivered = %d, %v; want 2, nil", n, err)
			}
			alerts, controllers, messages := alertsAndMessages(r)
			if len(controllers) != 0 {
				t.Fatalf("the alert point queued controller notices: %+v", controllers)
			}
			if len(alerts) != 1 || alerts[0].Reason != tc.want {
				t.Fatalf("alerts = %+v, want one whose text is exactly %q", alerts, tc.want)
			}
			if len(messages) != 1 || messages[0].Body != tc.want {
				t.Fatalf("issue messages = %+v, want one whose body is exactly %q", messages, tc.want)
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
	r.clock.Advance(2010 * time.Second)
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
