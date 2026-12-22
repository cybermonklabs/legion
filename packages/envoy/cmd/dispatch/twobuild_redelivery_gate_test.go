//go:build twobuild

// The webhook redelivery sweep's handoff between two images: a Dispatch build that ran the sweep
// itself, its hold in the GitHub rate limits in Postgres (the earlier image, a real binary of that
// build), and this release's Dispatch, which runs no sweep, with this release's Envoy listener,
// whose sweep keeps its hold in the redelivery bucket and waits for the gate this Dispatch opens
// (redelivery_gate.go). Every row runs them on one Postgres and one NATS server against a GitHub
// stand-in that records each request each sweep sends, and answers a request it is told to with
// 429 and a Retry-After, GitHub's reset. Each row asserts no sweep sends GitHub a request between a
// 429 and its reset, and that the sweep that may run resumes after it; each logs every request
// with its time, and every change of the gate, the listener's hold, the ledger's holds and the
// fence on the earlier sweep's passes.
//
// The earlier image is DISPATCH_SWEEPING_BUILD, an envoy-dispatch binary, or else the previous
// build's (DISPATCH_PREVIOUS_BUILD, as every twobuild row reads it). A binary that does not hold
// that build's sweep's start line runs no sweep of its own, and the rows skip.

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
)

// sweepingBuildVariable names an envoy-dispatch binary of a build that runs the webhook
// redelivery sweep itself.
const sweepingBuildVariable = "DISPATCH_SWEEPING_BUILD"

// sweepingStartLine is the line a build that runs the sweep itself logs as the sweep starts
// (its startup_github_loops.go): a binary that holds it runs that sweep.
const sweepingStartLine = "dispatch: redelivering the GitHub App webhook's failed deliveries"

// sweepingDispatch answers the earlier image's binary, and skips the row when there is none or it
// runs no sweep of its own.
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

// ───── the GitHub stand-in ──────────────────────────────────────────────────

// gitHubRequest is one request a sender sent the stand-in: when it arrived and when its answer
// was written or the sender gave it up, and the status it got, 0 for one given up.
type gitHubRequest struct {
	sender       string
	start, end   time.Time
	method, path string
	status       int
}

func (r gitHubRequest) sweep() bool { return strings.HasPrefix(r.path, "/app/hook/deliveries") }

func (r gitHubRequest) String() string {
	return fmt.Sprintf("%s %s %s %s -> %d, ended %s", r.start.UTC().Format(time.RFC3339Nano), r.sender, r.method, r.path,
		r.status, r.end.UTC().Format(time.RFC3339Nano))
}

// armed is how the stand-in answers the next sweep request of sender ("" any sender): it holds the
// request until release closes when stall is set, and answers it 429 with retryAfter seconds when
// retryAfter is above zero. arrived closes once a request takes it; answered once its 429 went out.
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

// standIn is GitHub's App webhook API to each sender, one server per sender, over one record.
type standIn struct {
	t        *testing.T
	mu       sync.Mutex
	requests []gitHubRequest
	next     *armed
	// stallFrom, when not zero, holds every sweep request of the listener that starts at or after
	// it until the listener gives it up.
	stallFrom time.Time
	servers   map[string]*httptest.Server
}

func newStandIn(t *testing.T) *standIn {
	s := &standIn{t: t, servers: map[string]*httptest.Server{}}
	for _, sender := range []string{"earlier", "listener"} {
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
		request := gitHubRequest{sender: sender, start: time.Now(), method: r.Method, path: r.URL.Path}
		defer func() {
			request.end = time.Now()
			s.mu.Lock()
			s.requests = append(s.requests, request)
			s.mu.Unlock()
		}()
		if !request.sweep() {
			request.status = http.StatusNotFound
			w.WriteHeader(request.status)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		s.mu.Lock()
		next, stallAll := s.next, !s.stallFrom.IsZero() && sender == "listener" && !request.start.Before(s.stallFrom)
		if next != nil && (next.sender == "" || next.sender == sender) {
			s.next = nil
			close(next.arrived)
		} else {
			next = nil
		}
		s.mu.Unlock()
		if stallAll {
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

// arm sets how the next sweep request of sender is answered (armed).
func (s *standIn) arm(sender string, stall bool, retryAfter int) *armed {
	a := &armed{sender: sender, stall: stall, retryAfter: retryAfter,
		release: make(chan struct{}), arrived: make(chan struct{}), answered: make(chan struct{})}
	s.mu.Lock()
	s.next = a
	s.mu.Unlock()
	return a
}

// holdListenerFrom holds every sweep request of the listener that starts at or after from until the
// listener gives it up.
func (s *standIn) holdListenerFrom(from time.Time) {
	s.mu.Lock()
	s.stallFrom = from
	s.mu.Unlock()
}

// sweeps answers the sweep requests of sender ("" every sender), recorded once their answer went
// out or their sender gave them up, by start.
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

// within answers the sweep requests of sender ("" every sender) that started inside (from, to).
func (s *standIn) within(sender string, from, to time.Time) []gitHubRequest {
	var out []gitHubRequest
	for _, r := range s.sweeps(sender) {
		if r.start.After(from) && r.start.Before(to) {
			out = append(out, r)
		}
	}
	return out
}

// firstFrom answers the first sweep request of sender that started at or after at.
func (s *standIn) firstFrom(sender string, at time.Time) (gitHubRequest, bool) {
	for _, r := range s.sweeps(sender) {
		if !r.start.Before(at) {
			return r, true
		}
	}
	return gitHubRequest{}, false
}

// ───── the two images on one Postgres and one NATS ──────────────────────────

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

// newTwoImages opens the two images' database in production's order: the earlier image boots on
// the empty database alone and migrates it, as a release before this one migrated production's,
// and stops; then this release's Dispatch boots alone, migrates it forward, as the rollout does,
// and stops (migrateInOrder's order, without its build receipts, which name a build directory
// this row's earlier image, a bare binary, has none of). A database this release migrated from
// empty records this release's text of every migration as applied, which the earlier image refuses
// wherever main has edited a migration it holds (laneDatabase says more).
func newTwoImages(t *testing.T) *twoImages {
	t.Helper()
	earlier := sweepingDispatch(t)
	current := cmdtest.Build(t, "envoy-dispatch")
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
			Flags: []string{"-ldflags", "-X main.webhookRedeliveryIntervalBuild=1s"}}),
		current: current,
	}
	w.state = startStateLog(t, w)
	return w
}

// startEarlier starts the earlier image with the App and its sweep every second, and waits for it
// to serve.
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

// startCurrent starts this release's Dispatch, with no App: it runs no sweep, and keeps the gate.
func (w *twoImages) startCurrent(t *testing.T, name string) *dispatchProcess {
	t.Helper()
	p := startDispatchProcessWith(t, w.dbURL, dispatchOptions{NATSURL: w.natsURL, SkipProvision: true, SigningKey: multiprocessSigningKey})
	p.waitHealthy(t)
	t.Cleanup(func() { t.Logf("%s's output:\n%s", name, p.Output.String()) })
	return p
}

// startListener starts this release's listener with its sweep on, every second, against the
// stand-in.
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
	return p
}

// handoff runs this release's `envoy-dispatch redelivery-handoff` and answers its output; it fails
// the test unless it exits 0.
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

// waitSweeps waits up to a minute for n sweep requests of sender that started at or after since.
func (w *twoImages) waitSweeps(t *testing.T, sender string, n int, since time.Time) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for len(w.github.within(sender, since.Add(-time.Nanosecond), time.Now().Add(time.Hour))) < n {
		if time.Now().After(deadline) {
			t.Fatalf("%s sent fewer than %d sweep requests since %s", sender, n, since.UTC().Format(time.RFC3339Nano))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// waitFor waits up to bound for ch to close.
func waitFor(t *testing.T, ch <-chan struct{}, bound time.Duration, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(bound):
		t.Fatalf("%s did not come within %s", what, bound)
	}
}

// requireQuiet fails the test when any sweep request started inside (from, to): inside a 429's
// hold, no sweep sends GitHub anything.
func (w *twoImages) requireQuiet(t *testing.T, from, to time.Time, why string) {
	t.Helper()
	if inside := w.github.within("", from, to); len(inside) > 0 {
		t.Errorf("%s: %d sweep requests between %s and %s, want none:\n%v", why, len(inside),
			from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano), inside)
	}
}

// requireResumed waits until reset plus bound for a sweep request of sender that started at or
// after reset, fails the test when none came, and answers the first.
func (w *twoImages) requireResumed(t *testing.T, sender string, reset time.Time, bound time.Duration) gitHubRequest {
	t.Helper()
	first, ok := w.github.firstFrom(sender, reset)
	for !ok && time.Now().Before(reset.Add(bound)) {
		time.Sleep(100 * time.Millisecond)
		first, ok = w.github.firstFrom(sender, reset)
	}
	if !ok || first.start.After(reset.Add(bound)) {
		t.Fatalf("%s did not resume within %s of the reset %s: first request after it %v", sender, bound, reset.UTC().Format(time.RFC3339Nano), first)
	}
	t.Logf("%s resumed at %s, %s after the reset %s", sender, first.start.UTC().Format(time.RFC3339Nano), first.start.Sub(reset), reset.UTC().Format(time.RFC3339Nano))
	return first
}

// startEarlierThenCurrent starts the earlier image and waits for its sweeps, then this release's
// Dispatch and the listener, and waits for the listener's sweeps: the earlier image has swept
// before the release, so the duty_passes row of its period exists, as a production row of its
// 108-second period has for months. Under the test hooks its period is 0.9 s, which no fence row
// names until a pass of that period has run. It answers this release's Dispatch, and the time the
// listener first swept, from which the earlier image sends nothing.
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

// The names the rows read the gate, the lease and the fence by, written out so the rows build at
// a tree without the gate, where they show what the gate is for: the gate key of the App hook, its
// until and epoch, and the lease every sweep of the earlier image ran under, on duty's namespace.
const (
	twoImagesGateKey             = "gate"
	twoImagesLease               = "webhook-redelivery"
	twoImagesLeaseNamespace      = 0x4C4F4F50
	twoImagesFence               = `select lease, period_ns, boundary from duty_passes where lease = $1 or starts_with(lease, $1 || '/') order by lease`
	twoImagesLeaseHolder         = `select coalesce(string_agg(a.application_name || '#' || l.pid::text, ','), '') from pg_locks l left join pg_stat_activity a on a.pid = l.pid where l.locktype = 'advisory' and l.granted and l.objsubid = 2 and l.database = (select oid from pg_database where datname = current_database()) and l.classid = $1::oid and l.objid = hashtext($2)::oid`
	twoImagesHandoffHandedBack   = "redelivery-handoff: handed back: gate_closed=true"
	twoImagesEarlierFencedPasses = `msg="dispatch duty: leased pass skipped" lease=webhook-redelivery due=`
	// twoImagesListenerBearer is the listener's /v1 bearer; no row calls /v1.
	twoImagesListenerBearer = "two-images-bearer"
)

type twoImagesGate struct {
	Until time.Time `json:"until"`
	Epoch int64     `json:"epoch"`
}

// readGate reads the App hook's gate in kv, the zero gate where kv holds none.
func readGate(kv bus.KeyValue) twoImagesGate {
	var gate twoImagesGate
	if entry, err := kv.Get(twoImagesGateKey); err == nil {
		_ = json.Unmarshal(entry.Value(), &gate)
	}
	return gate
}

// gate reads the gate in the bucket.
func (w *twoImages) gate(t *testing.T) twoImagesGate {
	t.Helper()
	kv := w.state.bucket(t)
	if kv == nil {
		return twoImagesGate{}
	}
	return readGate(*kv)
}

func sleepUntil(at time.Time) { time.Sleep(time.Until(at)) }

// killDispatch ends p with SIGKILL, as a pod killed for memory or lost with its node ends, with no
// chance to finish anything, and returns once it has exited.
func killDispatch(t *testing.T, p *dispatchProcess) {
	t.Helper()
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the process: %v", err)
	}
	<-p.Exited
}

// ───── the state log ────────────────────────────────────────────────────────

// stateLog samples, twice a second, the gate, the listener's hold, the ledger's holds the earlier
// sweep reads and the fence rows of its lease, and logs each change with its time.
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

// ───── the rows ─────────────────────────────────────────────────────────────

// The release: the earlier image sweeps, meets GitHub's 429 with a reset 90 s on, and this
// release's Dispatch and listener start right after it. The listener sends nothing before that
// reset and resumes after it; the earlier image sends nothing once this release's Dispatch took
// its sweep's lease, and so a second 429, which the listener meets, holds every sweep too.
func TestTwoImagesReleaseTheListenerWaitsOutTheEarlierLimitAndTheEarlierSweepStops(t *testing.T) {
	t.Parallel()
	w := newTwoImages(t)
	dispatchSlots.reserve(t, 2)
	w.startEarlier(t)
	w.waitSweeps(t, "earlier", 3, time.Time{})
	first := w.github.arm("earlier", false, 90)
	waitFor(t, first.answered, time.Minute, "the earlier image's 429")
	w.startCurrent(t, "this release's Dispatch")
	w.startListener(t)
	sleepUntil(first.reset.Add(15 * time.Second))
	w.requireQuiet(t, first.at, first.reset, "the earlier image's 429")
	resumed := w.requireResumed(t, "listener", first.reset, 10*time.Second)
	second := w.github.arm("listener", false, 60)
	waitFor(t, second.answered, time.Minute, "the listener's 429")
	sleepUntil(second.reset.Add(15 * time.Second))
	w.requireQuiet(t, second.at, second.reset, "the listener's 429")
	w.requireResumed(t, "listener", second.reset, 10*time.Second)
	if after := w.github.within("earlier", first.reset, time.Now()); len(after) > 0 {
		t.Errorf("the earlier image swept beside this release's listener, which resumed at %s:\n%v", stamp(resumed.start), after)
	}
}

// The rollback, at a SIGTERM: the earlier image swept before the release and sends nothing beside
// this release's Dispatch and listener, the listener meets GitHub's 429 with a reset 90 s on, and this
// release's Dispatch is stopped right after it. Its hand-back closes the gate, carries the
// listener's hold and lowers the fence: no sweep sends anything before the reset, the listener
// sends nothing once the gate closed, and the earlier image resumes after the reset.
func TestTwoImagesRollbackAtASIGTERMTheEarlierImageWaitsOutTheListenersLimit(t *testing.T) {
	t.Parallel()
	w := newTwoImages(t)
	dispatchSlots.reserve(t, 2)
	_, current, listening := w.startEarlierThenCurrent(t)
	time.Sleep(5 * time.Second)
	if swept := w.github.within("earlier", listening, time.Now()); len(swept) > 0 {
		t.Errorf("the earlier image swept beside this release's Dispatch:\n%v", swept)
	}
	limit := w.github.arm("listener", false, 90)
	waitFor(t, limit.answered, time.Minute, "the listener's 429")
	stopped := current.Terminate(t)
	sleepUntil(limit.reset.Add(15 * time.Second))
	w.requireQuiet(t, limit.at, limit.reset, "the listener's 429")
	w.requireResumed(t, "earlier", limit.reset, 10*time.Second)
	if after := w.github.within("listener", stopped.Add(time.Second), time.Now()); len(after) > 0 {
		t.Errorf("the listener swept after this release's Dispatch was stopped at %s:\n%v", stamp(stopped), after)
	}
	current.WaitExit(t, "SIGTERM")
}

// The rollback after a SIGKILL, in this order: the earlier image swept before the release and sends
// nothing beside this release's Dispatch and listener, a listener request is in flight when this release's
// Dispatch is killed, and GitHub answers that request 429 with a reset ten minutes on. The
// earlier image takes the free lease but stays stopped, its passes fenced, well past the gate's
// end, until `envoy-dispatch redelivery-handoff` runs; then it waits out the listener's limit and
// resumes after its reset. The listener sends nothing after the 429.
func TestTwoImagesRollbackAfterASIGKILLTheEarlierImageStaysStoppedUntilTheHandoff(t *testing.T) {
	t.Parallel()
	w := newTwoImages(t)
	dispatchSlots.reserve(t, 2)
	earlier, current, listening := w.startEarlierThenCurrent(t)
	time.Sleep(5 * time.Second)
	if swept := w.github.within("earlier", listening, time.Now()); len(swept) > 0 {
		t.Errorf("the earlier image swept beside this release's Dispatch:\n%v", swept)
	}
	inFlight := w.github.arm("listener", true, 600)
	waitFor(t, inFlight.arrived, time.Minute, "a listener request in flight")
	gate := w.gate(t)
	killed := time.Now()
	killDispatch(t, current)
	t.Logf("this release's Dispatch killed at %s with a listener request in flight; the gate it left ends %s", stamp(killed), stamp(gate.Until))
	close(inFlight.release)
	waitFor(t, inFlight.answered, time.Minute, "the 429 of the request in flight")
	stoppedUntil := gate.Until.Add(60 * time.Second)
	sleepUntil(stoppedUntil)
	if swept := w.github.within("earlier", killed, time.Now()); len(swept) > 0 {
		t.Fatalf("the earlier image swept after the kill and before the handoff:\n%v", swept)
	}
	skips := strings.Count(earlier.Output.String(), twoImagesEarlierFencedPasses)
	if skips == 0 {
		t.Errorf("the earlier image logged no pass of its sweep skipped as served: it took no free lease, so this row shows nothing of the fence")
	}
	out := w.handoff(t)
	if !strings.Contains(out, twoImagesHandoffHandedBack) {
		t.Fatalf("the handoff did not hand back:\n%s", out)
	}
	sleepUntil(inFlight.reset.Add(15 * time.Second))
	w.requireQuiet(t, inFlight.at, inFlight.reset, "the 429 the listener met after the kill")
	w.requireResumed(t, "earlier", inFlight.reset, 10*time.Second)
	if after := w.github.within("listener", inFlight.at, time.Now()); len(after) > 0 {
		t.Errorf("the listener swept after its 429:\n%v", after)
	}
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
	time.Sleep(12 * time.Second)
	gate := w.gate(t)
	killed := time.Now()
	killDispatch(t, current)
	sleepUntil(gate.Until.Add(30 * time.Second))
	bound := gate.Until.Add(-(githubapp.RequestTimeout + 5*time.Second))
	before := w.github.within("listener", killed, time.Now())
	if len(before) == 0 {
		t.Fatalf("the listener sent nothing after the kill at %s, want it to sweep until the gate's bound %s", stamp(killed), stamp(bound))
	}
	last := before[len(before)-1]
	if !last.start.Before(bound) {
		t.Errorf("the listener's last request started %s, at or after the gate's bound %s (the gate ends %s)", stamp(last.start), stamp(bound), stamp(gate.Until))
	}
	t.Logf("the Dispatch was killed at %s, the gate ended %s, the listener's last request started %s, %s after the kill",
		stamp(killed), stamp(gate.Until), stamp(last.start), last.start.Sub(killed))
	quietFrom := time.Now()
	time.Sleep(10 * time.Second)
	if swept := w.github.within("listener", last.start, time.Now()); len(swept) > 0 {
		t.Errorf("the listener swept with no Dispatch:\n%v", swept)
	}
	started := time.Now()
	w.startCurrent(t, "the second Dispatch")
	resumed := w.requireResumed(t, "listener", started, 60*time.Second)
	t.Logf("no Dispatch from %s; the second Dispatch started %s; the listener resumed %s after it, %s after its last request",
		stamp(killed), stamp(started), resumed.start.Sub(started), resumed.start.Sub(last.start))
	_ = quietFrom
}

// A rollout of this release's Dispatch pauses the listener's sweep while the lease moves: the
// holder's SIGTERM closes the gate and hands the lease back after its drain, and the other
// Dispatch takes it within its retry and opens the gate again.
func TestTwoImagesADispatchRolloutPausesTheListenersSweep(t *testing.T) {
	t.Parallel()
	w := newTwoImages(t)
	dispatchSlots.reserve(t, 2)
	first := w.startCurrent(t, "the first Dispatch")
	w.startListener(t)
	w.waitSweeps(t, "listener", 3, time.Time{})
	w.startCurrent(t, "the second Dispatch")
	time.Sleep(5 * time.Second)
	stopped := first.Terminate(t)
	resumed := w.requireResumed(t, "listener", stopped.Add(time.Second), 2*time.Minute)
	before := w.github.within("listener", time.Time{}, stopped.Add(time.Second))
	last := before[len(before)-1]
	pause := resumed.start.Sub(last.start)
	t.Logf("the holder was stopped at %s; the listener's last request before the pause started %s and its first after %s: a pause of %s",
		stamp(stopped), stamp(last.start), stamp(resumed.start), pause)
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
	_, current, _ := w.startEarlierThenCurrent(t)
	time.Sleep(5 * time.Second)
	gate := w.gate(t)
	killed := time.Now()
	killDispatch(t, current)
	bound := gate.Until.Add(-(githubapp.RequestTimeout + 5*time.Second))
	w.github.holdListenerFrom(bound.Add(-1200 * time.Millisecond))
	sleepUntil(bound)
	handoffAt := time.Now()
	out := w.handoff(t)
	if !strings.Contains(out, twoImagesHandoffHandedBack) {
		t.Fatalf("the handoff did not hand back:\n%s", out)
	}
	// Every request held at the bound has ended by now: the listener gives one up
	// githubapp.RequestTimeout after it sent it.
	sleepUntil(handoffAt.Add(githubapp.RequestTimeout + 10*time.Second))
	resumed := w.requireResumed(t, "earlier", handoffAt, 2*time.Minute)
	sent := w.github.within("listener", killed, time.Now())
	var held []gitHubRequest
	for _, r := range sent {
		if r.status == 0 {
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
