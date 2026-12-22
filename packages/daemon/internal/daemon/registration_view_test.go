package daemon

// These checks read the state and the issue record through the daemon's own routes, as raw
// response bytes, so they compile and run on a build without the claim-registration-view entry: the
// entry's number is read from its slug (registrationEntry), and a build without it reads the
// number above its own contract, so the same test is the negative control on such a build.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A booted daemon serves, on the claim view of a claim whose machine watches its process for
// registration, the deadline that machine arms (supervise's armRegistration), the stored claim's
// count of failed launches and the launch-failure limit of the deployment, on the state and on the
// issue record alike, and a caller below the claim-registration-view entry is served none of the
// three. The deadline is the machine's: from the launch, the base bound with the runtime's
// provisioning bound beside it; from the shim's first hello, the base bound alone; and after the
// deadline retired the process that never registered, the new process's, beside the one failed
// launch it charged. The count is the stored claim's, and a watch of another incarnation than the
// one the stored claim records adds nothing. A launch that waits in the wake pacing, or at its
// issue pod's gate behind another role's start, has no deadline armed and shows none.
//
// The control: serve the count from anything but the stored claim, or drop the watch from the
// machine's published view, and its subtest fails.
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
		// The observed view carries each claim's state alone, so it carries none of the three.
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
		// The machine still watches the process it launched: it is launching over that process,
		// with no wake waiting and no decision in flight, which is the state whose deadline the
		// stored-count read above showed. So the absence below is the fence's alone: the stored
		// claim now records another process than the one the deadline watches.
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

	// A launch that waits in the pacing has started no process, so no deadline watches one and its
	// claim records none: the absence here is that of a claim with no process (the publish and the
	// fence both require one). The park of a relaunch over a recorded process is the next subtest's.
	// The other issue's architect, which the burst let out, carries all three keys in the same
	// state body, so the absence is the paced claim's own and not a body that shows no deadline at
	// all.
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
			// The body names the wake beside the claim it will wake, so it was read during the wait.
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
		// The burst lets the boot's launch straight out, and the deadline watches its process.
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
		// The runtime's sweep reports the process gone, and the daemon posts that to the claim's
		// machine: a death, whose relaunch the pacing parks for the interval after the burst, since
		// the test clock stands still. Until that relaunch's turn the claim records the process it
		// will replace, here and in the store.
		r.rt.Emit(runtime.Observation{Locator: old, Kind: runtime.Gone, At: r.clock.Now()})
		testwait.Eventually(t, "the death's relaunch to wait in the pacing over the old process", func() bool {
			return registrationPacedOverProcess(r, c.Token, old.Incarnation)
		})
		r.machine(c.Token).Wait()
		for route, body := range registrationBodies(t, r, issue, api.DaemonAPIVersion()) {
			view := registrationClaim(t, body, route == "state", issue, claim.RoleArchitect)
			wantNoRegistration(t, route+" paced relaunch over its recorded process", view)
			// The same body shows the process the stored claim still records and the wake that
			// waits to replace it, so it was read during the paced wait over that process.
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
			// The role whose start holds the gate is watched in the same body, so the absence above
			// is the wait's and not a body that shows no deadline at all.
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
}

// registrationRig is a pause rig whose daemon paces nothing unless tune sets the pacing, never
// re-probes a process within a test, and gives an agent two minutes a boot interval.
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

// registrationEntry is the number this build gives the claim-registration-view entry, and on a
// build without that entry the number above its own contract, which no reader below it reaches.
func registrationEntry() int {
	for _, entry := range api.NumberedEntries() {
		if entry.Slug == "claim-registration-view" {
			return entry.Number
		}
	}
	return api.DaemonAPIVersion() + 1
}

// registrationViewKeys is the three keys the claim-registration-view entry adds to a claim view.
var registrationViewKeys = []string{"registrationDeadline", "launchFailures", "launchFailureLimit"}

// registrationPodParked answers the generation of waiter's launch try, and whether that try waits
// at its issue pod's gate behind starter's start, as both machines last published themselves. The
// view of waiter is read with no decision of its machine in flight before or after the read
// (Machine.Deciding), so it is what a finished decision left. A try writes its claim launching at
// the next generation before it asks the gate, so a generation above seeded says the boot has
// processed waiter's launch; a try the gate does not park starts its process in that same
// decision, so once no decision is in flight it records a process and the runtime saw its launch.
// starter records its process and the runtime saw its one launch, and as no agent of it registers,
// its session load holds the gate. waiter is launching with no process, waits on no pod's update
// round (AwaitsPod), holds no wake of the pacing's (a park at the pod's gate is published as no
// waiting wake), and the runtime saw no launch of it.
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

// registrationRequest is GET path of r's daemon from a caller stating contract, with the
// operator's bearer, a credential the daemon admits to a read of the state and an issue's record
// (api's stateReader): the status and the body as the daemon wrote it.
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

// registrationBodies is the state and issue's record as a caller stating contract is served them.
func registrationBodies(t *testing.T, r *pauseDaemonRig, issue string, contract int) map[string][]byte {
	t.Helper()
	bodies := map[string][]byte{}
	for name, path := range map[string]string{"state": "/legion/v1/state", "record": "/legion/v1/issues/" + issue + "/record"} {
		status, body := registrationRequest(t, r, path, contract)
		if status != http.StatusOK {
			t.Fatalf("%s at %d = %d: %s", path, contract, status, body)
		}
		bodies[name] = body
	}
	return bodies
}

// registrationClaim is the claim view of role in issue's entry of body, a state when state is set
// and an issue record otherwise.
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

// wantRegistration fails unless view carries the deadline due, the count failures and the limit.
func wantRegistration(t *testing.T, where string, view map[string]any, due time.Time, failures, limit int) {
	t.Helper()
	if at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(view["registrationDeadline"])); err != nil || !at.Equal(due) {
		t.Errorf("%s registrationDeadline = %v, want %s (parse: %v)", where, view["registrationDeadline"], due.Format(time.RFC3339Nano), err)
	}
	if view["launchFailures"] != float64(failures) || view["launchFailureLimit"] != float64(limit) {
		t.Errorf("%s launchFailures/launchFailureLimit = %v/%v, want %d/%d", where, view["launchFailures"], view["launchFailureLimit"], failures, limit)
	}
}

// wantNoRegistration fails if view carries any of the three keys.
func wantNoRegistration(t *testing.T, where string, view map[string]any) {
	t.Helper()
	for _, key := range registrationViewKeys {
		if value, carried := view[key]; carried {
			t.Errorf("%s carries %s=%v, want none", where, key, value)
		}
	}
}

// olderRegistrationClaimReader is the claim reader of a caller just below the
// claim-registration-view entry: the claim view's keys at that contract, which a strict decode
// holds a body to, so a key the entry adds fails it.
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

// readOlderRegistrationClaim fails unless the older reader takes view whole.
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
