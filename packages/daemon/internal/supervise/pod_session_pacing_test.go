package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAHelloDecisionDoesNotWaitOnTheRegistrationQueue(t *testing.T) {
	t.Parallel()
	const (
		pod = "pod-uid-queue-hello"
		key = "reconnecting-key-aaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	r := newSeamRig(t, pod)
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(key); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	r.h.ready()

	r.restart()
	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(key); err != nil {
		t.Fatalf("reconnecting hello: %v", err)
	}
	if got := len(r.broker.writesFor(session)); got != writesBefore {
		t.Fatalf("reconnecting hello sent %d extra broker writes inline, want 0 (queued behind 100 writes)", got-writesBefore)
	}
	if queued := r.recordsFor("agent-secrets: the pod's session registration is queued", session); len(queued) != 1 {
		t.Fatalf("queued log lines for %s = %d, want 1", session, len(queued))
	}
	for r.timers.fireNextBefore(r.h.clock.Now().Add(time.Minute)) {
	}
	if got := len(r.broker.writesFor(session)); got != writesBefore+1 {
		t.Fatalf("after draining queued turns, broker writes for %s = %d, want %d", session, got, writesBefore+1)
	}
}

func TestANewProcessesRegistrationIsWrittenInItsHelloDecision(t *testing.T) {
	t.Parallel()
	const (
		pod    = "pod-uid-new-binding"
		oldKey = "old-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		newKey = "new-key-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	r := newSeamRig(t, pod)
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(oldKey); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	r.h.ready()

	r.h.rt.ScriptResume(r.inPod(2))
	r.h.must(RequestSuspend{Claim: r.h.token, By: SuspendedByOperator})
	r.h.must(RequestResume{Claim: r.h.token, By: SuspendedByOperator})
	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(newKey); err != nil {
		t.Fatalf("new incarnation hello: %v", err)
	}
	writes := r.broker.writesFor(session)
	if len(writes) != writesBefore+1 || writes[len(writes)-1].thumbprint != newKey {
		t.Fatalf("broker writes for %s after new incarnation hello = %+v, want inline binding write for %s", session, writes, newKey)
	}
	wantInc := runtime.SandboxIncarnation(pod, 2)
	if got := r.h.claim().PodSessionRegistered; got != wantInc {
		t.Fatalf("in-memory PodSessionRegistered = %q, want %q", got, wantInc)
	}
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != wantInc {
		t.Fatalf("stored PodSessionRegistered = %q, want %q", got, wantInc)
	}
	if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusOK {
		t.Fatalf("trade with new key after hello = %d (%s), want 200", status, body)
	}
}

func TestARestartBeforeTheFirstRegistrationIsTakenKeepsItABindingWrite(t *testing.T) {
	t.Parallel()
	const (
		oldKey = "old-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		newKey = "new-key-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	t.Run("shim_connected", func(t *testing.T) {
		const pod = "pod-uid-restart-shim"
		r := newSeamRig(t, pod)
		r.h.rt.ScriptSpawn(r.inPod(1))
		r.h.launch()
		if err := r.hello(oldKey); err != nil {
			t.Fatal(err)
		}
		r.h.register()
		r.h.ready()

		r.h.rt.ScriptResume(r.inPod(2))
		r.h.must(RequestSuspend{Claim: r.h.token, By: SuspendedByOperator})
		r.h.must(RequestResume{Claim: r.h.token, By: SuspendedByOperator})
		r.broker.setStatus(session, http.StatusServiceUnavailable)
		if err := r.hello(newKey); err != nil {
			t.Fatal(err)
		}
		stored := r.h.store.load(r.h.token)
		if stored.State != StateShimConnected || stored.PodSessionRegistered != runtime.SandboxIncarnation(pod, 1) {
			t.Fatalf("stored claim before restart = state %s registered %q, want shim_connected with gen 1 marker", stored.State, stored.PodSessionRegistered)
		}
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusForbidden || !strings.Contains(body, "bound to another key") {
			t.Fatalf("control trade with new key before restart = %d (%s), want 403 bound to another key", status, body)
		}

		r.broker.setStatus(session, http.StatusOK)
		r.restart()
		r.fillQueue(100)
		if err := r.hello(newKey); err != nil {
			t.Fatalf("hello after restart: %v", err)
		}
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusOK {
			t.Fatalf("trade with new key after restart hello = %d (%s), want 200", status, body)
		}
		if got, want := r.h.store.load(r.h.token).PodSessionRegistered, runtime.SandboxIncarnation(pod, 2); got != want {
			t.Fatalf("stored PodSessionRegistered = %q, want %q", got, want)
		}
	})

	t.Run("registered", func(t *testing.T) {
		const pod = "pod-uid-restart-reg"
		r := newSeamRig(t, pod)
		r.broker.seedRow(session, oldKey, 0)
		r.broker.setStatus(session, http.StatusServiceUnavailable)
		r.h.rt.ScriptSpawn(r.inPod(1))
		r.h.launch()
		if err := r.hello(newKey); err != nil {
			t.Fatal(err)
		}
		r.h.register()
		stored := r.h.store.load(r.h.token)
		if stored.State != StateRegistered || stored.PodSessionRegistered != "" {
			t.Fatalf("stored claim before restart = state %s registered %q, want registered with empty marker", stored.State, stored.PodSessionRegistered)
		}
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusForbidden || !strings.Contains(body, "bound to another key") {
			t.Fatalf("control trade with new key before restart = %d (%s), want 403 bound to another key", status, body)
		}

		r.broker.setStatus(session, http.StatusOK)
		r.restart()
		r.fillQueue(100)
		if err := r.hello(newKey); err != nil {
			t.Fatalf("hello after restart: %v", err)
		}
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusOK {
			t.Fatalf("trade with new key after restart hello = %d (%s), want 200", status, body)
		}
		if got, want := r.h.store.load(r.h.token).PodSessionRegistered, runtime.SandboxIncarnation(pod, 1); got != want {
			t.Fatalf("stored PodSessionRegistered = %q, want %q", got, want)
		}
	})
}

func TestARetryTakenLaterRecordsTheRegistration(t *testing.T) {
	t.Parallel()
	const (
		pod = "pod-uid-retry-taken"
		key = "retry-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	r := newSeamRig(t, pod)
	r.broker.setStatus(session, http.StatusServiceUnavailable)
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(key); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != "" {
		t.Fatalf("stored PodSessionRegistered after failed initial write = %q, want empty", got)
	}

	r.broker.setStatus(session, http.StatusOK)
	r.timers.fire()
	r.h.m.Wait()
	wantInc := runtime.SandboxIncarnation(pod, 1)
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != wantInc {
		t.Fatalf("stored PodSessionRegistered after retry succeeded = %q, want %q", got, wantInc)
	}
	r.h.ready()

	r.restart()
	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(key); err != nil {
		t.Fatalf("hello after restart: %v", err)
	}
	if got := len(r.broker.writesFor(session)); got != writesBefore {
		t.Fatalf("re-write after recorded retry sent %d writes inline, want 0", got-writesBefore)
	}
	if queued := r.recordsFor("agent-secrets: the pod's session registration is queued", session); len(queued) != 1 {
		t.Fatalf("queued log lines for %s = %d, want 1", session, len(queued))
	}
}

func TestAReconnectWhoseEnrollmentFailedIsPaced(t *testing.T) {
	t.Parallel()
	const (
		pod = "pod-uid-enroll-failed"
		key = "enroll-failed-key-aaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	r := newSeamRig(t, pod)
	r.secrets.enrollErr = errors.New("broker enrollment down")
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(key); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	r.h.ready()

	wantInc := runtime.SandboxIncarnation(pod, 1)
	stored := r.h.store.load(r.h.token)
	if stored.Enrollment != nil {
		t.Fatalf("stored Enrollment = %+v, want nil after enrollment failure", stored.Enrollment)
	}
	if stored.PodSessionRegistered != wantInc {
		t.Fatalf("stored PodSessionRegistered = %q, want %q persisted independently of enrollment", stored.PodSessionRegistered, wantInc)
	}

	r.restart()
	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(key); err != nil {
		t.Fatalf("hello after restart: %v", err)
	}
	if got := len(r.broker.writesFor(session)); got != writesBefore {
		t.Fatalf("re-write sent %d writes inline, want 0 (paced despite missing enrollment)", got-writesBefore)
	}
	if queued := r.recordsFor("agent-secrets: the pod's session registration is queued", session); len(queued) != 1 {
		t.Fatalf("queued log lines for %s = %d, want 1", session, len(queued))
	}
}

func TestAClaimWithNoRecordCountsByItsReadyTime(t *testing.T) {
	t.Parallel()
	const (
		oldKey = "old-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		newKey = "new-key-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	t.Run("ready 2 hours before", func(t *testing.T) {
		const pod = "pod-uid-unrecorded-2h"
		r := newSeamRig(t, pod)
		r.h.clock.Advance(3 * time.Hour)
		inc := runtime.SandboxIncarnation(pod, 1)
		c := r.h.store.load(r.h.token)
		c.State = StateReady
		c.Generation = 1
		c.Session, c.SessionFile = session, sessionFile
		loc := r.inPod(1).Locator
		c.Locator = &loc
		c.Enrollment = &Enrollment{ID: "enr-1", Incarnation: inc}
		c.LastReady = r.h.clock.Now().Add(-2 * time.Hour)
		c.PodSessionRegistered = ""
		r.restore(c)

		r.fillQueue(100)
		writesBefore := len(r.broker.writesFor(session))
		if err := r.hello(oldKey); err != nil {
			t.Fatal(err)
		}
		if got := len(r.broker.writesFor(session)); got != writesBefore {
			t.Fatalf("ready-2h-ago claim sent %d writes inline, want 0", got-writesBefore)
		}
		if queued := r.recordsFor("agent-secrets: the pod's session registration is queued", session); len(queued) != 1 {
			t.Fatalf("queued log lines for %s = %d, want 1", session, len(queued))
		}
		for r.timers.fireNextBefore(r.h.clock.Now().Add(time.Minute)) {
		}
		r.h.m.Wait()
		if got := r.h.store.load(r.h.token).PodSessionRegistered; got != inc {
			t.Fatalf("stored PodSessionRegistered after queued write succeeded = %q, want %q", got, inc)
		}
	})

	t.Run("ready 10 minutes before", func(t *testing.T) {
		const pod = "pod-uid-unrecorded-10m"
		r := newSeamRig(t, pod)
		r.h.clock.Advance(time.Hour)
		r.broker.seedRow(session, oldKey, 1)
		inc := runtime.SandboxIncarnation(pod, 2)
		c := r.h.store.load(r.h.token)
		c.State = StateReady
		c.Generation = 2
		c.Session, c.SessionFile = session, sessionFile
		loc := r.inPod(2).Locator
		c.Locator = &loc
		c.Enrollment = &Enrollment{ID: "enr-2", Incarnation: inc}
		c.LastReady = r.h.clock.Now().Add(-10 * time.Minute)
		c.PodSessionRegistered = ""
		r.restore(c)

		r.fillQueue(100)
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusForbidden || !strings.Contains(body, "bound to another key") {
			t.Fatalf("control trade with new key before hello = %d (%s), want 403 bound to another key", status, body)
		}
		if err := r.hello(newKey); err != nil {
			t.Fatal(err)
		}
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusOK {
			t.Fatalf("trade with new key after hello behind full queue = %d (%s), want 200", status, body)
		}
		if got := r.h.store.load(r.h.token).PodSessionRegistered; got != inc {
			t.Fatalf("stored PodSessionRegistered = %q, want %q", got, inc)
		}
	})

	t.Run("registered", func(t *testing.T) {
		const pod = "pod-uid-unrecorded-reg"
		r := newSeamRig(t, pod)
		r.h.clock.Advance(3 * time.Hour)
		r.broker.seedRow(session, oldKey, 1)
		inc := runtime.SandboxIncarnation(pod, 2)
		c := r.h.store.load(r.h.token)
		c.State = StateRegistered
		c.Generation = 2
		c.Session, c.SessionFile = session, sessionFile
		loc := r.inPod(2).Locator
		c.Locator = &loc
		c.LastReady = r.h.clock.Now().Add(-2 * time.Hour)
		c.PodSessionRegistered = ""
		r.restore(c)

		r.fillQueue(100)
		if err := r.hello(newKey); err != nil {
			t.Fatal(err)
		}
		if status, body := r.broker.trade(r.server.URL, r.server.Client(), session, newKey); status != http.StatusOK {
			t.Fatalf("trade with new key after registered hello = %d (%s), want 200", status, body)
		}
		if got := r.h.store.load(r.h.token).PodSessionRegistered; got != inc {
			t.Fatalf("stored PodSessionRegistered = %q, want %q", got, inc)
		}
	})
}

func TestAnUnmarkedNonbindingWriteStoppedBeforePersistenceFallsBackSafelyOnRestart(t *testing.T) {
	t.Parallel()
	const (
		pod = "pod-uid-unmarked-unpersisted"
		key = "unmarked-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	r := newSeamRig(t, pod)
	r.h.clock.Advance(3 * time.Hour)
	inc := runtime.SandboxIncarnation(pod, 1)
	c := r.h.store.load(r.h.token)
	c.State = StateReady
	c.Generation = 1
	c.Session, c.SessionFile = session, sessionFile
	loc := r.inPod(1).Locator
	c.Locator = &loc
	c.Enrollment = &Enrollment{ID: "enr-1", Incarnation: inc}
	c.LastReady = r.h.clock.Now().Add(-2 * time.Hour)
	c.PodSessionRegistered = ""
	r.restore(c)

	// Prevent the async Taken event from persisting before restart, modelling a stop before save.
	r.h.store.fail("PutClaim", errors.New("store closed before event persistence"))
	if err := r.hello(key); err != nil {
		t.Fatalf("hello with empty queue: %v", err)
	}
	r.h.m.Wait()
	failures := r.h.records.of("supervise: recording the pod-session registration")
	if len(failures) != 1 || failures[0].level != slog.LevelError {
		t.Fatalf("Taken persistence failure records = %+v, want one at Error", failures)
	}
	wantRecordAttr(t, failures[0], "incarnation", inc)
	if got, ok := failures[0].attr("error"); !ok || !strings.Contains(got.String(), "store closed before event persistence") {
		t.Fatalf("Taken persistence failure = %v, want the injected store error", got)
	}
	r.h.store.fail("PutClaim", nil)
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != "" {
		t.Fatalf("stored PodSessionRegistered = %q, want empty when event persistence failed", got)
	}

	r.restart()
	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(key); err != nil {
		t.Fatalf("hello after restart: %v", err)
	}
	if got := len(r.broker.writesFor(session)); got != writesBefore {
		t.Fatalf("unmarked 2h-old claim sent %d writes inline on restart, want 0 (age fallback)", got-writesBefore)
	}
	for r.timers.fireNextBefore(r.h.clock.Now().Add(time.Minute)) {
	}
	r.h.m.Wait()
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != inc {
		t.Fatalf("stored PodSessionRegistered after queued write persisted = %q, want %q", got, inc)
	}
}

func TestATakenEventOfAnOlderIncarnationRecordsNothing(t *testing.T) {
	t.Parallel()
	const (
		pod    = "pod-uid-stale-taken"
		oldKey = "old-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		newKey = "new-key-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	r := newSeamRig(t, pod)
	r.broker.setStatus(session, http.StatusServiceUnavailable)
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(oldKey); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != "" {
		t.Fatalf("stored PodSessionRegistered after failed write = %q, want empty", got)
	}

	r.broker.setStatus(session, http.StatusOK)
	held, release := r.broker.armHold(session)
	go r.timers.fire()
	testwait.Receive(t, "held old-incarnation retry write", held)

	r.h.rt.ScriptResume(r.inPod(2))
	relaunched := make(chan error, 1)
	go func() {
		if err := r.h.handle(RequestSuspend{Claim: r.h.token, By: SuspendedByOperator}); err != nil {
			relaunched <- err
			return
		}
		relaunched <- r.h.handle(RequestResume{Claim: r.h.token, By: SuspendedByOperator})
	}()
	testwait.Eventually(t, "suspend waiting on held registration write", func() bool {
		_, ok := r.h.m.Deciding().(RequestSuspend)
		return ok
	})
	release()
	if err := testwait.Receive(t, "relaunch completion", relaunched); err != nil {
		t.Fatalf("relaunch: %v", err)
	}
	r.h.m.Wait()

	// A stale Taken event arriving once the claim already holds the new incarnation is also ignored.
	r.h.must(PodSessionTaken{Claim: r.h.token, Incarnation: runtime.SandboxIncarnation(pod, 1)})
	if got := r.h.claim().PodSessionRegistered; got != "" {
		t.Fatalf("in-memory PodSessionRegistered after stale Taken = %q, want empty", got)
	}
	if got := r.h.store.load(r.h.token).PodSessionRegistered; got != "" {
		t.Fatalf("stored PodSessionRegistered after stale Taken = %q, want empty", got)
	}

	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(newKey); err != nil {
		t.Fatalf("new incarnation hello: %v", err)
	}
	if got := len(r.broker.writesFor(session)); got != writesBefore+1 {
		t.Fatalf("new incarnation hello sent %d writes inline, want 1 (still binding)", got-writesBefore)
	}
	if got, want := r.h.store.load(r.h.token).PodSessionRegistered, runtime.SandboxIncarnation(pod, 2); got != want {
		t.Fatalf("stored PodSessionRegistered after new incarnation bound = %q, want %q", got, want)
	}
}

func TestBindingWrite(t *testing.T) {
	t.Parallel()
	now := epoch.Add(3 * time.Hour)
	loc := runtime.Locator{
		Runtime:     runtime.RuntimeSandbox,
		Incarnation: runtime.SandboxIncarnation("pod-uid-table", 2),
		Sandbox:     &runtime.SandboxLocator{PodUID: "pod-uid-table", Generation: 2},
	}
	otherInc := runtime.SandboxIncarnation("pod-uid-table", 1)

	records := []struct {
		name   string
		marker string
	}{
		{"empty", ""},
		{"this incarnation", loc.Incarnation},
		{"another incarnation", otherInc},
	}
	states := []ClaimState{StateRegistered, StateReady}
	readyAges := []struct {
		name string
		age  time.Duration
	}{
		{"10m before", 10 * time.Minute},
		{"exactly 30m before", 30 * time.Minute},
		{"2h before", 2 * time.Hour},
	}

	for _, rec := range records {
		for _, state := range states {
			for _, readyAge := range readyAges {
				want := false
				switch rec.marker {
				case loc.Incarnation:
					want = false
				case otherInc:
					want = true
				default:
					want = state == StateRegistered || readyAge.age < 30*time.Minute
				}
				t.Run(fmt.Sprintf("%s/%s/%s", rec.name, state, readyAge.name), func(t *testing.T) {
					c := Claim{
						State:                state,
						LastReady:            now.Add(-readyAge.age),
						PodSessionRegistered: rec.marker,
					}
					if got := BindingWrite(&c, &loc, now); got != want {
						t.Fatalf("BindingWrite(%+v, %s, %s) = %t, want %t", c, loc.Incarnation, now, got, want)
					}
				})
			}
		}
	}
}

func TestARoleStoppedWhileItsWriteIsQueuedIsCountedCancelled(t *testing.T) {
	t.Parallel()
	const (
		pod = "pod-uid-stop-queued"
		key = "stop-queued-key-aaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	r := newSeamRig(t, pod)
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(key); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	r.h.ready()

	r.restart()
	r.fillQueue(100)
	writesBefore := len(r.broker.writesFor(session))
	if err := r.hello(key); err != nil {
		t.Fatal(err)
	}
	r.h.must(RequestSuspend{Claim: r.h.token, By: SuspendedByOperator})

	if got := len(r.broker.writesFor(session)); got != writesBefore {
		t.Fatalf("stopped queued write reached broker %d times, want 0", got-writesBefore)
	}
	writeCancelled := r.recordsFor("agent-secrets: the pod's session registration write was cancelled", session)
	if len(writeCancelled) != 1 {
		t.Fatalf("write cancelled lines for %s = %d, want 1", session, len(writeCancelled))
	}
	wantRecordAttr(t, writeCancelled[0], "reason", "stopped")
	wantRecordAttr(t, writeCancelled[0], "stage", "queued")

	regCancelled := r.recordsFor("agent-secrets: the pod's session registration was cancelled", session)
	if len(regCancelled) != 1 {
		t.Fatalf("registration cancelled lines for %s = %d, want 1", session, len(regCancelled))
	}
	wantRecordAttr(t, regCancelled[0], "reason", "stopped")
	wantRecordAttr(t, regCancelled[0], "at", "write")
	wantRecordAttr(t, regCancelled[0], "stage", "queued")
}

type observedStopRegistrar struct {
	Registrar
	entered chan struct{}
	proceed <-chan struct{}
}

func (r observedStopRegistrar) KeepPodSession(ctx context.Context, s PodSession) (func(), error) {
	stop, err := r.Registrar.KeepPodSession(ctx, s)
	return func() {
		close(r.entered)
		if r.proceed != nil {
			<-r.proceed
		}
		stop()
	}, err
}

type seamTransport func(*http.Request) (*http.Response, error)

func (f seamTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type heldRevokeEnroller struct {
	Enroller
	release <-chan struct{}
}

func (e heldRevokeEnroller) Revoke(ctx context.Context, id string) error {
	<-e.release
	return e.Enroller.Revoke(ctx, id)
}

func TestARoleStoppedWhileItsWriteIsInFlightIsCountedCancelled(t *testing.T) {
	t.Parallel()
	const key = "stop-inflight-key-aaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, tc := range []struct {
		name           string
		status         int
		wantRegistered int
		wantWriteCanc  int
		stopAfterWrite bool
		wantAt         string
	}{
		{name: "taken answer", status: http.StatusOK, wantRegistered: 2, wantAt: "write"},
		{name: "retryable answer", status: http.StatusServiceUnavailable, wantRegistered: 1, wantWriteCanc: 1, wantAt: "write"},
		{name: "taken before stop", status: http.StatusOK, wantRegistered: 2, stopAfterWrite: true, wantAt: "renewal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSeamRig(t, "pod-uid-stop-inflight-"+strings.ReplaceAll(tc.name, " ", "-"))
			// The rig cleanup reads this context outside the bubble.
			_ = r.h.ctx.Done()
			synctest.Test(t, func(t *testing.T) {
				defer r.h.shutdown()
				// A direct transport keeps the real client and broker handler while allowing
				// synctest to see the stop wait without a socket or a wall-clock delay.
				r.client.HTTP = &http.Client{Transport: seamTransport(func(req *http.Request) (*http.Response, error) {
					rec := httptest.NewRecorder()
					r.broker.ServeHTTP(rec, req)
					return rec.Result(), nil
				})}
				entered := make(chan struct{})
				var allow chan struct{}
				if tc.stopAfterWrite {
					allow = make(chan struct{})
				}
				r.h.m.deps.Registrar = observedStopRegistrar{Registrar: r.h.m.deps.Registrar, entered: entered, proceed: allow}
				revokeRelease := make(chan struct{})
				releaseRevoke := sync.OnceFunc(func() { close(revokeRelease) })
				defer releaseRevoke()
				r.h.m.deps.Secrets = heldRevokeEnroller{Enroller: r.h.m.deps.Secrets, release: revokeRelease}
				r.h.rt.ScriptSpawn(r.inPod(1))
				r.h.launch()
				if err := r.hello(key); err != nil {
					t.Fatal(err)
				}
				r.h.register()
				r.h.ready()

				r.broker.setStatus(session, tc.status)
				held, release := r.broker.armHold(session)
				defer release()
				fired := make(chan struct{})
				go func() { r.timers.fire(); close(fired) }()
				<-held

				stopped := make(chan error, 1)
				go func() {
					stopped <- r.h.handle(RequestSuspend{Claim: r.h.token, By: SuspendedByOperator})
				}()
				<-entered
				// For the in-flight cases, the idle bubble proves the keeper has recorded
				// the stop and is waiting for the write. The other case holds stop outside it.
				synctest.Wait()
				select {
				case err := <-stopped:
					t.Fatalf("suspend returned before held write answered: %v", err)
				default:
				}
				release()
				releaseRevoke()
				if tc.stopAfterWrite {
					<-fired
					close(allow)
				}
				if err := <-stopped; err != nil {
					t.Fatalf("suspend: %v", err)
				}

				if got := len(r.recordsFor("agent-secrets: registered the pod to trade under its session", session)); got != tc.wantRegistered {
					t.Fatalf("registered lines = %d, want %d", got, tc.wantRegistered)
				}
				writeCancelled := r.recordsFor("agent-secrets: the pod's session registration write was cancelled", session)
				if len(writeCancelled) != tc.wantWriteCanc {
					t.Fatalf("write cancelled lines = %d, want %d", len(writeCancelled), tc.wantWriteCanc)
				}
				if tc.wantWriteCanc == 1 {
					wantRecordAttr(t, writeCancelled[0], "reason", "stopped")
					wantRecordAttr(t, writeCancelled[0], "stage", "answered")
				}
				if retries := r.recordsFor("agent-secrets: the pod's session registration was not written; writing it again", session); len(retries) != 0 {
					t.Fatalf("retry lines after stop = %d, want 0", len(retries))
				}
				if armed := r.timers.armedCount(); armed != 0 {
					t.Fatalf("armed timers after stop = %d, want 0 (no retry scheduled)", armed)
				}
				regCancelled := r.recordsFor("agent-secrets: the pod's session registration was cancelled", session)
				if len(regCancelled) != 1 {
					t.Fatalf("registration cancelled lines = %d, want 1", len(regCancelled))
				}
				wantRecordAttr(t, regCancelled[0], "reason", "stopped")
				wantRecordAttr(t, regCancelled[0], "at", tc.wantAt)
				if tc.wantAt == "write" {
					wantRecordAttr(t, regCancelled[0], "stage", "answered")
				} else if _, ok := regCancelled[0].attr("stage"); ok {
					t.Fatal("renewal cancellation unexpectedly named a write stage")
				}
			})
		})
	}
}

func TestAMachineEndedWhileItsWriteIsInFlightIsCountedCancelled(t *testing.T) {
	t.Parallel()
	const (
		pod = "pod-uid-ctx-ended"
		key = "ctx-ended-key-aaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	r := newSeamRig(t, pod)
	r.h.rt.ScriptSpawn(r.inPod(1))
	r.h.launch()
	if err := r.hello(key); err != nil {
		t.Fatal(err)
	}
	r.h.register()
	r.h.ready()

	held, release := r.broker.armHold(session)
	defer release()
	go r.timers.fire()
	testwait.Receive(t, "held renewal write", held)

	r.h.shutdown()
	r.h.m.Wait()

	writeCancelled := r.recordsFor("agent-secrets: the pod's session registration write was cancelled", session)
	if len(writeCancelled) != 1 {
		t.Fatalf("write cancelled lines = %d, want 1", len(writeCancelled))
	}
	wantRecordAttr(t, writeCancelled[0], "reason", "context ended")
	wantRecordAttr(t, writeCancelled[0], "stage", "call")

	regCancelled := r.recordsFor("agent-secrets: the pod's session registration was cancelled", session)
	if len(regCancelled) != 1 {
		t.Fatalf("registration cancelled lines = %d, want 1", len(regCancelled))
	}
	wantRecordAttr(t, regCancelled[0], "reason", "context ended")
	wantRecordAttr(t, regCancelled[0], "at", "write")
	wantRecordAttr(t, regCancelled[0], "stage", "call")
}
