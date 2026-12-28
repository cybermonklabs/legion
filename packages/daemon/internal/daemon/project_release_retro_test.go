package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func retroRecordsOf(t *testing.T, pool *store.Pool, records record.Store) *retroOutboxRig {
	return &retroOutboxRig{t: t, ctx: context.Background(), pool: pool, records: records}
}

type stoppedRecord struct{ *releaseRecord }

func (s stoppedRecord) ProjectReleaseStopSet(context.Context, string) ([]store.ProjectReleaseClaim, error) {
	return s.stop, nil
}

func TestAProjectReleaseSaysTheNextBootStartsAClaimOnlyWhereTheBootDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root, retro, closed := retroRunningTree(), retroClosedChild(), retroClosedChild()
	closed.Key, closed.Title = "LEGION-210", "another child"
	until := time.Now().Add(time.Hour)
	queued := record.Issue{Key: "LEGION-211", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-211", Title: "a root re-admitted inside its linger", Phase: phase.Admitted, Generation: 2, Status: "todo", Rank: "W",
		HandedOver: true}
	lingering := record.Issue{Key: "LEGION-212", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-212", Title: "a closed root that lingers", Phase: phase.Done, Generation: 1, Status: "done", Rank: "X",
		LingerUntil: &until}
	member := record.Issue{Key: "LEGION-213", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: lingering.Key, Parent: record.ParentOf(lingering.Key), Title: "a member of the root that lingers", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "Y"}
	orphan := record.Issue{Key: "LEGION-215", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-214", Parent: record.ParentOf("LEGION-214"), Title: "a member of a root the daemon keeps no record of",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "Z"}
	putOutboxIssue(t, pool, records, lingering)
	for _, tree := range []string{root.Tree, queued.Tree, lingering.Tree} {
		openTree(t, pool, "LEGION", tree)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", now: time.Now, log: quietLogger()}
	var stop []store.ProjectReleaseClaim
	starts, of := map[claim.Token]bool{}, map[claim.Token]string{}
	for _, stopped := range []struct {
		issue  record.Issue
		starts bool
	}{{root, true}, {retro, true}, {closed, false}, {queued, false}, {member, false}, {orphan, false}} {
		issue := stopped.issue
		putOutboxIssue(t, pool, records, issue)
		token, session := mustClaimToken(t, issue.Key, claim.RoleImplementer), "ses_implementer_"+issue.Key
		if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
			Role: claim.RoleImplementer, Generation: 1, Session: session, State: supervise.StateQueued, ProjectReleaseStopped: true}); err != nil {
			t.Fatal(err)
		}
		stop = append(stop, store.ProjectReleaseClaim{Token: token, Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
			Session: session, State: supervise.StateWorking})
		starts[token], of[token] = stopped.starts, issue.Title
	}
	retroRecordsOf(t, pool, records).openRetroAfterClose(retro, mustClaimToken(t, retro.Key, claim.RoleImplementer))

	leaves, err := runner.bootLeaves(ctx, stop)
	if err != nil {
		t.Fatalf("read which claims the next boot leaves: %v", err)
	}
	for _, c := range stop {
		if leaves[c.Token] == starts[c.Token] {
			t.Errorf("bootLeaves leaves the claim of %s (%s): %t, want %t", c.Token, of[c.Token], leaves[c.Token], !starts[c.Token])
		}
	}
	saysEach := func(t *testing.T, lines []api.ReleasedClaim) {
		t.Helper()
		if len(lines) != len(stop) {
			t.Fatalf("the claim lines are %+v, want one for each of the %d claims stopped", lines, len(stop))
		}
		for _, line := range lines {
			if line.Ended != api.ReleasedClaimStopped || line.BootStarts != starts[line.Token] {
				t.Errorf("the line of %s (%s) is %+v, want it ended project_release, which the next boot starts: %t", line.Token, of[line.Token], line,
					starts[line.Token])
			}
		}
	}
	t.Run("the dry run", func(t *testing.T) {
		r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), stop: stop}}, sup,
			&releasePods{})
		r.bootLeaves = runner.bootLeaves
		view, started, err := r.Start(ctx, time.Second, true)
		if err != nil || started || !view.DryRun {
			t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, started, err)
		}
		saysEach(t, view.Result.Claims)
	})
	t.Run("the release", func(t *testing.T) {
		released := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stop}
		saysEach(t, runRelease(t, released, sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = runner.bootLeaves }).Claims)
	})
}

const (
	retroReleaseTask        = "generated/retro/1/default/build"
	retroReleaseSession     = "ses_retro"
	retroReleaseSessionFile = "/sessions/retro.jsonl"
)

// TestTheNextBootStartsTheRetrosAgentAProjectReleaseStoppedForItsReport runs the generated retro of a
// closed issue through the task workflow. The retro's task launch starts and delivers its task; a
// project release closes the task's custody, stops the retro's process and reopens the custody; the
// release holds every launch until the next boot; and the boot's reconcile of the issue launches the
// retro's agent again, once, in its kept session, unless Dispatch recorded the retro's report first.
func TestTheNextBootStartsTheRetrosAgentAProjectReleaseStoppedForItsReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ended bool
	}{
		{name: "the retro is open at the boot"},
		{name: "the retro ended before the boot", ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			rig := newIssueRig(t)
			if _, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			const revision = 7
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, retroReleaseTask, revision)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			rig.sup.store, rig.sup.deps.Store = st, st
			rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			rig.sup.deps.Specs = specs{project: rig.project, stateDir: t.TempDir(), prompts: composer}
			client := &retroReleaseDispatch{store: st, snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION",
				Revision: revision, Status: "done", Labeled: true,
				Tasks: []dispatch.WorkflowTaskSlot{{ID: retroReleaseTask, Key: retroReleaseTask, Role: "retro", Serves: new("default/build"),
					Attempt: custodyTestAttempt, TeamRun: take.TeamRun, LaunchReady: true, ReadinessRevision: revision}},
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, Task: retroReleaseTask, TaskKey: retroReleaseTask,
					TeamRun: take.TeamRun, TeamProject: "LEGION", Current: true,
					Definition: dispatch.WorkflowTask{ID: retroReleaseTask, BlockID: retroReleaseTask, Role: "retro",
						Repository: secondDeathRepo, PullRequest: secondDeathPull}}},
				PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}}}
			// reconcileOn is the task reconcile of the closed issue on the given supervisor: what the boot's
			// roster pass and each later notification of the issue run (taskIssueQueue.reconcile, then
			// applyTaskSnapshot).
			reconcileOn := func(sup *supervisor, stopped *releaseStoppedClaims) (*workflowRuntime, func(string)) {
				w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: rig.project,
					releaseStopped: stopped, outbox: &outbox{supervisor: sup, releaseStopped: stopped}, log: quietLogger()}
				queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
					return w.applyTaskSnapshot(ctx, snapshot, nil, nil)
				})
				if err != nil {
					t.Fatal(err)
				}
				return w, func(stage string) {
					t.Helper()
					if err := queue.reconcile(ctx, intake.IssueHint{Issue: custodyTestIssue, Reload: true}); err != nil {
						t.Fatalf("%s: reconcile the closed issue: %v", stage, err)
					}
				}
			}
			latest := func() store.SavedTaskLaunch {
				t.Helper()
				l, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, retroReleaseTask, custodyTestAttempt)
				if err != nil || !found {
					t.Fatalf("read the retro's latest launch: found %t, %v", found, err)
				}
				return l
			}
			starts := func() int { return len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume")) }

			w, pass := reconcileOn(rig.sup, nil)
			pass("start the retro's first launch")
			first := latest()
			spawns := rig.rt.CallsOf("Spawn")
			if first.Launch != 1 || len(spawns) != 1 || spawns[0].Spec.Claim != first.Claim || spawns[0].Spec.Role != claim.RoleRetro {
				t.Fatalf("the retro's first launch is %+v after spawns %+v, want launch 1 spawning the retro", first, spawns)
			}
			worker := first.Claim
			m, unpin, found, err := rig.sup.MachineOf(ctx, worker)
			if err != nil || !found {
				t.Fatalf("load the retro's machine: found %t, %v", found, err)
			}
			t.Cleanup(unpin)
			settle := func(m *supervise.Machine) {
				t.Helper()
				testwait.Returns(t, "the retro's machine's decisions in flight to end", m.Wait)
			}
			readyIn := func(conns *fake.Conns, m *supervise.Machine, conn *fake.Conn) {
				t.Helper()
				conns.Register(worker, conn)
				c := m.Claim()
				for _, ev := range []supervise.Event{
					supervise.RequestRegister{Claim: worker, Generation: c.Generation, Session: retroReleaseSession,
						SessionFile: retroReleaseSessionFile, PluginContract: api.DaemonAPIVersion()},
					supervise.RequestReady{Claim: worker, Generation: c.Generation, Session: retroReleaseSession},
				} {
					if err := m.Handle(ctx, ev); err != nil {
						t.Fatalf("handle %T for the retro at launch %d: %v", ev, c.Generation, err)
					}
				}
				settle(m)
			}
			readyIn(rig.conns, m, fake.NewConn())
			pass("bind the retro's session and deliver its task")
			settle(m)
			if held := m.Claim().Pending; held == nil || held.TaskLaunch == nil || *held.TaskLaunch != first.TaskLaunch {
				t.Fatalf("the retro holds %+v, want the task of its first launch", held)
			}

			run, _, err := st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
			if err != nil {
				t.Fatalf("start the project release: %v", err)
			}
			releaser := newProjectReleaser(&supervision{cfg: config.Config{Project: "LEGION", PodUpdateGrace: time.Second, WorkerStopTimeout: 2 * time.Second},
				log: quietLogger(), plan: plan{project: rig.project, release: &projectRelease{}}, supervisor: rig.sup, runtime: rig.rt}, st, w)
			releaser.ctx = ctx
			pending, err := releaser.stopClaims(ctx, &releaseRun{id: run.ID, bound: time.Now()}, custodyTestIssue, []claim.Token{worker},
				"the project release stops it to delete its pod")
			if err != nil || len(pending) != 0 {
				t.Fatalf("the release's stop of the retro's issue left %v, %v; want the retro stopped and its task's custody reopened", pending, err)
			}
			settle(m)
			if got := m.Claim(); !got.ProjectReleased() {
				t.Fatalf("the retro after the release's stop is %s (release mark %t), want it queued with the project release's mark", got.State, got.ProjectReleaseStopped)
			}
			ended, err := st.ReadTaskLaunch(ctx, first.TaskLaunch, first.TeamRun)
			if err != nil || ended.EndedAt == nil || client.opened != 1 || client.snapshot.Tasks[0].ClosedAt != nil {
				t.Fatalf("after the release the retro's launch is %+v (%v) and Dispatch reopened its custody %d times, closed at %v; want the launch ended and the custody reopened once",
					ended, err, client.opened, client.snapshot.Tasks[0].ClosedAt)
			}
			before := starts()
			pass("reconcile while the release holds the project")
			if l := latest(); l.Launch != 1 || starts() != before {
				t.Fatalf("before the boot the retro has launch %d after %d new starts, want nothing launched while the release holds every pod", l.Launch, starts()-before)
			}
			if tc.ended {
				client.snapshot.Attempts[0].Report = &report.Receipt{ID: "retro-report", Issue: custodyTestIssue, Run: custodyTestAttempt,
					Launch: 1, Session: retroReleaseSession, Status: report.Accepted, Facts: report.Facts{Summary: "Rated the plan."}}
			}

			saved, found, err := st.ReadClaim(ctx, worker)
			if err != nil || !found {
				t.Fatalf("read the stored retro claim: found %t, %v", found, err)
			}
			old := rig.sup
			old.stop()
			life, cancel := context.WithCancel(ctx)
			t.Cleanup(cancel)
			restarted := newSupervisor(life, st, old.project, old.dispatchProject, old.stateDir, old.log)
			restarted.deps = old.deps
			conns := fake.NewConns()
			restarted.deps.Store, restarted.deps.Conns = st, conns
			t.Cleanup(restarted.stop)
			if _, err := restarted.restore(ctx, []supervise.Claim{saved}); err != nil {
				t.Fatalf("restore the stored retro claim: %v", err)
			}
			again, unpinAgain, found, err := restarted.MachineOf(ctx, worker)
			if err != nil || !found {
				t.Fatalf("the restarted daemon holds no claim of the retro: found %t, %v", found, err)
			}
			t.Cleanup(unpinAgain)
			if _, err := st.EndProjectReleasesAtBoot(ctx, rig.project, time.Now()); err != nil {
				t.Fatalf("end the project release at the boot: %v", err)
			}
			stopped, err := readReleaseStoppedClaims(ctx, st, rig.project, []supervise.Claim{saved}, quietLogger())
			if err != nil {
				t.Fatalf("read the claims the release stopped: %v", err)
			}
			_, boot := reconcileOn(restarted, stopped)
			spawned := len(rig.rt.CallsOf("Spawn"))
			boot("the boot's reconcile of the closed issue")
			settle(again)
			if tc.ended {
				if l := latest(); l.Launch != 1 || starts() != before {
					t.Fatalf("the boot gave the retro launch %d after %d new starts, want nothing: the retro reported", l.Launch, starts()-before)
				}
				if got := again.Claim(); !got.ProjectReleased() {
					t.Fatalf("the retro after the boot is %s (release mark %t), want it left stopped by the project release", got.State, got.ProjectReleaseStopped)
				}
				return
			}
			relaunch := latest()
			if relaunch.Launch != 2 || relaunch.Claim != worker || relaunch.ProcessGeneration == 0 || starts() != before+1 {
				t.Fatalf("the boot gave the retro launch %+v after %d new starts, want the one start of launch 2 of its attempt", relaunch, starts()-before)
			}
			resumes := rig.rt.CallsOf("Resume")
			if len(rig.rt.CallsOf("Spawn")) != spawned || len(resumes) != 1 || resumes[0].Spec.Claim != worker ||
				resumes[0].Spec.ResumeSessionFile != retroReleaseSessionFile {
				t.Fatalf("the boot started the retro by resumes %+v and %d new spawns, want it resumed once in its kept session %s",
					resumes, len(rig.rt.CallsOf("Spawn"))-spawned, retroReleaseSessionFile)
			}
			conn := fake.NewConn()
			readyIn(conns, again, conn)
			boot("deliver the relaunched retro's task")
			settle(again)
			held := again.Claim().Pending
			if held == nil || held.TaskLaunch == nil || *held.TaskLaunch != relaunch.TaskLaunch || held.ID != relaunch.BindingID ||
				!strings.Contains(held.Task, "Work on task "+retroReleaseTask+" of "+custodyTestIssue+" as retro.") {
				t.Fatalf("the relaunched retro holds %+v, want the retro's task under its launch 2 %+v", held, relaunch.TaskLaunch)
			}
			sentOnce := func() bool {
				var sent int
				for _, p := range conn.Prompts() {
					if p.DeliveryID == relaunch.BindingID {
						sent++
					}
				}
				return sent == 1
			}
			testwait.Eventually(t, "the retro's task sent once to the resumed process", sentOnce)
			promptsBefore := len(conn.Prompts())
			boot("reconcile after the boot's relaunch")
			settle(again)
			if l := latest(); l.TaskLaunch != relaunch.TaskLaunch || starts() != before+1 || len(conn.Prompts()) != promptsBefore || !sentOnce() {
				t.Fatalf("a later reconcile left launch %+v after %d new starts and %d prompts, want launch 2 alone, started once, its task sent once",
					l.TaskLaunch, starts()-before, len(conn.Prompts()))
			}
		})
	}
}

func TestTheBootsStartOfAReleaseStoppedRootArchitectMarksNoMessage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		ruleResume, marked bool
	}{
		{name: "the boot's start, marked ruleResume", ruleResume: true},
		{name: "the same start without the ruleResume mark", marked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := checkRoot()
			r := newRetroOutboxRig(t, []record.Issue{root})
			machine, token := releaseStoppedClaimOf(r, root, claim.RoleArchitect)
			r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
			now := time.Now()
			row := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
				Generation: root.Generation, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token), RetroWake: true, RuleResume: tc.ruleResume}, now)
			row.ID, row.CreatedAt = 79, now

			if err := r.runner.execute(r.ctx, row); err != nil {
				t.Fatalf("the start of %s's architect = %v, want it resumed", root.Key, err)
			}
			machine.Wait()
			if got := machine.Claim(); got.State == supervise.StateQueued || got.LastStartRow != 79 {
				t.Fatalf("the architect after row 79 = %s (release mark %t) with last start %d, want it started by row 79", got.State, got.ProjectReleaseStopped, got.LastStartRow)
			}
			stored, err := testpg.ClaimSnapshot(r.ctx, r.st, "legion")
			if err != nil {
				t.Fatalf("read the stored claims: %v", err)
			}
			held := map[string]supervise.Claim{"in the machine": machine.Claim()}
			for _, c := range stored {
				if c.Token == token {
					held["in the store"] = c
				}
			}
			if len(held) != 2 {
				t.Fatalf("the store holds no claim %s", token)
			}
			for where, got := range held {
				if got.MessageMarked() != tc.marked {
					t.Fatalf("%s, the architect after row 79 is marked for a message at %s, want a mark that stands: %t", where, got.MessageMarkAt, tc.marked)
				}
			}
		})
	}
}

func releaseStoppedClaimOf(r *retroOutboxRig, issue record.Issue, role claim.Role) (*supervise.Machine, claim.Token) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue.Key, role)
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, TreeEpoch: 1,
		Issue: issue.Key, Role: role, Generation: 1, State: supervise.StateQueued, ProjectReleaseStopped: true,
		Session: retroAgentSession, SessionFile: sessionFileOf(retroAgentSession)})
	if err != nil {
		r.t.Fatalf("record the %s of %s the project release stopped: %v", role, issue.Key, err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	return machine, token
}

// retroReleaseDispatch is Dispatch for the generated retro of a closed issue. It confirms each
// launch reservation the store holds while the task's custody is open, closes and reopens that
// custody for a project release, and retires an ended launch with the retro's report if it has one.
type retroReleaseDispatch struct {
	dispatch.Client
	dispatch.TaskIssueClient
	dispatch.RunReports
	store    *store.Store
	snapshot dispatch.WorkflowSnapshot
	opened   int
}

func (d *retroReleaseDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != custodyTestIssue {
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
	}
	snapshot := d.snapshot
	snapshot.Tasks = slices.Clone(d.snapshot.Tasks)
	snapshot.Attempts = slices.Clone(d.snapshot.Attempts)
	snapshot.Attempts[0].Launches = slices.Clone(d.snapshot.Attempts[0].Launches)
	return snapshot, nil
}

func (d *retroReleaseDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	a := &d.snapshot.Attempts[0]
	saved, err := d.store.ReadTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: retroReleaseTask, Attempt: attempt, Launch: number}, binding.TeamRun)
	if issue != custodyTestIssue || attempt != a.ID || binding.TeamRun != a.TeamRun || err != nil || saved.BindingID != binding.BindingID ||
		saved.EndedAt != nil || d.snapshot.Tasks[0].ClosedAt != nil {
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict}
	}
	placement := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: binding.Repository,
		PullRequest: binding.PullRequest, Revision: binding.Revision}
	for i := range a.Launches {
		if a.Launches[i].Number == number {
			if binding.Session != "" {
				a.Launches[i].Session = binding.Session
			}
			return report.Confirmation{Placement: &placement}, nil
		}
	}
	shown := placement
	a.Launches = append(a.Launches, dispatch.WorkflowLaunch{Number: number, Session: binding.Session, Placement: &shown})
	return report.Confirmation{Placement: &placement}, nil
}

func (d *retroReleaseDispatch) CloseTaskRelease(_ context.Context, issue, task string, input dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	slot, a := &d.snapshot.Tasks[0], &d.snapshot.Attempts[0]
	if issue != custodyTestIssue || task != slot.Key || input.TeamRun != slot.TeamRun || input.Attempt != slot.Attempt || input.ReleaseID == "" {
		return dispatch.TaskRelease{}, &dispatch.Error{Status: http.StatusConflict}
	}
	if slot.ClosedAt == nil {
		now := time.Now()
		slot.ClosedAt, slot.ReleaseID = &now, input.ReleaseID
	}
	ended := make([]dispatch.TaskLaunchEnd, 0, len(a.Launches))
	for _, l := range a.Launches {
		if !l.Retired && l.EndedAt == nil {
			ended = append(ended, dispatch.TaskLaunchEnd{Attempt: a.ID, Number: l.Number})
		}
	}
	return dispatch.TaskRelease{Task: task, ReleaseID: slot.ReleaseID, ClosedAt: slot.ClosedAt, Launches: ended}, nil
}

func (d *retroReleaseDispatch) OpenTaskRelease(ctx context.Context, issue, task string, input dispatch.TaskReleaseOpen) (dispatch.TaskRelease, error) {
	slot, a := &d.snapshot.Tasks[0], &d.snapshot.Attempts[0]
	if issue != custodyTestIssue || task != slot.Key || slot.ClosedAt == nil || input.ReleaseID != slot.ReleaseID || input.TeamRun != slot.TeamRun {
		return dispatch.TaskRelease{}, &dispatch.Error{Status: http.StatusConflict}
	}
	for _, end := range input.Ended {
		saved, err := d.store.ReadTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: task, Attempt: end.Attempt, Launch: end.Number}, input.TeamRun)
		if err != nil || saved.EndedAt == nil || saved.BindingID != end.BindingID {
			return dispatch.TaskRelease{}, &dispatch.Error{Status: http.StatusConflict}
		}
		for i := range a.Launches {
			if a.Launches[i].Number == end.Number {
				a.Launches[i].EndedAt = saved.EndedAt
			}
		}
	}
	id := slot.ReleaseID
	slot.ClosedAt, slot.ReleaseID = nil, ""
	d.opened++
	return dispatch.TaskRelease{Task: task, ReleaseID: id}, nil
}

func (d *retroReleaseDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	a := &d.snapshot.Attempts[0]
	saved, err := d.store.ReadTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: retroReleaseTask, Attempt: attempt, Launch: number}, a.TeamRun)
	if issue != custodyTestIssue || attempt != a.ID || err != nil || saved.EndedAt == nil {
		return report.Retirement{}, &dispatch.Error{Status: http.StatusConflict}
	}
	for i := range a.Launches {
		if a.Launches[i].Number == number {
			a.Launches[i].Retired = true
		}
	}
	return report.Retirement{Receipt: a.Report}, nil
}
