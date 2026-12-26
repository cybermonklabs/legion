package daemon

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const placedRevision = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"

func placedLaunch(workspace string, chose *string) taskLaunchSpec {
	placement := report.Placement{Workspace: workspace, PlaceKey: "S1-2", Repository: "acme/widgets", Revision: placedRevision}
	if workspace != "issue" {
		placement.PlaceKey += "/block-b"
	}
	return taskLaunchSpec{Task: "block-b", Placement: placement,
		Definition: dispatch.WorkflowTask{ID: "b", BlockID: "block-b", Role: "implementer", Workspace: chose}}
}

// A task's process starts where its launch binding placed it: the place Dispatch answers for the
// attempt, so a later launch of the attempt starts where the first did whatever the definition
// says. A copy of the task's own is of the task's branch, made at the binding's revision, in the
// issue whose team runs the task.
func TestATaskLaunchStartsWhereItsBindingPlacedIt(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners}
	token, err := claim.NewToken("s1", "S1-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: token, Issue: "S1-2", Tree: "S1-2", Role: claim.RoleImplementer}
	chose := func(workspace string) *string { return &workspace }
	own := func(kind runtime.PlaceKind) runtime.Place {
		return runtime.Place{Kind: kind, Task: "block-b", Branch: claim.TaskBranch("S1-2", stepplan.PlaceSlug("S1-2/block-b")), At: placedRevision}
	}
	for _, tc := range []struct {
		name   string
		launch taskLaunchSpec
		want   runtime.Place
	}{
		{"absent", placedLaunch("issue", nil), runtime.Place{Kind: runtime.PlaceIssue}},
		{"issue", placedLaunch("issue", chose("issue")), runtime.Place{Kind: runtime.PlaceIssue}},
		{"worktree", placedLaunch("worktree", chose("worktree")), own(runtime.PlaceWorktree)},
		{"pod", placedLaunch("pod", chose("pod")), own(runtime.PlacePod)},
		{"a worktree binding of a definition that says issue", placedLaunch("worktree", chose("issue")), own(runtime.PlaceWorktree)},
		{"an issue binding of a definition that says pod", placedLaunch("issue", chose("pod")), runtime.Place{Kind: runtime.PlaceIssue}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := s.SpawnSpec(withTaskLaunch(t.Context(), tc.launch), c)
			if err != nil {
				t.Fatalf("SpawnSpec: %v", err)
			}
			if spec.Place != tc.want {
				t.Fatalf("the launch's place = %+v, want %+v", spec.Place, tc.want)
			}
		})
	}
	if spec, err := s.SpawnSpec(withTaskLaunch(t.Context(), placedLaunch("elsewhere", nil)), c); err == nil {
		t.Fatalf("a binding that names no place gave the spawn spec %+v, want an error", spec.Place)
	}
	team, err := claim.NewToken("s1", "S1-9", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	taken := placedLaunch("worktree", chose("worktree"))
	taken.Outside, taken.Snapshot.Issue = true, "S1-2"
	spec, err := s.SpawnSpec(withTaskLaunch(t.Context(), taken), supervise.Claim{Token: team, Issue: "S1-9", Tree: "S1-9", Role: claim.RoleImplementer})
	if err != nil {
		t.Fatalf("SpawnSpec of a task S1-9's team took: %v", err)
	}
	if want := (runtime.Place{Kind: runtime.PlaceWorktree, Task: "block-b", Branch: claim.TaskBranch("S1-9", stepplan.PlaceSlug("S1-2/block-b")), At: placedRevision}); spec.Place != want {
		t.Fatalf("the place of a task S1-9's team took = %+v, want %+v, a copy of the team's issue it runs in", spec.Place, want)
	}
}

func TestSpawnSpecSkipsCodegraphWarmupUnlessTheIssuePodIsKnownEmpty(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const issue, pod = "S1-2", "issue-pod"
	first := supervise.Claim{
		Token: mustClaimToken(t, issue, claim.RoleArchitect), Issue: issue, Tree: issue,
		Role: claim.RoleArchitect, Generation: 1,
	}
	joiner := supervise.Claim{
		Token: mustClaimToken(t, issue, claim.RoleImplementer), Issue: issue, Tree: issue,
		Role: claim.RoleImplementer, Generation: 1,
	}
	first.Locator = &runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: first.Token, Incarnation: runtime.SandboxIncarnation(pod, first.Generation),
		Sandbox: &runtime.SandboxLocator{
			Namespace: "test", Name: "issue", PodUID: pod, Container: runtime.IssuePodContainer, Generation: first.Generation,
		},
	}
	ended := first
	ended.ProcessEnded = supervise.EndedProcess{
		At: time.Now(), Generation: first.Generation, Incarnation: first.Locator.Incarnation,
	}
	self := joiner
	selfLoc := *first.Locator
	selfLoc.Claim = self.Token
	self.Locator = &selfLoc
	unlaunched := first
	unlaunched.Locator = nil

	for _, path := range []struct {
		name    string
		context context.Context
	}{
		{"phase", t.Context()},
		{"task", withTaskLaunch(t.Context(), placedLaunch("issue", nil))},
	} {
		t.Run(path.name, func(t *testing.T) {
			for _, tc := range []struct {
				name      string
				claims    []supervise.Claim
				pod       string
				podUnread bool
				claimsErr error
				want      bool
			}{
				{name: "no issue pod", want: false},
				{name: "first launch", pod: pod, want: false},
				{name: "joins live session", claims: []supervise.Claim{first}, pod: pod, want: true},
				{name: "ended session", claims: []supervise.Claim{ended}, pod: pod, want: false},
				{name: "different pod", claims: []supervise.Claim{first}, pod: "next-pod", want: false},
				{name: "launching claim only", claims: []supervise.Claim{self}, pod: pod, want: false},
				{name: "claim with no process", claims: []supervise.Claim{unlaunched}, pod: pod, want: false},
				{name: "issue pod unreadable", podUnread: true, want: true},
				{name: "issue claims unreadable", pod: pod, claimsErr: errors.New("claims unavailable"), want: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					s := specs{
						stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners, runtimeName: "kubernetes",
						issueClaims: func(_ context.Context, key string) ([]supervise.Claim, error) {
							if key != issue {
								t.Fatalf("read the claims of %s, want %s", key, issue)
							}
							return tc.claims, tc.claimsErr
						},
						issuePod: func(string) (string, bool) { return tc.pod, !tc.podUnread },
					}
					spec, err := s.SpawnSpec(path.context, joiner)
					if err != nil {
						t.Fatal(err)
					}
					if spec.SkipCodegraphWarmup != tc.want {
						t.Errorf("SkipCodegraphWarmup = %t, want %t", spec.SkipCodegraphWarmup, tc.want)
					}
				})
			}
		})
	}
}

// The task text of a launch whose process runs in a copy of the task's own names that copy's
// branch, so the role works on the branch its process starts in; a launch whose process runs in
// the issue's copy names no such line, wherever its binding places the task.
func TestATaskInItsOwnCopyIsToldItsBranch(t *testing.T) {
	t.Parallel()
	launch := store.SavedTaskLaunch{}
	launch.Issue, launch.Task, launch.Attempt, launch.Launch = "S1-2", "block-b", "attempt-1", 1
	own := func(kind runtime.PlaceKind, branch string) runtime.Place {
		return runtime.Place{Kind: kind, Task: "block-b", Branch: branch, At: placedRevision}
	}
	for _, tc := range []struct {
		name      string
		workspace string
		place     runtime.Place
		line      string
	}{
		{name: "the issue's copy", workspace: "issue"},
		{name: "a worktree of its own", workspace: "worktree", place: own(runtime.PlaceWorktree, "legion/S1-2.b"),
			line: "Working copy: your own, on branch legion/S1-2.b; your process starts in it."},
		{name: "a pod of its own", workspace: "pod", place: own(runtime.PlacePod, "legion/S1-2.b"),
			line: "Working copy: your own, on branch legion/S1-2.b; your process starts in it."},
		{name: "the copy of the issue whose team took the task", workspace: "worktree", place: own(runtime.PlaceWorktree, "legion/S1-9.b"),
			line: "Working copy: your own, on branch legion/S1-9.b; your process starts in it."},
		{name: "a worktree binding whose process runs in the issue's copy", workspace: "worktree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			placed := placedLaunch(tc.workspace, nil)
			text := renderTaskLaunchBrief(dispatch.WorkflowSnapshot{}, dispatch.WorkflowAttempt{Definition: placed.Definition}, launch, placed.Placement, tc.place)
			var lines []string
			for _, line := range strings.Split(text, "\n") {
				if strings.HasPrefix(line, "Working copy:") {
					lines = append(lines, line)
				}
			}
			if tc.line == "" && len(lines) != 0 || tc.line != "" && (len(lines) != 1 || lines[0] != tc.line) {
				t.Fatalf("the task text's working copy lines = %q, want %q; text:\n%s", lines, tc.line, text)
			}
		})
	}
}

type placedRelaunchClient struct {
	taskConfirmationTestClient
	dispatch.RunReports
}

// ConfirmTaskLaunch answers every launch of the attempt with the first launch's place, as Dispatch's
// binding does.
func (c *placedRelaunchClient) ConfirmTaskLaunch(_ context.Context, issue, attempt string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || binding.TeamRun != c.team || binding.BindingID == "" {
		return report.Confirmation{}, &dispatch.Error{Status: 409}
	}
	return report.Confirmation{Placement: &report.Placement{Workspace: "worktree", PlaceKey: custodyTestIssue + "/build",
		Repository: "acme/widgets", Revision: placedRevision}}, nil
}

func (*placedRelaunchClient) RetireReportLaunch(context.Context, string, string, uint64) (report.Retirement, error) {
	return report.Retirement{}, nil
}

func TestARelaunchOfAPlacedTaskStartsInItsBindingsPlace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim = st.HasTaskClaim
	r.sup.deps.Specs = specs{stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &placedRelaunchClient{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	amended := "issue"
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Workspace: &amended}}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	first, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || !found || first.ProcessGeneration == 0 {
		t.Fatalf("the first launch = %+v, %t, %v, want one with a process", first, found, err)
	}
	m, unpin, exists, err := r.sup.MachineOf(ctx, first.Claim)
	if err != nil || !exists {
		t.Fatalf("the task claim's machine: %t, %v", exists, err)
	}
	defer unpin()
	loc := m.View().Claim.Locator
	if loc == nil {
		t.Fatal("the first launch left its claim with no locator")
	}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := m.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *loc, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		t.Fatalf("the death of the first launch's process: %v", err)
	}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	again, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || !found || again.Launch != first.Launch+1 {
		t.Fatalf("the launch after the death = %+v, %t, %v, want launch %d of the same attempt", again, found, err, first.Launch+1)
	}
	spawns := r.rt.CallsOf("Spawn")
	if len(spawns) != 2 {
		t.Fatalf("the death and the next launch spawned %d processes in all, want 2", len(spawns))
	}
	want := runtime.Place{Kind: runtime.PlaceWorktree, Task: "build", At: placedRevision,
		Branch: claim.TaskBranch(custodyTestIssue, stepplan.PlaceSlug(custodyTestIssue+"/build"))}
	for i, spawn := range spawns {
		if spawn.Spec.Place != want {
			t.Errorf("launch %d started at %+v, want %+v", i+1, spawn.Spec.Place, want)
		}
	}
}

const nextPlacedAttempt = "5d0d1c3e-6b55-4c7e-9f0a-2f6a0f5c1b42"

type placedAttemptsClient struct {
	taskConfirmationTestClient
	issue        string
	first, next  report.Placement
	sessions     map[string]string
	nextSessions []string
}

func (c *placedAttemptsClient) ConfirmTaskLaunch(_ context.Context, issue, attempt string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != c.issue || binding.TeamRun != c.team || binding.BindingID == "" {
		return report.Confirmation{}, &dispatch.Error{Status: 409}
	}
	c.sessions[attempt] = binding.Session
	switch attempt {
	case custodyTestAttempt:
		return report.Confirmation{Placement: &c.first}, nil
	case nextPlacedAttempt:
		c.nextSessions = append(c.nextSessions, binding.Session)
		return report.Confirmation{Placement: &c.next}, nil
	}
	return report.Confirmation{}, &dispatch.Error{Status: 409}
}

type editedOutsidePlacementClient struct {
	placedAttemptsClient
	dispatch.RunReports
	dispatch.TaskPlanClient
	teamSnapshot dispatch.WorkflowSnapshot
}

func (c *editedOutsidePlacementClient) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != c.teamSnapshot.Issue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("unexpected snapshot of %s", issue)
	}
	return c.teamSnapshot, nil
}

func (*editedOutsidePlacementClient) RetireReportLaunch(context.Context, string, string, uint64) (report.Retirement, error) {
	return report.Retirement{}, nil
}

func TestTakenTaskRelaunchKeepsItsCopyButTheNewAttemptCannotStartAnUnsupportedPod(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const source, teamIssue, repo = "SOURCE-210", custodyTestIssue, "acme/widgets"
	st := taskCustodyTestStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, teamIssue); err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, teamIssue, "@plan", 5)
	if err != nil {
		t.Fatal(err)
	}
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim = st.HasTaskClaim
	r.sup.deps.Runtime = &outsideScopeFixture{Runtime: r.rt, prove: func(context.Context, runtime.Locator, uint64) error { return nil }}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Specs = specs{stateDir: t.TempDir(), project: r.project, prompts: composer, appOwners: noAppOwners, runtimeName: "tmux"}
	worktree, pod := "worktree", "pod"
	first := report.Placement{Workspace: worktree, PlaceKey: source + "/build", Repository: repo, Revision: placedRevision}
	next := first
	next.Workspace = pod
	client := &editedOutsidePlacementClient{
		placedAttemptsClient: placedAttemptsClient{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun},
			issue: source, first: first, next: next, sessions: map[string]string{}},
		teamSnapshot: dispatch.WorkflowSnapshot{Issue: teamIssue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
			PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Attempt: "plan-attempt", TeamRun: take.TeamRun},
			Attempts: []dispatch.WorkflowAttempt{{ID: "plan-attempt", TaskKey: "@plan", TeamRun: take.TeamRun,
				TeamProject: "LEGION", TeamIssue: teamIssue, Current: true}}},
	}
	github := newNamedGitHub(t, map[string]string{repo: repo + "@main"})
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)}
	definition := dispatch.WorkflowTask{ID: "build", Role: "implementer", Workspace: &worktree}
	a := dispatch.WorkflowAttempt{ID: custodyTestAttempt, Task: "build", TaskKey: "build", TeamRun: take.TeamRun,
		TeamProject: "LEGION", TeamIssue: teamIssue, Current: true, Definition: definition}
	slot := dispatch.WorkflowTaskSlot{ID: "build", Key: "build", TeamRun: take.TeamRun, Attempt: a.ID, LaunchReady: true, ReadinessRevision: 6}
	snapshot := dispatch.WorkflowSnapshot{Issue: source, Project: "SOURCE", Open: true, Repository: new(repo),
		Plan: &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{definition}}, Attempts: []dispatch.WorkflowAttempt{a}}
	if err := w.applyOutsideTask(ctx, snapshot, slot, a, client); err != nil {
		t.Fatal(err)
	}
	stop := func(number uint64) {
		t.Helper()
		launched, found, err := st.LatestTaskLaunch(ctx, source, slot.Key, a.ID)
		if err != nil || !found || launched.Launch != number || launched.ProcessLocator == nil {
			t.Fatalf("launch %d of the taken attempt = %+v, found %t, err %v", number, launched, found, err)
		}
		m, unpin, exists, err := r.sup.MachineOf(ctx, launched.Claim)
		if err != nil || !exists {
			t.Fatalf("read the claim for launch %d: found %t, err %v", number, exists, err)
		}
		defer unpin()
		r.rt.ScriptProbeOf(launched.Claim, fake.ProbeResult{Kind: runtime.Gone})
		if err := m.StopTaskProcess(ctx, launched.ProcessGeneration); err != nil {
			t.Fatal(err)
		}
		a.Launches = append(a.Launches, dispatch.WorkflowLaunch{Number: number, Placement: &first})
	}
	stop(1)
	snapshot.Plan.Tasks[0].Workspace = &pod
	snapshot.Attempts[0] = a
	if err := w.applyOutsideTask(ctx, snapshot, slot, a, client); err != nil {
		t.Fatalf("relaunch after the source plan edit: %v", err)
	}
	starts := r.rt.CallsOf("Spawn")
	if len(starts) != 2 || starts[0].Spec.Place.Kind != runtime.PlaceWorktree || starts[1].Spec.Place != starts[0].Spec.Place {
		t.Fatalf("the original attempt and its relaunch started at %+v, want both in the same worktree", starts)
	}
	stop(2)
	fix := a
	a.Current = false
	fix.ID, fix.Previous, fix.Launches, fix.Definition = nextPlacedAttempt, a.ID, nil, snapshot.Plan.Tasks[0]
	snapshot.Attempts = []dispatch.WorkflowAttempt{a, fix}
	slot.Attempt, slot.ReadinessRevision = fix.ID, 7
	err = w.applyOutsideTask(ctx, snapshot, slot, fix, client)
	if starts := r.rt.CallsOf("Spawn"); len(starts) == 3 {
		spec := starts[2].Spec
		actual, observed, issueDir := tmuxForTakenPlacement(t, r.project, teamIssue, ghrepo.MustParse(repo), r.sup.deps.Conns)
		if _, err := actual.Spawn(ctx, spec); err != nil {
			t.Fatalf("the daemon attempted the unsupported spawn %+v; the tmux runtime then returned %v", spec.Place, err)
		}
		cwd := testwait.Until(t, "the amended attempt's pane directory", func() (string, bool) {
			got, err := os.ReadFile(observed)
			return strings.TrimSpace(string(got)), err == nil && len(got) > 0
		})
		t.Fatalf("the new %s binding started a tmux pane in %s (issue copy: %s); want the attempt refused", spec.Place.Kind, cwd, issueDir)
	}
	if len(r.rt.CallsOf("Spawn")) != 2 || err == nil || !strings.Contains(err.Error(), "runs no pods") {
		t.Fatalf("the amended pod attempt returned %v with %d starts in all, want refusal without a third start", err, len(r.rt.CallsOf("Spawn")))
	}
}

// A task's next attempt that its binding places elsewhere than the live session of its claim does
// not run in that session: the session's process ends, and the attempt starts in its own place. A
// next attempt in the same place goes to the live session, as before. A task another issue's team
// took ends its session's process through the end path of such a task, which proves the process
// scope ended.
func TestANextAttemptInAnotherPlaceStartsThereAndNotInTheLiveSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		workspace     string
		taken         bool
		architectSlot bool
		stopFailure   string
		spawns        int
	}{
		{name: "moved to the issue's copy", workspace: "issue", spawns: 2},
		{name: "kept in the task's own copy", workspace: "worktree", spawns: 1},
		{name: "taken by another issue's team and moved to the issue's copy", workspace: "issue", taken: true, spawns: 2},
		{name: "taken task retries a failed scope stop", workspace: "issue", taken: true, stopFailure: "scope", spawns: 2},
		{name: "taken task retries a failed process probe after the scope stopped", workspace: "issue", taken: true, stopFailure: "probe", spawns: 2},
		{name: "implementer in the architect slot stays in its pod", workspace: "pod", architectSlot: true, spawns: 1},
		{name: "implementer in the architect slot moves from its pod", workspace: "issue", architectSlot: true, spawns: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatalf("compose the shipped prompts: %v", err)
			}
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim = st.HasTaskClaim
			r.sup.deps.Specs = specs{stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners}
			issue, teamIssue, takeKey := custodyTestIssue, "", "build"
			stopErr := errors.New("injected stop read failure")
			var proved []uint64
			if tc.taken {
				issue, teamIssue, takeKey = "LEGION-210", custodyTestIssue, "@plan"
				if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, teamIssue); err != nil {
					t.Fatal(err)
				}
				r.sup.deps.Runtime = &outsideScopeFixture{Runtime: r.rt, prove: func(_ context.Context, loc runtime.Locator, generation uint64) error {
					proved = append(proved, generation)
					if tc.stopFailure == "scope" && len(proved) == 1 {
						return stopErr
					}
					if tc.stopFailure == "probe" && len(proved) == 1 {
						r.rt.ScriptProbeOf(loc.Claim, fake.ProbeResult{Err: stopErr})
					}
					return nil
				}}
			}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, takeKey, 5)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.taken {
				if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
					t.Fatal(err)
				}
			}
			next := report.Placement{Workspace: tc.workspace, PlaceKey: issue, Repository: "acme/widgets", Revision: placedRevision}
			if tc.workspace != "issue" {
				next.PlaceKey += "/build"
			}
			own := "worktree"
			agent := ""
			if tc.architectSlot {
				own, agent = "pod", "architect"
			}
			firstPlacement := report.Placement{Workspace: own, PlaceKey: issue + "/build", Repository: "acme/widgets", Revision: placedRevision}
			client := &placedAttemptsClient{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun}, issue: issue,
				first: firstPlacement, next: next, sessions: map[string]string{}}
			logs := &syncBuffer{}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
				outbox: &outbox{supervisor: r.sup}, log: slog.New(slog.NewJSONHandler(logs, nil))}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			launch := func(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt) error {
				if tc.taken {
					return w.runSelectedTask(ctx, client, snapshot, slot, attempt)
				}
				return w.launchSelectedTask(ctx, snapshot, slot)
			}
			var repository *string
			if !tc.taken {
				repository = new("acme/widgets")
			}
			first := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, TeamIssue: teamIssue, Current: true,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: agent, Workspace: &own}}
			if err := launch(dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Repository: repository, Open: true, Attempts: []dispatch.WorkflowAttempt{first}}, first); err != nil {
				t.Fatal(err)
			}
			launched, found, err := st.LatestTaskLaunch(ctx, issue, "build", custodyTestAttempt)
			if err != nil || !found || launched.ProcessGeneration == 0 {
				t.Fatalf("the first attempt's launch = %+v, %t, %v, want one with a process", launched, found, err)
			}
			m, unpin, exists, err := r.sup.MachineOf(ctx, launched.Claim)
			if err != nil || !exists {
				t.Fatalf("the task claim's machine: %t, %v", exists, err)
			}
			defer unpin()
			r.conns.Register(launched.Claim, fake.NewConn())
			r.sayReady(launched.Claim, m)
			live := m.View().Claim
			if live.State != supervise.StateReady || live.Session == "" {
				t.Fatalf("the first attempt's claim is %s with session %q, want a ready live session", live.State, live.Session)
			}
			if tc.architectSlot {
				starts := r.rt.CallsOf("Spawn")
				if len(starts) != 1 || starts[0].Spec.Place.Kind != runtime.PlacePod {
					t.Fatalf("initial process starts = %+v, want one in its pod", starts)
				}
				branch := starts[0].Spec.Place.Branch
				if err := launch(dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Repository: repository, Open: true, Attempts: []dispatch.WorkflowAttempt{first}}, first); err != nil {
					t.Fatal(err)
				}
				if pending := m.View().Claim.Pending; pending == nil || !strings.Contains(pending.Task, "Working copy: your own, on branch "+branch+";") {
					t.Errorf("first delivery = %+v, want working copy %s of the process in its pod", pending, branch)
				}
				if recorded := logs.String(); !strings.Contains(recorded, `"copy":"`+branch+`"`) {
					t.Errorf("first delivery record = %s, want copy %s of the process in its pod", recorded, branch)
				}
				if err := m.DropTaskDelivery(ctx, launched.TaskLaunch); err != nil {
					t.Fatal(err)
				}
			}

			first.Current = false
			first.Launches = []dispatch.WorkflowLaunch{{Number: launched.Launch, Session: live.Session, Placement: &firstPlacement}}
			workspace := tc.workspace
			nextAttempt := dispatch.WorkflowAttempt{ID: nextPlacedAttempt, TaskKey: "build", TeamRun: take.TeamRun, TeamIssue: teamIssue, Current: true, Previous: custodyTestAttempt,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: agent, Workspace: &workspace}}
			slot.Attempt, slot.ReadinessRevision = nextPlacedAttempt, 7
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Repository: repository, Open: true,
				Attempts: []dispatch.WorkflowAttempt{first, nextAttempt}}
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if tc.stopFailure != "" {
				if err := launch(snapshot, nextAttempt); !errors.Is(err, stopErr) {
					t.Fatalf("attempt to move after the injected failure returned %v, want %v", err, stopErr)
				}
				old, found, err := st.LatestTaskLaunch(ctx, issue, "build", custodyTestAttempt)
				if err != nil || !found || old.EndedAt != nil {
					t.Errorf("old launch ended at %v, found %t, error %v; want it discoverable until both stops succeed", old.EndedAt, found, err)
				}
				current := m.View().Claim
				if current.Generation != live.Generation || current.State != supervise.StateReady || !current.ProcessEndedAt().IsZero() || len(client.nextSessions) != 0 {
					t.Fatalf("failed stop left generation %d, state %s, end %v, next confirmations %q; want generation %d still ready and no confirmation",
						current.Generation, current.State, current.ProcessEndedAt(), client.nextSessions, live.Generation)
				}
			}
			if err := launch(snapshot, nextAttempt); err != nil {
				t.Fatal(err)
			}
			if tc.stopFailure != "" && (len(client.nextSessions) == 0 || slices.ContainsFunc(client.nextSessions, func(session string) bool { return session != "" })) {
				t.Errorf("confirmation sessions after retry = %q, want confirmation without the stopped session %q", client.nextSessions, live.Session)
			}
			starts := append(r.rt.CallsOf("Spawn"), r.rt.CallsOf("Resume")...)
			if len(starts) != tc.spawns {
				t.Fatalf("the two attempts started %d processes, want %d; the next attempt was bound to session %q",
					len(starts), tc.spawns, client.sessions[nextPlacedAttempt])
			}
			if tc.spawns == 1 {
				if client.sessions[nextPlacedAttempt] != live.Session {
					t.Errorf("the next attempt in the same place was bound to session %q, want the live %q", client.sessions[nextPlacedAttempt], live.Session)
				}
				branch := starts[0].Spec.Place.Branch
				line := "Working copy: your own, on branch " + branch + "; your process starts in it."
				if pending := m.View().Claim.Pending; pending == nil || !strings.Contains(pending.Task, line) {
					t.Errorf("the next attempt's task text is %+v, want the line %q of the copy its session runs in", pending, line)
				}
				recorded := logs.String()
				if !slices.ContainsFunc(strings.Split(recorded, "\n"), func(entry string) bool {
					return strings.Contains(entry, `"attempt":"`+nextPlacedAttempt+`"`) && strings.Contains(entry, `"copy":"`+branch+`"`)
				}) {
					t.Errorf("the daemon's record of the launch is %q, want the copy %s it ran in", recorded, branch)
				}
				return
			}
			if got := starts[1].Spec.Place; got.Kind != runtime.PlaceIssue {
				t.Errorf("the next attempt started at %+v, want the issue's copy", got)
			}
			if client.sessions[nextPlacedAttempt] != "" {
				t.Errorf("the next attempt was bound to session %q, want no session of the first attempt's place", client.sessions[nextPlacedAttempt])
			}
			ended, found, err := st.LatestTaskLaunch(ctx, issue, "build", custodyTestAttempt)
			if err != nil || !found || ended.EndedAt == nil {
				t.Errorf("the first attempt's launch = %+v, %t, %v, want it ended", ended, found, err)
			}
			if tc.taken {
				want := 1
				if tc.stopFailure != "" {
					want++
				}
				if len(proved) != want || slices.ContainsFunc(proved, func(generation uint64) bool { return generation != live.Generation }) {
					t.Errorf("scope stops for generations %v, want %d for generation %d", proved, want, live.Generation)
				}
			}
		})
	}
}

func TestANextAttemptInTheSameCopyDoesNotReuseASessionInAnotherRepository(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store, r.sup.deps.TaskClaim = st, st, st.HasTaskClaim
	r.sup.deps.Specs = specs{stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	firstPlace := report.Placement{Workspace: "worktree", PlaceKey: custodyTestIssue + "/build",
		Repository: "acme/widgets", Revision: placedRevision}
	nextPlace := firstPlace
	nextPlace.Repository = "acme/other"
	client := &placedAttemptsClient{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun},
		issue: custodyTestIssue, first: firstPlace, next: nextPlace, sessions: map[string]string{}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: r.sup}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	first := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Workspace: &firstPlace.Workspace, Repository: firstPlace.Repository}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{first}}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	saved, found, err := st.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, first.ID)
	if err != nil || !found || saved.ProcessGeneration == 0 {
		t.Fatalf("first launch = %+v, found %t, error %v; want a bound process", saved, found, err)
	}
	m, unpin, exists, err := r.sup.MachineOf(ctx, saved.Claim)
	if err != nil || !exists {
		t.Fatalf("first claim exists = %t, error %v", exists, err)
	}
	defer unpin()
	r.conns.Register(saved.Claim, fake.NewConn())
	r.sayReady(saved.Claim, m)
	live := m.View().Claim
	if live.State != supervise.StateReady || live.Session == "" {
		t.Fatalf("first claim state = %s, session = %q; want a ready live session", live.State, live.Session)
	}
	first.Current = false
	first.Launches = []dispatch.WorkflowLaunch{{Number: saved.Launch, Session: live.Session, Placement: &firstPlace}}
	next := dispatch.WorkflowAttempt{ID: nextPlacedAttempt, TaskKey: slot.Key, TeamRun: take.TeamRun, Previous: first.ID, Current: true,
		Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Workspace: &nextPlace.Workspace, Repository: nextPlace.Repository}}
	slot.Attempt, slot.ReadinessRevision = next.ID, 7
	snapshot.Attempts = []dispatch.WorkflowAttempt{first, next}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if len(client.nextSessions) == 0 || slices.ContainsFunc(client.nextSessions, func(session string) bool { return session != "" }) {
		t.Fatalf("next launch confirmations = %q; want confirmation without the live session in %s", client.nextSessions, firstPlace.Repository)
	}
}

const earlierArchitectAttempt = "1c9a8f3b-2d47-4a16-8f0e-7b5c3d9a1e60"

type architectPlacedClient struct {
	taskConfirmationTestClient
	dispatch.RunReports
	placement report.Placement
	sessions  map[string]string
}

func (c *architectPlacedClient) ConfirmTaskLaunch(_ context.Context, issue, attempt string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || binding.TeamRun != c.team || binding.BindingID == "" {
		return report.Confirmation{}, &dispatch.Error{Status: 409}
	}
	c.sessions[attempt] = binding.Session
	placement := c.placement
	return report.Confirmation{Placement: &placement}, nil
}

func (*architectPlacedClient) RetireReportLaunch(context.Context, string, string, uint64) (report.Retirement, error) {
	return report.Retirement{}, nil
}

// A task the owner or an architect owns takes the architect's claim, so a binding that places it in
// a copy of its own does not move it: with that claim's session live the task runs in it, in the
// issue's copy, whether or not that session already carries a task launch of its own. Its text
// names no working copy of the task's own, and the daemon's record names the copy it ran in.
func TestAPlacedTaskTheOwnerOwnsRunsInTheArchitectsLiveSession(t *testing.T) {
	t.Parallel()
	const repository = "acme/widgets"
	for _, tc := range []struct {
		name    string
		agent   string
		earlier bool
	}{
		{name: "owner reuses a session carrying no task launch", agent: "owner"},
		{name: "owner reuses a session carrying an earlier task", agent: "owner", earlier: true},
		{name: "implementer names a live architect carrying no task launch", agent: "architect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatalf("compose the shipped prompts: %v", err)
			}
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim = st.HasTaskClaim
			r.sup.deps.Specs = specs{stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners,
				repository: func(context.Context, string) (launchRepository, error) {
					return launchRepository{Repo: ghrepo.MustParse(repository), DefaultBranch: "main"}, nil
				}}
			owner, err := claim.NewToken(r.project, custodyTestIssue, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			lifetime, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: owner, Project: r.project, Issue: custodyTestIssue,
				Tree: custodyTestIssue, TreeEpoch: lifetime.Epoch, Role: claim.RoleArchitect, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			r.conns.Register(owner, fake.NewConn())
			if err := m.Handle(ctx, supervise.RequestSpawn{Claim: owner}); err != nil {
				t.Fatal(err)
			}
			starts := r.rt.CallsOf("Spawn")
			if len(starts) != 1 || starts[0].Spec.Place.OwnCopy() {
				t.Fatalf("the architect did not start in the issue copy: %+v", starts)
			}
			r.sayReady(owner, m)
			live := m.View().Claim
			if live.State != supervise.StateReady || live.Session == "" {
				t.Fatalf("the architect is %s in session %q, want a ready live session", live.State, live.Session)
			}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			worktree := "worktree"
			attempts := []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: tc.agent, Repository: repository, Workspace: &worktree}}}
			if tc.earlier {
				earlier, err := st.ReserveTaskTake(ctx, custodyTestIssue, "plan", 4)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.RecordTaskTake(ctx, earlier, earlierArchitectAttempt); err != nil {
					t.Fatal(err)
				}
				saved, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "plan",
					Attempt: earlierArchitectAttempt, Launch: 1}, earlier.TeamRun, owner)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.RecordTaskSession(ctx, saved, live.Session); err != nil {
					t.Fatal(err)
				}
				if err := st.BindTaskProcess(ctx, saved, live.Generation); err != nil {
					t.Fatal(err)
				}
				attempts = append(attempts, dispatch.WorkflowAttempt{ID: earlierArchitectAttempt, TaskKey: "plan", TeamRun: earlier.TeamRun, Current: true,
					Definition: dispatch.WorkflowTask{ID: "plan", Role: "architect"},
					Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: live.Session,
						Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repository}}},
					Report: &report.Receipt{ID: "plan-report", Issue: custodyTestIssue, Run: earlierArchitectAttempt, Launch: 1,
						Session: live.Session, Status: report.Accepted}})
			}
			client := &architectPlacedClient{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun},
				placement: report.Placement{Workspace: "worktree", PlaceKey: custodyTestIssue + "/build",
					Repository: repository, Revision: placedRevision}, sessions: map[string]string{}}
			logs := &syncBuffer{}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
				outbox: &outbox{supervisor: r.sup}, log: slog.New(slog.NewJSONHandler(logs, nil))}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			if err := w.launchSelectedTask(ctx, dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
				Attempts: attempts}, slot); err != nil {
				t.Fatal(err)
			}
			launched, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
			if err != nil || !found || launched.Claim != owner || launched.Session != live.Session {
				t.Fatalf("the launch = %+v, %t, %v, want the architect's claim %s bound to its live session %s",
					launched, found, err, owner, live.Session)
			}
			if starts := append(r.rt.CallsOf("Spawn"), r.rt.CallsOf("Resume")...); len(starts) != 1 {
				t.Fatalf("the placed task started %d processes in all, want only the architect's own", len(starts))
			}
			now := m.View().Claim
			if now.Generation != live.Generation || !now.ProcessEndedAt().IsZero() {
				t.Fatalf("the architect's process is generation %d ended at %s, want its live generation %d running",
					now.Generation, now.ProcessEndedAt(), live.Generation)
			}
			if client.sessions[custodyTestAttempt] != live.Session {
				t.Errorf("the launch was bound to session %q, want the architect's live %q", client.sessions[custodyTestAttempt], live.Session)
			}
			pending := now.Pending
			if pending == nil || pending.TaskLaunch == nil || *pending.TaskLaunch != launched.TaskLaunch {
				t.Fatalf("the architect's claim holds the delivery %+v, want the task's own", pending)
			}
			for _, line := range strings.Split(pending.Task, "\n") {
				if strings.HasPrefix(line, "Working copy:") {
					t.Errorf("the task text names %q, want no copy of the task's own: the task runs in the issue's copy", line)
				}
			}
			if recorded := logs.String(); !strings.Contains(recorded, taskLaunchDeliveredLine) ||
				!strings.Contains(recorded, `"copy":"issue"`) || !strings.Contains(recorded, `"session":"`+live.Session+`"`) {
				t.Errorf("the daemon's record of the launch is %q, want a line naming the issue's copy and the session %s", recorded, live.Session)
			}
		})
	}
}

func TestAPlacedTaskDoesNotBindAnArchitectWithNoRecordedRepository(t *testing.T) {
	t.Parallel()
	t.Run("repository known before confirmation", func(t *testing.T) {
		t.Parallel()
		checkPlacedTaskDoesNotBindArchitect(t, "acme/widgets")
	})
	t.Run("repository learned from confirmation", func(t *testing.T) {
		t.Parallel()
		checkPlacedTaskDoesNotBindArchitect(t, "")
	})
}

func checkPlacedTaskDoesNotBindArchitect(t *testing.T, requestedRepository string) {
	t.Helper()
	ctx := t.Context()
	const repository = "acme/widgets"
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim = st.HasTaskClaim
	owner, err := claim.NewToken(r.project, custodyTestIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	lifetime, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	const session = "legacy-architect-session"
	if _, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{
		Token: owner, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue, TreeEpoch: lifetime.Epoch,
		Role: claim.RoleArchitect, State: supervise.StateReady, Session: session, Generation: 2,
		Locator: &runtime.Locator{Claim: owner, Incarnation: "legacy-architect-process"},
	}); err != nil {
		t.Fatal(err)
	}
	r.conns.Register(owner, fake.NewConn())
	r.rt.ScriptProbeOf(owner, fake.ProbeResult{Kind: runtime.Gone})
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	placement := report.Placement{Workspace: "worktree", PlaceKey: custodyTestIssue + "/build",
		Repository: repository, Revision: placedRevision}
	client := &architectPlacedClient{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun},
		placement: placement, sessions: map[string]string{}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: r.sup}}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner", Repository: requestedRepository, Workspace: &placement.Workspace}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	err = w.launchSelectedTask(ctx, dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{attempt}}, slot)
	if got, attempted := client.sessions[custodyTestAttempt]; !attempted || got != "" {
		t.Fatalf("confirmation used session %q, attempted %t, launch returned %v; want a fresh launch", got, attempted, err)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// One team that takes a task of one id from two issues works in two copies: Dispatch binds each
// placement to a place key of its own, and the place names the branch of the copy and the
// directory that branch takes, so neither team's work lands in the other's copy. A place key that
// is already a task branch of the issue, which the import of a legacy run binds its launches to,
// names that branch, so such a run goes on in the copy that holds its work.
func TestOneTeamTakingOneTaskIDFromTwoIssuesWorksInTwoCopies(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners}
	team, err := workspace.Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "S1-9")
	if err != nil {
		t.Fatal(err)
	}
	worktree := "worktree"
	branches, copies := map[string]string{}, map[string]string{}
	for _, tc := range []struct {
		name     string
		source   string
		placeKey string
		branch   string
	}{
		{name: "taken from S1-2", source: "S1-2", placeKey: "S1-2/build"},
		{name: "taken from S1-3", source: "S1-3", placeKey: "S1-3/build"},
		{name: "imported on the branch it holds", source: "S1-9", placeKey: "legion/S1-9.build", branch: "legion/S1-9.build"},
	} {
		sum := sha256.Sum256([]byte(tc.source + "/build/task-x"))
		token, err := claim.AgentToken("s1", "S1-9", claim.Agent(fmt.Sprintf("task-%x", sum[:12])))
		if err != nil {
			t.Fatal(err)
		}
		launch := taskLaunchSpec{Task: "build", Outside: tc.source != "S1-9", Snapshot: dispatch.WorkflowSnapshot{Issue: tc.source},
			Placement:  report.Placement{Workspace: worktree, PlaceKey: tc.placeKey, Repository: "acme/widgets", Revision: placedRevision},
			Definition: dispatch.WorkflowTask{ID: "build", BlockID: "build", Role: "implementer", Workspace: &worktree}}
		spec, err := s.SpawnSpec(withTaskLaunch(t.Context(), launch), supervise.Claim{Token: token, Issue: "S1-9", Tree: "S1-9", Role: claim.RoleImplementer})
		if err != nil {
			t.Fatalf("SpawnSpec of the task %s: %v", tc.name, err)
		}
		if tc.branch != "" && spec.Place.Branch != tc.branch {
			t.Errorf("the task %s runs on branch %s, want %s, the branch its launch binding names", tc.name, spec.Place.Branch, tc.branch)
		}
		made, err := workspace.TaskLocation(team, spec.Place.Branch)
		if err != nil {
			t.Fatalf("the working copy of %s, the branch of the task %s: %v", spec.Place.Branch, tc.name, err)
		}
		branches[tc.name], copies[tc.name] = spec.Place.Branch, made.Dir
	}
	for _, one := range []string{"taken from S1-2", "taken from S1-3"} {
		for _, other := range []string{"taken from S1-3", "imported on the branch it holds"} {
			if one == other {
				continue
			}
			if branches[one] == branches[other] {
				t.Errorf("the task build %s and %s both run on branch %s, want a branch each", one, other, branches[one])
			}
			if copies[one] == copies[other] {
				t.Errorf("the task build %s and %s both run in %s, want a working copy each", one, other, copies[one])
			}
		}
	}
}
