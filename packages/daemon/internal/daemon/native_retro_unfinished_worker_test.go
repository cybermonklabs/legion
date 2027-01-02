package daemon

import (
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const retroExpiryProductionTask = "generated/production/1/default/build"

func TestNativeRetroExpiryEndsOnlyTheResumedArchitect(t *testing.T) {
	t.Parallel()
	const name = "retro-expiry-with-unfinished-worker"
	ctx, clock := t.Context(), &nativeRetroFindingClock{}
	var st *store.Store
	var rt atomic.Pointer[sandbox.Runtime]
	var sup atomic.Pointer[supervisor]
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: clock,
		wrapRuntime: func(live *sandbox.Runtime) runtime.Runtime {
			rt.Store(live)
			return live
		},
		daemonHooks: func(o *overrides) { o.bootSupervisor = sup.Store },
		BeforeBoot: func(r *idleWakeRig) {
			issue := r.issue(name)
			st = openOutboxStore(t, r.pool)
			pull := dispatch.WorkflowPull{Repository: liveRepo, Number: idleRigPullNumber(issue.key), Head: idleRigHead(issue.key)}
			r.tasks.giveDefinition(ctx, st, issue.key, dispatch.WorkflowTask{
				ID: nativeRetroTask, BlockID: nativeRetroTask, Role: string(claim.RoleRetro), Type: "review", Agent: string(claim.RoleRetro),
				Repository: pull.Repository, PullRequest: pull.Number,
			}, &pull, 1)
			r.agents.setPlan(issue.key, string(claim.RoleRetro), idleRigPlan{TakeTurn: true, HoldTurn: true})
		},
	}, idleRigSeed{name: name, roles: []claim.Role{claim.RoleRetro, claim.RoleTester}, withoutTask: true})
	issue := rig.issue(name)
	stream, err := rig.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	r := &nativeRetroFindingRig{idleWakeRig: rig, st: st, issue: issue, stream: stream, runtime: &rt,
		client: dispatch.New(rig.cfg.DispatchURL, api.DaemonAPIVersion(), nil)}
	testwait.WithinPolling(t, 45*time.Second, testwait.Poll, "the original retrospective's bound turn to begin", func() bool {
		r.retro = r.retroClaim()
		return r.retro.State == supervise.StateWorking && r.retro.Pending != nil && r.retro.Pending.TaskLaunch != nil &&
			r.retro.Pending.TaskLaunch.Task == nativeRetroTask && r.retro.Locator != nil
	})
	r.architect = rig.startArchitect(issue)
	r.original = rig.agents.role(issue.key, string(claim.RoleArchitect))
	architectToken := r.token(r.architect)
	original := r.api.claim(architectToken)
	if original.Locator == nil || original.Session == "" || original.Session != r.original.Session {
		t.Fatalf("the original architect did not register its running session: %+v", original)
	}
	worker, launch := startRetainedProductionWorker(r, sup.Load())
	r.initialStarts = r.processStarts()
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleRetro, claim.RoleTester} {
		if n := r.initialStarts[idleRigKey(issue.key, string(role))]; n != 1 {
			t.Fatalf("initial %s process starts = %d, want one", role, n)
		}
	}

	closeNativeRetroWithProductionWorker(r)
	r.awaitProcessGone("original architect at Close", *original.Locator)
	requireUnfinishedProductionWorker(r, worker, launch)
	r.setFindingWakePaused(true)
	finding := r.keepFinding("The live retrospective has one final finding for its architect.", "retro-expiry-with-production-worker")
	endedAt := r.reportAndExitRetro()
	r.requireWakeWindow(endedAt)
	r.stopDaemon()
	r.boot()
	r.setFindingWakePaused(false)
	r.awaitWakeAck(finding, finding.wake.Sequence)
	r.awaitFinding(finding)
	r.awaitResumed(r.architect, 2)
	resumed := r.api.claim(architectToken)
	seen := r.agents.role(issue.key, string(claim.RoleArchitect))
	if resumed.Locator == nil || resumed.Locator.Sandbox == nil || resumed.Locator.Sandbox.PodUID != worker.Locator.Sandbox.PodUID ||
		resumed.Session != original.Session || resumed.Generation <= original.Generation || len(seen.Resumes) != 2 || seen.Resumes[1] != r.original.SessionFile {
		t.Fatalf("finding did not resume the original architect in the worker's pod: claim %+v, resumes %v", resumed, seen.Resumes)
	}
	r.requireProcessStarts(2)
	requireUnfinishedProductionWorker(r, worker, launch)

	idleRigEventually(t, "the architect's expiry to be scheduled from the real retrospective exit", func() bool {
		var due *time.Time
		if err := r.pool.QueryRow(ctx, `select min(next_at) from outbox
			where issue = $1 and kind = 'linger_close' and payload ? 'retroCloseAt'`, issue.key).Scan(&due); err != nil {
			t.Fatal(err)
		}
		if due != nil && !due.Equal(endedAt.Add(time.Hour)) {
			t.Fatalf("retrospective expiry due at %s, want one hour after %s", *due, endedAt)
		}
		return due != nil
	})
	clock.advance.Store(int64(time.Hour))
	r.awaitProcessGone("exact resumed architect at retrospective expiry", *resumed.Locator)
	idleRigEventually(t, "the architect to be stopped and the expiry's lifecycle work to settle", func() bool {
		if !r.architectStopped() {
			return false
		}
		var settled bool
		if err := r.pool.QueryRow(ctx, `select not exists (select from outbox where issue = $1 and (
			kind in ('issue_suspend', 'workspace_remove') or (kind = 'linger_close' and payload ? 'retroCloseAt')
			or (kind = 'supervise' and payload->>'op' in ('end_session', 'issue_close', 'tree_close', 'step_stop'))))`, issue.key).Scan(&settled); err != nil {
			t.Fatal(err)
		}
		return settled
	})
	ended, found, err := r.st.ClaimOfProject(ctx, r.project, architectToken)
	if err != nil || !found || ended.EndCause.Kind != supervise.EndRequested || ended.EndCause.Request != "end" ||
		ended.EndCause.Generation != resumed.Generation {
		t.Fatalf("expiry did not end the resumed architect's exact generation %d by request: cause %+v, found %t, err %v",
			resumed.Generation, ended.EndCause, found, err)
	}
	requireUnfinishedProductionWorker(r, worker, launch)
	r.requireProcessStarts(2)
	retroLaunches, err := r.st.TaskLaunches(ctx, issue.key, nativeRetroTask)
	if err != nil || len(retroLaunches) != 1 || retroLaunches[0].TaskLaunch != *r.retro.Pending.TaskLaunch ||
		retroLaunches[0].ExecutionEndedAt == nil || !r.awaitRetroLaunchEnd().Equal(endedAt) {
		t.Fatalf("expiry changed the original retrospective launch: %+v, %v", retroLaunches, err)
	}
	if got := len(r.board.closeRequestsOf(issue.key)); got != r.closeRequests {
		t.Fatalf("expiry requested another Close: %d requests, had %d", got, r.closeRequests)
	}
}

func startRetainedProductionWorker(r *nativeRetroFindingRig, sup *supervisor) (supervise.Claim, store.SavedTaskLaunch) {
	t := r.t
	t.Helper()
	ctx, issue := t.Context(), r.issue
	worker := issue
	worker.role = claim.RoleTester
	token := r.token(worker)
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.key, record.SuperviseRequest{
		Op: "start", Tree: issue.key, Role: worker.role, Generation: 1,
	}, time.Now()))
	r.awaitResumed(worker, 1)
	m, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the registered tester has no claim machine")
	}
	live := m.View().Claim
	if live.Locator == nil || live.Locator.Sandbox == nil || r.retro.Locator.Sandbox == nil ||
		live.Locator.Sandbox.PodUID != r.retro.Locator.Sandbox.PodUID || live.Session == "" || live.Pending != nil {
		t.Fatalf("the tester must be a separate running session in the retrospective's pod without an assigned task: %+v", live)
	}

	const readiness = 1
	attempt := r.tasks.giveDefinition(ctx, r.st, issue.key, dispatch.WorkflowTask{
		ID: retroExpiryProductionTask, BlockID: retroExpiryProductionTask, Role: string(worker.role), Type: "production", Agent: string(worker.role),
	}, nil, readiness)
	team, err := r.st.TaskTeamRun(ctx, issue.key)
	if err != nil {
		t.Fatal(err)
	}
	key := claim.TaskLaunch{Issue: issue.key, Task: retroExpiryProductionTask, Attempt: attempt, Launch: 1}
	saved, err := r.st.ReserveRunningTaskLaunch(ctx, key, team, token, live.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskSession(ctx, saved, live.Session); err != nil {
		t.Fatal(err)
	}
	if err := m.Handle(ctx, supervise.RequestDeliver{Claim: token, ID: saved.BindingID, Task: "Check the delivered work.", PlanTask: key.Task,
		TaskLaunch: &key, TaskLaunchProof: saved.TaskLaunchProof}); err != nil {
		t.Fatal(err)
	}
	idleRigEventually(t, "the real tester to take the production prompt and return idle without a report", func() bool {
		c := m.View().Claim
		return c.State == supervise.StateIdle && c.Pending != nil && c.Pending.ID == saved.BindingID && !c.Pending.ConfirmedAt.IsZero() &&
			slices.ContainsFunc(r.agents.role(issue.key, string(worker.role)).Turns, func(turn idleRigMessage) bool {
				return turn.Text == "turn_start" && turn.Delivery == saved.BindingID && turn.Session == live.Session
			})
	})
	if _, err := r.client.ConfirmTaskLaunch(ctx, issue.key, attempt, key.Launch, report.Binding{
		TeamRun: team, BindingID: saved.BindingID, ReadinessRevision: readiness, Session: live.Session,
		AgentKey: string(worker.role), Repository: liveRepo, Revision: idleRigHead(issue.key),
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("seeded the retained production attempt and launch %d for the existing tester session %s, generation %d, binding %s",
		key.Launch, live.Session, live.Generation, saved.BindingID)
	return live, saved
}

func closeNativeRetroWithProductionWorker(r *nativeRetroFindingRig) {
	t := r.t
	t.Helper()
	ctx, key := t.Context(), r.issue.key
	snapshot, err := r.client.WorkflowSnapshot(ctx, key)
	if err != nil || !snapshot.Open || len(snapshot.PullRequests) != 1 || len(snapshot.Tasks) != 2 {
		t.Fatalf("before verified Close: want the open issue with one pull and two tasks, got %+v, %v", snapshot, err)
	}
	pull := &snapshot.PullRequests[0]
	pull.State, pull.Base, pull.Protected, pull.Merge = "merged", "main", true, idleRigHead("merge of "+key)
	for i := range snapshot.Tasks {
		slot := &snapshot.Tasks[i]
		slot.Serves = new("default/build")
		if slot.Key == nativeRetroTask {
			slot.Role = string(claim.RoleRetro)
		} else {
			slot.Role, slot.LaunchReady = string(claim.RoleTester), false
		}
	}
	r.closedAt = time.Now().UTC().Truncate(time.Microsecond)
	revision, event, id := r.board.storeNextOf(key, func(seq int64) map[string]any {
		return map[string]any{
			"issue_key": key, "project": r.cfg.Project, "seq": seq, "type": "issue.closed", "notify": true, "created_at": r.closedAt,
			"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(r.cfg.Project)},
			"payload": map[string]any{"key": key, "status": record.DoneStatus, "title": "An idle pod", "rank": "U",
				"labels": []string{"legion"}, "resolved_repo": liveRepo, "closed_at": r.closedAt,
				"close": map[string]string{"disposition": "verified", "request_id": uuid.NewString()}},
		}
	})
	snapshot.Status, snapshot.Open, snapshot.Revision = record.DoneStatus, false, revision
	r.board.showWorkflow(key, snapshot)
	r.board.show(key, record.DoneStatus)
	r.publish("notifications.dispatch.issue."+key+".issue.closed", "dispatch", id, string(event))
	idleRigEventually(t, "verified Close to leave the architect stopped", func() bool {
		root := readIssue(t, r.pool, key)
		return root != nil && root.VerifiedClosedRoot() && root.ClosedOnChecksAt.Equal(r.closedAt) && r.architectStopped()
	})
	r.requireLiveRetro()
	r.closeRequests = len(r.board.closeRequestsOf(key))
}

func requireUnfinishedProductionWorker(r *nativeRetroFindingRig, worker supervise.Claim, launch store.SavedTaskLaunch) {
	t := r.t
	t.Helper()
	ctx := t.Context()
	c, found, err := r.st.ClaimOfProject(ctx, r.project, worker.Token)
	p := c.Pending
	if err != nil || !found || c.Issue != worker.Issue || c.Generation != worker.Generation || c.Session != worker.Session ||
		!reflect.DeepEqual(c.Locator, worker.Locator) || p == nil || p.ID != launch.BindingID || p.TaskLaunch == nil ||
		*p.TaskLaunch != launch.TaskLaunch || p.TaskLaunchProof != launch.TaskLaunchProof || p.ConfirmedAt.IsZero() {
		t.Fatalf("the original tester lost its begun bound task: claim %+v, delivery %+v, found %t, err %v", c, p, found, err)
	}
	launches, err := r.st.TaskLaunches(ctx, worker.Issue, launch.Task)
	if err != nil || len(launches) != 1 || launches[0].TaskLaunch != launch.TaskLaunch || launches[0].TaskLaunchProof != launch.TaskLaunchProof ||
		launches[0].Claim != worker.Token || launches[0].Session != worker.Session || launches[0].ProcessGeneration != worker.Generation ||
		!reflect.DeepEqual(launches[0].ProcessLocator, worker.Locator) || launches[0].EndedAt != nil || launches[0].ExecutionEndedAt != nil {
		t.Fatalf("want only the tester's original bound launch, still unfinished: got %+v, %v", launches, err)
	}
	snapshot, err := r.client.WorkflowSnapshot(ctx, worker.Issue)
	attempt, found := taskAttemptOf(snapshot, launch.Attempt)
	if err != nil || !found || !attempt.Current || attempt.Report != nil || len(attempt.Launches) != 1 ||
		attempt.Launches[0].Number != launch.Launch || attempt.Launches[0].BindingID != launch.BindingID || attempt.Launches[0].Session != worker.Session ||
		attempt.Launches[0].Retired || attempt.Launches[0].EndedAt != nil {
		t.Fatalf("Dispatch no longer shows the tester's same current, unreported launch: attempt %+v, found %t, err %v", attempt, found, err)
	}
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the tester's exact generation to be live in its original pod", func() bool {
		observed, err := r.runtime.Load().Probe(ctx, *worker.Locator)
		if err != nil || observed.Displaced || observed.Kind == runtime.Gone || observed.Kind == runtime.NotRecordedProcess {
			t.Fatalf("the original tester process did not stay in pod %s: probe %+v, err %v", worker.Locator.Sandbox.PodUID, observed, err)
		}
		return observed.Kind == runtime.Alive
	})
}
