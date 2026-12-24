package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A suspension that holds a pod's update rounds is itself what the notice reports. The notice
// goes only to its issue, with the command that resumes its own architect. A child's pod is not
// held by the parent architect's suspension: its notice gets the ordinary issue fallback while
// the parent cannot take it, and a later notice can reach the parent after it resumes.
func TestAPodNoticeIsWrittenOnTheIssueWhenItsArchitectsSuspensionHoldsThePod(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-1", "LEGION-2"
	for _, tc := range []struct {
		name  string
		by    supervise.SuspendSource
		issue string
	}{
		{name: "the_operator_suspended_the_root_architect", by: supervise.SuspendedByOperator, issue: parent},
		{name: "the_controller_suspended_the_root_architect", by: supervise.SuspendedByController, issue: parent},
		{name: "control:_a_notice_of_the_child's_pod", by: supervise.SuspendedByOperator, issue: child},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architect := mustClaimToken(t, parent, claim.RoleArchitect)
			machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: architect, Project: "legion", Tree: parent, Issue: parent,
				Role: claim.RoleArchitect, State: supervise.StateSuspended, SuspendedBy: tc.by}, "")
			if err != nil {
				t.Fatalf("create the root architect suspended by %s: %v", tc.by, err)
			}
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &holderPublisher{}
			publisher.holds(legionController, "ses_controller")
			publisher.setAbsent(architectTopic(t, parent))
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
				supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			outputs := captureNoticeOutputs(t, runner)
			waiting := record.Notice{Kind: record.PodWaitHeldNotice, Role: claim.RoleImplementer,
				Reason: "implementer of " + tc.issue + " cannot start. The pod of " + tc.issue + " was made before the issue's plan named implementer, and no role runs in it."}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, tc.issue, waiting, time.Now()))
			for range 2 {
				if err := runner.notice(ctx, row, waiting); err != nil {
					t.Fatalf("run the pod-wait-held notice: %v", err)
				}
			}
			if err := runner.finish(ctx, row); err != nil {
				t.Fatalf("finish the pod notice under its lease: %v", err)
			}
			messages := outputs.requireCount(t, tc.issue, 1)
			for _, want := range []string{"pod-wait-held:", waiting.Reason, record.MessageMarker(row.ID)} {
				if !strings.Contains(messages[0], want) {
					t.Errorf("the message on %s %q does not include %q", tc.issue, messages[0], want)
				}
			}
			if attempts, delivered := publisher.snapshot(); attempts != 0 || len(delivered) != 0 || outboxRows(t, pool) != 0 {
				t.Fatalf("suspended architect: %d publish attempts, delivered %+v, %d rows; want no publish to any role and no rows left", attempts, delivered, outboxRows(t, pool))
			}
			resume := "legion claims resume --claim " + string(architect)
			if tc.issue == parent {
				outputs.requireCount(t, child, 0)
				for _, want := range []string{"suspension holds the update rounds of the pod", resume} {
					if !strings.Contains(messages[0], want) {
						t.Errorf("the message on the parent's issue %q does not include %q", messages[0], want)
					}
				}
				return
			}
			outputs.requireCount(t, parent, 0)
			if strings.Contains(messages[0], resume) || strings.Contains(messages[0], "suspension holds the update rounds of the pod") {
				t.Fatalf("the child's post assigns its pod's hold to the parent claim: %q", messages[0])
			}

			sup.deps.Conns.(*fake.Conns).Register(architect, fake.NewConn())
			if err := machine.Handle(ctx, supervise.RequestResume{Claim: architect, By: supervise.SuspendedByOperator}); err != nil {
				t.Fatalf("resume the parent architect: %v", err)
			}
			readyClaimOf(t, sup, architect, claim.RoleArchitect)
			machine.Wait()
			publisher.setAbsent()
			publisher.holdBy(func() string { return machine.Claim().Session })
			next := leasedOutboxRow(t, pool, records, mustOutboxRow(t, child, waiting, time.Now()))
			if err := runner.notice(ctx, next, waiting); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("run the child's next notice: %v, want a wait for the parent architect's receipt", err)
			}
			attempts, delivered := publisher.snapshot()
			if attempts != 1 || len(delivered) != 1 || delivered[0].topic != architectTopic(t, parent) || delivered[0].key != waiting.PublishKey(next) {
				t.Fatalf("after resume: %d attempts, delivered %+v; want one copy of the child's new notice to the parent", attempts, delivered)
			}
			takePublishedNotice(t, runner, delivered[0], runner.now())
			if err := runner.notice(ctx, next, waiting); err != nil {
				t.Fatalf("settle the child's notice after the parent took it: %v", err)
			}
			if err := runner.finish(ctx, next); err != nil {
				t.Fatalf("finish the child's delivered notice: %v", err)
			}
			outputs.requireCount(t, child, 1)
			outputs.requireCount(t, parent, 0)
			if attempts, _ := publisher.snapshot(); attempts != 1 || outboxRows(t, pool) != 0 {
				t.Fatalf("after take: %d publish attempts and %d outbox rows, want the original attempt and no rows", attempts, outboxRows(t, pool))
			}
		})
	}
}

// A definitive refusal or Envoy's dead letter sends a workspace-no-reader notice only to its
// issue. A stored message is not a delivery: the record remains open until the report, and a
// take instead records delivery without an issue post.
func TestAPodNoticeTheListenerWillNeverForwardIsWrittenOnTheIssue(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	for _, tc := range []struct {
		name   string
		err    error
		report string
	}{
		{name: "its_architect's_session_does_not_take_the_delivery_mode",
			err: notify.ErrRefusedByHolder{Holder: "ses_arch"}},
		{name: "the_listener's_grant_denies_the_forward",
			err: notify.ErrPublishDenied{Message: "envoy: the message bus denied the publish under this listener's own permissions"}},
		{name: "the_stored_copy_expires_without_a_take", report: intake.NoticeReportExpired},
		{name: "control:_the_architect_takes_the_publish", report: intake.NoticeReportTaken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			listener := &coreListener{}
			topic := architectTopic(t, issue)
			if tc.err != nil {
				listener.refuse(topic, tc.err)
			}
			rig := newNoReaderRig(t, false, listener)
			registerProjectControllerAs(t, rig.pool.Config().ConnString(), "legion", "ses_controller")
			listener.holds(legionController, "ses_controller")
			outputs := captureNoticeOutputs(t, rig.runner)
			row := record.OutboxRow{ID: rig.row, Issue: issue, Kind: record.OutboxKindNotice}
			key := rowKey(t, rig.pool, row.ID)
			if err := rig.runner.runRow(ctx, row); err != nil {
				t.Fatalf("run the architect's row: %v", err)
			}
			if sent := listener.to(topic); len(sent) != 1 || sent[0].key != key {
				t.Fatalf("Envoy saw %+v, want one publish under the original row's key %q", sent, key)
			}
			if tc.report != "" {
				if _, queued := outboxRowOf(t, rig.pool, row.ID); !queued {
					t.Fatal("storage ended the row before Envoy reported its outcome")
				}
				rig.wantOutcome(t, "before Envoy's report", "", time.Time{})
				outputs.requireCount(t, issue, 0)
				rig.clock = rig.clock.Add(time.Millisecond)
				role := string(mustClaimToken(t, issue, claim.RoleArchitect))
				for range 2 {
					applyNoticeRuntimeReport(t, rig.runner, tc.report, role, key)
					if err := rig.runner.runRow(ctx, row); err != nil {
						t.Fatalf("run the row after Envoy's %s report: %v", tc.report, err)
					}
				}
			}
			if _, queued := outboxRowOf(t, rig.pool, row.ID); queued || len(listener.to(topic)) != 1 {
				t.Fatalf("after settlement: row queued = %t, publishes = %+v; want only the original publish and no pending row", queued, listener.to(topic))
			}
			if copies := listener.to(controllerRoleTopic); len(copies) != 0 || outboxRowsOfKind(t, rig.pool, issue, record.OutboxKindControllerNotice) != 0 {
				t.Fatalf("controller notice copies = %+v or a controller row remains; want neither", copies)
			}
			if tc.report == intake.NoticeReportTaken {
				outputs.requireCount(t, issue, 0)
				rig.wantOutcome(t, "after the take", store.NoReaderDelivered, rig.clock)
				return
			}
			posts := outputs.requireCount(t, issue, 1)
			for _, want := range []string{"workspace-no-reader:", rig.notice.Reason, record.MessageMarker(row.ID)} {
				if !strings.Contains(posts[0], want) {
					t.Errorf("the message on %s %q does not include %q", issue, posts[0], want)
				}
			}
			rig.wantOutcome(t, "after issue fallback", "not delivered: written on its issue", time.Time{})
		})
	}
}
