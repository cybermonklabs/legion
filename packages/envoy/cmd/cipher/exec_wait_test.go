package main

import (
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

// waitRequestID is the one request waitBroker serves, and waitValue the value its grant releases
// for WAIT_ME.
const (
	waitRequestID = "req-wait"
	waitValue     = "wait-value"
)

// waitBroker is a fake broker with one request, WAIT_ME's waitRequestID, which turns granted
// grantAfter after its start: the moment the first status read reaches it, or, with
// afterFirstHold, the moment the first status read it held for its whole wait answers pending.
// With honoursWait it answers a status read as the broker does a GET /v1/requests/{id}?wait=N:
// held until the request is granted or N seconds pass, whichever is first; without it, it answers
// at once, as a broker from before the parameter does. It checks every proof as the broker does
// (proofKey.verify), so a client that signed its query would be refused. It marks (waitMark) each
// status read's arrival and answer and the release, so a row can time the client, another process,
// from the read that answered granted.
type waitBroker struct {
	*httptest.Server
	meter     *testwait.StallMeter
	client    chan int        // the client's pid, once runWaiting has started it
	clock     *clocktest.Fake // nil keeps the real clock for the held-read latency tests
	mu        sync.Mutex
	grantAt   time.Time  // when the request turns granted; zero until its start
	reads     []waitRead // each status read, in the order they reached the broker
	release   waitMark   // POST /v1/grants/{id}/values, zero until it comes
	badProofs int
}

// waitRead is one status read: the wait it asked ("" for none), its arrival and its answer, and
// whether it answered granted.
type waitRead struct {
	wait              string
	reached, answered waitMark
	granted           bool
}

// waitMark is a moment of the fake's: when it came, and how long the client's main thread, the
// one thread that carries its steps (backoffHook), had waited to run by then
// (clientStepThreadDelay), so a span between two marks can be cleared of both processes'
// hold-ups (requireClientStep).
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
			// afterFirstHold: this read is the first, and its hold has just ended undecided.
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
	// The handlers read publicURL on the server's goroutines, and the request that reaches them
	// comes from another process, which orders nothing in this one. So the URL is written before
	// the server starts: the listener is bound unstarted, its address read, and only then served.
	b.Server = httptest.NewUnstartedServer(mux)
	publicURL = "http://" + b.Listener.Addr().String()
	b.Start()
	t.Cleanup(b.Close)
	return b
}

// mark is the fake's mark of now, for request r. The moment is read first; the client's run delay
// once runWaiting has named the client, which a request of the client's can only precede by the
// time runWaiting takes to name it after starting it.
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

// clientStepThreadDelay is how long the main thread of process pid, the thread whose id is pid,
// has waited on a CPU's run queue, runnable but not running, since it started
// (/proc/<pid>/task/<pid>/schedstat, its second field): the time the machine starved the thread
// that carries the client's steps, which this process's stall meter cannot see. runWaiting's build
// locks the client's main goroutine, which reads each status answer and sends the release, to that
// thread (backoffHook). It is only that thread's: a sum over every thread of the client counts
// threads that waited at once, and other threads' waits for work of their own, as the step's, and
// so clears a step of more than the machine held it up. It is 0 where /proc does not say, as on
// platforms other than Linux, so nothing is cleared.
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

// requireClientStep fails t where the client, another process, took from from to to, two of the
// fake's marks, longer than slack beyond the time either process was held up on the step's own
// path: this process only where its hold-ups fell on the taking of either mark (the stall meter's
// HeldAround), since a hold-up of this process while it only waited delays no step of the
// client, and the client by the run delay of the thread that carries its steps
// (clientStepThreadDelay). Clearing the step of all this process was held up across it would
// clear a client's own delay on a machine that holds this process up while the client runs. It
// answers how long the step took. what names the step for the failure's text. b.mu is held.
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

// waits is each status read's wait parameter, in order. b.mu is held.
func (b *waitBroker) waits() []string {
	waits := make([]string, len(b.reads))
	for i, read := range b.reads {
		waits[i] = read.wait
	}
	return waits
}

// requireReleaseFromTheGrantedRead fails t unless the client released the value straight from the
// answer of its last status read, the one that answered granted: the release, timed from that
// answer, was not late on its own (requireClientStep) by more than testwait.LateSlack. Timing from the
// read's answer rather than from the grant leaves out what the fake itself took to answer, this
// process's own wake. It answers that read. b.mu is held.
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

// backoffLogEnv names the file where the test build (buildRecordingBackoff) records each backoff
// it requests. backoffClockEnv names a URL that build POSTs each backoff to in place of sleeping
// it: the virtual-clock row's broker moves its fake clock there, and tracedMachineLogin's server
// adds the sleep to its trace. It is absent from the real latency rows.
const (
	backoffLogEnv   = "AGENT_SECRETS_TEST_BACKOFF_LOG"
	backoffClockEnv = "AGENT_SECRETS_TEST_BACKOFF_CLOCK"
)

// waitLimitEnv names the longest wait, in whole seconds, the build runWaiting makes asks the
// broker to hold a status read for (pollWaitLimit), where it is set: a whole number from 1 to
// record.MaxRequestWaitSeconds, the wire's range. The build refuses any other value before it asks
// anything (backoffHook).
const waitLimitEnv = "AGENT_SECRETS_TEST_WAIT_LIMIT"

// backoffVirtualEnv, set to 1 beside backoffLogEnv, puts the test build's exec-form wait on a
// clock of the build's own (pollNow): it starts at the process's start and moves only by each
// backoff the loop asks for, which the build records and then does not sleep. So a row reads the
// whole schedule of a wait, each backoff and its cut at the deadline, in no time. The build refuses
// any other value, and the variable without backoffLogEnv, before it asks anything (backoffHook).
const backoffVirtualEnv = "AGENT_SECRETS_TEST_BACKOFF_VIRTUAL"

// helperPatienceEnv sets how long the test build's register retries a helper it cannot reach
// (helperConnectPatience), where it is set: a Go duration of at least 0. The build refuses any
// other value before it asks anything (backoffHook).
const helperPatienceEnv = "AGENT_SECRETS_TEST_HELPER_PATIENCE"

// backoffHook is the file the hooked build of agent-secrets (buildRecordingBackoff) adds to the
// package. It locks the main goroutine to the process's main thread (runtime.LockOSThread in an
// init function runs main on that thread), so the exec form's loop, which reads each status answer
// and sends the release, runs on that one thread, whose run delay the fake reads
// (clientStepThreadDelay). Where waitLimitEnv is set, it sets pollWaitLimit to it, or, for a value
// that is not a whole number of seconds from 1 to record.MaxRequestWaitSeconds, names the variable
// on stderr and exits 2 before the program asks anything. It reads backoffVirtualEnv and
// helperPatienceEnv the same way before it looks at backoffLogEnv, and sets helperConnectPatience
// to the latter, so a row that records no backoff still takes the patience. And where
// backoffLogEnv is set, it makes pollBackoff record each requested sleep, the exec form's and
// machine login's. A row on a fake clock replaces that sleep with a POST to backoffClockEnv's URL
// (the virtual-clock row's broker moves its clock there, and tracedMachineLogin's server adds the
// sleep to its trace), and a row that sets backoffVirtualEnv with a move of the build's own clock
// (pollNow); without either, the build sleeps each backoff on the real clock. No build of
// agent-secrets but this test's has the hook.
const backoffHook = `package main

import (
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

func init() {
	runtime.LockOSThread()
	if limit, set := os.LookupEnv("` + waitLimitEnv + `"); set {
		seconds, err := strconv.Atoi(limit)
		if err != nil || seconds < 1 || seconds > record.MaxRequestWaitSeconds {
			fmt.Fprintf(os.Stderr, "` + waitLimitEnv + `=%q: want a whole number of seconds from 1 to %d\n", limit, record.MaxRequestWaitSeconds)
			os.Exit(2)
		}
		pollWaitLimit = seconds
	}
	virtual := false
	if value, set := os.LookupEnv("` + backoffVirtualEnv + `"); set {
		if value != "1" {
			fmt.Fprintf(os.Stderr, "` + backoffVirtualEnv + `=%q: want 1\n", value)
			os.Exit(2)
		}
		if os.Getenv("` + backoffLogEnv + `") == "" {
			fmt.Fprintln(os.Stderr, "` + backoffLogEnv + ` is not set, and ` + backoffVirtualEnv + ` needs it")
			os.Exit(2)
		}
		virtual = true
	}
	if value, set := os.LookupEnv("` + helperPatienceEnv + `"); set {
		patience, err := time.ParseDuration(value)
		if err != nil || patience < 0 {
			fmt.Fprintf(os.Stderr, "` + helperPatienceEnv + `=%q: want a Go duration of at least 0\n", value)
			os.Exit(2)
		}
		helperConnectPatience = patience
	}
	path := os.Getenv("` + backoffLogEnv + `")
	if path == "" {
		return
	}
	var moment struct {
		sync.Mutex
		at time.Time
	}
	if virtual {
		moment.at = time.Now()
		pollNow = func() time.Time {
			moment.Lock()
			defer moment.Unlock()
			return moment.at
		}
	}
	sleep := pollBackoff
	clockURL := os.Getenv("` + backoffClockEnv + `")
	pollBackoff = func(d time.Duration) {
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			fmt.Fprintln(f, d)
			_ = f.Close()
		}
		if virtual {
			moment.Lock()
			moment.at = moment.at.Add(d)
			moment.Unlock()
			return
		}
		if clockURL != "" {
			response, err := http.Post(clockURL+"?by="+d.String(), "", nil)
			if err != nil {
				fmt.Fprintln(os.Stderr, "advancing the test clock:", err)
				os.Exit(1)
			}
			_ = response.Body.Close()
			if response.StatusCode != http.StatusNoContent {
				fmt.Fprintln(os.Stderr, "advancing the test clock:", response.Status)
				os.Exit(1)
			}
			return
		}
		sleep(d)
	}
}
`

// backoffOverlay is the go build overlay that adds backoffHook to agent-secrets' package, and the
// directory it and the hook are written into: once writes them one time for the test process
// (writeBackoffOverlay), and err is why that failed. Every test hands cmdtest that one path in the
// same flags. cmdtest's build key holds the flags and, with Command.Env nil, the process's
// environment at the call, so it is the same for each hooked test while none has changed that
// environment (a test that calls t.Setenv before it builds the hooked binary gets a second link),
// and the process builds the hooked binary once. TestMain removes dir once the tests have ended
// (removeBackoffOverlay).
var backoffOverlay struct {
	once      sync.Once
	dir, path string
	err       error
}

// buildRecordingBackoff builds agent-secrets with backoffHook added to its package, through go
// build's -overlay flag naming backoffOverlay's one path for the process (cmdtest.Command's Flags).
// It sets no variable of the process, so a parallel test takes it too.
func buildRecordingBackoff(t *testing.T) string {
	t.Helper()
	backoffOverlay.once.Do(func() { backoffOverlay.dir, backoffOverlay.path, backoffOverlay.err = writeBackoffOverlay() })
	if backoffOverlay.err != nil {
		t.Fatal(backoffOverlay.err)
	}
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "agent-secrets", Flags: []string{"-overlay", backoffOverlay.path}})
}

// writeBackoffOverlay writes backoffHook, and an overlay that adds it to agent-secrets' package in
// the directory cmdtest builds it in, the checkout's (testcheckout.Find: the working directory
// under go test, and the checkout's own under Bazel, whose runfiles directory go build never
// reads), joined with the overlay ENVOY_TEST_GO_OVERLAY names when it is set, into a directory it
// makes: cmdtest passes that variable's -overlay before the command's flags, and go build takes
// the last -overlay it is given, so a probe's overlay still reaches the hooked build through this
// one. It answers that directory, made even where a later step failed, the overlay's path, and
// why it failed.
func writeBackoffOverlay() (dir, path string, err error) {
	pkg, err := testcheckout.Find()
	if err != nil {
		return "", "", err
	}
	dir, err = os.MkdirTemp("", "agent-secrets-backoff-hook")
	if err != nil {
		return "", "", err
	}
	hook := filepath.Join(dir, "backoff_hook.go")
	if err := os.WriteFile(hook, []byte(backoffHook), 0o600); err != nil {
		return dir, "", err
	}
	overlay := struct {
		Replace map[string]string
	}{Replace: map[string]string{}}
	if prior := os.Getenv("ENVOY_TEST_GO_OVERLAY"); prior != "" {
		data, err := os.ReadFile(prior)
		if err == nil {
			err = json.Unmarshal(data, &overlay)
		}
		if err != nil {
			return dir, "", fmt.Errorf("reading ENVOY_TEST_GO_OVERLAY %s: %w", prior, err)
		}
	}
	overlay.Replace[filepath.Join(pkg, "zz_test_backoff_hook.go")] = hook
	data, err := json.Marshal(overlay)
	if err != nil {
		return dir, "", err
	}
	path = filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return dir, "", err
	}
	return dir, path, nil
}

// removeBackoffOverlay removes the directory writeBackoffOverlay made, where a test of this process
// made it. TestMain calls it once the tests have ended.
func removeBackoffOverlay() error {
	if backoffOverlay.dir == "" {
		return nil
	}
	return os.RemoveAll(backoffOverlay.dir)
}

// runWaiting runs `agent-secrets WAIT_ME --wait 1m -- sh -c …` against b, built to record its
// backoff sleeps (buildRecordingBackoff), with its wait limit set to limit seconds (waitLimitEnv)
// where limit is not 0, names it to b, and fails t unless the child ran with the granted value. It
// runs the child as a call (startCall) and takes its exit with end, the shared wait
// (testwait.Receive), so a child that never exits fails t before the binary's deadline, naming that
// wait; startCall's cleanup kills the child and takes that exit again, so no child outlives the
// test. It answers the backoff sleeps the run asked for, in order.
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

// readBackoffs is each backoff the hooked build recorded in the file log (backoffLogEnv), in
// order: none where the build recorded none, and so never made the file.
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
func TestExecLearnsOfTheGrantWithinASecond(t *testing.T) {
	// Not parallel: it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past ((*waitBroker).requireReleaseFromTheGrantedRead, (*waitBroker).requireClientStep).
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

// TestExecLearnsOfAGrantAfterAFullHold: R1's usual case, a person who decides after the first
// held read has run its whole wait. The build sets the client's wait limit to 1 s (waitLimitEnv),
// the shortest whole wait the broker takes, so the fake holds the first read for all of the 1 s it
// asks, and grants 300 ms after it answers pending. The client sleeps no backoff after a held
// answer: the build records each sleep its loop asks for (pollBackoff), and any sleep fails the
// row by name, whatever the machine's load. Its next read follows the full hold's answer, and the
// value is released straight from the answer of the read that answered granted, each step cleared
// of the time either process was held up (requireClientStep), in 2 status reads. A loop that slept
// its 2 s backoff after every pending answer, a held one too, asks for that sleep.
func TestExecLearnsOfAGrantAfterAFullHold(t *testing.T) {
	// Not parallel: it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past ((*waitBroker).requireClientStep).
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

// TestTheWaitLimitEndsInsideTheClientsCallTimeout: a held read of the longest wait the broker
// takes ends before the whole-call timeout of the client every call goes out on (newClient's
// http.Client) cuts it. A timeout that fell to the limit or under it would cut every undecided
// held read, which the exec form reads as a failed read and answers with its backoff, so R1's
// second would become up to ten.
func TestTheWaitLimitEndsInsideTheClientsCallTimeout(t *testing.T) {
	t.Parallel()
	timeout := newClient(cipheraddr.New("http://broker.invalid")).http.Timeout
	if limit := time.Duration(record.MaxRequestWaitSeconds) * time.Second; timeout <= limit {
		t.Fatalf("record.MaxRequestWaitSeconds is %s, want under the client's whole-call timeout (%s)", limit, timeout)
	}
}

// TestPollBackoffSleepsWhatItIsAsked: the exec form's real backoff sleeps at least what it was asked; the fake-clock row below does not run time.Sleep.
func TestPollBackoffSleepsWhatItIsAsked(t *testing.T) {
	t.Parallel()
	const asked = 50 * time.Millisecond
	start := time.Now()
	pollBackoff(asked)
	if took := time.Since(start); took < asked {
		t.Fatalf("pollBackoff(%s) returned after %s; want a sleep of at least %s", asked, took, asked)
	}
}

// TestExecBacksOffAgainstABrokerThatIgnoresWait: a broker from before the parameter answers each
// read at once, pending until 9 s after the first status read on its injected clock. Each backoff
// the real CLI requests advances that clock by its requested duration. The broker cannot grant
// until those backoffs pass the 9 s boundary. A loop asking no backoff never moves that clock,
// so the broker never grants and runWaiting fails its exit check when --wait runs out. The loop
// asks exactly the backoffs 2 s, 4 s and 8 s, the schedule that doubles from 2 s and walks that
// clock past the grant. The held-read latency rows above retain their real broker holds and
// release-time bounds.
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
