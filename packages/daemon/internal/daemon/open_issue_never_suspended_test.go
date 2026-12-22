package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// An open issue's claims are stopped by nothing but the exceptions
// TestOpenIssueSuspensionInvariantKeepsTheExceptions enumerates, and an issue whose pod is still
// working takes none of them. This drives the durable workflow and outbox through phase changes,
// an awaiting-person hand-back and answer, a child's re-entry and a merged child's next change,
// boot/tick reconciliation, and a pass of the idle tick with release on: no suspend, no
// issue-suspend, no backlog stop and no idle release may appear at any layer. The release and the
// Dispatch backlog stop are the two exceptions that act on an issue still in the workflow, so they
// are the ones this case has to keep out, and each is told from every other stop by its own kind
// and op: an `issue_release` row and `supervise` rows whose op is `release`, and a `backlog_stop`
// row, against the `issue_suspend` row and the `suspend` op of a stop that ends a claim's phase.
func TestAnOpenIssueThatIsWorkingHasNoClaimStopped(t *testing.T) {
	t.Parallel()
	const (
		root     = "LEGION-800"
		forward  = "LEGION-801"
		backward = "LEGION-802"
		running  = "LEGION-803"
		checking = "LEGION-804"
	)
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()

	rootIssue := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root,
		Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true}
	parent := root
	issues := []record.Issue{
		rootIssue,
		{Key: forward, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root, Parent: &parent,
			Title: "forward", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "B"},
		{Key: backward, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root, Parent: &parent,
			Title: "backward", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "C"},
		{Key: running, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root, Parent: &parent,
			Title: "running", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "D"},
		{Key: checking, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root, Parent: &parent,
			Title: "checking", Phase: phase.Done, Generation: 1, Status: "done", Rank: "E"},
	}
	for _, issue := range issues {
		putOutboxIssue(t, pool, records, issue)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		for _, row := range []record.PhaseRow{
			{Issue: forward, Role: claim.RolePlanner, Claim: mustClaimToken(t, forward, claim.RolePlanner)},
			{Issue: backward, Role: claim.RoleImplementer, Claim: "backward-implementer"},
		} {
			if err := records.PutPhase(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed open tree: %v", err)
	}

	trees := outboxTreeStore(t, pool, root)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	runner := &outbox{
		dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: trees,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		githubAPI: newBranchGitHub(t, nil, branchExists).url,
		dispatch:  &outboxDispatch{issue: dispatch.Issue{Key: root, Status: "in_progress", Labels: []string{"legion"}}},
		notices:   &outboxPublisher{}, handlers: []intake.Handler{engine, admission}, log: quietLogger(), now: time.Now,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + root}, nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}

	claims := make(map[claim.Token]struct{})
	launch := func(issue string, role claim.Role) claim.Token {
		t.Helper()
		// The root's roles keep the session named for their role, which the ask below names as its
		// author; a child's claim of the same role registers a session of its own, since the
		// daemon holds each session id to the first claim that recorded it.
		session := "ses-" + string(role)
		if issue != root {
			session = "ses-" + issue + "-" + string(role)
		}
		token := mustClaimToken(t, issue, role)
		launchedClaimAs(t, sup, root, issue, role, session, token)
		claims[token] = struct{}{}
		return token
	}
	architect := launch(root, claim.RoleArchitect)
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		launch(root, role)
	}
	tester := launch(running, claim.RoleTester)
	implementer := launch(checking, claim.RoleImplementer)
	for _, token := range []claim.Token{architect, tester, implementer} {
		machine, ok := sup.Machine(token)
		if !ok {
			t.Fatalf("no machine for %s", token)
		}
		if _, err := trees.PutClaim(ctx, machine.Claim()); err != nil {
			t.Fatalf("persist %s: %v", token, err)
		}
	}

	working := func(token claim.Token, id string, p phase.Phase) {
		t.Helper()
		machine, _ := sup.Machine(token)
		if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, ID: id, Task: "Continue.", Phase: p, Generation: 1}); err != nil {
			t.Fatalf("deliver %s: %v", token, err)
		}
		machine.Wait()
		pending := machine.Claim().Pending
		if pending == nil {
			t.Fatalf("%s has no pending task", token)
		}
		if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token, DeliveryID: pending.ID}); err != nil {
			t.Fatalf("start %s turn: %v", token, err)
		}
	}

	apply := func(id string, fact intake.Fact) {
		t.Helper()
		if result, err := intake.ApplyFact(ctx, pool, "test", id, fact, engine, admission); err != nil || result.Refusal != nil {
			t.Fatalf("apply %s = %#v, %v", id, result, err)
		}
		settleOwedPasses(t, pool, engine, admission)
	}
	completes := func(id string, fact intake.HandoffComplete) {
		t.Helper()
		if result, err := complete(t, ctx, pool, id, fact, engine, admission); err != nil || result.Refusal != nil {
			t.Fatalf("complete %s = %#v, %v", id, result, err)
		}
		settleOwedPasses(t, pool, engine, admission)
	}
	assertOpen := func(stage string) {
		t.Helper()
		if got := len(rt.CallsOf("Stop")); got != 0 {
			t.Fatalf("%s: runtime suspend calls = %d, want 0", stage, got)
		}
		for token := range claims {
			machine, _ := sup.Machine(token)
			got := machine.Claim()
			if got.State == supervise.StateQueued {
				t.Fatalf("%s: %s = %+v, want live, its session never ended by a daemon rule", stage, token, got)
			}
		}
		var stopping int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = any($1)
			and (kind in ('issue_suspend', 'backlog_stop') or (kind = 'supervise' and payload->>'op' = 'end_session'))`,
			[]string{root, forward, backward, running, checking}).Scan(&stopping); err != nil {
			t.Fatalf("%s: count stopping rows: %v", stage, err)
		}
		if stopping != 0 {
			t.Fatalf("%s: stopping rows = %d, want none for open issues that are working", stage, stopping)
		}
		var marked int
		if err := pool.QueryRow(ctx, `select count(*) from issue_releases where issue = any($1)`,
			[]string{root, forward, backward, running, checking}).Scan(&marked); err != nil {
			t.Fatalf("%s: count release marks: %v", stage, err)
		}
		if marked != 0 {
			t.Fatalf("%s: release marks = %d, want none: no pod of this tree is idle", stage, marked)
		}
	}

	apply("ask", intake.DispatchAskOpened{Key: root, Ask: "ask-person", Kind: record.AskQuestion, AuthorSession: "ses-architect", Mark: record.EventMark{Seq: 10}})
	apply("hand-back", intake.DispatchAskReply{Key: root, Ask: "ask-person", WaitingOn: "human", Actor: dispatch.Actor{Kind: "session", ID: "ses-architect"}, Mark: record.EventMark{Seq: 11}})
	apply("awaiting-tick", intake.ControllerTick{})
	var rootAfterWait *record.Issue
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rootAfterWait, err = records.Issue(ctx, tx, root)
		return err
	}); err != nil || rootAfterWait == nil || !rootAfterWait.AwaitingPerson() {
		t.Fatalf("root after hand-back = %#v, %v; want awaiting_person", rootAfterWait, err)
	}
	assertOpen("awaiting person")
	apply("answer", intake.DispatchAskClosed{Key: root, Ask: "ask-person", Kind: record.AskQuestion, State: "answered", Actor: dispatch.Actor{Kind: "user", ID: "person"}, Mark: record.EventMark{Seq: 12}})
	apply("answer-tick", intake.ControllerTick{})
	assertOpen("answer and re-admission")
	forwardIssue := issues[1]
	forwardIssue.Phase, forwardIssue.Status = phase.Planning, "in_progress"
	putOutboxIssue(t, pool, records, forwardIssue)
	backwardIssue := issues[2]
	backwardIssue.Phase, backwardIssue.Status = phase.Retro, "retro"
	putOutboxIssue(t, pool, records, backwardIssue)
	runningIssue := issues[3]
	runningIssue.Phase, runningIssue.Status = phase.Testing, "testing"
	putOutboxIssue(t, pool, records, runningIssue)
	working(tester, "running-task", phase.Testing)
	working(implementer, "check-task", "")
	// The check names the run it opened in, as every check workflow's openCheck opens does
	// (Generation and OpenedGeneration): a check of no generation is one an older binary opened,
	// which no close of an earlier run's checks takes (workflow's ofRunBefore).
	check := openCheck(issues[4], "merged")
	check.Generation, check.OpenedGeneration = issues[4].Generation, issues[4].Generation
	putProductionCheck(t, pool, records, check)
	// The check is of the child's merge, which the record keeps whole (its final head and base): the
	// todo on the merged child starts its next change at once, which closes the open check not_run
	// and stops no claim (D6 and D17 of the done-by-checks plan).
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.PutMergeSnapshot(ctx, tx, checking, record.Merge{Number: check.Number, Head: "head-42", SHA: check.MergeSHA,
			Base: "main", Repo: check.Repo, MergedAt: time.Now().Add(-time.Hour)})
		return err
	}); err != nil {
		t.Fatalf("record the merge of %s: %v", checking, err)
	}

	completes("forward", intake.HandoffComplete{Issue: forward, Role: claim.RolePlanner, Claim: mustClaimToken(t, forward, claim.RolePlanner), Generation: 1, Summary: "planned", HandoffRecord: "forward-plan", HandoffVersion: 1})
	apply("backward", intake.BackwardMove{Issue: backward, Requester: claim.RoleImplementer, To: phase.Implementing, Reason: "rework"})
	assertOpen("ordinary forward and backward transitions")

	apply("running-reentry", intake.DispatchIssue{Key: running, ResolvedRepo: "acme/widgets", Seq: 20, Type: "issue.updated", Status: "todo", Title: "running", Parent: root, Rank: "D"})
	apply("check-reentry", intake.DispatchIssue{Key: checking, ResolvedRepo: "acme/widgets", Seq: 21, Type: "issue.updated", Status: "todo", Title: "checking", Parent: root, Rank: "E"})
	// The todo on the merged child is a request that starts its next change, which closes the check
	// not_run (D6); a re-entry, which keeps the check open through the new run, takes a child whose
	// work never merged.
	if got := readProductionCheck(t, pool, records, checking); got.Open() || got.Outcome != record.CheckNotRun {
		t.Fatalf("production check after the merged child's request = %+v, want closed not_run", got)
	}
	assertOpen("child re-entry")

	apply("boot", intake.DaemonBooted{Boot: 1})
	apply("reconcile-tick", intake.ControllerTick{})
	for range 32 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("drain outbox: %v", err)
		}
	}
	assertOpen("boot, tick, and outbox drain")

	// The pod pass acts only on a pod no claim owns or on the pod of a child that left the
	// workflow, so a pass of it has to leave this tree as it found it: every claim here is live,
	// and every issue is in the workflow. Every claim has reported what it is doing since its last
	// turn, so what keeps these pods is the rule itself, not an input it could not read.
	if _, err := pool.Exec(ctx, `update claims set plugin_contract = $1, activity_at = now(),
		activity_background = false, activity_kinds = '', activity_next_reminder_at = null`, api.DaemonAPIVersion()); err != nil {
		t.Fatalf("report what the pods are doing: %v", err)
	}
	pass := &workflowRuntime{pool: pool, projectID: "legion", dispatchProject: "LEGION", log: quietLogger(), idleStore: trees,
		idleRuntime: &releaseRuntime{Runtime: fake.NewRuntime()}}
	pass.releaseUnownedPods(ctx)
	pass.closeLeftPods(ctx)
	assertOpen("a pass of the pod pass over working pods")
}

// TestOpenIssueSuspensionInvariantKeepsTheExceptions enumerates every stop an open issue's claims
// may take: the tree move that carries a child, the done and icebox that take an issue out of the
// workflow, and the Dispatch backlog that stops the issue's work while it stays in the workflow.
// The backlog stop writes one `backlog_stop` row of the issue's tree and generation and no other
// stop: its issue keeps its phase, and an explicit todo restores the same run. Each is told from
// the others by the kind and op it writes.
// TestAnOpenIssueThatIsWorkingHasNoClaimStopped shows that an open issue whose pod is working takes
// none of these.
func TestOpenIssueSuspensionInvariantKeepsTheExceptions(t *testing.T) {
	t.Parallel()

	t.Run("tree move", func(t *testing.T) {
		carriedChildStops(t, "LEGION-811", "LEGION-812", false, func(apply func(string, intake.Fact)) {
			apply("carry", intake.DispatchIssue{Key: "LEGION-812", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "child", Parent: "LEGION-811", Rank: "B", HandedOver: true})
		}, false)
	})

	// moved seeds a root implementing with a child implementing under it, the root holding the
	// tree's slot, and applies a person's move of the child to status through the workflow. It
	// answers the pool and the child.
	moved := func(t *testing.T, status string) (*store.Pool, record.Issue) {
		t.Helper()
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		root := record.Issue{Key: "LEGION-820", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-820", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true}
		parent := root.Key
		child := record.Issue{Key: "LEGION-821", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B"}
		putOutboxIssue(t, pool, records, root)
		putOutboxIssue(t, pool, records, child)
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now()})
		}); err != nil {
			t.Fatal(err)
		}
		engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
		if _, err := intake.ApplyFact(ctx, pool, "test", "move-"+status, intake.DispatchIssue{Key: child.Key, ResolvedRepo: child.Repo, Seq: 2, Type: "issue.updated", Status: status, Title: child.Title, Parent: root.Key, Rank: child.Rank}, engine); err != nil {
			t.Fatalf("move %s to %s: %v", child.Key, status, err)
		}
		return pool, child
	}

	for _, status := range []string{"done", "icebox"} {
		t.Run("leave "+status, func(t *testing.T) {
			pool, child := moved(t, status)
			var rows int
			op := "end_session"
			if status == "done" {
				op = "issue_close"
			}
			if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = $2`, child.Key, op).Scan(&rows); err != nil || rows == 0 {
				t.Fatalf("leave %s rows = %d, %v; want %s", status, rows, err, op)
			}
		})
	}

	t.Run("backlog stop", func(t *testing.T) {
		pool, child := moved(t, "backlog")
		ctx := context.Background()
		rows, err := pool.Query(ctx, `select payload->>'tree', (payload->>'generation')::bigint from outbox where issue = $1 and kind = 'backlog_stop'`, child.Key)
		if err != nil {
			t.Fatal(err)
		}
		type stop struct {
			tree       string
			generation int64
		}
		stops, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (stop, error) {
			var s stop
			return s, row.Scan(&s.tree, &s.generation)
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(stops) != 1 || stops[0].tree != "LEGION-820" || stops[0].generation != int64(child.Generation) {
			t.Fatalf("backlog_stop rows of %s = %+v, want one of tree LEGION-820 at generation %d", child.Key, stops, child.Generation)
		}
		var others int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and (kind in ('issue_suspend', 'issue_release')
			or (kind = 'supervise' and payload->>'op' in ('end_session', 'suspend', 'release', 'issue_close')))`, child.Key).Scan(&others); err != nil {
			t.Fatal(err)
		}
		if others != 0 {
			t.Fatalf("the backlog of %s queued %d other stopping rows, want none: the backlog stop is its one stop", child.Key, others)
		}
		var status, dispatchStatus, at string
		var parked bool
		if err := pool.QueryRow(ctx, `select status, dispatch_status, phase, backlog_at is not null from issues where key = $1`, child.Key).
			Scan(&status, &dispatchStatus, &at, &parked); err != nil {
			t.Fatal(err)
		}
		if record.OutOfWorkflow(status) || dispatchStatus != "backlog" || at != string(phase.Implementing) || !parked {
			t.Fatalf("%s after its backlog = status %q, Dispatch status %q, phase %s, backlog_at set %t; want it in the workflow at implementing, parked in Dispatch backlog",
				child.Key, status, dispatchStatus, at, parked)
		}
	})
}
