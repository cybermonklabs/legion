package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheClaimViewServesTheRegistrationDeadlineAndTheLaunchFailures(t *testing.T) {
	t.Parallel()

	t.Run("from the launch, the hello and the relaunch the deadline retired, and none below the entry", func(t *testing.T) {
		r := registrationRig(t, nil)
		r.rt.ProvisionGrace = 20 * time.Minute
		issue := r.issue(1)
		c := r.unfinished(issue, claim.RoleArchitect)
		r.seed(r.root(issue, phase.Implementing), c)
		r.boot()
		testwait.Eventually(t, "the unfinished architect's process to launch", func() bool {
			return r.claim(c.Token).Locator != nil && len(r.rt.launchesOf(c.Token)) == 1
		})
		r.machine(c.Token).Wait()
		launch := lastLaunch(t, r.rt.Runtime, c.Token)
		base := r.cfg.WorkerBootTimeout * time.Duration(r.cfg.WorkerBootRegistrationDeadlineIntervals)
		launchedAt := r.rt.launchesOf(c.Token)[0].at
		entry := registrationEntry()
		for _, contract := range []int{entry, api.DaemonAPIVersion()} {
			for route, body := range registrationBodies(t, r, issue, contract) {
				view := registrationClaim(t, body, route == "state", issue, claim.RoleArchitect)
				wantRegistration(t, fmt.Sprintf("%s at %d", route, contract), view, launchedAt.Add(base+r.rt.ProvisionGrace), 0, r.cfg.LaunchFailureLimit)
			}
		}
		for route, body := range registrationBodies(t, r, issue, entry-1) {
			view := registrationClaim(t, body, route == "state", issue, claim.RoleArchitect)
			wantNoRegistration(t, route+" below the entry", view)
			readOlderRegistrationClaim(t, view)
		}
		status, observed := registrationRequest(t, r, "/legion/v1/state?view=observed", api.DaemonAPIVersion())
		if status != http.StatusOK {
			t.Fatalf("observed state = %d: %s", status, observed)
		}
		wantNoRegistration(t, "observed state", registrationClaim(t, observed, true, issue, claim.RoleArchitect))

		r.clock.advance(time.Minute)
		helloAt := r.clock.Now()
		r.dialShim(launch.BootToken)
		r.awaitState(c.Token, supervise.StateShimConnected, "the first shim hello")
		r.machine(c.Token).Wait()
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion()) {
			wantRegistration(t, route+" after the hello", registrationClaim(t, body, route == "state", issue, claim.RoleArchitect), helloAt.Add(base), 0, r.cfg.LaunchFailureLimit)
		}
		r.clock.advanceTo(helloAt.Add(base))
		testwait.Eventually(t, "the registration deadline to relaunch the unregistered agent", func() bool {
			return r.claim(c.Token).Generation > launch.Generation && len(r.rt.launchesOf(c.Token)) == 2
		})
		r.machine(c.Token).Wait()
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion()) {
			wantRegistration(t, route+" after the deadline", registrationClaim(t, body, route == "state", issue, claim.RoleArchitect),
				r.rt.launchesOf(c.Token)[1].at.Add(base+r.rt.ProvisionGrace), 1, r.cfg.LaunchFailureLimit)
		}
	})

	t.Run("the stored count, and no watch over another incarnation", func(t *testing.T) {
		r := registrationRig(t, nil)
		issue := r.issue(1)
		c := r.running(issue, claim.RoleArchitect, supervise.StateLaunching)
		r.seed(r.root(issue, phase.Implementing), c)
		r.boot()
		r.machine(c.Token).Wait()
		stored := r.claim(c.Token)
		stored.Budgets.LaunchFailures = 2
		if _, err := r.st.PutClaim(r.ctx, supervise.StoredClaim(stored)); err != nil {
			t.Fatalf("write the stored count: %v", err)
		}
		deadline := r.clock.Now().Add(r.cfg.WorkerBootTimeout * time.Duration(r.cfg.WorkerBootRegistrationDeadlineIntervals))
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion()) {
			wantRegistration(t, route+" stored count", registrationClaim(t, body, route == "state", issue, claim.RoleArchitect), deadline, 2, r.cfg.LaunchFailureLimit)
		}
		other := stored
		loc, pod := *stored.Locator, *stored.Locator.Sandbox
		pod.Generation++
		loc.Sandbox, loc.Incarnation = &pod, runtime.SandboxIncarnation(pod.PodUID, pod.Generation)
		other.Locator = &loc
		if _, err := r.st.PutClaim(r.ctx, supervise.StoredClaim(other)); err != nil {
			t.Fatalf("write another stored incarnation: %v", err)
		}
		if m := r.machine(c.Token); m.Deciding() != nil {
			t.Fatalf("%s's machine is deciding at the read", c.Token)
		} else if view := m.View(); view.Claim.State != supervise.StateLaunching || view.WakeWaiting != nil ||
			view.Claim.Locator == nil || view.Claim.Locator.Incarnation != stored.Locator.Incarnation {
			t.Fatalf("%s's machine is %s over %+v (wake %+v), want it launching over the process %s it watches",
				c.Token, view.Claim.State, view.Claim.Locator, view.WakeWaiting, stored.Locator.Incarnation)
		}
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion()) {
			wantNoRegistration(t, route+" another incarnation", registrationClaim(t, body, route == "state", issue, claim.RoleArchitect))
		}
	})

	t.Run("a launch waiting in the pacing has no deadline", func(t *testing.T) {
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
			t.Fatal("the paced launch already started")
		}
		launchedIssue := r.issue(1)
		if launchedIssue == waiting.Issue {
			launchedIssue = r.issue(2)
		}
		launched := r.token(launchedIssue, claim.RoleArchitect)
		testwait.Eventually(t, "the burst's launch of the other architect", func() bool {
			return len(r.rt.launchesOf(launched)) == 1 && r.claim(launched).Locator != nil
		})
		r.machine(launched).Wait()
		for route, body := range registrationBodies(t, r, waiting.Issue, api.DaemonAPIVersion()) {
			view := registrationClaim(t, body, route == "state", waiting.Issue, waiting.Role)
			wantNoRegistration(t, route+" pacing wait", view)
			if _, waits := view["wake"]; !waits {
				t.Errorf("%s: the paced %s names no wake: the body was not read during its wait", route, waiting.Claim)
			}
			if route == "state" {
				for _, key := range registrationViewKeys {
					if _, carried := registrationClaim(t, body, true, launchedIssue, claim.RoleArchitect)[key]; !carried {
						t.Errorf("state: the launched %s carries no %s beside the paced %s", launched, key, waiting.Claim)
					}
				}
			}
		}
	})

	t.Run("a paced relaunch over its recorded process has no deadline", func(t *testing.T) {
		r := registrationRig(t, func(cfg *config.Config) { cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 8, 1 })
		issue := r.issue(1)
		c := r.unfinished(issue, claim.RoleArchitect)
		r.seed(r.root(issue, phase.Implementing), c)
		r.boot()
		testwait.Eventually(t, "the boot's launch, which the burst lets out", func() bool {
			launched := r.claim(c.Token)
			return len(r.rt.launchesOf(c.Token)) == 1 && launched.State == supervise.StateLaunching && launched.Locator != nil
		})
		r.machine(c.Token).Wait()
		old := *r.claim(c.Token).Locator
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion()) {
			view := registrationClaim(t, body, route == "state", issue, claim.RoleArchitect)
			for _, key := range registrationViewKeys {
				if _, carried := view[key]; !carried {
					t.Errorf("%s: the launched architect carries no %s before its process dies", route, key)
				}
			}
		}
		r.rt.Emit(runtime.Observation{Locator: old, Kind: runtime.Gone, At: r.clock.Now()})
		testwait.Eventually(t, "the death's relaunch to wait in the pacing over the old process", func() bool {
			return registrationPacedOverProcess(r, c.Token, old.Incarnation)
		})
		r.machine(c.Token).Wait()
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion()) {
			view := registrationClaim(t, body, route == "state", issue, claim.RoleArchitect)
			wantNoRegistration(t, route+" paced relaunch over its recorded process", view)
			if locator, _ := view["locator"].(map[string]any); locator == nil || locator["incarnation"] != old.Incarnation {
				t.Errorf("%s: the paced architect records the process %v, want the old one %s", route, view["locator"], old.Incarnation)
			}
			if _, waits := view["wake"]; !waits {
				t.Errorf("%s: the paced architect names no wake: the body was not read during its wait", route)
			}
		}
		if !registrationPacedOverProcess(r, c.Token, old.Incarnation) {
			t.Fatalf("%s's relaunch left the pacing while the bodies were read: they prove nothing of the wait", c.Token)
		}
	})

	t.Run("a launch waiting at its pod's gate has no deadline", func(t *testing.T) {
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
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion()) {
			wantNoRegistration(t, route+" pod-start wait", registrationClaim(t, body, route == "state", issue, waitingRole))
			startedView := registrationClaim(t, body, route == "state", issue, startedRole)
			for _, key := range registrationViewKeys {
				if _, carried := startedView[key]; !carried {
					t.Errorf("%s: the started %s carries no %s beside the waiting %s", route, startedRole, key, waitingRole)
				}
			}
		}
		if generation, parked := registrationPodParked(r, waiting, started, seeded[waiting]); !parked || generation != parkedAt {
			t.Fatalf("%s left its pod's gate while the bodies were read (generation %d, then %d): they prove nothing of the wait",
				waiting, parkedAt, generation)
		}
	})
}

func registrationRig(t *testing.T, tune func(*config.Config)) *pauseDaemonRig {
	t.Helper()
	return newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.ControllerLaunch = config.ControllerLaunchOperator
		cfg.WorkerWakesPerMinute = 0
		cfg.WorkerBootTimeout, cfg.ProbeInterval = 2*time.Minute, 24*time.Hour
		if tune != nil {
			tune(cfg)
		}
	})
}

func registrationEntry() int {
	for _, entry := range api.NumberedEntries() {
		if entry.Slug == "claim-registration-view" {
			return entry.Number
		}
	}
	return api.DaemonAPIVersion() + 1
}

var registrationViewKeys = []string{"registrationDeadline", "launchFailures", "launchFailureLimit"}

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

func registrationRequest(t *testing.T, r *pauseDaemonRig, path string, contract int) (int, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(r.ctx, http.MethodGet, r.d.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(contract))
	response, err := r.d.client.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer response.Body.Close()
	answered, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, answered
}

func registrationBodies(t *testing.T, r *pauseDaemonRig, issue string, contract int) map[string][]byte {
	t.Helper()
	bodies := map[string][]byte{}
	for name, path := range map[string]string{"state": "/legion/v1/state", "record": "/legion/v1/issues/" + issue + "/record"} {
		status, body := untilStateAnswers(t, func() (int, []byte) { return registrationRequest(t, r, path, contract) })
		if status != http.StatusOK {
			t.Fatalf("%s at %d = %d: %s", path, contract, status, body)
		}
		bodies[name] = body
	}
	return bodies
}

func registrationClaim(t *testing.T, body []byte, state bool, issue string, role claim.Role) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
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
		t.Errorf("%s launchFailures/launchFailureLimit = %v/%v, want %d/%d", where, view["launchFailures"], view["launchFailureLimit"], failures, limit)
	}
}

func wantNoRegistration(t *testing.T, where string, view map[string]any) {
	t.Helper()
	for _, key := range registrationViewKeys {
		if value, carried := view[key]; carried {
			t.Errorf("%s carries %s=%v, want none", where, key, value)
		}
	}
}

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
		t.Errorf("the older claim reader refused %s: %v", encoded, err)
	}
}
