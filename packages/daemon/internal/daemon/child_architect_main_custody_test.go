package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/report"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAFailedChildArchitectClaimAnEarlierDaemonWroteInTheChildsOwnTreeIsRetried(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		ownTree  bool
		liveFact bool
	}{
		{name: "the parent's tree, a failure an earlier daemon applied"},
		{name: "the child's own tree, a failure an earlier daemon applied", ownTree: true},
		{name: "the parent's tree, a failure this daemon applies", liveFact: true},
		{name: "the child's own tree, a failure this daemon applies", ownTree: true, liveFact: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const root, child = "LEGION-1", "LEGION-2"
			rootIssue := record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Phase: phase.Admitted, Status: "in_progress", Generation: 1, Rank: "U"}
			childIssue := rootIssue
			childIssue.Key, childIssue.Parent, childIssue.Rank = child, new(root), "V"
			rig := newTodoMoveRig(t, rootIssue, childIssue)
			architectClaimOn(t, rig.sup, root, supervise.StateReady, "ses_root")
			st := openOutboxStore(t, rig.pool)
			rig.sup.store = st
			tree := root
			if tc.ownTree {
				tree = child
			}
			failed := supervise.Claim{Token: mustClaimToken(t, child, claim.RoleArchitect), Project: "legion", Tree: tree, Issue: child,
				Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 3, Failure: "launches failed",
				FailureCause: supervise.CauseLaunchRefused, FailedAt: time.Now()}
			if _, err := st.PutClaim(ctx, failed); err != nil {
				t.Fatal(err)
			}
			var handler intake.Handler = &outboxFactHandler{}
			if tc.liveFact {
				handler = rig.engine
			}
			applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State),
				intake.ClaimFailedOf(failed, rig.sup.deps.Limits), handler)
			w := &workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, handlers: []intake.Handler{rig.engine},
				bootStore: st, log: quietLogger(), limits: rig.sup.deps.Limits}
			for range 2 {
				if err := w.replayTerminal(ctx, []supervise.Claim{failed}, bootTimeout); err != nil {
					t.Fatalf("replay the stored failure: %v", err)
				}
			}
			starts := roleStartRows(t, rig.pool, child, claim.RoleArchitect)
			if len(starts) != 1 || starts[0].request.Tree != root {
				t.Fatalf("the failed child architect whose claim names tree %s queued the starts %+v, want one retry of launch %d in tree %s",
					tree, starts, failed.Generation, root)
			}
			if !tc.liveFact {
				return
			}
			publisher := &outboxPublisher{}
			rig.runner.notices = publisher
			if drained, _ := rig.runner.drain(ctx, child, record.LaneKinds(record.LaneBoard)); !drained {
				t.Fatal("the child's notice lane did not drain")
			}
			if got, want := publisher.topics(), []string{architectTopic(t, root)}; !slices.Equal(got, want) {
				t.Fatalf("the failure of the child architect whose claim names tree %s was sent to %v, want its parent's architect %v", tree, got, want)
			}
		})
	}
}

func TestAFailedChildArchitectClaimStoredInTheChildsOwnTreeIsRelaunchedInItsParentsTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		ownTree, live bool
	}{
		{name: "the parent's tree, a failure an earlier daemon applied"},
		{name: "the child's own tree, a failure an earlier daemon applied", ownTree: true},
		{name: "the parent's tree, a failure this daemon applies", live: true},
		{name: "the child's own tree, a failure this daemon applies", ownTree: true, live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, root, child, clock, holds := newStoredChildArchitectRig(t)
			rig.sup.store = holds
			tree := root.Key
			if tc.ownTree {
				tree = child.Key
			}
			failedAt := clock.Now()
			failed := failedChildArchitectClaim(t, child.Key, tree, failedAt)
			if _, err := holds.PutClaim(rig.ctx, failed); err != nil {
				t.Fatal(err)
			}
			machine, release, found, err := rig.sup.MachineOf(rig.ctx, failed.Token)
			if release != nil {
				t.Cleanup(release)
			}
			if err != nil || !found {
				t.Fatalf("load the stored claim: found %t, %v", found, err)
			}
			if got := machine.Claim(); got.Tree != tree || got.State != supervise.StateFailed {
				t.Fatalf("the loaded claim is %s in tree %s, want failed in tree %s", got.State, got.Tree, tree)
			}
			fact := intake.ClaimFailedOf(failed, rig.sup.deps.Limits)
			if tc.live {
				applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State), fact, rig.engine)
			} else {
				applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State), fact, &outboxFactHandler{})
				w := &workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, handlers: []intake.Handler{rig.engine},
					bootStore: holds, log: quietLogger(), limits: rig.sup.deps.Limits}
				if err := w.replayTerminal(rig.ctx, []supervise.Claim{failed}, bootTimeout); err != nil {
					t.Fatalf("replay the stored failure: %v", err)
				}
			}
			drain := func(at time.Time) {
				t.Helper()
				clock.advance(at.Sub(clock.Now()))
				if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
					t.Fatalf("the child's lifecycle lane did not drain at %s", at)
				}
				testwait.Returns(t, "the architect's decisions", machine.Wait)
			}
			due := failedAt.Add(rig.sup.deps.Timeouts.LaunchBackoff)
			drain(due.Add(-time.Microsecond))
			if got := machine.Claim(); got.State != supervise.StateFailed || len(launchesSince(rig.rt, failed.Token, 0)) != 0 {
				t.Fatalf("before its delay the architect is %s with launches %+v, want still failed", got.State, launchesSince(rig.rt, failed.Token, 0))
			}
			drain(due)
			if got := machine.Claim(); got.State != supervise.StateLaunching || got.Tree != root.Key || got.Generation != failed.Generation+1 ||
				got.Locator == nil || len(launchesSince(rig.rt, failed.Token, 0)) != 1 {
				t.Fatalf("after its delay the architect stored in tree %s = %+v with launches %+v, want one launch in tree %s at generation %d",
					tree, got, launchesSince(rig.rt, failed.Token, 0), root.Key, failed.Generation+1)
			}
		})
	}
}

func TestABootRetriesAFailedTaskCustodyChildArchitectInEitherTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		ownTree, applied bool
	}{
		{name: "the parent's tree, a failure no daemon applied"},
		{name: "the child's own tree, a failure no daemon applied", ownTree: true},
		{name: "the parent's tree, a failure an earlier daemon applied", applied: true},
		{name: "the child's own tree, a failure an earlier daemon applied", ownTree: true, applied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, root, child, clock, holds := newStoredChildArchitectRig(t)
			tree := root.Key
			if tc.ownTree {
				tree = child.Key
			}
			failed := failedChildArchitectClaim(t, child.Key, tree, clock.Now())
			if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, child.Key); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run, ended_at)
					select $1, 'owner', gen_random_uuid(), 1, $2, team_run, now() from task_issue_custody where issue = $1`, child.Key, string(failed.Token))
				return err
			}); err != nil {
				t.Fatalf("seed the ended task launch: %v", err)
			}
			if held, err := holds.TaskClaimsHeld(rig.ctx, []claim.Token{failed.Token}); err != nil || !held[failed.Token] {
				t.Fatalf("the claim's task custody is %v, %v; want held", held, err)
			}
			machine, _, err := createPinnedForTest(t, rig.sup, rig.ctx, failed)
			if err != nil {
				t.Fatal(err)
			}
			if tc.applied {
				applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State), intake.ClaimFailedOf(failed, rig.sup.deps.Limits), &outboxFactHandler{})
			}
			w := &workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, handlers: []intake.Handler{rig.engine},
				bootStore: holds, log: quietLogger(), limits: rig.sup.deps.Limits}
			for range 2 {
				if err := w.replayTerminal(rig.ctx, []supervise.Claim{failed}, bootTimeout); err != nil {
					t.Fatalf("replay the stored failure: %v", err)
				}
			}
			starts := roleStartRows(t, rig.pool, child.Key, claim.RoleArchitect)
			if len(starts) != 1 || starts[0].request.Tree != root.Key {
				t.Fatalf("the boot queued the architect starts %+v for the failed task-custody child architect in tree %s, want one retry in tree %s",
					starts, tree, root.Key)
			}
			clock.advance(time.Minute)
			if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
				t.Fatal("the child's lifecycle lane did not drain")
			}
			testwait.Returns(t, "the architect's decisions", machine.Wait)
			if got := machine.Claim(); got.State != supervise.StateLaunching || got.Tree != root.Key || got.Generation != failed.Generation+1 ||
				len(launchesSince(rig.rt, failed.Token, 0)) != 1 {
				t.Fatalf("after its delay the task-custody architect = %+v with launches %+v, want one launch in tree %s",
					got, launchesSince(rig.rt, failed.Token, 0), root.Key)
			}
		})
	}
}

func newStoredChildArchitectRig(t *testing.T) (*todoMoveRig, record.Issue, record.Issue, *heldClock, *store.Store) {
	t.Helper()
	root := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION",
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Admitted, Status: "in_progress", Rank: "U", Generation: 1}
	child := root
	child.Key, child.Parent, child.Rank = "LEGION-2", new(root.Key), "V"
	rig := newTodoMoveRig(t, root, child).onTheStore()
	outboxTreeStore(t, rig.pool, child.Key)
	clock := &heldClock{at: time.Now().UTC().Add(10 * time.Second).Truncate(time.Microsecond)}
	rig.runner.now, rig.sup.deps.Clock = clock.Now, clock
	rig.sup.deps.Timeouts.LaunchBackoff = 2 * time.Second
	holds := openOutboxStore(t, rig.pool)
	rig.sup.deps.TaskClaim = func(ctx context.Context, token claim.Token) (bool, error) {
		return store.TaskClaimHeld(ctx, rig.pool, token)
	}
	return rig, root, child, clock, holds
}

func failedChildArchitectClaim(t *testing.T, child, tree string, at time.Time) supervise.Claim {
	return supervise.Claim{Token: mustClaimToken(t, child, claim.RoleArchitect), Project: "legion", Tree: tree,
		Issue: child, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2,
		Failure: "launch refused", FailureCause: supervise.CauseLaunchRefused, FailedAt: at,
		Session: "ses_child_architect", SessionFile: "/sessions/child-architect.jsonl"}
}

func TestAChildArchitectFailureNoticeFollowsTheCurrentParent(t *testing.T) {
	t.Parallel()
	const root, parent, otherParent, child = "LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4"
	legacyFailure := &record.NoticeFailure{Cause: string(supervise.CauseLaunchRefused), Detail: "the launch was repeatedly refused",
		LaunchFailures: record.FailureBudget{Count: 3, Limit: 3}}
	claimFailedEarlier := record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Admitted, Failure: legacyFailure,
		Reason: child + "'s own architect failed; its notices come to you until it runs again, and the daemon starts it again at " + child + "'s next phase start"}
	taskLaunchFailedEarlier := record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Failure: legacyFailure,
		Reason: "Task plan, attempt earlier-attempt, launch 3."}
	for _, tc := range []struct {
		name          string
		parentState   supervise.ClaimState
		newParent     string
		childRecovers bool
		queuedEarlier *record.Notice
		want          string
		mayWait       bool
		keptFirst     bool
	}{
		{name: "the available parent", parentState: supervise.StateReady, want: parent},
		{name: "the unavailable parent", parentState: supervise.StateFailed, want: parent, mayWait: true},
		{name: "the new parent", parentState: supervise.StateReady, newParent: otherParent, want: otherParent},
		{name: "the new parent after the first publish was kept", parentState: supervise.StateReady, newParent: otherParent, keptFirst: true, want: otherParent},
		{name: "the child recovered", parentState: supervise.StateReady, childRecovers: true},
		{name: "a claim failure an earlier daemon queued", parentState: supervise.StateReady, queuedEarlier: &claimFailedEarlier, want: parent},
		{name: "a task launch failure an earlier daemon queued", parentState: supervise.StateReady, queuedEarlier: &taskLaunchFailedEarlier, want: parent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			issue := func(key string, parent *string) record.Issue {
				return record.Issue{Key: key, Tree: root, Parent: parent, Phase: phase.Admitted,
					Generation: 1, Status: "in_progress", Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "V"}
			}
			rig := newTodoMoveRig(t, issue(root, nil), issue(parent, new(root)), issue(otherParent, new(root)), issue(child, new(parent)))
			architectClaimOn(t, rig.sup, root, supervise.StateReady, "ses_grandparent")
			architectClaimOn(t, rig.sup, parent, tc.parentState, "ses_parent")
			architectClaimOn(t, rig.sup, otherParent, supervise.StateReady, "ses_other_parent")
			st := openOutboxStore(t, rig.pool)
			rig.sup.store = st
			failed := supervise.Claim{Token: mustClaimToken(t, child, claim.RoleArchitect), Role: claim.RoleArchitect,
				Issue: child, Tree: root, Project: "legion", State: supervise.StateFailed, Generation: 7,
				Failure: "the launch was repeatedly refused", FailureCause: supervise.CauseLaunchRefused, FailedAt: time.Now()}
			if _, err := st.PutClaim(ctx, failed); err != nil {
				t.Fatal(err)
			}
			if tc.queuedEarlier != nil {
				enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, child, *tc.queuedEarlier, time.Now()))
			} else {
				applyFact(t, rig.pool, "supervise", terminalEventID(failed, failed.State),
					intake.ClaimFailedOf(failed, rig.sup.deps.Limits), rig.engine)
			}
			if n := len(queuedNotices(t, rig.pool)); n != 1 {
				t.Fatalf("the failed child queued %d notices, want one failure notice", n)
			}
			var source int64
			var queuedAt time.Time
			if err := rig.pool.QueryRow(ctx, `select id, created_at from outbox where kind = 'notice' and issue = $1`, child).Scan(&source, &queuedAt); err != nil {
				t.Fatal(err)
			}
			if tc.keptFirst {
				first, err := json.Marshal(record.FirstPublish{Message: "m", Payload: `{}`, DedupeKey: record.OutboxPublishKey(source, queuedAt),
					Topic: architectTopic(t, parent)})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := rig.pool.Exec(ctx, `update outbox set first_publish = $2::jsonb where id = $1`, source, string(first)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.newParent != "" {
				if _, err := rig.pool.Exec(ctx, `update issues set parent = $2 where key = $1`, child, tc.newParent); err != nil {
					t.Fatal(err)
				}
			}
			if tc.childRecovers {
				recovered := failed
				recovered.State, recovered.Generation = supervise.StateReady, failed.Generation+1
				recovered.Failure, recovered.FailureCause, recovered.FailedAt = "", "", time.Time{}
				if _, err := st.PutClaim(ctx, recovered); err != nil {
					t.Fatal(err)
				}
			}

			publisher := &outboxPublisher{}
			rig.runner.notices = publisher
			if drained, _ := rig.runner.drain(ctx, child, record.LaneKinds(record.LaneBoard)); !drained {
				t.Fatal("the child's notice lane did not drain")
			}
			var want []string
			if tc.want != "" {
				want = []string{architectTopic(t, tc.want)}
			}
			if got := publisher.topics(); !slices.Equal(got, want) && !(tc.mayWait && len(got) == 0) {
				t.Fatalf("the failure notice was sent to %v, want %v", got, want)
			}
			if tc.keptFirst {
				id, at, _, ok := record.ParseOutboxKey(publisher.publish[0].key)
				if !ok || id == source || !at.Equal(queuedAt) {
					t.Fatalf("the rerouted notice was sent under key %q, want a fresh row that keeps the failure's time %v (row %d)",
						publisher.publish[0].key, queuedAt, source)
				}
			}
		})
	}
}

type unstartedOwnerLaunchClient struct {
	localOwnerAloneLaunchClient
	dispatch.RunReports
	retired    []uint64
	mismatched []uint64
}

func (c *unstartedOwnerLaunchClient) RetireReportLaunch(_ context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	if issue != c.snapshot.Issue || attempt != custodyTestAttempt {
		return report.Retirement{}, fmt.Errorf("unexpected retirement of %s attempt %s launch %d", issue, attempt, number)
	}
	c.retired = append(c.retired, number)
	return report.Retirement{}, nil
}

func (c *unstartedOwnerLaunchClient) EndTaskCheckoutMismatch(_ context.Context, launch claim.TaskLaunch, _ claim.TaskLaunchProof) (report.Retirement, error) {
	c.mismatched = append(c.mismatched, launch.Launch)
	return report.Retirement{}, nil
}

func TestAFailedChildArchitectsUnstartedTaskLaunchIsRetiredAsAnEndedLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		ownTree bool
	}{{name: "the parent's tree"}, {name: "the child's own tree, as an earlier daemon wrote it", ownTree: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			retireUnstartedChildArchitectLaunch(t, tc.ownTree)
		})
	}
}

func retireUnstartedChildArchitectLaunch(t *testing.T, ownTree bool) {
	ctx := t.Context()
	client := &unstartedOwnerLaunchClient{}
	task := newLocalOwnerAloneTask(t, &client.localOwnerAloneLaunchClient)
	task.work.dispatch, task.work.taskIssues = client, &taskIssueQueue{client: client}
	task.rig.sup.deps.Limits.LaunchFailures = 1
	task.rig.rt.ScriptSpawn(fake.SpawnResult{Err: &runtime.PromptTooLarge{Role: claim.RoleArchitect, Bytes: 1048576, Frame: 1049000}})
	if err := task.work.launchSelectedTask(ctx, client.snapshot, task.slot); err == nil {
		t.Fatal("the refused launch of the child architect's task answered nil, want the refusal")
	}
	failed, found, err := task.st.ReadClaim(ctx, task.architect)
	if err != nil || !found || failed.State != supervise.StateFailed || failed.Locator != nil {
		t.Fatalf("the child architect after its refused launch = %+v, found %t, error %v, want failed with no process", failed, found, err)
	}
	launch, found, err := task.st.LatestTaskLaunch(ctx, task.member.Key, task.slot.Key, task.attempt.ID)
	if err != nil || !found || launch.EndedAt != nil || launch.ProcessLocator != nil || launch.Session != "" {
		t.Fatalf("the refused task launch = %+v, found %t, error %v, want an open launch whose process never started", launch, found, err)
	}
	if ownTree {
		machine, release, found, err := task.rig.sup.MachineOf(ctx, task.architect)
		if err != nil || !found {
			t.Fatalf("load the failed claim: found %t, %v", found, err)
		}
		err = machine.Retree(ctx, task.member.Key)
		tree := machine.Claim().Tree
		release()
		if err != nil || tree != task.member.Key {
			t.Fatalf("the failed claim moved to tree %s (%v), want the child's own tree %s, as an earlier daemon wrote it", tree, err, task.member.Key)
		}
	}
	if err := task.work.launchSelectedTask(ctx, client.snapshot, task.slot); err != nil {
		t.Fatalf("the roster pass over the failed child architect's task: %v", err)
	}
	if !slices.Equal(client.retired, []uint64{launch.Launch}) || len(client.mismatched) != 0 {
		t.Fatalf("Dispatch was told retirements %v and checkout mismatches %v, want launch %d retired as an ended launch and no checkout mismatch",
			client.retired, client.mismatched, launch.Launch)
	}
}
