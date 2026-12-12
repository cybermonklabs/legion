package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	liveAPIReady              = `"msg":"envoy-listener ready (NATS connected)"`
	liveAPIToken              = "jsapi-process-fixture"
	orderedResetIdleHeartbeat = 5 * time.Second
	orderedResetBound         = 30 * time.Second
)

type liveAPIRig struct {
	listener          *listenertest.Listener
	binary            string
	uri, seed, prefix string
	recorder          *jsapitap.Recorder
	prefixes          []string
}

func startLiveAPIListener(t *testing.T, binary, uri, machineID, prefix string) *listenertest.Listener {
	t.Helper()
	listener := listenertest.Start(t, listenertest.Options{
		Binary:    binary,
		NATSURL:   uri,
		MachineID: machineID,
		Token:     liveAPIToken,
		Observe:   true,
		Env:       []string{"ENVOY_INBOX_PREFIX=" + prefix},
		Holds:     []string{listenertest.BarrierAPIPeriodicBeforeWork, listenertest.BarrierCensusBeforeFetch},
	})
	listener.WaitForOutput(t, liveAPIReady)
	listener.Control.Await(t, 0, "startup requests to settle before measurement", func(e listenertest.Event) bool {
		return e.Barrier == listenertest.BarrierAPIStartupComplete
	})
	listener.Control.Await(t, 0, "the census's startup requests to settle", func(e listenertest.Event) bool {
		return e.Barrier == listenertest.BarrierCensusBeforeFetch
	})
	return listener
}

func (r *liveAPIRig) openWithPrefix(t *testing.T, id, uri, seed, prefix string) {
	t.Helper()
	if uri == "" {
		uri = r.uri
	}
	if prefix == "" {
		prefix = r.prefix + "_fixture." + id
	}
	r.listener.Control.API(t, listenertest.APICommand{
		Action: "open",
		Client: id,
		URL:    uri,
		Seed:   seed,
		Prefix: prefix,
	})
}

func (r *liveAPIRig) open(t *testing.T, id, uri, seed string) {
	t.Helper()
	r.openWithPrefix(t, id, uri, seed, "")
}

func (r *liveAPIRig) call(t *testing.T, id, method, stream, name string, oversized bool) listenertest.APIResult {
	t.Helper()
	call := fmt.Sprintf("%s-%s-%s-%d", id, method, name, time.Now().UnixNano())
	seq := r.listener.Control.Seq(t)
	result := r.listener.Control.API(t, listenertest.APICommand{
		Action:    "call",
		Client:    id,
		Call:      call,
		Method:    method,
		Stream:    stream,
		Name:      name,
		Oversized: oversized,
		Timeout:   "10s",
	})
	r.listener.Control.Await(t, seq, "native call "+call+" to settle", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventAPINativeCallSettled && e.Reason == call
	})
	apiProofOf(t).native(listenertest.APICommand{Action: "call", Client: id, Call: call, Method: method, Stream: stream, Name: name, Oversized: oversized, Timeout: "10s"}, result)
	return result
}

func (r *liveAPIRig) recorded(t *testing.T) map[string]uint64 {
	t.Helper()
	if err := r.recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	counts := make(map[string]uint64)
	for prefix, subjects := range r.recorder.Subjects() {
		if !slices.Contains(r.prefixes, prefix) {
			continue
		}
		for _, subject := range subjects {
			counts[bus.JetStreamAPIFamily(subject)]++
		}
	}
	return counts
}

func (r *liveAPIRig) recordedPrefix(t *testing.T, prefix string) int {
	t.Helper()
	if err := r.recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return r.recorder.Counts()[prefix]
}

type bracketedLiveCut struct {
	cut      listenertest.APICut
	bgBefore map[string]uint64
	bgAfter  map[string]uint64
}

func (r *liveAPIRig) recordedSnapshot(t *testing.T) (total map[string]uint64, bg map[string]uint64) {
	t.Helper()
	if err := r.recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	total = make(map[string]uint64)
	bg = make(map[string]uint64)
	bgPrefix := r.prefixes[0]
	for prefix, subjects := range r.recorder.Subjects() {
		if !slices.Contains(r.prefixes, prefix) {
			continue
		}
		for _, subject := range subjects {
			fam := bus.JetStreamAPIFamily(subject)
			total[fam]++
			if prefix == bgPrefix {
				bg[fam]++
			}
		}
	}
	return total, bg
}

// readRecordedAPICut never returns an invalid cut. On rejection, the parser's
// partial raw answer counts can also diagnose a recorder inequality; they are
// not used as complete endpoint evidence or to compute an interval.
func readRecordedAPICut(t *testing.T, body string, recorded map[string]uint64) listenertest.APICut {
	t.Helper()
	cut, err := listenertest.ReadAPICut(body)
	if err != nil {
		problems := []string{fmt.Sprintf("incomplete JetStream API cut: %v", err)}
		for family, total := range cut.Families {
			if total.R > recorded[family] {
				problems = append(problems, fmt.Sprintf("%s answers exceed recorder requests: %d > %d", family, total.R, recorded[family]))
			}
		}
		t.Fatalf("%s", strings.Join(problems, "; "))
	}
	return cut
}

func (r *liveAPIRig) cutBracketed(t *testing.T) bracketedLiveCut {
	t.Helper()
	before, bgBefore := r.recordedSnapshot(t)
	body := r.listener.Metrics(t)
	after, bgAfter := r.recordedSnapshot(t)
	apiProofOf(t).cut(r.listener.URL, before, after, bgBefore, bgAfter)
	cut := readRecordedAPICut(t, body, after)
	for family, total := range cut.Families {
		if total.R > after[family] || before[family] > total.A-total.F {
			t.Fatalf("%s: answers %d <= recorder [%d,%d] <= A-F %d failed", family, total.R, before[family], after[family], total.A-total.F)
		}
	}
	return bracketedLiveCut{cut: cut, bgBefore: bgBefore, bgAfter: bgAfter}
}

func (r *liveAPIRig) cut(t *testing.T) listenertest.APICut {
	t.Helper()
	return r.cutBracketed(t).cut
}

func requireLiveAPIBounds(t *testing.T, opening, closing listenertest.APICut, accepted map[string]uint64) {
	t.Helper()
	bounds, err := listenertest.APIInterval(opening, closing)
	if err != nil {
		t.Fatalf("incomplete API interval: %v", err)
	}
	for family, b := range bounds {
		s := accepted[family]
		if s < b.Lower || s > b.Upper {
			t.Fatalf("%s: max(0,dR-B0)=%d <= accepted S=%d <= dR+B1=%d = B0+dA-dF failed: %+v", family, b.Lower, s, b.Upper, b)
		}
		if b.DA+b.DR+b.DF+b.B0+b.B1 != 0 {
			t.Logf("%s: expected/observed B0=%d B1=%d dA=%d dR=%d dF=%d; %d <= accepted S=%d <= %d",
				family, b.B0, b.B1, b.DA, b.DR, b.DF, b.Lower, s, b.Upper)
		}
	}
}

func (r *liveAPIRig) row(t *testing.T, what string, want map[string]uint64, accepted map[string]uint64, work func()) {
	t.Helper()
	apiProofOf(t).sEvidence("fixture_accepted_publish", what, accepted)
	apiProofOf(t).assertion(what + ": opening cut")
	opening := r.cutBracketed(t)
	apiProofOf(t).assertion(what + ": native actions")
	work()
	apiProofOf(t).assertion(what + ": closing cut")
	closing := r.cutBracketed(t)
	apiProofOf(t).assertion(what + ": exact delta")
	wantAll := maps.Clone(want)
	acceptedAll := maps.Clone(accepted)
	reconcileBackground(t, what, r.prefixes[0], opening, closing, wantAll, acceptedAll)
	listenertest.RequireExactAPIDelta(t, what, opening.cut, closing.cut, wantAll)
	apiProofOf(t).assertion(what + ": S bounds")
	requireLiveAPIBounds(t, opening.cut, closing.cut, acceptedAll)
	apiProofOf(t).settled()
}

// reconcileBackground accounts for concurrent listener background work observed on bgPrefix
// (the listener's own main prefix, disjoint from every fixture client prefix), bounded by
// the independent recorder bracket [bgMin, bgMax].
func reconcileBackground(t *testing.T, what, bgPrefix string, opening, closing bracketedLiveCut, want, accepted map[string]uint64) {
	t.Helper()
	delta := func(key string) uint64 {
		if closing.cut.Events[key] < opening.cut.Events[key] {
			return 0
		}
		return closing.cut.Events[key] - opening.cut.Events[key]
	}
	bgRange := func(family string) (uint64, uint64) {
		var low uint64
		if closing.bgBefore[family] > opening.bgAfter[family] {
			low = closing.bgBefore[family] - opening.bgAfter[family]
		}
		high := closing.bgAfter[family] - opening.bgBefore[family]
		return low, high
	}
	if low, high := bgRange("STREAM.INFO"); high > 0 {
		var kept uint64
		if d := delta("A STREAM.INFO raw kept_lane"); d > want["A STREAM.INFO raw kept_lane"] {
			kept = d - want["A STREAM.INFO raw kept_lane"]
		}
		var sdkBg uint64
		if d := delta("A STREAM.INFO sdk none"); d > want["A STREAM.INFO sdk none"] {
			sdkBg = d - want["A STREAM.INFO sdk none"]
		}
		totalBg := sdkBg + kept
		if totalBg >= low && totalBg <= high {
			if sdkBg > 0 {
				want["A STREAM.INFO sdk none"] += sdkBg
				want["R STREAM.INFO sdk none none"] += sdkBg
			}
			if kept > 0 {
				want["A STREAM.INFO raw kept_lane"] += kept
				want["R STREAM.INFO raw kept_lane none"] += kept
				want["O kept_lane api success none"] += kept
				if extraOp := delta("O stream_subjects api success none"); extraOp > want["O stream_subjects api success none"] && extraOp-want["O stream_subjects api success none"] <= kept {
					want["O stream_subjects api success none"] = extraOp
				}
			}
			accepted["STREAM.INFO"] += totalBg
			if totalBg > 0 {
				t.Logf("%s: separately counted background STREAM.INFO on %s (sdk=%d kept_lane=%d within recorder [%d,%d])", what, bgPrefix, sdkBg, kept, low, high)
			}
		}
	}
	if low, high := bgRange("CONSUMER.INFO"); high > 0 {
		var hcBg uint64
		if d := delta("A CONSUMER.INFO sdk none"); d > want["A CONSUMER.INFO sdk none"] {
			hcBg = d - want["A CONSUMER.INFO sdk none"]
		}
		if hcBg > 0 && hcBg >= low && hcBg <= high {
			want["A CONSUMER.INFO sdk none"] += hcBg
			want["R CONSUMER.INFO sdk none none"] += hcBg
			want["O durable api success none"] += hcBg
			accepted["CONSUMER.INFO"] += hcBg
			t.Logf("%s: separately counted %d background self-health CONSUMER.INFO on %s (within recorder [%d,%d])", what, hcBg, bgPrefix, low, high)
		}
	}
	if low, high := bgRange("CONSUMER.LIST"); high > 0 {
		var listBg uint64
		if d := delta("A CONSUMER.LIST raw session_consumers"); d > want["A CONSUMER.LIST raw session_consumers"] {
			listBg = d - want["A CONSUMER.LIST raw session_consumers"]
		}
		if listBg > 0 && listBg >= low && listBg <= high {
			want["A CONSUMER.LIST raw session_consumers"] += listBg
			want["R CONSUMER.LIST raw session_consumers none"] += listBg
			want["O session_consumers api success none"] += listBg
			accepted["CONSUMER.LIST"] += listBg
			t.Logf("%s: separately counted %d background session-sweep CONSUMER.LIST on %s (within recorder [%d,%d])", what, listBg, bgPrefix, low, high)
		}
	}
}

func liveAPICounts(parts ...map[string]uint64) map[string]uint64 {
	all := make(map[string]uint64)
	for _, part := range parts {
		for key, n := range part {
			all[key] += n
		}
	}
	return all
}

func liveSDK(family, code string, n uint64) map[string]uint64 {
	return map[string]uint64{"A " + family + " sdk none": n, "R " + family + " sdk none " + code: n}
}

func liveOperation(caller, outcome, code string, n uint64) map[string]uint64 {
	return map[string]uint64{"O " + caller + " api " + outcome + " " + code: n}
}

// drainFlushRelay passes normal NATS traffic and lets respMux's drain flush finish
// before holding the final DRAINING_PUBS FlushTimeout PONG, so J5 observes native
// DRAINING_PUBS without altering nats.go's DrainTimeout.
type drainFlushRelay struct {
	addr    string
	target  string
	mu      sync.Mutex
	armed   bool
	pass    int
	release chan struct{}
	closed  bool
	ln      net.Listener
	conns   []net.Conn
}

func startDrainFlushRelay(t testing.TB, targetURL string) *drainFlushRelay {
	t.Helper()
	parsed, err := url.Parse(targetURL)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relay := &drainFlushRelay{
		addr:    ln.Addr().String(),
		target:  parsed.Host,
		release: make(chan struct{}),
		ln:      ln,
	}
	go relay.serve()
	t.Cleanup(relay.Close)
	return relay
}

func (d *drainFlushRelay) URL(baseURL string) string {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return "nats://" + d.addr
	}
	parsed.Host = d.addr
	return parsed.String()
}

func (d *drainFlushRelay) Arm(passPongs int) {
	d.mu.Lock()
	d.armed = true
	d.pass = passPongs
	d.mu.Unlock()
}

func (d *drainFlushRelay) Release() {
	d.mu.Lock()
	if d.armed {
		d.armed = false
		close(d.release)
		d.release = make(chan struct{})
	}
	d.mu.Unlock()
}

func (d *drainFlushRelay) Close() {
	d.Release()
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	conns := slices.Clone(d.conns)
	d.mu.Unlock()
	_ = d.ln.Close()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

func (d *drainFlushRelay) serve() {
	for {
		clientConn, err := d.ln.Accept()
		if err != nil {
			return
		}
		serverConn, err := net.Dial("tcp", d.target)
		if err != nil {
			_ = clientConn.Close()
			continue
		}
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			_ = clientConn.Close()
			_ = serverConn.Close()
			return
		}
		d.conns = append(d.conns, clientConn, serverConn)
		d.mu.Unlock()
		go func() {
			defer clientConn.Close()
			defer serverConn.Close()
			_, _ = io.Copy(serverConn, clientConn)
		}()
		go func() {
			defer clientConn.Close()
			defer serverConn.Close()
			reader := bufio.NewReader(serverConn)
			for {
				line, err := reader.ReadBytes('\n')
				if len(line) > 0 {
					if bytes.Equal(line, []byte("PONG\r\n")) {
						d.mu.Lock()
						armed := d.armed
						var wait chan struct{}
						if armed {
							if d.pass > 0 {
								d.pass--
							} else {
								wait = d.release
							}
						}
						d.mu.Unlock()
						if wait != nil {
							<-wait
						}
					}
					if _, werr := clientConn.Write(line); werr != nil {
						return
					}
					upper := bytes.ToUpper(line)
					if bytes.HasPrefix(upper, []byte("MSG ")) || bytes.HasPrefix(upper, []byte("HMSG ")) {
						fields := strings.Fields(string(line))
						if len(fields) >= 4 {
							if size, perr := strconv.Atoi(fields[len(fields)-1]); perr == nil && size >= 0 {
								payload := make([]byte, size+2)
								if _, rerr := io.ReadFull(reader, payload); rerr != nil {
									return
								}
								if _, werr := clientConn.Write(payload); werr != nil {
									return
								}
							}
						}
					}
				}
				if err != nil {
					return
				}
			}
		}()
	}
}

// This proof keeps SDK callbacks, raw send boundaries and repository operations
// separate, against real child processes, one recorder and private fixture state.
func TestJetStreamRequestObservationsKeepTheirSourcesAndCuts(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is required; this process proof must not skip")
	}
	startAPIProofExport(t)
	apiProofOf(t).entered()
	database := storetest.Open(t)
	seed, public := testnats.User(t)
	grant := testnats.ListenerGrant(t, "jsapi-restricted")
	grant.Publish.Deny = append(grant.Publish.Deny,
		"$JS.API.CONSUMER.INFO."+bus.Stream+".denied",
		"notifications.team.jsapi_denied",
		"$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+".denied",
	)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	const prefix = "_INBOX_jsapi_live"
	const dispatchPrefix = "_INBOX_jsapi_dispatch"
	const offPrefix = "_INBOX_jsapi_off"
	const restrictedPrefix = "_INBOX.jsapi_restricted"
	allPrefixes := []string{
		prefix, prefix + "_fixture", prefix + "_restart", prefix + "_ordered", prefix + "_ordered_gen2", restrictedPrefix,
		prefix + "_j5_draining", prefix + "_j5_max_payload", prefix + "_j5_reconnect_buffer", prefix + "_j5_validation",
		dispatchPrefix,
		offPrefix, offPrefix + "_fixture",
		offPrefix + "_j5_draining", offPrefix + "_j5_max_payload", offPrefix + "_j5_reconnect_buffer", offPrefix + "_j5_validation",
	}
	recorder := testnats.RecordJSAPI(t, server.AdminURL, allPrefixes...)
	apiProofOf(t).recorder(recorder)
	binary := listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}})
	apiProofOf(t).binary("listener", listenertest.ObservationTag, binary)
	listener := startLiveAPIListener(t, binary, server.AdminURL, "jsapi-live", prefix)
	dispatch := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: server.AdminURL,
		Env:     map[string]string{"DISPATCH_NATS_INBOX_PREFIX": dispatchPrefix},
	})
	apiProofOf(t).binary("dispatch", "normal", dispatch.Cmd.Path)
	dispatch.waitHealthy(t)
	t.Cleanup(func() {
		dispatch.Terminate(t)
		dispatch.WaitExit(t, "SIGTERM")
	})
	apiProofOf(t).assertion("setup: Dispatch readiness cut")
	dispatchBefore := make(map[string]uint64)
	if err := recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, subject := range recorder.Subjects()[dispatchPrefix] {
		dispatchBefore[bus.JetStreamAPIFamily(subject)]++
	}
	dispatchBody := string(dispatch.call(t, "GET", "/metrics", "", 200))
	if err := recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	dispatchAfter := make(map[string]uint64)
	for _, subject := range recorder.Subjects()[dispatchPrefix] {
		dispatchAfter[bus.JetStreamAPIFamily(subject)]++
	}
	apiProofOf(t).cut(dispatch.url(""), dispatchBefore, dispatchAfter, nil, nil)
	dispatchCut := readRecordedAPICut(t, dispatchBody, dispatchAfter)
	apiProofOf(t).assertion("setup: Dispatch recorder bounds")
	var dispatchTotal uint64
	for family, total := range dispatchCut.Families {
		dispatchTotal += total.A
		if total.R > dispatchAfter[family] || dispatchBefore[family] > total.A-total.F {
			t.Fatalf("Dispatch %s: answers %d <= recorder [%d,%d] <= A-F %d failed", family, total.R, dispatchBefore[family], dispatchAfter[family], total.A-total.F)
		}
	}
	apiProofOf(t).assertion("setup: Dispatch attempts at readiness")
	if dispatchTotal == 0 {
		t.Fatal("Dispatch recorded zero JetStream API attempts at readiness")
	}
	apiProofOf(t).sEvidence("recorder_requests", "setup: Dispatch zero-start bounds", dispatchAfter)
	apiProofOf(t).assertion("setup: Dispatch zero-start bounds")
	requireLiveAPIBounds(t, listenertest.APIAtStart(dispatchCut), dispatchCut, dispatchAfter)
	apiProofOf(t).assertion("setup: fixtures")

	admin := testnats.Connect(t, server.AdminURL)
	adminJS, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	const directStream = "JSAPI_DIRECT"
	if _, err := adminJS.CreateStream(testwait.Context(t), jetstream.StreamConfig{
		Name:        directStream,
		Subjects:    []string{"jsapi.direct.>"},
		Storage:     jetstream.MemoryStorage,
		AllowDirect: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := adminJS.Publish(testwait.Context(t), "jsapi.direct.errbody", []byte(`{"error":{"code":404,"err_code":10037}}`)); err != nil {
		t.Fatal(err)
	}

	r := &liveAPIRig{
		listener: listener,
		binary:   binary,
		uri:      server.AdminURL,
		seed:     seed,
		prefix:   prefix,
		recorder: recorder,
		prefixes: []string{
			prefix, prefix + "_fixture", prefix + "_ordered", prefix + "_ordered_gen2", restrictedPrefix,
			prefix + "_j5_draining", prefix + "_j5_max_payload", prefix + "_j5_reconnect_buffer", prefix + "_j5_validation",
		},
	}
	apiProofOf(t).rig(r)
	t.Cleanup(func() {
		if r.listener != nil {
			if _, exited := r.listener.ExitCode(); !exited {
				r.listener.Stopped(t)
			}
		}
	})
	r.open(t, "foreground", "", "")
	r.open(t, "concurrent", "", "")
	apiProofOf(t).settled()

	t.Run("J1/coded_answers", func(t *testing.T) {
		apiProofOf(t).entered()
		want := liveAPICounts(
			liveSDK("STREAM.INFO", "none", 1),
			liveSDK("CONSUMER.INFO", "10014", 1),
			liveSDK("DIRECT.GET", "none", 1),
			liveSDK("DIRECT.GET", "404", 1),
			map[string]uint64{
				"A CONSUMER.CREATE raw durable":       1,
				"R CONSUMER.CREATE raw durable 10149": 1,
			},
			liveOperation("stream_subjects", "success", "none", 1),
			liveOperation("durable", "coded_error", "10014", 1),
			liveOperation("durable", "coded_error", "10149", 1),
			liveOperation("kv", "success", "none", 1),
			liveOperation("kv", "coded_error", "10037", 1),
		)
		accepted := map[string]uint64{"STREAM.INFO": 1, "CONSUMER.INFO": 1, "CONSUMER.CREATE": 1, "DIRECT.GET": 2}
		seq := r.listener.Control.Seq(t)
		r.row(t, "J1 native coded answers and direct-header fixtures", want, accepted, func() {
			if got := r.call(t, "foreground", "legacy_stream_info", bus.Stream, "", false); got.Error != "" {
				t.Fatal(got.Error)
			}
			if got := r.call(t, "foreground", "legacy_consumer_info", bus.Stream, "missing", false); got.Error == "" {
				t.Fatal("missing consumer was answered successfully")
			}
			if got := r.call(t, "foreground", "raw_update_consumer", bus.Stream, "missing", false); got.Error == "" {
				t.Fatal("raw missing consumer was answered successfully")
			}
			if got := r.call(t, "foreground", "direct_get", directStream, "jsapi.direct.errbody", false); got.Error != "" {
				t.Fatalf("direct_get on stored JSON error-shaped body failed: %s", got.Error)
			}
			if got := r.call(t, "foreground", "direct_get", directStream, "jsapi.direct.missing", false); got.Error == "" {
				t.Fatal("direct_get on missing subject returned success")
			}
			r.listener.Control.Await(t, seq, "J1 operation-settled report for direct-get 10037", func(e listenertest.Event) bool {
				return e.Barrier == listenertest.BarrierAPIOperationSettled && e.API != nil && e.API.Caller == "kv" && e.API.Code == "10037"
			})
		})
		apiProofOf(t).hookReports(r.listener)
	})

	t.Run("J2/compound_and_concurrent", func(t *testing.T) {
		apiProofOf(t).entered()
		want := liveAPICounts(
			liveSDK("CONSUMER.INFO", "10014", 1),
			liveSDK("CONSUMER.CREATE", "none", 1),
			liveSDK("STREAM.INFO", "none", 1),
			liveOperation("durable", "success", "none", 1),
			liveOperation("stream_subjects", "success", "none", 1),
		)
		seq := r.listener.Control.Seq(t)
		r.row(t, "J2 lookup/create with concurrent native SDK work", want, map[string]uint64{"CONSUMER.INFO": 1, "CONSUMER.CREATE": 1, "STREAM.INFO": 1}, func() {
			var calls sync.WaitGroup
			for _, id := range []string{"foreground", "concurrent"} {
				calls.Go(func() {
					method, name := "legacy_add_consumer", "jsapi-compound"
					if id == "concurrent" {
						method, name = "legacy_stream_info", ""
					}
					if got := r.call(t, id, method, bus.Stream, name, false); got.Error != "" {
						t.Error(got.Error)
					}
				})
			}
			calls.Wait()
			r.listener.Control.Await(t, seq, "J2 compound durable operation-settled report", func(e listenertest.Event) bool {
				return e.Barrier == listenertest.BarrierAPIOperationSettled && e.API != nil && e.API.Caller == "durable" && e.API.Outcome == "success"
			})
		})
		apiProofOf(t).hookReports(r.listener)
	})

	t.Run("J3/listing_pages", func(t *testing.T) { liveAPIListingPages(t, binary) })

	t.Run("J4/permission_sets", func(t *testing.T) {
		apiProofOf(t).entered()
		r.openWithPrefix(t, "restricted", server.URL(), seed, restrictedPrefix)
		denials := len(server.PermissionViolations())
		want := liveAPICounts(
			liveSDK("STREAM.INFO", "none", 2),
			map[string]uint64{"A CONSUMER.INFO sdk none": 2},
			liveOperation("stream_subjects", "success", "none", 2),
			liveOperation("durable", "returned_error", "none", 2),
		)
		r.row(t, "J4 accepted and denied API sets", want, map[string]uint64{"STREAM.INFO": 2, "CONSUMER.INFO": 2}, func() {
			for range 2 {
				if got := r.call(t, "restricted", "legacy_stream_info", bus.Stream, "", false); got.Error != "" {
					t.Fatal(got.Error)
				}
			}
			for range 2 {
				if got := r.call(t, "restricted", "legacy_consumer_info", bus.Stream, "denied", false); got.Error == "" {
					t.Fatal("denied API request returned success")
				}
			}
			testwait.Until(t, "two native API permission violations", func() (int, bool) {
				n := len(server.PermissionViolations()) - denials
				return n, n == 2
			})
		})
		denials = len(server.PermissionViolations())
		r.row(t, "J4 denied stream publications are not API requests", map[string]uint64{"O stored_publish publish returned_error none": 2}, map[string]uint64{}, func() {
			for range 2 {
				if got := r.call(t, "restricted", "publish", bus.Stream, "notifications.team.jsapi_denied", false); got.Error == "" {
					t.Fatal("denied stream publish returned success")
				}
			}
			testwait.Until(t, "two native stream publish violations", func() (int, bool) {
				n := len(server.PermissionViolations()) - denials
				return n, n == 2
			})
		})
		denials = len(server.PermissionViolations())
		r.row(t, "J4 denied NEXT requests are not API requests", map[string]uint64{}, map[string]uint64{}, func() {
			for range 2 {
				if got := r.listener.Control.API(t, listenertest.APICommand{Action: "call", Client: "restricted", Call: fmt.Sprintf("j4-next-%d", time.Now().UnixNano()), Method: "next", Stream: bus.Stream, Name: "denied", Timeout: "1s"}); got.Error == "" {
					t.Fatal("denied NEXT returned success")
				}
			}
			testwait.Until(t, "two native NEXT permission violations", func() (int, bool) {
				n := len(server.PermissionViolations()) - denials
				return n, n == 2
			})
		})
		apiProofOf(t).hookReports(r.listener)
	})

	counted := make(map[string]liveAPINativeEvidence)
	t.Run("J5/local_refusals", func(t *testing.T) { maps.Copy(counted, r.nativeRefusals(t, true)) })
	t.Run("J6/unclear_ends", func(t *testing.T) {
		apiProofOf(t).entered()
		maps.Copy(counted, r.nativeUnclearEnds(t, true))
		apiProofOf(t).assertion("J6 no requests-in-flight series")
		requireNoInFlightBalanceSeries(t, r.listener.Metrics(t))
		apiProofOf(t).settled()
		apiProofOf(t).hookReports(r.listener)
	})
	t.Run("J5_J6/counts_off", func(t *testing.T) {
		apiProofOf(t).entered()
		offBinary := listenertest.Binary(t, listenertest.Build{
			Tags: []string{listenertest.ObservationTag},
			X:    []string{"github.com/sjawhar/envoy/internal/bus.apiObservationCountsBuild=off"},
		})
		apiProofOf(t).binary("listener", "counts_off", offBinary)
		off := &liveAPIRig{
			listener: startLiveAPIListener(t, offBinary, r.uri, "jsapi-off", offPrefix),
			binary:   offBinary,
			uri:      r.uri,
			prefix:   offPrefix,
			recorder: recorder,
			prefixes: []string{
				offPrefix, offPrefix + "_fixture",
				offPrefix + "_j5_draining", offPrefix + "_j5_max_payload", offPrefix + "_j5_reconnect_buffer", offPrefix + "_j5_validation",
			},
		}
		plain := off.nativeRefusals(t, false)
		maps.Copy(plain, off.nativeUnclearEnds(t, false))
		apiProofOf(t).countsOff(counted, plain)
		apiProofOf(t).assertion("J5_J6 counts-on/off native parity")
		if !maps.Equal(counted, plain) {
			t.Fatalf("counts-on/off native errors or recorded requests differ: counted=%v off=%v", counted, plain)
		}
		t.Logf("counts-on/off expected=%v observed=%v", counted, plain)
		apiProofOf(t).assertion("J5_J6 counts-off listener stopped")
		off.listener.Stopped(t)
		apiProofOf(t).settled()
	})

	t.Run("J7/late_answer", func(t *testing.T) { r.lateAnswer(t) })
	t.Run("J8/late_raw_refusal", func(t *testing.T) { r.lateRefusal(t) })
	parentT := t
	t.Run("J9/cuts_and_lifetimes", func(t *testing.T) {
		apiProofOf(t).entered()
		liveAPICoherentCuts(t)
		r.restart(parentT, t)
		apiProofOf(t).settled()
		apiProofOf(t).hookReports(r.listener)
	})
	t.Run("J10/every_reset_request", func(t *testing.T) { r.everyResetRequest(t, adminJS) })
}

func requireNoInFlightBalanceSeries(t *testing.T, metricsText string) {
	t.Helper()
	sawBalanceHelp := false
	for line := range strings.Lines(metricsText) {
		if strings.HasPrefix(line, "# HELP "+bus.JetStreamAPIBalanceMetric+" ") {
			sawBalanceHelp = true
			if !strings.Contains(line, "never requests in flight") {
				t.Fatalf("J6 unresolved balance HELP does not disclaim requests in flight: %s", line)
			}
			continue
		}
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		name, _, _ := strings.Cut(strings.Fields(line)[0], "{")
		lower := strings.ToLower(name)
		if strings.Contains(lower, "in_flight") || strings.Contains(lower, "inflight") {
			t.Fatalf("J6 found a requests-in-flight metric series %q: %s", name, line)
		}
	}
	if !sawBalanceHelp {
		t.Fatalf("J6 missing HELP line for %s", bus.JetStreamAPIBalanceMetric)
	}
}

// liveAPINativeEvidence compares native returned errors and server requests, not
// accounting-derived classifications, between separately linked builds.
type liveAPINativeEvidence struct {
	Error    string
	Requests int
}

func (r *liveAPIRig) nativeRefusals(t *testing.T, counted bool) map[string]liveAPINativeEvidence {
	t.Helper()
	apiProofOf(t).entered()
	evidence := make(map[string]liveAPINativeEvidence)
	for _, cause := range []string{"draining", "max_payload", "reconnect_buffer"} {
		clientPrefix := r.prefix + "_j5_" + cause
		id := "refusal-" + cause
		var proxy *testnats.Proxy
		var drainRelay *drainFlushRelay
		dialURL := r.uri
		switch cause {
		case "draining":
			drainRelay = startDrainFlushRelay(t, r.uri)
			dialURL = drainRelay.URL(r.uri)
		case "reconnect_buffer":
			proxy = testnats.StartProxy(t, r.uri)
			dialURL = proxy.URL()
		}
		apiProofOf(t).assertion("J5 " + cause + ": client setup")
		r.openWithPrefix(t, id, dialURL, "", clientPrefix)
		if cause == "draining" {
			// Pass the PONG(s) that finish draining active subscriptions (respMux), then hold
			// the final DRAINING_PUBS FlushTimeout PONG so the connection genuinely enters DRAINING_PUBS.
			subs := r.listener.Control.API(t, listenertest.APICommand{Action: "status", Client: id}).NumSubscriptions
			drainRelay.Arm(subs)
			r.listener.Control.API(t, listenertest.APICommand{Action: "drain", Client: id})
			testwait.Until(t, "the native connection to enter DRAINING_PUBS with its final flush held", func() (string, bool) {
				status := r.listener.Control.API(t, listenertest.APICommand{Action: "status", Client: id}).Status
				return status, status == "DRAINING_PUBS"
			})
		}
		if cause == "reconnect_buffer" {
			proxy.Cut()
			testwait.Until(t, "the native connection to reconnect with no reconnect buffer", func() (string, bool) {
				status := r.listener.Control.API(t, listenertest.APICommand{Action: "status", Client: id}).Status
				return status, status == "RECONNECTING"
			})
		}
		before := r.recordedPrefix(t, clientPrefix)
		for _, path := range []string{"raw", "legacy", "typed"} {
			method, family, caller := "raw_consumer_names", "CONSUMER.NAMES", "stream_subjects"
			if path == "raw" && cause == "max_payload" {
				method, family, caller = "raw_update_consumer", "CONSUMER.CREATE", "durable"
			}
			if path == "legacy" {
				method, family, caller = "legacy_add_stream", "STREAM.CREATE", "stream_subjects"
			}
			if path == "typed" {
				method, family, caller = "typed_create_stream", "STREAM.CREATE", ""
			}
			want := map[string]uint64{"A " + family + " sdk none": 1}
			if path == "raw" {
				want = map[string]uint64{
					"A " + family + " raw " + caller:           1,
					"F " + family + " " + caller + " " + cause: 1,
				}
			}
			if caller != "" {
				maps.Copy(want, liveOperation(caller, "returned_error", "none", 1))
			}
			var result listenertest.APIResult
			work := func() { result = r.call(t, id, method, "JSAPI_REFUSAL", "missing", cause == "max_payload") }
			if counted {
				r.row(t, "J5 "+cause+" "+path, want, map[string]uint64{}, work)
			} else {
				apiProofOf(t).assertion("J5 " + cause + " " + path + ": native call")
				work()
			}
			apiProofOf(t).assertion("J5 " + cause + " " + path + ": native error")
			proved := (cause == "draining" && result.Draining) ||
				(cause == "max_payload" && result.MaxPayload) ||
				(cause == "reconnect_buffer" && result.ReconnectBuffer)
			if !proved {
				t.Fatalf("J5 %s %s did not return the required native error: %+v", cause, path, result)
			}
			apiProofOf(t).assertion("J5 " + cause + " " + path + ": no request delivered")
			delta := r.recordedPrefix(t, clientPrefix) - before
			if delta != 0 {
				t.Fatalf("J5 %s %s delivered %d requests under %s, want zero", cause, path, delta, clientPrefix)
			}
			evidence[cause+"/"+path] = liveAPINativeEvidence{result.Error, delta}
		}
		apiProofOf(t).assertion("J5 " + cause + ": no deferred request")
		if drainRelay != nil {
			drainRelay.Release()
		}
		if proxy != nil {
			proxy.Restore()
			testwait.Until(t, "the refused connection to reconnect", func() (string, bool) {
				status := r.listener.Control.API(t, listenertest.APICommand{Action: "status", Client: id}).Status
				return status, status == "CONNECTED"
			})
			r.listener.Control.API(t, listenertest.APICommand{Action: "flush", Client: id})
		}
		if postDelta := r.recordedPrefix(t, clientPrefix) - before; postDelta != 0 {
			t.Fatalf("J5 %s delivered %d deferred requests after reconnect/flush under %s, want zero", cause, postDelta, clientPrefix)
		}
		r.listener.Control.API(t, listenertest.APICommand{Action: "close", Client: id})
	}
	apiProofOf(t).assertion("J5 validation: client setup")
	valPrefix := r.prefix + "_j5_validation"
	r.openWithPrefix(t, "validation", "", "", valPrefix)
	before := r.recordedPrefix(t, valPrefix)
	var result listenertest.APIResult
	work := func() { result = r.call(t, "validation", "raw_update_consumer", bus.Stream, "", false) }
	if counted {
		r.row(t, "J5 validation before the raw send", liveOperation("durable", "returned_error", "none", 1), map[string]uint64{}, work)
	} else {
		apiProofOf(t).assertion("J5 validation before the raw send: native call")
		work()
	}
	apiProofOf(t).assertion("J5 validation before the raw send: native error")
	if !strings.Contains(result.Error, nats.ErrConsumerNameRequired.Error()) {
		t.Fatalf("J5 validation returned %q, want %v", result.Error, nats.ErrConsumerNameRequired)
	}
	apiProofOf(t).assertion("J5 validation before the raw send: no request delivered")
	valDelta := r.recordedPrefix(t, valPrefix) - before
	if valDelta != 0 {
		t.Fatalf("J5 validation delivered %d requests under %s, want zero", valDelta, valPrefix)
	}
	evidence["validation"] = liveAPINativeEvidence{result.Error, valDelta}
	r.listener.Control.API(t, listenertest.APICommand{Action: "close", Client: "validation"})
	apiProofOf(t).settled()
	apiProofOf(t).hookReports(r.listener)
	return evidence
}

func (r *liveAPIRig) nativeUnclearEnds(t *testing.T, counted bool) map[string]liveAPINativeEvidence {
	t.Helper()
	apiProofOf(t).entered()
	evidence := make(map[string]liveAPINativeEvidence)
	for _, path := range []string{"legacy", "typed"} {
		for _, end := range []string{"canceled", "closed"} {
			id := "unclear-" + path + "-" + end
			apiProofOf(t).assertion("J6 " + path + " " + end + ": client setup")
			relay := testnats.StartReplyHoldRelay(t, r.uri, "$JS.API.STREAM.INFO."+bus.Stream)
			opened := make(chan struct{})
			go func() {
				defer close(opened)
				r.open(t, id, relay.URL(), "")
			}()
			testwait.Until(t, "the constructor's native stream-info answer to be held", func() (bool, bool) {
				held := relay.Held()
				return held, held
			})
			if err := relay.Release(); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the controlled native client to connect", opened)
			if end == "closed" {
				r.listener.Control.API(t, listenertest.APICommand{Action: "close", Client: id})
			}
			method := path + "_stream_info"
			want := map[string]uint64{"A STREAM.INFO sdk none": 1}
			if path == "legacy" {
				maps.Copy(want, liveOperation("stream_subjects", "returned_error", "none", 1))
			}
			before := r.recordedPrefix(t, r.prefix+"_fixture")
			var result listenertest.APIResult
			work := func() {
				call := fmt.Sprintf("%s-measured-%d", id, time.Now().UnixNano())
				finished := make(chan listenertest.APIResult, 1)
				go func() {
					finished <- r.listener.Control.API(t, listenertest.APICommand{Action: "call", Client: id, Call: call, Method: method, Stream: bus.Stream})
				}()
				if end == "canceled" {
					testwait.Until(t, "the native answer to a recorded request to be held", func() (bool, bool) {
						held := relay.Held()
						return held, held
					})
					if r.recordedPrefix(t, r.prefix+"_fixture")-before != 1 {
						t.Fatal("canceling before the recorder confirmed exactly one request")
					}
					r.listener.Control.API(t, listenertest.APICommand{Action: "cancel", Call: call})
				}
				result = testwait.Receive(t, "the native unclear-end call to return", finished)
			}
			accepted := map[string]uint64{}
			if end == "canceled" {
				accepted["STREAM.INFO"] = 1
			}
			if counted {
				r.row(t, "J6 "+path+" "+end, want, accepted, work)
			} else {
				apiProofOf(t).assertion("J6 " + path + " " + end + ": native call")
				work()
			}
			apiProofOf(t).native(listenertest.APICommand{Action: "call", Client: id, Method: method, Stream: bus.Stream}, result)
			apiProofOf(t).assertion("J6 " + path + " " + end + ": native error")
			if (end == "canceled" && !result.Canceled) || (end == "closed" && !result.Closed) {
				t.Fatalf("J6 %s %s returned %+v", path, end, result)
			}
			apiProofOf(t).assertion("J6 " + path + " " + end + ": recorded requests")
			delta := r.recordedPrefix(t, r.prefix+"_fixture") - before
			wantRequests := 0
			if end == "canceled" {
				wantRequests = 1
			}
			if delta != wantRequests {
				t.Fatalf("J6 %s %s recorded %d requests, want %d", path, end, delta, wantRequests)
			}
			apiProofOf(t).assertion("J6 " + path + " " + end + ": client closed")
			evidence[id] = liveAPINativeEvidence{result.Error, delta}
			relay.Drop()
			r.listener.Control.API(t, listenertest.APICommand{Action: "close", Client: id})
		}
	}
	apiProofOf(t).settled()
	apiProofOf(t).hookReports(r.listener)
	return evidence
}

func (r *liveAPIRig) lateAnswer(t *testing.T) {
	apiProofOf(t).entered()
	apiProofOf(t).assertion("J7 late answer accounting: parked answer accounting")
	r.open(t, "late-answer", "", "")
	hold := r.listener.Control.Arm(t, listenertest.BarrierAPIAnswerBeforeAccounting, listenertest.Selector{Family: "CONSUMER.INFO", Origin: "sdk"})
	finished := make(chan listenertest.APIResult, 1)
	seq := r.listener.Control.Seq(t)
	go func() {
		finished <- r.listener.Control.API(t, listenertest.APICommand{Action: "call", Client: "late-answer", Call: "late-answer", Method: "typed_consumer_info", Stream: bus.Stream, Name: "jsapi-compound", Timeout: "1s"})
	}()
	r.listener.Control.AwaitReached(t, seq, hold)
	// The response arrived within its 1s deadline; only accounting is parked.
	// Passing that deadline puts the opening cut beyond the request deadline.
	timer := time.NewTimer(1100 * time.Millisecond)
	<-timer.C
	apiProofOf(t).assertion("J7 late answer accounting: opening cut")
	opening := r.cutBracketed(t)
	apiProofOf(t).assertion("J7 late answer accounting: native answer")
	r.listener.Control.Release(t, hold.ID)
	if result := testwait.Receive(t, "the native SDK answer after accounting release", finished); result.Error != "" {
		t.Fatal(result.Error)
	}
	apiProofOf(t).assertion("J7 late answer accounting: closing cut")
	closing := r.cutBracketed(t)
	want := map[string]uint64{"R CONSUMER.INFO sdk none none": 1}
	accepted := map[string]uint64{}
	apiProofOf(t).sEvidence("fixture_accepted_publish", "J7 late answer accounting", accepted)
	apiProofOf(t).assertion("J7 late answer accounting: exact delta")
	reconcileBackground(t, "J7 late answer accounting", r.prefixes[0], opening, closing, want, accepted)
	listenertest.RequireExactAPIDelta(t, "J7 late answer accounting", opening.cut, closing.cut, want)
	apiProofOf(t).assertion("J7 late answer accounting: S bounds")
	requireLiveAPIBounds(t, opening.cut, closing.cut, accepted)
	apiProofOf(t).settled()
	apiProofOf(t).hookReports(r.listener)
}

func (r *liveAPIRig) lateRefusal(t *testing.T) {
	apiProofOf(t).entered()
	apiProofOf(t).assertion("J8 late raw refusal: parked refusal accounting")
	r.open(t, "late-refusal", "", "")
	hold := r.listener.Control.Arm(t, listenertest.BarrierAPIRawRefusalBeforeAccounting, listenertest.Selector{Family: "CONSUMER.CREATE", Origin: "raw", Caller: "durable"})
	finished := make(chan listenertest.APIResult, 1)
	seq := r.listener.Control.Seq(t)
	call := fmt.Sprintf("late-refusal-%d", time.Now().UnixNano())
	go func() {
		finished <- r.listener.Control.API(t, listenertest.APICommand{Action: "call", Client: "late-refusal", Call: call, Method: "raw_update_consumer", Stream: bus.Stream, Name: "missing", Oversized: true, Timeout: "10s"})
	}()
	r.listener.Control.AwaitReached(t, seq, hold)
	apiProofOf(t).assertion("J8 late raw refusal: opening cut")
	opening := r.cut(t)
	apiProofOf(t).assertion("J8 late raw refusal: native refusal")
	r.listener.Control.Release(t, hold.ID)
	if result := testwait.Receive(t, "the native proved raw refusal after accounting release", finished); !result.MaxPayload {
		t.Fatalf("J8 not a native payload refusal: %+v", result)
	}
	r.listener.Control.Await(t, seq, "J8 native refusal call settled", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventAPINativeCallSettled && e.Reason == call
	})
	apiProofOf(t).assertion("J8 late raw refusal: closing cut")
	closing := r.cut(t)
	apiProofOf(t).assertion("J8 late raw refusal: exact delta")
	listenertest.RequireExactAPIDelta(t, "J8 late raw refusal", opening, closing, liveAPICounts(
		map[string]uint64{"F CONSUMER.CREATE durable max_payload": 1},
		liveOperation("durable", "returned_error", "none", 1),
	))
	apiProofOf(t).assertion("J8 late raw refusal: interval")
	bounds, err := listenertest.APIInterval(opening, closing)
	if err != nil {
		t.Fatal(err)
	}
	b := bounds["CONSUMER.CREATE"]
	if b.B0 != 1 || b.B1 != 0 || b.DA != 0 || b.DR != 0 || b.DF != 1 || b.Upper != 0 {
		t.Fatalf("J8 expected B0=1 B1=0 dA=dR=0 dF=1 both uppers=0; observed %+v", b)
	}
	apiProofOf(t).sEvidence("fixture_accepted_publish", "J8 late raw refusal", map[string]uint64{})
	apiProofOf(t).assertion("J8 late raw refusal: S bounds")
	requireLiveAPIBounds(t, opening, closing, map[string]uint64{})
	apiProofOf(t).settled()
	apiProofOf(t).hookReports(r.listener)
}

func wallSeconds(at time.Time) float64 {
	return float64(at.Unix()) + float64(at.Nanosecond())/1e9
}

func liveAPICoherentCuts(t *testing.T) {
	process := metrics.NewProcessIdentity()
	registry := metrics.New()
	metrics.RegisterProcessLifetime(registry, process)
	bank := bus.NewJetStreamAPIBank(process)
	bank.Register(registry)
	const subject = "$JS.API.STREAM.INFO.isolated"
	var before, after [4]float64
	before[0] = wallSeconds(time.Now())
	bank.SDKAttempt(subject)
	after[0] = wallSeconds(time.Now())
	initial := string(registry.Text(listenertest.APIMetricNames...))
	normal := make(chan string, 1)
	requested := make(chan struct{})
	go func() {
		close(requested)
		normal <- string(registry.Text(listenertest.APIMetricNames...))
	}()
	<-requested
	before[1] = wallSeconds(time.Now())
	bank.SDKAttempt(subject)
	after[1] = wallSeconds(time.Now())
	before[2] = wallSeconds(time.Now())
	bank.SDKAnswer(subject, nil, nil)
	after[2] = wallSeconds(time.Now())
	before[3] = wallSeconds(time.Now())
	bank.SDKAnswer(subject, nil, nil)
	after[3] = wallSeconds(time.Now())
	final := string(registry.Text(listenertest.APIMetricNames...))
	normalBody := testwait.Receive(t, "the racing normal bank cut", normal)
	apiProofOf(t).cutText(map[string]string{"initial": initial, "normal": normalBody, "final": final}, before, after)
	apiProofOf(t).assertion("J9 coherent cuts: normal cut complete")
	cut := listenertest.MustAPICut(t, normalBody)
	end := wallSeconds(time.Now())
	apiProofOf(t).hostTime("J9 coherent cuts: end", end)
	apiProofOf(t).assertion("J9 coherent cuts: normal tuple permissible")
	tuple := cut.Families["STREAM.INFO"]
	permissible := []listenertest.APITotals{{A: 1, B: 1}, {A: 2, B: 2}, {A: 2, R: 1, B: 1}, {A: 2, R: 2}}
	index := slices.Index(permissible, tuple)
	if index < 0 {
		t.Fatalf("J9 impermissible normal tuple %+v", tuple)
	}
	apiProofOf(t).assertion("J9 coherent cuts: normal tuple time")
	lower, upper := before[0], end
	if index > 0 {
		lower = before[index]
	}
	if index < 3 {
		upper = after[index+1]
	}
	if cut.At < lower || cut.At > upper {
		t.Fatalf("J9 tuple %+v timestamp %.9f outside independently observed interval [%.9f,%.9f]", tuple, cut.At, lower, upper)
	}
	t.Logf("J9 normal expected one of %v; observed %+v at %.9f within [%.9f,%.9f]", permissible, tuple, cut.At, lower, upper)

	apiProofOf(t).assertion("J9 coherent cuts: initial and final cuts")
	old := listenertest.MustAPICut(t, initial)
	last := listenertest.MustAPICut(t, final)
	if old.Families["STREAM.INFO"] != permissible[0] || last.Families["STREAM.INFO"] != permissible[3] {
		t.Fatal("J9 completed initial/final snapshots do not establish the required update ordering")
	}
	// Both impossible torn-cut forms: old A=1 with new R=2, F=0 and B=0 or recomputed B=-1.
	for _, balance := range []int64{0, -1} {
		apiProofOf(t).assertion(fmt.Sprintf("J9 coherent cuts: mixed B=%d rejected by the interval", balance))
		mixed := last
		mixed.Families = maps.Clone(last.Families)
		total := mixed.Families["STREAM.INFO"]
		total.A = old.Families["STREAM.INFO"].A
		total.B = balance
		mixed.Families["STREAM.INFO"] = total
		if _, err := listenertest.APIInterval(listenertest.APIAtStart(mixed), mixed); err == nil {
			t.Fatalf("J9 accepted mixed tuple (A=1,R=2,F=0,B=%d) as complete", balance)
		}
		apiProofOf(t).assertion(fmt.Sprintf("J9 coherent cuts: mixed B=%d rejected by the reader", balance))
		mixedText := strings.Replace(final, `envoy_jetstream_api_attempts_total{family="STREAM.INFO",origin="sdk",caller="none"} 2`, `envoy_jetstream_api_attempts_total{family="STREAM.INFO",origin="sdk",caller="none"} 1`, 1)
		mixedText = strings.Replace(mixedText, `envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"} 0`, fmt.Sprintf(`envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"} %d`, balance), 1)
		if _, err := listenertest.ReadAPICut(mixedText); err == nil {
			t.Fatalf("J9 ReadAPICut accepted mixed Prometheus text (A=1,R=2,F=0,B=%d)", balance)
		}
	}
	apiProofOf(t).assertion("J9 coherent cuts: invalid endpoint rejected")
	// Separately inject invalid endpoint evidence (both cut_valid=0 and clamped balance).
	invalid := strings.Replace(final, `envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"} 0`, `envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"} -1`, 1)
	invalid = strings.Replace(invalid, "envoy_jetstream_api_cut_valid 1", "envoy_jetstream_api_cut_valid 0", 1)
	if _, err := listenertest.ReadAPICut(invalid); err == nil {
		t.Fatal("J9 invalid endpoint accepted after clamping")
	}
	apiProofOf(t).assertion("J9 coherent cuts: missing endpoint rejected")
	if _, err := listenertest.APIInterval(old, listenertest.APICut{}); err == nil {
		t.Fatal("J9 missing closing endpoint reported complete")
	}
	apiProofOf(t).settled()
}

func (r *liveAPIRig) restart(owner *testing.T, t *testing.T) {
	apiProofOf(t).assertion("J9 restart: old cut")
	old := r.cut(t)
	apiProofOf(t).hookReports(r.listener)
	apiProofOf(t).assertion("J9 restart: old listener stopped")
	r.listener.Stopped(t)
	before := wallSeconds(time.Now())
	apiProofOf(t).hostTime("J9 restart: host before", before)
	apiProofOf(t).assertion("J9 restart: fresh-prefix listener started")
	prefix := r.prefix + "_restart"
	r.listener = startLiveAPIListener(owner, r.binary, r.uri, "jsapi-live", prefix)
	r.prefixes = []string{prefix, r.prefix + "_ordered", r.prefix + "_ordered_gen2"}
	apiProofOf(t).assertion("J9 restart: closing cut")
	closing := listenertest.MustAPICut(t, r.listener.Metrics(t))
	apiProofOf(t).cut(r.listener.URL, nil, nil, nil, nil)
	after := wallSeconds(time.Now())
	apiProofOf(t).hostTime("J9 restart: host after", after)
	apiProofOf(t).assertion("J9 restart: new lifetime")
	if old.Lifetime == closing.Lifetime {
		t.Fatal("J9 listener restart kept its old lifetime")
	}
	apiProofOf(t).assertion("J9 restart: host clock bound")
	if !(before <= closing.Start && closing.Start <= closing.At && closing.At <= after) {
		t.Fatalf("J9 host clock bound failed: before %.9f <= start %.9f <= cut %.9f <= after %.9f", before, closing.Start, closing.At, after)
	}
	apiProofOf(t).assertion("J9 restart: lifetimes not joined")
	if _, err := listenertest.APIInterval(old, closing); err == nil {
		t.Fatal("J9 joined listener lifetimes across a restart")
	}
	apiProofOf(t).assertion("J9 restart: equal-sample lifetimes not joined")
	// Keep the actual cross-restart window above. Equal samples isolate the lifetime
	// guard so decreased startup counters cannot hide a reader that joins lifetimes.
	sameSamples := closing
	sameSamples.Lifetime, sameSamples.Start, sameSamples.At = old.Lifetime, old.Start, old.At
	if _, err := listenertest.APIInterval(sameSamples, closing); err == nil {
		t.Fatal("J9 joined distinct actual listener lifetimes with equal counter samples")
	}
	t.Logf("J9 equal-sample supplement rejected distinct actual lifetimes %v -> %v", old.Lifetime, closing.Lifetime)
	apiProofOf(t).assertion("J9 restart: fresh-prefix startup recorded")
	if err := r.recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	recorded := make(map[string]uint64)
	var totalRecorded uint64
	for _, subject := range r.recorder.Subjects()[prefix] {
		recorded[bus.JetStreamAPIFamily(subject)]++
		totalRecorded++
	}
	if totalRecorded == 0 {
		t.Fatalf("J9 fresh prefix %s recorded zero startup/background requests", prefix)
	}
	apiProofOf(t).assertion("J9 restart: fresh-prefix bounds")
	for family, total := range closing.Families {
		if total.R > recorded[family] || recorded[family] > total.A-total.F {
			t.Fatalf("J9 fresh-prefix %s bounds %d <= recorder %d <= A-F %d failed", family, total.R, recorded[family], total.A-total.F)
		}
	}
	apiProofOf(t).sEvidence("recorder_requests", "J9 restart: zero-start bounds", recorded)
	apiProofOf(t).assertion("J9 restart: zero-start bounds")
	requireLiveAPIBounds(t, listenertest.APIAtStart(closing), closing, recorded)
	t.Logf("J9 restarted lifetime expected new identity and host range [%.9f,%.9f]; observed lifetime=%v start=%.9f cut=%.9f; recorder=%v",
		before, after, closing.Lifetime, closing.Start, closing.At, recorded)
	apiProofOf(t).settled()
}

// resetWireGenerations returns the deliver subjects subscribed on the wire for each reset
// generation under inboxPrefix, excluding the request-reply wildcard and the initial subscription.
func resetWireGenerations(subs []string, inboxPrefix string) []string {
	wantPrefix := inboxPrefix + "."
	var deliverSubs []string
	for _, subject := range subs {
		if !strings.HasPrefix(subject, wantPrefix) {
			continue
		}
		if strings.ContainsAny(subject, "*>") {
			continue
		}
		deliverSubs = append(deliverSubs, subject)
	}
	if len(deliverSubs) <= 1 {
		return nil
	}
	return deliverSubs[1:]
}

// joinResetGenerations joins wire reset generations (by DeliverSubject) to RequestSent hook-return
// reports. It refuses the cut whenever any wire generation lacks a matching create hook-return or
// the required delete hook-returns are absent.
func joinResetGenerations(wireGenerations []string, hookReturned []listenertest.APIReport, requiredDeletes int) (map[string]uint64, error) {
	if len(wireGenerations) == 0 {
		return nil, fmt.Errorf("no reset generation observed on the wire")
	}
	returnedCreatesByDeliver := make(map[string]string)
	byFamily := make(map[string]uint64)
	deletes := 0
	for _, report := range hookReturned {
		switch report.Family {
		case "CONSUMER.DELETE":
			deletes++
			byFamily[report.Family]++
		case "CONSUMER.CREATE", "CONSUMER.DURABLE.CREATE":
			if report.DeliverSubject != "" {
				returnedCreatesByDeliver[report.DeliverSubject] = report.Family
			}
			byFamily[report.Family]++
		}
	}
	for _, deliverSubject := range wireGenerations {
		if _, ok := returnedCreatesByDeliver[deliverSubject]; !ok {
			return nil, fmt.Errorf("wire reset generation %q has no create hook-return report", deliverSubject)
		}
	}
	if deletes < requiredDeletes {
		return nil, fmt.Errorf("observed %d delete hook-return reports, want at least %d", deletes, requiredDeletes)
	}
	return byFamily, nil
}

func (r *liveAPIRig) runResetGenerationsCase(t *testing.T, adminJS jetstream.JetStream, clientID, clientPrefix, orderedSubject string, minGenerations int, bound time.Duration) {
	t.Helper()
	apiProofOf(t).assertion("J10 " + clientID + ": ordered consumer started")
	t.Logf("J10 %s configured real idle heartbeat=%s stated bound=%s minGenerations=%d", clientID, orderedResetIdleHeartbeat, bound, minGenerations)
	if _, err := adminJS.Publish(testwait.Context(t), orderedSubject, []byte(`{"event_id":"jsapi-ordered-seed"}`)); err != nil {
		t.Fatal(err)
	}
	proxy := testnats.StartProxy(t, r.uri)
	r.openWithPrefix(t, clientID, proxy.URL(), "", clientPrefix)
	started := r.call(t, clientID, "ordered", bus.Stream, orderedSubject, false)
	if started.Error != "" || started.Consumer == "" {
		t.Fatalf("J10 %s start ordered consumer failed: %+v", clientID, started)
	}
	t.Logf("J10 %s ordered consumer=%s subscribed and initial message drained", clientID, started.Consumer)

	apiProofOf(t).assertion("J10 " + clientID + ": opening cut")
	seq := r.listener.Control.Seq(t)
	opening := r.cutBracketed(t)
	apiProofOf(t).assertion("J10 " + clientID + ": both parked before closure")
	parkHold := r.listener.Control.Arm(t, listenertest.BarrierAPIResetRequestParked, listenertest.Selector{Origin: "sdk"})
	released := false
	t.Cleanup(func() {
		if !released {
			r.listener.Control.Release(t, parkHold.ID)
		}
	})
	// Admin delete is on the separate admin connection and is never counted as listener work or reset completion.
	if err := adminJS.DeleteConsumer(testwait.Context(t), bus.Stream, started.Consumer); err != nil {
		t.Fatalf("J10 %s admin delete ordered consumer %s: %v", clientID, started.Consumer, err)
	}

	stepCtx, cancelStep := context.WithTimeout(testwait.Context(t), bound)
	defer cancelStep()
	var parkedDeletes uint64
	parkedCreateDeliver := make(map[string]bool)
	parkedSeen := make(map[uint64]bool)
	for parkedDeletes == 0 || len(parkedCreateDeliver) < minGenerations || len(resetWireGenerations(proxy.Subscriptions(), clientPrefix)) < minGenerations {
		ev, ok := r.listener.Control.AwaitWithin(t, stepCtx, seq, fmt.Sprintf("reset delete and %d create(s) parked at closed gate", minGenerations), func(e listenertest.Event) bool {
			return e.Kind == listenertest.EventAPIResetParked && e.API != nil && !parkedSeen[e.API.CallbackID]
		})
		if !ok {
			t.Fatalf("J10 %s both-parked precondition timed out within %s: parkedDeletes=%d parkedCreates=%d wireGenerations=%v",
				clientID, bound, parkedDeletes, len(parkedCreateDeliver), resetWireGenerations(proxy.Subscriptions(), clientPrefix))
		}
		parkedSeen[ev.API.CallbackID] = true
		switch ev.API.Family {
		case "CONSUMER.DELETE":
			parkedDeletes++
		case "CONSUMER.CREATE", "CONSUMER.DURABLE.CREATE":
			key := ev.API.DeliverSubject
			if key == "" {
				key = fmt.Sprintf("id:%d", ev.API.CallbackID)
			}
			parkedCreateDeliver[key] = true
		}
	}
	t.Logf("J10 %s precondition met before connection closure: parkedDeletes=%d parkedCreates=%d wireGenerations=%v",
		clientID, parkedDeletes, len(parkedCreateDeliver), resetWireGenerations(proxy.Subscriptions(), clientPrefix))

	// Only after required delete and create(s) are confirmed parked: close client, wait for client-side EOF on proxy, then release gate.
	apiProofOf(t).assertion("J10 " + clientID + ": client closed")
	r.listener.Control.API(t, listenertest.APICommand{Action: "close", Client: clientID})
	if err := proxy.WaitClientEOF(stepCtx, 1); err != nil {
		t.Fatalf("J10 %s proxy did not observe client-side EOF within %s: %v", clientID, bound, err)
	}
	apiProofOf(t).assertion("J10 " + clientID + ": wire generations")
	wireGenerations := resetWireGenerations(proxy.Subscriptions(), clientPrefix)
	if len(wireGenerations) < minGenerations {
		t.Fatalf("J10 %s observed %d wire reset generations %v, want at least %d", clientID, len(wireGenerations), wireGenerations, minGenerations)
	}
	apiProofOf(t).assertion("J10 " + clientID + ": hook-return join")
	r.listener.Control.Release(t, parkHold.ID)
	released = true

	collect := func() (arrived map[uint64]listenertest.APIReport, returned []listenertest.APIReport, returnedIDs map[uint64]bool) {
		arrived = make(map[uint64]listenertest.APIReport)
		returnedIDs = make(map[uint64]bool)
		for _, e := range r.listener.Control.Events(t, seq) {
			if e.API == nil || e.API.CallbackID == 0 {
				continue
			}
			switch e.Kind {
			case listenertest.EventAPIResetArrived:
				arrived[e.API.CallbackID] = *e.API
			case listenertest.EventAPIResetHookReturned:
				returned = append(returned, *e.API)
				returnedIDs[e.API.CallbackID] = true
			}
		}
		return arrived, returned, returnedIDs
	}
	var byFamily map[string]uint64
	for {
		arrived, returned, returnedIDs := collect()
		joined, joinErr := joinResetGenerations(wireGenerations, returned, 1)
		if joinErr == nil && len(returnedIDs) == len(arrived) {
			byFamily = joined
			break
		}
		_, ok := r.listener.Control.AwaitWithin(t, stepCtx, seq, "every wire reset generation and arrival to report hook-return", func(e listenertest.Event) bool {
			return e.Kind == listenertest.EventAPIResetHookReturned && e.API != nil && !returnedIDs[e.API.CallbackID]
		})
		if !ok {
			t.Fatalf("J10 %s wire-to-decorator hook-return join timed out within %s: wire=%v joinErr=%v arrived=%d returned=%d",
				clientID, bound, wireGenerations, joinErr, len(arrived), len(returnedIDs))
		}
	}

	apiProofOf(t).assertion("J10 " + clientID + ": closing cut")
	closing := r.cutBracketed(t)
	apiProofOf(t).assertion("J10 " + clientID + ": nonzero delete and create counts")
	deleteCount := byFamily["CONSUMER.DELETE"]
	createCount := byFamily["CONSUMER.CREATE"] + byFamily["CONSUMER.DURABLE.CREATE"]
	if deleteCount == 0 || createCount < uint64(len(wireGenerations)) {
		t.Fatalf("J10 %s requires nonzero deletes and creates >= wire generations (%d); reconciled=%v", clientID, len(wireGenerations), byFamily)
	}
	var totalCallbacks uint64
	want := make(map[string]uint64, len(byFamily)+2)
	for family, count := range byFamily {
		want["A "+family+" sdk none"] = count
		totalCallbacks += count
	}
	accepted := map[string]uint64{}
	apiProofOf(t).sEvidence("fixture_accepted_publish", "J10 "+clientID, accepted)
	apiProofOf(t).assertion("J10 " + clientID + ": exact delta")
	reconcileBackground(t, "J10 "+clientID, r.prefixes[0], opening, closing, want, accepted)
	listenertest.RequireExactAPIDelta(t, "J10 "+clientID+" reconciled wire generations (RequestSent hook-return accounting completion, not native call return)", opening.cut, closing.cut, want)
	apiProofOf(t).assertion("J10 " + clientID + ": interval")
	bounds, err := listenertest.APIInterval(opening.cut, closing.cut)
	if err != nil {
		t.Fatalf("J10 %s incomplete interval: %v", clientID, err)
	}
	apiProofOf(t).assertion("J10 " + clientID + ": per-family balance")
	var totalDB uint64
	for family, count := range byFamily {
		b := bounds[family]
		if b.DA != count || b.DR != 0 || b.DF != 0 || b.B1-b.B0 != count {
			t.Fatalf("J10 %s %s expected dA=%d dR=0 dF=0 dB=%d; observed %+v", clientID, family, count, count, b)
		}
		totalDB += b.B1 - b.B0
	}
	apiProofOf(t).assertion("J10 " + clientID + ": total balance")
	if totalDB != totalCallbacks {
		t.Fatalf("J10 %s total balance delta %d != reconciled callbacks %d", clientID, totalDB, totalCallbacks)
	}
	apiProofOf(t).assertion("J10 " + clientID + ": S bounds")
	requireLiveAPIBounds(t, opening.cut, closing.cut, accepted)
	t.Logf("J10 %s ledger (hook-return = accounting completion, not native private call error/sub closure): wireGenerations=%v parkedDeletes=%d parkedCreates=%d reconciled=%v totalDB=%d",
		clientID, wireGenerations, parkedDeletes, len(parkedCreateDeliver), byFamily, totalDB)
	apiProofOf(t).settled()
}

func (r *liveAPIRig) everyResetRequest(t *testing.T, adminJS jetstream.JetStream) {
	apiProofOf(t).entered()
	apiProofOf(t).settled()
	t.Run("wire_join_refuses_missing_generation", func(t *testing.T) {
		apiProofOf(t).assertion("J10 wire join refuses a missing generation")
		wire := []string{"_INBOX_jsapi_live_ordered.gen1", "_INBOX_jsapi_live_ordered.gen2"}
		decorator := []listenertest.APIReport{
			{Family: "CONSUMER.DELETE", Origin: "sdk", Caller: "none", CallbackID: 1},
			{Family: "CONSUMER.CREATE", Origin: "sdk", Caller: "none", CallbackID: 2, DeliverSubject: "_INBOX_jsapi_live_ordered.gen1"},
		}
		if got, err := joinResetGenerations(wire, decorator, 1); err == nil {
			t.Fatalf("J10 wire join accepted 2 wire generations with only 1 create hook-return: %v", got)
		}
		apiProofOf(t).settled()
	})
	r.runResetGenerationsCase(t, adminJS, "ordered", r.prefix+"_ordered", "notifications.team.jsapi_ordered", 1, orderedResetBound)
	t.Run("forced_second_generation", func(t *testing.T) {
		// Hold first generation longer than one activity interval (2 * 5s = 10s) so a second native
		// generation subscribes on the wire and parks its create before Close.
		r.runResetGenerationsCase(t, adminJS, "ordered-gen2", r.prefix+"_ordered_gen2", "notifications.team.jsapi_ordered_gen2", 2, 45*time.Second)
	})
	apiProofOf(t).hookReports(r.listener)
}

func liveAPIListingPages(t *testing.T, binary string) {
	apiProofOf(t).entered()
	apiProofOf(t).settled()
	for _, failure := range []string{"success", "coded", "held"} {
		t.Run(failure, func(t *testing.T) {
			apiProofOf(t).assertion("J3 actual migration " + failure + ": setup")
			_, uri := testnats.Start(t)
			admin := testnats.Connect(t, uri)
			js, err := jetstream.New(admin)
			if err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			if _, err := js.CreateStream(ctx, jetstream.StreamConfig{
				Name:         bus.Stream,
				Subjects:     []string{"notifications.>"},
				Storage:      jetstream.FileStorage,
				MaxConsumers: 2000,
				MaxAge:       72 * time.Hour,
			}); err != nil {
				t.Fatal(err)
			}
			const consumers = 1040
			for index := range consumers {
				config := jetstream.ConsumerConfig{
					Durable:   fmt.Sprintf("jsapi-page-%04d", index),
					AckPolicy: jetstream.AckExplicitPolicy,
				}
				if index == 0 || index == consumers-1 {
					config.FilterSubject = "notifications.>"
				}
				if _, err := js.CreateConsumer(ctx, bus.Stream, config); err != nil {
					t.Fatal(err)
				}
			}
			prefix := "_INBOX_jsapi_pages_" + failure
			recorder := testnats.RecordJSAPI(t, uri, prefix)
			apiProofOf(t).recorder(recorder)
			var relay *testnats.ReplyHoldRelay
			clientURL := uri
			if failure == "held" {
				relay = testnats.StartReplyHoldRelay(t, uri, bus.StreamConsumerNamesSubject)
				clientURL = relay.URL()
			}
			listener := listenertest.Start(t, listenertest.Options{
				Binary:    binary,
				NATSURL:   clientURL,
				MachineID: "jsapi-pages",
				Token:     liveAPIToken,
				Observe:   true,
				Env:       []string{"ENVOY_INBOX_PREFIX=" + prefix},
				Holds:     []string{listenertest.BarrierConsumerNamesBeforePage},
			})
			// A legacy listing bypasses these hooks. Detect its native page in the
			// independent recorder instead of waiting for a hook it never calls.
			awaitCountedPage := func(after uint64, what string, match func(listenertest.Event) bool) listenertest.Event {
				pageCtx, cancel := context.WithTimeout(ctx, 3*bus.RequestTimeout)
				defer cancel()
				return testwait.Until(t, what, func() (listenertest.Event, bool) {
					for _, event := range listener.Control.Events(t, after) {
						if match(event) {
							return event, true
						}
					}
					var recorded uint64
					for _, subject := range recorder.Subjects()[prefix] {
						if subject == bus.StreamConsumerNamesSubject {
							recorded++
						}
					}
					cut := listenertest.MustAPICut(t, listener.Metrics(t))
					attempts := cut.Events["A CONSUMER.NAMES raw stream_subjects"]
					held := relay != nil && relay.Held()
					if recorded > attempts {
						t.Fatalf("J3 %s missing counted NAMES page: raw attempts=%d < recorder requests=%d; awaiting %s; reply held=%t; bank=%+v",
							failure, attempts, recorded, what, held, cut.Families["CONSUMER.NAMES"])
					}
					if pageCtx.Err() != nil {
						t.Fatalf("J3 %s missing counted-page completion %s within %s: raw attempts=%d recorder requests=%d reply held=%t bank=%+v",
							failure, what, 3*bus.RequestTimeout, attempts, recorded, held, cut.Families["CONSUMER.NAMES"])
					}
					return listenertest.Event{}, false
				})
			}
			apiProofOf(t).assertion("J3 actual migration " + failure + ": first page counted")
			first := awaitCountedPage(0, "the actual migration's first NAMES page", func(e listenertest.Event) bool {
				return e.Kind == listenertest.EventReached && e.Barrier == listenertest.BarrierConsumerNamesBeforePage && e.Offset == "0"
			})
			apiProofOf(t).assertion("J3 actual migration " + failure + ": opening cut")
			opening := listenertest.MustAPICut(t, listener.Metrics(t))
			apiProofOf(t).cut(listener.URL, nil, nil, nil, nil)
			apiProofOf(t).assertion("J3 actual migration " + failure + ": second page counted")
			second := listener.Control.Arm(t, listenertest.BarrierConsumerNamesBeforePage, listenertest.Selector{Offset: "1024"})
			listener.Control.Release(t, first.Hold)
			if relay != nil {
				testwait.Until(t, "the first native NAMES answer to be held", func() (bool, bool) {
					held := relay.Held()
					return held, held
				})
				if err := relay.Release(); err != nil {
					t.Fatal(err)
				}
			}
			awaitCountedPage(first.Seq, "the actual migration's second NAMES page", func(e listenertest.Event) bool {
				return e.Kind == listenertest.EventReached && e.Hold == second.ID
			})
			apiProofOf(t).assertion("J3 actual migration " + failure + ": page result counted")
			var end listenertest.Hold
			if failure == "success" {
				end = listener.Control.Arm(t, listenertest.BarrierAPIOperationSettled, listenertest.Selector{Caller: "stream_subjects"})
			} else {
				end = listener.Control.Arm(t, listenertest.BarrierConsumerNamesAfterFailure, listenertest.Selector{Offset: "1024"})
			}
			if failure == "coded" {
				if err := js.DeleteStream(ctx, bus.Stream); err != nil {
					t.Fatal(err)
				}
			}
			listener.Control.Release(t, second.ID)
			if relay != nil {
				testwait.Until(t, "the second native NAMES answer to be held past its unchanged request wait", func() (bool, bool) {
					held := relay.Held()
					return held, held
				})
			}
			settled := awaitCountedPage(first.Seq, "the migration's counted page result", func(e listenertest.Event) bool {
				return e.Kind == listenertest.EventReached && e.Hold == end.ID
			})
			apiProofOf(t).assertion("J3 actual migration " + failure + ": closing cut")
			closing := listenertest.MustAPICut(t, listener.Metrics(t))
			apiProofOf(t).cut(listener.URL, nil, nil, nil, nil)
			apiProofOf(t).assertion("J3 actual migration " + failure + ": native failure reached the migration")
			want := map[string]uint64{
				"A CONSUMER.NAMES raw stream_subjects":      2,
				"R CONSUMER.NAMES raw stream_subjects none": 2,
				"O stream_subjects api success none":        2,
			}
			if failure != "success" {
				want["R CONSUMER.NAMES raw stream_subjects none"] = 1
				want["O stream_subjects api success none"] = 1
				if settled.API == nil || settled.API.Error == "" {
					t.Fatal("the migration swallowed its later-page failure")
				}
				if failure == "coded" {
					want["R CONSUMER.NAMES raw stream_subjects 10059"] = 1
					want["O stream_subjects api coded_error 10059"] = 1
				} else {
					want["O stream_subjects api returned_error none"] = 1
				}
			}
			apiProofOf(t).assertion("J3 actual migration " + failure + ": exact delta")
			listenertest.RequireExactAPIDelta(t, "J3 actual migration "+failure, opening, closing, want)
			apiProofOf(t).sEvidence("fixture_accepted_publish", "J3 actual migration "+failure, map[string]uint64{"CONSUMER.NAMES": 2})
			apiProofOf(t).assertion("J3 actual migration " + failure + ": S bounds")
			requireLiveAPIBounds(t, opening, closing, map[string]uint64{"CONSUMER.NAMES": 2})
			apiProofOf(t).assertion("J3 actual migration " + failure + ": recorder pages")
			if err := recorder.Flush(ctx); err != nil {
				t.Fatal(err)
			}
			names := 0
			for _, subject := range recorder.Subjects()[prefix] {
				if subject == bus.StreamConsumerNamesSubject {
					names++
				}
			}
			if names != 2 {
				t.Fatalf("J3 recorder holds %d NAMES pages, want 2", names)
			}
			apiProofOf(t).hookReports(listener)
			apiProofOf(t).assertion("J3 actual migration " + failure + ": migration result")
			listener.Control.Release(t, end.ID)
			if relay != nil {
				relay.Drop()
			}
			if failure == "success" {
				listener.WaitForOutput(t, liveAPIReady)
				for _, index := range []int{0, consumers - 1} {
					consumer, err := js.Consumer(ctx, bus.Stream, fmt.Sprintf("jsapi-page-%04d", index))
					if err != nil {
						t.Fatal(err)
					}
					info, err := consumer.Info(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if info.Config.FilterSubject != "" || len(info.Config.FilterSubjects) == 0 {
						t.Fatalf("J3 did not migrate the actual legacy consumer on page %d", index/1024)
					}
				}
				listener.Stopped(t)
			} else {
				listener.WaitExit(t, "its native startup migration failure")
				if code, exited := listener.ExitCode(); !exited || code == 0 {
					t.Fatalf("J3 %s exited %d (exited=%t), want nonzero startup failure", failure, code, exited)
				}
			}
			apiProofOf(t).settled()
		})
	}
}
