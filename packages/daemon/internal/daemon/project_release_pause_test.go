package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func pauseReleaseConfiguration(cfg *config.Config) {
	cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 60, 1
}

func (r *idleWakeRig) operatorCommand(check, binary string, args ...string) idleRigCommand {
	r.t.Helper()
	ran := r.legion(binary, append(args, r.operatorFlags()...)...)
	r.t.Logf("%s: legion %s exited %d; stdout %q; stderr %q", check, strings.Join(args, " "), ran.code, ran.stdout, ran.stderr)
	return ran
}

func (r *idleWakeRig) operatorPost(check, target string, body any) (int, api.PauseFailure) {
	r.t.Helper()
	status, answer := r.api.request(http.MethodPost, target, body, true)
	r.t.Logf("%s: POST %s answered %d %s", check, target, status, answer)
	var refused api.PauseFailure
	if status/100 != 2 {
		if err := json.Unmarshal(answer, &refused); err != nil {
			r.t.Fatalf("decode the refusal %s: %v", answer, err)
		}
	}
	return status, refused
}

func (r *idleWakeRig) count(sql string) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(context.Background(), sql).Scan(&n); err != nil {
		r.t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

func (r *idleWakeRig) roleStates() map[claim.Token]string {
	r.t.Helper()
	states := map[claim.Token]string{}
	for _, c := range r.api.claims() {
		states[c.Token] = c.State
	}
	return states
}

var stoppedByAPause = string(api.ClaimQueued)

func TestAReleaseIsRefusedWhileItsProjectIsPaused(t *testing.T) {
	t.Parallel()
	const check = "E17"
	turn := &idleRigPlan{TakeTurn: true}
	implementer := []claim.Role{claim.RoleImplementer}
	rig := newIdleRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, configure: pauseReleaseConfiguration},
		idleRigSeed{name: "alpha", roles: implementer, plan: turn},
		idleRigSeed{name: "beta", roles: implementer, plan: turn},
		idleRigSeed{name: "gamma", roles: implementer, plan: turn})
	legion := buildLegion(t)
	rig.launchAll()
	issues := []idleRigIssue{rig.issue("alpha"), rig.issue("beta"), rig.issue("gamma")}
	idleRigEventually(t, "each role up with no task it has not taken", func() bool {
		claims := rig.claimsByToken()
		for _, issue := range issues {
			if c := claims[rig.token(issue)]; !idleRigWorking(c) || c.Pending != nil {
				return false
			}
		}
		return true
	})
	sandboxes := rig.kube.sandboxNames()
	t.Logf("%s: the project's Sandboxes before the pause: %v", check, sandboxes)

	if paused := rig.operatorCommand(check, legion, "project", "pause", "--reason", "E17: the project is paused before its release"); paused.code != 0 {
		t.Fatalf("legion project pause exited %d, want 0", paused.code)
	}
	idleRigEventually(t, "each role stopped by the pause", func() bool {
		states := rig.roleStates()
		for _, issue := range issues {
			if states[rig.token(issue)] != stoppedByAPause {
				return false
			}
		}
		return true
	})
	t.Logf("%s: each role's state while paused: %v", check, rig.roleStates())
	if owed := rig.count(`select count(*) from project_pause_stops where launch_owed`); owed != 0 {
		t.Fatalf("the pause owes %d roles a launch, want none: every role had taken its task, so the resume launches none", owed)
	}

	refusedWhilePaused := func(flags ...string) {
		t.Helper()
		ran := rig.operatorCommand(check, legion, append([]string{"project", "release"}, flags...)...)
		status, refused := rig.operatorPost(check, api.ProjectReleaseRoute, api.ProjectReleaseRequest{DryRun: slices.Contains(flags, "--dry-run")})
		t.Logf("%s: the project's Sandboxes after legion project release %v: %v", check, flags, rig.kube.sandboxNames())
		if ran.code != 1 || !strings.Contains(ran.stderr, "409") || !strings.Contains(ran.stderr, "the project is paused") {
			t.Errorf("legion project release %v while paused exited %d with stderr %q, want 1 and the daemon's 409", flags, ran.code, ran.stderr)
		}
		if status != http.StatusConflict || refused.Code != "PROJECT_PAUSED" || refused.Pause == nil {
			t.Errorf("a release %v while paused answered %d %+v, want 409 PROJECT_PAUSED naming the pause", flags, status, refused)
		}
		if now := rig.kube.sandboxNames(); !slices.Equal(now, sandboxes) {
			t.Errorf("the project's Sandboxes after the release %v are %v, want every one of %v", flags, now, sandboxes)
		}
		states := rig.roleStates()
		for _, issue := range issues {
			if states[rig.token(issue)] != stoppedByAPause {
				t.Errorf("the claim of %s after the release %v is %s, want it as the pause left it, %s", issue.key, flags, states[rig.token(issue)], stoppedByAPause)
			}
		}
		if n := rig.count(`select count(*) from project_releases`); n != 0 {
			t.Errorf("the release %v while paused left %d records, want none", flags, n)
		}
	}
	refusedWhilePaused("--dry-run")
	refusedWhilePaused()
	if t.Failed() {
		t.FailNow()
	}

	if resumed := rig.operatorCommand(check, legion, "project", "resume"); resumed.code != 0 {
		t.Fatalf("legion project resume exited %d, want 0", resumed.code)
	}
	released, release := rig.projectRelease(legion, "--bound", "20s")
	t.Logf("%s: legion project release once the project resumed exited %d; stdout %s; stderr %q", check, released.code, released.stdout, released.stderr)
	t.Logf("%s: the project's Sandboxes after it: %v", check, rig.kube.sandboxNames())
	if released.code != 0 || release.FinishedAt == nil || release.ID == 0 {
		t.Fatalf("legion project release once the project resumed exited %d with %+v, want 0 and a finished release", released.code, release)
	}
	for _, issue := range issues {
		if line := releaseLine(t, release, issue.pod); !line.Deleted() {
			t.Errorf("the release's line of %s is %+v, want it deleted", issue.pod, line)
		}
	}
}

// A pod reports background work after its role answers the release's ask. The running release
// holds the pod until that work ends. While it waits, `legion project pause` answers 409
// PROJECT_RELEASING, pauses nothing, and stops no role. Once the release finishes, the pause is taken.
// "Finished" means the release's record holds finishedAt (store.ProjectRelease.Runs).
// The daemon is not restarted between the two
// pauses, and the release's mark still holds every start when the second is taken.
func TestAPauseIsRefusedWhileAReleaseRuns(t *testing.T) {
	t.Parallel()
	const check = "E18"
	implementer := []claim.Role{claim.RoleImplementer}
	answers := idleRigPlan{TakeTurn: true, Unpushed: &idleRigReadUnpushed{Commits: 2}, AnswerRelease: true}
	rig := newIdleRigWith(t, idleRigOptions{
		configure: func(cfg *config.Config) {
			pauseReleaseConfiguration(cfg)
			cfg.WorkerWakeBurst = 2
		},
		releaseTiming: projectReleaseTiming{reread: idleRigTick},
		Clock:         supervise.RealClock{},
	},
		idleRigSeed{name: "waiting", roles: implementer, plan: &answers},
		idleRigSeed{name: "clean", roles: implementer, plan: &idleRigPlan{TakeTurn: true}})
	legion := buildLegion(t)
	rig.launchIssues(rig.issues...)
	waiting := rig.issue("waiting")
	token := rig.token(waiting)
	clean := rig.issue("clean")
	idleRigEventually(t, "both roles' first turns to end", func() bool {
		return rig.api.claim(token).LastTurnEnd != nil && rig.api.claim(rig.token(clean)).LastTurnEnd != nil
	})
	working := answers
	working.Background = []string{"async-job"}
	rig.agents.setPlan(waiting.key, string(waiting.role), working)
	rig.awaitReported(token, "async-job")

	rig.awaitReportsSinceLastTurn()
	args := rig.releaseArgs("--bound", "40s")
	done := make(chan idleRigCommand, 1)
	go func() { done <- legionRun(legion, args...) }()
	idleRigEventually(t, "the release holding "+waiting.pod+" for its background work, with "+clean.pod+" deleted", func() bool {
		running, ok := rig.releaseNow()
		if !ok || running.FinishedAt != nil {
			return false
		}
		line, ok := releaseLineNow(running, waiting.pod)
		cleanLine, listed := releaseLineNow(running, clean.pod)
		return ok && line.Outcome == api.ReleaseWaiting && len(line.Asked) == 1 && line.Asked[0].AnsweredAt != nil && listed && cleanLine.Deleted()
	})
	running, _ := rig.readRelease()
	before := rig.roleStates()
	t.Logf("%s: release %d holds %s for its background work and has deleted %s; each role's state before the pause: %v", check, running.ID, waiting.pod, clean.pod, before)

	const reason = "E18: a pause while the release runs"
	refusedPause := rig.operatorCommand(check, legion, "project", "pause", "--reason", reason)
	status, refused := rig.operatorPost(check, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: reason})
	after := rig.roleStates()
	t.Logf("%s: each role's state after the refused pause: %v", check, after)
	if refusedPause.code != 1 || !strings.Contains(refusedPause.stderr, "409") ||
		!strings.Contains(refusedPause.stderr, fmt.Sprintf("project release %d runs", running.ID)) {
		t.Errorf("legion project pause while release %d runs exited %d with stderr %q, want 1 and the daemon's 409 naming the release",
			running.ID, refusedPause.code, refusedPause.stderr)
	}
	if status != http.StatusConflict || refused.Code != pause.CodeReleasing {
		t.Errorf("a pause while release %d runs answered %d %+v, want 409 %s", running.ID, status, refused, pause.CodeReleasing)
	}
	for token, state := range after {
		if state == stoppedByAPause && before[token] != stoppedByAPause {
			t.Errorf("the claim %s is %s after the refused pause (it was %s), want no role stopped by a pause", token, state, before[token])
		}
	}
	if !idleRigRunningWord(strings.Split(after[rig.token(waiting)], ":")[0]) {
		t.Errorf("the role the release waits on is %s after the refused pause, want it running", after[rig.token(waiting)])
	}
	if n := rig.count(`select count(*) from project_pauses`) + rig.count(`select count(*) from project_pause_stops`); n != 0 {
		t.Errorf("the refused pause left %d pause records, want none", n)
	}
	if t.Failed() {
		t.FailNow()
	}

	rig.agents.setPlan(waiting.key, string(waiting.role), answers)
	rig.awaitReported(token, "")
	ran, finished := awaitReleaseCommand(t, done)
	if finished.FinishedAt == nil || finished.ID != running.ID {
		t.Fatalf("legion project release exited %d printing %q (stderr %q), want release %d finished", ran.code, ran.stdout, ran.stderr, running.ID)
	}
	released := rig.roleStates()
	t.Logf("%s: legion project release exited %d; release %d finished at %s; each role's state: %v", check, ran.code, finished.ID,
		finished.FinishedAt.UTC().Format(time.RFC3339), released)

	taken := rig.operatorCommand(check, legion, "project", "pause", "--reason", "E18: a pause once the release has finished")
	paused := rig.roleStates()
	t.Logf("%s: each role's state after the pause: %v", check, paused)
	if taken.code != 0 || !strings.HasPrefix(taken.stdout, "project paused: ") {
		t.Fatalf("legion project pause once release %d finished exited %d (stdout %q, stderr %q), want the pause taken", finished.ID, taken.code, taken.stdout, taken.stderr)
	}
	if n := rig.count(`select count(*) from project_pauses where ended_at is null`); n != 1 {
		t.Fatalf("the store holds %d open pauses after the pause was taken, want one", n)
	}
	if n := rig.count(`select count(*) from project_pause_stops`); n != 0 {
		t.Errorf("the pause after the release asked %d stops, want none", n)
	}
	for token, state := range released {
		if paused[token] != state {
			t.Errorf("the claim %s is %s after the pause, want it as the release left it, %s", token, paused[token], state)
		}
	}
}

// Once this process's release has finished and a pause is
// taken, `legion project release` run again, its dry run too, prints that release and exits 0, as
// it does with no pause, and the route answers it 200. The daemon answers its own release before
// it reads the pause, and that answer starts nothing: the release is not refused 409
// PROJECT_PAUSED, whose sentence says that nothing was recorded, stopped or deleted, after it
// stopped and deleted, and no second release is recorded.
func TestAFinishedReleaseIsAnsweredWhileItsProjectIsPaused(t *testing.T) {
	t.Parallel()
	const check = "R13 after the release"
	rig := newIdleRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, configure: pauseReleaseConfiguration},
		idleRigSeed{name: "alpha", roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{TakeTurn: true}})
	legion := buildLegion(t)
	rig.launchAll()
	alpha := rig.issue("alpha")
	idleRigEventually(t, "the role up with no task it has not taken", func() bool {
		c := rig.claimsByToken()[rig.token(alpha)]
		return idleRigWorking(c) && c.Pending == nil
	})

	released, release := rig.projectRelease(legion, "--bound", "20s")
	t.Logf("%s: legion project release exited %d; stdout %s; stderr %q", check, released.code, released.stdout, released.stderr)
	if released.code != 0 || release.FinishedAt == nil || release.ID == 0 {
		t.Fatalf("legion project release exited %d with %+v, want 0 and a finished release", released.code, release)
	}
	if line := releaseLine(t, release, alpha.pod); !line.Deleted() {
		t.Fatalf("the release's line of %s is %+v, want it deleted", alpha.pod, line)
	}
	taken := rig.operatorCommand(check, legion, "project", "pause", "--reason", check+": a pause once the release has finished")
	if taken.code != 0 || !strings.HasPrefix(taken.stdout, "project paused: ") {
		t.Fatalf("legion project pause once release %d finished exited %d (stdout %q, stderr %q), want the pause taken",
			release.ID, taken.code, taken.stdout, taken.stderr)
	}

	for _, flags := range [][]string{nil, {"--dry-run"}} {
		ran, again := rig.projectRelease(legion, flags...)
		t.Logf("%s: legion project release %v while paused exited %d; stdout %s; stderr %q", check, flags, ran.code, ran.stdout, ran.stderr)
		if ran.code != 0 || again.ID != release.ID || again.DryRun || again.FinishedAt == nil || !again.FinishedAt.Equal(*release.FinishedAt) {
			t.Errorf("legion project release %v while paused exited %d with %+v, want 0 and release %d as it finished", flags, ran.code, again, release.ID)
		}
	}
	status, body := rig.api.request(http.MethodPost, api.ProjectReleaseRoute, api.ProjectReleaseRequest{}, true)
	t.Logf("%s: POST %s while paused answered %d %s", check, api.ProjectReleaseRoute, status, body)
	var answered api.ProjectReleaseResponse
	if err := json.Unmarshal(body, &answered); status != http.StatusOK || err != nil || answered.ID != release.ID || answered.FinishedAt == nil {
		t.Errorf("POST %s while paused answered %d %s, want 200 with release %d as it finished", api.ProjectReleaseRoute, status, body, release.ID)
	}
	if n := rig.count(`select count(*) from project_releases`); n != 1 {
		t.Errorf("the store holds %d project releases, want only the one that finished", n)
	}
	if n := rig.count(`select count(*) from project_pauses where ended_at is null`); n != 1 {
		t.Errorf("the store holds %d open pauses, want the one taken after the release", n)
	}
}
