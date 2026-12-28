//go:build linux

package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const settleCause = "the request may have reached the broker, but the helper did not get its result ("

func wantSettled(t *testing.T, what string, resp Response, code string) {
	t.Helper()
	if resp.OK || resp.Code != code || !strings.Contains(resp.Error, "the outcome is unknown") {
		t.Fatalf("%s: %+v; want %s saying the outcome is unknown", what, resp, code)
	}
	if !strings.Contains(resp.Error, settleCause) || strings.Contains(resp.Error, "did not end in") {
		t.Errorf("%s: error %q; want settle's cause %q, not the timer's \"did not end in\"", what, resp.Error, settleCause)
	}
}

func armBrokerCall(t *testing.T, clock *clocktest.Fake, replies <-chan callAnswer, what string) {
	t.Helper()
	now := clock.Now()
	timer := now.Add(DefaultBrokerCallBound + DefaultBrokerCallSlack)
	want := []time.Time{now.Add(DefaultBrokerCallBound), timer, timer.Add(brokerCallConnSpare)}
	if armed := clock.AwaitArmed(t, what+": the op's bound, brokerCall's timer and the connection's deadline", len(want)); !slices.EqualFunc(armed, want, time.Time.Equal) {
		t.Fatalf("%s: the server armed %v; want the op's bound at %v, brokerCall's timer at %v and the connection's deadline at %v", what, armed, want[0], want[1], want[2])
	}
	select {
	case reply := <-replies:
		t.Fatalf("%s: answered before the server's clock moved: %+v %v", what, reply.resp, reply.err)
	default:
	}
}

func TestAFailedRequestIsKnownOrUnknownByWhetherTheBrokerGotIt(t *testing.T) {
	t.Parallel()
	enroll := func(t *testing.T, r *rig) (string, bool) {
		t.Helper()
		_, _, err := r.srv.Broker.EnrollIdentity(context.Background(), identity{RuntimeID: "box-1", Thumbprint: "tp-1"})
		if err == nil {
			t.Fatal("the enrollment answered no error; want the broker's failure")
		}
		return err.Error(), outcomeUnknown(err)
	}
	revoke := func(t *testing.T, r *rig) (string, bool) {
		t.Helper()
		err := r.srv.Broker.Revoke(context.Background(), "enr-1")
		if err == nil {
			t.Fatal("the revoke answered no error; want the broker's failure")
		}
		return err.Error(), outcomeUnknown(err)
	}
	login := func(t *testing.T, r *rig) (string, bool) {
		t.Helper()
		resp := r.call(t, Request{Op: "login"})
		if resp.OK || resp.Code != CodeLoginFailed {
			t.Fatalf("login: %+v; want %s", resp, CodeLoginFailed)
		}
		return resp.Error, strings.Contains(resp.Error, "the outcome is unknown")
	}
	for _, tc := range []struct {
		name       string
		what       string
		run        func(t *testing.T, r *rig) (string, bool)
		credential bool
		refuse     bool
		fail       func(f *fakeBroker)
		unknown    bool
	}{
		{name: "a 503 on the enrollment is unknown", what: "the enrollment", run: enroll, credential: true, fail: func(f *fakeBroker) { f.failFirst = 1 }, unknown: true},
		{name: "the broker's 503 MEMBER_KIND_UNCHECKABLE on the enrollment is a known failure", what: "the enrollment", run: enroll, credential: true, fail: func(f *fakeBroker) { f.enrollUncheckable = true }},
		{name: "a front door's 408 on the enrollment is unknown", what: "the enrollment", run: enroll, credential: true, fail: func(f *fakeBroker) { f.enrollPage = http.StatusRequestTimeout }, unknown: true},
		{name: "a front door's 429 on the enrollment is a known failure", what: "the enrollment", run: enroll, credential: true, fail: func(f *fakeBroker) { f.enrollPage = http.StatusTooManyRequests }},
		{name: "a 200 with no enrollment_id on the enrollment is unknown", what: "the enrollment", run: enroll, credential: true, fail: func(f *fakeBroker) { f.enrollEmpty2xx = true }, unknown: true},
		{name: "a refused dial on the enrollment is a known failure", what: "the enrollment", run: enroll, credential: true, refuse: true},
		{name: "a 503 on the revoke is unknown", what: "the revoke", run: revoke, credential: true, fail: func(f *fakeBroker) { f.revokeFailFirst = 1 }, unknown: true},
		{name: "a refused dial on the revoke is a known failure", what: "the revoke", run: revoke, credential: true, refuse: true},
		{name: "a 503 on the device authorization is unknown", what: "login", run: login, fail: func(f *fakeBroker) { f.deviceAuthFail = 1 }, unknown: true},
		{name: "a 200 with no device_code or user_code on the device authorization is unknown", what: "login", run: login, fail: func(f *fakeBroker) { f.deviceAuthEmpty2xx = true }, unknown: true},
		{name: "a refused dial on the device authorization is a known failure", what: "login", run: login, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, "")
			if tc.credential {
				r.login(t)
			}
			if tc.refuse {
				r.srv.Broker.URL = cipheraddr.New("http://" + testport.Refused(t))
			}
			if tc.fail != nil {
				r.fake.mu.Lock()
				tc.fail(r.fake)
				r.fake.mu.Unlock()
			}
			failure, unknown := tc.run(t, r)
			if unknown != tc.unknown {
				t.Fatalf("%s: error %q says the outcome is unknown: %v, want %v", tc.what, failure, unknown, tc.unknown)
			}
			if strings.Contains(failure, "ALREADY_ENROLLED") {
				t.Fatalf("%s: error %q holds ALREADY_ENROLLED, which agentbox reads as a refusal", tc.what, failure)
			}
		})
	}
}

func TestAnOpHeldOnALockAnswersUnknownAtTheBoundAndSendsNothingAfter(t *testing.T) {
	t.Parallel()
	var out syncBuffer
	r := newLoggedRigOn(t, "", slog.New(slog.NewTextHandler(&out, nil)))
	r.srv.Broker.loginMu.Lock()
	released := false
	release := func() {
		if !released {
			released = true
			r.srv.Broker.loginMu.Unlock()
		}
	}
	defer release()

	const what = "login held on a lock past its bound"
	replies := sendCall(t, r.sock, Request{Op: "login"})
	armBrokerCall(t, r.clock, replies, what)
	r.clock.Advance(DefaultBrokerCallBound + time.Second)
	resp := replyOf(t, replies, what)
	if resp.OK || resp.Code != CodeLoginFailed || !strings.Contains(resp.Error, "the outcome is unknown") {
		t.Fatalf("%s: %+v; want %s saying the outcome is unknown", what, resp, CodeLoginFailed)
	}
	if !strings.Contains(resp.Error, "did not end in") {
		t.Fatalf("%s: error %q; want the timer's answer, that the operation did not end in its bound", what, resp.Error)
	}

	release()
	ended := `msg="a broker call answered as unknown has ended" op=login`
	waitUpTo(t, func() bool { return strings.Contains(out.String(), ended) },
		"the op did not end once the lock it waited on was released, though its context had ended at the bound")
	r.fake.mu.Lock()
	arrivals := r.fake.deviceAuthArrivals
	r.fake.mu.Unlock()
	if arrivals != 0 {
		t.Fatalf("the fake received %d POST /v1/oauth/device_authorization after the helper answered; want none (log: %s)", arrivals, out.Lines("broker call"))
	}
}

func TestALoginPastTheBoundEndsItsDeviceAuthorizationAndAnswersUnknown(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	t.Cleanup(r.fake.srv.CloseClientConnections)
	r.fake.mu.Lock()
	r.fake.deviceAuthHold = true
	r.fake.mu.Unlock()

	const what = "login past its bound"
	replies := sendCall(t, r.sock, Request{Op: "login"})
	armBrokerCall(t, r.clock, replies, what)
	waitFor(t, func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.deviceAuthHeld == 1
	})
	r.clock.Advance(DefaultBrokerCallBound)
	wantSettled(t, what, replyOf(t, replies, what), CodeLoginFailed)
	ended := func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.deviceAuthEnded == 1
	}
	waitUpTo(t, ended, "the broker never saw the device authorization's request end; the bound must end it")
}

func TestAStoppingHelperAnswersItsBrokerCallBeforeServeReturns(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	t.Cleanup(r.fake.srv.CloseClientConnections)
	r.fake.mu.Lock()
	r.fake.deviceAuthHold = true
	r.fake.mu.Unlock()

	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: r.sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	line, err := json.Marshal(Request{Op: "login"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.deviceAuthHeld == 1
	})

	r.cancel()
	testwait.Receive(t, "Serve to return once its context ended", r.served)
	raw, err := conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, maxLine)
	var n int
	var readErr error
	if err := raw.Read(func(fd uintptr) bool {
		n, readErr = syscall.Read(int(fd), buf)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if n <= 0 {
		t.Fatalf("Serve returned before the helper answered: nothing was on the connection (%d, %v)", n, readErr)
	}
	if at, bounded := testwait.GiveUpAt(t); bounded {
		if err := conn.SetReadDeadline(at); err != nil {
			t.Fatal(err)
		}
	}
	rest, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read the rest of the answer: %v; the helper must close the connection before Serve returns", err)
	}
	answer := append(buf[:n], rest...)
	var resp Response
	if err := json.Unmarshal(bytes.TrimSpace(answer), &resp); err != nil {
		t.Fatalf("the answer %q is not one JSON object: %v", answer, err)
	}
	if resp.OK || resp.Code != CodeLoginFailed || !strings.Contains(resp.Error, "the outcome is unknown") {
		t.Fatalf("login cut off by the stop: %+v; want %s saying the outcome is unknown", resp, CodeLoginFailed)
	}
}

func TestARegisterWaitingForItsEnrollmentDoesNotHoldTheStop(t *testing.T) {
	t.Parallel()
	const wait = 6 * time.Second
	r := newRigOn(t, "")
	r.login(t)
	gate, _ := testGate(t)
	r.fake.mu.Lock()
	r.fake.enrollGate = gate
	r.fake.mu.Unlock()
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))

	sendCall(t, r.sock, Request{Op: "register", WaitSeconds: int(wait / time.Second)})
	waitFor(t, func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.enrollArrivals >= 1
	})

	stopped := time.Now()
	r.cancel()
	testwait.Receive(t, fmt.Sprintf("Serve to return with a register still in its %s wait", wait), r.served)
	t.Logf("Serve returned %s after its context ended, with a register still in its %s wait", time.Since(stopped), wait)
}

func TestUnregisterAnswersBeforeItsRevokeEnds(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	gate, open := testGate(t)
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	reg := r.call(t, Request{Op: "register", WaitSeconds: 5})
	if !reg.OK || reg.State != "enrolled" || reg.EnrollmentID == "" {
		t.Fatalf("register: %+v", reg)
	}
	r.fake.mu.Lock()
	r.fake.revokeGate = gate
	r.fake.mu.Unlock()

	un := r.call(t, Request{Op: "unregister"})
	if !un.OK {
		t.Fatalf("unregister with its revoke held: %+v", un)
	}
	held := func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.revokeAttempts == 1
	}
	waitUpTo(t, held, "unregister answered, but its revoke never reached the broker")
	if _, deletes, _ := r.fake.snapshot(); len(deletes) != 0 {
		t.Fatalf("a DELETE landed while the fake held every DELETE: %v", deletes)
	}

	open()
	testwait.Until(t, "the revoke unregister fired off to land once the broker let it", func() ([]string, bool) {
		_, deletes, _ := r.fake.snapshot()
		return deletes, len(deletes) == 1
	})
	if _, deletes, _ := r.fake.snapshot(); len(deletes) != 1 || deletes[0] != reg.EnrollmentID {
		t.Fatalf("the revoke after unregister deleted %v once the broker let it; want %s", deletes, reg.EnrollmentID)
	}
}
