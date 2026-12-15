package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheWholeDaemonKeepsPauseHoldsAndOwedLaunches(t *testing.T) {
	t.Parallel()
	t.Run("an earlier hold protects both launches", func(t *testing.T) {
		r := newPauseDaemonRig(t, func(cfg *config.Config) { cfg.AdmissionCap = 8 })
		issue := r.issue(1)
		first, second := r.token(issue, claim.RoleArchitect), r.token(issue, claim.RoleImplementer)
		r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleArchitect, supervise.StateIdle), r.running(issue, claim.RoleImplementer, supervise.StateIdle))
		r.boot()
		paused := r.pauseProject()
		for _, token := range []claim.Token{first, second} {
			r.awaitState(token, supervise.StateSuspended, "the pause stops the role")
		}
		if !r.openPodHold(issue) {
			t.Fatal("the pause did not hold the issue's pod")
		}
		for _, token := range []claim.Token{first, second} {
			r.applyFact("listener", "wake-"+string(token), intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: r.clock.Now(), Report: "held wake"})
		}
		testwait.Eventually(t, "both wakes to be held by the pause", func() bool {
			state := r.state()
			return state.Paused != nil && len(state.Paused.Held) >= 2
		})
		beforeFirst, beforeSecond := len(r.rt.launchesOf(first)), len(r.rt.launchesOf(second))
		r.resumeProject()
		testwait.Eventually(t, "one wake to launch and another to wait", func() bool {
			return len(r.rt.launchesOf(first))+len(r.rt.launchesOf(second)) > beforeFirst+beforeSecond && len(r.state().WakesWaiting) > 0
		})
		pauseProofRecord(t, r, issue, claim.RoleArchitect, claim.RoleImplementer)
		secondPause := r.pauseProject()
		if secondPause.ID == paused.ID {
			t.Fatal("the second pause reused the first pause")
		}
		if count := r.count(`select count(*) from project_pause_pod_holds where issue = $1 and pause_id = $2 and ended_at is null`, issue, paused.ID); count != 1 {
			t.Fatalf("the first pause's standing holds = %d, want 1 after the second pause", count)
		}
		testwait.Eventually(t, "the first hold to name both owed roles after the second pause", func() bool {
			holds, err := r.st.PausePodHoldsSince(r.ctx, r.cfg.Project, r.clock.Now().Add(-time.Hour), r.clock.Now(), []string{issue})
			if err != nil {
				return false
			}
			for _, hold := range holds {
				if hold.Pause == paused.ID && slices.Contains(hold.Owed, claim.RoleArchitect) && slices.Contains(hold.Owed, claim.RoleImplementer) {
					return true
				}
			}
			return false
		})
		if deleted, _ := r.rt.podReads(); len(deleted) != 0 {
			t.Fatalf("the held pod was deleted: %v", deleted)
		}
		r.resumeProject()
		// The first role owns the pod-start gate until its shim reports ready.
		// Let it report ready so the other role can start in the same pod.
		if len(r.rt.launchesOf(first)) > beforeFirst {
			r.ready(first)
		} else {
			r.ready(second)
		}
		// Registration arms the pod-start gate's settle timer on the rig's clock.
		r.clock.advance(time.Minute)
		r.awaitLaunch(first, beforeFirst+1)
		r.awaitLaunch(second, beforeSecond+1)
		holds, err := r.st.PausePodHoldsSince(r.ctx, r.cfg.Project, r.clock.Now().Add(-time.Hour), r.clock.Now(), []string{issue})
		if err != nil || len(holds) == 0 {
			t.Fatalf("the sweep's hold for %s = %+v, %v", issue, holds, err)
		}
		pauseProofRecord(t, r, issue, claim.RoleArchitect, claim.RoleImplementer)
		if len(r.rt.launchesOf(first)) < beforeFirst+1 || len(r.rt.launchesOf(second)) < beforeSecond+1 {
			t.Fatal("a role the pause owed a launch was not launched")
		}
		t.Logf("pause %d then %d: launches %s=%d %s=%d; sweep holds=%d", paused.ID, secondPause.ID, first, len(r.rt.launchesOf(first)), second, len(r.rt.launchesOf(second)), len(holds))
	})
	t.Run("queued claim keeps its pod", func(t *testing.T) {
		r := newPauseDaemonRig(t, func(cfg *config.Config) {
			cfg.AdmissionCap = 8
			cfg.ControllerLaunch = config.ControllerLaunchOperator
		})
		r.o.orphanSweep = time.Second
		r.o.controllerFirstWake = time.Hour
		issue := r.issue(1)
		owner := r.token(issue, claim.RoleArchitect)
		token := r.token(issue, claim.RoleImplementer)
		worker := inPodRound(r.running(issue, claim.RoleArchitect, supervise.StateIdle), r.clock.Now())
		r.seed(r.root(issue, phase.Implementing), worker)
		r.rt.ScriptIssuePod(issue, worker.Locator.Sandbox.PodUID)
		// After the resume the hold stands on a pod no role still needs (the owner's stop owed it no
		// launch), so the round over the pod's drift may replace it once the read of every head finds
		// no work, and the replacement ends the hold. That is the product's rule; the check below reads
		// the hold right after the resume, so a sweep that came first would fail it. Until this daemon
		// stops, the sweep reads the pod as unread and decides nothing; the next boot reads the drift.
		r.rt.FailPodDrift(errors.New("the pod is unread until the first daemon stops"))
		r.boot()
		r.pauseProject()
		r.awaitState(owner, supervise.StateSuspended, "the pause stops the round owner")
		r.resumeProject()
		if !r.openPodHold(issue) {
			t.Fatal("the resumed pause did not leave its pod hold")
		}
		// A never-launched claim remains queued across the restart. The stopped
		// architect keeps the existing round's identity without keeping a process.
		r.d.stop()
		r.rt.FailPodDrift(nil)
		queued := supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue,
			Role: claim.RoleImplementer, State: supervise.StateQueued}
		if err := r.st.PutClaim(r.ctx, queued); err != nil {
			t.Fatal(err)
		}
		if n := r.count(`select count(*) from claims where token = $1 and state = 'suspended' and update_round <> ''`, string(owner)); n != 1 {
			t.Fatalf("suspended round owner = %d, want 1", n)
		}
		r.clock.advance(2 * pauseRigIdleMinutes * time.Minute)
		rebindHeldPorts(t, &r.cfg)
		r.boot()
		r.awaitFullSweep()
		r.awaitFullSweep()
		if replaced := r.replacedPods(issue); replaced != 0 {
			t.Fatalf("the queued claim's held pod was replaced %d times", replaced)
		}
		if !r.openPodHold(issue) {
			t.Fatal("the queued claim's pause hold ended")
		}
		served := pauseProofRecord(t, r, issue, claim.RoleImplementer)
		if got := served.Workers[claim.RoleImplementer].Claim.State; got != string(supervise.StateQueued) {
			t.Fatalf("record route serves implementer state %q, want queued", got)
		}
	})
	t.Run("the second owed role keeps the no-process pod", func(t *testing.T) { owedRoundKeepsPod(t, false) })
	t.Run("an earlier hold keeps the later owed role", func(t *testing.T) { owedRoundKeepsPod(t, true) })
}

func pauseProofRecord(t *testing.T, r *pauseDaemonRig, issue string, roles ...claim.Role) api.Issue {
	t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/issues/"+issue+"/record", nil, false)
	var got api.Issue
	if status != http.StatusOK || json.Unmarshal(body, &got) != nil || got.Key != issue || got.Tree != issue || got.Generation != 1 {
		t.Fatalf("record route for %s = %d %s, want its root record at generation 1", issue, status, body)
	}
	for _, role := range roles {
		if role == claim.RoleArchitect {
			if got.Architect == nil || got.Architect.State == "" {
				t.Fatalf("record route for %s has no architect state: %s", issue, body)
			}
			continue
		}
		worker, ok := got.Workers[role]
		if !ok || worker.Claim.State == "" {
			t.Fatalf("record route for %s has no state for %s: %s", issue, role, body)
		}
	}
	return got
}
