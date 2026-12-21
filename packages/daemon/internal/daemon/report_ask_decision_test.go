package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// askBy is a Reader answering that askID was opened by session. It holds no comment's thread.
type askBy struct{ session string }

func (a askBy) AskThread(_ context.Context, askID string) (dispatch.AskThread, error) {
	return dispatch.AskThread{ID: askID, Author: dispatch.Actor{Kind: "session", ID: a.session}}, nil
}

func (a askBy) Thread(_ context.Context, commentID string) (dispatch.Thread, error) {
	return dispatch.Thread{}, fmt.Errorf("no thread of comment %s", commentID)
}

// A person's answer on a controller's report issue reaches the controller as an agent-decision
// notice, even if the worker's own tree is parked. For an ask on the worker's own issue, the
// parked-decision relay sends the notice instead. Each case checks that only one notice arrives.
func TestADecisionOnAnAskOfAnotherIssueReachesSomeone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		askOn   string
		control bool
	}{
		{name: "the ask is on the agent's own issue (control)", askOn: "LEGION-4", control: true},
		{name: "the ask is on the controller's report issue", askOn: "LEGION-900"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			decisionOnAskOf(t, tc.askOn, tc.control)
		})
	}
}

func decisionOnAskOf(t *testing.T, askOn string, control bool) {
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	// A parked tree: root LEGION-1 lingers out of the workflow, with the tester's issue under it.
	noticeTree(t, pool, records, true)
	root, child, report := "LEGION-1", "LEGION-4", askOn
	putOutboxIssue(t, pool, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &root, Title: "Parked child", Phase: phase.Done, Generation: 1, Status: "backlog"})
	// The controller's report issue is in no tree and the daemon records nothing of it.
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := records.Issue(ctx, tx, report)
		if err != nil {
			return err
		}
		if (recorded != nil) != control {
			t.Fatalf("the ask's issue %s is recorded as %#v; control %t", report, recorded, control)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, root, supervise.StateWorking)
	publisher := &holderPublisher{}
	holdAnswerController(t, pool, &publisher.fakeRoleListener)
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)

	// The hand-off ties the decision to the stopped tester's conversation on LEGION-4 and
	// carries the issue where the tester opened the ask in AskIssue.
	conv := store.AgentConversation{Session: "ses_tester", Project: "legion", Issue: child, Role: claim.RoleTester}
	text := "Use B. Why did you test A?"
	payload, err := json.Marshal(map[string]any{
		"id": 34, "type": "ask.answered", "actor": map[string]any{"kind": "user", "id": "person@example.com"},
		"issue_key": report, "project": "LEGION",
		"payload": map[string]any{"id": "a-9", "issue_key": report, "kind": record.AskQuestion, "state": "answered",
			"answer": map[string]any{"user": "person@example.com", "selected": []string{"B"}, "text": text}},
	})
	if err != nil {
		t.Fatal(err)
	}
	handoff := intake.Handoff{
		OriginalTopic: "notifications.agent.ses_tester", TargetSession: "ses_tester",
		RoleToken: string(mustClaimToken(t, child, claim.RoleTester)), Project: "legion",
		Envelope: intake.HandoffEnvelope{EventID: "evt-1", Source: "dispatch", SourceEventID: "1",
			Topic: "notifications.agent.ses_tester", DedupeKey: "dispatch-1", PayloadSummary: report,
			Payload: string(payload), TraceID: "t"},
	}
	verdict, err := answerloop.Classify(ctx, handoff, conv, askBy{session: "ses_tester"})
	if err != nil {
		t.Fatal(err)
	}
	if verdict.Decision == nil {
		t.Fatalf("the hand-off carries no decision: %+v", verdict)
	}
	decision := *verdict.Decision
	if decision.Conversation.Issue != child || decision.Ref != "dispatch://"+report+"/ask/a-9" || !decision.Answered ||
		decision.AskKind != record.AskQuestion || decision.AskIssue != report {
		t.Fatalf("decision = %+v; want the tester's conversation on %s with the ask on %s", decision, child, report)
	}

	// The parked-decision relay reads the same answer, keyed on the issue the ask lives on.
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Clock: func() time.Time { return now }}, quietLogger(), workflowtest.Core)
	if result, err := intake.ApplyFact(ctx, pool, "dispatch", "dispatch-34", intake.DispatchAskClosed{
		Key: report, Ask: "a-9", Kind: record.AskQuestion, State: "answered",
		Actor: dispatch.Actor{Kind: "user", ID: "person@example.com"}, Mark: record.EventMark{Seq: 7, At: now},
	}, engine); err != nil || result.Refusal != nil {
		t.Fatalf("apply the person's answer = %#v, %v", result, err)
	}
	t.Logf("the relay queued %d parked-decision notices", len(parkedDecisions(t, pool)))

	replayRoutedDecision(t, ctx, decisionBoot(pool, records, sup, publisher, now), decision, 1, false)
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 {
		t.Fatalf("notices delivered = %+v; want exactly one: a person's answer to a stopped agent's ask reaches someone", delivered)
	}
	want := "agent-decision on " + child
	if control {
		want = "parked-decision on " + child
	}
	if got := delivered[0]; got.topic != controllerRoleTopic || got.message != want {
		t.Fatalf("notice delivered as %q to %q; want %q on %q", got.message, got.topic, want, controllerRoleTopic)
	}
}
