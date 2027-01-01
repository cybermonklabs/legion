package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const unsentTaskReadyHold = 10 * time.Second

// TestAnArchitectReleasedBeforeItsImportedTaskIsSentStartsOnceAfterTheMoveBack: the import of a root
// architect's retained task starts the architect's task process, and the project release begins
// while that process has registered and has not yet said it is ready. The task launch is bound to
// the process, and the daemon has not sent the task. The rig holds the process's readiness for at
// most unsentTaskReadyHold and lets it go once the release is recorded. After the project moves back
// to its first cluster, the release's forecast says the boot starts the architect, and the boot
// starts it once, on its kept session, with the imported task.
func TestAnArchitectReleasedBeforeItsImportedTaskIsSentStartsOnceAfterTheMoveBack(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	hold := &readyHold{bound: unsentTaskReadyHold, end: make(chan struct{})}
	defer hold.release()
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, secondCluster: true, aimSecond: true,
		configure: moveConfiguration, podLoadSettle: idleRigFastPodLoadSettle, noWakeJitter: true,
		outboxSweep: movePoll, releaseTiming: projectReleaseTiming{
			poll:     movePoll,
			atFinish: func(ctx context.Context) { <-ctx.Done() },
		},
		BeforeBoot: func(rig *idleWakeRig) {
			seedMoveBackWorkflows(rig)
			hold.serve(rig, rig.issues[0].key, string(claim.RoleArchitect))
		},
	}, idleRigSeed{name: "lead", roles: []claim.Role{claim.RoleArchitect}})
	ctx := t.Context()
	m := &projectMove{rig: rig}
	issue := rig.issues[0]
	token := rig.token(issue)
	if !claim.IsTreeArchitect(issue.role, issue.key, issue.tree) {
		t.Fatalf("the seed %s is the %s of tree %q, want the root architect whose task its owner runs", issue.key, issue.role, issue.tree)
	}
	want := map[claim.Token]string{
		m.controllerToken(): idleRigKey(idleRigControllerPod, string(claim.RoleController)),
		token:               idleRigKey(issue.key, string(claim.RoleArchitect)),
	}
	st := openOutboxStore(t, rig.pool)

	moveEventually(t, "the architect's task process registered and waiting to say it is ready", hold.holding)
	m.awaitController(t)
	before := m.claimsNow()
	c, found, err := st.ReadClaim(ctx, token)
	launches, launchErr := st.TaskLaunches(ctx, issue.key, moveBackTaskKey)
	prompts := rig.agents.prompts(issue.key, string(claim.RoleArchitect))
	stillHeld, heldFor := hold.holding(), hold.heldFor()
	if err != nil || !found || launchErr != nil {
		t.Fatalf("read the architect %s as the release starts: found=%t, error=%v; its launches: %v", token, found, err, launchErr)
	}
	t.Logf("as the release starts, %s after the rig began to hold the architect's readiness, the architect is %s at generation %d with the delivery %+v and the launches %+v",
		heldFor.Round(time.Millisecond), c.State, c.Generation, c.Pending, launches)
	if c.State != supervise.StateRegistered {
		t.Errorf("premise: as the release starts the architect %s is %s, want registered and not yet ready", token, c.State)
	}
	if len(launches) != 1 || launches[0].Claim != token || c.Generation == 0 || launches[0].ProcessGeneration != c.Generation ||
		launches[0].ProcessLocator == nil || launches[0].EndedAt != nil {
		t.Errorf("premise: as the release starts the launches of the task %s are %+v, want one live launch bound to the process of %s at generation %d",
			moveBackTaskKey, launches, token, c.Generation)
	}
	if c.Pending.Begun() {
		t.Errorf("premise: as the release starts the architect's delivery %+v has Prompted, DeliveredAt or ConfirmedAt set, want the task not yet sent", c.Pending)
	}
	if len(prompts) != 0 {
		t.Errorf("premise: as the release starts the architect's process was sent %+v, want nothing sent", prompts)
	}
	if !stillHeld {
		t.Errorf("premise: the rig had let the architect's process say it is ready before the release started, %s after it began to hold it", heldFor)
	}
	if t.Failed() {
		t.FailNow()
	}
	previous, _ := rig.releaseNow()
	done := make(chan idleRigCommand, 1)
	go func() { done <- legionRun(legion, rig.releaseArgs()...) }()
	idleRigEventually(t, "the project release recorded, or the release command's end", func() bool {
		running, ok := rig.releaseNow()
		return ok && running.ID != previous.ID && !running.DryRun && running.FinishedAt == nil && running.EndedAt == nil || len(done) > 0
	})
	if hold.lapsedBound() {
		t.Fatalf("premise: the rig's hold of the architect's readiness reached its bound of %s before the release was recorded, so the process could say it was ready first", hold.bound)
	}
	first := launches[0]

	hold.release()
	ran, release := awaitReleaseCommand(t, done)
	if ran.code != 0 || release.FinishedAt == nil {
		t.Fatalf("legion project release exited %d with %+v (stderr %q), want 0 and the release finished", ran.code, release, ran.stderr)
	}
	if sent := rig.agents.prompts(issue.key, string(claim.RoleArchitect)); len(sent) != 0 {
		t.Fatalf("premise: the architect's process was sent %+v before the release finished, want the task never sent to it", sent)
	}
	for _, wanted := range slices.Sorted(maps.Keys(want)) {
		if c, listed := before[wanted]; !listed || c.generation == 0 || !strings.HasPrefix(c.pod, rig.second.prefix) {
			t.Fatalf("before the release, %s = %+v (listed=%t), want a process in the second cluster", wanted, c, listed)
		}
	}
	initialStarts := rig.agents.processStarts()
	checkMoveBackStarts(t, initialStarts, want, before, rig.second.prefix)
	stage, err := store.ReadTaskWorkflowImport(ctx, rig.pool, issue.key)
	team, teamErr := st.TaskTeamRun(ctx, issue.key)
	if err != nil || teamErr != nil || !stage.Imported || stage.ID == "" || team == "" || first.TeamRun != team ||
		first.BindingID == "" || first.Attempt == "" || first.Launch != 1 {
		t.Fatalf("before the release, %s import=%s (settled=%t, error=%v), team=%q (error=%v), native launch=%+v",
			issue.key, stage.ID, stage.Imported, err, team, teamErr, first)
	}
	if names := rig.second.sandboxNames(); len(names) != 0 {
		t.Fatalf("the second cluster holds %v after the release, want no Sandbox of the project", names)
	}
	line := releaseClaimLine(t, release, token)
	t.Logf("the finished release printed %s (session %q, outcome %s, bootStarts=%t, bootStartUnknown=%t)",
		line.Token, line.Session, line.Ended, line.BootStarts, line.BootStartUnknown)
	if line.Session == "" || line.Session != before[token].session || !line.BootStarts || line.BootStartUnknown {
		t.Errorf("the release printed %+v for the root architect, want its session %q and a boot that starts it", line, before[token].session)
	}
	forecast := map[claim.Token]string{}
	for _, printed := range release.Result.Claims {
		if key := want[printed.Token]; key != "" && printed.BootStarts {
			forecast[printed.Token] = key
		}
	}
	if ended, err := st.ReadTaskLaunch(ctx, first.TaskLaunch, first.TeamRun); err != nil || ended.EndedAt == nil || ended.BindingID != first.BindingID {
		t.Errorf("the release left the architect's native launch as %+v, error=%v, want the exact binding ended", ended, err)
	}

	rig.stopDaemon()
	beforeMove := rig.agents.processStarts()
	if late := beforeMove[len(initialStarts):]; len(late) != 0 {
		t.Errorf("release and shutdown started %v in the old cluster, want no starts there", late)
	}
	rig.aimAt(rig.kube)
	rig.restart()
	var afterLaunches []store.SavedTaskLaunch
	returned := testwait.Holds(min(moveBound, testwait.Remaining(t)), movePoll, func() bool {
		if rig.logged(bootPassLine, map[string]string{"boot": "2"}) != 1 {
			return false
		}
		now := m.claimsNow()
		for started := range forecast {
			if c := now[started]; !idleRigRunningWord(c.state) || !strings.HasPrefix(c.pod, rig.kube.prefix) || c.registered <= before[started].registered {
				return false
			}
		}
		launches, err := st.TaskLaunches(ctx, issue.key, moveBackTaskKey)
		if err != nil {
			t.Fatal(err)
		}
		afterLaunches = launches
		return slices.ContainsFunc(launches, func(start store.SavedTaskLaunch) bool {
			return moveBackLaunchMatches(start, token, now[token]) && start.TeamRun == first.TeamRun && start.BindingID != first.BindingID
		})
	})
	now := m.claimsNow()
	if !returned {
		t.Errorf("after boot 2, the claims are %+v and the launches of the task %s are %+v, want the architect running in the first cluster on a new live launch of its session",
			now, moveBackTaskKey, afterLaunches)
	}
	c2 := now[token]
	if !idleRigRunningWord(c2.state) || !strings.HasPrefix(c2.pod, rig.kube.prefix) {
		t.Errorf("after boot 2, %s = %+v, want a running claim in the first cluster", token, c2)
	}
	if delta := c2.registered - before[token].registered; delta != 1 {
		t.Errorf("%s registered %d times after the move back, want exactly one", token, delta)
	}
	if c2.session != line.Session {
		t.Errorf("the architect %s runs on session %q in the first cluster, want the %q the release printed", token, c2.session, line.Session)
	}
	if was := before[token]; c2.launchFailures != was.launchFailures || c2.deaths != was.deaths {
		t.Errorf("the architect %s has %d launch failures and %d deaths after the move back, want the %d and %d it had",
			token, c2.launchFailures, c2.deaths, was.launchFailures, was.deaths)
	}
	movedStarts := rig.agents.processStarts()[len(beforeMove):]
	starts := 0
	for _, start := range movedStarts {
		if start.key == want[token] {
			starts++
		}
	}
	if starts != 1 {
		t.Errorf("boot 2 started the root architect %s %d times, want once: %+v", token, starts, movedStarts)
	}
	var live []store.SavedTaskLaunch
	for _, launch := range afterLaunches {
		if launch.TeamRun != first.TeamRun || launch.Claim != token {
			t.Errorf("after the move back the task of %s has the launch %+v, want each launch in team %s on its claim", token, launch, first.TeamRun)
		}
		if launch.EndedAt == nil {
			live = append(live, launch)
		}
	}
	snapshot, snapErr := dispatch.New(rig.cfg.DispatchURL, api.DaemonAPIVersion(), nil).WorkflowSnapshot(ctx, issue.key)
	previousAttempt, recorded := "", false
	for _, attempt := range snapshot.Attempts {
		if len(live) == 1 && attempt.ID == live[0].Attempt {
			previousAttempt, recorded = attempt.Previous, attempt.TaskKey == moveBackTaskKey && attempt.TeamRun == first.TeamRun
		}
	}
	var others int
	otherErr := rig.pool.QueryRow(ctx, `select count(*) from task_agent_launches
		where issue = $1 and (task_key <> $2 or team_run <> $3::uuid)`, issue.key, moveBackTaskKey, first.TeamRun).Scan(&others)
	if snapErr != nil || otherErr != nil || len(live) != 1 || live[0].Session != line.Session || !recorded || previousAttempt != first.Attempt || others != 0 {
		t.Errorf("after the move back the root architect %s holds the launches %+v, %d of them live, a Dispatch attempt for the live launch found %t with previous attempt %q (%v), and %d launches of another task or team (%v); want one live launch on its session %q in an attempt of task %s whose previous attempt is %s, and no other launch",
			token, afterLaunches, len(live), recorded, previousAttempt, snapErr, others, otherErr, line.Session, moveBackTaskKey, first.Attempt)
	}
	if names := rig.second.sandboxNames(); len(names) != 0 {
		t.Errorf("the second cluster holds %v after the boot, want none", names)
	}
	rig.stopDaemon()
	checkMoveBackStarts(t, rig.agents.processStarts()[len(beforeMove):], forecast, now, rig.kube.prefix)
}

type readyHold struct {
	bound     time.Duration
	end       chan struct{}
	endOnce   sync.Once
	pod, role string

	mu                                 sync.Mutex
	registered, held, awaiting, lapsed bool
	began                              time.Time
}

func (h *readyHold) serve(rig *idleWakeRig, pod, role string) {
	h.pod, h.role = pod, role
	agents := rig.agents
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.before(r)
		agents.ServeHTTP(w, r)
	}))
	rig.t.Cleanup(server.Close)
	agents.url = server.URL
}

func (h *readyHold) before(r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/agent/registered":
		body, err := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var named struct{ Pod, Role string }
		if err == nil && json.Unmarshal(body, &named) == nil && named.Pod == h.pod && named.Role == h.role {
			h.mu.Lock()
			h.registered = true
			h.mu.Unlock()
		}
	case r.Method == http.MethodGet && r.URL.Path == "/agent/plan" && r.URL.Query().Get("pod") == h.pod && r.URL.Query().Get("role") == h.role:
		h.mu.Lock()
		holds := h.registered && !h.held
		if holds {
			h.held, h.awaiting, h.began = true, true, time.Now()
		}
		h.mu.Unlock()
		if !holds {
			return
		}
		bound := time.NewTimer(h.bound)
		defer bound.Stop()
		lapsed := false
		select {
		case <-h.end:
		case <-bound.C:
			lapsed = true
		case <-r.Context().Done():
		}
		h.mu.Lock()
		h.awaiting, h.lapsed = false, lapsed
		h.mu.Unlock()
	}
}

func (h *readyHold) holding() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.awaiting
}

func (h *readyHold) heldFor() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.began.IsZero() {
		return 0
	}
	return time.Since(h.began)
}

func (h *readyHold) lapsedBound() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lapsed
}

func (h *readyHold) release() {
	h.endOnce.Do(func() { close(h.end) })
}
