package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
		return runtime.Place{Kind: kind, Task: "block-b", Branch: "legion/S1-2.b", At: placedRevision}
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
	if want := (runtime.Place{Kind: runtime.PlaceWorktree, Task: "block-b", Branch: "legion/S1-9.b", At: placedRevision}); spec.Place != want {
		t.Fatalf("the place of a task S1-9's team took = %+v, want %+v, a copy of the team's issue it runs in", spec.Place, want)
	}
}

func TestSpawnSpecJoinsOnlyALiveClaimInTheIssueCopy(t *testing.T) {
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
	worktree := first
	worktree.SessionRun.ProcessOwnCopy = true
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
				name   string
				claims []supervise.Claim
				pod    string
				want   bool
			}{
				{"first launch", nil, pod, false},
				{"joins live session", []supervise.Claim{first}, pod, true},
				{"ended session", []supervise.Claim{ended}, pod, false},
				{"worktree in the issue pod", []supervise.Claim{worktree}, pod, false},
				{"different pod", []supervise.Claim{first}, "next-pod", false},
				{"launching claim only", []supervise.Claim{self}, pod, false},
				{"claim with no process", []supervise.Claim{unlaunched}, pod, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					s := specs{
						stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners, runtimeName: "kubernetes",
						issueClaims: func(_ context.Context, key string) ([]supervise.Claim, error) {
							if key != issue {
								t.Fatalf("read the claims of %s, want %s", key, issue)
							}
							return tc.claims, nil
						},
						issuePod: func(string) (string, bool) { return tc.pod, true },
					}
					spec, err := s.SpawnSpec(path.context, joiner)
					if err != nil {
						t.Fatal(err)
					}
					if spec.JoinsIssueCopy != tc.want {
						t.Errorf("JoinsIssueCopy = %t, want %t", spec.JoinsIssueCopy, tc.want)
					}
				})
			}
		})
	}
}

func TestATaskInItsOwnCopyIsToldItsBranch(t *testing.T) {
	t.Parallel()
	launch := store.SavedTaskLaunch{}
	launch.Issue, launch.Task, launch.Attempt, launch.Launch = "S1-2", "block-b", "attempt-1", 1
	for _, tc := range []struct {
		workspace string
		team      string
		line      string
	}{
		{"issue", "", ""},
		{"worktree", "", "Working copy: your own, on branch legion/S1-2.b; your process starts in it."},
		{"pod", "", "Working copy: your own, on branch legion/S1-2.b; your process starts in it."},
		{"worktree", "S1-9", "Working copy: your own, on branch legion/S1-9.b; your process starts in it."},
	} {
		t.Run(tc.workspace+tc.team, func(t *testing.T) {
			placed := placedLaunch(tc.workspace, nil)
			text := renderTaskLaunchBrief(dispatch.WorkflowSnapshot{}, dispatch.WorkflowAttempt{Definition: placed.Definition, TeamIssue: tc.team}, launch, placed.Placement)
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
	w := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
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
	saved, ok, err := st.ReadClaim(ctx, first.Claim)
	if err != nil || !ok || !saved.SessionRun.ProcessOwnCopy {
		t.Fatalf("the first claim's own-copy process marker = %t, found %t, error %v; want true",
			saved.SessionRun.ProcessOwnCopy, ok, err)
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
	want := runtime.Place{Kind: runtime.PlaceWorktree, Task: "build", Branch: "legion/" + custodyTestIssue + ".build", At: placedRevision}
	for i, spawn := range spawns {
		if spawn.Spec.Place != want {
			t.Errorf("launch %d started at %+v, want %+v", i+1, spawn.Spec.Place, want)
		}
	}
}

const nextPlacedAttempt = "5d0d1c3e-6b55-4c7e-9f0a-2f6a0f5c1b42"

type placedAttemptsClient struct {
	taskConfirmationTestClient
	issue    string
	next     report.Placement
	sessions map[string]string
}

func (c *placedAttemptsClient) ConfirmTaskLaunch(_ context.Context, issue, attempt string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != c.issue || binding.TeamRun != c.team || binding.BindingID == "" {
		return report.Confirmation{}, &dispatch.Error{Status: 409}
	}
	c.sessions[attempt] = binding.Session
	switch attempt {
	case custodyTestAttempt:
		return report.Confirmation{Placement: &report.Placement{Workspace: "worktree", PlaceKey: c.issue + "/build",
			Repository: "acme/widgets", Revision: placedRevision}}, nil
	case nextPlacedAttempt:
		return report.Confirmation{Placement: &c.next}, nil
	}
	return report.Confirmation{}, &dispatch.Error{Status: 409}
}

// A task's next attempt that its binding places elsewhere than the live session of its claim does
// not run in that session: the session's process ends, and the attempt starts in its own place. A
// next attempt in the same place goes to the live session, as before. A task another issue's team
// took ends its session's process through the end path of such a task, which proves the process
// scope ended.
func TestANextAttemptInAnotherPlaceStartsThereAndNotInTheLiveSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		workspace string
		taken     bool
		spawns    int
	}{
		{name: "moved to the issue's copy", workspace: "issue", spawns: 2},
		{name: "kept in the task's own copy", workspace: "worktree", spawns: 1},
		{name: "taken by another issue's team and moved to the issue's copy", workspace: "issue", taken: true, spawns: 2},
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
			var proved []uint64
			if tc.taken {
				issue, teamIssue, takeKey = "LEGION-210", custodyTestIssue, "@plan"
				if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, teamIssue); err != nil {
					t.Fatal(err)
				}
				r.sup.deps.Runtime = &outsideScopeFixture{Runtime: r.rt, prove: func(_ context.Context, _ runtime.Locator, generation uint64) error {
					proved = append(proved, generation)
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
			client := &placedAttemptsClient{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun}, issue: issue, next: next, sessions: map[string]string{}}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			launch := func(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt) error {
				if tc.taken {
					return w.runSelectedTask(ctx, client, snapshot, slot, attempt)
				}
				return w.launchSelectedTask(ctx, snapshot, slot)
			}
			own := "worktree"
			first := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, TeamIssue: teamIssue, Current: true,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Workspace: &own}}
			if err := launch(dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{first}}, first); err != nil {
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

			first.Current = false
			first.Launches = []dispatch.WorkflowLaunch{{Number: launched.Launch, Session: live.Session, Placement: &report.Placement{
				Workspace: "worktree", PlaceKey: issue + "/build", Repository: "acme/widgets", Revision: placedRevision}}}
			workspace := tc.workspace
			nextAttempt := dispatch.WorkflowAttempt{ID: nextPlacedAttempt, TaskKey: "build", TeamRun: take.TeamRun, TeamIssue: teamIssue, Current: true, Previous: custodyTestAttempt,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Workspace: &workspace}}
			slot.Attempt, slot.ReadinessRevision = nextPlacedAttempt, 7
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if err := launch(dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true,
				Attempts: []dispatch.WorkflowAttempt{first, nextAttempt}}, nextAttempt); err != nil {
				t.Fatal(err)
			}
			// The claim keeps its session when its process ends, so the next attempt's process resumes
			// that session in the attempt's own place.
			starts := append(r.rt.CallsOf("Spawn"), r.rt.CallsOf("Resume")...)
			if len(starts) != tc.spawns {
				t.Fatalf("the two attempts started %d processes, want %d; the next attempt was bound to session %q",
					len(starts), tc.spawns, client.sessions[nextPlacedAttempt])
			}
			if tc.spawns == 1 {
				if client.sessions[nextPlacedAttempt] != live.Session {
					t.Errorf("the next attempt in the same place was bound to session %q, want the live %q", client.sessions[nextPlacedAttempt], live.Session)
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
			if tc.taken && (len(proved) != 1 || proved[0] != live.Generation) {
				t.Errorf("the taken task's process scope was proved ended for generations %v, want once for %d", proved, live.Generation)
			}
		})
	}
}
