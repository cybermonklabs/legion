package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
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
			r.t.Logf("the claims with no activity report since their last turn started: %v", unreported)
		}
	}()
	idleRigEventually(r.t, "an activity report since each claim's last turn started on pods with running roles", func() bool {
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

var releaseAskText = regexp.MustCompile(`release:[0-9]+`)

func (r *idleWakeRig) releaseAsks(key string, role claim.Role) []idleRigMessage {
	var asks []idleRigMessage
	for _, message := range r.agents.role(key, string(role)).Messages {
		if releaseAskText.MatchString(message.Text) {
			asks = append(asks, message)
		}
	}
	return asks
}

func TestProjectReleaseTakesEachPodOfTheProject(t *testing.T) {
	t.Parallel()
	rig := newIdleRigWith(t, idleRigOptions{BeforeBoot: seedReleaseDispatchHistory},
		idleRigSeed{name: "clean", roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{TakeTurn: true, WithholdRole: true}},
		idleRigSeed{name: "another", roles: []claim.Role{claim.RoleImplementer}},
		idleRigSeed{name: "stopped", roles: []claim.Role{claim.RoleImplementer}})
	clean, another, stopped := rig.issue("clean"), rig.issue("another"), rig.issue("stopped")
	rig.launchReleaseFixtureIssues(clean, another, stopped)
	if status, body := rig.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.token(stopped))+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("stop %s = %d; body %s", rig.token(stopped), status, body)
	}
	idleRigEventually(t, "the stopped claim queued with no process", func() bool {
		c := rig.api.claim(rig.token(stopped))
		return c.State == string(api.ClaimQueued) && c.Locator == nil
	})

	rig.rejectReleaseAsks(clean)
	started := rig.startRelease("45s")
	release, _ := rig.awaitReleaseFinished()
	if release.ID != started.ID {
		t.Fatalf("the release finished as %d, want the one started, %d", release.ID, started.ID)
	}

	t.Run("idle pods are deleted without worker consent", func(t *testing.T) {
		if caught := rig.writesCaught(idleRigRejectAnyReleaseAsk); caught != 1 {
			t.Errorf("the ask trigger caught %d writes, want just the control", caught)
		}
		if !release.FinishedAt.Before(release.BoundAt) {
			t.Errorf("the release finished at %s, want it to delete idle pods before %s without a reply", release.FinishedAt, release.BoundAt)
		}
		for _, issue := range []idleRigIssue{clean, another} {
			line := releaseLine(t, release, issue.pod)
			if line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 || len(rig.releaseAsks(issue.key, issue.role)) != 0 {
				t.Errorf("the idle pod's line is %s, want it deleted without a worker request", lineJSON(line))
			}
		}
	})

	t.Run("the pod with no running role is deleted without an ask", func(t *testing.T) {
		if line := releaseLine(t, release, stopped.pod); line.Outcome != api.ReleaseDeleted || line.Reason != "" || len(line.Asked) != 0 {
			t.Fatalf("the stopped pod's line is %s, want it deleted without an ask", lineJSON(line))
		}
	})

	t.Run("each deleted pod's Sandbox is gone", func(t *testing.T) {
		for _, issue := range []idleRigIssue{clean, another, stopped} {
			if rig.kube.sandbox(issue.pod) != nil {
				t.Errorf("the Sandbox %s of %s is still there", issue.pod, issue.key)
			}
		}
	})

	t.Run("each stopped claim is stored project_release and named with its session", func(t *testing.T) {
		if len(release.Result.Claims) != 2 {
			t.Fatalf("the release names the claims %+v, want the two it stopped", release.Result.Claims)
		}
		for _, issue := range []idleRigIssue{clean, another} {
			line, stored := releaseClaimLine(t, release, rig.token(issue)), rig.api.claim(rig.token(issue))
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
	rig := newIdleRigWith(t, idleRigOptions{BeforeBoot: seedReleaseDispatchHistory},
		idleRigSeed{name: "waiting", roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{StayInTurn: true, WithholdRole: true}})
	waiting := rig.issue("waiting")
	rig.launchReleaseFixtureIssues(waiting)
	if served := rig.stateRelease(); served != nil {
		t.Fatalf("the state before any release carries %v, want no projectRelease", served)
	}

	idleRigEventually(t, "the role to begin the turn the release will hold", func() bool {
		return rig.api.claim(rig.token(waiting)).InTurn
	})
	rig.rejectReleaseAsks(waiting)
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
		if release.FinishedAt.Before(started.BoundAt) || rig.writesCaught(idleRigRejectAnyReleaseAsk) != 1 {
			t.Fatal("the release must wait for the bound without writing a worker request")
		}
		line := releaseLine(t, release, waiting.pod)
		if line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 {
			t.Fatalf("the release's line is %+v, want it deleted at the bound without a worker request", line)
		}
		if line.Commits != nil || line.WorkingCopyChanged != nil || line.Refusal != "" {
			t.Fatalf("a new release served checkout inspection evidence: %s", lineJSON(line))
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
		BeforeBoot: seedReleaseDispatchHistory,
		configure: func(cfg *config.Config) {
			cfg.ControllerLaunch = config.ControllerLaunchDaemon
			cfg.WorkerStopTimeout = releaseTestStopGrace
		},
		controllerPlan: &idleRigPlan{StayInTurn: true},
		releaseTiming:  timing,
	}, idleRigSeed{name: "clean", roles: []claim.Role{claim.RoleImplementer}})
	clean := rig.issue("clean")
	rig.launchReleaseFixtureIssues(clean)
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
	if release, _ := rig.readRelease(); releaseLine(t, release, clean.pod).Outcome != api.ReleaseDeleted {
		t.Fatalf("the issue pod's line is %s, want it deleted before the controller's stop and before the bound", lineJSON(releaseLine(t, release, clean.pod)))
	}
	release, _ := rig.awaitReleaseFinished()
	if rig.logged("supervise: the daemon's end reached a claim in a turn; it cuts off no turn and changes nothing",
		map[string]string{"claim": string(controller), "reason": "the project release stops it to delete its pod"}) > 0 {
		t.Fatalf("the project release's end left the controller's turn running, want the turn cut at once")
	}
	if line := releaseLine(t, release, clean.pod); line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 {
		t.Errorf("the issue pod's line is %s, want it deleted without a worker request", lineJSON(line))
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
	rig := newIdleRigWith(t, idleRigOptions{
		BeforeBoot:    seedReleaseDispatchHistory,
		releaseTiming: timing,
		configure: func(cfg *config.Config) {
			cfg.WorkerStopTimeout = releaseTestStopGrace
		},
	}, idleRigSeed{name: "refused", roles: []claim.Role{claim.RoleImplementer}})
	refused := rig.issue("refused")
	rig.launchReleaseFixtureIssues(refused)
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
	rig = newIdleRigWith(t, idleRigOptions{BeforeBoot: seedReleaseDispatchHistory, orphanSweep: 2 * time.Second, podLoadSettle: idleRigFastPodLoadSettle, releaseTiming: timing,
		configure: func(cfg *config.Config) { cfg.PodUpdateGrace = 30 * time.Minute }},
		idleRigSeed{name: "held", roles: []claim.Role{claim.RoleImplementer, claim.RolePlanner}})
	held = rig.issue("held")
	rig.launchReleaseFixtureIssues(held)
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
	rig := newIdleRigWith(t, idleRigOptions{BeforeBoot: seedReleaseDispatchHistory},
		idleRigSeed{name: "waiting", roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{StayInTurn: true, WithholdRole: true}})
	waiting := rig.issue("waiting")
	rig.launchReleaseFixtureIssues(waiting)
	project := rig.kube.label(waiting.pod, "legion.dev/project")
	lateIssue := rig.cfg.Project + "-99"
	lateToken := rig.roleToken(idleRigIssue{key: lateIssue}, claim.RoleImplementer)
	late, cache, stray := sandbox.SandboxName(lateToken), "legion-"+project+"-cache-late", "legion-"+project+"-stray"

	idleRigEventually(t, "the first pod to be in an active turn", func() bool {
		return rig.api.claim(rig.token(waiting)).InTurn
	})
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
	if line := releaseLine(t, release, waiting.pod); line.Outcome != api.ReleaseDeleted {
		t.Errorf("the first list's pod's line is %+v, want it deleted", line)
	}
	if line := releaseLine(t, release, late); line.Kind != runtime.ProjectSandboxIssue || line.Issue != lateIssue || line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 {
		t.Errorf("the late issue pod's line is %+v, want %s's pod deleted without an ask", line, lateIssue)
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

const idleRigRejectAnyReleaseAsk = "idle_rig_reject_release_asks"

func (r *idleWakeRig) rejectReleaseAsks(issue idleRigIssue) {
	r.t.Helper()
	const refused = "the test refused a project release ask"
	name := idleRigRejectAnyReleaseAsk
	ctx := r.t.Context()
	for _, statement := range []string{
		`create sequence ` + name,
		`create function ` + name + `() returns trigger language plpgsql as $$
			begin
				perform nextval('` + name + `');
				raise exception '` + refused + `';
			end $$`,
		`create trigger ` + name + ` before insert on outbox for each row
			when (new.kind = '` + string(record.OutboxKindUpdateAsk) + `' and new.payload::jsonb->>'round' like 'release:%') execute function ` + name + `()`,
	} {
		if _, err := r.pool.Exec(ctx, statement); err != nil {
			r.t.Fatalf("set up the release ask trigger: %v", err)
		}
	}
	row := mustOutboxRow(r.t, issue.key, record.UpdateAsk{Role: issue.role, Round: "release:1", Pod: issue.pod, Text: "Control"}, time.Now())
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.Enqueue(ctx, tx, row)
	}); err == nil || !strings.Contains(err.Error(), refused) || r.writesCaught(name) != 1 {
		r.t.Fatalf("the control ask returned %v and was caught %d times, want the outbox trigger to refuse it once", err, r.writesCaught(name))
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

func idleRigProcessLines(log string) string {
	var said []string
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, "idle rig role process") {
			said = append(said, line)
		}
	}
	return strings.Join(said, "\n")
}

func seedReleaseDispatchHistory(rig *idleWakeRig) {
	for _, issue := range rig.issues {
		rig.board.mu.Lock()
		payload := rig.board.issueBody(issue.key)
		rig.board.mu.Unlock()
		rig.board.feed(issue.key, 1)
		rig.board.storeNext(map[string]any{
			"issue_key": issue.key, "project": rig.cfg.Project, "seq": 1, "type": "issue.created",
			"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true,
			"created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": payload,
		})
	}
}

func (r *idleWakeRig) requestReleaseFixtureStart(issue idleRigIssue, role claim.Role, task string) api.OperatorClaim {
	r.t.Helper()
	token := r.roleToken(issue, role)
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims",
		api.SpawnRequest{Issue: issue.key, Tree: issue.tree, Role: role, Task: task}, true)
	var spawned api.OperatorClaim
	if err := json.Unmarshal(body, &spawned); err != nil || status != http.StatusOK && status != http.StatusCreated || spawned.Token != token {
		r.t.Fatalf("operator spawn of %s returned %d %s (%v), want the same claim started", token, status, body, err)
	}
	return spawned
}

func (r *idleWakeRig) launchReleaseFixtureIssues(issues ...idleRigIssue) {
	r.t.Helper()
	defer func() {
		if r.t.Failed() {
			r.t.Log(r.diagnose())
		}
	}()
	for _, issue := range issues {
		for _, role := range issue.roles {
			task := ""
			if role == issue.role {
				task = "Start the first turn of this release fixture."
			}
			spawned := r.requestReleaseFixtureStart(issue, role, task)
			idleRigEventually(r.t, "the operator-started worker "+string(spawned.Token)+" registered and ready in its pod", func() bool {
				current := r.api.claim(spawned.Token)
				worker := r.agents.role(issue.key, string(role))
				pod, present := r.aimed().controllerSandboxPodOf(issue.pod)
				return idleRigWorking(current) && current.Generation == spawned.Generation &&
					current.Session != "" && worker.Registered > 0 && worker.Session == current.Session &&
					current.Locator != nil && current.Locator.Claim == spawned.Token && current.Locator.Sandbox != nil &&
					present && pod.uid != "" && current.Locator.Sandbox.PodUID == pod.uid
			})
		}
	}
}

func launchReleaseControlWorker(t *testing.T, timing projectReleaseTiming, plan idleRigPlan) (*idleWakeRig, idleRigIssue, api.OperatorClaim) {
	t.Helper()
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, podLoadSettle: idleRigFastPodLoadSettle,
		BeforeBoot: seedReleaseDispatchHistory, releaseTiming: timing,
	}, idleRigSeed{name: "unheld", roles: []claim.Role{claim.RoleImplementer}, plan: &plan})
	issue := rig.issue("unheld")
	token := rig.token(issue)
	const task = "Start the turn that the project release waits for."
	spawned := rig.requestReleaseFixtureStart(issue, issue.role, task)

	var current api.OperatorClaim
	idleRigEventually(t, "the operator-started worker registered and in its task's turn", func() bool {
		current = rig.api.claim(token)
		worker := rig.agents.role(issue.key, string(issue.role))
		if !current.InTurn || !idleRigWorking(current) || worker.Registered == 0 || worker.Session != current.Session {
			return false
		}
		for _, prompt := range worker.Prompts {
			if strings.Contains(prompt.Text, task) {
				return true
			}
		}
		return false
	})
	pod, present := rig.kube.controllerSandboxPodOf(issue.pod)
	if current.Token != token || current.Session == "" || current.Generation != spawned.Generation ||
		current.Locator == nil || current.Locator.Claim != token || current.Locator.Sandbox == nil ||
		!present || pod.uid == "" || current.Locator.Sandbox.PodUID != pod.uid || current.LastTurnStart == nil {
		t.Fatalf("claim %s is %+v and pod UID is %q; want the operator-started worker in its original pod and turn", token, current, pod.uid)
	}

	// Make the same worker report after this turn starts, then clear its background work.
	plan.Background = []string{"subagent"}
	rig.agents.setPlan(issue.key, string(issue.role), plan)
	idleRigEventually(t, "the worker's activity report after it starts the turn", func() bool {
		report := rig.activityReports()[token]
		return report.generation == current.Generation && report.at.After(*current.LastTurnStart) && report.background
	})
	plan.Background = nil
	rig.agents.setPlan(issue.key, string(issue.role), plan)
	idleRigEventually(t, "the same worker's report that clears its background work", func() bool {
		report := rig.activityReports()[token]
		return report.generation == current.Generation && report.at.After(*current.LastTurnStart) && !report.background
	})
	rig.requireReleaseControlWorker(current)
	return rig, issue, current
}

func (r *idleWakeRig) requireReleaseControlWorker(original api.OperatorClaim) {
	r.t.Helper()
	now := r.api.claim(original.Token)
	if now.Token != original.Token || !now.InTurn || now.Generation != original.Generation || now.Session != original.Session ||
		!reflect.DeepEqual(now.Locator, original.Locator) || !reflect.DeepEqual(now.LastTurnStart, original.LastTurnStart) {
		r.t.Fatalf("claim %s changed during the held turn: started with %+v, now %+v", original.Token, original, now)
	}
	holder, err := notify.New(r.listener.url, "").RoleHolder(r.t.Context(), string(original.Token))
	if err != nil || holder.Session != "" {
		r.t.Fatalf("role holder of %s = %+v, %v; want the listener to report no holder", original.Token, holder, err)
	}
}

func TestAnAuthorizedReleaseDeletesAtTheBoundEvenWithoutAWorkerReply(t *testing.T) {
	t.Parallel()
	bound, timing := releaseStopTiming()
	rig, unheld, original := launchReleaseControlWorker(t, timing, idleRigPlan{StayInTurn: true, WithholdRole: true})
	token, originalPodUID := original.Token, original.Locator.Sandbox.PodUID
	rig.rejectReleaseAsks(unheld)

	started := rig.startRelease("15s")
	bound.AwaitArmedAt(t, "the active worker's release timer", started.BoundAt)
	bound.Set(started.BoundAt.Add(-time.Nanosecond))
	idleRigEventually(t, "the active worker's pod listed as waiting before the authorized bound", func() bool {
		before, _ := rig.readRelease()
		line, listed := releaseLineNow(before, unheld.pod)
		pod, present := rig.kube.controllerSandboxPodOf(unheld.pod)
		if before.FinishedAt != nil || !present || pod.uid != originalPodUID || listed && line.Outcome != api.ReleaseWaiting {
			t.Fatalf("before the authorized bound the pod UID is %q and the release reads %+v; want the original pod %q waiting with its worker still in turn",
				pod.uid, before, originalPodUID)
		}
		return listed
	})
	rig.requireReleaseControlWorker(original)
	bound.Set(started.BoundAt)
	release, raw := rig.awaitReleaseFinished()
	line := releaseLine(t, release, unheld.pod)
	if release.FinishedAt.Before(started.BoundAt) || line.Outcome != api.ReleaseDeleted || rig.kube.sandbox(unheld.pod) != nil {
		t.Fatalf("authorized release %d finished at %s with Sandbox present=%t and line %s; want deletion at bound %s without a worker reply",
			release.ID, release.FinishedAt, rig.kube.sandbox(unheld.pod) != nil, lineJSON(line), started.BoundAt)
	}
	idleRigEventually(t, "the original pod gone from the Kubernetes API", func() bool {
		return !rig.kube.pod(unheld.pod)
	})
	ended := releaseClaimLine(t, release, token)
	if !rig.claimReleaseStopped(token) || ended.Ended != api.ReleasedClaimStopped || !ended.BootStarts || ended.Session != original.Session {
		t.Fatalf("the release claim line is %+v; want a recorded project release stop that boots again", ended)
	}
	fields := map[string]string{"issue": unheld.key, "round": fmt.Sprintf("release:%d", started.ID)}
	if attempts := rig.logged("outbox update ask of the running project release waits: no live session holds the role yet", fields); attempts != 0 {
		t.Errorf("the passive release attempted %d publishes to the unheld worker", attempts)
	}
	if caught := rig.writesCaught(idleRigRejectAnyReleaseAsk); caught != 1 || len(line.Asked) != 0 || len(rig.releaseAsks(unheld.key, unheld.role)) != 0 {
		t.Errorf("the release line is %s and the outbox trigger saw %d writes; want no worker request and only the synthetic control write", lineJSON(line), caught)
	}
	for _, field := range []string{"commits", "workingCopyChanged", "refusal"} {
		if strings.Contains(string(raw), `"`+field+`":`) {
			t.Errorf("the new release served checkout inspection evidence in %s: %s", field, raw)
		}
	}
}
