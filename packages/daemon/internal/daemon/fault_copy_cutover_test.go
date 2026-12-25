package daemon

import (
	"bytes"
	"encoding/json"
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
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	root := noticeTree(t, runner.pool, runner.records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, root.Key, supervise.StateWorking, "ses_arch")
	runner.supervisor = sup
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-1", record.ControllerNotice{
		Kind: "provider-errors", Role: "implementer", Reason: "Six turns ended in provider errors.",
	}, now))
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-1", record.ControllerNotice{
		Kind: "closed-check-failed", Reason: "The unit check failed after the issue closed.",
	}, now))
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-1", record.ControllerNotice{
		Kind: "merge-unread", Reason: "The issue's merge could not be read.",
	}, now))
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := listener.publishes(); len(got) != 0 {
		t.Errorf("the controller received %+v, want none of the three retired faults", got)
	}
	if pending := outboxRows(t, runner.pool); pending != 0 {
		t.Errorf("outbox has %d fault rows left; want all three settled", pending)
	}
	listener.answer("ses_arch", "live")
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-1", record.Notice{
		Kind: "phase-finished", Reason: "The implementation is ready for testing.",
	}, now))
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if pending := outboxRows(t, runner.pool); pending != 0 {
		t.Errorf("outbox has %d rows left; want the ordinary notice settled", pending)
	}
	if got := listener.publishes(); len(got) != 1 ||
		got[0].Topic != "notifications.role.legion-legion-legion-1-architect" || got[0].Message != "phase-finished on LEGION-1" {
		t.Fatalf("published %+v; want only the architect's phase-finished notice", got)
	}
}
