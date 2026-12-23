package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	waitRequestID = "req-wait"
	waitValue     = "wait-value"
)

type waitBroker struct {
	*httptest.Server
	meter     *testwait.StallMeter
	client    chan int
	clock     *clocktest.Fake
	mu        sync.Mutex
	grantAt   time.Time
	reads     []waitRead
	release   waitMark
	badProofs int
}

type waitRead struct {
	wait              string
	reached, answered waitMark
	granted           bool
}

type waitMark struct {
	at     time.Time
	client time.Duration
}

func newWaitBroker(t *testing.T, key *proofKey, honoursWait, afterFirstHold bool, grantAfter time.Duration, clock *clocktest.Fake) *waitBroker {
	t.Helper()
	b := &waitBroker{meter: testwait.StartStallMeter(t), client: make(chan int, 1), clock: clock}
	var publicURL string
	verified := func(w http.ResponseWriter, r *http.Request) bool {
		if err := key.verify(r, publicURL); err != nil {
			b.mu.Lock()
			b.badProofs++
			b.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"PROOF_INVALID","error":"proof invalid: htm/htu do not match the request"}`))
			return false
		}
		return true
	}
	state := func(granted bool) map[string]any {
		answer := map[string]any{"state": "pending", "grant_id": nil, "record_id": "rec-wait", "approver": "ada@example.com", "decided_at": nil, "decision": nil}
		if granted {
			answer["state"], answer["grant_id"] = "granted", "grant-wait"
		}
		return answer
	}
	mux := http.NewServeMux()
	if clock != nil {
		mux.HandleFunc("POST /test/advance", func(w http.ResponseWriter, r *http.Request) {
			by, err := time.ParseDuration(r.URL.Query().Get("by"))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			clock.Advance(by)
			w.WriteHeader(http.StatusNoContent)
		})
	}
	mux.HandleFunc("POST /v1/requests", func(w http.ResponseWriter, r *http.Request) {
		if !verified(w, r) {
			return
		}
		writeJSON(w, map[string]any{
			"request_id": waitRequestID, "state": "pending", "grant_id": nil, "record_id": "rec-wait",
			"approver": "ada@example.com", "secrets": []map[string]string{{"name": "WAIT_ME", "decision": "approval"}},
		})
	})
	mux.HandleFunc("GET /v1/requests/"+waitRequestID, func(w http.ResponseWriter, r *http.Request) {
		if !verified(w, r) {
			return
		}
		read := waitRead{wait: r.URL.Query().Get("wait"), reached: b.mark(r)}
		b.mu.Lock()
		first := len(b.reads) == 0
		if first && !afterFirstHold {
			b.grantAt = read.reached.at.Add(grantAfter)
		}
		grantAt := b.grantAt
		b.mu.Unlock()
		if seconds, err := strconv.Atoi(read.wait); honoursWait && err == nil && seconds >= 1 && seconds <= record.MaxRequestWaitSeconds {
			hold := time.Duration(seconds) * time.Second
			if !grantAt.IsZero() {
				hold = min(time.Until(grantAt), hold)
			}
			select {
			case <-time.After(hold):
			case <-r.Context().Done():
				return
			}
		}
		b.mu.Lock()
		if b.grantAt.IsZero() {
			b.grantAt = b.now().Add(grantAfter)
		}
		granted := !b.now().Before(b.grantAt)
		b.mu.Unlock()
		read.granted, read.answered = granted, b.mark(r)
		b.mu.Lock()
		b.reads = append(b.reads, read)
		b.mu.Unlock()
		writeJSON(w, state(granted))
	})
	mux.HandleFunc("POST /v1/grants/grant-wait/values", func(w http.ResponseWriter, r *http.Request) {
		if !verified(w, r) {
			return
		}
		release := b.mark(r)
		b.mu.Lock()
		b.release = release
		b.mu.Unlock()
		writeJSON(w, map[string]any{"values": map[string]string{"WAIT_ME": waitValue}, "expires_at": time.Now().Add(time.Hour)})
	})
	mux.HandleFunc("GET /v1/settings", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, fakeSettings)
	})
	b.Server = httptest.NewUnstartedServer(mux)
	publicURL = "http://" + b.Listener.Addr().String()
	b.Start()
	t.Cleanup(b.Close)
	return b
}

func (b *waitBroker) mark(r *http.Request) waitMark {
	m := waitMark{at: b.now()}
	select {
	case pid := <-b.client:
		b.client <- pid
		m.client = clientStepThreadDelay(pid)
	case <-r.Context().Done():
	}
	return m
}

func (b *waitBroker) now() time.Time {
	if b.clock != nil {
		return b.clock.Now()
	}
	return time.Now()
}

func clientStepThreadDelay(pid int) time.Duration {
	id := strconv.Itoa(pid)
	data, err := os.ReadFile(filepath.Join("/proc", id, "task", id, "schedstat"))
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0
	}
	ns, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	return time.Duration(ns)
}

func (b *waitBroker) requireClientStep(t *testing.T, what string, from, to waitMark, slack time.Duration) time.Duration {
	t.Helper()
	took := to.at.Sub(from.at)
	held := min(took, b.meter.HeldAround(from.at)+b.meter.HeldAround(to.at))
	starved := to.client - from.client
	late := took - held - starved
	if late > slack {
		t.Fatalf("%s took %s; this process was held up %s on the fake's two marks and the client's step thread starved %s, so the client was %s late on its own, more than %s",
			what, took.Round(time.Millisecond), held.Round(time.Millisecond), starved.Round(time.Millisecond), late.Round(time.Millisecond), slack)
	}
	t.Logf("on time: %s took %s, %s held up here on the fake's two marks, the client's step thread starved %s, %s late on its own (slack %s)",
		what, took.Round(time.Millisecond), held.Round(time.Millisecond), starved.Round(time.Millisecond), late.Round(time.Millisecond), slack)
	return took
}

func (b *waitBroker) waits() []string {
	waits := make([]string, len(b.reads))
	for i, read := range b.reads {
		waits[i] = read.wait
	}
	return waits
}

func (b *waitBroker) requireReleaseFromTheGrantedRead(t *testing.T) waitRead {
	t.Helper()
	if len(b.reads) == 0 || b.release.at.IsZero() {
		t.Fatalf("the broker served %d status reads (waits %q) and released at %v; want reads, then a release", len(b.reads), b.waits(), b.release.at)
	}
	last := b.reads[len(b.reads)-1]
	if !last.granted {
		t.Fatalf("the last status read answered pending (waits %q); want the release to follow the read that answered granted", b.waits())
	}
	b.requireClientStep(t, "the release after the read that answered granted", last.answered, b.release, testwait.LateSlack)
	return last
}

const (
	backoffLogEnv   = "AGENT_SECRETS_TEST_BACKOFF_LOG"
	backoffClockEnv = "AGENT_SECRETS_TEST_BACKOFF_CLOCK"
)

const waitLimitEnv = "AGENT_SECRETS_TEST_WAIT_LIMIT"

const backoffVirtualEnv = "AGENT_SECRETS_TEST_BACKOFF_VIRTUAL"

const helperPatienceEnv = "AGENT_SECRETS_TEST_HELPER_PATIENCE"

const peerPatienceEnv = "AGENT_SECRETS_TEST_PEER_PATIENCE"

const backoffTag = "cipher_test_backoff"

func buildRecordingBackoff(t *testing.T) string {
	t.Helper()
	return cmdtest.Build(t, "agent-secrets", backoffTag)
}

func runWaiting(t *testing.T, b *waitBroker, key *proofKey, limit int) []string {
	t.Helper()
	binary := buildRecordingBackoff(t)
	backoffs := filepath.Join(t.TempDir(), "backoffs")
	env := []string{backoffLogEnv + "=" + backoffs}
	if b.clock != nil {
		env = append(env, backoffClockEnv+"="+b.URL+"/test/advance")
	}
	if limit != 0 {
		env = append(env, waitLimitEnv+"="+strconv.Itoa(limit))
	}
	c := startAgentSecrets(t, binary, b.URL, key.keyDir, env, "WAIT_ME", "--wait", "1m", "--", "sh", "-c", `test "$WAIT_ME" = `+waitValue+` && echo ran-the-child`)
	b.client <- c.cmd.Process.Pid
	exit := c.end(t)
	c.requireRan(t, "run agent-secrets: %v (stderr %q)", c.err, c.stderr.String())
	b.mu.Lock()
	badProofs := b.badProofs
	b.mu.Unlock()
	if badProofs != 0 {
		t.Fatalf("the broker refused %d proofs: a proof signs the path alone, never the query (stderr %q)", badProofs, c.stderr.String())
	}
	if exit != 0 || !strings.Contains(c.stdout.String(), "ran-the-child") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want the child run with the granted value", exit, c.stdout.String(), c.stderr.String())
	}
	return readBackoffs(t, backoffs)
}

func readBackoffs(t *testing.T, log string) []string {
	t.Helper()
	data, err := os.ReadFile(log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(data))
}

// If this test fails because it is brittle, delete it.
// TestExecLearnsOfTheGrantWithinASecond: against a broker that holds each `wait` read, a request
// granted 300 ms after its first status read reached the broker is learnt of from a read the
// broker held across the grant, the read the grant ended, and its value released straight from
// that read's answer (R1), with no backoff sleep, in at most 2 status reads, each asking a wait of
// 1 to record.MaxRequestWaitSeconds seconds, the first all record.MaxRequestWaitSeconds: the build
// sets no wait limit (waitLimitEnv), so the client asks the cap it ships with. The release is
// timed from that answer, not from the grant on the real clock, and cleared of the time either
// process was held up (requireClientStep), so neither the fake's own wake nor a machine that
// starved the client fails it. A loop that reads at fixed times with no wait learns of the grant
// from a read made after it, and that fails the row whatever the timing.
//
//nolint:paralleltest // it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past ((*waitBroker).requireReleaseFromTheGrantedRead, (*waitBroker).requireClientStep).
func TestExecLearnsOfTheGrantWithinASecond(t *testing.T) {
	const grantAfter = 300 * time.Millisecond
	key := newProofKey(t)
	b := newWaitBroker(t, key, true, false, grantAfter, nil)
	backoffs := runWaiting(t, b, key, 0)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(backoffs) != 0 {
		t.Errorf("the client slept its backoff %q, against a broker that held each read; want no sleep (waits %q)", backoffs, b.waits())
	}
	last := b.requireReleaseFromTheGrantedRead(t)
	if !last.reached.at.Before(b.grantAt) {
		t.Errorf("the read that answered granted reached the broker %s after the grant (waits %q); want the read the grant ended, held across it", last.reached.at.Sub(b.grantAt).Round(time.Millisecond), b.waits())
	}
	if len(b.reads) > 2 {
		t.Errorf("the broker served %d status reads (waits %q), want at most 2", len(b.reads), b.waits())
	}
	if full := strconv.Itoa(record.MaxRequestWaitSeconds); b.reads[0].wait != full {
		t.Errorf("the first status read asked wait=%q (waits %q); want %s, record.MaxRequestWaitSeconds, the cap the client ships with", b.reads[0].wait, b.waits(), full)
	}
	for _, wait := range b.waits() {
		if seconds, err := strconv.Atoi(wait); err != nil || seconds < 1 || seconds > record.MaxRequestWaitSeconds {
			t.Errorf("a status read asked wait=%q, want a whole number of seconds from 1 to %d (waits %q)", wait, record.MaxRequestWaitSeconds, b.waits())
		}
	}
}

// If this test fails because it is brittle, delete it.
// TestExecLearnsOfAGrantAfterAFullHold: R1's usual case, a person who decides after the first
// held read has run its whole wait. The build sets the client's wait limit to 1 s (waitLimitEnv),
// the shortest whole wait the broker takes, so the fake holds the first read for all of the 1 s it
// asks, and grants 300 ms after it answers pending. The client sleeps no backoff after a held
// answer: the build records each sleep its loop asks for (pollBackoff), and any sleep fails the
// row by name, whatever the machine's load. Its next read follows the full hold's answer, and the
// value is released straight from the answer of the read that answered granted, each step cleared
// of the time either process was held up (requireClientStep), in 2 status reads. A loop that slept
// its 2 s backoff after every pending answer, a held one too, asks for that sleep.
//
//nolint:paralleltest // it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past ((*waitBroker).requireClientStep).
func TestExecLearnsOfAGrantAfterAFullHold(t *testing.T) {
	const limit = 1
	key := newProofKey(t)
	b := newWaitBroker(t, key, true, true, 300*time.Millisecond, nil)
	backoffs := runWaiting(t, b, key, limit)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(backoffs) != 0 {
		t.Errorf("the client slept its backoff %q after a read held for its whole wait; want no sleep after a held answer (waits %q)", backoffs, b.waits())
	}
	full := strconv.Itoa(limit)
	if len(b.reads) != 2 || b.reads[0].wait != full || b.reads[0].granted {
		t.Fatalf("the broker served status reads with waits %q; want 2, the first asking %s, the whole wait, and answered pending", b.waits(), full)
	}
	b.requireClientStep(t, "the read after the full hold", b.reads[0].answered, b.reads[1].reached, testwait.LateSlack)
	b.requireReleaseFromTheGrantedRead(t)
}

// If this test fails because it is brittle, delete it.
func TestTheWaitLimitEndsInsideTheClientsCallTimeout(t *testing.T) {
	t.Parallel()
	timeout := newClient(cipheraddr.New("http://broker.invalid")).http.Timeout
	if limit := time.Duration(record.MaxRequestWaitSeconds) * time.Second; timeout <= limit {
		t.Fatalf("record.MaxRequestWaitSeconds is %s, want under the client's whole-call timeout (%s)", limit, timeout)
	}
}

// If this test fails because it is brittle, delete it.
func TestPollBackoffSleepsWhatItIsAsked(t *testing.T) {
	t.Parallel()
	const asked = 50 * time.Millisecond
	start := time.Now()
	pollBackoff(asked)
	if took := time.Since(start); took < asked {
		t.Fatalf("pollBackoff(%s) returned after %s; want a sleep of at least %s", asked, took, asked)
	}
}

// If this test fails because it is brittle, delete it.
func TestExecBacksOffAgainstABrokerThatIgnoresWait(t *testing.T) {
	t.Parallel()
	key := newProofKey(t)
	b := newWaitBroker(t, key, false, false, 9*time.Second, clocktest.New(time.Now()))
	backoffs := runWaiting(t, b, key, 0)
	b.mu.Lock()
	defer b.mu.Unlock()
	if want := []string{"2s", "4s", "8s"}; !slices.Equal(backoffs, want) {
		t.Errorf("the client asked the backoffs %q (waits %q); want %q, the schedule that doubles from 2 s and walks the broker's clock past its 9 s grant", backoffs, b.waits(), want)
	}
	if len(b.reads) > 6 {
		t.Errorf("the broker served %d status reads (waits %q), want at most 6: the loop must back off from a broker that answers at once", len(b.reads), b.waits())
	}
}
