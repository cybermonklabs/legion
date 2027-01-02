package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const carriedReleaseID = 7

func carryReleaseOn(t *testing.T, sup *supervisor, records *releaseRecord, pods *releasePods, left api.ProjectReleaseResult, atBoot []supervise.Claim, set func(*projectReleaser)) *projectRelease {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	encoded, err := json.Marshal(left.Listed())
	if err != nil {
		t.Fatal(err)
	}
	mark := &projectRelease{}
	mark.mark()
	mark.recorded(carriedReleaseID)
	r := testReleaser(ctx, mark, records, sup, pods)
	r.reread = reportReleaseReread
	if set != nil {
		set(r)
	}
	bound := time.Now().Add(-time.Second)
	if err := r.carryOn(ctx, store.ProjectRelease{ID: carriedReleaseID, Project: "legion", StartedAt: bound.Add(-time.Minute), BoundAt: bound, Result: encoded}, atBoot); err != nil {
		t.Fatalf("go on with release %d: %v", carriedReleaseID, err)
	}
	return mark
}

func TestARestartedDaemonGoesOnWithTheReleaseWhereItStopped(t *testing.T) {
	t.Parallel()
	pod := func(issue string) runtime.ProjectSandbox {
		return runtime.ProjectSandbox{Name: "legion-legion-" + strings.ToLower(issue), Kind: runtime.ProjectSandboxIssue,
			Issue: issue, Tree: issue, PodUID: "uid-" + issue, ConfiguredImage: true}
	}
	line := func(issue string, outcome api.ReleaseOutcome, reason string) api.ReleasedSandbox {
		return api.ReleasedSandbox{Name: pod(issue).Name, Kind: runtime.ProjectSandboxIssue, Issue: issue, Outcome: outcome, Reason: reason}
	}
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	stoppedLine := []api.ReleasedClaim{{Token: token, Issue: "LEGION-208", Role: claim.RoleImplementer, Session: "ses_implementer"}}
	for _, tc := range []struct {
		name    string
		running bool
		died    bool
		left    api.ProjectReleaseResult
		stands  []runtime.ProjectSandbox
		deletes []string
		want    map[string]api.ReleasedSandbox
	}{
		{name: "before it listed a Sandbox", running: true, stands: []runtime.ProjectSandbox{pod("LEGION-208")}, deletes: []string{"LEGION-208"},
			want: map[string]api.ReleasedSandbox{"LEGION-208": line("LEGION-208", api.ReleaseDeleted, "")}},
		{name: "after it stopped the claim", left: api.ProjectReleaseResult{Claims: stoppedLine, Sandboxes: []api.ReleasedSandbox{line("LEGION-208", api.ReleaseWaiting, "")}},
			stands: []runtime.ProjectSandbox{pod("LEGION-208")}, deletes: []string{"LEGION-208"},
			want: map[string]api.ReleasedSandbox{"LEGION-208": line("LEGION-208", api.ReleaseDeleted, "")}},
		{name: "after it deleted one of two pods", left: api.ProjectReleaseResult{Claims: stoppedLine, Sandboxes: []api.ReleasedSandbox{
			line("LEGION-208", api.ReleaseDeleted, ""), line("LEGION-209", api.ReleaseWaiting, "")}},
			stands: []runtime.ProjectSandbox{pod("LEGION-209")}, deletes: []string{"LEGION-209"},
			want: map[string]api.ReleasedSandbox{"LEGION-208": line("LEGION-208", api.ReleaseDeleted, ""), "LEGION-209": line("LEGION-209", api.ReleaseDeleted, "")}},
		{name: "after it left a pod", left: api.ProjectReleaseResult{Claims: stoppedLine, Sandboxes: []api.ReleasedSandbox{line("LEGION-208", api.ReleaseLeft, "its delete failed")}},
			stands: []runtime.ProjectSandbox{pod("LEGION-208")}, deletes: []string{"LEGION-208"},
			want: map[string]api.ReleasedSandbox{"LEGION-208": line("LEGION-208", api.ReleaseDeleted, "")}},
		{name: "after a delete it did not record", left: api.ProjectReleaseResult{Claims: stoppedLine, Sandboxes: []api.ReleasedSandbox{line("LEGION-208", api.ReleaseWaiting, "")}},
			want: map[string]api.ReleasedSandbox{"LEGION-208": line("LEGION-208", api.ReleaseDeleted, "")}},
		{name: "on a cluster that holds none of its pods, while a claim runs", running: true,
			left: api.ProjectReleaseResult{Claims: stoppedLine, Sandboxes: []api.ReleasedSandbox{line("LEGION-208", api.ReleaseWaiting, "")}},
			want: map[string]api.ReleasedSandbox{"LEGION-208": line("LEGION-208", api.ReleaseLeft, releaseSandboxAbsent)}},
		{name: "on a cluster that holds none of its pods, with the claim that ran at the boot stored dead since", died: true,
			left: api.ProjectReleaseResult{Claims: stoppedLine, Sandboxes: []api.ReleasedSandbox{line("LEGION-208", api.ReleaseWaiting, "")}},
			want: map[string]api.ReleasedSandbox{"LEGION-208": line("LEGION-208", api.ReleaseLeft, releaseSandboxAbsent)}},
		{name: "a second time on a cluster that holds none of its pods",
			left: api.ProjectReleaseResult{Claims: stoppedLine, Sandboxes: []api.ReleasedSandbox{line("LEGION-208", api.ReleaseLeft, releaseSandboxAbsent)}},
			want: map[string]api.ReleasedSandbox{"LEGION-208": line("LEGION-208", api.ReleaseLeft, releaseSandboxAbsent)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
				Generation: 1, Session: "ses_implementer", State: supervise.StateQueued, ProjectReleaseStopped: true}
			records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
			if tc.running {
				c.State, c.ProjectReleaseStopped, c.Locator = supervise.StateIdle, false, workingPane(token)
				records.live = []store.ProjectReleaseClaim{{Token: token, Tree: c.Tree, Issue: c.Issue, Role: c.Role, Session: c.Session, State: c.State, Generation: 1}}
			}
			atBoot := c
			if tc.died {
				c.ProjectReleaseStopped = false
				atBoot.State, atBoot.ProjectReleaseStopped, atBoot.Locator = supervise.StateIdle, false, workingPane(token)
			}
			machine, _, err := createPinnedForTest(t, sup, context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			stops := len(rt.CallsOf("Stop"))
			pods := &releasePods{sandboxes: tc.stands}
			mark := carryReleaseOn(t, sup, records, pods, tc.left, []supervise.Claim{atBoot}, nil)

			var result api.ProjectReleaseResult
			if err := json.Unmarshal(testwait.Receive(t, "the release's finish", records.finished), &result); err != nil {
				t.Fatal(err)
			}
			if result.Failure != "" || len(result.Sandboxes) != len(tc.want) {
				t.Fatalf("the release finished with %+v, want it whole with %d Sandbox lines", result, len(tc.want))
			}
			for _, got := range result.Sandboxes {
				if want := tc.want[got.Issue]; got.Name != want.Name || got.Outcome != want.Outcome || got.Reason != want.Reason {
					t.Errorf("the line of %s is %s, want %s", got.Name, lineJSON(got), lineJSON(want))
				}
			}
			ended := api.ReleasedClaimStopped
			if tc.died {
				ended = api.ReleasedClaimEnd(supervise.StateQueued)
			}
			if len(result.Claims) != 1 || result.Claims[0].Token != token || result.Claims[0].Ended != ended {
				t.Errorf("the release's claim lines are %+v, want %s alone, ended %s", result.Claims, token, ended)
			}
			pods.mu.Lock()
			deleted := slices.Clone(pods.deleted)
			pods.mu.Unlock()
			if !slices.Equal(deleted, tc.deletes) {
				t.Errorf("the new process deleted the pods of %v, want %v", deleted, tc.deletes)
			}
			wantStops := 0
			if tc.running {
				wantStops = 1
			}
			if got := len(rt.CallsOf("Stop")) - stops; got != wantStops || machine.Claim().State != supervise.StateQueued {
				t.Errorf("the new process stopped %d processes and left the claim %s, want %d and the claim queued", got, machine.Claim().State, wantStops)
			}
			testwait.Eventually(t, "the finish to end the release's hold", func() bool { return !mark.held() })
		})
	}
}

func TestARestartedDaemonsReleaseStillWaitsForAnUnfinishedTask(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-210"
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	m, row := idleOnTask(t, sup, issue)
	c := m.Claim()
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
		live: []store.ProjectReleaseClaim{{Token: c.Token, Tree: c.Tree, Issue: c.Issue, Role: c.Role, Session: c.Session, State: c.State, Generation: c.Generation}}}
	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-210", Kind: runtime.ProjectSandboxIssue,
		Issue: issue, Tree: issue, PodUID: "uid-210", ConfiguredImage: true}}}
	ends := &taskEnds{}
	mark := carryReleaseOn(t, sup, records, pods, api.ProjectReleaseResult{}, []supervise.Claim{c}, func(r *projectReleaser) { r.taskEnds = ends })
	deleted := func() []string {
		pods.mu.Lock()
		defer pods.mu.Unlock()
		return slices.Clone(pods.deleted)
	}
	if testwait.Holds(time.Second, testwait.Poll, func() bool { return len(deleted()) != 0 || records.finishWrites() != 0 }) {
		t.Fatalf("the release deleted the pods of %v and wrote its finish %d times while the task was unfinished, want the pod held", deleted(), records.finishWrites())
	}
	if !mark.held() {
		t.Fatal("the release's hold ended while it waited for the task")
	}
	readTask(ends, row, takenReport(row))
	testwait.Receive(t, "the release's finish once Dispatch took the task's report", records.finished)
	if got := deleted(); !slices.Equal(got, []string{issue}) {
		t.Fatalf("the release deleted the pods of %v, want %s's", got, issue)
	}
}

func (r *idleWakeRig) startsNothing(t *testing.T, when string, clusters ...*issueSandboxAPI) {
	t.Helper()
	held := func() (names []string) {
		for _, cluster := range clusters {
			for _, name := range cluster.sandboxNames() {
				names = append(names, cluster.prefix+name)
			}
		}
		return names
	}
	if testwait.Holds(time.Second, testwait.Poll, func() bool { return len(held()) != 0 }) {
		t.Fatalf("%s, the clusters hold the Sandboxes %v, want none", when, held())
	}
}

func (r *idleWakeRig) registrations() map[claim.Token]int {
	r.t.Helper()
	registered := map[claim.Token]int{}
	for token, c := range r.claimsByToken() {
		registered[token] = r.agents.role(agentKey(c), string(c.Role)).Registered
	}
	return registered
}

func (r *idleWakeRig) runsAgainOnce(t *testing.T, tokens []claim.Token, before map[claim.Token]int) {
	t.Helper()
	idleRigEventually(t, "each claim the release stopped running again", func() bool {
		claims, registered := r.claimsByToken(), r.registrations()
		return !slices.ContainsFunc(tokens, func(token claim.Token) bool {
			return !idleRigRunningWord(claims[token].State) || registered[token] <= before[token]
		})
	})
	twice := func() (names []string) {
		registered := r.registrations()
		for _, token := range tokens {
			if registered[token] > before[token]+1 {
				names = append(names, string(token))
			}
		}
		return names
	}
	if testwait.Holds(time.Second, testwait.Poll, func() bool { return len(twice()) != 0 }) {
		t.Fatalf("the claims %v started more than once after the release", twice())
	}
}

func releasedTokens(release api.ProjectReleaseResponse) []claim.Token {
	tokens := make([]claim.Token, len(release.Result.Claims))
	for i, line := range release.Result.Claims {
		tokens[i] = line.Token
	}
	return tokens
}

func TestProjectReleaseStaysActiveAcrossARestart(t *testing.T) {
	t.Parallel()
	implementer := []claim.Role{claim.RoleImplementer}
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, podLoadSettle: idleRigFastPodLoadSettle, noWakeJitter: true, outboxSweep: movePoll,
		configure:     func(cfg *config.Config) { cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 1200, 1 },
		releaseTiming: projectReleaseTiming{reread: idleRigTick},
	},
		idleRigSeed{name: "waiting", roles: implementer, plan: &idleRigPlan{TakeTurn: true}},
		idleRigSeed{name: "clean", roles: implementer, plan: &idleRigPlan{TakeTurn: true}})
	rig.launchAll()
	waiting, clean := rig.issue("waiting"), rig.issue("clean")
	idleRigEventually(t, "both roles' first turns to end", func() bool {
		return rig.api.claim(rig.token(waiting)).LastTurnEnd != nil && rig.api.claim(rig.token(clean)).LastTurnEnd != nil
	})
	rig.agents.setPlan(waiting.key, string(waiting.role), releaseHeldPlan)
	rig.awaitReported(rig.token(waiting), "subagent")
	before := rig.registrations()

	started := rig.startRelease("10m")
	idleRigEventually(t, "the release holding "+waiting.pod+", with "+clean.pod+" deleted", func() bool {
		running, _ := rig.releaseNow()
		held, heldListed := releaseLineNow(running, waiting.pod)
		done, doneListed := releaseLineNow(running, clean.pod)
		return heldListed && held.Outcome == api.ReleaseWaiting && doneListed && done.Deleted()
	})
	standing := rig.kube.sandboxNames()
	rig.restart()

	if testwait.Holds(time.Second, testwait.Poll, func() bool {
		return !slices.Equal(rig.kube.sandboxNames(), standing) || rig.api.claim(rig.token(clean)).State != string(api.ClaimQueued)
	}) {
		t.Fatalf("after the restart the cluster holds %v and the claim of %s is %s, want the %v that stood and that claim queued while the release runs",
			rig.kube.sandboxNames(), clean.key, rig.api.claim(rig.token(clean)).State, standing)
	}
	running, _ := rig.readRelease()
	if running.ID != started.ID || running.FinishedAt != nil || running.EndedAt != nil || !running.BoundAt.Equal(started.BoundAt) {
		t.Fatalf("after the restart the release is %+v, want release %d running under its bound %s", running, started.ID, started.BoundAt)
	}
	status, body := rig.api.request(http.MethodPost, api.ProjectReleaseRoute, api.ProjectReleaseRequest{}, true)
	var repeated api.ProjectReleaseResponse
	if err := json.Unmarshal(body, &repeated); status != http.StatusOK || err != nil || repeated.ID != started.ID {
		t.Fatalf("a repeated request after the restart = %d %s, want 200 with release %d", status, body, started.ID)
	}

	rig.agents.setPlan(waiting.key, string(waiting.role), idleRigPlan{TakeTurn: true})
	rig.awaitReported(rig.token(waiting), "")
	release, _ := rig.awaitReleaseFinished()
	if release.ID != started.ID || release.EndedAt != nil || release.Result.Failure != "" {
		t.Fatalf("the release finished as %+v, want release %d whole and ended by no boot", release, started.ID)
	}
	for _, issue := range []idleRigIssue{waiting, clean} {
		if line := releaseLine(t, release, issue.pod); !line.Deleted() {
			t.Errorf("the release's line of %s is %s, want it deleted", issue.pod, lineJSON(line))
		}
	}
	if tokens := releasedTokens(release); len(tokens) != 2 {
		t.Fatalf("the release names the claims %v, want the two it stopped, the one before the restart included", tokens)
	}
	rig.runsAgainOnce(t, releasedTokens(release), before)
	if n := rig.count(`select count(*) from project_releases`); n != 1 {
		t.Errorf("the store holds %d releases, want the one", n)
	}
}

func TestAReleaseCarriedOnToAnotherClusterNamesThePodItLeavesInTheFirst(t *testing.T) {
	t.Parallel()
	var (
		rig        *idleWakeRig
		token      claim.Token
		storedDead atomic.Bool
	)
	rig = newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, secondCluster: true, aimSecond: true,
		configure: moveConfiguration, podLoadSettle: idleRigFastPodLoadSettle, noWakeJitter: true,
		outboxSweep: movePoll, releaseTiming: projectReleaseTiming{poll: movePoll, atCarryOn: func() {
			storedDead.Store(testwait.Holds(20*time.Second, testwait.Poll, func() bool {
				var queued bool
				err := rig.pool.QueryRow(context.Background(), `select state = 'queued' from claims where token = $1`, string(token)).Scan(&queued)
				return err == nil && queued
			}))
		}},
	}, idleRigSeed{name: "held", roles: []claim.Role{claim.RoleImplementer}, plan: &releaseHeldPlan})
	rig.launchIssues(rig.issues...)
	held := rig.issue("held")
	token = rig.token(held)
	rig.awaitReported(token, "subagent")
	started := rig.startRelease("10m")
	idleRigEventually(t, "the release holding "+held.pod, func() bool {
		running, _ := rig.releaseNow()
		line, listed := releaseLineNow(running, held.pod)
		return listed && line.Outcome == api.ReleaseWaiting
	})

	rig.stopDaemon()
	rig.aimAt(rig.kube)
	rig.restart()
	if !storedDead.Load() {
		t.Fatalf("the daemon on the other cluster did not store the claim %s as queued before the release went on", token)
	}
	release, _ := rig.awaitReleaseFinished()
	if !slices.Contains(rig.second.sandboxNames(), held.pod) {
		t.Fatalf("the first cluster holds %v, want %s, which no daemon deleted", rig.second.sandboxNames(), held.pod)
	}
	if line := releaseLine(t, release, held.pod); release.ID != started.ID || line.Outcome != api.ReleaseLeft || line.Reason != releaseSandboxAbsent {
		t.Fatalf("release %d finished on the other cluster with the line %s, want release %d to name the pod as left there", release.ID, lineJSON(line), started.ID)
	}
}

func TestAPausedProjectStaysEmptyThroughARestartedReleaseAndAMove(t *testing.T) {
	t.Parallel()
	const check = "the move under a pause"
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, secondCluster: true, aimSecond: true,
		configure: moveConfiguration, podLoadSettle: idleRigFastPodLoadSettle, noWakeJitter: true,
		outboxSweep: movePoll, releaseTiming: projectReleaseTiming{poll: movePoll},
	},
		idleRigSeed{name: "tree", roles: []claim.Role{claim.RoleImplementer, claim.RoleArchitect}},
		idleRigSeed{name: "held", roles: []claim.Role{claim.RoleImplementer}, plan: &releaseHeldPlan},
	)
	legion := buildLegion(t)
	rig.launchIssues(rig.issues...)
	m := &projectMove{rig: rig}
	m.awaitController(t)
	held, tree := rig.issue("held"), rig.issue("tree")
	rig.awaitReported(rig.token(held), "subagent")
	before, registered := m.claimsNow(), rig.registrations()

	var paused api.ProjectPauseResponse
	if ran := rig.operatorCommand(check, legion, "project", "pause", "--reason", "the project moves", "--json"); ran.code != 0 || json.Unmarshal([]byte(ran.stdout), &paused) != nil {
		t.Fatalf("legion project pause --json exited %d printing %q, want the pause", ran.code, ran.stdout)
	}
	pauseRow := `select count(*) from project_pauses where ended_at is null and id = ` + strconv.FormatInt(paused.Pause.ID, 10)
	rig.awaitReportsSinceLastTurn()
	status, body := rig.api.request(http.MethodPost, api.ProjectReleaseRoute, api.ProjectReleaseRequest{Bound: "10m", Pause: &paused.Pause.ID}, true)
	var started api.ProjectReleaseResponse
	if err := json.Unmarshal(body, &started); status != http.StatusAccepted || err != nil {
		t.Fatalf("the release from pause %d = %d %s, want 202", paused.Pause.ID, status, body)
	}
	rig.reportRunningTasks()
	moveEventually(t, "the release holding "+held.pod+", with "+tree.pod+" deleted", func() bool {
		running, _ := rig.releaseNow()
		waits, listed := releaseLineNow(running, held.pod)
		done, alsoListed := releaseLineNow(running, tree.pod)
		return listed && waits.Outcome == api.ReleaseWaiting && alsoListed && done.Deleted()
	})
	standing := rig.second.sandboxNames()
	refused := rig.operatorCommand(check, legion, "project", "resume")
	if refused.code != 1 || !strings.Contains(refused.stderr, "PROJECT_RELEASING") || !strings.Contains(refused.stderr, fmt.Sprintf("project release %d runs", started.ID)) {
		t.Fatalf("legion project resume while release %d runs exited %d with stderr %q, want 1 naming the release", started.ID, refused.code, refused.stderr)
	}

	rig.restart()
	if testwait.Holds(time.Second, testwait.Poll, func() bool { return !slices.Equal(rig.second.sandboxNames(), standing) }) {
		t.Fatalf("after the restart during the release the cluster holds %v, want the %v that stood", rig.second.sandboxNames(), standing)
	}
	rig.agents.setPlan(held.key, string(held.role), idleRigPlan{})
	rig.awaitReported(rig.token(held), "")
	ran, release := rig.projectRelease(legion, "--pause", strconv.FormatInt(paused.Pause.ID, 10))
	if ran.code != 0 || release.ID != started.ID || release.FinishedAt == nil {
		t.Fatalf("the repeated legion project release exited %d with %+v (stderr %q), want 0 and release %d finished", ran.code, release, ran.stderr, started.ID)
	}
	printed := release.Result.Claims
	if len(printed) != len(before) {
		t.Fatalf("the release printed the claims %+v, want each of the %d that ran", printed, len(before))
	}

	rig.startsNothing(t, "after the release's finish", rig.kube, rig.second)
	rig.restart()
	rig.startsNothing(t, "after a restart on the cluster the release emptied", rig.kube, rig.second)
	rig.stopDaemon()
	rig.aimAt(rig.kube)
	rig.restart()
	rig.startsNothing(t, "after the start on the other cluster", rig.kube, rig.second)
	if n := rig.count(pauseRow); n != 1 {
		t.Fatalf("the operator's pause %d is open in %d rows before the resume, want one", paused.Pause.ID, n)
	}

	if resumed := rig.operatorCommand(check, legion, "project", "resume"); resumed.code != 0 {
		t.Fatalf("legion project resume exited %d with stderr %q, want 0", resumed.code, resumed.stderr)
	}
	rig.runsAgainOnce(t, releasedTokens(release), registered)
	now := m.claimsNow()
	for _, line := range printed {
		if c := now[line.Token]; c.session != line.Session || !strings.HasPrefix(c.pod, rig.kube.prefix) {
			t.Errorf("the claim %s runs on session %q in the pod %q, want session %q in the first cluster", line.Token, c.session, c.pod, line.Session)
		}
	}
	if names := rig.second.sandboxNames(); len(names) != 0 {
		t.Errorf("the emptied cluster holds %v after the resume, want none", names)
	}
}

func TestTheAgentsStoppedDuringAReleaseGetTheirTasksAgainAtTheResume(t *testing.T) {
	t.Parallel()
	const check = "agents stopped during a release"
	roles := []claim.Role{claim.RoleImplementer, claim.RoleArchitect}
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, podLoadSettle: idleRigFastPodLoadSettle, noWakeJitter: true, outboxSweep: movePoll,
		configure:     func(cfg *config.Config) { cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 1200, 1 },
		releaseTiming: projectReleaseTiming{reread: idleRigTick},
	}, idleRigSeed{name: "tree", roles: roles, plan: &idleRigPlan{TakeTurn: true}})
	legion := buildLegion(t)
	rig.launchIssues(rig.issues...)
	tree := rig.issue("tree")
	tasksSince := func(role claim.Role, prompts int) (tasks int) {
		launches := rig.tasks.launchesOf(tree.key, rig.tasks.currentAttempt(tree.key, role))
		for _, prompt := range rig.agents.prompts(tree.key, string(role))[prompts:] {
			if slices.ContainsFunc(launches, func(launch dispatch.WorkflowLaunch) bool { return launch.BindingID == prompt.Delivery }) {
				tasks++
			}
		}
		return tasks
	}
	idleRigEventually(t, "the end of each role's first turn on its task", func() bool {
		claims := rig.claimsByToken()
		return !slices.ContainsFunc(roles, func(role claim.Role) bool {
			return claims[rig.roleToken(tree, role)].LastTurnEnd == nil || tasksSince(role, 0) == 0
		})
	})
	operator := func(args ...string) {
		t.Helper()
		if ran := rig.operatorCommand(check, legion, args...); ran.code != 0 {
			t.Fatalf("legion %s exited %d with stderr %q, want 0", strings.Join(args, " "), ran.code, ran.stderr)
		}
	}

	operator("project", "pause", "--reason", "the project moves")
	rig.awaitReportsSinceLastTurn()
	if status, body := rig.api.request(http.MethodPost, api.ProjectReleaseRoute, api.ProjectReleaseRequest{Bound: "10m"}, true); status != http.StatusAccepted {
		t.Fatalf("the release of the paused project = %d %s, want 202", status, body)
	}
	idleRigEventually(t, "the release waiting for the unfinished tasks in "+tree.pod, func() bool {
		running, _ := rig.releaseNow()
		line, listed := releaseLineNow(running, tree.pod)
		return listed && line.Outcome == api.ReleaseWaiting
	})
	before, registered, prompts := rig.claimsByToken(), rig.registrations(), map[claim.Role]int{}
	var tokens []claim.Token
	for _, role := range roles {
		token := rig.roleToken(tree, role)
		tokens, prompts[role] = append(tokens, token), len(rig.agents.prompts(tree.key, string(role)))
		operator("claims", "stop", "--claim", string(token))
	}
	release, _ := rig.awaitReleaseFinished()
	if line := releaseLine(t, release, tree.pod); !line.Deleted() {
		t.Fatalf("the release's line of %s with its agents stopped is %s, want it deleted", tree.pod, lineJSON(line))
	}

	rig.restart()
	rig.startsNothing(t, "after a restart of the paused project", rig.kube)
	operator("project", "resume")
	rig.runsAgainOnce(t, tokens, registered)
	idleRigEventually(t, "the task of each stopped role given to its session again", func() bool {
		claims := rig.claimsByToken()
		return !slices.ContainsFunc(roles, func(role claim.Role) bool {
			token := rig.roleToken(tree, role)
			return claims[token].Session != before[token].Session || tasksSince(role, prompts[role]) == 0
		})
	})
}
