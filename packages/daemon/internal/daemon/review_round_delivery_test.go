package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/reviewround"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func TestTheLastSentenceOfEachTaskTheReviewerIsSentIsTheDaemons(t *testing.T) {
	t.Parallel()
	const (
		unreviewed = "5ab0c1d2e3f405162738495a6b7c8d9e0f1a2b3c"
		reviewed   = "16973163c4b8a90d2e5f1736a8b0c4d9e2f51637"
		before     = "Continue Workflow. Issue: LEGION-208. Phase: reviewing. Pull request: acme/widgets#118."
	)
	for _, tc := range []struct {
		name        string
		payload     string
		body        string
		roundCommit string
	}{
		{
			name:    "a task an earlier release queued, its reason ending in that release's two sentences",
			body:    before + " Reason: Retry as requested. " + reviewround.CommitLabel + ": " + unreviewed + ". Review entry: 2.",
			payload: `{"op":"start","tree":"LEGION-208","role":"reviewer","task":%q,"generation":1,"phase":"reviewing","entry":2,"needsSlot":true}`,
		},
		{
			name:        "a task of this release naming its round",
			body:        before,
			roundCommit: reviewed,
			payload:     `{"op":"start","tree":"LEGION-208","role":"reviewer","task":%q,"generation":1,"phase":"reviewing","entry":2,"needsSlot":true,"roundNamed":true}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			named := tc.roundCommit != ""
			lastReviewed := tc.roundCommit
			if !named {
				lastReviewed = "none"
			}
			sentence := " " + reviewround.CommitLabel + ": " + lastReviewed + "."
			task := tc.body
			if named {
				task += sentence
			}
			prompt, stored := sentToTheReviewer(t, strings.Replace(tc.payload, "%q", jsonString(t, task), 1))
			rest, hasBody := strings.CutPrefix(prompt, tc.body)
			ending := reviewround.Contract("", false) + sentence
			guidance, hasEnding := strings.CutSuffix(rest, ending)
			if !hasBody || !hasEnding {
				t.Fatalf("the reviewer is sent %q, want the unchanged body %q followed by guidance and ending in %q", prompt, tc.body, ending)
			}
			headings := []string{"Task decisions.", "Working copy.", "Handoff.", "Wait.", "First commit.", "CI retry.", "Verify neutral cleanup."}
			text, separated := strings.CutPrefix(guidance, "\n\n")
			sections := strings.Split(text, "\n\n")
			if !separated || len(sections) != len(headings) || strings.Contains(guidance, reviewround.CommitLabel+": ") ||
				!strings.HasSuffix(guidance, "decides which results still apply.") {
				t.Fatalf("between the task and the review contract, got %q, want only the review phase guidance", guidance)
			}
			for i, heading := range headings {
				body, found := strings.CutPrefix(sections[i], "**"+heading+"** ")
				if !found || strings.TrimSpace(body) == "" {
					t.Fatalf("guidance section %d is %q, want instructions under %q", i+1, sections[i], heading)
				}
			}
			if stored.Task != task || stored.RoundNamed != named {
				t.Fatalf("the claim holds the reviewer's delivery %q with the fact %v, want %q as queued with the fact %v",
					stored.Task, stored.RoundNamed, task, named)
			}
		})
	}
}

func jsonString(t *testing.T, s string) string {
	t.Helper()
	encoded, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("encode %q: %v", s, err)
	}
	return string(encoded)
}

func sentToTheReviewer(t *testing.T, payload string) (string, supervise.Delivery) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Reviewing, Generation: 1, Status: "needs_review"}
	putOutboxIssue(t, pool, records, issue)
	holdSlot(t, pool, issue.Key)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.Enqueue(ctx, tx, record.OutboxRow{Kind: record.OutboxKindSupervise, Issue: issue.Key, Payload: []byte(payload), NextAt: time.Now()})
	}); err != nil {
		t.Fatalf("queue the reviewer's start: %v", err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", issue.Key, claim.RoleReviewer)
	if err != nil {
		t.Fatalf("reviewer claim token: %v", err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	clock := time.Now().Add(time.Minute)
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: issue.Key, Status: "needs_review"}}, notices: &outboxPublisher{},
		handlers: []intake.Handler{engine}, now: func() time.Time { return clock }, log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the reviewer's start: %v", err)
	}
	machine, found := sup.Machine(token)
	if !found {
		t.Fatal("the start created no reviewer claim")
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-reviewer", SessionFile: "/tmp/reviewer.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-reviewer"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Eventually(t, "the reviewer's task to be sent", func() bool { return len(conn.Prompts()) > 0 })
	prompts := conn.Prompts()
	if len(prompts) != 1 {
		t.Fatalf("the reviewer's agent was sent %d prompts, want the one task", len(prompts))
	}
	pending := machine.Claim().Pending
	if pending == nil {
		t.Fatalf("the reviewer's claim holds no delivery once its task was sent")
	}
	return prompts[0].Message, *pending
}
