package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The owning architect's done on a child whose own pull request merged is set back: the child
// waits in verifying, where its checks or a person close it, and Dispatch ends at the child's
// testing once the set-back the daemon queued has run, also where an event that moves no status
// lands on the issue between the write's read and its request, as a comment or the upload of the
// child's close-wait.md can: the write reads the issue again and lands. Dispatch must not be left
// at the done while the record holds the child in verifying, since the status repair passes over an
// issue Dispatch shows out of the workflow.
//
// The child reaches verifying through its own merge, as a merged child does, so the set-back is the
// daemon's re-assert (record.ReassertStatusWrite) over a done Dispatch took after Dispatch showed
// testing. The fault it catches is a set-back no write of which survives a refused request: the
// re-assert dropped when its retry finds Dispatch at a status out of the workflow, which leaves
// Dispatch at the done.
func TestTheSetBackOfAMergedChildsDoneLandsOnScratchDispatchAfterAnEventOvertakesItsRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	baseURL, token := startScratchDispatch(t)
	child := createScratchDispatchIssue(t, baseURL, dispatch.LegionLabel)
	setDispatchStatus(t, baseURL, child, "in_progress")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const root, repo, number = "LEGION-9000", "acme/widgets", 43
	head := pathHead(child)
	seedMergingChildRecord(t, pool, records, root, child, repo, number, head)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		ProductionCheckRole: claim.RoleTester}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())
	applyFact(t, pool, "github", "merged-43", intake.PullRequestMerged{Repo: repo, Number: number,
		MergeSHA: "5555555555555555555555555555555555555555", HeadSHA: head, Base: "main", MergedAt: time.Now().UTC()}, engine, admission)
	if got := recordOf(t, pool, records, child); got.Phase != phase.Verifying {
		t.Fatalf("%s stands in %s after its merge, want verifying", child, got.Phase)
	}

	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, handlers: []intake.Handler{engine, admission},
		now: time.Now, log: quietLogger()}
	// The child's status rows and close-wait.md uploads run as the outbox's lanes run them: oldest
	// first among those due (record's outboxInOrder holds a status row behind an older unfinished
	// one and behind an older unfinished upload), each finished before the next is read; a row that
	// answers an error is due again, as its backoff makes it. It answers how many status rows ran.
	runBoardRows := func(client dispatch.Client) int {
		t.Helper()
		runner.dispatch = client
		ran := 0
		for range 8 {
			var due []record.OutboxRow
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				due, err = records.DueRows(ctx, tx, "LEGION", child,
					[]record.OutboxKind{record.OutboxKindDispatchStatus, record.OutboxKindCloseWaitPublish}, time.Now())
				return err
			}); err != nil {
				t.Fatalf("read the due rows of %s: %v", child, err)
			}
			if len(due) == 0 {
				break
			}
			row := due[0]
			if row.Kind == record.OutboxKindDispatchStatus {
				ran++
			}
			t.Logf("%s row %d: %s", row.Kind, row.ID, row.Payload)
			row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
			if err := runner.execute(ctx, row); err != nil {
				t.Logf("%s row %d answered %v", row.Kind, row.ID, err)
				if _, err := pool.Exec(ctx, "update outbox set lease_token = null, lease_until = null where id = $1", row.ID); err != nil {
					t.Fatalf("release row %d: %v", row.ID, err)
				}
				continue
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
			}); err != nil {
				t.Fatalf("finish row %d: %v", row.ID, err)
			}
		}
		return ran
	}
	// The merge's own move into verifying writes testing to Dispatch first.
	if ran := runBoardRows(dispatch.New(baseURL, dispatch.BearerTransport(token, nil))); ran == 0 {
		t.Fatalf("the merge into verifying queued no status write of %s", child)
	}
	if got := dispatchStatusOf(t, baseURL, token, child); got != "testing" {
		t.Fatalf("premise: Dispatch shows %s at %q after the merge's writes ran, want testing", child, got)
	}

	// The owning architect writes done on the child in Dispatch, and the daemon applies its event.
	setDispatchStatus(t, baseURL, child, "done")
	shown, err := dispatch.New(baseURL, dispatch.BearerTransport(token, nil)).IssueRow(ctx, child)
	if err != nil {
		t.Fatalf("read %s: %v", child, err)
	}
	applyFact(t, pool, "dispatch", "done", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: shown.LastSeq,
		Type: "issue.updated", Status: "done", Title: child, Parent: root, Rank: "V", ActorSession: "session-architect", HandedOver: true,
		StatusChanged: true}, engine, admission)
	if got := recordOf(t, pool, records, child); got.Phase != phase.Verifying {
		t.Fatalf("after the architect's done %s stands in %s, want verifying", child, got.Phase)
	}
	if got, want := reassertRows(t, pool, child), record.ReassertStatusWrite("testing", record.DoneStatus, shown.LastSeq); len(got) != 1 || got[0] != want {
		t.Fatalf("the re-asserts of %s after the architect's done = %+v, want the one set-back %+v", child, got, want)
	}

	// A comment lands on the child while the first row of the set-back is between its read and its
	// request.
	client := &interleaving{Client: dispatch.New(baseURL, dispatch.BearerTransport(token, nil)), act: func() {
		dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+child+"/messages", map[string]any{"body": "close-wait.md, version 2"}, nil)
	}}
	if ran := runBoardRows(client); ran == 0 {
		t.Fatalf("the architect's done queued no status write of %s", child)
	}
	if !client.done {
		t.Fatal("the comment was never made, so nothing overtook the row's read")
	}
	if got := dispatchStatusOf(t, baseURL, token, child); got != "testing" {
		t.Fatalf("Dispatch shows %s at %q after the daemon's status writes ran, want testing: the record holds it in verifying", child, got)
	}
}

// seedMergingChildRecord records root as a tree in implementing, holding its slot and its spec gate
// approved and open, and child under it in merging with its pull request number open, clean and
// checked at head on its own issue branch, as the news path rig records a member
// (newsPathRig.member). The root's architect claim is session-architect's, so that session's done
// on the child is its owning architect's.
func seedMergingChildRecord(t *testing.T, pool *store.Pool, records record.Store, root, child, repo string, number int, head string) {
	t.Helper()
	ctx := context.Background()
	parent := root
	for _, issue := range []record.Issue{
		{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: root, Project: "LEGION", Title: root, Phase: phase.Implementing,
			Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1},
		{Key: child, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: root, Project: "LEGION", Title: child, Parent: &parent,
			Phase: phase.Merging, HandedOver: true, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1},
	} {
		putOutboxIssue(t, pool, records, issue)
	}
	holdSlot(t, pool, root, child)
	outboxTreeStore(t, pool, root)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: root, Step: record.DesignStepSpec, ArtifactID: "artifact-" + root,
			LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true}); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: child, Repo: repo, Number: number,
			Branch: claim.IssueBranch(child), Base: "main", HeadSHA: head, CheckedHead: head, Failing: []string{}, MergeState: record.MergeStateClean}); err != nil {
			return err
		}
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			return err
		}
		architect, err := claim.NewToken(project, root, claim.RoleArchitect)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'LEGION', $2, $2, 'architect', 1, 'session-architect', '', 'working', 0, 0, 0, 0)`, string(architect), root)
		return err
	}); err != nil {
		t.Fatalf("seed the merging child: %v", err)
	}
}
