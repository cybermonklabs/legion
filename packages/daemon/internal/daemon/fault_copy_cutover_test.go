package daemon

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAGivenUpEventIsPublishedToTheExactClaim(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-2"
	const token = claim.Token("legion-legion-legion-2-grader-2")
	now := time.Now().UTC()
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	root := noticeTree(t, runner.pool, runner.records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, root.Key, supervise.StateWorking, "ses_arch")
	runner.supervisor = sup
	for _, recipient := range []struct {
		claim   claim.Token
		session string
	}{
		{"legion-legion-legion-2-grader", "ses_grader_1"},
		{token, "ses_grader_2"},
	} {
		if _, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
			Token: recipient.claim, Project: "legion", Tree: "LEGION-1", Issue: issue,
			Role: "grader", Session: recipient.session, State: supervise.StateWorking,
		}, ""); err != nil {
			t.Fatalf("record grader claim %s: %v", recipient.claim, err)
		}
	}
	listener.answer("ses_grader_2", "live")
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, issue, record.Notice{
		Kind: "event-given-up", Role: "grader", Claim: token,
		Reason: "Legion could not process event wake-27. Read record 27 with legion intake.",
	}, now))
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	published := listener.publishes()
	if len(published) != 1 || published[0].Topic != "notifications.role.legion-legion-legion-2-grader-2" ||
		published[0].Message != "event-given-up on LEGION-2" || published[0].Payload == nil {
		t.Fatalf("published %+v; want only the second grader's notice", published)
	}
	var got record.Notice
	if err := json.Unmarshal([]byte(*published[0].Payload), &got); err != nil {
		t.Fatal(err)
	}
	if got.Claim != "legion-legion-legion-2-grader-2" || got.Role != "grader" || got.Kind != "event-given-up" {
		t.Fatalf("published failure = %+v; want the second grader's event-given-up notice", got)
	}
}

func TestAGivenUpIssueEventDoesNotTargetAParentArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		lingers bool
	}{{"live child architect", false}, {"vacant child architect on a lingering tree", true}} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
			root := noticeTree(t, runner.pool, runner.records, tc.lingers)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, root.Key, supervise.StateWorking, "ses_parent")
			runner.supervisor = sup
			if !tc.lingers {
				listener.answer("ses_child", "live")
			}
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-2", record.Notice{
				Kind: "event-given-up", Role: "architect", Reason: "Legion could not process event dispatch-27.",
			}, now))
			assertArchitectFaultAccepted(t, runner, listener, "LEGION-2", "event-given-up",
				"notifications.role.legion-legion-legion-2-architect", "dispatch-27", tc.lingers)
		})
	}
}

func TestAPendingFaultCopyFinishesWithoutReachingTheController(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, func() time.Time { return now })
	alerts := &pubsubStandin{}
	runner.alerts = alertRouteTo(t, &logged, alerts)
	root := noticeTree(t, runner.pool, runner.records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, root.Key, supervise.StateWorking, "ses_arch")
	runner.supervisor = sup
	listener.answer("ses_arch", "live")
	obligation := &record.ObligationRef{Kind: "step", Subject: "LEGION-1/default/2/implementer/1", Episode: 1}
	historical := []record.ControllerNotice{
		{Kind: "architect-stalled", Role: "architect", Reason: "The architect of LEGION-1 closed its turn without taking work."},
		{Kind: "intake-gave-up", Count: 1, GiveUps: []record.NoticeGiveUp{{Consumer: "legion-go-LEGION-dispatch", ID: 9}}},
		{Kind: "provider-errors", Role: "implementer", Reason: "Six turns ended in provider errors."},
		{Kind: "memory-guard-kill", Role: "implementer", Reason: "The process crossed its memory limit."},
		{Kind: "core-obligation-controller", Obligation: obligation},
		{Kind: "claim-write-refused", Role: "implementer", Reason: "The store rejected the claim write."},
		{Kind: "update-stalled", Update: &record.UpdateStalled{Round: "pod:old", Waiting: []record.UpdateWaiting{{Claim: "legion-LEGION-1-implementer", State: "failed"}}}},
		{Kind: "pod-wait-held", Role: "tester", Reason: "The next pod has not started."},
		{Kind: "workspace-kept", Reason: "The workspace was kept."},
		{Kind: "workspace-taken", Reason: "The workspace was taken."},
		{Kind: "workspace-no-reader", Reason: "No process could read the workspace."},
		{Kind: "closed-check-failed", Reason: "The unit check failed after the issue closed."},
		{Kind: "merge-unread", Reason: "The issue's merge could not be read."},
		{Kind: "production-check-held", Reason: "There was no replacement pod."},
		{Kind: "session-store-fault", Role: "implementer", Reason: "The session store could not be read."},
		{Kind: "worker-stalled", Role: "architect", Reason: "The worker did not stop."},
		{Kind: "core-obligation-alert", Obligation: obligation},
	}
	for _, notice := range historical {
		enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-1", notice, now))
	}
	providerFailure := record.Notice{Kind: "provider-errors", Role: "implementer", Reason: "Six turns ended in provider errors."}
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-1", providerFailure, now))
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "ACME-1", providerFailure, now))
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "ACME-1", record.ControllerNotice{
		Kind: "merge-unread", Reason: "The issue's merge could not be read.",
	}, now))
	readOtherRows := func() []int64 {
		t.Helper()
		var ids []int64
		if err := runner.pool.QueryRow(t.Context(), `select array_agg(id order by id) from outbox where project = 'ACME'`).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	otherRows := readOtherRows()
	if len(otherRows) != 2 {
		t.Fatalf("second project has rows %v, want both planted rows", otherRows)
	}
	if got := outboxRows(t, runner.pool); got != 20 {
		t.Fatalf("seeded %d rows, want all 17 old controller kinds, one old architect kind, and two other-project rows", got)
	}
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Errorf("the sender attempted %v, want no Envoy send for a retired row", got)
	}
	if attempts, messages := alerts.state(); attempts != 0 || len(messages) != 0 {
		t.Errorf("the alert publisher received %d attempts and %v, want no send for a retired row", attempts, messages)
	}
	if pending := outboxRows(t, runner.pool); pending != 2 || !slices.Equal(readOtherRows(), otherRows) {
		t.Errorf("outbox has %d rows (other project %v); want only the other project's original rows %v", pending, readOtherRows(), otherRows)
	}
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-1", record.Notice{
		Kind: "phase-finished", Reason: "The implementation is ready for testing.",
	}, now))
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if pending := outboxRows(t, runner.pool); pending != 2 || !slices.Equal(readOtherRows(), otherRows) {
		t.Errorf("outbox has %d rows (other project %v) after the ordinary notice; want only %v", pending, readOtherRows(), otherRows)
	}
	if got := listener.publishes(); len(got) != 1 ||
		got[0].Topic != "notifications.role.legion-legion-legion-1-architect" || got[0].Message != "phase-finished on LEGION-1" {
		t.Fatalf("published %+v; want only the architect's phase-finished notice", got)
	}
}
