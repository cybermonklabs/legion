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
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

const (
	wantCompactionReaches   = "A compaction reaches an agent that is ready or idle"
	wantCompactionLive      = "ready or idle"
	wantFreshSessionReaches = "A fresh session reaches an agent that is registered, ready or idle, one that is suspended, failed or retired, and one whose claim is stored working and that no process stands behind"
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
	token := idleOnTheLadder(t, h)
	conn := connected(h, token)
	release := conn.HoldCompact()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)
	}()
	waitForCompacting(t, h, token)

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
	release()

	recorder := testwait.Receive(t, "the compaction's answer", answered)
	settled(h, token)
	if observation.Kind == runtime.StaleAddress {
		if recorder.Code != http.StatusOK {
			t.Fatalf("the compaction over the process the repoint replaces = %d, want the 200 of a claim given back; body %s",
				recorder.Code, recorder.Body)
		}
		if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
			t.Fatalf("the turn %s's live process takes under the park: %v", token, err)
		}
	} else if recorder.Code != http.StatusConflict {
		t.Fatalf("the compaction whose claim lost its process = %d, want the 409 of a claim not given back; body %s",
			recorder.Code, recorder.Body)
	}
	view := m.View()
	if view.State != supervise.StateWorking || view.Compacting {
		t.Fatalf("the claim is %s and reports Compacting %v, want the working claim the park kept over the process it records",
			view.State, view.Compacting)
	}
	if view.WakeWaiting == nil || view.WakeWaiting.Kind != supervise.WakeLaunch {
		t.Fatalf("the claim's waiting wake is %+v, want the relaunch the pacing holds", view.WakeWaiting)
	}
	if view.SuspensionHeld {
		t.Fatalf("the claim reports a suspension held by %s, want none: nothing was asked of it while it waited",
			view.SuspensionHeldBy)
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

func workingUnderAParkedRefresh(t *testing.T, h *harness) claim.Token {
	t.Helper()
	park := pacedUntilParked(h)
	token := idleOnTheLadder(t, h)

	park()
	m, _ := h.supervisor.Machine(token)
	stale := m.Claim()
	stale.PluginContract = DaemonAPIVersion() - 1
	if err := h.store.PutClaim(h.ctx, stale); err != nil {
		t.Fatalf("seed %s at an earlier plugin contract: %v", token, err)
	}
	// The process reported, after its last turn, that nothing of its own runs: the report an
	// automatic refresh waits for before it replaces a worker's process (supervise.ReplacementHold).
	if known, err := h.store.PutClaimActivity(h.ctx, token, stale.Generation, claim.SessionActivity{At: time.Now()}); err != nil || !known {
		t.Fatalf("report that nothing of %s's process runs = %t, %v", token, known, err)
	}
	m = h.supervisor.restart(t, token)
	if err := m.Handle(h.ctx, supervise.StalePlugin{Claim: token, Trigger: "sweep"}); err != nil {
		t.Fatalf("the sweep's post of %s's stale plugin: %v", token, err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("the turn %s's live process takes under the park: %v", token, err)
	}
	settled(h, token)

	view := m.View()
	if view.State != supervise.StateWorking {
		t.Fatalf("the claim is %s, want the working claim the park kept over the process it records", view.State)
	}
	if view.WakeWaiting == nil || view.WakeWaiting.Kind != supervise.WakePluginRefresh {
		t.Fatalf("the claim's waiting wake is %+v, want the refresh lane's relaunch the pacing holds", view.WakeWaiting)
	}
	return token
}

func TestARecoveryRefusedWhileTheStalePluginRefreshWaitsItsTurnNamesTheLaunchInFlight(t *testing.T) {
	t.Parallel()
	for _, door := range compactDoors() {
		t.Run("the compaction: "+door.name, func(t *testing.T) {
			t.Parallel()
			h := compactHarness(t, nil)
			token := workingUnderAParkedRefresh(t, h)

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

			refusedSaying(t, recorder, http.StatusConflict, claimUnsettled,
				parkedRelaunchRefusal(token, wantCompactionReaches))
		})
	}
	for _, door := range freshSessionDoors() {
		t.Run("the fresh session: "+door.name, func(t *testing.T) {
			t.Parallel()
			h := compactHarness(t, nil)
			token := workingUnderAParkedRefresh(t, h)

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

			refusedSaying(t, recorder, http.StatusConflict, claimUnsettled,
				parkedRelaunchRefusal(token, wantFreshSessionReaches))
		})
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
	token := idleOnTheLadder(t, h)
	conn := connected(h, token)
	release := conn.HoldCompact()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)
	}()
	waitForCompacting(t, h, token)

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
	release()

	recorder := testwait.Receive(t, "the compaction's answer", answered)
	settled(h, token)
	if cause.processGone {
		if recorder.Code != http.StatusConflict {
			t.Fatalf("the compaction whose claim lost its process = %d, want the 409 of a claim not given back; body %s",
				recorder.Code, recorder.Body)
		}
	} else {
		if recorder.Code != http.StatusOK {
			t.Fatalf("the compaction over the process the repoint replaces = %d, want the 200 of a claim given back; body %s",
				recorder.Code, recorder.Body)
		}
		if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
			t.Fatalf("the turn %s's live process takes after the refusal: %v", token, err)
		}
	}
	view := m.View()
	if view.State != supervise.StateWorking || view.Compacting || view.SuspensionHeld || view.WakeWaiting != nil {
		t.Fatalf("the claim is %s reporting Compacting %v, a suspension held %v and wake %+v; want the working claim the refusal left with nothing waiting over it",
			view.State, view.Compacting, view.SuspensionHeld, view.WakeWaiting)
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
	if view.State != supervise.StateWorking || view.ProcessGone || view.Compacting || view.SuspensionHeld || view.WakeWaiting != nil {
		t.Fatalf("the restored claim is %s reporting ProcessGone %v, compacting %v, a suspension held %v and wake %+v; want the working claim the restart rebuilds with no memory of the dead process",
			view.State, view.ProcessGone, view.Compacting, view.SuspensionHeld, view.WakeWaiting)
	}
	return token
}

type deadProcessWindow struct {
	name    string
	build   func(t *testing.T, h *harness) claim.Token
	keptEnd bool
}

func deadProcessWindows() []deadProcessWindow {
	return []deadProcessWindow{
		{"a relaunch the store refused", func(t *testing.T, h *harness) claim.Token {
			t.Helper()
			return workingAfterTheRelaunchWasRefused(t, h, aDeath())
		}, true},
		{"a daemon restart over that claim", restoredWorkingOverADeadProcess, false},
	}
}

func owedAndSent(t *testing.T, h *harness, token claim.Token) (string, int) {
	t.Helper()
	pending := h.stored(token).Pending
	if pending == nil {
		t.Fatalf("%s holds no task, want the task it owes on the ladder", token)
	}
	return pending.ID, len(claimConn(t, h, token).Prompts())
}

func wantGivenBack(t *testing.T, h *harness, token claim.Token, owed string, sent int) {
	t.Helper()
	settled(h, token)
	if after := h.stored(token); after.State != supervise.StateIdle || after.Session != "ses_implementer" {
		t.Errorf("the claim the read gave back is %s recording session %q, want it idle, as the compaction found it, on the session it had",
			after.State, after.Session)
	}
	if prompts := claimConn(t, h, token).Prompts()[sent:]; len(prompts) != 1 || prompts[0].DeliveryID != owed {
		t.Errorf("the connection was sent %#v by the request, want one prompt of the task the claim owes, %s", prompts, owed)
	}
}

func claimConn(t *testing.T, h *harness, token claim.Token) *fake.Conn {
	t.Helper()
	registered, ok := h.conns.Conn(token)
	conn, isFake := registered.(*fake.Conn)
	if !ok || !isFake {
		t.Fatalf("%s has connection %#v registered, want the fake connection the window registered", token, registered)
	}
	return conn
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
			givenBack := window.keptEnd && verdict.result.Kind == runtime.Alive
			for _, door := range recoveryDoors() {
				t.Run(window.name+": "+verdict.name+": "+door.name, func(t *testing.T) {
					t.Parallel()
					h := compactHarness(t, nil)
					token := window.build(t, h)
					h.runtime.ScriptProbe(verdict.result)
					reads := processReads(h)
					var owed string
					var sent int
					if givenBack {
						owed, sent = owedAndSent(t, h, token)
					}

					recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

					if givenBack {
						refusedSaying(t, recorder, http.StatusConflict, claimInATurn,
							noLongerWorkingRefusal(token, supervise.StateIdle, door.reaches))
					} else {
						refusedSaying(t, recorder, http.StatusConflict, claimInATurn,
							inATurnRefusal(token, door.cutsTheTurn, door.reaches))
					}
					if got := processReads(h) - reads; got != 1 {
						t.Errorf("the request read the claim's process %d times, want the one read its answer turns on", got)
					}
					if givenBack {
						wantGivenBack(t, h, token, owed, sent)
					} else if after := h.stored(token); after.State != supervise.StateWorking || after.Session != "ses_implementer" {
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
			SessionFile: "/sessions/ses_controller.jsonl", CapabilityHash: capabilityHash("secret"), PluginContract: DaemonAPIVersion()},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses_controller"},
		supervise.StreamTurnStart{Claim: token},
	} {
		if err := m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("%T for %s: %v", ev, token, err)
		}
	}
	if view := m.View(); view.State != supervise.StateWorking || view.ProcessGone || view.Compacting || view.SuspensionHeld || view.WakeWaiting != nil {
		t.Fatalf("the controller is %s reporting ProcessGone %v, compacting %v, a suspension held %v and wake %+v; want it working in a turn with nothing reported or waiting",
			view.State, view.ProcessGone, view.Compacting, view.SuspensionHeld, view.WakeWaiting)
	}
	return token
}

func deadControllerRefusal(token claim.Token) string {
	return string(token) + " is stored working over a process that is no longer running, so it runs no " +
		"Oh My Pi session to compact. The daemon's controller keeper ends a controller stored working only " +
		"once its turn has been open longer than controller_turn_bound_minutes, and does not resume one an " +
		"operator suspended, so the operator starts it again now: " +
		"`legion claims suspend --claim " + string(token) + "`, then `legion claims resume --claim " + string(token) + "`"
}

func TestACompactionOfTheControllerOverADeadProcessNamesTheOperatorsSuspendAndResume(t *testing.T) {
	t.Parallel()
	windows := []deadProcessWindow{
		{"a controller in a turn", workingController, false},
		{"a daemon restart over that controller", func(t *testing.T, h *harness) claim.Token {
			t.Helper()
			token := workingController(t, h)
			h.supervisor.restart(t, token)
			return token
		}, false},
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

				if suspended := h.operator(http.MethodPost, route+"suspend", nil); suspended.Code != http.StatusOK {
					t.Fatalf("the suspend the refusal names = %d, want the 200 of a suspension landed where it arrived; body %s",
						suspended.Code, suspended.Body)
				}
				if state := h.stored(token).State; state != supervise.StateSuspended {
					t.Fatalf("the controller is %s after the suspend, want it suspended", state)
				}
				if resumed := h.operator(http.MethodPost, route+"resume", nil); resumed.Code != http.StatusAccepted {
					t.Fatalf("the resume the refusal names = %d, want 202: it is answered once its start is written launching; body %s", resumed.Code, resumed.Body)
				}
				if m, _ := h.supervisor.Machine(token); m.Claim().State != supervise.StateLaunching {
					t.Errorf("the controller is %s after the resume, want it launching", m.Claim().State)
				}
			})
		}
	}
}

type failingClaimWriteStore struct {
	supervise.Store
	refuse atomic.Pointer[func(supervise.Claim) bool]
}

func (s *failingClaimWriteStore) PutClaim(ctx context.Context, c supervise.Claim) error {
	if refuse := s.refuse.Load(); refuse != nil && (*refuse)(c) {
		return fmt.Errorf("write the claim %s: the store did not answer", c.Token)
	}
	return s.Store.PutClaim(ctx, c)
}

func (s *failingClaimWriteStore) refusing(refuse func(supervise.Claim) bool) {
	s.refuse.Store(&refuse)
}

func failingClaimWrites(h *harness) *failingClaimWriteStore {
	writes := &failingClaimWriteStore{Store: h.supervisor.deps.Store}
	h.supervisor.deps.Store = writes
	return writes
}

const wantSuspendedClaimStarts = "It is suspended, and nothing starts a suspended claim by itself, so a fresh session asked again is what starts it"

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
			if !strings.HasSuffix(note, wantSuspendedClaimStarts) {
				t.Errorf("the answer says %q, want it to end %q", note, wantSuspendedClaimStarts)
			}
			if got := processReads(h) - reads; got != 1 {
				t.Errorf("the request read the claim's process %d times, want the one read its answer turns on", got)
			}
			after := h.stored(token)
			if after.State != supervise.StateSuspended || after.Session != "" {
				t.Errorf("the claim is %s recording session %q, want the suspended claim with no session the refused start left",
					after.State, after.Session)
			}
		})
		t.Run(door.name+": the forget the store would not write", func(t *testing.T) {
			t.Parallel()
			h := compactHarness(t, nil)
			writes := failingClaimWrites(h)
			token := workingAfterTheRelaunchWasRefused(t, h, aDeath())
			h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			writes.refusing(func(c supervise.Claim) bool { return c.Session == "" })

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

			if recorder.Code != http.StatusOK {
				t.Fatalf("the fresh session whose forget was refused = %d, want the 200 of a claim that was stopped; body %s",
					recorder.Code, recorder.Body)
			}
			note := freshSessionNote(t, recorder)
			for _, want := range []string{
				string(token) + " was stopped for a fresh session, and the forget of the session it recorded was refused: ",
				fmt.Sprintf("write the claim %s: the store did not answer", token),
			} {
				if !strings.Contains(note, want) {
					t.Errorf("the answer says %q, want %q in it", note, want)
				}
			}
			if !strings.HasSuffix(note, wantSuspendedClaimStarts) {
				t.Errorf("the answer says %q, want it to end %q", note, wantSuspendedClaimStarts)
			}
			m, _ := h.supervisor.Machine(token)
			if c := m.Claim(); c.State != supervise.StateSuspended || c.Session != "" {
				t.Errorf("the machine holds the claim %s recording session %q, want it suspended with the session forgotten and the write owed",
					c.State, c.Session)
			}
			if after := h.stored(token); after.State != supervise.StateSuspended || after.Session != "ses_implementer" {
				t.Errorf("the stored claim is %s recording session %q, want the suspension written and the forget not",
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
			if after := h.stored(token); after.State != supervise.StateSuspended || after.Session != "" {
				t.Errorf("the stored claim is %s recording session %q, want the suspension and the forget written and the launch not",
					after.State, after.Session)
			}
		})
		t.Run(door.name+": the live process the read finds instead", func(t *testing.T) {
			t.Parallel()
			h := compactHarness(t, nil)
			token := workingAfterTheRelaunchWasRefused(t, h, aDeath())
			h.runtime.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
			reads := processReads(h)
			owed, sent := owedAndSent(t, h, token)

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

			refusedSaying(t, recorder, http.StatusConflict, claimInATurn,
				noLongerWorkingRefusal(token, supervise.StateIdle, wantFreshSessionReaches))
			if got := processReads(h) - reads; got != 1 {
				t.Errorf("the request read the claim's process %d times, want the one read its answer turns on", got)
			}
			wantGivenBack(t, h, token, owed, sent)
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
			if started := h.stored(token).State != supervise.StateSuspended; started != row.startAnswers {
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
			token := readyImplementer(t, h)
			m, _ := h.supervisor.Machine(token)
			if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
				t.Fatalf("start %s's turn: %v", token, err)
			}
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
	t.Run("the suspension", func(t *testing.T) {
		t.Parallel()
		h := compactHarness(t, nil)
		token := workingUnderAParkedRelaunch(t, h, runtime.Observation{Kind: runtime.Gone})
		m, _ := h.supervisor.Machine(token)
		recorder := httptest.NewRecorder()

		suspended := routeServer(h).suspendForFreshSession(recorder, httptest.NewRequest(http.MethodPost, "/", nil), m, token,
			supervise.SuspendedByOperator)

		if suspended {
			t.Fatal("the suspension landed, want it refused for the parked relaunch")
		}
		refusedSaying(t, recorder, http.StatusConflict, claimUnsettled, parkedRelaunchRefusal(token, wantFreshSessionReaches))
		if now := m.View(); now.State != supervise.StateWorking || !relaunchWaits(now) || now.SuspensionHeld {
			t.Errorf("the claim is %s with wake %+v and a suspension held %v, want it left working under the parked relaunch with nothing held",
				now.State, now.WakeWaiting, now.SuspensionHeld)
		}
	})
}

func TestAFreshSessionsSuspensionRefusedAsWorkingIsAnsweredByASecondRead(t *testing.T) {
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
			token := readyImplementer(t, h)
			m, _ := h.supervisor.Machine(token)
			if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
				t.Fatalf("start %s's turn: %v", token, err)
			}
			if view := m.View(); view.State != supervise.StateWorking || view.WakeWaiting != nil || view.Compacting {
				t.Fatalf("the claim is %s with wake %+v and compacting %v, want it in a turn with nothing parked over it",
					view.State, view.WakeWaiting, view.Compacting)
			}
			h.runtime.ScriptProbe(row.probe)
			reads := processReads(h)
			before := h.stored(token)
			recorder := httptest.NewRecorder()

			suspended := routeServer(h).suspendForFreshSession(recorder, httptest.NewRequest(http.MethodPost, "/", nil), m, token,
				supervise.SuspendedByOperator)

			if suspended {
				t.Fatal("the suspension landed, want it refused for the claim in a turn")
			}
			refusedSaying(t, recorder, http.StatusConflict, row.code, row.message(token))
			if got := processReads(h) - reads; got != 1 {
				t.Errorf("the step read the claim's process %d times, want the one read made again after the refusal", got)
			}
			if view := m.View(); view.State != supervise.StateWorking || view.SuspensionHeld {
				t.Errorf("the claim is %s with a suspension held %v, want it left working with nothing held", view.State, view.SuspensionHeld)
			}
			if after := h.stored(token); !reflect.DeepEqual(after, before) {
				t.Errorf("the refused claim is stored as %+v, want the claim the step found, untouched: %+v", after, before)
			}
		})
	}
}

func TestARecoveryRefusedAsWorkingWhoseLaterViewIsNotWorkingAnswersThatTheClaimMoved(t *testing.T) {
	t.Parallel()
	for _, door := range []struct {
		name    string
		reaches string
		refuse  func(s *server, w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token, view supervise.ClaimView)
	}{
		{"the fresh session", wantFreshSessionReaches, func(s *server, w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token, view supervise.ClaimView) {
			s.refuseSuspensionRefusedAsWorking(w, r, m, token, view, supervise.SuspendedByOperator)
		}},
		{"the compaction", wantCompactionReaches, func(s *server, w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token, view supervise.ClaimView) {
			s.refuseState(w, r, m, token, supervise.StateWorking, view, supervise.SuspendedByOperator)
		}},
	} {
		t.Run(door.name, func(t *testing.T) {
			t.Parallel()
			h := compactHarness(t, nil)
			token := readyImplementer(t, h)
			m, _ := h.supervisor.Machine(token)
			view := m.View()
			if view.State == supervise.StateWorking || view.SuspensionHeld || view.Compacting {
				t.Fatalf("the claim is %s with a suspension held %v and compacting %v, want it out of working with nothing held",
					view.State, view.SuspensionHeld, view.Compacting)
			}
			reads := processReads(h)
			before := h.stored(token)
			recorder := httptest.NewRecorder()

			door.refuse(routeServer(h), recorder, httptest.NewRequest(http.MethodPost, "/", nil), m, token, view)

			refusedSaying(t, recorder, http.StatusConflict, claimUnsettled, movedClaimRefusal(token, door.reaches))
			if got := processReads(h) - reads; got != 0 {
				t.Errorf("the runtime was asked %d times, want nothing asked of a claim that is not working", got)
			}
			if after := h.stored(token); !reflect.DeepEqual(after, before) {
				t.Errorf("the refused claim is stored as %+v, want the claim the step found, untouched: %+v", after, before)
			}
		})
	}
}

func suspensionHeldOverTheParkedRelaunch(t *testing.T, h *harness, observation runtime.Observation) claim.Token {
	t.Helper()
	token := workingUnderAParkedRelaunch(t, h, observation)
	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("the suspend of the parked claim = %d, want the 202 of one held for the turn's end; body %s",
			recorder.Code, recorder.Body)
	}
	m, _ := h.supervisor.Machine(token)
	view := m.View()
	if view.State != supervise.StateWorking || !view.SuspensionHeld {
		t.Fatalf("the claim is %s holding %v, want the working claim with the operator's suspension held",
			view.State, view.SuspensionHeld)
	}
	if view.WakeWaiting == nil || view.WakeWaiting.Kind != supervise.WakeLaunch {
		t.Fatalf("the claim's waiting wake is %+v, want the relaunch the pacing still holds", view.WakeWaiting)
	}
	return token
}

func suspensionHeldOverATurn(t *testing.T, h *harness) claim.Token {
	t.Helper()
	token := readyImplementer(t, h)
	m, _ := h.supervisor.Machine(token)
	if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start %s's turn: %v", token, err)
	}
	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("the suspend of the claim in a turn = %d, want the 202 of one held for the turn's end; body %s",
			recorder.Code, recorder.Body)
	}
	view := m.View()
	if view.State != supervise.StateWorking || !view.SuspensionHeld {
		t.Fatalf("the claim is %s holding %v, want the working claim with the operator's suspension held",
			view.State, view.SuspensionHeld)
	}
	if view.WakeWaiting != nil {
		t.Fatalf("the pacing holds %+v over the claim, want nothing held: this window is the suspension on its own",
			*view.WakeWaiting)
	}
	return token
}

func suspensionHeldOverATurnByTheDaemon(t *testing.T, h *harness) claim.Token {
	t.Helper()
	token := readyImplementer(t, h)
	m, _ := h.supervisor.Machine(token)
	if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start %s's turn: %v", token, err)
	}
	err := m.Handle(h.ctx, supervise.RequestSuspend{
		Claim: token, Reason: "the daemon's suspension reached the claim in a turn", By: supervise.SuspendedByDaemon})
	if !errors.Is(err, supervise.ErrSuspendHeld) {
		t.Fatalf("the daemon's suspend of the claim in a turn = %v, want the ErrSuspendHeld of one held", err)
	}
	view := m.View()
	if view.State != supervise.StateWorking || !view.SuspensionHeld || view.SuspensionHeldBy != supervise.SuspendedByDaemon {
		t.Fatalf("the claim is %s holding %v by %q, want the working claim with the daemon's suspension held",
			view.State, view.SuspensionHeld, view.SuspensionHeldBy)
	}
	return token
}

func suspensionHeldOverACompaction(t *testing.T, h *harness) claim.Token {
	t.Helper()
	token := readyImplementer(t, h)
	conn := connected(h, token)
	release := conn.HoldCompact()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)
	}()
	waitForCompacting(t, h, token)
	t.Cleanup(func() {
		release()
		testwait.Receive(t, "the released compaction's answer", answered)
	})
	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("the suspend of the claim being compacted = %d, want the 202 of one held for the compaction's end; body %s",
			recorder.Code, recorder.Body)
	}
	m, _ := h.supervisor.Machine(token)
	view := m.View()
	if view.State != supervise.StateWorking || !view.SuspensionHeld || !view.Compacting {
		t.Fatalf("the claim is %s holding %v, compacting %v; want the claim still being compacted with the operator's suspension held",
			view.State, view.SuspensionHeld, view.Compacting)
	}
	return token
}

func suspensionHeldOverALaunchThatHasNotRegistered(t *testing.T, h *harness) claim.Token {
	t.Helper()
	token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("the suspend of the launching claim = %d, want the 202 of one held for the agent's ready; body %s",
			recorder.Code, recorder.Body)
	}
	m, _ := h.supervisor.Machine(token)
	view := m.View()
	if view.State != supervise.StateLaunching || !view.SuspensionHeld {
		t.Fatalf("the claim is %s holding %v, want the launching claim with the operator's suspension held",
			view.State, view.SuspensionHeld)
	}
	return token
}

type heldSuspensionCase struct {
	name  string
	code  string
	start func(t *testing.T, h *harness) claim.Token
}

func heldSuspensionCases() []heldSuspensionCase {
	cases := []heldSuspensionCase{
		{"a turn of the claim's own", claimInATurn, suspensionHeldOverATurn},
		{"a turn under the daemon's own hold", claimInATurn, suspensionHeldOverATurnByTheDaemon},
		{"a compaction in flight", claimInATurn, suspensionHeldOverACompaction},
		{"a launch that has not registered", claimUnsettled, suspensionHeldOverALaunchThatHasNotRegistered},
	}
	for _, cause := range parkedRelaunchCauses() {
		cases = append(cases, heldSuspensionCase{
			name: "a relaunch parked by " + cause.name,
			code: claimInATurn,
			start: func(t *testing.T, h *harness) claim.Token {
				return suspensionHeldOverTheParkedRelaunch(t, h, cause.observation)
			},
		})
	}
	return cases
}

func heldSuspensionRefusal(token claim.Token, startsAgain, operation, liveStates string) string {
	return string(token) + " has a suspension held over it, and " + operation + " reaches no agent a " +
		"suspension waits over, whatever state it is in. Of the agents with no suspension held over them, " +
		startsAgain + " reaches those that are suspended, failed or retired, and " + operation +
		" reaches those that are " + liveStates + ". " + wantAskAgainLater
}

func TestARecoveryRefusedUnderAHeldSuspensionSaysTheClaimStopsWorking(t *testing.T) {
	t.Parallel()
	for _, held := range heldSuspensionCases() {
		for _, door := range compactDoors() {
			t.Run(held.name+": "+door.name, func(t *testing.T) {
				t.Parallel()
				h := compactHarness(t, nil)
				token := held.start(t, h)
				m, _ := h.supervisor.Machine(token)
				heldBy := m.View().SuspensionHeldBy

				recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

				door.wantHeldRefusal(t, recorder, token, heldBy, held.code)
			})
		}
		for _, door := range freshSessionDoors() {
			t.Run(held.name+": "+door.name, func(t *testing.T) {
				t.Parallel()
				h := compactHarness(t, nil)
				token := held.start(t, h)
				m, _ := h.supervisor.Machine(token)
				heldBy := m.View().SuspensionHeldBy

				recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

				door.wantHeldRefusal(t, recorder, token, heldBy, held.code,
					heldSuspensionRefusal(token, freshSessionName, "a fresh session", wantFreshSessionLive))
				if !m.View().SuspensionHeld {
					t.Errorf("the refused claim holds no suspension, want the one the refusal left held")
				}
			})
		}
	}
}

func TestACompactionRefusedUnderAHeldSuspensionOverTheControllerNamesItsKeeper(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token, _ := h.launchController()
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil); recorder.Code != http.StatusAccepted {
		t.Fatalf("the suspend of the launching controller = %d, want the 202 of one held for the agent's ready; body %s",
			recorder.Code, recorder.Body)
	}
	m, _ := h.supervisor.Machine(token)
	if view := m.View(); view.State != supervise.StateLaunching || !view.SuspensionHeld {
		t.Fatalf("the controller is %s holding %v, want the launching claim with the operator's suspension held",
			view.State, view.SuspensionHeld)
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refusedSaying(t, recorder, http.StatusConflict, claimUnsettled,
		heldSuspensionRefusal(token, controllerKeeperName, "a compaction", wantCompactionLive))
}

func suspensionHeldOverAReadyAgent(t *testing.T, h *harness) claim.Token {
	t.Helper()
	token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil); recorder.Code != http.StatusAccepted {
		t.Fatalf("the suspend of the launching claim = %d, want the 202 of one held for the agent's ready; body %s",
			recorder.Code, recorder.Body)
	}
	h.runtime.FailSuspend(errors.New("the runtime refused the stop"))
	registered := h.registered(h.bootToken(token), "ses_implementer")
	if recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret, Generation: 1,
	}, nil); recorder.Code == http.StatusNoContent {
		t.Fatal("the ready whose held stop the runtime refused answered 204, want the runtime's failure")
	}
	h.runtime.FailSuspend(nil)
	m, _ := h.supervisor.Machine(token)
	view := m.View()
	if view.State != supervise.StateReady || !view.SuspensionHeld {
		t.Fatalf("the claim is %s holding %v, want the ready claim with the operator's suspension held",
			view.State, view.SuspensionHeld)
	}
	return token
}
