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
	r.reportRunningTasks()
	return started
}

// reportOnceRecorded waits until the release after the previous one is recorded and running, and then
// reports the running roles' tasks, but for the issues to leave; it reports nothing when ended says the
// command ended first. The tasks are reported only once the release is recorded: a release keeps each
// update round from replacing a pod, so a report frees a pod only through the release.
func (r *idleWakeRig) reportOnceRecorded(previous int64, ended func() bool, leave ...idleRigIssue) {
	r.t.Helper()
	recorded := false
	idleRigEventually(r.t, "the release recorded, or the release command's end", func() bool {
		release, ok := r.releaseNow()
		recorded = ok && release.ID != previous && !release.DryRun && release.FinishedAt == nil && release.EndedAt == nil
		return recorded || ended()
	})
	if recorded {
		r.reportRunningTasks(leave...)
	}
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
	body := r.api.stateBody()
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

func (r *idleWakeRig) endBackground(issue idleRigIssue, role claim.Role) {
	plan := r.agents.planOf(issue.key, string(role))
	plan.Background = nil
	r.agents.setPlan(issue.key, string(role), plan)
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

// releaseHeldPlan is a role whose activity reports name a running subagent: a release holds its pod up to the bound.
var releaseHeldPlan = idleRigPlan{TakeTurn: true, Background: []string{"subagent"}}

// readNoWorkspace fails the test if the role of a pod saw a read of its workspace through its shim.
func (r *idleWakeRig) readNoWorkspace(t *testing.T, issue idleRigIssue) {
	t.Helper()
	if reads := r.agents.role(issue.key, string(issue.role)).Reads; len(reads) != 0 {
		t.Errorf("the %s of %s saw %d reads of its workspace through its shim, want none", issue.role, issue.key, len(reads))
	}
}

func TestProjectReleaseTakesEachPodOfTheProject(t *testing.T) {
	t.Parallel()
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	rig := newIdleWakeRig(t, map[string]idleRigPlan{"worked": {TakeTurn: true}}, "clean", "worked", "unread")
	clean, worked, unread := rig.issue("clean"), rig.issue("worked"), rig.issue("unread")
=======
	rig := newIdleWakeRig(t, map[string]idleRigPlan{
		"unpushed": {TakeTurn: true, Background: []string{"subagent"}},
	}, "clean", "unpushed", "unread")
	clean, unpushed, unread := rig.issue("clean"), rig.issue("unpushed"), rig.issue("unread")
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	if status, body := rig.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.token(unread))+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("stop %s = %d; body %s", rig.token(unread), status, body)
	}
	idleRigEventually(t, "the stopped claim queued with no process", func() bool {
		c := rig.api.claim(rig.token(unread))
		return c.State == string(api.ClaimQueued) && c.Locator == nil
	})
	// A started agent's task with no report holds its pod with no bound; startRelease reports each running
	// role's task, once the worked role's turn on it has ended.
	idleRigEventually(t, "the end of the turn of "+worked.key+"'s role", func() bool {
		return rig.api.claim(rig.token(worked)).LastTurnEnd != nil
	})
	// A Sandbox of another project's issue in the same namespace: the release names, stops and deletes nothing of it.
	const foreign = "legion-other-other-7"
	rig.kube.putSandbox(foreign, map[string]string{"legion.dev/project": "other", "legion.dev/issue": "OTHER-7", "legion.dev/tree": "OTHER-7"})

	before := map[string]string{}
	for _, issue := range []idleRigIssue{clean, worked, unread} {
		if before[issue.pod] = sandboxUID(rig.kube.sandbox(issue.pod)); before[issue.pod] == "" {
			t.Fatalf("the Sandbox %s of %s stands with no uid before the release", issue.pod, issue.key)
		}
	}
	started := rig.startRelease("45s")
	idleRigEventually(t, "the release deleting the quiet pods while the active pod's role reports a running subagent", func() bool {
		release, ok := rig.releaseNow()
		if !ok {
			return false
		}
		line, listed := releaseLineNow(release, unpushed.pod)
		if listed && line.Outcome != api.ReleaseWaiting {
			t.Fatalf("the release ended the active pod as %s while its role reports a running subagent, want it held", lineJSON(line))
		}
		cleanLine, cleanListed := releaseLineNow(release, clean.pod)
		unreadLine, unreadListed := releaseLineNow(release, unread.pod)
		return listed && cleanListed && cleanLine.Deleted() && unreadListed && unreadLine.Deleted()
	})
	if rig.kube.sandbox(unpushed.pod) == nil {
		t.Fatalf("the active pod's Sandbox is gone while its role reports a running subagent")
	}
	rig.endBackground(unpushed, unpushed.role)
	release, _ := rig.awaitReleaseFinished()
	if release.ID != started.ID {
		t.Fatalf("the release finished as %d, want the one started, %d", release.ID, started.ID)
	}

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	t.Run("each pod is deleted with no read of its workspace and nobody asked", func(t *testing.T) {
		for _, issue := range []idleRigIssue{clean, worked, unread} {
			if line := releaseLine(t, release, issue.pod); line.Outcome != api.ReleaseDeleted || line.Commits != nil || line.WorkingCopyChanged != nil ||
				line.Refusal != "" || line.Reason != "" || len(line.Asked) != 0 {
				t.Errorf("the line of %s is %s, want it deleted with no read of its workspace and nobody asked", issue.pod, lineJSON(line))
			}
			if asks := rig.releaseAsks(issue.key, issue.role); len(asks) != 0 {
				t.Errorf("the role of %s was given %d release asks, want none", issue.pod, len(asks))
			}
			rig.readNoWorkspace(t, issue)
		}
	})

	t.Run("each deleted pod's Sandbox is gone, though the finish may start a new one", func(t *testing.T) {
		for _, issue := range []idleRigIssue{clean, worked, unread} {
			if sandboxUID(rig.kube.sandbox(issue.pod)) == before[issue.pod] {
=======
	t.Run("the quiet pod is deleted", func(t *testing.T) {
		if line := releaseLine(t, release, clean.pod); line.Outcome != api.ReleaseDeleted {
			t.Fatalf("the quiet pod's line is %+v, want deleted", line)
		}
	})

	t.Run("the active pod is held while its role reports background work, then deleted before the bound", func(t *testing.T) {
		if line := releaseLine(t, release, unpushed.pod); line.Outcome != api.ReleaseDeleted {
			t.Fatalf("the active pod's line is %+v, want deleted", line)
		}
		if release.FinishedAt.After(release.BoundAt) {
			t.Fatalf("the release finished at %s, after the bound %s, want it finished once the role's background work ended", release.FinishedAt, release.BoundAt)
		}
	})

	t.Run("the pod without a process is deleted", func(t *testing.T) {
		if line := releaseLine(t, release, unread.pod); line.Outcome != api.ReleaseDeleted {
			t.Fatalf("the pod's line is %s, want deleted", lineJSON(line))
		}
	})

	t.Run("each deleted pod's Sandbox is gone", func(t *testing.T) {
		for _, issue := range []idleRigIssue{clean, unpushed, unread} {
			if rig.kube.sandbox(issue.pod) != nil {
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
				t.Errorf("the Sandbox %s of %s is still there", issue.pod, issue.key)
			}
		}
	})

	t.Run("another project's Sandbox has no line and stands", func(t *testing.T) {
		if line, listed := releaseLineNow(release, foreign); listed {
			t.Errorf("the release names %s, a Sandbox of another project, as %s; want no line of it", foreign, lineJSON(line))
		}
		if rig.kube.sandbox(foreign) == nil {
			t.Errorf("the Sandbox %s of another project is gone after the release, want it standing", foreign)
		}
	})

	t.Run("each stopped claim is stored project_release and named with its session, and the finish starts it again", func(t *testing.T) {
		if len(release.Result.Claims) != 2 {
			t.Fatalf("the release names the claims %+v, want the two it stopped", release.Result.Claims)
		}
		for i, issue := range []idleRigIssue{clean, worked} {
			line, stored := release.Result.Claims[i], rig.api.claim(rig.token(issue))
			if line.Token != rig.token(issue) || line.Issue != issue.key || line.Role != issue.role || line.Session == "" ||
				line.Session != stored.Session || line.Ended != api.ReleasedClaimStopped || !line.BootStarts {
				t.Errorf("the claim line %+v, want %s's implementer on session %q, ended project_release, which the boot starts", line, issue.key, stored.Session)
			}
			idleRigEventually(t, "the finish starting the claim of "+issue.key+" again, its release mark cleared and in no round", func() bool {
				stored = rig.api.claim(rig.token(issue))
				return stored.State != string(api.ClaimQueued) && !rig.claimReleaseStopped(rig.token(issue)) && stored.UpdateRound == ""
			})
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

func sandboxUID(object map[string]any) string {
	meta, _ := object["metadata"].(map[string]any)
	uid, _ := meta["uid"].(string)
	return uid
}

func TestProjectReleaseShowsInTheStateWithItsResult(t *testing.T) {
	t.Parallel()
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	rig := newIdleWakeRig(t, map[string]idleRigPlan{"waiting": releaseHeldPlan}, "waiting")
=======
	rig := newIdleWakeRig(t, map[string]idleRigPlan{"waiting": {TakeTurn: true, Background: []string{"subagent"}}}, "waiting")
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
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
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
		if line.Outcome != api.ReleaseDeleted || line.Commits != nil || len(line.Asked) != 0 {
			t.Fatalf("the release's line is %s, want it deleted with no read of its workspace and nobody asked", lineJSON(line))
		}
		if release.FinishedAt.Before(release.BoundAt) {
			t.Fatalf("the release finished at %s, before its bound %s, while the pod's role reported a running subagent", release.FinishedAt, release.BoundAt)
=======
		if line.Outcome != api.ReleaseDeleted {
			t.Fatalf("the release's line is %+v, want deleted at the bound", line)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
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
	// The finish's read of the task roster may already have started the claim again in the pod it
	// left, so only its mark says how the release left it.
	if marked := r.claimReleaseStopped(token); marked {
		r.t.Errorf("the claim is stored with the release mark, want no mark")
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
	release, _ := rig.awaitReleaseFinished()
	if rig.logged("supervise: the daemon's end reached a claim in a turn; it cuts off no turn and changes nothing",
		map[string]string{"claim": string(controller), "reason": "the project release stops it to delete its pod"}) > 0 {
		t.Fatalf("the project release's end left the controller's turn running, want the turn cut at once")
	}
	if line := releaseLine(t, release, clean.pod); line.Outcome != api.ReleaseDeleted {
		t.Errorf("the clean pod's line is %+v, want deleted", line)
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
		BeforeBoot: (*idleWakeRig).seedReleaseStarts,
		configure:  func(cfg *config.Config) { cfg.PodUpdateGrace = 30 * time.Minute }},
		idleRigSeed{name: "held", roles: []claim.Role{claim.RoleImplementer, claim.RolePlanner}, plan: &idleRigPlan{TakeTurn: true}})
	held = rig.issue("held")
	rig.launchAll()
	implementer, planner = rig.roleToken(held, claim.RoleImplementer), rig.roleToken(held, claim.RolePlanner)
	idleRigEventually(t, "the end of the start task's turn of each role of "+held.key, func() bool {
		claims := rig.claimsByToken()
		return claims[implementer].LastTurnEnd != nil && !claims[implementer].InTurn &&
			claims[planner].LastTurnEnd != nil && !claims[planner].InTurn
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
		if marked := rig.claimReleaseStopped(token); marked {
			t.Errorf("the left pod's claim %s is stored with the release mark, want no mark", token)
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
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	rig := newIdleWakeRig(t, map[string]idleRigPlan{"waiting": releaseHeldPlan}, "waiting")
=======
	rig := newIdleWakeRig(t, map[string]idleRigPlan{"waiting": {TakeTurn: true, Background: []string{"subagent"}}}, "waiting")
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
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
	if line := releaseLine(t, release, waiting.pod); line.Outcome != api.ReleaseDeleted {
		t.Errorf("the first list's pod's line is %+v, want deleted", line)
	}
	if line := releaseLine(t, release, late); line.Kind != runtime.ProjectSandboxIssue || line.Issue != lateIssue || line.Outcome != api.ReleaseDeleted {
		t.Errorf("the late issue pod's line is %+v, want %s's pod deleted", line, lateIssue)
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
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
=======

func TestProjectReleaseDeletesAPodWhoseHoldingRoleExits(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, map[string]idleRigPlan{
		"ended": {TakeTurn: true, Background: []string{"subagent"}},
	}, "ended")
	ended := rig.issue("ended")

	rig.startRelease("15s")
	idleRigEventually(t, "the release holding the pod while its role reports a running subagent", func() bool {
		release, ok := rig.releaseNow()
		if !ok {
			return false
		}
		line, listed := releaseLineNow(release, ended.pod)
		return listed && line.Outcome == api.ReleaseWaiting
	})
	rig.stopRole(ended)
	release, _ := rig.awaitReleaseFinished()
	if line := releaseLine(t, release, ended.pod); line.Outcome != api.ReleaseDeleted {
		t.Fatalf("the pod's line is %s, want deleted after its role exited", lineJSON(line))
	}
	if rig.kube.sandbox(ended.pod) != nil {
		t.Error("the pod's Sandbox is still there")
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
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
