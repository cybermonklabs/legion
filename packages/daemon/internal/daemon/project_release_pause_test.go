package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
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

func TestAReleaseOfAPausedProjectStartsNothingBeforeTheResume(t *testing.T) {
	t.Parallel()
	const check = "a release of a paused project"
	turn := &idleRigPlan{TakeTurn: true}
	implementer := []claim.Role{claim.RoleImplementer}
	rig := newIdleRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, configure: pauseReleaseConfiguration},
		idleRigSeed{name: "alpha", roles: implementer, plan: turn},
		idleRigSeed{name: "beta", roles: implementer, plan: turn})
	legion := buildLegion(t)
	rig.launchAll()
	issues := []idleRigIssue{rig.issue("alpha"), rig.issue("beta")}
	idleRigEventually(t, "each role up with no task it has not taken", func() bool {
		claims := rig.claimsByToken()
		took := rig.tookItsDelivery()
		for _, issue := range issues {
			if c := claims[rig.token(issue)]; !idleRigWorking(c) || !took(c) {
				return false
			}
		}
		return true
	})
	sandboxes := rig.kube.sandboxNames()
	original, registered := rig.claimsByToken(), rig.registrations()

	if paused := rig.operatorCommand(check, legion, "project", "pause", "--reason", check); paused.code != 0 {
		t.Fatalf("legion project pause exited %d, want 0", paused.code)
	}
	dry, report := rig.projectRelease(legion, "--dry-run")
	if dry.code != 0 || !report.DryRun || report.ID != 0 {
		t.Fatalf("legion project release --dry-run while paused exited %d with %+v (stderr %q), want 0 and a dry run's report", dry.code, report, dry.stderr)
	}
	claims := rig.claimsByToken()
	for _, issue := range issues {
		before, now := original[rig.token(issue)], claims[rig.token(issue)]
		if before.Locator == nil || now.ProcessGone || now.Generation != before.Generation || now.Session != before.Session || !reflect.DeepEqual(now.Locator, before.Locator) {
			t.Errorf("after the pause and the dry run, %s changed its original process: before %+v, after %+v", issue.key, before, now)
		}
	}
	if now := rig.kube.sandboxNames(); !slices.Equal(now, sandboxes) || rig.count(`select count(*) from project_releases`)+rig.count(`select count(*) from project_pause_stops`) != 0 {
		t.Fatalf("after the pause and the dry run the cluster holds %v, want %v with no release and no stop recorded", now, sandboxes)
	}

	released, release := rig.projectRelease(legion, "--bound", "20s")
	if released.code != 0 || release.FinishedAt == nil || release.ID == 0 {
		t.Fatalf("legion project release while paused exited %d with %+v (stderr %q), want 0 and a finished release", released.code, release, released.stderr)
	}
	for _, issue := range issues {
		if line := releaseLine(t, release, issue.pod); !line.Deleted() {
			t.Errorf("the release's line of %s is %s, want it deleted", issue.pod, lineJSON(line))
		}
	}
	rig.startsNothing(t, "after the release of the paused project", rig.kube)
	if n := rig.count(`select count(*) from project_pauses where ended_at is null`); n != 1 {
		t.Fatalf("the store holds %d open pauses after the release, want the one", n)
	}

	if resumed := rig.operatorCommand(check, legion, "project", "resume"); resumed.code != 0 {
		t.Fatalf("legion project resume exited %d, want 0", resumed.code)
	}
	rig.runsAgainOnce(t, releasedTokens(release), registered)
}

func TestAPauseDuringAReleaseStopsNoRoleAndHoldsTheProjectAfterIt(t *testing.T) {
	t.Parallel()
	const check = "a pause during a release"
	implementer := []claim.Role{claim.RoleImplementer}
	answers := idleRigPlan{TakeTurn: true}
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
	registered := rig.registrations()

	started := rig.startRelease("10m")
	idleRigEventually(t, "the release holding "+waiting.pod+" for its background work, with "+clean.pod+" deleted", func() bool {
		running, _ := rig.releaseNow()
		line, ok := releaseLineNow(running, waiting.pod)
		cleanLine, listed := releaseLineNow(running, clean.pod)
		return ok && line.Outcome == api.ReleaseWaiting && listed && cleanLine.Deleted()
	})
	before := rig.roleStates()
	var paused api.ProjectPauseResponse
	if ran := rig.operatorCommand(check, legion, "project", "pause", "--reason", check, "--json"); ran.code != 0 || json.Unmarshal([]byte(ran.stdout), &paused) != nil {
		t.Fatalf("legion project pause while release %d runs exited %d printing %q (stderr %q), want the pause", started.ID, ran.code, ran.stdout, ran.stderr)
	}
	resumed := rig.operatorCommand(check, legion, "project", "resume")
	status, refused := rig.operatorPost(check, "/legion/v1/operator/project/resume", nil)
	if resumed.code != 1 || !strings.Contains(resumed.stderr, fmt.Sprintf("project release %d runs", started.ID)) ||
		status != http.StatusConflict || refused.Code != pause.CodeReleasing {
		t.Fatalf("a resume while release %d runs exited %d with stderr %q and answered %d %+v, want 1 and 409 %s naming the release",
			started.ID, resumed.code, resumed.stderr, status, refused, pause.CodeReleasing)
	}
	if after := rig.roleStates(); !reflect.DeepEqual(after, before) {
		t.Errorf("the pause and the refused resumes changed the roles' states from %v to %v, want none changed", before, after)
	}
	if n := rig.count(`select count(*) from project_pause_stops`); n != 0 {
		t.Errorf("the pause asked %d stops, want none", n)
	}

	rig.agents.setPlan(waiting.key, string(waiting.role), answers)
	rig.awaitReported(token, "")
	release, _ := rig.awaitReleaseFinished()
	if line := releaseLine(t, release, waiting.pod); release.ID != started.ID || !line.Deleted() {
		t.Fatalf("release %d finished with the line %s, want release %d with the pod deleted", release.ID, lineJSON(line), started.ID)
	}
	rig.startsNothing(t, "after the release's finish under the pause", rig.kube)
	again, answered := rig.projectRelease(legion, "--pause", fmt.Sprint(paused.Pause.ID))
	if again.code != 0 || answered.ID != started.ID || answered.FinishedAt == nil {
		t.Fatalf("legion project release --pause %d after the finish exited %d with %+v (stderr %q), want 0 and release %d", paused.Pause.ID, again.code, answered, again.stderr, started.ID)
	}

	if ran := rig.operatorCommand(check, legion, "project", "resume"); ran.code != 0 {
		t.Fatalf("legion project resume after the release exited %d with stderr %q, want 0", ran.code, ran.stderr)
	}
	rig.runsAgainOnce(t, releasedTokens(release), registered)
}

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
		return idleRigWorking(c) && rig.tookItsDelivery()(c)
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
