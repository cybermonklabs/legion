package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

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

func TestAPauseIsRefusedWhileAReleaseRuns(t *testing.T) {
	t.Parallel()
	const check = "E18"
	implementer := []claim.Role{claim.RoleImplementer}
	quiet := idleRigPlan{TakeTurn: true}
	rig := newIdleRigWith(t, idleRigOptions{
		configure: func(cfg *config.Config) {
			pauseReleaseConfiguration(cfg)
			cfg.WorkerWakeBurst = 2
		},
		releaseTiming: projectReleaseTiming{reread: idleRigTick},
		Clock:         supervise.RealClock{},
	},
		idleRigSeed{name: "waiting", roles: implementer, plan: &quiet},
		idleRigSeed{name: "clean", roles: implementer, plan: &idleRigPlan{TakeTurn: true}})
	legion := buildLegion(t)
	rig.launchIssues(rig.issues...)
	waiting := rig.issue("waiting")
	token := rig.token(waiting)
	clean := rig.issue("clean")
	idleRigEventually(t, "both roles' first turns to end", func() bool {
		return rig.api.claim(token).LastTurnEnd != nil && rig.api.claim(rig.token(clean)).LastTurnEnd != nil
	})
	working := quiet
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
		return ok && line.Outcome == api.ReleaseWaiting && listed && cleanLine.Deleted()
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

	rig.agents.setPlan(waiting.key, string(waiting.role), quiet)
	rig.awaitReported(token, "")
	ran, finished := awaitReleaseCommand(t, done)
	if finished.FinishedAt == nil || finished.ID != running.ID {
		t.Fatalf("legion project release exited %d printing %q (stderr %q), want release %d finished", ran.code, ran.stdout, ran.stderr, running.ID)
	}

	taken := rig.operatorCommand(check, legion, "project", "pause", "--reason", "E18: a pause once the release has finished")
	if taken.code != 0 || !strings.HasPrefix(taken.stdout, "project paused: ") {
		t.Fatalf("legion project pause once release %d finished exited %d (stdout %q, stderr %q), want the pause taken", finished.ID, taken.code, taken.stdout, taken.stderr)
	}
	if n := rig.count(`select count(*) from project_pauses where ended_at is null`); n != 1 {
		t.Fatalf("the store holds %d open pauses after the pause was taken, want one", n)
	}
}

func TestALaterReleaseHasItsOwnEpisodeWhileTheProjectIsPaused(t *testing.T) {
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
	rig.awaitResumed(alpha, 2)
	taken := rig.operatorCommand(check, legion, "project", "pause", "--reason", check+": a pause once the release has finished")
	if taken.code != 0 || !strings.HasPrefix(taken.stdout, "project paused: ") {
		t.Fatalf("legion project pause once release %d finished exited %d (stdout %q, stderr %q), want the pause taken",
			release.ID, taken.code, taken.stdout, taken.stderr)
	}

	dryRun, preview := rig.projectRelease(legion, "--dry-run")
	if dryRun.code != 0 || !preview.DryRun {
		t.Fatalf("preview of the paused release: exit %d, result %+v; want a dry run", dryRun.code, preview)
	}
	ran, again := rig.projectRelease(legion, "--bound", "20s")
	if ran.code != 0 || again.ID <= release.ID || again.FinishedAt == nil {
		t.Fatalf("release while paused: exit %d, result %+v; want a new finished episode after %d", ran.code, again, release.ID)
	}
	if n := rig.count(`select count(*) from project_releases`); n != 2 {
		t.Fatalf("the store holds %d project releases, want both episodes", n)
	}
	if n := rig.count(`select count(*) from project_pauses where ended_at is null`); n != 1 {
		t.Errorf("the store holds %d open pauses, want the one taken after the release", n)
	}
}
