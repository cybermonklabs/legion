package probe

import (
	"encoding/json"
	"log/slog"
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

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/metrics/metricstest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The probe's state table (P0 to P13 but P11, the executable's own row), each row on a probe whose
// clock is a clocktest.Fake, whose listener is a stub that records each send and answers it as the
// row says, and whose frames the row hands it as the session's relay subject would. P11 is
// TestTheProbeOnAListenerProcessTimesEachStop, on the built probe and a listener process.

// stateStart is where every row's clock starts.
var stateStart = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

const (
	stateSession = "ses_probe_state_holder"
	stateSender  = "ses_probe_state_sender"
	stateRole    = "probe-state-role"
)

// stubListener is the listener a row's probe calls: it records the text of each message sent on
// each path, and each role release, and answers a send or a publish with the status the row set
// (200 until it sets one), or a redirect to the URL the row set, after calling during with the
// message, when set, while the probe waits for the answer. It records each registration and each
// claim, and answers the registrations the row has it refuse (refuseRegistrations) and the claims
// it has it refuse (refuseClaims) 503. It answers the role's lookup (GET /v1/roles/<role>), which
// it counts, from its own state: 200 naming the session and client instance of the newest claim it
// granted while that claim stands, and 404 before any, after a release it answered 200, and after
// the row drops the claim (dropClaim).
type stubListener struct {
	server *httptest.Server

	mu            sync.Mutex
	status        [len(paths)]int
	redirect      [len(paths)]string
	texts         [len(paths)][]string
	released      []listenerwire.UnsubscribeRequest
	releaseStatus int
	registrations []listenerwire.SubscribeRequest
	refusals      int
	claims        []listenerwire.LegacyRoleSetHTTPRequest
	claimRefusals int
	standing      *listenerwire.LegacyRoleSetHTTPRequest
	lookups       int
	during        func(path int, text string)
	// These hooks hold a request before it changes the standing claim, with mu released.
	beforeClaim   func()
	beforeRelease func()
}

func newStubListener(t *testing.T) *stubListener {
	t.Helper()
	stub := &stubListener{status: [len(paths)]int{http.StatusOK, http.StatusOK}}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, text := -1, ""
		switch r.URL.Path {
		case subscribeRoute:
			var body listenerwire.SubscribeRequest
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				http.Error(w, "unreadable registration", http.StatusBadRequest)
				return
			}
			stub.mu.Lock()
			stub.registrations = append(stub.registrations, body)
			refuse := stub.refusals > 0
			if refuse {
				stub.refusals--
			}
			stub.mu.Unlock()
			if refuse {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"service starting"}`))
				return
			}
			_, _ = w.Write([]byte("{}"))
			return
		case roleSetRoute:
			var body listenerwire.LegacyRoleSetHTTPRequest
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				http.Error(w, "unreadable role claim", http.StatusBadRequest)
				return
			}
			stub.mu.Lock()
			before := stub.beforeClaim
			stub.mu.Unlock()
			if before != nil {
				before()
			}
			stub.mu.Lock()
			stub.claims = append(stub.claims, body)
			refuse := stub.claimRefusals > 0
			if refuse {
				stub.claimRefusals--
			} else {
				stub.standing = &body
			}
			stub.mu.Unlock()
			if refuse {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"service starting"}`))
				return
			}
			_, _ = w.Write([]byte("{}"))
			return
		case roleRoute + stateRole:
			if r.Method != http.MethodGet {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			stub.mu.Lock()
			stub.lookups++
			standing := stub.standing
			stub.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if standing == nil {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(listenerwire.RoleRefusal{Error: "role " + stateRole + " has no holder", Reason: "unclaimed"})
				return
			}
			_ = json.NewEncoder(w).Encode(listenerwire.RoleHolder{
				Capabilities: []string{}, ClientInstanceID: standing.ClientInstanceID, Holder: standing.SessionID, HolderState: "live", Role: stateRole,
			})
			return
		case sendRoute:
			var body listenerwire.SendRequest
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.TargetSession != stateSession || body.SourceSession != stateSender {
				http.Error(w, "not the probe's direct send", http.StatusBadRequest)
				return
			}
			path, text = directPath, body.Message
		case publishRoute:
			var body listenerwire.PublishRequest
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Topic != "notifications.role."+stateRole || body.SourceSession != stateSender {
				http.Error(w, "not the probe's role send", http.StatusBadRequest)
				return
			}
			path, text = rolePath, body.Message
		case unsubscribeRoute:
			var body listenerwire.UnsubscribeRequest
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				http.Error(w, "unreadable", http.StatusBadRequest)
				return
			}
			stub.mu.Lock()
			before := stub.beforeRelease
			stub.mu.Unlock()
			if before != nil {
				before()
			}
			stub.mu.Lock()
			stub.released = append(stub.released, body)
			status := stub.releaseStatus
			if status == 0 {
				stub.standing = nil
			}
			stub.mu.Unlock()
			if status != 0 {
				w.WriteHeader(status)
			}
			_, _ = w.Write([]byte(`{"removed":[]}`))
			return
		default:
			http.Error(w, "no such route on the stub", http.StatusNotFound)
			return
		}
		stub.mu.Lock()
		stub.texts[path] = append(stub.texts[path], text)
		status, redirect, during := stub.status[path], stub.redirect[path], stub.during
		stub.mu.Unlock()
		if during != nil {
			during(path, text)
		}
		if redirect != "" {
			http.Redirect(w, r, redirect, http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

// answer makes the stub answer each later send of path with status.
func (s *stubListener) answer(path, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status[path] = status
}

// refuseRegistrations makes the stub answer the next n registrations 503 service starting, as a
// listener whose /v1 gate is still closed answers them.
func (s *stubListener) refuseRegistrations(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusals = n
}

// refuseClaims makes the stub answer the next n role claims 503 service starting.
func (s *stubListener) refuseClaims(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.claimRefusals = n
}

// dropClaim makes the stub lose its standing claim, as a listener that reaped the holder's record
// or whose claim another release freed: the role's lookup answers 404 until the next claim.
func (s *stubListener) dropClaim() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.standing = nil
}

// sent is the text of each message the probe sent on path, in order.
func (s *stubListener) sent(path int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.texts[path])
}

// last is the text of the probe's last message on path.
func (s *stubListener) last(t *testing.T, path int) string {
	t.Helper()
	texts := s.sent(path)
	if len(texts) == 0 {
		t.Fatalf("the probe sent nothing on %s", paths[path])
	}
	return texts[len(texts)-1]
}

// stateRig is one row's probe, its clock, its stub listener and its standard output.
type stateRig struct {
	clock    *clocktest.Fake
	listener *stubListener
	probe    *Probe
	out      *logtest.Buffer
	// sends is how many sends the probe made so far, by its own grid.
	sends int
}

func newStateRig(t *testing.T) *stateRig {
	t.Helper()
	stub := newStubListener(t)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("a bearer the stub reads not\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(stateStart)
	out := &logtest.Buffer{}
	p, err := New(Settings{
		ListenerURL: stub.server.URL, NATSURLs: []string{"nats://127.0.0.1:4222"}, SessionID: stateSession, SenderID: stateSender, Role: stateRole,
		Interval: DefaultInterval, ReceiptBound: DefaultReceiptBound, MetricsAddr: "127.0.0.1:0", TokenFile: token,
	}, Deps{Clock: fake, Stdout: out, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	presenting := p.holderHTTP.Transport.(bearer)
	presenting.base = transport
	p.holderHTTP.Transport = presenting
	p.startSending()
	t.Cleanup(p.stop)
	return &stateRig{clock: fake, listener: stub, probe: p, out: out}
}

// tick moves the clock to the next send, once it is armed, and answers its moment: both paths are
// sent, and answered, when it returns.
func (r *stateRig) tick(t *testing.T) time.Time {
	t.Helper()
	r.sends++
	at := stateStart.Add(time.Duration(r.sends) * DefaultInterval)
	r.clock.AwaitArmedAt(t, "the probe's next send", at)
	r.clock.Set(at)
	return at
}

// moveTo moves the clock to at, firing the sends due on the way, which it counts.
func (r *stateRig) moveTo(at time.Time) {
	for next := stateStart.Add(time.Duration(r.sends+1) * DefaultInterval); !next.After(at); next = next.Add(DefaultInterval) {
		r.sends++
	}
	r.clock.Set(at)
}

// stateFrame is a relay frame of the session carrying text as a session's plugin gets it, with
// headers that place it at seq of the stream.
func stateFrame(t *testing.T, text string, seq uint64, header nats.Header) ([]byte, nats.Header) {
	t.Helper()
	raw, err := json.Marshal(listenerwire.Envelope{
		EventID: "evt-" + strconv.FormatUint(seq, 10), Source: "agent", SourceEventID: "src", SourceSession: stateSender,
		Topic: "notifications.agent." + stateSession, DedupeKey: "dedupe", IssuedAt: 1, PayloadSummary: text, TraceID: "trace",
	})
	if err != nil {
		t.Fatal(err)
	}
	if header == nil {
		header = nats.Header{}
	}
	header.Set(relayHeaderStreamID, "stream-a")
	header.Set(relayHeaderStreamSeq, strconv.FormatUint(seq, 10))
	return raw, header
}

// deliver hands the probe a frame carrying text and answers the words the probe replied to it.
func (r *stateRig) deliver(t *testing.T, text string) []string {
	t.Helper()
	data, header := stateFrame(t, text, uint64(r.sends), nil)
	return r.deliverFrame(data, header)
}

// copyOf hands the probe a frame carrying text and answers the reply it will answer through, whose
// words the row reads once it expects them.
func (r *stateRig) copyOf(t *testing.T, text string) *[]string {
	t.Helper()
	data, header := stateFrame(t, text, uint64(r.sends), nil)
	words := &[]string{}
	var mu sync.Mutex
	r.probe.handleFrame(frame{header: header, data: data, reply: func(word string) error {
		mu.Lock()
		defer mu.Unlock()
		*words = append(*words, word)
		return nil
	}})
	return words
}

func (r *stateRig) deliverFrame(data []byte, header nats.Header) []string {
	var words []string
	r.probe.handleFrame(frame{header: header, data: data, reply: func(word string) error {
		words = append(words, word)
		return nil
	}})
	return words
}

// value is series, with its labels, as the probe's registry serves it; a series it does not serve
// fails the row.
func (r *stateRig) value(t *testing.T, series string) float64 {
	t.Helper()
	name, _, _ := strings.Cut(series, "{")
	// A histogram's _bucket, _sum and _count series are written under the histogram's own name.
	histogram := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(name, "_bucket"), "_sum"), "_count")
	text := string(r.probe.registry.Text(name, histogram))
	if value, ok := bodySeriesValue(text, series); ok {
		return value
	}
	t.Fatalf("%s is not served:\n%s", series, text)
	return 0
}

// expect fails the row for each series that does not read what want says.
func (r *stateRig) expect(t *testing.T, want map[string]float64) {
	t.Helper()
	for _, series := range slices.Sorted(func(yield func(string) bool) {
		for series := range want {
			if !yield(series) {
				return
			}
		}
	}) {
		if got := r.value(t, series); got != want[series] {
			t.Errorf("%s = %v, want %v\nthe probe's lines:\n%s", series, got, want[series], r.out.String())
		}
	}
}

// bodySeriesValue is series as a /metrics body renders it, and whether the body holds it.
func bodySeriesValue(body, series string) (float64, bool) {
	for line := range strings.Lines(body) {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || key != series {
			continue
		}
		parsed, err := strconv.ParseFloat(value, 64)
		return parsed, err == nil
	}
	return 0, false
}

// on is series of name for path.
func on(name, path string) string { return name + `{path="` + path + `"}` }

func seconds(at time.Time) float64 { return float64(at.Unix()) }

func TestTheProbeStateTable(t *testing.T) {
	t.Parallel()
	received := []string{bus.RelayReplyReceived, bus.RelayReplyDone}

	t.Run("P0: started, nothing sent, the first scrape serves each path at 0", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		want := map[string]float64{}
		for _, path := range paths {
			want[on(OverdueTotalMetric, path)] = 0
			want[on(OverdueMetric, path)] = 0
			want[on(OldestUnreceivedMetric, path)] = 0
			want[on(LastSendMetric, path)] = 0
		}
		r.expect(t, want)
	})

	t.Run("P1: a receipt 5 s after the send is observed at 5 s and counts no overdue", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		at := r.tick(t)
		r.moveTo(at.Add(5 * time.Second))
		if words := r.deliver(t, r.listener.last(t, directPath)); !slices.Equal(words, received) {
			t.Fatalf("the probe answered the frame %v, want %v", words, received)
		}
		r.expect(t, map[string]float64{
			on(SendToReceiptMetric+"_sum", PathDirect): 5, on(SendToReceiptMetric+"_count", PathDirect): 1,
			on(OverdueTotalMetric, PathDirect): 0, on(OverdueMetric, PathDirect): 0, on(OldestUnreceivedMetric, PathDirect): 0,
			on(LastSendMetric, PathDirect): seconds(at),
		})
	})

	// P2, P3 and P4 run in one probe: the message sent at t and never received is overdue at t+60
	// s, not before, and its late receipt at t+62 s lowers the gauge and not the counter. The role
	// message of t is received, so the role path counts nothing of t.
	t.Run("P2, P3, P4: a message unreceived until t+62 s is overdue from t+60 s, once", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		at := r.tick(t)
		direct := r.listener.last(t, directPath)
		r.deliver(t, r.listener.last(t, rolePath))

		r.moveTo(at.Add(59900 * time.Millisecond))
		r.expect(t, map[string]float64{
			on(OverdueTotalMetric, PathDirect): 0, on(OverdueMetric, PathDirect): 0, on(OldestUnreceivedMetric, PathDirect): seconds(at),
		})

		r.moveTo(at.Add(60 * time.Second))
		r.expect(t, map[string]float64{
			on(OverdueTotalMetric, PathDirect): 1, on(OverdueMetric, PathDirect): 1, on(OverdueTotalMetric, PathRole): 0,
		})

		r.moveTo(at.Add(62 * time.Second))
		if words := r.deliver(t, direct); !slices.Equal(words, received) {
			t.Fatalf("the probe answered the late frame %v, want %v", words, received)
		}
		r.expect(t, map[string]float64{
			on(OverdueTotalMetric, PathDirect): 1, on(OverdueMetric, PathDirect): 0,
			on(SendToReceiptMetric+"_sum", PathDirect): 62, on(SendToReceiptMetric+"_count", PathDirect): 1,
		})
	})

	t.Run("P5: a receipt held 58 s answers its newest copy at the release and counts no overdue", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		if err := r.probe.HoldNextReceipt(PathDirect, 58*time.Second); err != nil {
			t.Fatal(err)
		}
		at := r.tick(t)
		text := r.listener.last(t, directPath)
		first, newest := r.copyOf(t, text), r.copyOf(t, text)
		if len(*first) != 0 || len(*newest) != 0 {
			t.Fatalf("the probe answered a held frame: %v, %v", *first, *newest)
		}
		r.clock.AwaitArmedAt(t, "the release of the receipt held to 58 s", at.Add(58*time.Second))
		r.moveTo(at.Add(58 * time.Second))
		if len(*first) != 0 || !slices.Equal(*newest, received) {
			t.Fatalf("at the release the probe answered the older copy %v and the newest %v, want nothing and %v", *first, *newest, received)
		}
		r.expect(t, map[string]float64{
			on(SendToReceiptMetric+"_sum", PathDirect): 58, on(SendToReceiptMetric+"_count", PathDirect): 1, on(OverdueTotalMetric, PathDirect): 0,
		})
	})

	t.Run("P6, P7: paused sends leave the last send, and the next interval after the resume sends", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		at := r.tick(t)
		r.probe.PauseSends(true)
		r.tick(t)
		if sent := r.listener.sent(directPath); len(sent) != 1 {
			t.Fatalf("the paused probe sent %d direct messages, want the 1 before the pause", len(sent))
		}
		r.expect(t, map[string]float64{on(LastSendMetric, PathDirect): seconds(at), on(LastSendMetric, PathRole): seconds(at)})

		r.probe.PauseSends(false)
		resumed := r.tick(t)
		if sent := r.listener.sent(directPath); len(sent) != 2 {
			t.Fatalf("the resumed probe sent %d direct messages at its next interval, want 2", len(sent))
		}
		r.expect(t, map[string]float64{on(LastSendMetric, PathDirect): seconds(resumed), on(LastSendMetric, PathRole): seconds(resumed)})
	})

	t.Run("P8: a released role stops the role path, whose overdue count grows from t+60 s while direct's does not", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		r.tick(t)
		r.deliver(t, r.listener.last(t, directPath))
		r.deliver(t, r.listener.last(t, rolePath))
		if err := r.probe.ReleaseRole(); err != nil {
			t.Fatal(err)
		}
		r.listener.answer(rolePath, http.StatusAccepted)
		stopped := r.tick(t)
		r.deliver(t, r.listener.last(t, directPath))
		for r.clock.Now().Before(stopped.Add(60 * time.Second)) {
			r.tick(t)
			r.deliver(t, r.listener.last(t, directPath))
			if r.clock.Now().Before(stopped.Add(60 * time.Second)) {
				r.expect(t, map[string]float64{on(OverdueTotalMetric, PathRole): 0})
			}
		}
		r.expect(t, map[string]float64{
			on(OverdueTotalMetric, PathRole): 1, on(OverdueMetric, PathRole): 1, on(OldestUnreceivedMetric, PathRole): seconds(stopped),
			on(OverdueTotalMetric, PathDirect): 0, on(OverdueMetric, PathDirect): 0, on(OldestUnreceivedMetric, PathDirect): 0,
		})
		r.listener.mu.Lock()
		released := slices.Clone(r.listener.released)
		r.listener.mu.Unlock()
		if len(released) != 1 || released[0].SessionID != stateSession || !slices.Equal(released[0].Topics, []string{"notifications.role." + stateRole}) ||
			released[0].ClientInstanceID != r.probe.instance || r.probe.instance == "" {
			t.Fatalf("the release sent %+v, want the session's role topic handed back as its client instance %q", released, r.probe.instance)
		}
	})

	t.Run("P9: a second copy of a received message is a duplicate and no second receipt", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		r.tick(t)
		text := r.listener.last(t, directPath)
		r.deliver(t, text)
		if words := r.deliver(t, text); !slices.Equal(words, received) {
			t.Fatalf("the probe answered the second copy %v, want %v", words, received)
		}
		r.expect(t, map[string]float64{
			on(DuplicatesMetric, PathDirect): 1, on(SendToReceiptMetric+"_count", PathDirect): 1, on(DuplicatesMetric, PathRole): 0,
		})
	})

	t.Run("P10: a frame with no probe id of its own is answered done and counted in no path", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		r.tick(t)
		before := string(r.probe.registry.Text(OverdueTotalMetric, OverdueMetric, OldestUnreceivedMetric, SendToReceiptMetric, SendsMetric, DuplicatesMetric, LastSendMetric))
		probeHeader := nats.Header{}
		probeHeader.Set(bus.ConnectionProbeHeader, "1")
		for _, foreign := range []struct {
			name   string
			text   string
			header nats.Header
		}{
			{"a message of no probe", "a message a person sent", nil},
			{"a message of another run of the probe", messagePrefix + " otherrun-direct-1 " + stateStart.Format(time.RFC3339Nano), nil},
			{"a message of this run the probe never sent", messagePrefix + " " + r.probe.messageID(directPath, 99) + " " + stateStart.Format(time.RFC3339Nano), nil},
			{"the listener's connection probe", "", probeHeader},
		} {
			data, header := stateFrame(t, foreign.text, 1, foreign.header)
			if words := r.deliverFrame(data, header); !slices.Equal(words, []string{bus.RelayReplyDone}) {
				t.Errorf("%s: the probe answered %v, want done alone", foreign.name, words)
			}
		}
		if after := string(r.probe.registry.Text(OverdueTotalMetric, OverdueMetric, OldestUnreceivedMetric, SendToReceiptMetric, SendsMetric, DuplicatesMetric, LastSendMetric)); after != before {
			t.Fatalf("the foreign frames changed the probe's series:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})

	t.Run("P12: a refused send counts refused and leaves the last send at the last accepted one", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		accepted := r.tick(t)
		r.listener.answer(rolePath, http.StatusForbidden)
		r.tick(t)
		r.expect(t, map[string]float64{
			`envoy_probe_sends_total{path="role",result="refused"}`: 1, `envoy_probe_sends_total{path="role",result="accepted"}`: 1,
			`envoy_probe_sends_total{path="direct",result="accepted"}`: 2, `envoy_probe_sends_total{path="role",result="failed"}`: 0,
			on(LastSendMetric, PathRole): seconds(accepted), on(LastSendMetric, PathDirect): seconds(accepted.Add(DefaultInterval)),
		})
	})

	t.Run("P13: the maximum falls to the largest observation of the last 2 minutes", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		if err := r.probe.HoldNextReceipt(PathDirect, 62*time.Second); err != nil {
			t.Fatal(err)
		}
		at := r.tick(t)
		r.copyOf(t, r.listener.last(t, directPath))
		observed := at.Add(62 * time.Second)
		r.clock.AwaitArmedAt(t, "the release of the receipt held to 62 s", observed)
		r.moveTo(observed)
		largest := on(SendToReceiptMetric+"_max", PathDirect)
		r.expect(t, map[string]float64{largest: 62})
		r.moveTo(observed.Add(2*time.Minute - time.Nanosecond))
		r.expect(t, map[string]float64{largest: 62})
		r.moveTo(observed.Add(2 * time.Minute))
		r.expect(t, map[string]float64{largest: 0})
	})
}

// A receipt that reaches the probe before the listener answers the message's send, as one can
// when the listener relays the message before its answer leaves, is the message's receipt: once
// the send is answered accepted the message is complete, observed at its age then, and it is never
// overdue. The control is a probe that drops such a receipt: the message stays awaited, and is
// overdue once 60 s have passed.
func TestAReceiptBeforeItsSendIsAnsweredCompletesTheMessage(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	words := make(chan []string, 1)
	r.listener.mu.Lock()
	r.listener.during = func(path int, text string) {
		if path == directPath {
			words <- r.deliver(t, text)
		}
	}
	r.listener.mu.Unlock()
	at := r.tick(t)
	if got := <-words; !slices.Equal(got, []string{bus.RelayReplyReceived, bus.RelayReplyDone}) {
		t.Fatalf("the probe answered the frame that came before the send's answer %v, want received, then done", got)
	}
	r.expect(t, map[string]float64{
		on(SendToReceiptMetric+"_count", PathDirect): 1, on(SendToReceiptMetric+"_sum", PathDirect): 0,
		on(OldestUnreceivedMetric, PathDirect): 0, on(LastSendMetric, PathDirect): seconds(at),
	})
	r.listener.mu.Lock()
	r.listener.during = nil
	r.listener.mu.Unlock()
	r.moveTo(at.Add(DefaultReceiptBound))
	r.expect(t, map[string]float64{on(OverdueTotalMetric, PathDirect): 0, on(OverdueMetric, PathDirect): 0})
	if lines := r.out.Lines(`"event":"receipt"`); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, r.probe.messageID(directPath, 1)) {
		t.Fatalf("the probe wrote receipt lines %q, want one, of its first direct message", lines)
	}
}

// ReleaseRole is also called after a successful release. If that second HTTP call fails,
// the heartbeat must keep registering both sessions without reclaiming the released role.
func TestAFailedSecondRoleReleaseDoesNotMakeTheHeartbeatClaim(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	r.probe.registerAll(testwait.Context(t))
	if err := r.probe.ReleaseRole(); err != nil {
		t.Fatal(err)
	}
	r.listener.mu.Lock()
	r.listener.releaseStatus = http.StatusServiceUnavailable
	r.listener.mu.Unlock()
	if err := r.probe.ReleaseRole(); err == nil {
		t.Fatal("the second release succeeded despite the listener's 503")
	}
	r.probe.registerAll(testwait.Context(t))
	r.listener.mu.Lock()
	registrations, claims, releases := len(r.listener.registrations), len(r.listener.claims), len(r.listener.released)
	r.listener.mu.Unlock()
	if registrations != 4 || claims != 1 || releases != 2 {
		t.Fatalf("two heartbeats and two releases sent %d registrations, %d claims and %d releases; want 4, 1 and 2", registrations, claims, releases)
	}
	if err := r.probe.ClaimRole(); err != nil {
		t.Fatal(err)
	}
	r.listener.mu.Lock()
	defer r.listener.mu.Unlock()
	if len(r.listener.claims) != 2 {
		t.Fatalf("ClaimRole sent %d claims in total, want the initial and the explicit claim", len(r.listener.claims))
	}
}

// A session whose registration the listener refuses registers again at a retry of its own, 20 to
// 40 s later, and again after each retry refused; a registration of it that lands, from whichever
// pass, drops its pending retry. The listener refuses both sessions at the start, as one whose /v1
// gate is still closed does, then the holder's first retry, then the holder alone at a later
// heartbeat. Each retry is captured as the probe arms it, and fired here.
func TestARefusedRegistrationRegistersAgainAtARetryOfItsSession(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	type retry struct {
		delay time.Duration
		fire  func()
	}
	var armed []retry
	r.probe.afterRetry = func(delay time.Duration, fire func()) { armed = append(armed, retry{delay, fire}) }
	ctx := testwait.Context(t)
	expect := func(step string, holder, sender, claims, retries, ready int) {
		t.Helper()
		registered := map[string]int{}
		r.listener.mu.Lock()
		for _, request := range r.listener.registrations {
			registered[request.SessionID]++
		}
		claimed := len(r.listener.claims)
		r.listener.mu.Unlock()
		readied := strings.Count(r.out.Lines(`"event":"ready"`), "\n")
		if registered[stateSession] != holder || registered[stateSender] != sender || len(registered) > 2 || claimed != claims || len(armed) != retries || readied != ready {
			t.Fatalf("%s: the probe registered %v, claimed %d times, armed %d retries and wrote %d ready lines; want %s %d, %s %d, %d, %d and %d",
				step, registered, claimed, len(armed), readied, stateSession, holder, stateSender, sender, claims, retries, ready)
		}
		for i, each := range armed {
			if each.delay < retryMin || each.delay > retryMax {
				t.Fatalf("%s: retry %d was armed for %s, want between %s and %s", step, i, each.delay, retryMin, retryMax)
			}
		}
	}

	r.listener.refuseRegistrations(2)
	r.probe.registerAll(ctx)
	expect("the start pass refused for both sessions", 1, 1, 0, 2, 0)
	holderRetry, senderRetry := armed[0], armed[1]

	r.listener.refuseRegistrations(1)
	holderRetry.fire()
	expect("the holder's retry refused", 2, 1, 0, 3, 0)

	senderRetry.fire()
	expect("the sender's retry", 2, 2, 0, 3, 0)

	armed[2].fire()
	expect("the holder's second retry", 3, 2, 1, 3, 1)

	r.listener.refuseRegistrations(1)
	r.probe.registerAll(ctx)
	expect("a heartbeat that refused the holder", 4, 3, 1, 4, 1)
	r.probe.registerAll(ctx)
	expect("the next heartbeat", 5, 4, 1, 4, 1)
	armed[3].fire()
	expect("the holder's retry after the heartbeat that registered it", 5, 4, 1, 4, 1)
}

// A role claim the listener refuses after the holder's registration landed is made again at the
// holder's retry, 20 to 40 s later, the retry a registration that did not land arms, and again
// after each retry whose claim is refused, until one lands, which leaves no retry pending. A claim
// the listener then loses is read back at the next heartbeat, found missing (404) and claimed
// again in that pass, and a heartbeat while the claim stands reads it back and claims nothing.
// Each retry is captured as the probe arms it, and fired here.
func TestARefusedOrLostRoleClaimIsClaimedAgain(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	type retry struct {
		delay time.Duration
		fire  func()
	}
	var armed []retry
	r.probe.afterRetry = func(delay time.Duration, fire func()) { armed = append(armed, retry{delay, fire}) }
	ctx := testwait.Context(t)
	expect := func(step string, claims, lookups, retries, ready int, holderPending bool) {
		t.Helper()
		r.listener.mu.Lock()
		claimed, looked := len(r.listener.claims), r.listener.lookups
		r.listener.mu.Unlock()
		r.probe.mu.Lock()
		holderRetry, senderRetry := r.probe.holderRegistration.retry, r.probe.senderRegistration.retry
		r.probe.mu.Unlock()
		readied := strings.Count(r.out.Lines(`"event":"ready"`), "\n")
		if claimed != claims || looked != lookups || len(armed) != retries || readied != ready || (holderRetry != 0) != holderPending || senderRetry != 0 {
			t.Fatalf("%s: the probe claimed %d times, read the claim back %d times, armed %d retries, wrote %d ready lines and holds the holder's retry %d and the sender's %d; want %d, %d, %d, %d, a holder's retry pending %t and no sender's",
				step, claimed, looked, len(armed), readied, holderRetry, senderRetry, claims, lookups, retries, ready, holderPending)
		}
		for i, each := range armed {
			if each.delay < retryMin || each.delay > retryMax {
				t.Fatalf("%s: retry %d was armed for %s, want between %s and %s", step, i, each.delay, retryMin, retryMax)
			}
		}
	}

	r.listener.refuseClaims(1)
	r.probe.registerAll(ctx)
	expect("the start pass whose claim was refused", 1, 0, 1, 0, true)

	r.listener.refuseClaims(1)
	armed[0].fire()
	expect("the holder's retry whose claim was refused", 2, 0, 2, 0, true)

	armed[1].fire()
	expect("the holder's retry whose claim landed", 3, 0, 2, 1, false)

	r.listener.dropClaim()
	r.probe.registerAll(ctx)
	expect("a heartbeat after the listener lost the claim", 4, 1, 2, 1, false)

	r.probe.registerAll(ctx)
	expect("a heartbeat while the claim stands", 4, 2, 2, 1, false)
}

type receiptMetricWriter func([]byte) (int, error)

func (w receiptMetricWriter) Write(raw []byte) (int, error) { return w(raw) }

// A receipt line is the consumer's barrier for scraping the final path metrics. Read them
// inside the stdout write, while complete still holds the probe lock, so a publication after
// the write cannot accidentally pass. Cover both sides of the bound and a pending send answer.
func TestAReceiptLineFollowsItsFinalMetricPublication(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		age     time.Duration
		early   bool
		overdue float64
	}{
		{"received at 58 seconds", 58 * time.Second, false, 0},
		{"received at 62 seconds", 62 * time.Second, false, 1},
		{"received before the send answer", 58 * time.Second, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStateRig(t)
			r.probe.PauseSends(true)
			message, text := r.probe.issue(directPath)
			snapshots := make(chan string, 1)
			r.probe.out.w = receiptMetricWriter(func(raw []byte) (int, error) {
				if strings.Contains(string(raw), `"event":"receipt"`) {
					snapshots <- string(r.probe.registry.Text(OldestUnreceivedMetric, OverdueMetric, OverdueTotalMetric, SendToReceiptMetric))
				}
				return r.out.Write(raw)
			})
			if !row.early {
				r.probe.answered(message, ResultAccepted, http.StatusOK, "")
			}
			r.clock.Set(message.sentAt.Add(row.age))
			r.deliver(t, text)
			if row.early {
				select {
				case <-snapshots:
					t.Fatal("a receipt line was written before its send was accepted")
				default:
				}
				r.probe.answered(message, ResultAccepted, http.StatusOK, "")
			}
			body := testwait.Receive(t, "the receipt line's metric snapshot", snapshots)
			for series, want := range map[string]float64{
				on(OldestUnreceivedMetric, PathDirect): 0, on(OverdueMetric, PathDirect): 0,
				on(OverdueTotalMetric, PathDirect):         row.overdue,
				on(SendToReceiptMetric+"_sum", PathDirect): row.age.Seconds(), on(SendToReceiptMetric+"_count", PathDirect): 1,
			} {
				if got, ok := bodySeriesValue(body, series); !ok || got != want {
					t.Errorf("at the receipt line %s reads %g (%t), want %g:\n%s", series, got, ok, want, body)
				}
			}
		})
	}
}

// A path's last send is its newest accepted send, whatever order the listener answers in: of two
// direct sends made a second apart on the probe's clock, the newer accepted while the older still
// waits for its answer, the older's acceptance after it leaves the last send at the newer's moment,
// and both count accepted. The probe makes them as its interval does, one send of the path each;
// a send's answer can come after the next interval's when the interval is shorter than a request's
// bound.
func TestTheLastSendIsTheNewestAcceptedSendWhateverOrderTheAnswersCome(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls int
	r.listener.mu.Lock()
	r.listener.during = func(path int, _ string) {
		r.listener.mu.Lock()
		calls++
		first := calls == 1
		r.listener.mu.Unlock()
		if path == directPath && first {
			close(entered)
			<-release
		}
	}
	r.listener.mu.Unlock()

	older := stateStart.Add(time.Second)
	r.clock.Set(older)
	olderAnswered := make(chan struct{})
	go func() {
		defer close(olderAnswered)
		r.probe.send(directPath)
	}()
	testwait.Receive(t, "the older send's request at the listener", entered)
	newer := stateStart.Add(2 * time.Second)
	r.clock.Set(newer)
	r.probe.send(directPath)
	r.expect(t, map[string]float64{on(LastSendMetric, PathDirect): seconds(newer)})
	close(release)
	testwait.Receive(t, "the older send's answer", olderAnswered)
	r.expect(t, map[string]float64{
		on(LastSendMetric, PathDirect): seconds(newer), `envoy_probe_sends_total{path="direct",result="accepted"}`: 2,
	})
}

// The probe takes the listener's own answer to a send, and follows no redirect: a send the
// listener answers with a redirect to a route that would answer 200 is no accepted send, the path's
// last send stays where it was, and the redirect's target is sent nothing, the session's bearer
// least of all. The control is net/http's default client, which follows the redirect, carries the
// token file's bearer the probe's transport sets on each request to the target, and takes its
// 200.
func TestARedirectedSendIsNotAcceptedAndCarriesNoCredential(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	var mu sync.Mutex
	var reached []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		reached = append(reached, req.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(target.Close)
	r.listener.mu.Lock()
	r.listener.redirect[directPath] = target.URL + "/elsewhere"
	r.listener.mu.Unlock()
	r.tick(t)
	r.expect(t, map[string]float64{
		`envoy_probe_sends_total{path="direct",result="accepted"}`: 0, `envoy_probe_sends_total{path="direct",result="failed"}`: 1,
		on(LastSendMetric, PathDirect): 0, on(OldestUnreceivedMetric, PathDirect): 0,
		`envoy_probe_sends_total{path="role",result="accepted"}`: 1,
	})
	if line := r.out.Lines(`"event":"send","path":"direct"`); !strings.Contains(line, `"status":307`) {
		t.Fatalf("the redirected send wrote %q, want the redirect's status", line)
	}
	sentTo := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reached)
	}
	if got := sentTo(); len(got) != 0 {
		t.Fatalf("the redirect's target was sent %d requests, carrying %q", len(got), got)
	}

	followed := &http.Client{Transport: r.probe.senderHTTP.Transport}
	response, err := followed.Post(r.listener.server.URL+sendRoute, "application/json", strings.NewReader(`{"target_session":"`+stateSession+`","source_session":"`+stateSender+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if got := sentTo(); response.StatusCode != http.StatusOK || len(got) != 1 || got[0] == "" {
		t.Fatalf("the control client that follows redirects answered %d and its target saw %q, want 200 and the bearer", response.StatusCode, got)
	}
}

// The numbers of the received messages are kept as ranges, joined as the gaps between them fill:
// a run of receipts in order is one range, however long, and a number received out of order joins
// its neighbours, so a message's completion leaves no entry of its own behind.
func TestReceivedNumbersAreKeptAsJoinedRanges(t *testing.T) {
	t.Parallel()
	var received idRanges
	for n := uint64(1); n <= 1000; n++ {
		received.add(n)
	}
	if len(received) != 1 || received[0] != [2]uint64{1, 1000} {
		t.Fatalf("a thousand receipts in order are kept as %v, want one range", received)
	}
	received.add(1003)
	received.add(1005)
	received.add(1004)
	received.add(1004)
	if !slices.Equal(received, idRanges{{1, 1000}, {1003, 1005}}) {
		t.Fatalf("the ranges are %v, want 1-1000 and 1003-1005", received)
	}
	for _, n := range []uint64{1001, 1002, 1006, 0} {
		if received.contains(n) {
			t.Errorf("the ranges %v hold %d", received, n)
		}
	}
	received.add(1001)
	received.add(1002)
	if !slices.Equal(received, idRanges{{1, 1005}}) || !received.contains(1002) {
		t.Fatalf("the ranges are %v once the gap filled, want 1-1005", received)
	}
}

// Every series the probe serves takes each of its labels from a fixed list that holds other, and
// those are all the series it serves.
func TestEveryProbeSeriesTakesItsLabelsFromAFixedList(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	newSeries(registry, clock.Real())
	names := []string{LastSendMetric, OldestUnreceivedMetric, OverdueTotalMetric, OverdueMetric, SendToReceiptMetric, SendToReceiptMetric + "_max", SendsMetric, DuplicatesMetric}
	rows := make([]metricstest.Row, 0, len(names))
	for _, name := range names {
		rows = append(rows, metricstest.Row{Name: name})
	}
	if err := metricstest.CheckLabels(registry, rows...); err != nil {
		t.Fatal(err)
	}
	var served []string
	for _, series := range registry.Series() {
		served = append(served, series.Name)
	}
	if slices.Sort(served); !slices.Equal(served, slices.Sorted(slices.Values(names))) {
		t.Fatalf("the probe serves %v, want exactly %v", served, names)
	}
}

// The probe's send-to-receipt histogram carries its maximum gauge.
func TestEveryProbeHistogramHasItsMaxGauge(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	newSeries(registry, clock.Real())
	if err := metricstest.CheckMaxGauges(registry, SendToReceiptMetric); err != nil {
		t.Fatal(err)
	}
}
