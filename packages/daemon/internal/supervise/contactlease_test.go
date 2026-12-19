package supervise

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/apihealth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var R1ContactReportingContract int

func r1ContactContract(t *testing.T) int {
	t.Helper()
	if R1ContactReportingContract <= 0 {
		t.Fatal("the external contract fixture did not resolve the API registry")
	}
	return R1ContactReportingContract
}

func r1LeaseHarness(t *testing.T) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.deps.ContactReportingContract = r1ContactContract(t)
	h.deps.PluginContract = h.deps.ContactReportingContract
	h.deps.ContactHealth = apihealth.New(h.clock.Now())
	h.start(queuedClaim())
	return h
}

func r1HTTPIdentity(c Claim, renew bool) HTTPContact {
	input := HTTPContact{Session: c.Session, Generation: c.Generation,
		CapabilityHash: bytes.Clone(c.CapabilityHash), Lease: renew}
	if c.Locator != nil {
		input.Incarnation = c.Locator.Incarnation
	}
	return input
}

func r1Timer(t *testing.T, m *Machine, kind TimerKind) Timer {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.timers[kind]
	if !ok {
		t.Fatalf("%s is not armed", kind)
	}
	return Timer{Claim: m.claim.Token, Kind: kind, Generation: m.claim.Generation, Seq: a.seq,
		DeliveryID: a.deliveryID, Incarnation: m.claim.Locator.Incarnation, Window: m.contactWindow(kind).sequence}
}

func TestR1LeaseOrder(t *testing.T) {
	t.Run("ready_precedes_queued_registration", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateRegistered)
		queued := r1Timer(t, h.m, TimerRegistration)
		h.clock.setNow(epoch.Add(66*time.Minute - time.Second))
		h.ready()
		h.must(queued)
		h.wantState(StateReady)
		h.wantBudgets(Budgets{})
		h.wantCalls("Suspend", 0)
		r1Timer(t, h.m, TimerContactLease)
	})
	t.Run("second_ready_does_not_renew", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateWorking)
		h.advance(59 * time.Minute)
		h.ready()
		h.advance(time.Minute)
		h.wantCalls("Suspend", 1)
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{Deaths: 1, LaunchFailures: 1})
	})
	t.Run("held_suspension", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateWorking)
		h.m.deps.Timeouts.Stop = 2 * time.Hour
		err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
		if !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("suspend = %v, want a held suspension", err)
		}
		h.advance(time.Hour - time.Nanosecond)
		h.wantState(StateWorking)
		h.wantCalls("Suspend", 0)
		h.advance(time.Nanosecond)
		h.wantState(StateSuspended)
		h.wantBudgets(Budgets{})
		h.wantCalls("Resume", 0)
		if h.claim().SuspendedBy != SuspendedByOperator {
			t.Fatal("the lapse lost the operator's suspension")
		}
	})
	t.Run("death_limit", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateWorking)
		h.m.mu.Lock()
		h.m.claim.Budgets.Deaths = testLimits().LaunchFailures - 1
		h.m.mu.Unlock()
		h.advance(time.Hour)
		h.wantState(StateFailed)
		h.wantBudgets(Budgets{Deaths: testLimits().LaunchFailures})
		h.wantCalls("Resume", 0)
		if h.claim().Pending == nil {
			t.Fatal("the death limit discarded the held task")
		}
	})
	t.Run("lifecycle_refuses_relaunch", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateWorking)
		h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
		h.advance(time.Hour)
		h.wantCalls("Suspend", 1)
		h.wantCalls("Resume", 0)
		h.wantBudgets(Budgets{Deaths: 1})
		if !h.claim().DeathCharged {
			t.Fatal("a refused relaunch forgot the already-decided death")
		}
	})
	t.Run("idle_release", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateIdle)
		queued := r1Timer(t, h.m, TimerContactLease)
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByReleased})
		h.must(queued)
		h.advance(time.Hour)
		h.wantState(StateSuspended)
		h.wantBudgets(Budgets{})
		h.wantCalls("Resume", 0)
	})
	t.Run("eligible_without_marked_read", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateWorking)
		h.advance(time.Hour - time.Nanosecond)
		h.wantCalls("Suspend", 0)
		h.advance(time.Nanosecond)
		h.wantCalls("Suspend", 1)
		h.wantBudgets(Budgets{Deaths: 1, LaunchFailures: 1})
	})
	t.Run("legacy_has_no_lease", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.m.deps.ContactReportingContract++
		h.reach(StateReady)
		h.advance(2 * time.Hour)
		h.wantState(StateReady)
		h.wantCalls("Suspend", 0)
	})
}

func TestR1LeaseLifetime(t *testing.T) {
	t.Run("only_marked_current_identity_renews", func(t *testing.T) {
		for _, wrong := range []string{"unmarked", "session", "generation", "incarnation", "hash", "rotated_hash", "marked"} {
			t.Run(wrong, func(t *testing.T) {
				h := r1LeaseHarness(t)
				h.reach(StateWorking)
				input := r1HTTPIdentity(h.claim(), wrong != "unmarked")
				switch wrong {
				case "session":
					input.Session = "another-session"
				case "generation":
					input.Generation++
				case "incarnation":
					input.Incarnation += "-old"
				case "hash":
					input.CapabilityHash = []byte("another-secret-hash")
				case "rotated_hash":
					h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
						CapabilityHash: []byte("rotated"), PluginContract: h.deps.PluginContract})
				}
				h.advance(59 * time.Minute)
				before, writes := h.claim(), len(h.store.history())
				accepted := h.m.ObserveHTTPContact(input)
				if accepted != (wrong == "marked" || wrong == "unmarked") {
					t.Fatalf("contact accepted = %t for %s", accepted, wrong)
				}
				if !reflect.DeepEqual(before, h.claim()) || len(h.store.history()) != writes {
					t.Fatal("contact wrote a claim or changed durable claim fields")
				}
				h.advance(time.Minute)
				if wrong == "marked" {
					h.wantCalls("Suspend", 0)
					h.advance(59 * time.Minute)
				}
				h.wantCalls("Suspend", 1)
			})
		}
	})
	t.Run("restart_begins_at_boot", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateWorking)
		h.advance(59 * time.Minute)
		h.deps.ContactBoot = h.clock.Now()
		h.deps.ContactHealth = apihealth.New(h.clock.Now())
		h.restart()
		h.advance(time.Hour - time.Nanosecond)
		h.wantCalls("Suspend", 0)
		h.advance(time.Nanosecond)
		h.wantCalls("Suspend", 1)
	})
	t.Run("all_restored_machines_share_the_boot_origin", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateWorking)
		h.advance(59 * time.Minute)
		h.deps.ContactBoot = epoch.Add(time.Minute)
		h.deps.ContactHealth = apihealth.New(h.deps.ContactBoot)
		h.restart()
		h.advance(2*time.Minute - time.Nanosecond)
		h.wantCalls("Suspend", 0)
		h.advance(time.Nanosecond)
		h.wantCalls("Suspend", 1)
	})
	t.Run("same_process_rebuild_preserves_window", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateWorking)
		before := r1Timer(t, h.m, TimerContactLease)
		h.advance(59 * time.Minute)
		h.m.mu.Lock()
		h.m.giveBackHeld()
		h.m.rebuild(h.ctx, h.store.load(h.token))
		h.m.mu.Unlock()
		after := r1Timer(t, h.m, TimerContactLease)
		if before.Window != after.Window || before.Seq == after.Seq {
			t.Fatal("rebuild reset the logical lease or reused a callback sequence")
		}
		h.advance(time.Minute)
		h.wantCalls("Suspend", 1)
	})
	t.Run("stop_refusal_is_retryable", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateWorking)
		alive := h.locator()
		h.rt.FailSuspend(errBoom)
		h.advance(time.Hour)
		h.wantCalls("Suspend", 1)
		h.wantCalls("Resume", 0)
		h.wantBudgets(Budgets{})
		if h.locator() != alive || h.claim().ProcessGone || h.claim().DeathCharged {
			t.Fatal("a refused stop fabricated a process end")
		}
		h.rt.FailSuspend(nil)
		h.advance(testProbe)
		h.wantCalls("Suspend", 2)
		h.wantCalls("Resume", 1)
		h.wantBudgets(Budgets{Deaths: 1, LaunchFailures: 1})
	})
	t.Run("renewal_fences_queued_lapse", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateWorking)
		queued := r1Timer(t, h.m, TimerContactLease)
		h.advance(59 * time.Minute)
		if !h.m.ObserveHTTPContact(r1HTTPIdentity(h.claim(), true)) {
			t.Fatal("renewal refused")
		}
		h.must(queued)
		h.wantCalls("Suspend", 0)
		h.wantBudgets(Budgets{})
	})
	t.Run("replacement_fences_queued_lapse_and_old_secret", func(t *testing.T) {
		h := r1LeaseHarness(t)
		h.reach(StateWorking)
		queued := r1Timer(t, h.m, TimerContactLease)
		old := r1HTTPIdentity(h.claim(), true)
		h.observe(runtime.Gone)
		h.relaunched()
		before := h.claim()
		if h.m.ObserveHTTPContact(old) {
			t.Fatal("an old incarnation renewed the replacement")
		}
		h.must(queued)
		if !reflect.DeepEqual(before, h.claim()) {
			t.Fatal("an old lapse charged the replacement")
		}
	})
}

func TestR1ContactMemoryOnly(t *testing.T) {
	h := r1LeaseHarness(t)
	h.reach(StateWorking)
	h.store.fail("PutClaim", errBoom)
	if err := h.handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session}); err == nil {
		t.Fatal("the fixture did not leave a claim write owed")
	}
	h.store.fail("PutClaim", nil)
	h.m.mu.Lock()
	owed := h.m.owedWrite
	h.m.mu.Unlock()
	if owed == nil {
		t.Fatal("no pending repair")
	}
	before, writes := h.claim(), len(h.store.history())
	if !h.m.ObserveHTTPContact(r1HTTPIdentity(before, true)) {
		t.Fatal("current contact refused")
	}
	h.m.mu.Lock()
	stillOwed := h.m.owedWrite == owed
	h.m.mu.Unlock()
	if !stillOwed || len(h.store.history()) != writes || !reflect.DeepEqual(before, h.claim()) {
		t.Fatal("contact settled a repair, wrote a claim or changed activity")
	}
}

func TestR1ContactWithConcurrentExpiry(t *testing.T) {
	clock := newFakeClock()
	health := apihealth.New(clock.Now())
	for round := range 12 {
		var machines []*harness
		for i := range 4 {
			h := newBareHarness(t)
			h.clock, h.deps.Clock, h.deps.ContactHealth = clock, clock, health
			h.rt.Now = clock.Now
			h.deps.ContactReportingContract = r1ContactContract(t)
			h.deps.PluginContract = h.deps.ContactReportingContract
			c := queuedClaim()
			c.Token = claim.Token(fmt.Sprintf("contact-race-%d-%d", round, i))
			h.token = c.Token
			pod := fmt.Sprintf("contact-pod-%d", i)
			h.rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: c.Token,
				Incarnation: runtime.SandboxIncarnation(pod, 1), Sandbox: &runtime.SandboxLocator{
					Namespace: "test", Name: pod, PodUID: pod, Container: runtime.IssuePodContainer, Generation: 1}}})
			h.start(c)
			h.reach(StateWorking)
			machines = append(machines, h)
		}
		clock.setNow(clock.Now().Add(time.Hour))
		barrier := make(chan struct{})
		var wg sync.WaitGroup
		for i, h := range machines {
			input := r1HTTPIdentity(h.claim(), true)
			queued := r1Timer(t, h.m, TimerContactLease)
			gone := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: clock.Now()}}
			operations := []func(){
				func() { h.m.ObserveHTTPContact(input) },
				func() { h.m.Handle(context.Background(), queued) },
				func() { h.m.Handle(context.Background(), gone) },
			}
			if i%2 == 0 {
				operations = append(operations, h.cancel)
			}
			for _, f := range operations {
				wg.Add(1)
				go func() { defer wg.Done(); <-barrier; f() }()
			}
		}
		close(barrier)
		wg.Wait()
		for _, h := range machines {
			old := r1HTTPIdentity(h.claim(), true)
			h.shutdown()
			h.m.Wait()
			before := h.claim()
			if h.m.ObserveHTTPContact(old) {
				t.Fatal("a halted machine renewed")
			}
			h.m.Handle(context.Background(), Timer{Claim: h.token, Kind: TimerContactLease, Generation: old.Generation,
				Incarnation: old.Incarnation, Seq: 1, Window: 1})
			if !reflect.DeepEqual(before, h.claim()) {
				t.Fatal("a stale callback charged a replacement after shutdown")
			}
		}
	}
	if got := health.Reconcile(clock.Now()); got.ReporterPods != 0 {
		t.Fatalf("stopped reporters remain: %+v", got)
	}
}

func TestR1ContactHistoryLifetime(t *testing.T) {
	for _, end := range []string{"renew", "suspend", "release", "replace", "halt"} {
		t.Run(end, func(t *testing.T) {
			h := r1LeaseHarness(t)
			h.reach(StateReady)
			report := r1Reporters(h)
			report()
			h.advance(10 * time.Minute)
			r1Recover(h, report)
			health := h.deps.ContactHealth
			if credit, _ := health.Overlap(epoch, h.clock.Now()); credit != 10*time.Minute {
				t.Fatalf("active lease retained %s, want ten minutes", credit)
			}
			switch end {
			case "renew":
				if !h.m.ObserveHTTPContact(r1HTTPIdentity(h.claim(), true)) {
					t.Fatal("renewal refused")
				}
			case "suspend":
				h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
			case "release":
				h.must(RequestSuspend{Claim: h.token, By: SuspendedByReleased})
			case "replace":
				h.observe(runtime.Gone)
			case "halt":
				h.shutdown()
				h.m.Wait()
			}
			if credit, _ := health.Overlap(epoch, h.clock.Now()); credit != 0 {
				t.Fatalf("%s retained obsolete credit %s", end, credit)
			}
		})
	}
}

func TestR1ParkedContactLease(t *testing.T) {
	h := pacedHarness(t, wakeRate, func(d *Deps) {
		d.ContactReportingContract = r1ContactContract(t)
		d.PluginContract = d.ContactReportingContract
		d.ContactHealth = apihealth.New(epoch)
	})
	h.reach(StateReady)
	first := r1Timer(t, h.m, TimerContactLease)
	h.m.deps.PluginContract = refreshContract
	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	waiting := h.wantWaitingWake(WakePluginRefresh)
	h.m.mu.Lock()
	_, armed := h.m.timers[TimerContactLease]
	h.m.mu.Unlock()
	if armed {
		t.Fatal("a parked replacement left the contact timer armed")
	}
	h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.advance(waiting.At.Sub(h.clock.Now()))
	again := r1Timer(t, h.m, TimerContactLease)
	if again.Window != first.Window {
		t.Fatal("watchAgain replaced the logical lease")
	}
	h.advance(epoch.Add(time.Hour - time.Nanosecond).Sub(h.clock.Now()))
	h.wantCalls("Suspend", 0)
	h.advance(time.Nanosecond)
	h.wantCalls("Suspend", 1)
}

func TestR1RegistrationPendingDoesNotWaitForDecision(t *testing.T) {
	h := r1LeaseHarness(t)
	h.reach(StateRegistered)
	pending := make(chan bool, 1)
	h.m.mu.Lock()
	func() {
		defer h.m.mu.Unlock()
		go func() { pending <- h.m.RegistrationPending() }()
		if !testwait.Receive(t, "probe eligibility while a machine decision holds its lock", pending) {
			t.Fatal("the pending registration was absent")
		}
	}()
	h.ready()
	if h.m.RegistrationPending() {
		t.Fatal("ready left a pending registration")
	}
}

func TestR1RefusedReadyPreservesRegistrationOrigin(t *testing.T) {
	h, s := refusingHarness(t, queuedClaim(), func(h *harness) {
		h.deps.ContactReportingContract = r1ContactContract(t)
		h.deps.PluginContract = h.deps.ContactReportingContract
		h.deps.ContactHealth = apihealth.New(epoch)
	})
	h.reach(StateRegistered)
	first := r1Timer(t, h.m, TimerRegistration)
	h.clock.setNow(epoch.Add(59 * time.Minute))
	s.refuseCalls("PutClaim")
	if err := h.handle(RequestReady{Claim: h.token, Session: session, Generation: h.generation()}); err == nil {
		t.Fatal("the ready write was not refused")
	}
	h.wantState(StateRegistered)
	again := r1Timer(t, h.m, TimerRegistration)
	if again.Window != first.Window {
		t.Fatal("a refused ready granted a new registration window")
	}
	s.refuseWhere(nil)
	h.advance(7 * time.Minute)
	h.wantCalls("Suspend", 1)
	h.wantBudgets(Budgets{LaunchFailures: 1})
}

func TestR1StoppedProcessStaysStoppedAfterARefusedStateWrite(t *testing.T) {
	h, s := refusingHarness(t, queuedClaim(), func(h *harness) {
		h.deps.ContactReportingContract = r1ContactContract(t)
		h.deps.PluginContract = h.deps.ContactReportingContract
		h.deps.ContactHealth = apihealth.New(epoch)
	})
	h.reach(StateReady)
	old := r1HTTPIdentity(h.claim(), true)
	s.refuseCalls("PutClaim")
	if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator}); err == nil {
		t.Fatal("the stop's state write was not refused")
	}
	h.wantState(StateReady)
	h.wantCalls("Suspend", 1)
	if h.m.ObserveHTTPContact(old) {
		t.Fatal("an HTTP request of the stopped incarnation renewed after the state rebuild")
	}
	s.refuseWhere(nil)
	h.advance(2 * time.Hour)
	h.wantCalls("Suspend", 1)
	h.wantBudgets(Budgets{})
}

func TestR1AReversedDeathKeepsTheOriginalLeaseBound(t *testing.T) {
	h := r1LeaseHarness(t)
	h.reach(StateWorking)
	h.advance(59 * time.Minute)
	loc := h.locator()
	h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: loc, Kind: runtime.Gone, At: h.clock.Now()}}); err == nil {
		t.Fatal("the death's relaunch was not refused")
	}
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: loc, Kind: runtime.Alive, At: h.clock.Now()}})
	h.advance(time.Minute)
	h.wantCalls("Suspend", 1)
}

func TestR1ARefusedTerminalWriteKeepsRegistrationOrigin(t *testing.T) {
	h, s := refusingHarness(t, queuedClaim(), func(h *harness) {
		h.deps.ContactReportingContract = r1ContactContract(t)
		h.deps.PluginContract = h.deps.ContactReportingContract
		h.deps.ContactHealth = apihealth.New(epoch)
		h.deps.Limits.LaunchFailures = 1
	})
	h.reach(StateRegistered)
	first := r1Timer(t, h.m, TimerRegistration)
	h.clock.setNow(epoch.Add(66 * time.Minute))
	s.refuseCalls("PutClaim")
	if err := h.handle(first); err == nil {
		t.Fatal("the terminal write was not refused")
	}
	h.wantState(StateRegistered)
	h.wantCalls("Suspend", 0)
	if again := r1Timer(t, h.m, TimerRegistration); again.Window != first.Window {
		t.Fatal("a refused terminal write granted a new startup window")
	}
	s.refuseWhere(nil)
	h.advance(testProbe)
	h.wantState(StateFailed)
	h.wantCalls("Suspend", 1)
	h.wantBudgets(Budgets{LaunchFailures: 1})
}

func TestR1ContactWindowRecoveryEvidence(t *testing.T) {
	h := r1LeaseHarness(t)
	h.reach(StateRegistered)
	original := h.m.ContactWindows().Registration
	report := r1Reporters(h)
	report()
	h.advance(55 * time.Minute)
	r1Recover(h, report)
	before, writes, calls := h.claim(), len(h.store.history()), len(h.rt.Methods())
	for range 2 {
		window := h.m.ContactWindows().Registration
		if window.Sequence != original.Sequence || window.Credit != 55*time.Minute || !window.Due.Equal(epoch.Add(121*time.Minute)) {
			t.Fatalf("recovered window = %+v", window)
		}
		if !window.Armed || !window.ArmedFor.Equal(epoch.Add(66*time.Minute)) {
			t.Fatalf("a calculated deadline was confused with an armed timer: %+v", window)
		}
	}
	if !reflect.DeepEqual(before, h.claim()) || len(h.store.history()) != writes || len(h.rt.Methods()) != calls {
		t.Fatal("a contact-window snapshot performed a durable or runtime decision")
	}
	h.ready()
	if h.m.ContactWindows().Registration.Sequence != 0 {
		t.Fatal("ready retained an active registration window")
	}
	found := false
	for _, record := range h.records.of(ContactDeadlineLine) {
		reason, _ := record.attr("reason")
		window, _ := record.attr("window")
		credit, _ := record.attr("credit")
		due, _ := record.attr("due")
		if reason.String() == "end" && window.Uint64() == original.Sequence && credit.Duration() == 55*time.Minute && due.Time().Equal(epoch.Add(121*time.Minute)) {
			found = true
		}
	}
	if !found {
		t.Fatal("the final registration release logged no actual recovered credit and effective due")
	}
}

func TestR1ContactStopRefusalKeepsTheRuntimeErrorTextOutOfLogs(t *testing.T) {
	const password, query, body = "madeUpStopPassword0123", "madeUpStopQuery0123", "madeUpStopBody0123"
	secrets := []string{password, query, body}
	for _, tc := range []struct {
		name, class string
		cause       error
	}{
		{"runtime", "runtime", nil},
		{"canceled", "canceled", context.Canceled},
		{"deadline", "deadline", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &url.Error{Op: "Post", URL: "https://legion:" + password + "@pod.invalid/v1/stop?token=" + query,
				Err: fmt.Errorf("answered 502: {\"secret\":%q}", body)}
			refused := error(transport)
			if tc.cause != nil {
				refused = fmt.Errorf("%w: %w", transport, tc.cause)
			}
			h := r1LeaseHarness(t)
			h.reach(StateWorking)
			h.rt.FailSuspend(refused)
			h.advance(time.Hour)
			records := h.records.of(ContactStopLine)
			if len(records) != 1 {
				t.Fatalf("contact stop records = %d, want 1", len(records))
			}
			outcome, _ := records[0].attr("outcome")
			class, _ := records[0].attr("errorClass")
			if outcome.String() != "refused" || class.String() != tc.class {
				t.Fatalf("contact stop record outcome %q class %q, want refused %q", outcome, class, tc.class)
			}
			if _, raw := records[0].attr("error"); raw {
				t.Fatal("the contact stop record carries the runtime's error")
			}
			for _, line := range append(h.logs.lines(ContactStopLine), h.logs.lines("supervise: timer")...) {
				for _, secret := range secrets {
					if strings.Contains(line, secret) {
						t.Fatalf("a log line leaks %q: %s", secret, line)
					}
				}
			}
			returned := false
			for _, record := range h.records.of("supervise: timer") {
				timer, _ := record.attr("timer")
				value, _ := record.attr("error")
				err, _ := value.Any().(error)
				var original *url.Error
				if timer.String() != string(TimerContactLease) || !errors.Is(err, refused) || !errors.As(err, &original) || original != transport {
					continue
				}
				returned = true
				if !strings.Contains(err.Error(), "("+tc.class+")") {
					t.Fatalf("the returned error %q names no class %q", err, tc.class)
				}
				for _, secret := range secrets {
					if strings.Contains(err.Error(), secret) {
						t.Fatalf("the returned error leaks %q: %s", secret, err)
					}
				}
			}
			if !returned {
				t.Fatal("the lapse decision did not return the runtime's refusal")
			}
			if h.claim().ProcessGone || h.claim().DeathCharged {
				t.Fatal("a refused stop fabricated a process end")
			}
			h.rt.FailSuspend(nil)
			h.advance(testProbe)
			h.wantCalls("Suspend", 2)
			h.wantBudgets(Budgets{Deaths: 1, LaunchFailures: 1})
		})
	}
}
