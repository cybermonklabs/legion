package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *idleWakeRig) startRelease(bound string) api.ProjectReleaseResponse {
	r.t.Helper()
	r.awaitReportsSinceLastTurn()
	status, body := r.api.request(http.MethodPost, api.ProjectReleaseRoute, api.ProjectReleaseRequest{Bound: bound}, true)
	if status != http.StatusAccepted {
		r.t.Fatalf("POST %s = %d, want 202; body %s", api.ProjectReleaseRoute, status, body)
	}
	var started api.ProjectReleaseResponse
	if err := json.Unmarshal(body, &started); err != nil {
		r.t.Fatalf("decode the release's record %s: %v", body, err)
	}
	return started
}

func (r *idleWakeRig) awaitReportsSinceLastTurn() {
	r.t.Helper()
	var unreported []claim.Token
	defer func() {
		if r.t.Failed() {
			r.t.Logf("the claims a project release reads that have sent no activity report since their last turn started: %v", unreported)
		}
	}()
	idleRigEventually(r.t, "an activity report since its last turn started from each role of a pod a project release reads", func() bool {
		claims := r.api.claims()
		read := map[string]bool{}
		for _, c := range claims {
			if c.Issue != "" && c.Locator != nil && idleRigRunningWord(c.State) {
				read[c.Issue] = true
			}
		}
		reports := r.activityReports()
		unreported = unreported[:0]
		for _, c := range claims {
			if !read[c.Issue] || c.Locator == nil || c.State == string(api.ClaimFailedToStart) ||
				r.agents.planOf(c.Issue, string(c.Role)).StayInTurn {
				continue
			}
			var lastTurn time.Time
			if c.LastTurnStart != nil {
				lastTurn = *c.LastTurnStart
			}
			var report idleRigActivity
			if stored, ok := reports[c.Token]; ok && stored.generation == c.Generation {
				report = stored
			}
			if claim.ReadSessionWork(report.at, lastTurn, report.background) == claim.WorkUnreported {
				unreported = append(unreported, c.Token)
			}
		}
		return len(unreported) == 0
	})
}

type idleRigActivity struct {
	generation uint64
	at         time.Time
	background bool
}

func (r *idleWakeRig) activityReports() map[claim.Token]idleRigActivity {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(),
		`select token, generation, activity_at, activity_background from claims where project = $1`, r.project)
	if err != nil {
		r.t.Fatalf("read the activity reports of project %s's claims: %v", r.project, err)
	}
	defer rows.Close()
	reports := map[claim.Token]idleRigActivity{}
	for rows.Next() {
		var token string
		var generation int64
		var at *time.Time
		var background bool
		if err := rows.Scan(&token, &generation, &at, &background); err != nil {
			r.t.Fatalf("read the activity reports of project %s's claims: %v", r.project, err)
		}
		report := idleRigActivity{generation: uint64(generation)}
		if at != nil {
			report.at, report.background = *at, background
		}
		reports[claim.Token(token)] = report
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the activity reports of project %s's claims: %v", r.project, err)
	}
	return reports
}

func (r *idleWakeRig) readRelease() (api.ProjectReleaseResponse, []byte) {
	r.t.Helper()
	status, body := r.api.request(http.MethodGet, api.ProjectReleaseRoute, nil, true)
	if status != http.StatusOK {
		r.t.Fatalf("GET %s = %d, want 200; body %s", api.ProjectReleaseRoute, status, body)
	}
	var release api.ProjectReleaseResponse
	if err := json.Unmarshal(body, &release); err != nil {
		r.t.Fatalf("decode the release %s: %v", body, err)
	}
	return release, body
}

func (r *idleWakeRig) releaseNow() (api.ProjectReleaseResponse, bool) {
	status, body := r.api.request(http.MethodGet, api.ProjectReleaseRoute, nil, true)
	var release api.ProjectReleaseResponse
	return release, status == http.StatusOK && json.Unmarshal(body, &release) == nil
}

func (r *idleWakeRig) awaitReleaseFinished() (api.ProjectReleaseResponse, []byte) {
	r.t.Helper()
	var release api.ProjectReleaseResponse
	var raw []byte
	idleRigEventually(r.t, "the project release finished", func() bool {
		release, raw = r.readRelease()
		return release.FinishedAt != nil
	})
	return release, raw
}

func (r *idleWakeRig) stateRelease() any {
	r.t.Helper()
	status, body := r.api.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		r.t.Fatalf("GET /legion/v1/state = %d; body %s", status, body)
	}
	var state map[string]any
	if err := json.Unmarshal(body, &state); err != nil {
		r.t.Fatalf("decode the state %s: %v", body, err)
	}
	return state["projectRelease"]
}

func releaseLine(t *testing.T, release api.ProjectReleaseResponse, name string) api.ReleasedSandbox {
	t.Helper()
	line, ok := releaseLineNow(release, name)
	if !ok {
		t.Fatalf("the release names no Sandbox %s; it names %+v", name, release.Result.Sandboxes)
	}
	return line
}

func (r *idleWakeRig) releaseAsks(key string, role claim.Role) []idleRigMessage {
	var asks []idleRigMessage
	for _, message := range r.agents.role(key, string(role)).Messages {
		if idleRigReleaseAsk.MatchString(message.Text) {
			asks = append(asks, message)
		}
	}
	return asks
}

func TestProjectReleaseTakesEachPodOfTheProject(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, map[string]idleRigPlan{
		"unpushed": {TakeTurn: true, Unpushed: &idleRigReadUnpushed{Commits: 1, WorkingCopyChanged: true}, AnswerRelease: true},
	}, "clean", "unpushed", "unread")
	clean, unpushed, unread := rig.issue("clean"), rig.issue("unpushed"), rig.issue("unread")
	if status, body := rig.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.token(unread))+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("stop %s = %d; body %s", rig.token(unread), status, body)
	}
	idleRigEventually(t, "the stopped claim queued with no process", func() bool {
		c := rig.api.claim(rig.token(unread))
		return c.State == string(api.ClaimQueued) && c.Locator == nil
	})

	started := rig.startRelease("45s")
	release, _ := rig.awaitReleaseFinished()
	if release.ID != started.ID {
		t.Fatalf("the release finished as %d, want the one started, %d", release.ID, started.ID)
	}

	t.Run("the clean pod is deleted with nothing unpushed and asked nothing", func(t *testing.T) {
		line := releaseLine(t, release, clean.pod)
		if line.Outcome != api.ReleaseDeletedClean || line.Commits == nil || *line.Commits != 0 || len(line.Asked) != 0 {
			t.Fatalf("the clean pod's line is %+v, want deleted_clean, no commit and no ask", line)
		}
		if asks := rig.releaseAsks(clean.key, clean.role); len(asks) != 0 {
			t.Fatalf("the clean pod's role was asked %d times, want never", len(asks))
		}
	})

	t.Run("the pod with unpushed work is asked once and deleted after its answer with the work lost", func(t *testing.T) {
		line := releaseLine(t, release, unpushed.pod)
		if line.Outcome != api.ReleaseDeletedLost || line.Commits == nil || *line.Commits != 1 ||
			line.WorkingCopyChanged == nil || !*line.WorkingCopyChanged {
			t.Fatalf("the unpushed pod's line is %+v, want deleted_lost with 1 commit and a changed working copy", line)
		}
		asks := rig.releaseAsks(unpushed.key, unpushed.role)
		if len(asks) != 1 {
			t.Fatalf("the unpushed pod's role was asked %d times, want once; its messages: %+v", len(asks),
				rig.agents.role(unpushed.key, string(unpushed.role)).Messages)
		}
		var text string
		if err := json.Unmarshal([]byte(asks[0].Text), &text); err != nil {
			t.Fatalf("decode the release's ask %q: %v", asks[0].Text, err)
		}
		for _, want := range []string{fmt.Sprintf(`"release:%d"`, release.ID), "ready_for_update", release.BoundAt.UTC().Format(time.RFC3339)} {
			if !strings.Contains(text, want) {
				t.Fatalf("the ask %q does not say %q", asks[0].Text, want)
			}
		}
		if len(line.Asked) != 1 || line.Asked[0].Role != unpushed.role || line.Asked[0].AnsweredAt == nil || line.Asked[0].Bound {
			t.Fatalf("the unpushed pod's asked roles are %+v, want its implementer answered before the bound; the role processes said:\n%s",
				line.Asked, idleRigProcessLines(rig.pods.log()))
		}
		if line.Asked[0].AnsweredAt.After(release.BoundAt) {
			t.Fatalf("the answer at %s came after the bound %s", line.Asked[0].AnsweredAt, release.BoundAt)
		}
	})

	t.Run("the pod no role process runs in is read through its launcher and deleted with nothing unpushed", func(t *testing.T) {
		if line := releaseLine(t, release, unread.pod); line.Outcome != api.ReleaseDeletedClean || line.Commits == nil || *line.Commits != 0 ||
			line.Refusal != "" || line.Reason != releaseLauncherRead || len(line.Asked) != 0 {
			t.Fatalf("the unread pod's line is %s, want deleted_clean with no commit its launcher read, that read as its reason, and nobody asked", lineJSON(line))
		}
	})

	t.Run("each deleted pod's Sandbox is gone", func(t *testing.T) {
		for _, issue := range []idleRigIssue{clean, unpushed, unread} {
			if rig.kube.sandbox(issue.pod) != nil {
				t.Errorf("the Sandbox %s of %s is still there", issue.pod, issue.key)
			}
		}
	})

	t.Run("each stopped claim is stored project_release and named with its session", func(t *testing.T) {
		if len(release.Result.Claims) != 2 {
			t.Fatalf("the release names the claims %+v, want the two it stopped", release.Result.Claims)
		}
		for i, issue := range []idleRigIssue{clean, unpushed} {
			line, stored := release.Result.Claims[i], rig.api.claim(rig.token(issue))
			if line.Token != rig.token(issue) || line.Issue != issue.key || line.Role != issue.role || line.Session == "" ||
				line.Session != stored.Session || line.Ended != api.ReleasedClaimStopped || !line.BootStarts {
				t.Errorf("the claim line %+v, want %s's implementer on session %q, ended project_release, which the boot starts", line, issue.key, stored.Session)
			}
			if marked := rig.claimReleaseStopped(rig.token(issue)); stored.State != string(api.ClaimQueued) || !marked || stored.UpdateRound != "" {
				t.Errorf("the claim of %s is stored %s with the release mark %t in round %q, want queued with the project release's mark in no round",
					issue.key, stored.State, marked, stored.UpdateRound)
			}
		}
	})

	t.Run("a second POST answers the same release and starts nothing", func(t *testing.T) {
		status, body := rig.api.request(http.MethodPost, api.ProjectReleaseRoute, api.ProjectReleaseRequest{DryRun: true}, true)
		var again api.ProjectReleaseResponse
		if err := json.Unmarshal(body, &again); status != http.StatusOK || err != nil || again.ID != release.ID || again.DryRun {
			t.Fatalf("a second POST = %d %s, want 200 with release %d", status, body, release.ID)
		}
	})
}

func TestProjectReleaseShowsInTheStateWithItsResult(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, map[string]idleRigPlan{"waiting": {TakeTurn: true, Unpushed: &idleRigReadUnpushed{Commits: 2}}}, "waiting")
	waiting := rig.issue("waiting")
	if served := rig.stateRelease(); served != nil {
		t.Fatalf("the state before any release carries %v, want no projectRelease", served)
	}

	started := rig.startRelease("10s")
	t.Run("while it runs", func(t *testing.T) {
		served, ok := rig.stateRelease().(map[string]any)
		if !ok {
			t.Fatal("the state of a running release carries no projectRelease")
		}
		if served["id"] != float64(started.ID) || served["finishedAt"] != nil {
			t.Fatalf("the state carries the release %v, want %d running and unfinished", served, started.ID)
		}
		if time.Now().After(started.BoundAt) {
			t.Fatalf("the state was read at %s, after the bound %s: this case read no running release", time.Now().UTC(), started.BoundAt)
		}
	})

	release, raw := rig.awaitReleaseFinished()
	t.Run("after it ends, with the result its GET answers", func(t *testing.T) {
		var read any
		if err := json.Unmarshal(raw, &read); err != nil {
			t.Fatal(err)
		}
		served := rig.stateRelease()
		if !reflect.DeepEqual(served, read) {
			t.Fatalf("the state carries the release\n%v\nwant the release its GET answers\n%v", served, read)
		}
		line := releaseLine(t, release, waiting.pod)
		if line.Outcome != api.ReleaseDeletedLost || line.Commits == nil || *line.Commits != 2 || len(line.Asked) != 1 || !line.Asked[0].Bound {
			t.Fatalf("the release's line is %+v, want deleted_lost with 2 commits, its role asked and the bound passed", line)
		}
	})

	rig.restart()
	t.Run("a later GET after a restart says a boot ended it", func(t *testing.T) {
		ended, _ := rig.readRelease()
		if ended.ID != release.ID || ended.EndedBy != store.ProjectReleaseEndedByBoot || ended.EndedAt == nil || ended.FinishedAt == nil {
			t.Fatalf("the release after the restart reads %+v, want release %d ended by a boot", ended, release.ID)
		}
		served, ok := rig.stateRelease().(map[string]any)
		if !ok || served["endedBy"] != string(store.ProjectReleaseEndedByBoot) {
			t.Fatalf("the state after the restart carries %v, want the release ended by a boot", served)
		}
	})
}

func releaseLineNow(release api.ProjectReleaseResponse, name string) (api.ReleasedSandbox, bool) {
	for _, line := range release.Result.Sandboxes {
		if line.Name == name {
			return line, true
		}
	}
	return api.ReleasedSandbox{}, false
}

func releaseClaimLine(t *testing.T, release api.ProjectReleaseResponse, token claim.Token) api.ReleasedClaim {
	t.Helper()
	for _, line := range release.Result.Claims {
		if line.Token == token {
			return line
		}
	}
	t.Fatalf("the release names no claim %s; it names %+v", token, release.Result.Claims)
	return api.ReleasedClaim{}
}

func (r *idleWakeRig) claimReleaseStopped(token claim.Token) bool {
	r.t.Helper()
	var marked bool
	if err := r.pool.QueryRow(context.Background(), `select release_stopped from claims where token = $1`, string(token)).Scan(&marked); err != nil {
		r.t.Fatalf("read the release mark of %s: %v", token, err)
	}
	return marked
}

func (r *idleWakeRig) assertLeftStoppedByDaemon(release api.ProjectReleaseResponse, issue idleRigIssue) {
	r.t.Helper()
	if r.kube.sandbox(issue.pod) == nil {
		r.t.Errorf("the pod %s the release left was deleted", issue.pod)
	}
	token := r.token(issue)
	if stored, marked := r.api.claim(token), r.claimReleaseStopped(token); stored.State != string(api.ClaimQueued) || marked {
		r.t.Errorf("the claim is stored %s with the release mark %t, want queued with no mark", stored.State, marked)
	}
	if ended := releaseClaimLine(r.t, release, token); ended.Ended != api.ReleasedClaimEnd(supervise.StateQueued) || ended.BootStarts {
		r.t.Errorf("the claim line is %+v, want it ended queued, which the next boot does not start", ended)
	}
}

const releaseTestStopGrace = 10 * time.Second

func releaseStopTiming() (*clocktest.Fake, projectReleaseTiming) {
	bound := clocktest.New(time.Now())
	return bound, projectReleaseTiming{boundClock: bound, settleOnBoundClock: true, reread: idleRigTick}
}

func TestProjectReleaseCutsTheControllersTurnAtOnce(t *testing.T) {
	t.Parallel()
	_, timing := releaseStopTiming()
	rig := newIdleRigWith(t, idleRigOptions{
		configure: func(cfg *config.Config) {
			cfg.ControllerLaunch = config.ControllerLaunchDaemon
			cfg.WorkerStopTimeout = releaseTestStopGrace
		},
		controllerPlan: &idleRigPlan{StayInTurn: true},
		releaseTiming:  timing,
	}, idleRigSeed{name: "clean", roles: []claim.Role{claim.RoleImplementer}})
	clean := rig.issue("clean")
	rig.launchAll()
	controller := claim.ControllerToken(rig.project)
	idleRigEventually(t, "the daemon's controller in the turn its start message began", func() bool {
		c, ok := rig.claimsByToken()[controller]
		return ok && claimHeldIn(c, supervise.StateWorking, nil)
	})
	idleRigEventually(t, "the end of the start task's turn of "+clean.key+"'s role", func() bool {
		return rig.api.claim(rig.token(clean)).LastTurnEnd != nil
	})

	rig.startRelease("2m")
	idleRigEventually(t, "the clean pod ended", func() bool {
		release, _ := rig.readRelease()
		line, listed := releaseLineNow(release, clean.pod)
		return listed && line.Outcome != api.ReleaseWaiting
	})
	if release, _ := rig.readRelease(); len(releaseLine(t, release, clean.pod).Asked) != 0 {
		t.Fatalf("the clean pod's line is %s, want it ended with no role asked: the controller's stop is asked as it ends, "+
			"and this test needs that well before the bound", lineJSON(releaseLine(t, release, clean.pod)))
	}
	release, _ := rig.awaitReleaseFinished()
	if rig.logged("supervise: the daemon's end reached a claim in a turn; it cuts off no turn and changes nothing",
		map[string]string{"claim": string(controller), "reason": "the project release stops it to delete its pod"}) > 0 {
		t.Fatalf("the project release's end left the controller's turn running, want the turn cut at once")
	}
	if line := releaseLine(t, release, clean.pod); line.Outcome != api.ReleaseDeletedClean {
		t.Errorf("the clean pod's line is %+v, want deleted_clean", line)
	}
	var line api.ReleasedSandbox
	for _, l := range release.Result.Sandboxes {
		if l.Kind == runtime.ProjectSandboxController {
			line = l
		}
	}
	if line.Outcome != api.ReleaseDeleted {
		t.Fatalf("the controller's line is %+v, want deleted; the release names %+v", line, release.Result.Sandboxes)
	}
	if rig.kube.sandbox(line.Name) != nil {
		t.Errorf("the controller's Sandbox %s is still there", line.Name)
	}
	if release.FinishedAt.After(release.BoundAt) {
		t.Errorf("the release finished at %s, after the bound %s, want it before: the controller's turn is cut at once", release.FinishedAt, release.BoundAt)
	}
	if ended := releaseClaimLine(t, release, controller); ended.Ended != api.ReleasedClaimStopped || !ended.BootStarts {
		t.Errorf("the controller's claim line is %+v, want it ended project_release, which the next boot starts", ended)
	}
	if stored, marked := rig.claimsByToken()[controller], rig.claimReleaseStopped(controller); stored.State != string(api.ClaimQueued) || !marked {
		t.Errorf("the controller is stored %s with the release mark %t, want queued with the project release's mark", stored.State, marked)
	}
}

func (r *idleWakeRig) refuseWrites(name, on, when, message, errcode string) {
	r.t.Helper()
	using := ""
	if errcode != "" {
		using = ` using errcode = '` + errcode + `'`
	}
	for _, statement := range []string{
		`create function ` + name + `() returns trigger language plpgsql as $$
			begin raise exception '` + message + `'` + using + `; end $$`,
		`create trigger ` + name + ` ` + on + ` for each row
			when (` + when + `) execute function ` + name + `()`,
	} {
		if _, err := r.pool.Exec(context.Background(), statement); err != nil {
			r.t.Fatalf("make the store refuse writes with the trigger %s: %v", name, err)
		}
	}
}

func (r *idleWakeRig) refuseReleaseStops(token claim.Token) {
	r.t.Helper()
	r.refuseWrites("idle_rig_refuse_release_stop", "before insert or update on claims",
		`new.token = '`+string(token)+`' and new.release_stopped`,
		"the store refused the write", "serialization_failure")
}

func TestProjectReleaseLeavesAPodWhoseStopTheStoreDidNotTake(t *testing.T) {
	t.Parallel()
	bound, timing := releaseStopTiming()
	rig := newIdleWakeRigWith(t, idleRigOptions{
		releaseTiming: timing,
		configure: func(cfg *config.Config) {
			cfg.WorkerStopTimeout = releaseTestStopGrace
		},
	}, nil, "refused")
	refused := rig.issue("refused")
	idleRigEventually(t, "the end of the start task's turn of "+refused.key+"'s role", func() bool {
		return rig.api.claim(rig.token(refused)).LastTurnEnd != nil
	})
	rig.refuseReleaseStops(rig.token(refused))

	started := rig.startRelease("10s")
	token := rig.token(refused)
	idleRigEventually(t, "the project release's end to stand in the claim's machine while the store holds the claim as it was", func() bool {
		var stored string
		if err := rig.pool.QueryRow(context.Background(), `select state from claims where token = $1`, string(token)).Scan(&stored); err != nil {
			t.Fatalf("read the stored state of %s: %v", token, err)
		}
		return rig.api.claim(token).State == string(api.ClaimQueued) && stored != string(supervise.StateQueued) && !rig.claimReleaseStopped(token)
	})
	pending := bound.AwaitArmed(t, "the release's refused stop settlement deadline", 1)
	if want := started.BoundAt.Add(rig.cfg.WorkerStopTimeout); len(pending) != 1 || !pending[0].Equal(want) {
		t.Fatalf("refused stop settlement timers: %v, want only %s", pending, want)
	}
	bound.Set(pending[0])
	release, _ := rig.awaitReleaseFinished()
	line := releaseLine(t, release, refused.pod)
	if line.Outcome != api.ReleaseLeft || !strings.Contains(line.Reason, "the store holds it") {
		t.Fatalf("the pod's line is %+v, want it left for its claim the store does not hold stopped", line)
	}
	rig.assertLeftStoppedByDaemon(release, refused)
}

type countedReleaseClock struct {
	*clocktest.Fake
	reads atomic.Int64
}

func countedReleaseStopTiming() (*countedReleaseClock, projectReleaseTiming) {
	bound, timing := releaseStopTiming()
	counted := &countedReleaseClock{Fake: bound}
	timing.boundClock = clocktest.WithNow(bound, func() time.Time {
		counted.reads.Add(1)
		return bound.Now()
	})
	return counted, timing
}

func (r *idleWakeRig) requireReleaseWaitsUntil(bound *countedReleaseClock, want time.Time, pod string, outcome api.ReleaseOutcome) {
	r.t.Helper()
	bound.Set(want.Add(-time.Nanosecond))
	before := bound.reads.Load()
	idleRigEventually(r.t, "the release's loop to read its clock just before the deadline and to come back to it", func() bool {
		return bound.reads.Load() >= before+2
	})
	if armed := bound.Armed(); len(armed) != 1 || !armed[0].Equal(want) {
		r.t.Fatalf("just before its deadline the release waits for %v, want only %s: it ended its wait too early", armed, want)
	}
	if release, _ := r.readRelease(); release.FinishedAt != nil || releaseLine(r.t, release, pod).Outcome != outcome {
		r.t.Fatalf("the release passed its deadline %s before it came: %+v", want, release)
	}
	if r.kube.sandbox(pod) == nil {
		r.t.Fatalf("the Sandbox %s was deleted before the release's deadline %s", pod, want)
	}
}

func (r *idleWakeRig) awaitReleaseFinishedFrom(want time.Time) api.ProjectReleaseResponse {
	r.t.Helper()
	release, _ := r.awaitReleaseFinished()
	if release.FinishedAt.Before(want) {
		r.t.Fatalf("the release finished at %s, before its deadline %s", release.FinishedAt, want)
	}
	return release
}

func heldPodInUpdateRound(t *testing.T) (rig *idleWakeRig, held idleRigIssue, implementer, planner claim.Token, bound *countedReleaseClock) {
	t.Helper()
	bound, timing := countedReleaseStopTiming()
	rig = newIdleRigWith(t, idleRigOptions{orphanSweep: 2 * time.Second, podLoadSettle: idleRigFastPodLoadSettle, releaseTiming: timing,
		configure: func(cfg *config.Config) { cfg.PodUpdateGrace = 30 * time.Minute }},
		idleRigSeed{name: "held", roles: []claim.Role{claim.RoleImplementer, claim.RolePlanner}})
	held = rig.issue("held")
	rig.launchAll()
	implementer, planner = rig.roleToken(held, claim.RoleImplementer), rig.roleToken(held, claim.RolePlanner)
	idleRigEventually(t, "the implementer's first turn over, with neither role in a turn", func() bool {
		claims := rig.claimsByToken()
		return claims[implementer].LastTurnEnd != nil && !claims[implementer].InTurn && !claims[planner].InTurn
	})
	controller := rig.startController("ses-idle-rig-controller", true)
	rig.controllerAsksForPodUpdate(controller.session, controller.registerWithDaemon(), held)
	idleRigEventually(t, "the update round the controller asked for open over both claims of the pod", func() bool {
		claims := rig.claimsByToken()
		return claims[implementer].UpdateRound != "" && claims[planner].UpdateRound != ""
	})
	rig.refuseReleaseStops(planner)
	return rig, held, implementer, planner, bound
}

func (r *idleWakeRig) storedReleaseClaim(token claim.Token) (state, round, head string, marked bool) {
	r.t.Helper()
	if err := r.pool.QueryRow(context.Background(),
		`select state, update_round, update_head, release_stopped from claims where token = $1`,
		string(token)).Scan(&state, &round, &head, &marked); err != nil {
		r.t.Fatalf("read the stored release state of %s: %v", token, err)
	}
	return state, round, head, marked
}

func (r *idleWakeRig) expireRefusedReleaseStop(bound *countedReleaseClock, started api.ProjectReleaseResponse, held idleRigIssue, implementer, planner claim.Token) (deadline time.Time) {
	r.t.Helper()
	idleRigEventually(r.t, "the implementer durably stopped by the release and the planner's refused stop standing only in memory", func() bool {
		impState, impRound, impHead, impMarked := r.storedReleaseClaim(implementer)
		planState, planRound, _, planMarked := r.storedReleaseClaim(planner)
		return r.api.claim(implementer).State == string(api.ClaimQueued) &&
			impState == string(supervise.StateQueued) && impRound == "" && impHead == "" && impMarked &&
			r.api.claim(planner).State == string(api.ClaimQueued) &&
			planState != string(supervise.StateQueued) && planRound != "" && !planMarked
	})
	pending := bound.AwaitArmed(r.t, "the left pod's refused stop settlement deadline", 1)
	want := started.BoundAt.Add(r.cfg.WorkerStopTimeout)
	if len(pending) != 1 || !pending[0].Equal(want) {
		r.t.Fatalf("refused stop settlement timers: %v, want only %s", pending, want)
	}
	r.requireReleaseWaitsUntil(bound, want, held.pod, api.ReleaseWaiting)
	bound.Set(want)
	return want
}

func TestProjectReleaseTakesALeftPodsClaimsOutOfTheirUpdateRound(t *testing.T) {
	t.Parallel()
	rig, held, implementer, planner, bound := heldPodInUpdateRound(t)

	started := rig.startRelease("10s")
	deadline := rig.expireRefusedReleaseStop(bound, started, held, implementer, planner)
	release := rig.awaitReleaseFinishedFrom(deadline)
	if line := releaseLine(t, release, held.pod); line.Outcome != api.ReleaseLeft || !strings.Contains(line.Reason, "the store holds it") {
		t.Fatalf("the pod's line is %+v, want it left for the planner's stop the store did not take", line)
	}
	if rig.kube.sandbox(held.pod) == nil {
		t.Fatal("the left pod's Sandbox is gone")
	}
	claims := rig.claimsByToken()
	for _, token := range []claim.Token{implementer, planner} {
		c := claims[token]
		if c.UpdateRound != "" || c.UpdateHead != "" {
			t.Errorf("the left pod's claim %s is stored in round %q with head %q, want in no round", token, c.UpdateRound, c.UpdateHead)
		}
		if marked := rig.claimReleaseStopped(token); c.State != string(api.ClaimQueued) || marked {
			t.Errorf("the left pod's claim %s is stored %s with the release mark %t, want queued with no mark", token, c.State, marked)
		}
	}
}

func TestProjectReleaseNamesARoundItCouldNotEnd(t *testing.T) {
	t.Parallel()
	rig, held, implementer, planner, bound := heldPodInUpdateRound(t)
	rig.refuseWrites("idle_rig_refuse_round_end", "before update on claims",
		`new.token = '`+string(planner)+`' and old.update_round <> '' and new.update_round = ''`,
		"the store refused the write", "serialization_failure")

	started := rig.startRelease("10s")
	firstDeadline := rig.expireRefusedReleaseStop(bound, started, held, implementer, planner)
	pending := bound.AwaitArmed(t, "the left pod's refused round-clear settlement deadline", 1)
	want := firstDeadline.Add(2 * rig.cfg.WorkerStopTimeout)
	if len(pending) != 1 || !pending[0].Equal(want) {
		t.Fatalf("refused round-clear settlement timers: %v, want only %s", pending, want)
	}
	rig.requireReleaseWaitsUntil(bound, want, held.pod, api.ReleaseLeft)
	planState, planRound, _, planMarked := rig.storedReleaseClaim(planner)
	if planRound == "" || planState == string(supervise.StateQueued) || planMarked {
		t.Fatalf("the planner's refused round clear is stored state=%q round=%q marked=%t, want non-queued with its round retained and no release mark",
			planState, planRound, planMarked)
	}
	impState, impRound, impHead, impMarked := rig.storedReleaseClaim(implementer)
	if impState != string(supervise.StateQueued) || impRound != "" || impHead != "" || impMarked {
		t.Fatalf("the implementer's cleared round is stored state=%q round=%q head=%q marked=%t, want queued with no round, head or release mark",
			impState, impRound, impHead, impMarked)
	}
	bound.Set(want)
	release := rig.awaitReleaseFinishedFrom(want)
	line := releaseLine(t, release, held.pod)
	if line.Outcome != api.ReleaseLeft || !strings.Contains(line.Reason, string(planner)+" is still in pod update round") {
		t.Fatalf("the pod's line is %+v, want it left, naming the planner's round the release could not end", line)
	}
	if strings.Contains(line.Reason, string(implementer)+" is still in") {
		t.Errorf("the pod's line %q names the implementer's round, which the release ended", line.Reason)
	}
}

func (a *issueSandboxAPI) putSandbox(name string, labels map[string]string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.uids++
	a.putLocked("sandboxes", name, map[string]any{
		"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox",
		"metadata": map[string]any{"name": name, "namespace": sandboxNamespace, "labels": labels,
			"uid": fmt.Sprintf("%suid-sandboxes-%d", a.prefix, a.uids), "generation": float64(1),
			"creationTimestamp": time.Now().UTC().Format(time.RFC3339)},
		"spec": map[string]any{"operatingMode": "Suspended"},
	})
}

func TestProjectReleaseTakesTheSandboxesItsFirstListDidNotHold(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, map[string]idleRigPlan{"waiting": {TakeTurn: true, Unpushed: &idleRigReadUnpushed{Commits: 1}}}, "waiting")
	waiting := rig.issue("waiting")
	project := rig.kube.label(waiting.pod, "legion.dev/project")
	lateIssue := rig.cfg.Project + "-99"
	lateToken := rig.roleToken(idleRigIssue{key: lateIssue}, claim.RoleImplementer)
	late, cache, stray := sandbox.SandboxName(lateToken), "legion-"+project+"-cache-late", "legion-"+project+"-stray"

	rig.startRelease("20s")
	idleRigEventually(t, "the release's first list of the project", func() bool {
		release, _ := rig.readRelease()
		_, listed := releaseLineNow(release, waiting.pod)
		return listed
	})
	rig.kube.putSandbox(late, map[string]string{"legion.dev/project": project, "legion.dev/issue": lateIssue, "legion.dev/tree": lateIssue})
	rig.kube.putSandbox(cache, map[string]string{"legion.dev/project": project, "legion.dev/cache": "true"})
	rig.kube.putSandbox(stray, map[string]string{"legion.dev/project": project})
	if release, _ := rig.readRelease(); release.FinishedAt != nil {
		t.Fatalf("the release finished before the Sandboxes landed, with the lines %+v: this case reads no second list", release.Result.Sandboxes)
	}

	release, _ := rig.awaitReleaseFinished()
	if line := releaseLine(t, release, waiting.pod); line.Outcome != api.ReleaseDeletedLost {
		t.Errorf("the first list's pod's line is %+v, want deleted_lost", line)
	}
	if line := releaseLine(t, release, late); line.Kind != runtime.ProjectSandboxIssue || line.Issue != lateIssue || line.Outcome != api.ReleaseDeletedUnread {
		t.Errorf("the late issue pod's line is %+v, want %s's pod deleted_unread", line, lateIssue)
	}
	if line := releaseLine(t, release, cache); line.Kind != runtime.ProjectSandboxCache || line.Outcome != api.ReleaseDeleted {
		t.Errorf("the late cache's line is %+v, want a cache deleted", line)
	}
	if line := releaseLine(t, release, stray); line.Kind != runtime.ProjectSandboxUnknown || line.Outcome != api.ReleaseLeft || line.Reason != releaseUnknownKind {
		t.Errorf("the late Sandbox of no known kind has the line %+v, want it left: %s", line, releaseUnknownKind)
	}
	for name, stays := range map[string]bool{late: false, cache: false, stray: true} {
		if standing := rig.kube.sandbox(name) != nil; standing != stays {
			t.Errorf("the late Sandbox %s stands %t after the release, want %t", name, standing, stays)
		}
	}
}

func TestProjectReleaseKeepsTheCountOfAPodWhoseRoleEndedBeforeItsLastRead(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, map[string]idleRigPlan{
		"ended": {TakeTurn: true, Unpushed: &idleRigReadUnpushed{Commits: 2, WorkingCopyChanged: true}},
	}, "ended")
	ended := rig.issue("ended")

	rig.startRelease("15s")
	idleRigEventually(t, "the release's ask to the pod's role", func() bool {
		return len(rig.releaseAsks(ended.key, ended.role)) == 1
	})
	rig.stopRole(ended)
	release, _ := rig.awaitReleaseFinished()
	line := releaseLine(t, release, ended.pod)
	if line.Outcome != api.ReleaseDeletedReadRefused || line.Commits == nil || *line.Commits != 2 ||
		line.WorkingCopyChanged == nil || !*line.WorkingCopyChanged || line.Reason != releaseNoRoleAtLastRead {
		t.Fatalf("the pod's line is %s, want deleted_read_refused with the first read's 2 commits and changed working copy, and the reason %q",
			lineJSON(line), releaseNoRoleAtLastRead)
	}
	if len(line.Asked) != 1 || line.Asked[0].Role != ended.role || !line.Asked[0].Bound {
		t.Errorf("the pod's asked roles are %+v, want its implementer, which did not answer by the bound", line.Asked)
	}
	if rig.kube.sandbox(ended.pod) != nil {
		t.Error("the pod's Sandbox is still there")
	}
}

func (r *idleWakeRig) refuseAsks() {
	r.t.Helper()
	r.refuseWrites("idle_rig_refuse_ask", "before insert on outbox",
		`new.kind = '`+string(record.OutboxKindUpdateAsk)+`'`, "the store refused the ask", "")
}

func TestProjectReleaseLeavesAPodWhoseAskItCouldNotWrite(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, map[string]idleRigPlan{"unasked": {TakeTurn: true, Unpushed: &idleRigReadUnpushed{Commits: 1}}}, "unasked")
	unasked := rig.issue("unasked")
	rig.refuseAsks()

	rig.startRelease("15s")
	release, _ := rig.awaitReleaseFinished()
	line := releaseLine(t, release, unasked.pod)
	if line.Outcome != api.ReleaseLeft || !strings.HasPrefix(line.Reason, releaseAskUnwritten+": ") || !strings.Contains(line.Reason, "the store refused the ask") {
		t.Fatalf("the pod's line is %s, want it left because its ask could not be written, with the store's refusal", lineJSON(line))
	}
	if len(line.Asked) != 0 || line.Commits == nil || *line.Commits != 1 {
		t.Errorf("the pod's line is %s, want no asked role, since no ask was written, and its 1 commit", lineJSON(line))
	}
	rig.assertLeftStoppedByDaemon(release, unasked)
	if release.FinishedAt.Before(release.BoundAt) {
		t.Errorf("the release finished at %s, before the bound %s: it gave the ask up before the bound", release.FinishedAt, release.BoundAt)
	}
	if asks := rig.releaseAsks(unasked.key, unasked.role); len(asks) != 0 {
		t.Errorf("the pod's role was given %d asks, want none", len(asks))
	}
}

const idleRigRefuseFirstAsk = "idle_rig_refuse_first_ask"

func (r *idleWakeRig) refuseFirstAsk() {
	r.t.Helper()
	r.refuseReleaseAsksWhile(idleRigRefuseFirstAsk, "caught = 1")
}

const idleRigRefuseAsksBeforeTheBound = "idle_rig_refuse_asks_before_the_bound"

func (r *idleWakeRig) refuseAsksBeforeTheBound() {
	r.t.Helper()
	r.refuseReleaseAsksWhile(idleRigRefuseAsksBeforeTheBound,
		"clock_timestamp() < (select bound_at from project_releases order by id desc limit 1)")
}

func (r *idleWakeRig) refuseReleaseAsksWhile(name, refuse string) {
	r.t.Helper()
	for _, statement := range []string{
		`create sequence ` + name,
		`create function ` + name + `() returns trigger language plpgsql as $$
			declare caught bigint := nextval('` + name + `');
			begin
				if ` + refuse + ` then raise exception 'the store refused the ask'; end if;
				return new;
			end $$`,
		`create trigger ` + name + ` before insert on outbox for each row
			when (new.kind = '` + string(record.OutboxKindUpdateAsk) + `' and new.payload::jsonb->>'round' like 'release:%') execute function ` + name + `()`,
	} {
		if _, err := r.pool.Exec(context.Background(), statement); err != nil {
			r.t.Fatalf("make the store refuse writes with the trigger %s: %v", name, err)
		}
	}
}

func (r *idleWakeRig) writesCaught(name string) int64 {
	r.t.Helper()
	var caught int64
	var called bool
	if err := r.pool.QueryRow(context.Background(), `select last_value, is_called from `+name).Scan(&caught, &called); err != nil {
		r.t.Fatalf("read the count of the trigger %s: %v", name, err)
	}
	if !called {
		return 0
	}
	return caught
}

func TestProjectReleaseWritesAgainAnAskItCouldNotWrite(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, map[string]idleRigPlan{
		"asked": {TakeTurn: true, Unpushed: &idleRigReadUnpushed{Commits: 1}, AnswerRelease: true},
	}, "asked")
	asked := rig.issue("asked")
	rig.refuseFirstAsk()

	rig.startRelease("60s")
	release, _ := rig.awaitReleaseFinished()
	if caught := rig.writesCaught(idleRigRefuseFirstAsk); caught != 2 {
		t.Fatalf("the store caught %d writes of the release's ask, want two: the one it refused and the one written again", caught)
	}
	line := releaseLine(t, release, asked.pod)
	if len(line.Asked) != 1 || line.Asked[0].Role != asked.role || line.Asked[0].AnsweredAt == nil || line.Asked[0].Bound {
		t.Fatalf("the pod's asked roles are %+v, want its implementer answered before the bound; the role processes said:\n%s",
			line.Asked, idleRigProcessLines(rig.pods.log()))
	}
	if line.Outcome != api.ReleaseDeletedLost || line.Reason != "" || line.Commits == nil || *line.Commits != 1 {
		t.Errorf("the pod's line is %s, want deleted_lost with its 1 commit and no reason", lineJSON(line))
	}
	if asks := rig.releaseAsks(asked.key, asked.role); len(asks) != 1 {
		t.Errorf("the pod's role was given %d asks, want one", len(asks))
	}
	if release.FinishedAt.After(release.BoundAt) {
		t.Errorf("the release finished at %s, after the bound %s: the pod waited out the bound rather than for its answer", release.FinishedAt, release.BoundAt)
	}
}

func TestProjectReleaseLeavesAPodWhoseAskLandedAtTheBound(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, map[string]idleRigPlan{"late": {TakeTurn: true, Unpushed: &idleRigReadUnpushed{Commits: 1}}}, "late")
	late := rig.issue("late")
	rig.refuseAsksBeforeTheBound()

	rig.startRelease("15s")
	release, _ := rig.awaitReleaseFinished()
	if caught := rig.writesCaught(idleRigRefuseAsksBeforeTheBound); caught < 2 {
		t.Fatalf("the store caught %d writes of the release's ask, want at least two: one refused before the bound and the one at it", caught)
	}
	line := releaseLine(t, release, late.pod)
	if line.Outcome != api.ReleaseLeft || line.Reason != releaseAskAtBound {
		t.Fatalf("the pod's line is %s, want it left because its ask was written only at the bound: %q", lineJSON(line), releaseAskAtBound)
	}
	if len(line.Asked) != 0 || line.Commits == nil || *line.Commits != 1 {
		t.Errorf("the pod's line is %s, want no asked role, since the ask reached no session by the bound, and its 1 commit", lineJSON(line))
	}
	rig.assertLeftStoppedByDaemon(release, late)
}

const releaseAskWaitsLine = "outbox update ask of the running project release waits: no live session holds the role yet"

func TestProjectReleaseAsksARoleWhoseSessionTakesItsTopicLate(t *testing.T) {
	t.Parallel()
	plan := idleRigPlan{TakeTurn: true, Unpushed: &idleRigReadUnpushed{Commits: 1}, AnswerRelease: true, WithholdRole: true}
	rig := newIdleWakeRig(t, map[string]idleRigPlan{"slow": plan}, "slow")
	slow := rig.issue("slow")

	rig.startRelease("60s")
	idleRigEventually(t, "the release's ask finding no session on the role's topic", func() bool {
		return rig.logged(releaseAskWaitsLine, map[string]string{"issue": slow.key}) > 0
	})
	plan.WithholdRole = false
	rig.agents.setPlan(slow.key, string(slow.role), plan)
	release, _ := rig.awaitReleaseFinished()
	line := releaseLine(t, release, slow.pod)
	if len(line.Asked) != 1 || line.Asked[0].Role != slow.role || line.Asked[0].AnsweredAt == nil || line.Asked[0].Bound {
		t.Fatalf("the pod's line is %s, want its implementer asked and answered before the bound; the role processes said:\n%s",
			lineJSON(line), idleRigProcessLines(rig.pods.log()))
	}
	if line.Outcome != api.ReleaseDeletedLost || line.Reason != "" || line.Commits == nil || *line.Commits != 1 {
		t.Errorf("the pod's line is %s, want deleted_lost with its 1 commit and no reason", lineJSON(line))
	}
	if asks := rig.releaseAsks(slow.key, slow.role); len(asks) != 1 {
		t.Errorf("the pod's role was given %d asks, want one", len(asks))
	}
	if release.FinishedAt.After(release.BoundAt) {
		t.Errorf("the release finished at %s, after the bound %s: the pod waited out the bound rather than for its answer", release.FinishedAt, release.BoundAt)
	}
}

func TestProjectReleaseLeavesAPodWhoseAskReachedNoSession(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, map[string]idleRigPlan{
		"unheld": {TakeTurn: true, Unpushed: &idleRigReadUnpushed{Commits: 1}, AnswerRelease: true, WithholdRole: true},
	}, "unheld")
	unheld := rig.issue("unheld")

	rig.startRelease("15s")
	release, _ := rig.awaitReleaseFinished()
	line := releaseLine(t, release, unheld.pod)
	if line.Outcome != api.ReleaseLeft || line.Reason != releaseAskUnreached {
		t.Fatalf("the pod's line is %s, want it left because its ask reached no session by the bound: %q", lineJSON(line), releaseAskUnreached)
	}
	if len(line.Asked) != 0 || line.Commits == nil || *line.Commits != 1 {
		t.Errorf("the pod's line is %s, want no asked role, since the ask reached no session, and its 1 commit", lineJSON(line))
	}
	rig.assertLeftStoppedByDaemon(release, unheld)
	if waited := rig.logged(releaseAskWaitsLine, map[string]string{"issue": unheld.key}); waited < 2 {
		t.Errorf("the outbox published the release's ask to a topic no session held %d times before the bound, want it published again while the bound had not passed", waited)
	}
	if asks := rig.releaseAsks(unheld.key, unheld.role); len(asks) != 0 {
		t.Errorf("the pod's role was given %d asks, want none", len(asks))
	}
}

func idleRigProcessLines(log string) string {
	var said []string
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, "idle rig role process") {
			said = append(said, line)
		}
	}
	return strings.Join(said, "\n")
}

// Tester overlay (INFRA-9487 Task B check 1 control): the head's helper and no-subscriber release test, copied onto the base.
// seedReleaseStarts supplies the first start for each primary role in the
// release fixtures' legacy snapshots. Later restarts must come from the daemon.
func (r *idleWakeRig) seedReleaseStarts() {
	r.t.Helper()
	for _, issue := range r.issues {
		start := record.SuperviseRequest{Op: "start", Tree: issue.tree, Role: issue.role, Generation: 1}
		plan := r.agents.planOf(issue.key, string(issue.role))
		if plan.TakeTurn || plan.StayInTurn {
			start.Task = "Begin the release fixture's initial work."
		}
		enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, issue.key, start, r.clock.Now()))
	}
}

func TestProjectReleaseDeletesAPodWhoseRoleTopicNoSessionHolds(t *testing.T) {
	t.Parallel()
	rig := newIdleRigWith(t, idleRigOptions{BeforeBoot: (*idleWakeRig).seedReleaseStarts},
		idleRigSeed{name: "unheld", roles: []claim.Role{claim.RoleImplementer},
			plan: &idleRigPlan{TakeTurn: true, Background: []string{"subagent"}, WithholdRole: true}})
	unheld := rig.issue("unheld")
	rig.launch(unheld)
	rig.awaitReported(rig.token(unheld), "subagent")
	if _, err := rig.pool.Exec(t.Context(), `
		create sequence release_ask_attempts;
		create function count_release_ask() returns trigger language plpgsql as $$
		begin
			perform nextval('release_ask_attempts');
			return new;
		end $$;
		create trigger count_release_ask before insert on outbox for each row
			when (new.kind = 'update_ask' and new.payload->>'round' like 'release:%')
			execute function count_release_ask();
	`); err != nil {
		t.Fatalf("observe release ask insert attempts: %v", err)
	}

	rig.startRelease("15s")
	idleRigEventually(t, "the release holding the pod for the role's background work", func() bool {
		release, ok := rig.releaseNow()
		if !ok {
			return false
		}
		line, listed := releaseLineNow(release, unheld.pod)
		return listed && line.Outcome == api.ReleaseWaiting
	})
	release, _ := rig.awaitReleaseFinished()
	var askAttempts int64
	if err := rig.pool.QueryRow(t.Context(), `
		select case when is_called then last_value else 0 end from release_ask_attempts
	`).Scan(&askAttempts); err != nil {
		t.Fatalf("read release ask insert attempts: %v", err)
	}
	t.Logf("the release made %d outbox ask insert attempts", askAttempts)
	if line := releaseLine(t, release, unheld.pod); line.Outcome != api.ReleaseDeleted {
		t.Fatalf("the pod's line is %s, want it deleted with no session on the role's topic", lineJSON(line))
	}
	if rig.kube.sandbox(unheld.pod) != nil {
		t.Fatalf("the exact Sandbox %s is still there", unheld.pod)
	}
	if release.FinishedAt.Before(release.BoundAt) {
		t.Fatalf("the release finished at %s before its bound %s, want the running background work to hold the pod until the bound", release.FinishedAt, release.BoundAt)
	}
	if askAttempts != 0 {
		t.Errorf("the release tried to queue %d asks, want none", askAttempts)
	}
	if asks := rig.releaseAsks(unheld.key, unheld.role); len(asks) != 0 {
		t.Errorf("the pod's role received %d release asks, want none", len(asks))
	}
}
