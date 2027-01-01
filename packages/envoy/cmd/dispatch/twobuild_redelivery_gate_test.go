//go:build twobuild

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const sweepingBuildVariable = "DISPATCH_SWEEPING_BUILD"

const sweepingStartLine = "dispatch: redelivering the GitHub App webhook's failed deliveries"

func sweepingDispatch(t *testing.T) string {
	t.Helper()
	binary := os.Getenv(sweepingBuildVariable)
	if binary == "" {
		binary = openPreviousBuild(t).path("envoy-dispatch")
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatalf("read the earlier image %s: %v", binary, err)
	}
	if !bytes.Contains(data, []byte(sweepingStartLine)) {
		t.Skipf("the earlier image %s runs no webhook redelivery sweep of its own: no %q in it", binary, sweepingStartLine)
	}
	return binary
}

type gitHubRequest struct {
	sender       string
	start, end   time.Time
	method, path string
	status       int
	held         bool
}

func (r gitHubRequest) sweep() bool { return strings.HasPrefix(r.path, "/app/hook/deliveries") }

func (r gitHubRequest) String() string {
	return fmt.Sprintf("%s %s %s %s -> %d, ended %s", r.start.UTC().Format(time.RFC3339Nano), r.sender, r.method, r.path,
		r.status, r.end.UTC().Format(time.RFC3339Nano))
}

type armed struct {
	sender     string
	stall      bool
	retryAfter int
	release    chan struct{}
	arrived    chan struct{}
	answered   chan struct{}
	at         time.Time
	reset      time.Time
}

type standIn struct {
	t         *testing.T
	mu        sync.Mutex
	requests  []gitHubRequest
	changed   chan struct{}
	next      *armed
	stallFrom time.Time
	servers   map[string]*httptest.Server
}

func newStandIn(t *testing.T) *standIn {
	s := &standIn{t: t, changed: make(chan struct{}), servers: map[string]*httptest.Server{}}
	for _, sender := range []string{"earlier", "listener", "current"} {
		server := httptest.NewServer(s.handler(sender))
		t.Cleanup(server.Close)
		s.servers[sender] = server
	}
	t.Cleanup(func() {
		t.Logf("every request GitHub's stand-in got:\n%s", s.log())
	})
	return s
}

func (s *standIn) url(sender string) string { return s.servers[sender].URL }

func (s *standIn) handler(sender string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		request := gitHubRequest{sender: sender, start: time.Now(), method: r.Method, path: r.URL.Path}
		next := s.next
		if request.sweep() {
			request.held = sender == "listener" && !s.stallFrom.IsZero() && !request.start.Before(s.stallFrom)
			if next != nil && (next.sender == "" || next.sender == sender) {
				s.next = nil
				close(next.arrived)
			} else {
				next = nil
			}
		}
		index := len(s.requests)
		s.requests = append(s.requests, request)
		s.notify()
		s.mu.Unlock()
		defer func() {
			request.end = time.Now()
			s.mu.Lock()
			s.requests[index] = request
			s.notify()
			s.mu.Unlock()
		}()
		if !request.sweep() {
			request.status = http.StatusNotFound
			w.WriteHeader(request.status)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		if request.held {
			<-r.Context().Done()
			return
		}
		if next != nil && next.stall {
			select {
			case <-next.release:
			case <-r.Context().Done():
				return
			}
		}
		if next != nil && next.retryAfter > 0 {
			request.status = http.StatusTooManyRequests
			next.at = time.Now()
			next.reset = next.at.Add(time.Duration(next.retryAfter) * time.Second)
			w.Header().Set("Retry-After", strconv.Itoa(next.retryAfter))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(request.status)
			_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit."}`))
			close(next.answered)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			request.status = http.StatusAccepted
			w.WriteHeader(request.status)
			return
		}
		request.status = http.StatusOK
		_, _ = w.Write([]byte(`[]`))
	})
}

func (s *standIn) notify() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *standIn) arm(sender string, stall bool, retryAfter int) *armed {
	a := &armed{sender: sender, stall: stall, retryAfter: retryAfter,
		release: make(chan struct{}), arrived: make(chan struct{}), answered: make(chan struct{})}
	s.mu.Lock()
	s.next = a
	s.mu.Unlock()
	return a
}

func (s *standIn) holdListenerFrom(from time.Time) {
	s.mu.Lock()
	s.stallFrom = from
	s.mu.Unlock()
}

func (s *standIn) sweeps(sender string) []gitHubRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []gitHubRequest
	for _, r := range s.requests {
		if r.sweep() && (sender == "" || r.sender == sender) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b gitHubRequest) int { return a.start.Compare(b.start) })
	return out
}

func (s *standIn) log() string {
	s.mu.Lock()
	all := slices.Clone(s.requests)
	s.mu.Unlock()
	slices.SortFunc(all, func(a, b gitHubRequest) int { return a.start.Compare(b.start) })
	var text strings.Builder
	for _, r := range all {
		text.WriteString(r.String())
		text.WriteString("\n")
	}
	return text.String()
}

func (s *standIn) within(sender string, from, to time.Time) []gitHubRequest {
	var out []gitHubRequest
	for _, r := range s.sweeps(sender) {
		if r.start.After(from) && r.start.Before(to) {
			out = append(out, r)
		}
	}
	return out
}

func (s *standIn) waitForSweeps(t *testing.T, sender string, from, until time.Time, n int) []gitHubRequest {
	t.Helper()
	deadline := until
	if end, bounded := testwait.GiveUpAt(t); bounded && end.Before(deadline) {
		deadline = end
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	expired := false
	for {
		s.mu.Lock()
		var found []gitHubRequest
		for _, r := range s.requests {
			if r.sweep() && (sender == "" || r.sender == sender) && !r.start.Before(from) && r.start.Before(until) {
				found = append(found, r)
			}
		}
		changed := s.changed
		s.mu.Unlock()
		if len(found) >= n || expired && !deadline.Before(until) {
			return found
		}
		if expired {
			t.Fatalf("the test deadline arrived before the sweep observation through %s", stamp(until))
		}
		select {
		case <-changed:
		case <-timer.C:
			expired = true
		}
	}
}

func (s *standIn) firstFrom(sender string, at time.Time) (gitHubRequest, bool) {
	for _, r := range s.sweeps(sender) {
		if !r.start.Before(at) {
			return r, true
		}
	}
	return gitHubRequest{}, false
}

type twoImages struct {
	t        *testing.T
	earlier  string
	listener string
	current  string
	database *store.Store
	dbURL    string
	natsURL  string
	github   *standIn
	clientID string
	keyB64   string
	state    *stateLog
}

func newTwoImages(t *testing.T) *twoImages {
	t.Helper()
	earlier := sweepingDispatch(t)
	current := cmdtest.Build(t, "envoy-dispatch", serverTag)
	database := storetest.OpenFrom(t, "two images after "+earlier, func(url string) error {
		_, nats := multiprocessNATS(t)
		for _, binary := range []string{earlier, current} {
			p := startDispatchProcessWith(t, url, dispatchOptions{Binary: binary, NATSURL: nats, SkipProvision: true, SigningKey: multiprocessSigningKey})
			p.waitHealthy(t)
			stop(t, p)
		}
		return nil
	})
	_, natsURL := multiprocessNATS(t)
	bustest.ProvisionURL(t, natsURL, 1)
	key, pemText := githubtest.Key(t)
	_ = key
	w := &twoImages{
		t: t, earlier: earlier, database: database, dbURL: database.Pool.Config().ConnString(), natsURL: natsURL,
		github: newStandIn(t), clientID: "Iv1.two-images", keyB64: base64.StdEncoding.EncodeToString([]byte(pemText)),
		listener: cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener",
			Flags: []string{"-ldflags", "-X main.webhookRedeliveryIntervalBuild=1s -X main.webhookRedeliveryHoldBackoffBuild=10s"}}),
		current: current,
	}
	w.state = startStateLog(t, w)
	return w
}

func (w *twoImages) startEarlier(t *testing.T) *dispatchProcess {
	t.Helper()
	env := githubAppEnv(t, w.github.url("earlier"))
	env["DISPATCH_TEST_REDELIVERY_INTERVAL"] = "1s"
	p := startDispatchProcessWith(t, w.dbURL, dispatchOptions{Binary: w.earlier, NATSURL: w.natsURL, SkipProvision: true,
		SigningKey: multiprocessSigningKey, Env: env})
	p.waitHealthy(t)
	t.Cleanup(func() { t.Logf("the earlier image's output:\n%s", p.Output.String()) })
	return p
}

// startCurrent starts this release's Dispatch with the App's key, which it needs to keep the gate
// (TestADispatchWithNoAppKeyKeepsNoRedeliveryGate); its other App calls go to the stand-in's
// "current" server, which answers them 404 and whose requests no sweep count reads.
func (w *twoImages) startCurrent(t *testing.T, name string) *dispatchProcess {
	t.Helper()
	p := startDispatchProcessWith(t, w.dbURL, dispatchOptions{NATSURL: w.natsURL, SkipProvision: true, SigningKey: multiprocessSigningKey,
		Env: githubAppEnv(t, w.github.url("current"))})
	p.waitHealthy(t)
	t.Cleanup(func() { t.Logf("%s's output:\n%s", name, p.Output.String()) })
	return p
}

func (w *twoImages) startListener(t *testing.T) *cmdtest.Process {
	t.Helper()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(w.listener)
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=two-images",
		"NATS_URLS=" + w.natsURL,
		"ENVOY_API_TOKEN=" + twoImagesListenerBearer,
		"ENVOY_WEBHOOK_REDELIVERY=on",
		"ENVOY_WEBHOOK_REDELIVERY_APP_CLIENT_ID=" + w.clientID,
		"ENVOY_WEBHOOK_REDELIVERY_APP_KEY=" + w.keyB64,
		"ENVOY_WEBHOOK_REDELIVERY_GITHUB_API_BASE=" + w.github.url("listener"),
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	p := cmdtest.Start(t, "the listener", cmd)
	t.Cleanup(func() { t.Logf("the listener's output:\n%s", p.Output.String()) })
	p.WaitForOutput(t, `"msg":"envoy-listener listening"`)
	return p
}

func (w *twoImages) handoff(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, w.current, "redelivery-handoff")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"HOME=" + cmd.Dir, "DATABASE_URL=" + w.dbURL, "NATS_URLS=" + w.natsURL}
	out, err := cmd.CombinedOutput()
	t.Logf("envoy-dispatch redelivery-handoff at %s:\n%s", time.Now().UTC().Format(time.RFC3339Nano), out)
	if err != nil {
		t.Fatalf("envoy-dispatch redelivery-handoff: %v", err)
	}
	return string(out)
}

func (w *twoImages) waitSweeps(t *testing.T, sender string, n int, since time.Time) {
	t.Helper()
	if found := w.github.waitForSweeps(t, sender, since, time.Now().Add(time.Minute), n); len(found) < n {
		t.Fatalf("%s sent %d sweep requests since %s, want at least %d", sender, len(found), stamp(since), n)
	}
}

func waitFor(t *testing.T, ch <-chan struct{}, bound time.Duration, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(bound):
		t.Fatalf("%s did not come within %s", what, bound)
	}
}

func (w *twoImages) requireQuiet(t *testing.T, from, to time.Time, why string) {
	t.Helper()
	if inside := w.github.waitForSweeps(t, "", from, to, 1); len(inside) > 0 {
		t.Errorf("%s: %d sweep requests between %s and %s, want none:\n%v", why, len(inside),
			from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano), inside)
	}
}

func (w *twoImages) requireResumed(t *testing.T, sender string, reset time.Time, bound time.Duration) gitHubRequest {
	t.Helper()
	found := w.github.waitForSweeps(t, sender, reset, reset.Add(bound).Add(time.Nanosecond), 1)
	if len(found) == 0 {
		first, _ := w.github.firstFrom(sender, reset)
		t.Fatalf("%s did not resume within %s of the reset %s: first request after it %v", sender, bound, reset.UTC().Format(time.RFC3339Nano), first)
	}
	first := found[0]
	t.Logf("%s resumed at %s, %s after the reset %s", sender, first.start.UTC().Format(time.RFC3339Nano), first.start.Sub(reset), reset.UTC().Format(time.RFC3339Nano))
	return first
}

func (w *twoImages) startEarlierThenCurrent(t *testing.T) (*dispatchProcess, *dispatchProcess, time.Time) {
	t.Helper()
	earlier := w.startEarlier(t)
	w.waitSweeps(t, "earlier", 3, time.Time{})
	current := w.startCurrent(t, "this release's Dispatch")
	w.startListener(t)
	w.waitSweeps(t, "listener", 3, time.Time{})
	first, _ := w.github.firstFrom("listener", time.Time{})
	return earlier, current, first.start
}

const (
	twoImagesGateBusy            = "dispatch: webhook redelivery gate: the earlier sweep's lease is held by another session; trying again"
	twoImagesEarlierSkippedPass  = `msg="dispatch duty: leased pass skipped" lease=webhook-redelivery`
	twoImagesGateKey             = "gate"
	twoImagesLease               = "webhook-redelivery"
	twoImagesLeaseNamespace      = 0x4C4F4F50
	twoImagesFence               = `select lease, period_ns, boundary from duty_passes where lease = $1 or starts_with(lease, $1 || '/') order by lease`
	twoImagesLeaseHolder         = `select coalesce(string_agg(a.application_name || '#' || l.pid::text, ','), '') from pg_locks l left join pg_stat_activity a on a.pid = l.pid where l.locktype = 'advisory' and l.granted and l.objsubid = 2 and l.database = (select oid from pg_database where datname = current_database()) and l.classid = $1::oid and l.objid = hashtext($2)::oid`
	twoImagesHandoffHandedBack   = "redelivery-handoff: handed back: gate_closed=true"
	twoImagesEarlierFencedPasses = twoImagesEarlierSkippedPass + " due="
	twoImagesListenerBearer      = "two-images-bearer"
)

func readGate(kv bus.KeyValue) redeliver.GateState {
	var gate redeliver.GateState
	if entry, err := kv.Get(twoImagesGateKey); err == nil {
		_ = json.Unmarshal(entry.Value(), &gate)
	}
	return gate
}

func (w *twoImages) gate(t *testing.T) redeliver.GateState {
	t.Helper()
	kv := w.state.bucket(t)
	if kv == nil {
		return redeliver.GateState{}
	}
	return readGate(*kv)
}

func (w *twoImages) waitForRenewedGate(t *testing.T, current *dispatchProcess) {
	t.Helper()
	before := w.gate(t)
	pid := "/" + strconv.Itoa(current.Cmd.Process.Pid) + "/"
	testwait.Eventually(t, "the current Dispatch to renew the gate in NATS", func() bool {
		gate := w.gate(t)
		return gate.Epoch != 0 && strings.Contains(gate.Holder, pid) && gate.Until.After(before.Until) &&
			gate.Until.After(time.Now().Add(gateOpenFor-gateRenewEvery))
	})
}

func waitForEarlierSkip(t *testing.T, earlier *dispatchProcess) {
	t.Helper()
	mark := len(earlier.Output.String())
	exited := false
	output := testwait.UntilChanged(t, "the earlier Dispatch to skip a sweep while the current Dispatch owns the lease", func() (string, bool, <-chan struct{}) {
		log, changed := earlier.Output.Snapshot()
		select {
		case <-earlier.Exited:
			exited = true
			return log, true, nil
		default:
			return log, strings.Contains(log[mark:], twoImagesEarlierSkippedPass), changed
		}
	})
	if exited {
		t.Fatalf("the earlier Dispatch exited while waiting for it to skip a sweep:\n%s", output)
	}
}

func (w *twoImages) killDispatch(t *testing.T, p *dispatchProcess) (time.Time, redeliver.GateState) {
	t.Helper()
	killed := time.Now()
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the process: %v", err)
	}
	p.WaitExit(t, "SIGKILL")
	gate := w.gate(t)
	if gate.Until.IsZero() || !strings.Contains(gate.Holder, "/"+strconv.Itoa(p.Cmd.Process.Pid)+"/") {
		t.Fatalf("the killed Dispatch left no open gate of its own: %+v", gate)
	}
	return killed, gate
}

type stateLog struct {
	w    *twoImages
	conn interface{ Close() }
	mu   sync.Mutex
	kv   *bus.KeyValue
}

func startStateLog(t *testing.T, w *twoImages) *stateLog {
	t.Helper()
	nc := testnats.Connect(t, w.natsURL)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	s := &stateLog{w: w}
	limits := ratelimit.New(w.database.Pool)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done
	})
	go func() {
		defer close(done)
		last := ""
		for ctx.Err() == nil {
			s.mu.Lock()
			if s.kv == nil {
				if kv, err := bus.OpenKeyValue(ctx, nc, js, bus.WebhookRedeliveryBucket); err == nil {
					s.kv = &kv
				}
			}
			kv := s.kv
			s.mu.Unlock()
			var parts []string
			if kv != nil {
				gate := readGate(*kv)
				hold, _, _ := redeliver.CarryHold(ctx, *kv, "", redeliver.Hold{})
				parts = append(parts, fmt.Sprintf("gate=%s/%d", stamp(gate.Until), gate.Epoch), fmt.Sprintf("listener_hold=%s", stamp(hold.Until)))
			} else {
				parts = append(parts, "bucket=missing")
			}
			for _, scope := range []string{ratelimit.RedeliveryScope(""), githubapp.AppScope} {
				if limit, found, err := limits.Get(ctx, scope); err == nil && found {
					parts = append(parts, fmt.Sprintf("ledger_%s=%s", scope, stamp(limit.Until)))
				}
			}
			rows, err := w.database.Pool.Query(ctx, twoImagesFence, twoImagesLease)
			if err == nil {
				for rows.Next() {
					var lease string
					var period int64
					var boundary time.Time
					if rows.Scan(&lease, &period, &boundary) == nil {
						parts = append(parts, fmt.Sprintf("fence[%s]=%s", lease, stamp(boundary)))
					}
				}
				rows.Close()
			}
			var holder string
			if w.database.Pool.QueryRow(ctx, twoImagesLeaseHolder, int32(twoImagesLeaseNamespace), twoImagesLease).Scan(&holder) == nil {
				parts = append(parts, "lease_holder="+holder)
			}
			if line := strings.Join(parts, " "); line != last {
				last = line
				t.Logf("state at %s: %s", time.Now().UTC().Format(time.RFC3339Nano), line)
			}
			select {
			case <-ctx.Done():
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	return s
}

func (s *stateLog) bucket(t *testing.T) *bus.KeyValue {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kv
}

func stamp(at time.Time) string {
	if at.IsZero() {
		return "zero"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// The rollback, at a SIGTERM: the earlier image swept before the release and sends nothing beside
// this release's Dispatch and listener, the listener meets GitHub's 429 with a reset 34 s on, and this
// release's Dispatch is stopped right after it. Its hand-back closes the gate, carries the
// listener's hold and lowers the fence: no sweep sends anything before the reset, the listener
// sends nothing once the gate closed, and the earlier image resumes after the reset. The hand-back
// ends within the gate's drain, at most about 28 s after the 429, so the 34 s reset falls after it. The
// listener is built with a 10 s hold backoff (webhookRedeliveryHoldBackoffBuild), so its hold
// ends at GitHub's reset rather than at the one-minute production floor.
func TestTwoImagesRollbackAtASIGTERMTheEarlierImageWaitsOutTheListenersLimit(t *testing.T) {
	t.Parallel()
	w := newTwoImages(t)
	dispatchSlots.reserve(t, 2)
	earlier, current, listening := w.startEarlierThenCurrent(t)
	waitForEarlierSkip(t, earlier)
	if swept := w.github.within("earlier", listening, time.Now()); len(swept) > 0 {
		t.Errorf("the earlier image swept beside this release's Dispatch:\n%v", swept)
	}
	limit := w.github.arm("listener", false, 34)
	waitFor(t, limit.answered, time.Minute, "the listener's 429")
	stopped := current.Terminate(t)
	current.WaitForOutput(t, "dispatch: webhook redelivery gate: handed the earlier sweep back its lease")
	if handedBack := time.Now(); !handedBack.Before(limit.reset) {
		t.Fatalf("this release's Dispatch handed the lease back at %s, not before the 429's reset %s: this run cannot show the earlier image waits out the listener's limit", stamp(handedBack), stamp(limit.reset))
	}
	w.requireQuiet(t, limit.at, limit.reset, "the listener's 429")
	w.requireResumed(t, "earlier", limit.reset, 10*time.Second)
	if after := w.github.within("listener", stopped.Add(time.Second), time.Now()); len(after) > 0 {
		t.Errorf("the listener swept after this release's Dispatch was stopped at %s:\n%v", stamp(stopped), after)
	}
	current.WaitExit(t, "SIGTERM")
}

// With no Dispatch of this release for longer than about 20 s, the listener stops: the gate a
// killed Dispatch left lets it send only while it stays open 25 s more, and its last request
// starts before that. A new Dispatch takes the lease and opens the gate, and the listener resumes.
func TestTwoImagesWithNoDispatchTheListenerStopsAndResumesWhenOneTakesTheLease(t *testing.T) {
	t.Parallel()
	w := newTwoImages(t)
	dispatchSlots.reserve(t, 2)
	current := w.startCurrent(t, "the first Dispatch")
	w.startListener(t)
	w.waitSweeps(t, "listener", 3, time.Time{})
	w.waitForRenewedGate(t, current)
	killed, gate := w.killDispatch(t, current)
	bound := gate.Until.Add(-(githubapp.RequestTimeout + 5*time.Second))
	if swept := w.github.waitForSweeps(t, "listener", bound, gate.Until.Add(5*time.Second), 1); len(swept) > 0 {
		t.Errorf("the listener swept with no Dispatch at or after the gate's bound %s:\n%v", stamp(bound), swept)
	}
	before := w.github.within("listener", killed, gate.Until.Add(5*time.Second))
	if len(before) == 0 {
		t.Fatalf("the listener sent nothing after the kill at %s, want it to sweep until the gate's bound %s", stamp(killed), stamp(bound))
	}
	last := before[len(before)-1]
	if !last.start.Before(bound) {
		t.Errorf("the listener's last request started %s, at or after the gate's bound %s (the gate ends %s)", stamp(last.start), stamp(bound), stamp(gate.Until))
	}
	t.Logf("the Dispatch was killed at %s, the gate ended %s, the listener's last request started %s, %s after the kill",
		stamp(killed), stamp(gate.Until), stamp(last.start), last.start.Sub(killed))
	started := time.Now()
	w.startCurrent(t, "the second Dispatch")
	resumed := w.requireResumed(t, "listener", started, 60*time.Second)
	t.Logf("no Dispatch from %s; the second Dispatch started %s; the listener resumed %s after it, %s after its last request",
		stamp(killed), stamp(started), resumed.start.Sub(started), resumed.start.Sub(last.start))
}

type gateWrite struct {
	at   time.Time
	gate redeliver.GateState
}

type gateWrites struct {
	mu      sync.Mutex
	writes  []gateWrite
	changed chan struct{}
}

func (w *twoImages) watchGateWrites(t *testing.T) *gateWrites {
	t.Helper()
	kv := testwait.Until(t, "the state log to open the listener's bucket", func() (*bus.KeyValue, bool) {
		kv := w.state.bucket(t)
		return kv, kv != nil
	})
	watcher, err := kv.Legacy().Watch(twoImagesGateKey)
	if err != nil {
		t.Fatalf("watch the redelivery gate: %v", err)
	}
	g := &gateWrites{changed: make(chan struct{})}
	stop, done := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		_ = watcher.Stop()
		<-done
	})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case entry, ok := <-watcher.Updates():
				if !ok {
					return
				}
				if entry == nil {
					continue
				}
				var gate redeliver.GateState
				_ = json.Unmarshal(entry.Value(), &gate)
				g.mu.Lock()
				g.writes = append(g.writes, gateWrite{at: entry.Created(), gate: gate})
				close(g.changed)
				g.changed = make(chan struct{})
				g.mu.Unlock()
			}
		}
	}()
	return g
}

func (g *gateWrites) first(t *testing.T, what string, after time.Time, match func(redeliver.GateState) bool) gateWrite {
	t.Helper()
	return testwait.UntilChanged(t, what, func() (gateWrite, bool, <-chan struct{}) {
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, write := range g.writes {
			if write.at.After(after) && match(write.gate) {
				return write, true, g.changed
			}
		}
		return gateWrite{}, false, g.changed
	})
}

const twoImagesHandedBack = "dispatch: webhook redelivery gate: handed the earlier sweep back its lease"

// A rollout of this release's Dispatch pauses the listener's sweep while the lease moves: the
// holder's SIGTERM closes the gate and hands the lease back after its drain, and the other
// Dispatch takes it within its retry and opens the gate again. The test reads the close and the
// open from a watch of the gate's key, each stamped by the NATS server when it stored the write, on
// the same host clock as GitHub's stand-in. It does not read them from the Dispatch log lines: the
// second Dispatch logs its open after the write, so a request the listener sends under that open
// can start before the line, and the first Dispatch logs nothing at its close. Two things must hold:
//
//   - The listener sends nothing from a second after the close until the open is stored. That
//     second lets a request the listener decided on a read of the gate just before the close start
//     just after it; the listener cannot send under the open before the open is stored.
//   - The pause, from the listener's last request before its first at or after the open to that
//     first request, is at least the drain the first Dispatch logged, from its close to its
//     drained_until, less that second, and at most 45 s.
//
// A listener that ignores the gate sweeps every second through the hand-back, so both fail.
func TestTwoImagesADispatchRolloutPausesTheListenersSweep(t *testing.T) {
	t.Parallel()
	w := newTwoImages(t)
	dispatchSlots.reserve(t, 2)
	first := w.startCurrent(t, "the first Dispatch")
	w.startListener(t)
	w.waitSweeps(t, "listener", 3, time.Time{})
	writes := w.watchGateWrites(t)
	second := w.startCurrent(t, "the second Dispatch")
	second.awaitLoggedLine(t, logLine(twoImagesGateBusy))
	firstPid := "/" + strconv.Itoa(first.Cmd.Process.Pid) + "/"
	secondPid := "/" + strconv.Itoa(second.Cmd.Process.Pid) + "/"
	stopped := first.Terminate(t)
	closed := writes.first(t, "the first Dispatch to close the gate", stopped, func(gate redeliver.GateState) bool {
		return gate.Until.IsZero() && strings.Contains(gate.Holder, firstPid)
	})
	opened := writes.first(t, "the second Dispatch to open the gate", closed.at, func(gate redeliver.GateState) bool {
		return !gate.Until.IsZero() && strings.Contains(gate.Holder, secondPid)
	})
	handBack := logLine(twoImagesHandedBack)
	first.awaitLoggedLine(t, handBack)
	line := first.linesMatching(handBack)[0]
	drained, _ := line.Field("drained_until")
	gateClosed, _ := line.Field("gate_closed")
	drainedUntil, err := time.Parse(time.RFC3339Nano, drained)
	if err != nil || gateClosed != "true" {
		t.Fatalf("the first Dispatch's hand-back logged gate_closed %q and drained_until %q (%v), want the gate closed and a drain",
			gateClosed, drained, err)
	}
	const straggle = time.Second
	if sent := w.github.within("listener", closed.at.Add(straggle), opened.at); len(sent) > 0 {
		t.Errorf("the listener sent %d sweep requests between a second after the first Dispatch's close %s and the second Dispatch's open %s, want none: the gate did not stop it:\n%v",
			len(sent), stamp(closed.at), stamp(opened.at), sent)
	}
	resumed := w.requireResumed(t, "listener", opened.at, time.Minute)
	before := w.github.within("listener", time.Time{}, resumed.start)
	if len(before) == 0 {
		t.Fatalf("the listener sent nothing before its first request %s after the open", stamp(resumed.start))
	}
	last := before[len(before)-1]
	pause, drain := resumed.start.Sub(last.start), drainedUntil.Sub(closed.at)
	t.Logf("the holder was stopped at %s, closed the gate at %s and drained until %s (%s); the second Dispatch opened it at %s; the listener's last request before the pause started %s and its first after %s: a pause of %s",
		stamp(stopped), stamp(closed.at), stamp(drainedUntil), drain, stamp(opened.at), stamp(last.start), stamp(resumed.start), pause)
	if pause < drain-straggle {
		t.Errorf("the rollout paused the sweep %s, less than the %s the first Dispatch drained from its close (less the %s a request decided before the close may start after it): the listener sent while the hand-back drained", pause, drain, straggle)
	}
	if pause > 45*time.Second {
		t.Errorf("the rollout paused the sweep %s, want about 30 s", pause)
	}
	first.WaitExit(t, "SIGTERM")
}

// A request the listener starts at the gate's bound, gate.until less 25 s, ends or is given up
// before any earlier pass runs: here this release's Dispatch is killed, the listener's requests
// that start in the last 1.2 s before the bound are held until the listener gives them up
// (githubapp.RequestTimeout), and the handoff runs at the bound. The earlier image's first request
// comes after every held request ended, and no listener request starts at or after the bound.
func TestTwoImagesARequestAtTheGatesBoundEndsBeforeAnyEarlierPass(t *testing.T) {
	t.Parallel()
	w := newTwoImages(t)
	dispatchSlots.reserve(t, 2)
	earlier, current, _ := w.startEarlierThenCurrent(t)
	waitForEarlierSkip(t, earlier)
	w.waitForRenewedGate(t, current)
	killed, gate := w.killDispatch(t, current)
	bound := gate.Until.Add(-(githubapp.RequestTimeout + 5*time.Second))
	heldFrom := bound.Add(-1200 * time.Millisecond)
	w.github.holdListenerFrom(heldFrom)
	if swept := w.github.waitForSweeps(t, "earlier", killed, bound, 1); len(swept) > 0 {
		t.Fatalf("the earlier Dispatch swept before the gate's bound %s:\n%v", stamp(bound), swept)
	}
	handoffAt := time.Now()
	out := w.handoff(t)
	if !strings.Contains(out, twoImagesHandoffHandedBack) {
		t.Fatalf("the handoff did not hand back:\n%s", out)
	}
	resumed := w.requireResumed(t, "earlier", handoffAt, 2*time.Minute)
	sent := testwait.UntilChanged(t, "the held listener requests to finish", func() ([]gitHubRequest, bool, <-chan struct{}) {
		w.github.mu.Lock()
		defer w.github.mu.Unlock()
		var sent []gitHubRequest
		finished := true
		for _, r := range w.github.requests {
			if r.sweep() && r.sender == "listener" && r.start.After(killed) {
				sent = append(sent, r)
				finished = finished && !r.end.IsZero()
			}
		}
		return sent, finished, w.github.changed
	})
	var held []gitHubRequest
	for _, r := range sent {
		if r.held && r.status == 0 && !r.start.Before(heldFrom) && r.start.Before(bound) {
			held = append(held, r)
		}
		if !r.start.Before(bound) {
			t.Errorf("the listener's request %v started at or after the gate's bound %s", r, stamp(bound))
		}
	}
	if len(held) == 0 {
		t.Fatalf("no listener request started in the 1.2 s before the gate's bound %s, so this row shows nothing of the bound", stamp(bound))
	}
	for _, r := range held {
		t.Logf("the gate ended %s, its bound %s; a listener request started %s and was given up %s; the handoff started %s; the earlier image resumed %s",
			stamp(gate.Until), stamp(bound), stamp(r.start), stamp(r.end), stamp(handoffAt), stamp(resumed.start))
		if !r.end.Before(resumed.start) {
			t.Errorf("the listener's request %v ended at or after the earlier image's first request %s", r, stamp(resumed.start))
		}
	}
}
