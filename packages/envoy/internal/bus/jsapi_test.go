package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/metrics/metricstest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const capturedServerVersion = "2.15.1"
const capturedServer = "nats-server v" + capturedServerVersion

var captureFixtures = flag.Bool("capture", false, "write the pinned server's API response fixtures")

// jetStreamBankMetrics are the series the bank registers (JetStreamAPIBank.Register), in the order
// it registers them.
var jetStreamBankMetrics = []string{
	JetStreamAPIAttemptsMetric,
	JetStreamAPIAnswersMetric,
	JetStreamAPIRawRefusalsMetric,
	JetStreamOperationOutcomesMetric,
	JetStreamAPIBalanceMetric,
	JetStreamAPICutTimestampMetric,
	JetStreamAPICutValidMetric,
}

// bankReading is one scrape of a bank's series: every sample by its series text, and the counts
// summed by family, as a reader of the scrape adds them up.
type bankReading struct {
	samples    map[string]string
	attempts   map[string]uint64
	answers    map[string]uint64
	refusals   map[string]uint64
	operations uint64
	balance    map[string]string
	timestamp  string
	valid      string
}

// readBank scrapes the bank's series from r, which the bank registered on.
func readBank(t *testing.T, r *metrics.Registry) bankReading {
	t.Helper()
	read := bankReading{samples: map[string]string{}, attempts: map[string]uint64{}, answers: map[string]uint64{}, refusals: map[string]uint64{}, balance: map[string]string{}}
	for line := range strings.Lines(string(r.Text(jetStreamBankMetrics...))) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		series, value, _ := strings.Cut(line, " ")
		read.samples[series] = value
		name, labels, _ := strings.Cut(series, "{")
		family := labelValue(labels, "family")
		count := func() uint64 {
			n, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				t.Fatalf("the sample %q holds no count: %v", line, err)
			}
			return n
		}
		switch name {
		case JetStreamAPIAttemptsMetric:
			read.attempts[family] += count()
		case JetStreamAPIAnswersMetric:
			read.answers[family] += count()
		case JetStreamAPIRawRefusalsMetric:
			read.refusals[family] += count()
		case JetStreamOperationOutcomesMetric:
			read.operations += count()
		case JetStreamAPIBalanceMetric:
			read.balance[family] = value
		case JetStreamAPICutTimestampMetric:
			read.timestamp = value
		case JetStreamAPICutValidMetric:
			read.valid = value
		}
	}
	return read
}

// labelValue is the value of the label name in labels, a series' label text after its "{".
func labelValue(labels, name string) string {
	_, rest, ok := strings.Cut(labels, name+`="`)
	if !ok {
		return ""
	}
	value, _, _ := strings.Cut(rest, `"`)
	return value
}

// events is how many events the reading counts: every attempt, answer, refusal and operation.
func (r bankReading) events() uint64 {
	total := r.operations
	for _, counts := range []map[string]uint64{r.attempts, r.answers, r.refusals} {
		for _, n := range counts {
			total += n
		}
	}
	return total
}

// events is how many events the cut counts: every attempt, answer, refusal and operation.
func (c *jetStreamCut) events() uint64 {
	total := uint64(0)
	for _, t := range c.totals {
		total += t.attempts + t.answers + t.refusals
	}
	for _, n := range c.operations.counts {
		total += n
	}
	return total
}

// sumsByFamily are a cut's subcounts of each counter summed by family, which its totals must
// equal: each subcount and each total moved by the same events.
func (c *jetStreamCut) sumsByFamily() [familyCount]familyTotals {
	var sums [familyCount]familyTotals
	for i, k := range c.attempts.keys {
		sums[k.family].attempts += c.attempts.counts[i]
	}
	for i, k := range c.answers.keys {
		sums[k.family].answers += c.answers.counts[i]
	}
	for i, k := range c.refusals.keys {
		sums[k.family].refusals += c.refusals.counts[i]
	}
	return sums
}

// A cut is one event-consistent snapshot of the bank, its timestamp among its fields. A writer held
// at a gate between its attempt and its answer, or its refusal, leaves the attempt alone in a cut
// taken there, and the cut returns while the writer is held, so no lock spans the gate. With
// writers and scrapes racing, every cut and every scrape holds subcounts that add up to their
// family's totals, a balance that is A − R − F of those totals, and the events counted at its own
// timestamp: at least those whose writers had returned when the bank read its clock and at most
// those whose writers had started. Evidence of an invalid cut makes cut_valid 0 and is served as
// it is, never clamped: answers past attempts serve a negative balance, a clock read before the
// lifetime's start serves that time, and a counter counted past the largest uint64 wraps, going
// back, and leaves every later cut of the lifetime invalid. A restart is a new lifetime with a new
// id, which starts at zero.
func TestAJetStreamCounterCutIsOneEventSnapshot(t *testing.T) {
	t.Parallel()
	const (
		info   = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
		msgGet = "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"
	)
	infoFamily, msgGetFamily := familyOf(info), familyOf(msgGet)

	process := metrics.NewProcessIdentity()
	stamp := process.Snapshot()
	bank := NewJetStreamAPIBank(process)
	zero := bank.cut()
	if zero.lifetime != stamp.Lifetime() || !zero.start.Equal(stamp.Start()) || zero.events() != 0 || !zero.valid() {
		t.Fatalf("the bank's first cut is lifetime %q from %v with %d events, valid %v; want the identity's %q from %v at zero, valid",
			zero.lifetime, zero.start, zero.events(), zero.valid(), stamp.Lifetime(), stamp.Start())
	}

	attempted, answered := make(chan struct{}), make(chan struct{})
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	go func() {
		bank.SDKAttempt(info)
		close(attempted)
		<-gate
		bank.SDKAnswer(info, []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response"}`), nil)
		close(answered)
	}()
	<-attempted
	if held := bank.cut(); held.totals[infoFamily] != (familyTotals{attempts: 1}) {
		t.Fatalf("a cut while the writer is held after its attempt reads %+v, want the attempt alone", held.totals[infoFamily])
	}
	release()
	<-answered
	if after := bank.cut(); after.totals[infoFamily] != (familyTotals{attempts: 1, answers: 1}) {
		t.Fatalf("a cut after the answer reads %+v, want the attempt and its answer", after.totals[infoFamily])
	}

	attempted, refused := make(chan struct{}), make(chan struct{})
	gate = make(chan struct{})
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	go func() {
		attempt := bank.RawAttempt(CallerStoredRead, msgGet)
		close(attempted)
		<-gate
		attempt.Refused(nats.ErrConnectionDraining)
		close(refused)
	}()
	<-attempted
	if held := bank.cut(); held.totals[msgGetFamily] != (familyTotals{attempts: 1}) {
		t.Fatalf("a cut while the raw writer is held after its attempt reads %+v, want the attempt alone", held.totals[msgGetFamily])
	}
	release()
	<-refused
	if after := bank.cut(); after.totals[msgGetFamily] != (familyTotals{attempts: 1, refusals: 1}) || !after.valid() {
		t.Fatalf("a cut after the refusal reads %+v, valid %v; want the attempt and its refusal, valid", after.totals[msgGetFamily], after.valid())
	}

	t.Run("racing", func(t *testing.T) {
		t.Parallel()
		cutsOfRacingWriters(t)
	})
	t.Run("invalid", func(t *testing.T) {
		t.Parallel()
		invalidCutsServeTheirEvidence(t)
	})
}

// cutsOfRacingWriters races writers against cuts and scrapes of one bank whose clock marks, at
// each read, how many events had returned and how many had started.
func cutsOfRacingWriters(t *testing.T) {
	bank := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	base := bank.start.Truncate(time.Second).Add(2 * time.Second)
	var started, returned, ticks atomic.Int64
	var marks sync.Map
	bank.now = func() time.Time {
		k := ticks.Add(1)
		marks.Store(k, [2]int64{returned.Load(), started.Load()})
		return base.Add(time.Duration(k) * time.Millisecond)
	}
	r := metrics.New()
	bank.Register(r)
	// marked is the mark of the clock read at, a time the bank's clock gave.
	marked := func(at time.Time) [2]int64 {
		mark, ok := marks.Load(int64(at.Sub(base) / time.Millisecond))
		if !ok {
			t.Errorf("the time %v is no read of the bank's clock", at)
			return [2]int64{}
		}
		return mark.([2]int64)
	}

	subjects := []string{
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.envoy-stream-census",
		"$JS.API.DIRECT.GET.KV_envoy-sessions",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ses_1.notifications.github.>",
	}
	event := func(record func()) {
		started.Add(1)
		record()
		returned.Add(1)
	}
	// The writers write until the cutters have cut cutsDuring times, so the cuts overlap the
	// writes whatever the machine's speed.
	const writers, cutters, cutsDuring = 4, 2, 300
	var cuts atomic.Int64
	var writing sync.WaitGroup
	for w := range writers {
		writing.Go(func() {
			for i := 0; i == 0 || cuts.Load() < cutsDuring; i++ {
				subject := subjects[(w+i)%len(subjects)]
				event(func() { bank.SDKAttempt(subject) })
				event(func() { bank.SDKAnswer(subject, nil, nil) })
				var attempt RawAPIAttempt
				event(func() { attempt = bank.RawAttempt(CallerSessionConsumers, subject) })
				if i%2 == 0 {
					event(func() { attempt.Answered([]byte(`{"error":{"code":404,"err_code":10014}}`), nil) })
				} else {
					event(func() { attempt.Refused(nats.ErrMaxPayload) })
				}
				event(func() { bank.OperationSucceeded(CallerSessionConsumers, OperationAPI) })
			}
		})
	}
	done := make(chan struct{})
	go func() {
		writing.Wait()
		close(done)
	}()

	var seen sync.Map
	var cutting sync.WaitGroup
	for range cutters {
		cutting.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				cuts.Add(1)
				c := bank.cut()
				if sums := c.sumsByFamily(); sums != c.totals {
					t.Errorf("a cut's subcounts add up to %+v, its totals are %+v", sums, c.totals)
				}
				if !c.valid() {
					t.Errorf("a cut of answers and refusals that each follow their attempt is invalid: %+v", c.totals)
				}
				mark, events := marked(c.at), int64(c.events())
				if events < mark[0] || events > mark[1] {
					t.Errorf("a cut counts %d events, but at its timestamp %d had returned and %d had started", events, mark[0], mark[1])
				}
				seen.Store(events, true)

				read := readBank(t, r)
				for family, attempts := range read.attempts {
					want := strconv.FormatInt(int64(attempts)-int64(read.answers[family])-int64(read.refusals[family]), 10)
					if read.balance[family] != want {
						t.Errorf("a scrape serves the balance %s of %s, but its counts give A − R − F = %s", read.balance[family], family, want)
					}
				}
				seconds, err := strconv.ParseFloat(read.timestamp, 64)
				if err != nil || read.valid != "1" {
					t.Errorf("a scrape serves the timestamp %q, cut_valid %q: %v", read.timestamp, read.valid, err)
					continue
				}
				at := base.Add(time.Duration(math.Round((seconds-float64(base.Unix()))*1000)) * time.Millisecond)
				mark, events = marked(at), int64(read.events())
				if events < mark[0] || events > mark[1] {
					t.Errorf("a scrape counts %d events, but at its timestamp %d had returned and %d had started", events, mark[0], mark[1])
				}
			}
		})
	}
	cutting.Wait()
	distinct := 0
	seen.Range(func(any, any) bool { distinct++; return true })
	if final, written := bank.cut(), returned.Load(); final.events() != uint64(written) {
		t.Fatalf("the last cut counts %d events, want the %d written", final.events(), written)
	}
	t.Logf("%d cuts racing %d events read %d distinct counts", cuts.Load(), returned.Load(), distinct)
	if distinct < 2 {
		t.Fatalf("the cuts read %d distinct counts, want cuts that overlapped the writes", distinct)
	}
}

// invalidCutsServeTheirEvidence holds each kind of invalid cut to cut_valid 0 and its evidence
// served as the bank holds it.
func invalidCutsServeTheirEvidence(t *testing.T) {
	const info = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
	infoFamily := familyOf(info)

	unmatched := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	r := metrics.New()
	unmatched.Register(r)
	unmatched.SDKAnswer(info, nil, nil)
	if read := readBank(t, r); read.balance["STREAM.INFO"] != "-1" || read.valid != "0" {
		t.Fatalf("an answer with no attempt serves the balance %q, cut_valid %q; want -1, unclamped, and 0", read.balance["STREAM.INFO"], read.valid)
	}

	process := metrics.NewProcessIdentity()
	early := NewJetStreamAPIBank(process)
	before := process.Snapshot().Start().Add(-time.Second)
	early.now = func() time.Time { return before }
	r = metrics.New()
	early.Register(r)
	read := readBank(t, r)
	seconds, err := strconv.ParseFloat(read.timestamp, 64)
	if err != nil || math.Abs(seconds-float64(before.UnixNano())/1e9) > 1e-3 || read.valid != "0" {
		t.Fatalf("a clock read before the lifetime's start serves the timestamp %q (%v), cut_valid %q; want %v as read and 0", read.timestamp, err, read.valid, before)
	}

	wrapped := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	r = metrics.New()
	wrapped.Register(r)
	wrapped.SDKAttempt(info)
	wrapped.mu.Lock()
	wrapped.attempts.counts[0] = math.MaxUint64
	wrapped.totals[infoFamily].attempts = math.MaxUint64
	wrapped.mu.Unlock()
	series := `envoy_jetstream_api_attempts_total{family="STREAM.INFO",origin="sdk",caller="none"}`
	if read := readBank(t, r); read.samples[series] != "18446744073709551615" || read.valid != "1" {
		t.Fatalf("a count at the largest uint64 serves %q, cut_valid %q; want it whole and valid", read.samples[series], read.valid)
	}
	wrapped.SDKAttempt(info)
	if read := readBank(t, r); read.samples[series] != "0" || read.valid != "0" {
		t.Fatalf("a count past the largest uint64 serves %q, cut_valid %q; want it wrapped back to 0, never held at the largest, and 0", read.samples[series], read.valid)
	}
	wrapped.SDKAttempt(info)
	wrapped.SDKAnswer(info, nil, nil)
	if read := readBank(t, r); read.samples[series] != "1" || read.balance["STREAM.INFO"] != "0" || read.valid != "0" {
		t.Fatalf("a later cut of the overflowed lifetime serves %q, balance %q, cut_valid %q; want 1, 0 and still 0", read.samples[series], read.balance["STREAM.INFO"], read.valid)
	}

	restart := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	if first, old := restart.cut(), wrapped.cut(); first.lifetime == old.lifetime || first.events() != 0 || !first.valid() {
		t.Fatalf("a restarted process's first cut is lifetime %q with %d events, valid %v; want a new lifetime at zero, valid", first.lifetime, first.events(), first.valid())
	}
}

// The bank's counters serve each combination of their labels from its first count in the
// lifetime, and the balance of every family, the cut's timestamp and cut_valid from the start,
// beside the lifetime the process registers once. A combination absent from the first cut and
// counted in the second, within the same lifetime, reads as 0 there, so a reading takes its count
// as the difference between the two cuts.
func TestACombinationAbsentFromTheFirstCutReadsItsCountAsTheDifference(t *testing.T) {
	t.Parallel()
	process := metrics.NewProcessIdentity()
	r := metrics.New()
	metrics.RegisterProcessLifetime(r, process)
	bank := NewJetStreamAPIBank(process)
	bank.Register(r)
	lifetime := func() string { return string(r.Text(metrics.LifetimeIDMetric, metrics.LifetimeStartMetric)) }

	openingLifetime, first := lifetime(), readBank(t, r)
	if !strings.Contains(openingLifetime, metrics.LifetimeIDMetric+`{part="3"}`) || !strings.Contains(openingLifetime, metrics.LifetimeStartMetric+" ") {
		t.Fatalf("the process serves no lifetime beside the bank:\n%s", openingLifetime)
	}
	if n := first.events(); n != 0 {
		t.Fatalf("the first cut counts %d events, want none", n)
	}
	for series := range first.samples {
		if name, _, _ := strings.Cut(series, "{"); name != JetStreamAPIBalanceMetric && name != JetStreamAPICutTimestampMetric && name != JetStreamAPICutValidMetric {
			t.Fatalf("the first cut serves %s, a combination no event counted", series)
		}
	}
	if len(first.balance) != len(jetStreamAPIFamilies) || first.valid != "1" || first.timestamp == "" {
		t.Fatalf("the first cut serves %d balances, cut_valid %q and timestamp %q; want each of the %d families at 0, 1 and a time", len(first.balance), first.valid, first.timestamp, len(jetStreamAPIFamilies))
	}
	for _, family := range jetStreamAPIFamilies {
		if first.balance[family] != "0" {
			t.Fatalf("the first cut serves the balance %q of %s, want 0", first.balance[family], family)
		}
	}

	const consumerInfo = "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.envoy-stream-census"
	for range 3 {
		bank.SDKAttempt(consumerInfo)
	}
	bank.SDKAnswer(consumerInfo, []byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response"}`), nil)
	second := readBank(t, r)
	if closing := lifetime(); closing != openingLifetime {
		t.Fatalf("the two cuts read the lifetimes\n%s\nand\n%s\nwant one", openingLifetime, closing)
	}
	const series = `envoy_jetstream_api_attempts_total{family="CONSUMER.INFO",origin="sdk",caller="none"}`
	// countIn is the series' count in a cut of the lifetime, 0 where the cut does not serve it.
	countIn := func(read bankReading) uint64 {
		value, served := read.samples[series]
		if !served {
			return 0
		}
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			t.Fatalf("%s serves %q, no count: %v", series, value, err)
		}
		return n
	}
	if _, served := first.samples[series]; served || second.samples[series] != "3" || countIn(second)-countIn(first) != 3 {
		t.Fatalf("%s reads %q (served %v), then %q; want absent, then 3, which reads as the difference 3", series, first.samples[series], served, second.samples[series])
	}
	if second.balance["CONSUMER.INFO"] != "2" {
		t.Fatalf("the second cut serves the balance %q of CONSUMER.INFO, want 2", second.balance["CONSUMER.INFO"])
	}
}

// Each event counts under its fixed labels. An ordinary answer's code is its JSON error's err_code,
// none for an answer with no error object, whatever its Status header says, and other for a code
// outside the pinned schema, an error with no err_code or a body that is not JSON. A DIRECT.GET
// answer's code is its Status header alone. A raw refusal counts only the send call's own
// no-publish results, by cause, a wrapped one included, and nothing for no error or a later one. An
// operation counts its outcome and the code of its returned value. A caller or a kind outside its
// list is other, the SDK's none among a raw request's callers, and a nil bank counts nothing.
func TestEachBankEventCountsUnderItsFixedLabels(t *testing.T) {
	t.Parallel()
	bank := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	r := metrics.New()
	bank.Register(r)

	const info = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
	for _, payload := range []string{
		`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"ENVOY_NOTIFICATIONS"}}`,
		`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"subjects":["error"]}}`,
		`{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`,
		`{"error":{"code":500,"err_code":99999,"description":"a code the pinned schema lacks"}}`,
		`{"error":{"code":503,"description":"an error with no err_code"}}`,
		`no JSON, though it names "error"`,
	} {
		bank.SDKAttempt(info)
		bank.SDKAnswer(info, []byte(payload), nil)
	}
	bank.SDKAttempt(info)
	bank.SDKAnswer(info, []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response"}`), nats.Header{"Status": {"404"}})

	const direct = "$JS.API.DIRECT.GET.KV_envoy-sessions.$KV.envoy-sessions.ses_1"
	for _, status := range []string{"404", "408", "412", "413", "500", "429", ""} {
		header := nats.Header{}
		if status != "" {
			header["Status"] = []string{status}
		}
		bank.SDKAttempt(direct)
		bank.SDKAnswer(direct, nil, header)
	}

	const msgGet = "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"
	for _, err := range []error{
		nats.ErrConnectionDraining,
		fmt.Errorf("send the stored read: %w", nats.ErrMaxPayload),
		nats.ErrReconnectBufExceeded,
		nil,
		nats.ErrTimeout,
		nats.ErrNoResponders,
		errors.New("nats: permissions violation for publish to \"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS\""),
	} {
		bank.RawAttempt(CallerStoredRead, msgGet).Refused(err)
	}
	bank.RawAttempt(callerNone, info)

	bank.OperationSucceeded(CallerCensus, OperationAPI)
	bank.OperationCodedError(CallerCensus, OperationAPI, 10059)
	bank.OperationCodedError(CallerKeptLane, OperationAPI, 404)
	bank.OperationCodedError(CallerKeptLane, OperationAPI, 77)
	bank.OperationReturnedError(CallerStoredPublish, OperationPublish)
	bank.OperationSucceeded(JetStreamCaller(200), JetStreamOperationKind(9))

	var none *JetStreamAPIBank
	none.SDKAttempt(info)
	none.SDKAnswer(info, nil, nil)
	none.RawAttempt(CallerStoredRead, msgGet).Refused(nats.ErrConnectionDraining)
	none.RawAttempt(CallerStoredRead, msgGet).Answered(nil, nil)
	none.OperationSucceeded(CallerCensus, OperationAPI)
	none.OperationCodedError(CallerCensus, OperationAPI, 10059)
	none.OperationReturnedError(CallerCensus, OperationAPI)

	want := map[string]string{
		`envoy_jetstream_api_attempts_total{family="DIRECT.GET",origin="sdk",caller="none"}`:                                    "7",
		`envoy_jetstream_api_attempts_total{family="STREAM.INFO",origin="raw",caller="other"}`:                                  "1",
		`envoy_jetstream_api_attempts_total{family="STREAM.INFO",origin="sdk",caller="none"}`:                                   "7",
		`envoy_jetstream_api_attempts_total{family="STREAM.MSG.GET",origin="raw",caller="stored_read"}`:                         "7",
		`envoy_jetstream_api_answers_total{family="DIRECT.GET",origin="sdk",caller="none",code="404"}`:                          "1",
		`envoy_jetstream_api_answers_total{family="DIRECT.GET",origin="sdk",caller="none",code="408"}`:                          "1",
		`envoy_jetstream_api_answers_total{family="DIRECT.GET",origin="sdk",caller="none",code="412"}`:                          "1",
		`envoy_jetstream_api_answers_total{family="DIRECT.GET",origin="sdk",caller="none",code="413"}`:                          "1",
		`envoy_jetstream_api_answers_total{family="DIRECT.GET",origin="sdk",caller="none",code="500"}`:                          "1",
		`envoy_jetstream_api_answers_total{family="DIRECT.GET",origin="sdk",caller="none",code="none"}`:                         "1",
		`envoy_jetstream_api_answers_total{family="DIRECT.GET",origin="sdk",caller="none",code="other"}`:                        "1",
		`envoy_jetstream_api_answers_total{family="STREAM.INFO",origin="sdk",caller="none",code="10059"}`:                       "1",
		`envoy_jetstream_api_answers_total{family="STREAM.INFO",origin="sdk",caller="none",code="none"}`:                        "3",
		`envoy_jetstream_api_answers_total{family="STREAM.INFO",origin="sdk",caller="none",code="other"}`:                       "3",
		`envoy_jetstream_api_raw_refusals_total{family="STREAM.MSG.GET",caller="stored_read",cause="draining"}`:                 "1",
		`envoy_jetstream_api_raw_refusals_total{family="STREAM.MSG.GET",caller="stored_read",cause="max_payload"}`:              "1",
		`envoy_jetstream_api_raw_refusals_total{family="STREAM.MSG.GET",caller="stored_read",cause="reconnect_buffer"}`:         "1",
		`envoy_jetstream_operation_outcomes_total{caller="census",kind="api",outcome="coded_error",code="10059"}`:               "1",
		`envoy_jetstream_operation_outcomes_total{caller="census",kind="api",outcome="success",code="none"}`:                    "1",
		`envoy_jetstream_operation_outcomes_total{caller="kept_lane",kind="api",outcome="coded_error",code="404"}`:              "1",
		`envoy_jetstream_operation_outcomes_total{caller="kept_lane",kind="api",outcome="coded_error",code="other"}`:            "1",
		`envoy_jetstream_operation_outcomes_total{caller="other",kind="other",outcome="success",code="none"}`:                   "1",
		`envoy_jetstream_operation_outcomes_total{caller="stored_publish",kind="publish",outcome="returned_error",code="none"}`: "1",
	}
	read := readBank(t, r)
	counters := map[string]string{}
	for series, value := range read.samples {
		if name, _, _ := strings.Cut(series, "{"); strings.HasSuffix(name, "_total") {
			counters[series] = value
		}
	}
	if !maps.Equal(counters, want) {
		t.Fatalf("the bank's counters read\n%s\nwant\n%s", sortedSamples(counters), sortedSamples(want))
	}
	if read.balance["STREAM.INFO"] != "1" || read.balance["DIRECT.GET"] != "0" || read.balance["STREAM.MSG.GET"] != "4" || read.valid != "1" {
		t.Fatalf("the balances read STREAM.INFO %q, DIRECT.GET %q, STREAM.MSG.GET %q, cut_valid %q; want 1, 0, 4 and 1",
			read.balance["STREAM.INFO"], read.balance["DIRECT.GET"], read.balance["STREAM.MSG.GET"], read.valid)
	}
}

// sortedSamples is samples one to a line, in the order of their series text.
func sortedSamples(samples map[string]string) string {
	var b strings.Builder
	for _, series := range slices.Sorted(maps.Keys(samples)) {
		fmt.Fprintf(&b, "%s %s\n", series, samples[series])
	}
	return b.String()
}

// A request's family is the operation of its subject, never the stream, consumer, bucket or
// subject it names, even one named like an operation: the family whose subscription on the pinned
// server takes the subject's tokens. A subject no family takes, a CONSUMER.MSG.NEXT among them
// (no API request), one outside the API prefix or one with a missing or extra name, is other.
// Every family of the list is the family of a subject its subscription takes, and the list ends in
// other.
func TestTheFamilyIsTheOperationOfTheSubject(t *testing.T) {
	t.Parallel()
	for subject, want := range map[string]string{
		"$JS.API.INFO":                                   "INFO",
		"$JS.API.INFO.extra":                             metrics.Other,
		"$JS.API.STREAM.INFO.INFO":                       "STREAM.INFO",
		"$JS.API.STREAM.INFO":                            metrics.Other,
		"$JS.API.STREAM.INFO..":                          metrics.Other,
		"$JS.API.STREAM.INFOX.ENVOY_NOTIFICATIONS":       metrics.Other,
		"$JS.API.STREAM.NAMES":                           "STREAM.NAMES",
		"$JS.API.STREAM.MSG.GET.KV_envoy-sessions":       "STREAM.MSG.GET",
		"$JS.API.STREAM.MSG.DELETE.ENVOY_NOTIFICATIONS":  "STREAM.MSG.DELETE",
		"$JS.API.DIRECT.GET.KV_envoy-sessions":           "DIRECT.GET",
		"$JS.API.DIRECT.GET.KV_envoy-sessions.$KV.a.b.c": "DIRECT.GET",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS":    "CONSUMER.CREATE",
		"$JS.API.CONSUMER.CREATE.DURABLE":                "CONSUMER.CREATE",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ses_1.notifications.github.>": "CONSUMER.CREATE",
		"$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS.envoy-listener":       "CONSUMER.DURABLE.CREATE",
		"$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS":                      metrics.Other,
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.CREATE":                         "CONSUMER.INFO",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS":                                metrics.Other,
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.envoy-listener.extra":           metrics.Other,
		"$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS":                               "CONSUMER.NAMES",
		"$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS":                                "CONSUMER.LIST",
		"$JS.API.CONSUMER.RESET.ENVOY_NOTIFICATIONS.envoy-stream-census":           "CONSUMER.RESET",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.envoy-stream-census":        metrics.Other,
		"$JS.API.ACCOUNT.STREAM.MOVE.ACCOUNT_A.ENVOY_NOTIFICATIONS":                "ACCOUNT.STREAM.MOVE",
		"$JS.API.META.LEADER.STEPDOWN":                                             "META.LEADER.STEPDOWN",
		"$JS.hub.API.STREAM.INFO.ENVOY_NOTIFICATIONS":                              metrics.Other,
		"notifications.github.acme.widgets.issue.42":                               metrics.Other,
		"": metrics.Other,
	} {
		if got := JetStreamAPIFamily(subject); got != want {
			t.Errorf("JetStreamAPIFamily(%q) = %q, want %q", subject, got, want)
		}
	}

	if len(jetStreamAPIFamilies) != len(apiFamilies)+1 || jetStreamAPIFamilies[len(apiFamilies)] != metrics.Other {
		t.Fatalf("the family list is %v, want the table's families and other last", jetStreamAPIFamilies)
	}
	for i, family := range apiFamilies {
		tokens := []string{jetStreamAPIPrefix + family.operation}
		for n := range family.names {
			tokens = append(tokens, fmt.Sprintf("NAME%d", n))
		}
		subject := strings.Join(tokens, ".")
		if got := JetStreamAPIFamily(subject); got != jetStreamAPIFamilies[i] || got != family.operation {
			t.Errorf("JetStreamAPIFamily(%q) = %q, want the family %q", subject, got, family.operation)
		}
		if family.more {
			if got := JetStreamAPIFamily(subject + ".more.tokens"); got != family.operation {
				t.Errorf("JetStreamAPIFamily(%q) = %q, want the family %q, whose subscription takes more tokens", subject+".more.tokens", got, family.operation)
			}
		}
	}
}

// The answer codes are none, every numeric err_code of the pinned server's schema, which
// testdata/jetstream-error-codes-v2.15.1.json holds as the pinned module's own table of its
// errors (server.ApiErrors) names them, each DIRECT.GET status the docs list, and other.
func TestTheAnswerCodesAreThePinnedServersErrorCodes(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "jetstream-error-codes-v"+capturedServerVersion+".json"))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var fixture []int
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	pinned := make([]int, 0, len(server.ApiErrors))
	for _, e := range server.ApiErrors {
		pinned = append(pinned, int(e.ErrCode))
	}
	slices.Sort(pinned)
	if pinned = slices.Compact(pinned); !slices.Equal(fixture, pinned) {
		t.Fatalf("the fixture holds %d codes %v, the pinned server's table %d codes %v", len(fixture), fixture, len(pinned), pinned)
	}
	want := []string{"none"}
	for _, code := range fixture {
		want = append(want, strconv.Itoa(code))
	}
	want = append(want, "404", "408", "412", "413", "500", metrics.Other)
	if !slices.Equal(jetStreamAPICodes, want) {
		t.Fatalf("the code list is %v, want %v", jetStreamAPICodes, want)
	}
}

// The bank's series each take every label from a list in code that holds other, and serve once,
// beside the process lifetime that the process registers once and the bank never registers again
// (metricstest.CheckLabels).
func TestTheBankServesItsSeriesFromListsBesideOneLifetime(t *testing.T) {
	t.Parallel()
	process := metrics.NewProcessIdentity()
	r := metrics.New()
	metrics.RegisterProcessLifetime(r, process)
	NewJetStreamAPIBank(process).Register(r)
	rows := []metricstest.Row{{Name: metrics.LifetimeIDMetric}, {Name: metrics.LifetimeStartMetric}}
	for _, name := range jetStreamBankMetrics {
		rows = append(rows, metricstest.Row{Name: name})
	}
	if err := metricstest.CheckLabels(r, rows...); err != nil {
		t.Fatalf("the bank's series break the label inventory:\n%v", err)
	}
}

// directGetFixtureFile holds the DIRECT.GET answers TestCaptureDirectGetResponses writes and
// TestDirectGetCountsHeaderErrorsAndNeverParsesStoredData reads.
const directGetFixtureFile = "direct-get-v" + capturedServerVersion + ".txt"

// The stream, its subject and the stored body of the capture: an answer's error object, as the
// server answers a STREAM.MSG.GET of a sequence the stream does not hold, stored as a message.
const (
	directGetStream     = "DIRECT_GET_CAPTURE"
	directGetSubject    = "capture.direct.get"
	directGetStoredBody = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`
)

// directGetAnswer is one DIRECT.GET answer as a typed JetStream context hands it to its
// ClientTrace.ResponseReceived: the request's subject, the answer's header and its body.
type directGetAnswer struct {
	name    string
	subject string
	header  nats.Header
	body    []byte
}

// TestCaptureDirectGetResponses writes directGetFixtureFile under -capture, and skips without it:
// the module's nats-server's answers to two DIRECT.GET requests of nats.go's typed JetStream
// context, as its trace is handed them, on a stream that allows direct gets: "stored", the stored
// message whose body is JSON holding an answer's error object, and "missing", a sequence the
// stream does not hold, answered by a header alone.
func TestCaptureDirectGetResponses(t *testing.T) {
	t.Parallel()
	if !*captureFixtures {
		t.Skip("writes testdata/" + directGetFixtureFile + " under -capture")
	}
	conn := testnats.Connect(t, testnats.URL(t))
	var (
		mu       sync.Mutex
		received []directGetAnswer
	)
	js, err := jetstream.New(conn, jetstream.WithClientTrace(&jetstream.ClientTrace{
		ResponseReceived: func(subject string, payload []byte, header nats.Header) {
			if JetStreamAPIFamily(subject) != "DIRECT.GET" {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			received = append(received, directGetAnswer{subject: subject, header: maps.Clone(header), body: bytes.Clone(payload)})
		},
	}))
	if err != nil {
		t.Fatalf("make the JetStream context: %v", err)
	}
	ctx := testnats.Context(t)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: directGetStream, Subjects: []string{directGetSubject}, Storage: jetstream.MemoryStorage, AllowDirect: true})
	if err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	if _, err := js.Publish(ctx, directGetSubject, []byte(directGetStoredBody)); err != nil {
		t.Fatalf("store the message: %v", err)
	}
	stored, err := stream.GetMsg(ctx, 1)
	if err != nil || string(stored.Data) != directGetStoredBody {
		t.Fatalf("direct get of the stored message = %v, %v; want its body", stored, err)
	}
	if _, err := stream.GetMsg(ctx, 2); !errors.Is(err, jetstream.ErrMsgNotFound) {
		t.Fatalf("direct get of a sequence the stream does not hold = %v, want %v", err, jetstream.ErrMsgNotFound)
	}
	mu.Lock()
	answers := slices.Clone(received)
	mu.Unlock()
	if len(answers) != 2 {
		t.Fatalf("the trace was handed %d DIRECT.GET answers, want 2", len(answers))
	}
	answers[0].name, answers[1].name = "stored", "missing"
	writeDirectGetFixture(t, conn, answers)
}

// writeDirectGetFixture writes answers to testdata/directGetFixtureFile, once conn's server is
// capturedServerVersion, under lines naming what they are and the command that writes them: for
// each answer its name, its subject, each header value, by key, and its body, on one line each.
func writeDirectGetFixture(t *testing.T, conn *nats.Conn, answers []directGetAnswer) {
	t.Helper()
	if version := conn.ConnectedServerVersion(); version != capturedServerVersion {
		t.Fatalf("the server answering is nats-server %q, want %s, the version %s names", version, capturedServerVersion, directGetFixtureFile)
	}
	var b strings.Builder
	b.WriteString("# The answers of nats-server to two DIRECT.GET requests, as nats.go's typed JetStream context\n" +
		"# hands each to its ClientTrace.ResponseReceived: the request's subject, the answer's header\n" +
		"# values by key, and its body. \"stored\" is a stored message whose body is JSON holding an\n" +
		"# answer's error object; \"missing\" is a sequence the stream does not hold. Read by\n" +
		"# TestDirectGetCountsHeaderErrorsAndNeverParsesStoredData; written, from packages/envoy, by\n" +
		"# " + "go test -count=1 -run '^TestCaptureDirectGetResponses$' ./internal/bus/ -capture" + "\n")
	fmt.Fprintf(&b, "server %s\n", capturedServer)
	for _, a := range answers {
		if bytes.ContainsAny(a.body, "\r\n") {
			t.Fatalf("the body of %s holds a line break, which the fixture's one line cannot hold: %q", a.name, a.body)
		}
		fmt.Fprintf(&b, "\nanswer %s\nsubject %s\n", a.name, a.subject)
		for _, key := range slices.Sorted(maps.Keys(a.header)) {
			for _, value := range a.header[key] {
				fmt.Fprintf(&b, "header %s: %s\n", key, value)
			}
		}
		b.WriteString("body")
		if len(a.body) > 0 {
			b.WriteString(" ")
			b.Write(a.body)
		}
		b.WriteString("\n")
	}
	if err := os.WriteFile(filepath.Join("testdata", directGetFixtureFile), []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write %s: %v", directGetFixtureFile, err)
	}
	t.Logf("wrote testdata/%s", directGetFixtureFile)
}

// readDirectGetFixture reads testdata/directGetFixtureFile: the server it names and its answers by
// name.
func readDirectGetFixture(t *testing.T) (string, map[string]*directGetAnswer) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", directGetFixtureFile))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var (
		captured string
		current  *directGetAnswer
	)
	answers := map[string]*directGetAnswer{}
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSuffix(line, "\n")
		word, rest, _ := strings.Cut(line, " ")
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case word == "server":
			captured = rest
		case word == "answer":
			current = &directGetAnswer{name: rest, header: nats.Header{}}
			answers[rest] = current
		case current == nil:
			t.Fatalf("the fixture's line %q comes before any answer", line)
		case word == "subject":
			current.subject = rest
		case word == "header":
			key, value, ok := strings.Cut(rest, ": ")
			if !ok {
				t.Fatalf("the fixture's header line %q names no value", line)
			}
			current.header[key] = append(current.header[key], value)
		case word == "body":
			current.body = []byte(rest)
		default:
			t.Fatalf("the fixture's line %q is none of server, answer, subject, header or body", line)
		}
	}
	return captured, answers
}

// A DIRECT.GET answer's code is its Status header alone, as the captured answers of the module's
// nats-server show it (directGetFixtureFile): the stored message, whose body is JSON holding an
// answer's coded error object, counts as an answer with no code, and the missing sequence's
// header-only answer counts as 404, for the SDK's trace and for a raw request alike. The same body
// as an ordinary answer counts its err_code, so the stored body is one the code reader would take
// for an error if it read a DIRECT.GET's body.
func TestDirectGetCountsHeaderErrorsAndNeverParsesStoredData(t *testing.T) {
	t.Parallel()
	captured, answers := readDirectGetFixture(t)
	stored, missing := answers["stored"], answers["missing"]
	if captured != capturedServer || stored == nil || missing == nil || len(answers) != 2 {
		t.Fatalf("the fixture holds %d answers from %q, want stored and missing from %s", len(answers), captured, capturedServer)
	}
	var body struct {
		Error *struct {
			ErrCode int `json:"err_code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(stored.body, &body); err != nil || body.Error == nil || body.Error.ErrCode != 10037 || stored.header.Get("Status") != "" {
		t.Fatalf("the stored answer has the body %s (%v) and the status %q; want JSON holding the error 10037 and no status", stored.body, err, stored.header.Get("Status"))
	}
	if missing.header.Get("Status") != "404" || len(missing.body) != 0 {
		t.Fatalf("the missing answer has the status %q and the body %q; want 404 and none", missing.header.Get("Status"), missing.body)
	}

	bank := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	r := metrics.New()
	bank.Register(r)
	for _, answer := range []*directGetAnswer{stored, missing} {
		if family := JetStreamAPIFamily(answer.subject); family != "DIRECT.GET" {
			t.Fatalf("the captured subject %q is of the family %q, want DIRECT.GET", answer.subject, family)
		}
		bank.SDKAttempt(answer.subject)
		bank.SDKAnswer(answer.subject, answer.body, answer.header)
		bank.RawAttempt(CallerStoredRead, answer.subject).Answered(answer.body, answer.header)
	}
	const info = "$JS.API.STREAM.INFO." + directGetStream
	bank.SDKAttempt(info)
	bank.SDKAnswer(info, stored.body, stored.header)

	want := map[string]string{
		`envoy_jetstream_api_answers_total{family="DIRECT.GET",origin="raw",caller="stored_read",code="404"}`:  "1",
		`envoy_jetstream_api_answers_total{family="DIRECT.GET",origin="raw",caller="stored_read",code="none"}`: "1",
		`envoy_jetstream_api_answers_total{family="DIRECT.GET",origin="sdk",caller="none",code="404"}`:         "1",
		`envoy_jetstream_api_answers_total{family="DIRECT.GET",origin="sdk",caller="none",code="none"}`:        "1",
		`envoy_jetstream_api_answers_total{family="STREAM.INFO",origin="sdk",caller="none",code="10037"}`:      "1",
	}
	read := readBank(t, r)
	answered := map[string]string{}
	for series, value := range read.samples {
		if strings.HasPrefix(series, JetStreamAPIAnswersMetric+"{") {
			answered[series] = value
		}
	}
	if !maps.Equal(answered, want) {
		t.Fatalf("the answers read\n%s\nwant\n%s", sortedSamples(answered), sortedSamples(want))
	}
	if read.balance["DIRECT.GET"] != "0" || read.valid != "1" {
		t.Fatalf("the DIRECT.GET balance reads %q, cut_valid %q; want 0 and 1", read.balance["DIRECT.GET"], read.valid)
	}
}
