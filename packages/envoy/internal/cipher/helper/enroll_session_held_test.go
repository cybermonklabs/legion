//go:build linux

// What enrollLoop does with 403 SESSION_HELD, the broker keeping this session's name for
// another principal (dispatch://INFRA-1167).
//
// The refusal is of the principal THIS attempt enrolled under, and not of the name for ever:
// the helper chooses that principal again at every attempt (Broker.signingAuthority), so the
// person who holds the name signing in on this box makes the next attempt theirs, and that one
// enrols and adopts what their session left on the box it came from — the carry this whole
// change exists for. Nothing else starts an enrollment of a session that is already live, so a
// loop that gave up here would leave the session signing nothing until its process restarted.
//
// So the loop keeps asking, on a ladder of its own up to heldRetryCap rather than the minute
// every other enroll failure retries on; it keeps the refusal on the session as its last error,
// which `sessions`, a register reply and every sign answer report; and it enrols the moment the
// principal changes.
package helper

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/logtest"
)

// holderSignIns is the box's sign-ins, and with them the fake broker's rule about the name.
// Current answers no sign-in until signIn, and that machine's own credential is what the
// helper enrols under; from signIn on it answers the holder's own credential and frees the
// name in the fake at the same moment, because the fake refuses a held name to whatever
// authority asks (heldSessions is keyed on the name alone) while the real broker refuses it to
// every principal but the one holding it. So the first attempt made under the holder's
// credential is the one the broker accepts, and every attempt before it is refused.
type holderSignIns struct {
	mu        sync.Mutex
	authority *cipherclient.Authority
	free      func()
}

func (h *holderSignIns) Current(context.Context) (*cipherclient.Authority, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.authority != nil && h.free != nil {
		h.free()
		h.free = nil
	}
	return h.authority, nil
}

func (h *holderSignIns) Refused(context.Context, string) error { return nil }

func (h *holderSignIns) SignedIn() (string, string, error) { return "", "", nil }

func (h *holderSignIns) signIn(authority *cipherclient.Authority) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.authority = authority
}

// waitUpTo waits for cond through the shared wait (testwait.Until), failing with why when it never
// holds, since what never came is what such a failure has to say. waitFor is waitUpTo with a why
// that names no fact.
func waitUpTo(t *testing.T, cond func() bool, why string) {
	t.Helper()
	testwait.Until(t, why, func() (bool, bool) {
		held := cond()
		return held, held
	})
}

func TestAnEnrollRefusedSessionHeldBacksOffAndEnrolsWhenThePrincipalChanges(t *testing.T) {
	t.Parallel()
	const heldName = "99999999-8888-4777-8666-555555555555"
	f := newFakeBroker(t)
	f.heldSessions = map[string]bool{heldName: true}
	var out logtest.Buffer
	log := slog.New(slog.NewJSONHandler(&out, nil))
	signIns := &holderSignIns{free: func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.heldSessions, heldName)
	}}
	fake := clocktest.New(time.Now())
	srv := &Server{
		Registry: NewRegistry(filepath.Join(t.TempDir(), "sessions.json")),
		Broker: &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"),
			MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Log: log, SignIns: signIns, Clock: clocktest.New(time.Now())},
		Hostname: "testhost", PeerOf: PeerOf, Log: log, MinRenew: time.Second, Clock: fake,
	}
	t.Cleanup(srv.Broker.Close)
	if _, err := srv.Broker.Login(context.Background(), "testhost"); err != nil {
		t.Fatalf("login: %v", err)
	}
	fireFirstPoll(t, srv.Broker)
	waitFor(t, func() bool { return srv.Broker.LoginStatus().State == "issued" })

	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	sess, err := newSession(os.Getpid(), 1, SessionRuntimeID(heldName), heldName, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Registry.Add(sess)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	start := func() {
		go func() {
			defer close(done)
			srv.enrollLoop(ctx, sess)
		}()
	}
	t.Cleanup(func() {
		srv.Registry.Close()
		cancel()
		testwait.Receive(t, "the enroll loop to return once the row cancelled it", done)
	})

	enrollCounts := func() (arrivals, posts int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.enrollArrivals, len(f.posts)
	}
	posts := func() int {
		_, n := enrollCounts()
		return n
	}
	extraPOST := func() bool {
		sent, _, _ := f.snapshot()
		for _, post := range sent[min(2, len(sent)):] {
			if post["operator"] == "ada@example.com" {
				return true
			}
		}
		return false
	}
	loopReturned := func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	awaitHelper := func(t *testing.T, what string, act func(), want func() bool) {
		t.Helper()
		const extraAda = "an enroll as ada@example.com beyond the second, before grace signed in: a wake that no install made restarted the ladder"
		before := fake.Armed()
		beforeArrivals, beforePosts := enrollCounts()
		act()
		stop := testwait.Until(t, what, func() (string, bool) {
			if want() {
				return "", true
			}
			if extraPOST() {
				return extraAda, true
			}
			next := 0
			for _, at := range fake.Armed() {
				for next < len(before) && before[next].Before(at) {
					next++
				}
				if next == len(before) || !before[next].Equal(at) {
					return fmt.Sprintf("a new deadline was armed for %v", at), true
				}
				next++
			}
			if loopReturned() {
				return "the enroll loop returned", true
			}
			return "", false
		})
		wanted := stop == "" || want()
		if stop != extraAda && extraPOST() {
			stop = extraAda
		}
		if wanted && stop != extraAda {
			return
		}
		sent, _, _ := f.snapshot()
		operators := make([]any, 0, len(sent))
		for _, post := range sent {
			operators = append(operators, post["operator"])
		}
		arrivals, _ := enrollCounts()
		t.Fatalf("%s: %s (operators: %v). Enroll arrivals: %d (before: %d), recorded POSTs: %d (before: %d), last error: %q, armed: %v, loop returned: %t",
			what, stop, operators, arrivals, beforeArrivals, len(sent), beforePosts, sess.snapshot().LastError, fake.Armed(), loopReturned())
	}

	t0 := fake.Now()
	first := t0.Add(time.Second)
	awaitHelper(t, "the helper to send its first enroll for the held name and arm the first retry", start, func() bool {
		return posts() > 0 && slices.ContainsFunc(fake.Armed(), first.Equal)
	})
	checkFirstCount := func() {
		t.Helper()
		if arrivals, n := enrollCounts(); n != 1 {
			t.Fatalf("%d enroll POSTs before the row fired the retry's first wait; want one: a second came from a wake no install made (arrivals: %d, last error: %q, armed: %v)",
				n, arrivals, sess.snapshot().LastError, fake.Armed())
		}
	}
	checkFirstCount()
	fake.AwaitArmedAt(t, "the enroll retry's first wait, a second from now", first)
	checkFirstCount()
	second := first.Add(2 * time.Second)
	awaitHelper(t, "the helper to send its second enroll for the held name and arm the second retry",
		func() { fake.Set(first) }, func() bool {
			if posts() < 2 {
				return false
			}
			armed := fake.Armed()
			return len(armed) > 0 && !armed[0].After(second)
		})
	if loopReturned() {
		t.Fatal("enrollLoop returned while the session was refused SESSION_HELD; nothing would start it again for a live session")
	}

	armed := fake.Armed()
	n := posts()
	if n != 2 {
		t.Fatalf("%d enroll POSTs after the first fire, want two (armed: %v)", n, armed)
	}
	if len(armed) == 0 {
		t.Fatalf("the held retry after the first fire is not armed, want 2s (POSTs: %d, armed: %v)", n, armed)
	}
	if delay := armed[0].Sub(first); delay != 2*time.Second {
		t.Fatalf("the held retry after the first fire is armed %s on, want 2s: a wake that no install made restarted the ladder (POSTs: %d, armed: %v)",
			delay, n, armed)
	}

	snap := sess.snapshot()
	if snap.State != "enrolling" || snap.EnrollmentID != "" {
		t.Fatalf("a refused session must hold no enrollment: %+v", snap)
	}
	if !strings.Contains(snap.LastError, "SESSION_HELD") || !strings.Contains(snap.LastError, heldName) {
		t.Fatalf("the session's last error is %q; want the broker's own refusal, naming the session", snap.LastError)
	}

	graceKey, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if n := posts(); n != 2 {
		t.Fatalf("%d enroll POSTs before grace signed in, want two", n)
	}
	signIns.signIn(&cipherclient.Authority{Key: graceKey, CredentialID: "credential-of-graces-sign-in", Operator: "grace@example.com"})
	awaitHelper(t, "the session to enroll after the person holding its name signed in on this box",
		func() { fake.Advance(2 * time.Second) }, func() bool { return sess.snapshot().EnrollmentID != "" })

	sent, _, _ := f.snapshot()
	if got := sent[0]["operator"]; got != "ada@example.com" {
		t.Errorf("the refused enrolment stated operator %v, want this machine's login's approver", got)
	}
	if got := sent[len(sent)-1]["operator"]; got != "grace@example.com" {
		t.Errorf("the enrolment that was accepted stated operator %v, want the person who signed in: the principal must be chosen afresh at every attempt, never kept from the first", got)
	}

	lines := 0
	for _, rec := range logRecords(t, &out) {
		if rec["held_by_other"] != true {
			continue
		}
		lines++
		if got := rec["enrolling_as"]; got != "the person ada@example.com" {
			t.Errorf("the line says the session enrolled as %v, want the principal of the credential THAT attempt enrolled under, carried on the refusal itself", got)
		}
	}
	if lines != 1 {
		t.Errorf("the helper wrote %d lines about the held name under one principal, want one: %d enrolments were refused", lines, len(sent)-1)
	}
}
