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
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/metrics/metricstest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roundtrip"
)

var stateStart = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

const stateSender = "ses_probe_state_sender"

type stubListener struct {
	server *httptest.Server

	mu       sync.Mutex
	status   int
	redirect string
	texts    []string
	during   func(text string)
}

func newStubListener(t *testing.T) *stubListener {
	t.Helper()
	stub := &stubListener{status: http.StatusOK}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != sendRoute {
			http.Error(w, "no such route on the stub", http.StatusNotFound)
			return
		}
		var body listenerwire.SendRequest
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.SourceSession != stateSender || body.TargetSession != nativeID {
			http.Error(w, "not the probe's send", http.StatusBadRequest)
			return
		}
		stub.mu.Lock()
		stub.texts = append(stub.texts, body.Message)
		status, redirect, during := stub.status, stub.redirect, stub.during
		stub.mu.Unlock()
		if during != nil {
			during(body.Message)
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

func (s *stubListener) set(change func(s *stubListener)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

func (s *stubListener) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.texts)
}

func (s *stubListener) last(t *testing.T) string {
	t.Helper()
	texts := s.sent()
	if len(texts) == 0 {
		t.Fatal("the probe sent nothing")
	}
	return texts[len(texts)-1]
}

type bearing struct{ base http.RoundTripper }

func (b bearing) RoundTrip(r *http.Request) (*http.Response, error) {
	presented := r.Clone(r.Context())
	presented.Header.Set("Authorization", "Bearer a-token-the-stub-reads-not")
	return b.base.RoundTrip(presented)
}

func brokerClient(t *testing.T, broker http.Handler) *cipherclient.Client {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("an identity the stubs read not\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New("http://broker.example"), Key: key, Subject: cipherclient.NewProjectedToken(token), Session: nativeID,
		NoLauncherCredential: true, Paths: []string{MailPathNative}, HTTP: &http.Client{Transport: roundtrip.Handler(broker)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

type stateRig struct {
	clock    *clocktest.Fake
	listener *stubListener
	probe    *Probe
	out      *logtest.Buffer
	sends    int
}

func newStateRig(t *testing.T) *stateRig {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return newStateRigOn(t, newStubListener(t), transport, brokerClient(t, http.NotFoundHandler()), slog.New(slog.DiscardHandler))
}

func newStateRigOn(t *testing.T, stub *stubListener, transport http.RoundTripper, client *cipherclient.Client, log *slog.Logger) *stateRig {
	t.Helper()
	fake := clocktest.New(stateStart)
	out := &logtest.Buffer{}
	p := newProbe(Settings{
		ListenerURL: stub.server.URL, NATSURLs: []string{"nats://127.0.0.1:4222"}, SenderID: stateSender,
		Interval: DefaultInterval, ReceiptBound: DefaultReceiptBound, MetricsAddr: "127.0.0.1:0", NativeSessionID: nativeID,
	}, Deps{Clock: fake, Lookup: noProxy, Stdout: out, Log: log, Getenv: func(name string) string {
		return map[string]string{"ENVOY_MACHINE_ID": "machine-1", "ENVOY_MACHINE_LABEL": " probe host "}[name]
	}}, bearing{transport}, client)
	p.startSending()
	t.Cleanup(p.stop)
	return &stateRig{clock: fake, listener: stub, probe: p, out: out}
}

func (r *stateRig) tick(t *testing.T) time.Time {
	t.Helper()
	r.sends++
	at := stateStart.Add(time.Duration(r.sends) * DefaultInterval)
	r.clock.AwaitArmedAt(t, "the probe's next send", at)
	r.clock.Set(at)
	return at
}

func (r *stateRig) moveTo(at time.Time) {
	for next := stateStart.Add(time.Duration(r.sends+1) * DefaultInterval); !next.After(at); next = next.Add(DefaultInterval) {
		r.sends++
	}
	r.clock.Set(at)
}

func stateFrame(t *testing.T, text string, seq int) []byte {
	t.Helper()
	raw, err := json.Marshal(listenerwire.Envelope{
		EventID: "evt-" + strconv.Itoa(seq), Source: "agent", SourceEventID: "src", SourceSession: stateSender,
		Topic: "notifications.agent." + nativeID, DedupeKey: "dedupe", IssuedAt: 1, PayloadSummary: text, TraceID: "trace",
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (r *stateRig) deliver(t *testing.T, text string) (confirmed *atomic.Int32) {
	t.Helper()
	confirmed = &atomic.Int32{}
	r.probe.handleFrame(frame{data: stateFrame(t, text, r.sends), done: func() { confirmed.Add(1) }})
	return confirmed
}

func (r *stateRig) value(t *testing.T, series string) float64 {
	t.Helper()
	name, _, _ := strings.Cut(series, "{")
	histogram := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(name, "_bucket"), "_sum"), "_count")
	text := string(r.probe.registry.Text(name, histogram))
	if value, ok := bodySeriesValue(text, series); ok {
		return value
	}
	t.Fatalf("%s is not served:\n%s", series, text)
	return 0
}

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

func on(name, path string) string { return name + `{path="` + path + `"}` }

func seconds(at time.Time) float64 { return float64(at.Unix()) }

func TestTheProbeStateTable(t *testing.T) {
	t.Parallel()

	t.Run("P0: started, nothing sent, the last send is the probe's start and the rest is 0", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		r.expect(t, map[string]float64{
			on(OverdueTotalMetric, PathNativeSession): 0, on(OverdueMetric, PathNativeSession): 0,
			on(OldestUnreceivedMetric, PathNativeSession): 0, on(LastSendMetric, PathNativeSession): seconds(stateStart),
		})
	})

	t.Run("P1: a receipt 5 s after the send is observed at 5 s and counts no overdue", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		at := r.tick(t)
		r.moveTo(at.Add(5 * time.Second))
		if confirmed := r.deliver(t, r.listener.last(t)).Load(); confirmed != 1 {
			t.Fatalf("the probe confirmed the message %d times, want once", confirmed)
		}
		r.expect(t, map[string]float64{
			on(SendToReceiptMetric+"_sum", PathNativeSession): 5, on(SendToReceiptMetric+"_count", PathNativeSession): 1,
			on(OverdueTotalMetric, PathNativeSession): 0, on(OverdueMetric, PathNativeSession): 0, on(OldestUnreceivedMetric, PathNativeSession): 0,
			on(LastSendMetric, PathNativeSession): seconds(at),
		})
	})

	t.Run("P2, P3, P4: a message unreceived until t+62 s is overdue from t+60 s, once", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		at := r.tick(t)
		first := r.listener.last(t)

		r.moveTo(at.Add(59900 * time.Millisecond))
		r.expect(t, map[string]float64{
			on(OverdueTotalMetric, PathNativeSession): 0, on(OverdueMetric, PathNativeSession): 0, on(OldestUnreceivedMetric, PathNativeSession): seconds(at),
		})

		r.moveTo(at.Add(60 * time.Second))
		r.expect(t, map[string]float64{on(OverdueTotalMetric, PathNativeSession): 1, on(OverdueMetric, PathNativeSession): 1})

		r.moveTo(at.Add(62 * time.Second))
		if confirmed := r.deliver(t, first).Load(); confirmed != 1 {
			t.Fatalf("the probe confirmed the late message %d times, want once", confirmed)
		}
		r.expect(t, map[string]float64{
			on(OverdueTotalMetric, PathNativeSession): 1, on(OverdueMetric, PathNativeSession): 0,
			on(SendToReceiptMetric+"_sum", PathNativeSession): 62, on(SendToReceiptMetric+"_count", PathNativeSession): 1,
		})
	})

	t.Run("P5: a receipt held 58 s confirms its newest copy at the release and counts no overdue", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		if err := r.probe.HoldNextReceipt(PathNativeSession, 58*time.Second); err != nil {
			t.Fatal(err)
		}
		at := r.tick(t)
		text := r.listener.last(t)
		first, newest := r.deliver(t, text), r.deliver(t, text)
		if first.Load() != 0 || newest.Load() != 0 {
			t.Fatalf("the probe confirmed a held message: %d, %d", first.Load(), newest.Load())
		}
		r.clock.AwaitArmedAt(t, "the release of the receipt held to 58 s", at.Add(58*time.Second))
		r.moveTo(at.Add(58 * time.Second))
		if first.Load() != 0 || newest.Load() != 1 {
			t.Fatalf("at the release the probe confirmed the older copy %d times and the newest %d times, want the newest alone, once", first.Load(), newest.Load())
		}
		r.expect(t, map[string]float64{
			on(SendToReceiptMetric+"_sum", PathNativeSession): 58, on(SendToReceiptMetric+"_count", PathNativeSession): 1, on(OverdueTotalMetric, PathNativeSession): 0,
		})
	})

	t.Run("P6, P7: paused sends leave the last send, and the next interval after the resume sends", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		at := r.tick(t)
		r.probe.PauseSends(true)
		r.tick(t)
		if sent := r.listener.sent(); len(sent) != 1 {
			t.Fatalf("the paused probe sent %d messages, want the 1 before the pause", len(sent))
		}
		r.expect(t, map[string]float64{on(LastSendMetric, PathNativeSession): seconds(at)})

		r.probe.PauseSends(false)
		resumed := r.tick(t)
		if sent := r.listener.sent(); len(sent) != 2 {
			t.Fatalf("the resumed probe sent %d messages at its next interval, want 2", len(sent))
		}
		r.expect(t, map[string]float64{on(LastSendMetric, PathNativeSession): seconds(resumed)})
	})

	t.Run("P9: a second copy of a received message is a duplicate and no second receipt", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		r.tick(t)
		text := r.listener.last(t)
		r.deliver(t, text)
		if confirmed := r.deliver(t, text).Load(); confirmed != 1 {
			t.Fatalf("the probe confirmed the second copy %d times, want once", confirmed)
		}
		r.expect(t, map[string]float64{on(DuplicatesMetric, PathNativeSession): 1, on(SendToReceiptMetric+"_count", PathNativeSession): 1})
	})

	t.Run("P10: a message with no probe id of this run is confirmed and counted nowhere", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		r.tick(t)
		series := func() string {
			return string(r.probe.registry.Text(OverdueTotalMetric, OverdueMetric, OldestUnreceivedMetric, SendToReceiptMetric, SendsMetric, DuplicatesMetric, LastSendMetric))
		}
		before := series()
		for name, text := range map[string]string{
			"a message of no probe":                      "a message a person sent",
			"a message of another run of the probe":      messagePrefix + " otherrun-native_session-1 " + stateStart.Format(time.RFC3339Nano),
			"a message of this run the probe never sent": messagePrefix + " " + r.probe.messageID(nativeSessionPath, 99) + " " + stateStart.Format(time.RFC3339Nano),
			"a message of this run on no path":           messagePrefix + " " + r.probe.run + "-direct-1 " + stateStart.Format(time.RFC3339Nano),
		} {
			if confirmed := r.deliver(t, text).Load(); confirmed != 1 {
				t.Errorf("%s: the probe confirmed it %d times, want once", name, confirmed)
			}
		}
		if after := series(); after != before {
			t.Fatalf("the foreign messages changed the probe's series:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})

	t.Run("P12: a refused send counts refused and leaves the last send at the last accepted one", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		accepted := r.tick(t)
		r.listener.set(func(s *stubListener) { s.status = http.StatusForbidden })
		r.tick(t)
		r.expect(t, map[string]float64{
			SendsMetric + `{path="native_session",result="refused"}`: 1, SendsMetric + `{path="native_session",result="accepted"}`: 1,
			SendsMetric + `{path="native_session",result="failed"}`: 0, on(LastSendMetric, PathNativeSession): seconds(accepted),
		})
	})

	t.Run("P13: the maximum falls to the largest observation of the last 2 minutes", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		if err := r.probe.HoldNextReceipt(PathNativeSession, 62*time.Second); err != nil {
			t.Fatal(err)
		}
		at := r.tick(t)
		r.deliver(t, r.listener.last(t))
		observed := at.Add(62 * time.Second)
		r.clock.AwaitArmedAt(t, "the release of the receipt held to 62 s", observed)
		r.moveTo(observed)
		largest := on(SendToReceiptMetric+"_max", PathNativeSession)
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
	confirmed := make(chan int32, 1)
	r.listener.set(func(s *stubListener) {
		s.during = func(text string) { confirmed <- r.deliver(t, text).Load() }
	})
	at := r.tick(t)
	if got := <-confirmed; got != 1 {
		t.Fatalf("the probe confirmed the message that came before the send's answer %d times, want once", got)
	}
	r.expect(t, map[string]float64{
		on(SendToReceiptMetric+"_count", PathNativeSession): 1, on(SendToReceiptMetric+"_sum", PathNativeSession): 0,
		on(OldestUnreceivedMetric, PathNativeSession): 0, on(LastSendMetric, PathNativeSession): seconds(at),
	})
	r.listener.set(func(s *stubListener) { s.during = nil })
	r.moveTo(at.Add(DefaultReceiptBound))
	r.expect(t, map[string]float64{on(OverdueTotalMetric, PathNativeSession): 0, on(OverdueMetric, PathNativeSession): 0})
	if lines := r.out.Lines(`"event":"receipt"`); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, r.probe.messageID(nativeSessionPath, 1)) {
		t.Fatalf("the probe wrote receipt lines %q, want one, of its first message", lines)
	}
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
			message, text := r.probe.issue(nativeSessionPath)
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
				on(OldestUnreceivedMetric, PathNativeSession): 0, on(OverdueMetric, PathNativeSession): 0,
				on(OverdueTotalMetric, PathNativeSession):         row.overdue,
				on(SendToReceiptMetric+"_sum", PathNativeSession): row.age.Seconds(), on(SendToReceiptMetric+"_count", PathNativeSession): 1,
			} {
				if got, ok := bodySeriesValue(body, series); !ok || got != want {
					t.Errorf("at the receipt line %s reads %g (%t), want %g:\n%s", series, got, ok, want, body)
				}
			}
		})
	}
}

// A path's last send is its newest accepted send, whatever order the listener answers in: of two
// sends made a second apart on the probe's clock, the newer accepted while the older still
// waits for its answer, the older's acceptance after it leaves the last send at the newer's moment,
// and both count accepted. A send's answer can come after the next interval's when the interval is
// shorter than a request's bound.
func TestTheLastSendIsTheNewestAcceptedSendWhateverOrderTheAnswersCome(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	r.listener.set(func(s *stubListener) {
		s.during = func(string) {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
			}
		}
	})

	older := stateStart.Add(time.Second)
	r.clock.Set(older)
	olderAnswered := make(chan struct{})
	go func() {
		defer close(olderAnswered)
		r.probe.send()
	}()
	testwait.Receive(t, "the older send's request at the listener", entered)
	newer := stateStart.Add(2 * time.Second)
	r.clock.Set(newer)
	r.probe.send()
	r.expect(t, map[string]float64{on(LastSendMetric, PathNativeSession): seconds(newer)})
	close(release)
	testwait.Receive(t, "the older send's answer", olderAnswered)
	r.expect(t, map[string]float64{
		on(LastSendMetric, PathNativeSession): seconds(newer), SendsMetric + `{path="native_session",result="accepted"}`: 2,
	})
}

// The probe takes the listener's own answer to a send, and follows no redirect: a send the
// listener answers with a redirect to a route that would answer 200 is no accepted send, the path's
// last send stays where it was, and the redirect's target is sent nothing, the sender's credential
// least of all. The control is net/http's default client, which follows the redirect, carries the
// credential that the sender's transport sets on each request to the target, and takes its 200.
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
	r.listener.set(func(s *stubListener) { s.redirect = target.URL + "/elsewhere" })
	r.tick(t)
	r.expect(t, map[string]float64{
		SendsMetric + `{path="native_session",result="accepted"}`: 0, SendsMetric + `{path="native_session",result="failed"}`: 1,
		on(LastSendMetric, PathNativeSession): seconds(stateStart), on(OldestUnreceivedMetric, PathNativeSession): 0,
	})
	if line := r.out.Lines(`"event":"send","path":"native_session"`); !strings.Contains(line, `"status":307`) {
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

	followed := &http.Client{Transport: r.probe.sender.Transport}
	response, err := followed.Post(r.listener.server.URL+sendRoute, "application/json", strings.NewReader(`{"target_session":"`+nativeID+`","source_session":"`+stateSender+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if got := sentTo(); response.StatusCode != http.StatusOK || len(got) != 1 || got[0] == "" {
		t.Fatalf("the control client that follows redirects answered %d and its target saw %q, want 200 and the credential", response.StatusCode, got)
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

// Every series of the probe takes each of its labels from a fixed list that holds other, and those are
// all the series that it serves.
func TestEveryProbeSeriesTakesItsLabelsFromAFixedList(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	newSeries(registry, clock.Real())
	newNativeSeries(registry, func() (int64, bool) { return 0, false })
	names := []string{
		LastSendMetric, OldestUnreceivedMetric, OverdueTotalMetric, OverdueMetric, SendToReceiptMetric, SendToReceiptMetric + "_max", SendsMetric, DuplicatesMetric,
		NativeChangesMetric, NativeMissingSinceMetric, NativeHeartbeatsMetric,
	}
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
