package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	ccdRoot    = "LEGION-208"
	ccdChild   = "LEGION-209"
	ccdSibling = "LEGION-210"
	ccdClosed  = "LEGION-211"
	ccdOpen    = "LEGION-212"
)

type ccdRig struct {
	pool    *store.Pool
	rt      *fake.Runtime
	sup     *supervisor
	runner  *outbox
	engine  *workflow.Engine
	tokens  map[string]claim.Token
	machine map[string]*supervise.Machine
	pod     *issueSandboxAPI
	podName string
	podUID  string
}

func newCCDRig(t *testing.T) *ccdRig {
	t.Helper()
	return newCCDRigWithChild(t, false)
}

func newCCDRigWithChild(t *testing.T, merging bool) *ccdRig {
	t.Helper()
	ctx := context.Background()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	root, child, closed := ccdRoot, ccdChild, ccdClosed
	childPhase, childStatus, mirroredChildStatus := phase.Implementing, "in_progress", record.DoneStatus
	if merging {
		childPhase, childStatus, mirroredChildStatus = phase.Merging, "retro", "retro"
	}
	issue := func(key, status string, parent *string, at phase.Phase) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: ccdRoot,
			Project: "LEGION", Title: key, Parent: parent, Phase: at, Generation: 1, Status: status, DispatchStatus: status,
			Rank: key[len(key)-1:], LastDispatchSeq: 1}
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, seeded := range []record.Issue{
			issue(ccdRoot, "in_progress", nil, phase.Implementing),
			issue(ccdChild, childStatus, &root, childPhase),
			issue(ccdSibling, "in_progress", &root, phase.Implementing),
			issue(ccdClosed, record.DoneStatus, &child, phase.Done),
			issue(ccdOpen, "in_progress", &closed, phase.Implementing),
		} {
			if _, err := seedIssueAt(ctx, tx, records, seeded, seeded.Phase); err != nil {
				return err
			}
			parent := ""
			if seeded.Parent != nil {
				parent = *seeded.Parent
			}
			status := seeded.Status
			if seeded.Key == ccdChild {
				status = mirroredChildStatus
			}
			if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: seeded.Key, Project: "LEGION", Seq: 1,
				Status: record.Carry(status), Parent: record.Carry(parent), Blockers: record.Carry[[]string](nil)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the tree: %v", err)
	}
	trees := outboxTreeStore(t, pool, ccdRoot)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = trees
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		quietLogger(), workflowtest.Core)
	r := &ccdRig{pool: pool, rt: rt, sup: sup, engine: engine, tokens: map[string]claim.Token{}, machine: map[string]*supervise.Machine{}}
	r.runner = &outbox{dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: trees, tokens: outboxTokens{},
		project: "legion", stateDir: t.TempDir(), notices: &outboxPublisher{}, now: time.Now, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + ccdOpen}, nil
		}}}
	if merging {
		r.podName = sandbox.SandboxName(mustClaimToken(t, child, claim.RoleImplementer))
		object := issueSandbox(r.podName, "sandbox-209", root, child)
		object["spec"].(map[string]any)["podTemplate"] = map[string]any{"spec": map[string]any{
			"containers": []any{map[string]any{"name": runtime.IssuePodContainer, "image": "example/legion"}},
		}}
		r.pod = newIssueSandboxAPI(object)
		r.pod.reconcile()
		pod, found := r.pod.controllerSandboxPodOf(r.podName)
		if !found || pod.uid == "" {
			t.Fatalf("the Kubernetes fixture did not create %s's pod", child)
		}
		r.podUID = pod.uid
		r.pod.run(t)
		r.rt.ScriptIssuePod(child, r.podUID)
		sup.deps.Runtime = &sandboxTeardowns{releaseRuntime: &releaseRuntime{Runtime: rt, sandboxName: r.podName}, sandboxes: issueSandboxRuntime(t, r.pod, trees)}
		launchedClaimAs(t, sup, root, root, claim.RoleArchitect, "ses-managing-parent", mustClaimToken(t, root, claim.RoleArchitect))
		r.runner.acts = outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		}}
	}
	for key, role := range map[string]claim.Role{ccdChild: claim.RoleImplementer, ccdSibling: claim.RoleImplementer,
		ccdClosed: claim.RoleTester, ccdOpen: claim.RoleImplementer} {
		r.tokens[key] = mustClaimToken(t, key, role)
		if merging && key == child {
			r.scriptChildProcess(r.tokens[key])
		}
		r.machine[key] = launchedClaimAs(t, sup, ccdRoot, key, role, "ses-"+key, r.tokens[key])
	}
	return r
}

func (r *ccdRig) cancel(t *testing.T) {
	t.Helper()
	applyFact(t, r.pool, "dispatch", "cancelled-close", intake.DispatchIssue{Key: ccdChild, Seq: 2, Type: "issue.closed",
		Status: record.DoneStatus, Title: ccdChild, Parent: ccdRoot, Rank: "9", CancelledCloseSeq: 2, StatusChanged: true}, r.engine)
}

func (r *ccdRig) notice(t *testing.T) {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{
		"id": 700, "issue_key": ccdOpen, "seq": 2, "type": "issue.stopped", "notify": true,
		"created_at": "2026-12-28T12:00:00Z", "actor": map[string]any{"kind": "user", "id": "smoke"},
		"payload": map[string]any{"by": ccdChild, "by_seq": 2, "cause": "cancelled"},
	})
	if err != nil {
		t.Fatal(err)
	}
	fact, _, err := intake.DecodeDispatchEvent("LEGION", ccdOpen, encoded)
	if err != nil {
		t.Fatalf("decode the stop notice of %s: %v", ccdOpen, err)
	}
	applyFact(t, r.pool, "dispatch", "stop-"+ccdOpen, fact, r.engine)
}

func (r *ccdRig) run(t *testing.T) {
	t.Helper()
	keys := []string{ccdChild, ccdSibling, ccdClosed, ccdOpen}
	for _, key := range keys {
		r.runner.drain(context.Background(), key, []record.OutboxKind{record.OutboxKindSupervise})
	}
	rows, err := r.pool.Query(context.Background(), `select issue || ' ' || (payload->>'op') || ' ' || (payload->>'role') || ': ' || last_error
		from outbox where kind = 'supervise' and issue = any($1) order by id`, keys)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("supervise rows left after the outbox ran: %q", left)
	}
}

func (r *ccdRig) cuts(key string) int {
	token, n := r.tokens[key], 0
	for _, call := range r.rt.CallsOf("Stop") {
		if call.Locator.Claim == token {
			n++
		}
	}
	for _, call := range r.rt.CallsOf("Release") {
		if call.Released.Claim == token {
			n++
		}
	}
	return n
}

// TestACancelledChildsCutLeavesAClosedMembersLiveClaimRunning runs the rows a cancelled close and
// the open member's own stop notice queue through the supervisor, in either order: the child's
// claim is cut, the closed member's live tester keeps running, the open member beneath is cut once,
// and the sibling is untouched.
func TestACancelledChildsCutLeavesAClosedMembersLiveClaimRunning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps func(*testing.T, *ccdRig)
	}{
		{name: "the cancellation, then the open member's notice", steps: func(t *testing.T, r *ccdRig) {
			r.cancel(t)
			r.run(t)
			r.notice(t)
			r.run(t)
		}},
		{name: "the cancellation and the notice before the outbox runs", steps: func(t *testing.T, r *ccdRig) {
			r.cancel(t)
			r.notice(t)
			r.run(t)
		}},
		{name: "the open member's notice, then the cancellation", steps: func(t *testing.T, r *ccdRig) {
			r.notice(t)
			r.run(t)
			r.cancel(t)
			r.run(t)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCCDRig(t)
			live := r.machine[ccdClosed].Claim().State
			if !supervise.SaidReady(live) {
				t.Fatalf("premise: the closed member's tester is %s, want it running", live)
			}
			tc.steps(t, r)

			if got := r.cuts(ccdChild); got != 1 {
				t.Errorf("control: the cancelled child's implementer was cut %d times, want once", got)
			}
			if got := r.cuts(ccdClosed); got != 0 || r.machine[ccdClosed].Claim().State != live {
				t.Errorf("the closed %s's live tester was cut %d times and is %s, want it running as %s",
					ccdClosed, got, r.machine[ccdClosed].Claim().State, live)
			}
			if got := r.cuts(ccdOpen); got != 1 {
				t.Errorf("the open %s beneath the closed member was cut %d times, want once", ccdOpen, got)
			}
			if got := r.cuts(ccdSibling); got != 0 {
				t.Errorf("the sibling %s was cut %d times, want none", ccdSibling, got)
			}
			var stopped, receipts int
			if err := r.pool.QueryRow(context.Background(), `select
				(select count(*) from issues where key = any($1) and stopped_by <> ''),
				(select count(*) from issue_stops_seen where issue = any($1))`, []string{ccdChild, ccdClosed}).Scan(&stopped, &receipts); err != nil {
				t.Fatal(err)
			}
			if stopped != 0 || receipts != 0 {
				t.Errorf("the child and the closed member hold %d stop marks and %d stop receipts, want none", stopped, receipts)
			}
		})
	}
}

func TestAChildsBacklogStopsItsLocalImplementerWhileItStillRuns(t *testing.T) {
	t.Parallel()
	for _, actor := range []string{"person", "managing_parent"} {
		t.Run(actor, func(t *testing.T) {
			r := newCCDRig(t)
			before := r.machine[ccdChild].Claim()
			if before.Locator == nil || !supervise.SaidReady(before.State) || r.cuts(ccdChild) != 0 {
				t.Fatalf("the local implementer must run before Backlog: %+v", before)
			}
			applyChildBacklog(t, r, actor, 2, ownerStatusHandlers(t, r)...)
			r.run(t)
			after := r.machine[ccdChild].Claim()
			if cuts := r.cuts(ccdChild); cuts != 1 || after.Locator != nil || r.cuts(ccdSibling) != 0 {
				t.Fatalf("the active child's Backlog cut its local implementer %d times and retained locator %v; sibling cuts %d: want exactly one local stop and no sibling stop", cuts, after.Locator, r.cuts(ccdSibling))
			}
			child := storedIssueOf(t, t.Context(), r.pool, record.NewStore(), ccdChild)
			if child.DispatchStatus != "backlog" || child.LastDispatchSeq != 2 || child.Phase != phase.Done || child.Status != "backlog" {
				t.Fatalf("the active child's committed Backlog left phase %s, status %s, Dispatch status %s at %d", child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq)
			}
		})
	}
}

func TestAClosedChildsBacklogDoesNotRepeatTheCompletedLocalImplementerClose(t *testing.T) {
	t.Parallel()
	for _, actor := range []string{"person", "managing_parent"} {
		t.Run(actor, func(t *testing.T) {
			ctx := t.Context()
			r := newCCDRigWithChild(t, true)
			records := record.NewStore()
			cfg := testConfig(t)
			cfg.Project, cfg.AdmissionCap = "LEGION", 3
			engine, _, handlers := composeWorkflow(records, cfg, workflow.Config{Project: "LEGION", Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleTester, Linger: time.Hour}, workflowtest.Core, time.Now, quietLogger())
			r.runner.handlers = handlers
			checks := &workflowRuntime{pool: r.pool, records: records}
			r.sup.deps.LookHolds = checks.lookHolds

			implementer := r.machine[ccdChild].Claim()
			if implementer.Locator == nil || !supervise.SaidReady(implementer.State) || r.cuts(ccdChild) != 0 {
				t.Fatalf("the local implementer must run before Done: %+v", implementer)
			}
			r.assertChildPod(t, "before the merge")
			const number, head, merge = 42, "head-209", "merge-209"
			if err := store.TransactScoped(engine.OpenFact(ctx), r.pool, "take the local child's merge", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				child, err := records.Issue(ctx, tx, ccdChild)
				if err != nil || child == nil {
					return fmt.Errorf("read the child going into its merge: %+v, %v", child, err)
				}
				pr := record.PullRequest{Issue: child.Key, Repo: child.Repo, Number: number, Branch: claim.IssueBranch(child.Key),
					Base: child.DefaultBranch, HeadSHA: head, MergeSHA: merge, State: record.PullRequestMerged,
					MergedAsOwn: true, MergedAt: engine.Now(), Generation: int64(child.Generation), Failing: []string{}}
				if err := records.PutPullRequest(ctx, tx, pr); err != nil {
					return err
				}
				return engine.TakeMerge(ctx, tx, *child, "default", pr.Repo, pr.Number, true)
			}); err != nil {
				t.Fatalf("take the child's own merge: %v", err)
			}
			merged := storedIssueOf(t, ctx, r.pool, records, ccdChild)
			if merged.Phase != phase.Verifying || merged.Merge.Number != number || merged.Merge.SHA != merge || merged.Merge.Head != head {
				t.Fatalf("before Done the child is in %s with merge %+v, want Verifying with its own pull request #%d at %s merged as %s", merged.Phase, merged.Merge, number, head, merge)
			}
			beforeDone := r.childLifecycleRows(t)
			doneSeq := merged.LastDispatchSeq + 1
			applyFact(t, r.pool, "dispatch", "person-closes-the-child", intake.DispatchIssue{
				Key: ccdChild, Seq: doneSeq, Type: "issue.closed", Status: record.DoneStatus, Title: ccdChild,
				Parent: ccdRoot, Rank: "9", PersonActor: "smoke", StatusChanged: true, StatusMoveSeq: doneSeq,
				ResolvedRepo: merged.Repo, Ancestry: []string{ccdRoot},
			}, handlers...)
			closedIssue := storedIssueOf(t, ctx, r.pool, records, ccdChild)
			if closedIssue.Phase != phase.Done || closedIssue.Status != record.DoneStatus || closedIssue.DispatchStatus != record.DoneStatus ||
				closedIssue.LastDispatchSeq != doneSeq || closedIssue.Generation != merged.Generation || closedIssue.Merge.SHA != merge {
				t.Fatalf("the person's Done left phase %s, status %s/%s, sequence %d, generation %d, merge %+v", closedIssue.Phase,
					closedIssue.Status, closedIssue.DispatchStatus, closedIssue.LastDispatchSeq, closedIssue.Generation, closedIssue.Merge)
			}
			check := readProductionCheck(t, r.pool, records, ccdChild)
			if check.Issue != ccdChild || check.Repo != merged.Repo || check.Number != number || check.MergeSHA != merge || check.Role != claim.RoleTester ||
				check.Generation != merged.Generation || !check.Open() || !check.LookOpen || check.Looks != 1 || check.CurrentLookID() == "" {
				t.Fatalf("the child's merged work after Done has check %+v, want its own original tester look", check)
			}
			tester := mustClaimToken(t, ccdChild, claim.RoleTester)
			look := supervise.CheckLook{Look: check.Looks, OpenedAt: check.OpenedAt}
			rows := r.childLifecycleRows(t)
			var lookRow int64
			starts, closes := 0, 0
			for _, row := range rows {
				if row.Kind == record.OutboxKindIssueSuspend {
					t.Errorf("Done queued a pod suspension for %s (row %d)", row.Issue, row.ID)
					continue
				}
				var request record.SuperviseRequest
				if err := json.Unmarshal(row.Payload, &request); err != nil {
					t.Fatal(err)
				}
				if request.Role == claim.RoleTester {
					if request.Op != "start" || request.CheckLook != look.Look || !request.CheckOpenedAt.Equal(look.OpenedAt) || request.LookID != check.CurrentLookID() {
						t.Errorf("Done queued wrong work for its tester: row %d, operation %s, look %d at %s", row.ID, request.Op, request.CheckLook, request.CheckOpenedAt)
						continue
					}
					starts++
					lookRow = row.ID
				}
				if request.Op == "issue_close" && request.Role == claim.RoleImplementer {
					if slices.ContainsFunc(beforeDone, func(before ccdLifecycleRow) bool { return before.ID == row.ID }) {
						t.Fatalf("the child's implementer close row %d was already present before Done", row.ID)
					}
					closes++
				}
			}
			if starts != 1 || closes != 1 {
				t.Fatalf("Done left %d starts for its original tester look and %d implementer closes in the outbox, want one of each", starts, closes)
			}
			conn := fake.NewConn()
			r.sup.deps.Conns.(*fake.Conns).Register(tester, conn)
			r.scriptChildProcess(tester)
			r.drainChildLifecycle(t)
			closed := r.machine[ccdChild].Claim()
			if cuts := r.cuts(ccdChild); cuts != 1 || closed.State != supervise.StateQueued || closed.Locator != nil || closed.Session != implementer.Session {
				t.Fatalf("Done cut the original local implementer %d times and left %+v, want one close retaining session %s with no process", cuts, closed, implementer.Session)
			}
			if _, live, err := r.rt.FindTaskProcess(ctx, implementer.Token, implementer.Generation); err != nil || live {
				t.Fatalf("the original implementer process after Done is live=%t, err=%v", live, err)
			}
			r.assertChildPod(t, "Done")
			machine, found := r.sup.Machine(tester)
			if !found {
				t.Fatalf("Done did not start the child's own tester %s for its original look", tester)
			}
			const session = "ses-original-child-tester"
			readyClaimAs(t, r.sup, tester, claim.RoleTester, session)
			testwait.Returns(t, "the original tester's look delivery to settle", machine.Wait)
			live := machine.Claim()
			if live.Session != session || live.LastStartRow != lookRow || live.Pending == nil {
				t.Fatalf("the child's tester did not take original look row %d on session %s: %+v", lookRow, session, live)
			}
			r.assertChildTester(t, "Done", live, look, check.CurrentLookID())
			if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != live.Pending.ID {
				t.Fatalf("the original local tester received %d prompts, want the one from look row %d", len(prompts), lookRow)
			}

			backlogSeq := doneSeq + 1
			applyChildBacklog(t, r, actor, backlogSeq, handlers...)
			if rows := r.childLifecycleRows(t); len(rows) != 0 {
				for _, row := range rows {
					t.Errorf("Backlog queued new lifecycle work for %s (row %d, %s): %s", row.Issue, row.ID, row.Kind, row.Payload)
				}
			}
			r.drainChildLifecycle(t)
			child := storedIssueOf(t, ctx, r.pool, records, ccdChild)
			if child.DispatchStatus != "backlog" || child.LastDispatchSeq != backlogSeq || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != closedIssue.Generation {
				t.Errorf("Backlog did not record its committed status without reopening: phase %s, status %s, Dispatch status %s at %d, generation %d", child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, child.Generation)
			}
			if kept := readProductionCheck(t, r.pool, records, ccdChild); !reflect.DeepEqual(kept, check) {
				t.Errorf("Backlog changed the original persisted look: before %+v, after %+v", check, kept)
			}
			r.assertChildTester(t, "Backlog", live, look, check.CurrentLookID())
			r.assertChildPod(t, "Backlog")
			if after := r.machine[ccdChild].Claim(); after.State != closed.State || after.Locator != nil || after.Session != closed.Session || after.Generation != closed.Generation || r.cuts(ccdChild) != 1 || r.cuts(ccdSibling) != 0 {
				t.Errorf("Backlog changed the ended local claim or caused another stop: cuts %d, sibling cuts %d, before %+v, after %+v", r.cuts(ccdChild), r.cuts(ccdSibling), closed, after)
			}
		})
	}
}

func (r *ccdRig) scriptChildProcess(token claim.Token) {
	const generation = 1
	r.rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox,
		Incarnation: runtime.SandboxIncarnation(r.podUID, generation), Sandbox: &runtime.SandboxLocator{
			Namespace: sandboxNamespace, Name: r.podName, PodUID: r.podUID, Container: runtime.IssuePodContainer, Generation: generation}}})
}

func (r *ccdRig) childLifecycleRows(t *testing.T) []ccdLifecycleRow {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select id, issue, kind, payload from outbox
		where kind = 'issue_suspend' or (issue = $1 and kind = 'supervise') order by id`, ccdChild)
	if err != nil {
		t.Fatal(err)
	}
	effects, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ccdLifecycleRow])
	if err != nil {
		t.Fatal(err)
	}
	return effects
}

type ccdLifecycleRow struct {
	ID      int64
	Issue   string
	Kind    record.OutboxKind
	Payload json.RawMessage
}

func (r *ccdRig) drainChildLifecycle(t *testing.T) {
	t.Helper()
	r.run(t)
	for _, issue := range []string{ccdRoot, ccdChild, ccdSibling, ccdClosed, ccdOpen} {
		r.runner.drain(t.Context(), issue, []record.OutboxKind{record.OutboxKindIssueSuspend})
	}
	if left := r.childLifecycleRows(t); len(left) != 0 {
		t.Errorf("the outbox did not settle the child's lifecycle work: %+v", left)
	}
}

func (r *ccdRig) assertChildPod(t *testing.T, after string) {
	t.Helper()
	pod, found := r.pod.controllerSandboxPodOf(r.podName)
	if mode := r.pod.mode(r.podName); !found || pod.uid != r.podUID || string(pod.pod.Status.Phase) != "Running" || mode != "Running" {
		t.Errorf("%s did not keep the original child's pod running: present=%t, UID=%s working mode=%s, want UID %s in Running", after, found, pod.uid, mode, r.podUID)
	}
}

func (r *ccdRig) assertChildTester(t *testing.T, after string, original supervise.Claim, look supervise.CheckLook, lookID string) {
	t.Helper()
	token := original.Token
	machine, found := r.sup.Machine(token)
	if !found || original.Locator == nil {
		t.Fatalf("%s did not keep the original tester process: claim %s present=%t, original locator=%+v", after, token, found, original.Locator)
	}
	loc, live, err := r.rt.FindTaskProcess(t.Context(), token, original.Generation)
	if !live || err != nil || !reflect.DeepEqual(&loc, original.Locator) || loc.Sandbox == nil || loc.Sandbox.PodUID != r.podUID || len(launchesOf(r.rt, token)) != 1 {
		t.Errorf("%s did not keep the original tester process: live=%t, locator=%+v, error=%v", after, live, loc, err)
	}
	assertClaim := func(where string, held supervise.Claim) {
		t.Helper()
		if held.Token != token || held.Issue != ccdChild || held.Role != claim.RoleTester || !supervise.SaidReady(held.State) || held.Generation != original.Generation ||
			held.Session != original.Session || held.SessionFile != original.SessionFile || !reflect.DeepEqual(held.Locator, original.Locator) ||
			held.LastStartRow != original.LastStartRow || held.Pending == nil || held.Pending.ID != original.Pending.ID || held.Pending.LookID != lookID ||
			held.Pending.CheckLook.Look != look.Look || !held.Pending.CheckLook.OpenedAt.Equal(look.OpenedAt) {
			t.Errorf("%s did not keep the original tester session and look in the %s claim: %+v", after, where, held)
		}
	}
	assertClaim("supervised", machine.Claim())
	stored, found, err := r.sup.deps.Store.ReadClaim(t.Context(), token)
	if err != nil || !found {
		t.Fatalf("%s did not keep the original tester's stored claim: present=%t, error=%v", after, found, err)
	}
	assertClaim("PostgreSQL", stored)
}

func applyChildBacklog(t *testing.T, r *ccdRig, actor string, seq int64, handlers ...intake.Handler) {
	t.Helper()
	fact := intake.DispatchIssue{Key: ccdChild, Seq: seq, Type: "issue.updated", Status: "backlog", Title: ccdChild,
		Parent: ccdRoot, Rank: "9", StatusChanged: true, StatusMoveSeq: seq,
		ResolvedRepo: "acme/widgets", Ancestry: []string{ccdRoot}}
	if actor == "person" {
		fact.PersonActor = "smoke"
	} else {
		fact.ActorSession, fact.ManagingParentPark = "ses-managing-parent", true
	}
	applyFact(t, r.pool, "dispatch", "child-moved-to-backlog", fact, handlers...)
}

func ownerStatusHandlers(t *testing.T, r *ccdRig) []intake.Handler {
	t.Helper()
	cfg := testConfig(t)
	cfg.Project, cfg.AdmissionCap = "LEGION", 3
	_, _, handlers := composeWorkflow(record.NewStore(), cfg, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, workflowtest.Core, time.Now, quietLogger())
	return handlers
}
