package workflowcore_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

func TestTheSecondObligationPointKeepsOnlyAnIssueMessage(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	runner := r.daemon()
	if _, err := runner.Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report))); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(2000 * time.Second)
	if n, err := runner.Sweep(t.Context()); err != nil || n != 2 {
		t.Fatalf("the work and alert points delivered = %d, %v; want 2, nil", n, err)
	}
	alerts, controllers, messages := alertsAndMessages(r)
	if len(messages) != 1 || !strings.Contains(messages[0].Body, "LEGION-208/default/2/implementer/1") {
		t.Fatalf("issue messages = %+v; want one naming the open step obligation", messages)
	}
	if len(alerts) != 0 || len(controllers) != 0 {
		t.Fatalf("queued %d operator alerts and %d controller copies; want neither", len(alerts), len(controllers))
	}
}

func TestTheAlertPointCarriesTheRecordedStartError(t *testing.T) {
	t.Parallel()
	const open = "Obligation step LEGION-208/default/2/implementer/1 episode 1 remains open."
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
			if len(alerts) != 0 || len(controllers) != 0 {
				t.Fatalf("queued %d operator alerts and %d controller copies; want neither", len(alerts), len(controllers))
			}
			if len(messages) != 1 || !strings.HasSuffix(messages[0].Body, tc.want) {
				t.Fatalf("issue messages = %+v, want one ending with %q", messages, tc.want)
			}
		})
	}
}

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
