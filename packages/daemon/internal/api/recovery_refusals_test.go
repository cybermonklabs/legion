package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

const (
	wantCompactionReaches   = "A compaction reaches an agent that is ready or idle"
	wantCompactionLive      = "ready or idle"
	wantFreshSessionReaches = "A fresh session reaches an agent that is registered, ready or idle, one that is queued or failed, and one whose claim is stored working and that no process stands behind"
	wantFreshSessionLive    = "registered, ready or idle"
	wantAskAgainLater       = "Ask again later; `read_state` (`legion claims list`) shows its state"
)

func inATurnRefusal(token claim.Token, cutsTheTurn, reaches string) string {
	return string(token) + " is stored working: if a turn of it is running, " + cutsTheTurn + ". " +
		reaches + ". " + wantAskAgainLater
}

func parkedRelaunchRefusal(token claim.Token, reaches string) string {
	return string(token) + " has a relaunch in flight: the daemon is starting its process again, " +
		"and that relaunch waits its turn in the wake pacing. " + reaches + ". " + wantAskAgainLater
}

func unsettledRefusal(token claim.Token, state supervise.ClaimState, reaches string) string {
	return string(token) + " is " + string(state) + ". " + reaches + ". " + wantAskAgainLater
}

type parkedRelaunchCause struct {
	name        string
	observation runtime.Observation
}

func parkedRelaunchCauses() []parkedRelaunchCause {
	return []parkedRelaunchCause{
		{"a death", runtime.Observation{Kind: runtime.Gone}},
		{"a displacement", runtime.Observation{Kind: runtime.Gone, Displaced: true}},
		{"a repoint over a live process", runtime.Observation{Kind: runtime.StaleAddress}},
	}
}

func workingUnderAParkedRelaunch(t *testing.T, h *harness, observation runtime.Observation) claim.Token {
	t.Helper()
	park := pacedUntilParked(h)
	token := workingImplementer(t, h)

	park()
	m, _ := h.supervisor.Machine(token)
	locator := m.Claim().Locator
	if locator == nil {
		t.Fatalf("%s records no process for the runtime to answer for", token)
	}
	observation.Locator = *locator
	if err := m.Handle(h.ctx, supervise.RuntimeObservation{Observation: observation}); err != nil {
		t.Fatalf("post %s of %s's process: %v", observation.Kind, token, err)
	}
	view := m.View()
	if view.State != supervise.StateWorking {
		t.Fatalf("the claim is %s, want the working claim the park kept over the process it records", view.State)
	}
	if view.WakeWaiting == nil || view.WakeWaiting.Kind != supervise.WakeLaunch {
		t.Fatalf("the claim's waiting wake is %+v, want the relaunch the pacing holds", view.WakeWaiting)
	}
	return token
}

func pacedUntilParked(h *harness) (park func()) {
	const burst = 64
	limiter := wakepace.New(1, burst, nil)
	clock := h.supervisor.deps.Clock
	pacer := supervise.NewPacer(limiter, clock)
	h.supervisor.deps.WakePace = supervise.WakePace{Pacer: pacer, Interval: limiter.Interval(), Rate: 1, Burst: burst}
	return func() {
		for range burst {
			limiter.Reserve(clock.Now())
		}
	}
}

func TestACompactionRefusedWhileTheRelaunchWaitsItsTurnSaysTheClaimIsUnsettled(t *testing.T) {
	t.Parallel()
	for _, cause := range parkedRelaunchCauses() {
		for _, door := range compactDoors() {
			t.Run(cause.name+": "+door.name, func(t *testing.T) {
				t.Parallel()
				h := compactHarness(t, nil)
				token := workingUnderAParkedRelaunch(t, h, cause.observation)

				recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

				refusedSaying(t, recorder, http.StatusConflict, claimUnsettled,
					parkedRelaunchRefusal(token, wantCompactionReaches))
			})
		}
	}
}

func TestAFreshSessionRefusedWhileTheRelaunchWaitsItsTurnSaysTheClaimIsUnsettled(t *testing.T) {
	t.Parallel()
	for _, cause := range parkedRelaunchCauses() {
		for _, door := range freshSessionDoors() {
			t.Run(cause.name+": "+door.name, func(t *testing.T) {
				t.Parallel()
				h := compactHarness(t, nil)
				token := workingUnderAParkedRelaunch(t, h, cause.observation)

				recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

				refusedSaying(t, recorder, http.StatusConflict, claimUnsettled,
					parkedRelaunchRefusal(token, wantFreshSessionReaches))
				if after := h.stored(token); after.State != supervise.StateWorking || after.Session != "ses_implementer" {
					t.Errorf("the refused claim is %s recording session %q, want the working claim the park left on the session it had",
						after.State, after.Session)
				}
			})
		}
	}
}

type refusingCheckLaunchStore struct {
	supervise.Store
	refusing atomic.Bool
}

func (s *refusingCheckLaunchStore) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	if s.refusing.Load() {
		return fmt.Errorf("check the launch of %s: the store did not answer", c.Token)
	}
	return s.Store.CheckLaunch(ctx, c)
}

type refusedRelaunchCause struct {
	observation runtime.Observation
	processGone bool
}

func aDeath() refusedRelaunchCause {
	return refusedRelaunchCause{observation: runtime.Observation{Kind: runtime.Gone}, processGone: true}
}

func aRepointOverALiveProcess() refusedRelaunchCause {
	return refusedRelaunchCause{observation: runtime.Observation{Kind: runtime.StaleAddress}}
}

func notRunningRefusal(token claim.Token) string {
	return string(token) + " is stored working over a process that is no longer running, so it runs no " +
		"Oh My Pi session to compact; " + freshSessionName + " starts it again instead"
}

func unreadableProcessRefusal(token claim.Token, reaches string) string {
	return string(token) + " is stored working and the daemon could not read whether its process is running: " +
		"the runtime did not answer, and nothing of the claim changed. " + reaches + ". " + wantAskAgainLater
}

func movedClaimRefusal(token claim.Token, reaches string) string {
	return string(token) + " moved while the request was made, and nothing of it changed. " + reaches + ". " + wantAskAgainLater
}

func noLongerWorkingRefusal(token claim.Token, state supervise.ClaimState, reaches string) string {
	return string(token) + " is no longer stored working: this request's read found its process running, and the claim is " +
		string(state) + " now. " + reaches + ". " + wantAskAgainLater
}

func workingAfterTheRelaunchWasRefused(t *testing.T, h *harness, cause refusedRelaunchCause) claim.Token {
	t.Helper()
	store := &refusingCheckLaunchStore{Store: h.supervisor.deps.Store}
	h.supervisor.deps.Store = store
	token := workingImplementer(t, h)

	store.refusing.Store(true)
	m, _ := h.supervisor.Machine(token)
	locator := m.Claim().Locator
	if locator == nil {
		t.Fatalf("%s records no process for the runtime to answer for", token)
	}
	observation := cause.observation
	observation.Locator = *locator
	if err := m.Handle(h.ctx, supervise.RuntimeObservation{Observation: observation}); err == nil {
		t.Fatalf("the %s of %s's process was taken, want the lifecycle recheck's refusal of the relaunch it raised",
			observation.Kind, token)
	}
	view := m.View()
	if view.State != supervise.StateWorking || view.WakeWaiting != nil {
		t.Fatalf("the claim is %s with wake %+v; want the working claim the refusal left with nothing waiting over it",
			view.State, view.WakeWaiting)
	}
	if view.ProcessGone != cause.processGone {
		t.Fatalf("the claim reports ProcessGone %v after %s, want %v", view.ProcessGone, observation.Kind, cause.processGone)
	}
	if got := view.Locator; got == nil || *got != *locator {
		t.Fatalf("the claim records %+v, want the process the refused relaunch kept, %+v", got, *locator)
	}
	return token
}

func launchesAnswerAgain(t *testing.T, h *harness) {
	t.Helper()
	store, ok := h.supervisor.deps.Store.(*refusingCheckLaunchStore)
	if !ok {
		t.Fatalf("the supervisor's store is %T, want the %T the window installed over it", h.supervisor.deps.Store, store)
	}
	store.refusing.Store(false)
}

func restoredWorkingOverADeadProcess(t *testing.T, h *harness) claim.Token {
	t.Helper()
	token := workingAfterTheRelaunchWasRefused(t, h, aDeath())
	m := h.supervisor.restart(t, token)
	view := m.View()
	if view.State != supervise.StateWorking || view.ProcessGone || view.WakeWaiting != nil {
		t.Fatalf("the restored claim is %s reporting ProcessGone %v and wake %+v; want the working claim the restart rebuilds with no memory of the dead process",
			view.State, view.ProcessGone, view.WakeWaiting)
	}
	return token
}

type deadProcessWindow struct {
	name  string
	build func(t *testing.T, h *harness) claim.Token
}

func deadProcessWindows() []deadProcessWindow {
	return []deadProcessWindow{
		{"a relaunch the store refused", func(t *testing.T, h *harness) claim.Token {
			t.Helper()
			return workingAfterTheRelaunchWasRefused(t, h, aDeath())
		}},
		{"a daemon restart over that claim", restoredWorkingOverADeadProcess},
	}
}

type processVerdict struct {
	name   string
	result fake.ProbeResult
}

func processGoneVerdicts() []processVerdict {
	return []processVerdict{
		{"a process that is gone", fake.ProbeResult{Kind: runtime.Gone}},
		{"another process in its place", fake.ProbeResult{Kind: runtime.NotRecordedProcess}},
	}
}

func processRunningVerdicts() []processVerdict {
	return []processVerdict{
		{"a process that is alive", fake.ProbeResult{Kind: runtime.Alive}},
		{"a live process at a stale address", fake.ProbeResult{Kind: runtime.StaleAddress}},
	}
}

func unreadableProcessVerdicts() []processVerdict {
	return []processVerdict{
		{"a verdict of uncertain", fake.ProbeResult{Kind: runtime.Uncertain}},
		{"a runtime that would not answer", fake.ProbeResult{Err: errors.New("the runtime did not answer")}},
	}
}

func processReads(h *harness) int {
	return len(h.runtime.CallsOf("Probe"))
}

type recoveryDoor struct {
	name        string
	ask         func(t *testing.T, h *harness, issue string, role claim.Role) *httptest.ResponseRecorder
	cutsTheTurn string
	reaches     string
}

func recoveryDoors() []recoveryDoor {
	doors := make([]recoveryDoor, 0, 4)
	for _, door := range freshSessionDoors() {
		ask := func(t *testing.T, h *harness, issue string, role claim.Role) *httptest.ResponseRecorder {
			t.Helper()
			return door.ask(t, h, issue, role, nil)
		}
		doors = append(doors, recoveryDoor{door.name, ask, "a fresh session would cut that turn off", wantFreshSessionReaches})
	}
	for _, door := range compactDoors() {
		doors = append(doors, recoveryDoor{door.name, door.ask, "Oh My Pi refuses a compaction's handoff in that turn", wantCompactionReaches})
	}
	return doors
}

func TestAFreshSessionReachesAClaimOverADeadProcess(t *testing.T) {
	t.Parallel()
	for _, window := range deadProcessWindows() {
		for _, verdict := range processGoneVerdicts() {
			for _, door := range freshSessionDoors() {
				t.Run(window.name+": "+verdict.name+": "+door.name, func(t *testing.T) {
					t.Parallel()
					h := compactHarness(t, nil)
					token := window.build(t, h)
					launchesAnswerAgain(t, h)
					h.runtime.ScriptProbe(verdict.result)
					reads := processReads(h)

					recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

					if recorder.Code != http.StatusOK && recorder.Code != http.StatusAccepted {
						t.Fatalf("the fresh session over the dead process = %d, want the 200 or 202 of a claim started again; body %s",
							recorder.Code, recorder.Body)
					}
					if got := processReads(h) - reads; got != 1 {
						t.Errorf("the request read the claim's process %d times, want the one read its answer turns on", got)
					}
					after := h.stored(token)
					if after.State == supervise.StateWorking {
						t.Errorf("the claim is %s, want it out of the working the dead process left it stored in", after.State)
					}
					if after.Session == "ses_implementer" {
						t.Errorf("the claim records session %q, want the session it had left behind", after.Session)
					}
				})
			}
		}
	}
}

func TestARecoveryRefusedOverALiveProcessNamesTheTurn(t *testing.T) {
	t.Parallel()
	windows := append(deadProcessWindows(), deadProcessWindow{
		name: "a relaunch the store refused over a live process",
		build: func(t *testing.T, h *harness) claim.Token {
			t.Helper()
			return workingAfterTheRelaunchWasRefused(t, h, aRepointOverALiveProcess())
		},
	})
	for _, window := range windows {
		for _, verdict := range processRunningVerdicts() {
			for _, door := range recoveryDoors() {
				t.Run(window.name+": "+verdict.name+": "+door.name, func(t *testing.T) {
					t.Parallel()
					h := compactHarness(t, nil)
					token := window.build(t, h)
					h.runtime.ScriptProbe(verdict.result)
					reads := processReads(h)

					recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

					refusedSaying(t, recorder, http.StatusConflict, claimInATurn,
						inATurnRefusal(token, door.cutsTheTurn, door.reaches))
					if got := processReads(h) - reads; got != 1 {
						t.Errorf("the request read the claim's process %d times, want the one read its answer turns on", got)
					}
					if after := h.stored(token); after.State != supervise.StateWorking || after.Session != "ses_implementer" {
						t.Errorf("the refused claim is %s recording session %q, want the working claim the refusal left on the session it had",
							after.State, after.Session)
					}
				})
			}
		}
	}
}

func TestARecoveryRefusedWhenTheRuntimeCouldNotReadTheProcess(t *testing.T) {
	t.Parallel()
	for _, window := range deadProcessWindows() {
		for _, verdict := range unreadableProcessVerdicts() {
			for _, door := range recoveryDoors() {
				t.Run(window.name+": "+verdict.name+": "+door.name, func(t *testing.T) {
					t.Parallel()
					h := compactHarness(t, nil)
					token := window.build(t, h)
					h.runtime.ScriptProbe(verdict.result)
					reads := processReads(h)
					before := h.stored(token)

					recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

					refusedSaying(t, recorder, http.StatusConflict, claimUnsettled,
						unreadableProcessRefusal(token, door.reaches))
					if got := processReads(h) - reads; got != 1 {
						t.Errorf("the request read the claim's process %d times, want the one read it was refused for", got)
					}
					if after := h.stored(token); !reflect.DeepEqual(after, before) {
						t.Errorf("the refused claim is stored as %+v, want the claim the request found, untouched: %+v", after, before)
					}
				})
			}
		}
	}
}

func TestACompactionOverADeadProcessNamesTheFreshSession(t *testing.T) {
	t.Parallel()
	for _, window := range deadProcessWindows() {
		for _, verdict := range processGoneVerdicts() {
			for _, door := range compactDoors() {
				t.Run(window.name+": "+verdict.name+": "+door.name, func(t *testing.T) {
					t.Parallel()
					h := compactHarness(t, nil)
					token := window.build(t, h)
					h.runtime.ScriptProbe(verdict.result)
					reads := processReads(h)

					recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

					refusedSaying(t, recorder, http.StatusConflict, claimNotRunning, notRunningRefusal(token))
					if got := processReads(h) - reads; got != 1 {
						t.Errorf("the request read the claim's process %d times, want the one read its answer turns on", got)
					}
					if after := h.stored(token); after.State != supervise.StateWorking || after.Session != "ses_implementer" {
						t.Errorf("the refused claim is %s recording session %q, want the working claim on the session it had: the compaction changes nothing",
							after.State, after.Session)
					}
				})
			}
		}
	}
}

func workingController(t *testing.T, h *harness) claim.Token {
	t.Helper()
	token, _ := h.launchController()
	m, _ := h.supervisor.Machine(token)
	generation := m.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses_controller",
			CapabilityHash: capabilityHash("secret"), Launcher: true},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses_controller", Launcher: true},
		supervise.StreamTurnStart{Claim: token, Generation: generation},
	} {
		if err := m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("%T for %s: %v", ev, token, err)
		}
	}
	if view := m.View(); view.State != supervise.StateWorking || view.ProcessGone || view.WakeWaiting != nil {
		t.Fatalf("the controller is %s reporting ProcessGone %v and wake %+v; want it working in a turn with nothing reported or waiting",
			view.State, view.ProcessGone, view.WakeWaiting)
	}
	return token
}

func deadControllerRefusal(token claim.Token) string {
	return string(token) + " is stored working over a process that is no longer running, so it runs no " +
		"Oh My Pi session to compact. The operator starts it again: " +
		"`legion claims stop --claim " + string(token) + "`, after which the keeper launches the queued controller"
}

func TestACompactionOfTheControllerOverADeadProcessNamesTheOperatorsStop(t *testing.T) {
	t.Parallel()
	windows := []deadProcessWindow{
		{"a controller in a turn", workingController},
		{"a daemon restart over that controller", func(t *testing.T, h *harness) claim.Token {
			t.Helper()
			token := workingController(t, h)
			h.supervisor.restart(t, token)
			return token
		}},
	}
	for _, window := range windows {
		for _, verdict := range processGoneVerdicts() {
			t.Run(window.name+": "+verdict.name, func(t *testing.T) {
				t.Parallel()
				h := compactHarness(t, nil)
				token := window.build(t, h)
				h.runtime.ScriptProbe(verdict.result)
				reads := processReads(h)
				route := "/legion/v1/operator/claims/" + string(token) + "/"

				recorder := h.operator(http.MethodPost, route+"compact", nil)

				refusedSaying(t, recorder, http.StatusConflict, claimNotRunning, deadControllerRefusal(token))
				if got := processReads(h) - reads; got != 1 {
					t.Errorf("the request read the controller's process %d times, want the one read its answer turns on", got)
				}
				if after := h.stored(token); after.State != supervise.StateWorking || after.Session != "ses_controller" {
					t.Fatalf("the refused controller is %s recording session %q, want it working on the session it had: the compaction changes nothing",
						after.State, after.Session)
				}

				if stopped := h.operator(http.MethodPost, route+"stop", nil); stopped.Code != http.StatusOK {
					t.Fatalf("the stop the refusal names = %d, want 200; body %s", stopped.Code, stopped.Body)
				}
				if state := h.stored(token).State; state != supervise.StateQueued {
					t.Errorf("the controller is %s after the stop, want it queued for its keeper to launch", state)
				}
			})
		}
	}
}

type failingClaimWriteStore struct {
	supervise.Store
	refuse atomic.Pointer[func(supervise.Claim) bool]
}

func (s *failingClaimWriteStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if refuse := s.refuse.Load(); refuse != nil && (*refuse)(c) {
		return false, fmt.Errorf("write the claim %s: the store did not answer", c.Token)
	}
	return s.Store.PutClaim(ctx, c)
}

func (s *failingClaimWriteStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	if refuse := s.refuse.Load(); refuse != nil && (*refuse)(c) {
		return supervise.Claim{}, fmt.Errorf("admit the claim %s: the store did not answer", c.Token)
	}
	return s.Store.AdmitClaim(ctx, c)
}

func (s *failingClaimWriteStore) refusing(refuse func(supervise.Claim) bool) {
	s.refuse.Store(&refuse)
}

func failingClaimWrites(h *harness) *failingClaimWriteStore {
	writes := &failingClaimWriteStore{Store: h.supervisor.deps.Store}
	h.supervisor.deps.Store = writes
	return writes
}

const wantQueuedClaim = ". It is queued now; `read_state` (`legion claims list`) shows its state"

func TestAFreshSessionThatStoppedTheClaimAndCouldNotStartItSaysNotRestartedInItsAnswer(t *testing.T) {
	t.Parallel()
	for _, door := range freshSessionDoors() {
		t.Run(door.name+": the start the store would not answer", func(t *testing.T) {
			t.Parallel()
			h := compactHarness(t, nil)
			token := workingAfterTheRelaunchWasRefused(t, h, aDeath())
			h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			reads := processReads(h)

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

			if recorder.Code != http.StatusOK {
				t.Fatalf("the fresh session whose start was refused = %d, want the 200 of a claim that was stopped; body %s",
					recorder.Code, recorder.Body)
			}
			note := freshSessionNote(t, recorder)
			if !strings.Contains(note, string(token)) {
				t.Errorf("the answer says %q, want it to name %s, the claim whose start did not run", note, token)
			}
			if refusal := fmt.Sprintf("check the launch of %s: the store did not answer", token); !strings.Contains(note, refusal) {
				t.Errorf("the answer says %q, want the store's own refusal of the start in it, %q", note, refusal)
			}
			if !strings.HasSuffix(note, wantQueuedClaim) {
				t.Errorf("the answer says %q, want it to end %q", note, wantQueuedClaim)
			}
			if got := processReads(h) - reads; got != 1 {
				t.Errorf("the request read the claim's process %d times, want the one read its answer turns on", got)
			}
			after := h.stored(token)
			if after.State != supervise.StateQueued || after.Session != "" {
				t.Errorf("the claim is %s recording session %q, want the queued claim with no session the refused start left",
					after.State, after.Session)
			}
		})
		t.Run(door.name+": the admission the store would not write", func(t *testing.T) {
			t.Parallel()
			h := compactHarness(t, nil)
			writes := failingClaimWrites(h)
			token := workingAfterTheRelaunchWasRefused(t, h, aDeath())
			h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			writes.refusing(func(c supervise.Claim) bool { return c.Session == "" })

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

			if recorder.Code != http.StatusOK {
				t.Fatalf("the fresh session whose admission was refused = %d, want the 200 of a claim that was stopped; body %s",
					recorder.Code, recorder.Body)
			}
			note := freshSessionNote(t, recorder)
			for _, want := range []string{
				string(token) + " was stopped for a fresh session, and the start of it in a new session was refused: ",
				fmt.Sprintf("admit the claim %s: the store did not answer", token),
			} {
				if !strings.Contains(note, want) {
					t.Errorf("the answer says %q, want %q in it", note, want)
				}
			}
			if !strings.HasSuffix(note, wantQueuedClaim) {
				t.Errorf("the answer says %q, want it to end %q", note, wantQueuedClaim)
			}
			if after := h.stored(token); after.State != supervise.StateQueued || after.Session != "ses_implementer" {
				t.Errorf("the stored claim is %s recording session %q, want the session ended and kept, the admission not written",
					after.State, after.Session)
			}
		})
		t.Run(door.name+": the launch the store would not write", func(t *testing.T) {
			t.Parallel()
			h := compactHarness(t, nil)
			writes := failingClaimWrites(h)
			token := workingAfterTheRelaunchWasRefused(t, h, aDeath())
			launchesAnswerAgain(t, h)
			h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			writes.refusing(func(c supervise.Claim) bool { return c.State == supervise.StateLaunching })

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

			if recorder.Code != http.StatusOK {
				t.Fatalf("the fresh session whose launch was not written = %d, want the 200 of a claim that was stopped; body %s",
					recorder.Code, recorder.Body)
			}
			note := freshSessionNote(t, recorder)
			for _, want := range []string{
				string(token) + " was stopped for a fresh session, and the start of it in a new session was refused: ",
				fmt.Sprintf("write the claim %s: the store did not answer", token),
			} {
				if !strings.Contains(note, want) {
					t.Errorf("the answer says %q, want %q in it", note, want)
				}
			}
			if want := ". It is launching now; `read_state` (`legion claims list`) shows its state"; !strings.HasSuffix(note, want) {
				t.Errorf("the answer says %q, want it to end %q", note, want)
			}
			if strings.Contains(note, "asked again") {
				t.Errorf("the answer says %q, want no word sending the caller back for a claim that starts by itself", note)
			}
			m, _ := h.supervisor.Machine(token)
			if c := m.Claim(); c.State != supervise.StateLaunching || c.Session != "" {
				t.Errorf("the machine holds the claim %s recording session %q, want it launching in no session, its launch tried again",
					c.State, c.Session)
			}
			if after := h.stored(token); after.State != supervise.StateQueued || after.Session != "" {
				t.Errorf("the stored claim is %s recording session %q, want the admission written and the launch not",
					after.State, after.Session)
			}
		})
		t.Run(door.name+": the live process the read finds instead", func(t *testing.T) {
			t.Parallel()
			h := compactHarness(t, nil)
			token := workingAfterTheRelaunchWasRefused(t, h, aDeath())
			h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
			reads := processReads(h)

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

			refusedSaying(t, recorder, http.StatusConflict, claimInATurn,
				inATurnRefusal(token, "a fresh session would cut that turn off", wantFreshSessionReaches))
			if got := processReads(h) - reads; got != 1 {
				t.Errorf("the request read the claim's process %d times, want the one read its answer turns on", got)
			}
			if after := h.stored(token); after.State != supervise.StateWorking || after.Session != "ses_implementer" {
				t.Errorf("the refused claim is %s recording session %q, want it working on the session it had",
					after.State, after.Session)
			}
		})
	}
}

func TestTheControllersFreshSessionLogsWhetherItStartedTheClaimAgain(t *testing.T) {
	t.Parallel()
	const (
		startedLine = "api: the controller started an agent in a fresh session"
		stoppedLine = "api: the controller's fresh session stopped an agent and did not start it again"
	)
	for _, row := range []struct {
		name          string
		startAnswers  bool
		want, notWant string
	}{
		{"the start ran", true, startedLine, stoppedLine},
		{"the start the store would not answer", false, stoppedLine, startedLine},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var logged testlog.Buffer
			h := compactHarnessLogging(t, nil, slog.New(slog.NewJSONHandler(&logged, nil)))
			token := workingAfterTheRelaunchWasRefused(t, h, aDeath())
			if row.startAnswers {
				launchesAnswerAgain(t, h)
			}
			h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})

			recorder := h.request(http.MethodPost, "/legion/v1/claims/fresh-session",
				ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleImplementer)}, nil)

			if recorder.Code != http.StatusOK {
				t.Fatalf("the controller's fresh session = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
			note := freshSessionNote(t, recorder)
			if started := h.stored(token).State != supervise.StateQueued; started != row.startAnswers {
				t.Fatalf("the claim is stored %s, want it started again %v", h.stored(token).State, row.startAnswers)
			}
			var found int
			for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
				var entry map[string]any
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatalf("the log line %q is not JSON: %v", line, err)
				}
				switch entry["msg"] {
				case row.notWant:
					t.Errorf("the log says %q, want no such line for this request: %s", row.notWant, line)
				case row.want:
					found++
					if entry["level"] != "INFO" || entry["claim"] != string(token) || entry["issue"] != "LEGION-209" ||
						entry["role"] != string(claim.RoleImplementer) || entry["phaseNotRestarted"] != note {
						t.Errorf("the line %s does not name the claim %s, issue LEGION-209, role %s and the answer's sentence %q at INFO",
							line, token, claim.RoleImplementer, note)
					}
				}
			}
			if found != 1 {
				t.Errorf("the log carries %d lines %q, want one; log:\n%s", found, row.want, logged.String())
			}
		})
	}
}

func routeServer(h *harness) *server {
	return &server{
		log:        slog.Default(),
		supervisor: h.supervisor,
		project:    testProject,
		stopping:   context.Background(),
		drained:    context.Background(),
		decisions:  NewRouteDecisions(),
	}
}

func TestARecoveryStepThatMeetsAParkRaisedAfterItsViewNamesTheLaunchInFlight(t *testing.T) {
	t.Parallel()
	for _, door := range []struct {
		name    string
		op      agentAction
		reaches string
	}{
		{"the fresh session", freshSessionOp, wantFreshSessionReaches},
		{"the compaction", compactOp, wantCompactionReaches},
	} {
		t.Run("the read: "+door.name, func(t *testing.T) {
			t.Parallel()
			h := compactHarness(t, nil)
			park := pacedUntilParked(h)
			token := workingImplementer(t, h)
			m, _ := h.supervisor.Machine(token)
			before := m.View()
			if before.State != supervise.StateWorking || before.WakeWaiting != nil {
				t.Fatalf("the view is of a claim %s with wake %+v, want one in a turn with nothing parked", before.State, before.WakeWaiting)
			}
			park()
			if err := m.Handle(h.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *before.Locator, Kind: runtime.Gone, At: stillClock{}.Now(),
			}}); err != nil {
				t.Fatalf("post the death of %s's process: %v", token, err)
			}
			if now := m.View(); now.State != supervise.StateWorking || !relaunchWaits(now) {
				t.Fatalf("the claim is %s with wake %+v, want it working under the relaunch the pacing parked", now.State, now.WakeWaiting)
			}
			reads := processReads(h)
			recorder := httptest.NewRecorder()

			answered := routeServer(h).refuseWorkingClaim(recorder, httptest.NewRequest(http.MethodPost, "/", nil), m, token, before, door.op)

			if !answered {
				t.Fatal("the read answered nothing, want the refusal of the parked relaunch")
			}
			refusedSaying(t, recorder, http.StatusConflict, claimUnsettled, parkedRelaunchRefusal(token, door.reaches))
			if got := processReads(h) - reads; got != 0 {
				t.Errorf("the runtime was asked %d times, want nothing asked of a process a parked launch replaces", got)
			}
			if now := m.View(); now.State != supervise.StateWorking || !relaunchWaits(now) {
				t.Errorf("the claim is %s with wake %+v, want it left working under the parked relaunch", now.State, now.WakeWaiting)
			}
		})
	}
	t.Run("the fresh session's decision", func(t *testing.T) {
		t.Parallel()
		h := compactHarness(t, nil)
		token := workingUnderAParkedRelaunch(t, h, runtime.Observation{Kind: runtime.Gone})
		m, _ := h.supervisor.Machine(token)
		recorder := httptest.NewRecorder()

		_, _, _, ok := routeServer(h).startFresh(recorder, httptest.NewRequest(http.MethodPost, "/", nil), m, token,
			m.Claim(), supervise.AskedByOperator)

		if ok {
			t.Fatal("the fresh session landed, want it refused for the parked relaunch")
		}
		refusedSaying(t, recorder, http.StatusConflict, claimUnsettled, parkedRelaunchRefusal(token, wantFreshSessionReaches))
		if now := m.View(); now.State != supervise.StateWorking || !relaunchWaits(now) {
			t.Errorf("the claim is %s with wake %+v, want it left working under the parked relaunch", now.State, now.WakeWaiting)
		}
	})
}

func TestAFreshSessionRefusedAsWorkingIsAnsweredByASecondRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		probe   fake.ProbeResult
		code    string
		message func(claim.Token) string
	}{
		{"a process that is alive", fake.ProbeResult{Kind: runtime.Alive}, claimInATurn, func(token claim.Token) string {
			return inATurnRefusal(token, "a fresh session would cut that turn off", wantFreshSessionReaches)
		}},
		{"a verdict of uncertain", fake.ProbeResult{Kind: runtime.Uncertain}, claimUnsettled, func(token claim.Token) string {
			return unreadableProcessRefusal(token, wantFreshSessionReaches)
		}},
		{"a runtime that would not answer", fake.ProbeResult{Err: errors.New("the runtime did not answer")}, claimUnsettled, func(token claim.Token) string {
			return unreadableProcessRefusal(token, wantFreshSessionReaches)
		}},
		{"a process that is gone", fake.ProbeResult{Kind: runtime.Gone}, claimUnsettled, func(token claim.Token) string {
			return movedClaimRefusal(token, wantFreshSessionReaches)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := compactHarness(t, nil)
			token := workingImplementer(t, h)
			m, _ := h.supervisor.Machine(token)
			if view := m.View(); view.State != supervise.StateWorking || view.WakeWaiting != nil {
				t.Fatalf("the claim is %s with wake %+v, want it in a turn with nothing parked over it",
					view.State, view.WakeWaiting)
			}
			h.runtime.ScriptProbe(row.probe)
			reads := processReads(h)
			before := h.stored(token)
			recorder := httptest.NewRecorder()

			_, _, _, ok := routeServer(h).startFresh(recorder, httptest.NewRequest(http.MethodPost, "/", nil), m, token,
				m.Claim(), supervise.AskedByOperator)

			if ok {
				t.Fatal("the fresh session landed, want it refused for the claim in a turn")
			}
			refusedSaying(t, recorder, http.StatusConflict, row.code, row.message(token))
			if got := processReads(h) - reads; got != 1 {
				t.Errorf("the step read the claim's process %d times, want the one read made again after the refusal", got)
			}
			if view := m.View(); view.State != supervise.StateWorking {
				t.Errorf("the claim is %s, want it left working", view.State)
			}
			if after := h.stored(token); !reflect.DeepEqual(after, before) {
				t.Errorf("the refused claim is stored as %+v, want the claim the step found, untouched: %+v", after, before)
			}
		})
	}
}

func TestARecoveryWhoseReadFindsTheTurnEndedNamesTheStateOfTheClaim(t *testing.T) {
	t.Parallel()
	for _, door := range []struct {
		op      agentAction
		reaches string
	}{
		{freshSessionOp, wantFreshSessionReaches},
		{compactOp, wantCompactionReaches},
	} {
		t.Run(door.op.name, func(t *testing.T) {
			t.Parallel()
			h := compactHarness(t, nil)
			token := workingImplementer(t, h)
			m, _ := h.supervisor.Machine(token)
			view := m.View()
			if err := m.Handle(h.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
				t.Fatalf("end %s's turn: %v", token, err)
			}
			h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
			recorder := httptest.NewRecorder()

			answered := routeServer(h).refuseWorkingClaim(recorder, httptest.NewRequest(http.MethodPost, "/", nil), m, token, view, door.op)

			if !answered {
				t.Fatal("the read answered nothing, want the refusal of a claim whose turn ended after the request's view")
			}
			refusedSaying(t, recorder, http.StatusConflict, claimInATurn, noLongerWorkingRefusal(token, supervise.StateIdle, door.reaches))
		})
	}
}

func TestAFreshSessionRefusedAsWorkingWhoseLaterViewIsNotWorkingAnswersThatTheClaimMoved(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token := readyImplementer(t, h)
	m, _ := h.supervisor.Machine(token)
	view := m.View()
	if view.State == supervise.StateWorking {
		t.Fatalf("the claim is %s, want it out of working", view.State)
	}
	reads := processReads(h)
	before := h.stored(token)
	recorder := httptest.NewRecorder()

	routeServer(h).refuseFreshSessionRefusedAsWorking(recorder, httptest.NewRequest(http.MethodPost, "/", nil), m, token, view)

	refusedSaying(t, recorder, http.StatusConflict, claimUnsettled, movedClaimRefusal(token, wantFreshSessionReaches))
	if got := processReads(h) - reads; got != 0 {
		t.Errorf("the runtime was asked %d times, want nothing asked of a claim that is not working", got)
	}
	if after := h.stored(token); !reflect.DeepEqual(after, before) {
		t.Errorf("the refused claim is stored as %+v, want the claim the step found, untouched: %+v", after, before)
	}
}
