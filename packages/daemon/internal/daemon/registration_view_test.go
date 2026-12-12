package daemon

// These proofs use only baseline-compatible routes, events and raw response bytes. Entry numbers
// are resolved from their slugs so the same test can run as a negative control on an older build.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABootedDaemonShowsAStartingClaimAndNamesNoSuspenderToASession(t *testing.T) {
	t.Parallel()

	t.Run("launching-provision-bound-shim-base-bound-timeout-and-older-readers", func(t *testing.T) {
		r := registrationRig(t, nil)
		r.rt.ProvisionGrace = 20 * time.Minute
		issue := r.issue(1)
		c := r.unfinished(issue, claim.RoleArchitect)
		r.seed(r.root(issue, phase.Implementing), c)
		r.boot()
		testwait.Eventually(t, "the unfinished architect's process to launch", func() bool { return r.claim(c.Token).Locator != nil && len(r.rt.launchesOf(c.Token)) == 1 })
		r.machine(c.Token).Wait()
		launch := lastLaunch(t, r.rt.Runtime, c.Token)
		base := r.cfg.WorkerBootTimeout * time.Duration(r.cfg.WorkerBootRegistrationDeadlineIntervals)
		launchedAt := r.rt.launchesOf(c.Token)[0].at
		entry := registrationEntry("claim-registration-view", 1)
		for _, contract := range []int{entry, api.DaemonAPIVersion()} {
			for route, body := range registrationBodies(t, r, issue, contract, "") {
				view := registrationClaim(t, body, route == "state", issue, claim.RoleArchitect)
				wantRegistration(t, route, view, launchedAt.Add(base+r.rt.ProvisionGrace), 0, r.cfg.LaunchFailureLimit)
			}
		}
		for route, body := range registrationBodies(t, r, issue, entry-1, "") {
			view := registrationClaim(t, body, route == "state", issue, claim.RoleArchitect)
			wantNoRegistration(t, route+" below the entry", view)
			readOlderRegistrationClaim(t, view)
			// Both complete response bodies also parse through the baseline API's route readers.
			if route == "state" {
				var read api.State
				if err := json.Unmarshal(body, &read); err != nil {
					t.Errorf("older state reader: %v", err)
				}
			} else {
				var read api.Issue
				if err := json.Unmarshal(body, &read); err != nil {
					t.Errorf("older record reader: %v", err)
				}
			}
		}
		// The observed route deliberately exposes only claim state, not the full claim view.
		status, observed := registrationRequest(t, r, http.MethodGet, "/legion/v1/state?view=observed", nil, api.DaemonAPIVersion(), "")
		if status != http.StatusOK {
			t.Fatalf("observed state = %d: %s", status, observed)
		}
		wantNoRegistration(t, "observed state", registrationClaim(t, observed, true, issue, claim.RoleArchitect))

		r.clock.advance(time.Minute)
		helloAt := r.clock.Now()
		r.dialShim(launch.BootToken)
		r.awaitState(c.Token, supervise.StateShimConnected, "the first shim hello")
		r.machine(c.Token).Wait()
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion(), "") {
			wantRegistration(t, route, registrationClaim(t, body, route == "state", issue, claim.RoleArchitect), helloAt.Add(base), 0, r.cfg.LaunchFailureLimit)
		}
		r.clock.advanceTo(helloAt.Add(base))
		testwait.Eventually(t, "the registration timeout to relaunch the unregistered agent", func() bool {
			return r.claim(c.Token).Generation > launch.Generation && len(r.rt.launchesOf(c.Token)) == 2
		})
		r.machine(c.Token).Wait()
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion(), "") {
			wantRegistration(t, route+" after timeout", registrationClaim(t, body, route == "state", issue, claim.RoleArchitect), r.rt.launchesOf(c.Token)[1].at.Add(base+r.rt.ProvisionGrace), 1, r.cfg.LaunchFailureLimit)
		}
	})

	t.Run("stored-count-and-stale-incarnation-never-borrow-a-live-timer", func(t *testing.T) {
		r := registrationRig(t, nil)
		issue := r.issue(1)
		c := r.running(issue, claim.RoleArchitect, supervise.StateLaunching)
		r.seed(r.root(issue, phase.Implementing), c)
		r.boot()
		stored := r.claim(c.Token)
		stored.Budgets.LaunchFailures = 2
		if err := r.st.PutClaim(r.ctx, supervise.StoredClaim(stored)); err != nil {
			t.Fatalf("write the stored count: %v", err)
		}
		deadline := r.clock.Now().Add(r.cfg.WorkerBootTimeout * time.Duration(r.cfg.WorkerBootRegistrationDeadlineIntervals))
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion(), "") {
			wantRegistration(t, route+" stored count", registrationClaim(t, body, route == "state", issue, claim.RoleArchitect), deadline, 2, r.cfg.LaunchFailureLimit)
		}
		older := stored
		loc, pod := *stored.Locator, *stored.Locator.Sandbox
		pod.Generation++
		loc.Sandbox, loc.Incarnation = &pod, runtime.SandboxIncarnation(pod.PodUID, pod.Generation)
		older.Locator = &loc
		if err := r.st.PutClaim(r.ctx, supervise.StoredClaim(older)); err != nil {
			t.Fatalf("write another stored incarnation: %v", err)
		}
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion(), "") {
			wantNoRegistration(t, route+" stale incarnation", registrationClaim(t, body, route == "state", issue, claim.RoleArchitect))
		}
	})

	t.Run("pacing-wait-has-no-registration-deadline", func(t *testing.T) {
		r := registrationRig(t, func(cfg *config.Config) { cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 8, 1 })
		for i := 1; i <= 2; i++ {
			issue := r.issue(i)
			r.seed(r.root(issue, phase.Implementing), r.unfinished(issue, claim.RoleArchitect))
		}
		r.boot()
		var waiting api.WakeWaiting
		testwait.Eventually(t, "one unfinished launch to wait in the pacing", func() bool {
			for _, wake := range r.state().WakesWaiting {
				if wake.Kind == supervise.WakeLaunch {
					waiting = wake
					return true
				}
			}
			return false
		})
		if len(r.rt.launchesOf(waiting.Claim)) != 0 {
			t.Fatal("the pacing waiter already started")
		}
		for route, body := range registrationBodies(t, r, waiting.Issue, api.DaemonAPIVersion(), "") {
			view := registrationClaim(t, body, route == "state", waiting.Issue, waiting.Role)
			wantNoRegistration(t, route+" pacing wait", view)
			// The body names the wake beside the claim it will wake, so it was read during the wait.
			if _, waits := view["wake"]; !waits {
				t.Errorf("%s: the paced %s names no wake: the body was not read during its wait", route, waiting.Claim)
			}
		}
	})

	t.Run("paced-relaunch-over-its-recorded-old-process-has-no-registration-deadline", func(t *testing.T) {
		r := registrationRig(t, func(cfg *config.Config) { cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 8, 1 })
		issue := r.issue(1)
		c := r.unfinished(issue, claim.RoleArchitect)
		r.seed(r.root(issue, phase.Implementing), c)
		r.boot()
		// The burst lets the boot's launch straight out, and the deadline watches its process.
		testwait.Eventually(t, "the boot's launch, which the burst lets out", func() bool {
			launched := r.claim(c.Token)
			return len(r.rt.launchesOf(c.Token)) == 1 && launched.State == supervise.StateLaunching && launched.Locator != nil
		})
		r.machine(c.Token).Wait()
		old := *r.claim(c.Token).Locator
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion(), "") {
			view := registrationClaim(t, body, route == "state", issue, claim.RoleArchitect)
			for _, key := range registrationViewKeys {
				if _, carried := view[key]; !carried {
					t.Errorf("%s: the launched architect carries no %s before its process dies", route, key)
				}
			}
		}
		// The runtime's sweep reports the process gone, and the daemon posts that to the claim's
		// machine as it posts every report: a death, whose relaunch the pacing parks for the
		// interval after the burst, since the test clock stands still. Until that relaunch's turn
		// the claim records the process it will replace, here and in the store.
		r.rt.Emit(runtime.Observation{Locator: old, Kind: runtime.Gone, At: r.clock.Now()})
		testwait.Eventually(t, "the death's relaunch to wait in the pacing over the old process", func() bool {
			return registrationPacedOverProcess(r, c.Token, old.Incarnation)
		})
		r.machine(c.Token).Wait()
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion(), "") {
			view := registrationClaim(t, body, route == "state", issue, claim.RoleArchitect)
			wantNoRegistration(t, route+" paced relaunch over its recorded process", view)
			// The same body shows the death, the process the stored claim still records and the
			// wake that waits to replace it, so it was read during the paced wait over that process.
			if locator, _ := view["locator"].(map[string]any); locator == nil || locator["incarnation"] != old.Incarnation {
				t.Errorf("%s: the paced architect records the process %v, want the old one %s", route, view["locator"], old.Incarnation)
			}
			if _, died := view["lastDeathAt"]; !died {
				t.Errorf("%s: the paced architect records no death: the body was read before the death was written", route)
			}
			if _, waits := view["wake"]; !waits {
				t.Errorf("%s: the paced architect names no wake: the body was not read during its wait", route)
			}
		}
		if !registrationPacedOverProcess(r, c.Token, old.Incarnation) {
			t.Fatalf("%s's relaunch left the pacing while the bodies were read: they prove nothing of the wait", c.Token)
		}
	})

	t.Run("pod-start-wait-has-no-registration-deadline", func(t *testing.T) {
		r := registrationRig(t, nil)
		issue := r.issue(1)
		architectClaim, implementerClaim := r.unfinished(issue, claim.RoleArchitect), r.unfinished(issue, claim.RoleImplementer)
		r.seed(r.root(issue, phase.Implementing), architectClaim, implementerClaim)
		r.boot()
		architect, implementer := architectClaim.Token, implementerClaim.Token
		seeded := map[claim.Token]uint64{architect: architectClaim.Generation, implementer: implementerClaim.Generation}
		var waiting, started claim.Token
		var parkedAt uint64
		testwait.Eventually(t, "one role to wait at its issue pod's gate behind the other role's start", func() bool {
			for _, pair := range [][2]claim.Token{{architect, implementer}, {implementer, architect}} {
				if generation, parked := registrationPodParked(r, pair[0], pair[1], seeded[pair[0]]); parked {
					waiting, started, parkedAt = pair[0], pair[1], generation
					return true
				}
			}
			return false
		})
		r.machine(waiting).Wait()
		waitingRole, startedRole := r.claim(waiting).Role, r.claim(started).Role
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion(), "") {
			wantNoRegistration(t, route+" pod-start wait", registrationClaim(t, body, route == "state", issue, waitingRole))
			// The role whose start holds the gate is watched for registration in the same body, so
			// the absence above is the wait's and not a body that shows no deadline at all.
			startedView := registrationClaim(t, body, route == "state", issue, startedRole)
			for _, key := range registrationViewKeys {
				if _, carried := startedView[key]; !carried {
					t.Errorf("%s: the started %s carries no %s beside the waiting %s", route, startedRole, key, waitingRole)
				}
			}
		}
		// The park ends only by its grant, which starts a process, or by a decision that drops its
		// wake; the same try's generation with still no launch says the bodies were read while it
		// waited at the gate.
		if generation, parked := registrationPodParked(r, waiting, started, seeded[waiting]); !parked || generation != parkedAt {
			t.Fatalf("%s left its pod's gate while the bodies were read (generation %d, then %d): they prove nothing of the wait",
				waiting, parkedAt, generation)
		}
	})

	t.Run("current-session-actions-hide-sources-operator-keeps-them-and-refuses-session-grants", func(t *testing.T) {
		r, issue := registrationPrivacyRig(t)
		controller := registrationController(t, r)
		role := registrationRole(t, r, r.token(issue, claim.RolePlanner))
		newest, old := api.DaemonAPIVersion(), registrationEntry("claim-registration-view", 1)-1
		registrationAction(t, r, controller, "suspend", issue, claim.RoleImplementer, newest, true, false, true)
		// The architect stands for the idle claim the controller suspends and resumes: a reviewer's
		// launch also reads its recorded pull request from GitHub (workflowRuntime.reviewCommits),
		// which this rig records none of, so its resume would never record a process.
		registrationAction(t, r, controller, "suspend", issue, claim.RoleArchitect, newest, false, true, true)
		tester := r.token(issue, claim.RoleTester)
		if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(tester)+"/suspend", nil, true); status != http.StatusOK {
			t.Fatalf("operator suspend = %d: %s", status, body)
		}
		for _, reader := range []registrationSession{controller, role} {
			for _, contract := range []int{old, newest} {
				for route, body := range registrationBodies(t, r, issue, contract, reader.grant(t, r)) {
					wantSessionPrivacy(t, route, body)
				}
			}
		}
		status, refused := registrationRequest(t, r, http.MethodPost, "/legion/v1/agents/resume", api.ClaimRequest{GrantID: controller.grant(t, r), Issue: issue, Role: string(claim.RoleTester)}, newest, "")
		if status != http.StatusConflict || registrationObject(t, refused)["code"] != "SUSPENDED_BY_OPERATOR" {
			t.Errorf("controller passed the operator hold: %d %s", status, refused)
		}
		for _, bearer := range []string{"", controller.grant(t, r), role.grant(t, r)} {
			status, body := registrationRequest(t, r, http.MethodGet, "/legion/v1/operator/claims", nil, newest, bearer)
			if status != http.StatusForbidden {
				t.Errorf("operator listing with a session credential = %d, want 403: %s", status, body)
			}
		}
		status, operator := r.d.request(http.MethodGet, "/legion/v1/operator/claims", nil, true)
		if status != http.StatusOK {
			t.Fatalf("operator listing = %d: %s", status, operator)
		}
		var listing struct {
			Claims []map[string]any `json:"claims"`
		}
		if err := json.Unmarshal(operator, &listing); err != nil {
			t.Fatal(err)
		}
		found := map[string]map[string]any{}
		for _, c := range listing.Claims {
			found[fmt.Sprint(c["token"])] = c
		}
		for _, tc := range []struct {
			token       claim.Token
			key, source string
		}{
			{r.token(issue, claim.RoleImplementer), "suspensionHeldBy", "controller"},
			{r.token(issue, claim.RoleArchitect), "suspendedBy", "controller"},
			{tester, "suspendedBy", "operator"},
		} {
			if got := found[string(tc.token)][tc.key]; got != tc.source {
				t.Errorf("operator %s %s = %v, want %s", tc.token, tc.key, got, tc.source)
			}
		}
		if found[string(r.token(issue, claim.RoleImplementer))]["suspensionHeld"] != true {
			t.Error("the operator listing lost the held suspension")
		}
		// All four current action routes return no source key.
		registrationAction(t, r, controller, "resume", issue, claim.RoleArchitect, newest, false, false, true)
		registrationAction(t, r, controller, "stop", issue, claim.RoleMerger, newest, false, false, true)
		registrationAction(t, r, controller, "retry", issue, claim.RoleMerger, newest, false, false, true)
		// Resume above moved the architect; suspend it once it is ready and check the same source.
		registrationReady(t, r, r.token(issue, claim.RoleArchitect))
		registrationAction(t, r, controller, "suspend", issue, claim.RoleArchitect, newest, false, true, true)
		operatorClaim := r.d.claim(r.token(issue, claim.RoleArchitect))
		if operatorClaim.SuspendedBy != "controller" {
			t.Errorf("operator architect source = %q, want controller", operatorClaim.SuspendedBy)
		}
		// The log retains the actual source even though the answer did not carry it.
		logged := false
		for _, line := range r.linesOf("api: the controller suspended an agent", r.token(issue, claim.RoleImplementer)) {
			if line["suspensionHeldBy"] == "controller" {
				logged = true
			}
		}
		if !logged {
			t.Error("the action log lost the real held-suspension source")
		}
	})

	t.Run("declared-headerless-mixed-pod-and-explicit-header-action-placement", func(t *testing.T) {
		old, newest := registrationEntry("agent-action-suspender-removal", 2)-1, api.DaemonAPIVersion()
		for _, tc := range []struct {
			name, pod string
			contract  int
			current   bool
		}{
			{"declared-old", "", old, false},
			{"headerless-old-pod", "source-old", 0, false},
			{"headerless-mixed-pod", "source-mixed", 0, false},
			{"explicit-new-over-old-pod", "source-old", newest, true},
			{"explicit-old-over-current-pod", "source-current", old, false},
			{"headerless-current-pod", "source-current", 0, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				// Each caller gets a daemon of its own, so every case starts from the same idle
				// reviewer and merger and the same working implementer, and asserts the held
				// suspension itself. The resumed reviewer's session load holds the pod's start gate
				// until its settle on the fake clock, after its registration and its ready alike,
				// so a later start in the pod parks behind it; advancing that clock would also run
				// the held suspension's stop deadline. Each action is answered at its write, so no
				// case waits for a target to start: the merger's retry is answered while its start
				// waits at the gate, and the daemon's stop ends that wait with the case.
				r, issue := registrationPrivacyRig(t)
				controller := registrationController(t, r)
				if !registrationCallerPod(t, r, tc.pod) {
					return
				}
				registrationAction(t, r, controller, "suspend", issue, claim.RoleReviewer, tc.contract, false, true, tc.current)
				registrationAction(t, r, controller, "suspend", issue, claim.RoleImplementer, tc.contract, true, false, tc.current)
				registrationAction(t, r, controller, "resume", issue, claim.RoleReviewer, tc.contract, false, false, tc.current)
				registrationAction(t, r, controller, "stop", issue, claim.RoleMerger, tc.contract, false, false, tc.current)
				registrationAction(t, r, controller, "retry", issue, claim.RoleMerger, tc.contract, false, false, tc.current)
			})
		}
	})

	t.Run("phase-not-restarted-uses-action-specific-highest-strip-and-header-precedence", func(t *testing.T) {
		r, _ := registrationPrivacyRig(t)
		controller := registrationController(t, r)
		issue := r.issue(20)
		old, newest := registrationEntry("claim-start", 0)-1, api.DaemonAPIVersion()
		for _, tc := range []struct {
			name, pod string
			contract  int
			sentence  bool
		}{
			{"headerless-old-pod", "phase-old", 0, false},
			{"headerless-mixed-pod", "phase-mixed", 0, true},
			{"explicit-old-over-mixed-pod", "phase-mixed", old, false},
			{"explicit-new-over-old-pod", "phase-old", newest, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if !registrationCallerPod(t, r, tc.pod) {
					return
				}
				status, body := registrationRequest(t, r, http.MethodPost, "/legion/v1/agents/retry", api.ClaimRequest{GrantID: controller.grant(t, r), Issue: issue, Role: string(claim.RoleTester)}, tc.contract, "")
				if status != http.StatusAccepted {
					t.Fatalf("retry waiting for a slot = %d: %s", status, body)
				}
				wantSessionPrivacy(t, "retry waiting for a slot", body)
				_, carried := registrationObject(t, body)["phaseNotRestarted"]
				if carried != tc.sentence {
					t.Errorf("phaseNotRestarted carried %t, want %t: %s", carried, tc.sentence, body)
				}
			})
		}
	})
}

func registrationRig(t *testing.T, tune func(*config.Config)) *pauseDaemonRig {
	t.Helper()
	return newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.ControllerLaunch = config.ControllerLaunchOperator
		cfg.WorkerWakesPerMinute = 0
		cfg.WorkerBootTimeout, cfg.ProbeInterval = 2*time.Minute, 24*time.Hour
		cfg.Runtime.Kubernetes.IdleRelease.IdleMinutes = 0
		if tune != nil {
			tune(cfg)
		}
	})
}

func registrationEntry(slug string, ahead int) int {
	for _, entry := range api.NumberedEntries() {
		if entry.Slug == slug {
			return entry.Number
		}
	}
	// On the baseline the two new entries are absent; its own contract precedes both.
	return api.DaemonAPIVersion() + ahead
}

func registrationPrivacyRig(t *testing.T) (*pauseDaemonRig, string) {
	t.Helper()
	r := registrationRig(t, func(cfg *config.Config) { cfg.AdmissionCap = 1 })
	issue := r.issue(1)
	var claims []supervise.Claim
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester, claim.RolePlanner, claim.RoleMerger} {
		state := supervise.StateIdle
		if role == claim.RoleImplementer {
			state = supervise.StateWorking
		}
		claims = append(claims, r.running(issue, role, state))
	}
	r.seed(r.root(issue, phase.Implementing), claims...)
	old, newest := registrationEntry("agent-action-suspender-removal", 2)-1, api.DaemonAPIVersion()
	phaseOld := registrationEntry("claim-start", 0) - 1
	contracts := map[string][]int{
		"source-old": {old}, "source-mixed": {old, newest}, "source-current": {newest},
		"phase-old": {phaseOld}, "phase-mixed": {phaseOld, newest},
	}
	for i, pod := range registrationPrivacyPods {
		key := r.issue(i + 10)
		var callers []supervise.Claim
		for j, contract := range contracts[pod] {
			role := []claim.Role{claim.RoleArchitect, claim.RoleReviewer}[j]
			c := r.running(key, role, supervise.StateWorking)
			c.PluginContract = contract
			c.Locator.Sandbox.PodUID, c.Locator.Incarnation = pod, runtime.SandboxIncarnation(pod, 1)
			callers = append(callers, c)
		}
		r.seed(r.root(key, phase.Implementing), callers...)
	}
	waiting := r.issue(20)
	failed := r.running(waiting, claim.RoleTester, supervise.StateFailed)
	failed.Locator, failed.Failure, failed.FailureCause = nil, "launch failures ran out", supervise.CauseNeverRegistered
	r.seed(r.root(waiting, phase.Testing), failed)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error { return r.records.ReleaseSlot(ctx, tx, waiting) }); err != nil {
		t.Fatalf("leave the testing start without a slot: %v", err)
	}
	r.boot()
	return r, issue
}

// registrationPrivacyPods is the pods registrationPrivacyRig seeds, in order: the pod at index i
// runs the claims of issue r.issue(i + 10), the issue registrationCallerPod scripts it to name.
var registrationPrivacyPods = []string{"source-old", "source-mixed", "source-current", "phase-old", "phase-mixed"}

// This calls the runtime's optional capability, not an API route override. On the baseline the
// missing adapter is another failed observation, rather than a reference to a new-only symbol.
// The pod names the issue whose claims registrationPrivacyRig seeded in it, since the API reads a
// pod's claims through the issue it names (api's claimsOfPod).
func registrationCallerPod(t *testing.T, r *pauseDaemonRig, pod string) bool {
	t.Helper()
	if pod == "" {
		return true
	}
	capability, ok := any(r.rt.Runtime).(interface {
		ScriptPodAt(netip.Addr, runtime.CallerPod)
	})
	if !ok {
		t.Error("the fake runtime exposes no caller-pod lookup capability")
		return false
	}
	i := slices.Index(registrationPrivacyPods, pod)
	if i < 0 {
		t.Errorf("%s is no pod registrationPrivacyRig seeds", pod)
		return false
	}
	capability.ScriptPodAt(netip.MustParseAddr("127.0.0.1"), runtime.CallerPod{UID: pod, Issue: r.issue(i + 10)})
	return true
}

type registrationSession struct{ session, secret, tree, issue string }

func registrationController(t *testing.T, r *pauseDaemonRig) registrationSession {
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		t.Fatalf("controller capability = %d: %s", status, body)
	}
	var capability api.ControllerSecretResponse
	if err := json.Unmarshal(body, &capability); err != nil {
		t.Fatal(err)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: capability.Secret,
		SessionID: "ses_controller", OmpSessionFile: "/sessions/ses_controller.jsonl", AgentID: "ses_controller", PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		t.Fatalf("controller registration = %d: %s", status, body)
	}
	var registered api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatal(err)
	}
	return registrationSession{session: "ses_controller", secret: registered.Secret}
}

// registrationViewKeys is the three keys the claim-registration-view entry adds to a claim view.
var registrationViewKeys = []string{"registrationDeadline", "launchFailures", "launchFailureLimit"}

// registrationPodParked answers the generation of waiter's launch try, and whether that try waits
// at its issue pod's gate behind starter's start, as both machines last published themselves. The
// view of waiter is read with no decision of its machine in flight before or after the read
// (Machine.Deciding), so it is what a finished decision left. A try writes its claim launching at
// the next generation before it asks the gate (writeTry, askPod), so a generation above seeded says
// the boot has processed waiter's launch; a try the gate does not park starts its process in that
// same decision, so once no decision is in flight it records a process and the runtime saw its
// launch. starter records its process and the runtime saw its one launch, and as no agent of it
// registers, its session load holds the gate. waiter is launching with no process, waits on no
// pod's update round (AwaitsPod), holds no wake of the pacing's (a park at the pod's gate is
// published as no waiting wake), and the runtime saw no launch of it.
func registrationPodParked(r *pauseDaemonRig, waiter, starter claim.Token, seeded uint64) (uint64, bool) {
	r.t.Helper()
	machine := r.machine(waiter)
	if machine.Deciding() != nil {
		return 0, false
	}
	parked, starting := machine.View(), r.machine(starter).View()
	if machine.Deciding() != nil {
		return 0, false
	}
	return parked.Claim.Generation, parked.Claim.Generation > seeded &&
		starting.Claim.Locator != nil && len(r.rt.launchesOf(starter)) == 1 &&
		parked.Claim.State == supervise.StateLaunching && parked.Claim.Locator == nil &&
		parked.Claim.AwaitsPod == nil && parked.WakeWaiting == nil && len(r.rt.launchesOf(waiter)) == 0
}

// registrationPacedOverProcess is whether token's relaunch waits in the wake pacing over the process
// incarnation names, as its machine last published itself with no decision in flight before or
// after the read (Machine.Deciding): the view names a waiting launch (WakeWaiting), the claim still
// records that process and the death it recorded, and the runtime saw only the boot's one launch.
// The death's decision writes the claim before the relaunch parks, and a parked relaunch writes
// nothing until its turn (supervise's died, launchNow), so the store holds the same process.
func registrationPacedOverProcess(r *pauseDaemonRig, token claim.Token, incarnation string) bool {
	r.t.Helper()
	machine := r.machine(token)
	if machine.Deciding() != nil {
		return false
	}
	view := machine.View()
	if machine.Deciding() != nil {
		return false
	}
	return view.WakeWaiting != nil && view.WakeWaiting.Kind == supervise.WakeLaunch &&
		view.Claim.Locator != nil && view.Claim.Locator.Incarnation == incarnation &&
		!view.Claim.LastDeathAt.IsZero() && len(r.rt.launchesOf(token)) == 1
}

func registrationRole(t *testing.T, r *pauseDaemonRig, token claim.Token) registrationSession {
	t.Helper()
	c := r.claim(token)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: pauseRigBootToken(token),
		SessionID: c.Session, OmpSessionFile: c.SessionFile, AgentID: c.Session, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		t.Fatalf("role registration = %d: %s", status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatal(err)
	}
	return registrationSession{session: c.Session, secret: registered.Secret, tree: c.Tree, issue: c.Issue}
}

func (s registrationSession) grant(t *testing.T, r *pauseDaemonRig) string {
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{SessionID: s.session, Secret: s.secret, Tree: s.tree, Issue: s.issue}, false)
	if status != http.StatusOK {
		t.Fatalf("session-minted grant = %d: %s", status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil || granted.GrantID == "" {
		t.Fatalf("decode session-minted grant %s: %v", body, err)
	}
	return granted.GrantID
}

func registrationReady(t *testing.T, r *pauseDaemonRig, token claim.Token) {
	t.Helper()
	testwait.Eventually(t, "the resumed agent's launch to record its process", func() bool { return r.claim(token).Locator != nil })
	c := r.claim(token)
	launch := lastLaunch(t, r.rt.Runtime, token)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken,
		SessionID: c.Session, OmpSessionFile: c.SessionFile, AgentID: c.Session, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		t.Fatalf("resumed registration = %d: %s", status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatal(err)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{ClaimToken: token, SessionID: c.Session, Secret: registered.Secret, Generation: c.Generation}, false)
	if status != http.StatusNoContent {
		t.Fatalf("resumed ready = %d: %s", status, body)
	}
}

func registrationAction(t *testing.T, r *pauseDaemonRig, controller registrationSession, op, issue string, role claim.Role, contract int, held, suspended, current bool) {
	t.Helper()
	status, body := registrationRequest(t, r, http.MethodPost, "/legion/v1/agents/"+op, api.ClaimRequest{GrantID: controller.grant(t, r), Issue: issue, Role: string(role)}, contract, "")
	if status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("controller %s %s = %d: %s", op, role, status, body)
	}
	object := registrationObject(t, body)
	if suspended && object["state"] != "suspended" {
		t.Errorf("suspend did not land: %s", body)
	}
	if held && object["suspensionHeld"] != true {
		t.Errorf("suspension was not held: %s", body)
	}
	if current {
		wantSessionPrivacy(t, op, body)
		return
	}
	for key, wanted := range map[string]bool{"suspendedBy": suspended, "suspensionHeldBy": held} {
		value, carried := object[key]
		if carried != wanted || carried && value != "unknown" {
			t.Errorf("older %s %s = %v (present %t), want present %t and unknown: %s", op, key, value, carried, wanted, body)
		}
	}
}

func registrationRequest(t *testing.T, r *pauseDaemonRig, method, path string, body any, contract int, bearer string) (int, []byte) {
	t.Helper()
	var input io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		input = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(r.ctx, method, r.d.base+path, input)
	if err != nil {
		t.Fatal(err)
	}
	if contract > 0 {
		request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(contract))
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := r.d.client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answered, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, answered
}

func registrationBodies(t *testing.T, r *pauseDaemonRig, issue string, contract int, bearer string) map[string][]byte {
	t.Helper()
	bodies := map[string][]byte{}
	for name, path := range map[string]string{"state": "/legion/v1/state", "record": "/legion/v1/issues/" + issue + "/record"} {
		status, body := registrationRequest(t, r, http.MethodGet, path, nil, contract, bearer)
		if status != http.StatusOK {
			t.Fatalf("%s at %d = %d: %s", path, contract, status, body)
		}
		bodies[name] = body
	}
	return bodies
}

func registrationObject(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return object
}

func registrationClaim(t *testing.T, body []byte, state bool, issue string, role claim.Role) map[string]any {
	t.Helper()
	object := registrationObject(t, body)
	if state {
		issues, ok := object["issues"].(map[string]any)
		if !ok {
			t.Fatalf("no issues in %s", body)
		}
		object, ok = issues[issue].(map[string]any)
		if !ok {
			t.Fatalf("no %s in %s", issue, body)
		}
	}
	if role == claim.RoleArchitect {
		view, ok := object["architect"].(map[string]any)
		if !ok {
			t.Fatalf("no architect of %s: %s", issue, body)
		}
		return view
	}
	workers, ok := object["workers"].(map[string]any)
	if !ok {
		t.Fatalf("no workers of %s: %s", issue, body)
	}
	worker, ok := workers[string(role)].(map[string]any)
	if !ok {
		t.Fatalf("no %s of %s: %s", role, issue, body)
	}
	view, ok := worker["claim"].(map[string]any)
	if !ok {
		t.Fatalf("no claim of %s's %s: %s", issue, role, body)
	}
	return view
}

func wantRegistration(t *testing.T, where string, view map[string]any, due time.Time, failures, limit int) {
	t.Helper()
	if at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(view["registrationDeadline"])); err != nil || !at.Equal(due) {
		t.Errorf("%s registrationDeadline = %v, want %s (parse: %v)", where, view["registrationDeadline"], due.Format(time.RFC3339Nano), err)
	}
	if view["launchFailures"] != float64(failures) || view["launchFailureLimit"] != float64(limit) {
		t.Errorf("%s registration counts = %v/%v, want %d/%d", where, view["launchFailures"], view["launchFailureLimit"], failures, limit)
	}
}

func wantNoRegistration(t *testing.T, where string, view map[string]any) {
	t.Helper()
	for _, key := range registrationViewKeys {
		if value, carried := view[key]; carried {
			t.Errorf("%s carries %s=%v without this incarnation's timer", where, key, value)
		}
	}
}

func wantSessionPrivacy(t *testing.T, where string, body []byte) {
	t.Helper()
	for _, key := range []string{"suspendedBy", "suspensionHeldBy"} {
		if bytes.Contains(body, []byte(`"`+key+`"`)) {
			t.Errorf("%s reveals %s: %s", where, key, body)
		}
	}
}

// This is the claim reader of a caller just below the registration-view entry: its complete field
// set, not the current ClaimView alias. That set holds the launch-profile entry's `launchProfile`,
// since that entry comes before this one. Its strict decode rejects an added field even when the
// new reader in this checkout accepts it. The containing state and issue readers above then parse
// the complete bodies as well.
type olderRegistrationClaimReader struct {
	Session            string                    `json:"session"`
	State              string                    `json:"state"`
	Locator            *runtime.Locator          `json:"locator,omitempty"`
	Capabilities       *api.CapabilityReportView `json:"capabilities,omitempty"`
	ServingGeneration  uint64                    `json:"servingGeneration,omitempty"`
	PluginContract     int                       `json:"pluginContract"`
	UpdateRound        string                    `json:"updateRound,omitempty"`
	UpdateHead         string                    `json:"updateHead,omitempty"`
	UpdateReasons      string                    `json:"updateReasons,omitempty"`
	UpdateState        api.UpdateState           `json:"updateState,omitempty"`
	LastTurnStart      *time.Time                `json:"lastTurnStart,omitempty"`
	LastTurnEnd        *time.Time                `json:"lastTurnEnd,omitempty"`
	LastDeathCause     string                    `json:"lastDeathCause,omitempty"`
	LastDeathAt        *time.Time                `json:"lastDeathAt,omitempty"`
	LastStartFailure   string                    `json:"lastStartFailure,omitempty"`
	LastStartFailureAt *time.Time                `json:"lastStartFailureAt,omitempty"`
	LastReady          *time.Time                `json:"lastReady,omitempty"`
	ProviderErrorRun   int                       `json:"providerErrorRun,omitempty"`
	PendingTask        *api.PendingTaskView      `json:"pendingTask,omitempty"`
	Step               *api.StepView             `json:"step,omitempty"`
	Wake               *api.WakeView             `json:"wake,omitempty"`
	Failure            *api.ClaimFailureView     `json:"failure,omitempty"`
	PendingCause       supervise.FailureCause    `json:"pendingCause,omitempty"`
	LeakCheckCause     string                    `json:"leakCheckCause,omitempty"`
	LaunchProfile      string                    `json:"launchProfile,omitempty"`
}

func readOlderRegistrationClaim(t *testing.T, view map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var read olderRegistrationClaimReader
	if err := decoder.Decode(&read); err != nil {
		t.Errorf("older claim reader rejected %s: %v", encoded, err)
	}
}
