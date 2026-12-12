//go:build multiprocess

package main

import (
	"encoding/base64"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/metrics/metricstest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// updateSweepSeries has TestTheRedeliverySweepServesEverySeriesOfItsList write sweepSeriesFile
// from what a held redeliver-webhooks run serves now.
var updateSweepSeries = flag.Bool("update", false, "write testdata/redeliver-webhooks-served-series.txt from what redeliver-webhooks serves now")

// sweepSeriesFile is every series a redeliver-webhooks run serves on its /metrics, one TYPE line
// each, sorted.
var sweepSeriesFile = filepath.Join("testdata", "redeliver-webhooks-served-series.txt")

// sweepBankSeries are the JetStream API counter bank's series and the process lifetime beside
// them, which redeliver-webhooks serves on the address ENVOY_METRICS_ADDR names.
var sweepBankSeries = []string{
	"# TYPE envoy_jetstream_api_answers_total counter", "# TYPE envoy_jetstream_api_attempts_total counter",
	"# TYPE envoy_jetstream_api_cut_timestamp_seconds gauge", "# TYPE envoy_jetstream_api_cut_valid gauge",
	"# TYPE envoy_jetstream_api_lifetime_id gauge", "# TYPE envoy_jetstream_api_lifetime_start_seconds gauge",
	"# TYPE envoy_jetstream_api_raw_refusals_total counter", "# TYPE envoy_jetstream_api_unresolved_balance gauge",
	"# TYPE envoy_jetstream_operation_outcomes_total counter",
}

// requireDispatchDatabase fails t where no Postgres server is named, rather than letting
// storetest.Open skip it: a redeliver-webhooks run opens the database the GitHub rate limits live
// in, so a run of these rows without one would prove nothing.
func requireDispatchDatabase(t *testing.T) {
	t.Helper()
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is required: a redeliver-webhooks run opens the database the GitHub rate limits live in", storetest.DatabaseURLEnv)
	}
}

// bankScrapes is the client the rows read a program's /metrics with, on a transport of its own, so
// another test's server closing the default transport's idle connections fails no read.
var bankScrapes = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// scrapeMetrics is the body of url, a program's /metrics, which must answer 200.
func scrapeMetrics(t *testing.T, url string) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := bankScrapes.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d: %v\n%s", url, response.StatusCode, err, body)
	}
	return string(body)
}

// servedMetrics is the /metrics URL of the address process logged that it serves its registry on
// (internal/metrics.Serve's "metrics listening on"), which names the port the kernel chose for a
// port of 0.
func servedMetrics(t *testing.T, process *cmdtest.Process) string {
	t.Helper()
	_, rest, found := strings.Cut(process.Output.String(), "metrics listening on ")
	address := strings.FieldsFunc(rest, func(r rune) bool { return r == '"' || unicode.IsSpace(r) })
	if !found || len(address) == 0 {
		t.Fatalf("the process opened no metrics endpoint on ENVOY_METRICS_ADDR:\n%s", process.Output.String())
	}
	return "http://" + address[0] + "/metrics"
}

// heldSweep is a run of `envoy-dispatch redeliver-webhooks --since 1h` that the test holds at its
// final GitHub call: the redelivery request of the one failed delivery the App webhook's fake lists,
// or, with --dry-run, which requests no redelivery, the listing. It serves its JetStream API bank on
// metrics, the address its ENVOY_METRICS_ADDR of port 0 bound, and names its inboxes under prefix
// (DISPATCH_NATS_INBOX_PREFIX).
type heldSweep struct {
	process *cmdtest.Process
	proxy   *heldRedeliveryProxy
	webhook *githubapptest.Webhook
	failed  githubapptest.Delivery
	metrics string
	prefix  string
}

// startHeldSweep starts a held run on the NATS at natsURL, against a database of its own, and
// returns once its final GitHub call is held. By then it has connected, read the stream's subjects
// and opened its state bucket, and every request it made is in the bank it serves, since it serves
// the bank before it connects.
func startHeldSweep(t *testing.T, natsURL, prefix string, dryRun bool) *heldSweep {
	t.Helper()
	key, pemText := githubapptest.Key(t)
	const clientID = "Iv1.jsapi"
	webhook := githubapptest.NewWebhook(t, &key.PublicKey, clientID, nil)
	failed := webhook.Record(githubapptest.Attempt{GUID: "guid-jsapi", Event: "push", Payload: []byte(`{}`)},
		"", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Minute))
	final, after := redeliveryRequest, []string(nil)
	if dryRun {
		final, after = deliveriesListing, []string{"--dry-run"}
	}
	proxy := startHeldRedeliveryProxy(t, webhook.URL(), final)
	env := githubAppEnv(t, proxy.server.URL)
	env["DISPATCH_APP_CLIENT_ID"] = clientID
	env["DISPATCH_APP_PEM_B64"] = base64.StdEncoding.EncodeToString([]byte(pemText))
	env["NATS_URLS"] = natsURL
	env["DATABASE_URL"] = databaseURLOf(t, storetest.Open(t))
	env["DISPATCH_NATS_INBOX_PREFIX"] = prefix
	env["ENVOY_METRICS_ADDR"] = net.JoinHostPort(testport.LoopbackIP().String(), "0")
	process := startRedeliverWebhooks(t, cmdtest.Build(t, "envoy-dispatch"), env, after...)
	exited := testwait.Until(t, "redeliver-webhooks to make its final GitHub call", func() (bool, bool) {
		select {
		case <-proxy.held:
			return false, true
		case <-process.Exited:
			return true, true
		default:
			return false, false
		}
	})
	if exited {
		t.Fatalf("redeliver-webhooks exited before its final GitHub call:\n%s", process.Output.String())
	}
	sweep := &heldSweep{process: process, proxy: proxy, webhook: webhook, failed: failed, metrics: servedMetrics(t, process), prefix: prefix}
	t.Logf("redeliver-webhooks %v: inbox prefix %s; served metrics %s", after, prefix, sweep.metrics)
	return sweep
}

// finish releases the held call and requires the run to exit 0, the redelivery asked for once
// where the run was no dry run.
func (s *heldSweep) finish(t *testing.T, dryRun bool) {
	t.Helper()
	s.proxy.Release()
	s.process.WaitExit(t, "its final GitHub call was released")
	if code := s.process.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("redeliver-webhooks exited %d:\n%s", code, s.process.Output.String())
	}
	want := []int64{s.failed.ID}
	if dryRun {
		want = nil
	}
	if got := s.webhook.Requests(); !slices.Equal(got, want) {
		t.Fatalf("GitHub got redelivery requests %v, want %v:\n%s", got, want, s.process.Output.String())
	}
}

// apiCut is one scrape of a program's JetStream API counter bank: by family, the attempts A, the
// answers R summed over their codes, the proved raw refusals F, each summed over origin and caller,
// and the unresolved balance B; the cut's timestamp, the lifetime's start and its four id parts.
type apiCut struct {
	attempts, answers, refusals, balance map[string]int64
	at, start                            float64
	lifetime                             [4]uint64
}

// familyTotal is the total of by over its families.
func familyTotal[V int | int64](by map[string]V) int64 {
	var total int64
	for _, count := range by {
		total += int64(count)
	}
	return total
}

// sampleLabel is the value of the label name of a sample's labels, the text after its `{`.
func sampleLabel(labels, name string) string {
	for _, label := range strings.Split(strings.TrimSuffix(labels, "}"), ",") {
		if key, value, ok := strings.Cut(label, "="); ok && key == name {
			return strings.Trim(value, `"`)
		}
	}
	return ""
}

// readAPICut reads the bank from body, a /metrics answer, and fails t unless it serves the bank
// whole: a valid cut, the four lifetime parts and the start, a cut timestamp no earlier than the
// start, and for each family a balance that is A - R - F.
func readAPICut(t *testing.T, body string) apiCut {
	t.Helper()
	cut := apiCut{attempts: map[string]int64{}, answers: map[string]int64{}, refusals: map[string]int64{}, balance: map[string]int64{}}
	parts, valid := 0, false
	for line := range strings.Lines(body) {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.HasPrefix(line, "#") {
			continue
		}
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			t.Fatalf("read the sample %q: %v", line, err)
		}
		name, labels, _ := strings.Cut(fields[0], "{")
		family := sampleLabel(labels, "family")
		switch name {
		case bus.JetStreamAPIAttemptsMetric:
			cut.attempts[family] += int64(value)
		case bus.JetStreamAPIAnswersMetric:
			cut.answers[family] += int64(value)
		case bus.JetStreamAPIRawRefusalsMetric:
			cut.refusals[family] += int64(value)
		case bus.JetStreamAPIBalanceMetric:
			cut.balance[family] += int64(value)
		case bus.JetStreamAPICutTimestampMetric:
			cut.at = value
		case bus.JetStreamAPICutValidMetric:
			valid = value == 1
		case metrics.LifetimeStartMetric:
			cut.start = value
		case metrics.LifetimeIDMetric:
			part, err := strconv.Atoi(sampleLabel(labels, "part"))
			if err != nil || part < 0 || part >= len(cut.lifetime) {
				t.Fatalf("a lifetime id sample with no part 0 to 3: %q", line)
			}
			cut.lifetime[part] = uint64(value)
			parts++
		}
	}
	if !valid || parts != len(cut.lifetime) || cut.start <= 0 || cut.at < cut.start || len(cut.balance) == 0 {
		t.Fatalf("no whole JetStream API cut is served: valid %t, %d lifetime id parts, lifetime start %v, cut at %v, %d family balances:\n%s",
			valid, parts, cut.start, cut.at, len(cut.balance), body)
	}
	for family, balance := range cut.balance {
		if want := cut.attempts[family] - cut.answers[family] - cut.refusals[family]; balance != want {
			t.Fatalf("the cut's balance of %s is %d, want A-R-F %d", family, balance, want)
		}
	}
	return cut
}

// recordedUnder is what recorder holds under prefix, by family, read after a flush, which on the
// one server records every request the server received before the flush began.
func recordedUnder(t *testing.T, recorder *jsapitap.Recorder, prefix string) map[string]int {
	t.Helper()
	if err := recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatalf("flush the API recorder: %v", err)
	}
	families := map[string]int{}
	for _, subject := range recorder.Subjects()[prefix] {
		families[bus.JetStreamAPIFamily(subject)]++
	}
	return families
}

// bracketed is a cut and the recorder's requests under the program's prefix read just before it
// and just after it.
type bracketed struct {
	cut           apiCut
	before, after map[string]int
}

// cutBetweenReads reads a cut between two reads of the recorder and holds, for each family, the
// reconciliation at it: answers <= the recorder's requests <= A - F. An answer reached the program
// after the server received its request, so the later read holds that request; a request the
// earlier read holds was sent before the cut, and its attempt counts before its send. A request
// the program sends while the cut is read reaches the later read alone, so no request in flight
// breaks the chain, and with none the two reads are the same.
func cutBetweenReads(t *testing.T, recorder *jsapitap.Recorder, prefix string, scrape func() string) bracketed {
	t.Helper()
	read := bracketed{before: recordedUnder(t, recorder, prefix)}
	read.cut = readAPICut(t, scrape())
	read.after = recordedUnder(t, recorder, prefix)
	families := map[string]bool{}
	for _, by := range []map[string]int64{read.cut.attempts, read.cut.answers, read.cut.refusals} {
		for family := range by {
			families[family] = true
		}
	}
	for _, by := range []map[string]int{read.before, read.after} {
		for family := range by {
			families[family] = true
		}
	}
	for family := range families {
		a, r, f := read.cut.attempts[family], read.cut.answers[family], read.cut.refusals[family]
		if r > int64(read.after[family]) || int64(read.before[family]) > a-f {
			t.Fatalf("%s under %s: answers %d <= the recorder's requests (%d before the cut, %d after it) <= A-F %d does not hold",
				family, prefix, r, read.before[family], read.after[family], a-f)
		}
	}
	return read
}

// zeroCut is the documented opening of a lifetime's first interval: the zero tuple at the
// lifetime's start, before any request, which the recorder, started before the process, also holds
// none of.
func zeroCut(of bracketed) bracketed {
	return bracketed{cut: apiCut{start: of.cut.start, at: of.cut.start, lifetime: of.cut.lifetime}}
}

// requireEndpointBounds holds two cuts of one lifetime to D5's bounds: with B0 and B1 their
// balances and dA, dR and dF what moved between them, the requests S the program's sends delivered
// between the cuts lie in max(0, dR-B0) <= S <= dR+B1, and dR+B1 is B0+dA-dF. The recorder bounds S
// from below by the later cut's earlier read less the earlier cut's later read, and from above by
// the later cut's later read less the earlier cut's earlier read; never an equality after
// subtracting operation counts.
func requireEndpointBounds(t *testing.T, what string, opening, closing bracketed) {
	t.Helper()
	o, c := opening.cut, closing.cut
	if o.lifetime != c.lifetime || o.start != c.start || c.at <= o.at {
		t.Fatalf("%s: an incomplete interval, lifetime %v started %v at %v, then lifetime %v started %v at %v", what, o.lifetime, o.start, o.at, c.lifetime, c.start, c.at)
	}
	dA, dR, dF := familyTotal(c.attempts)-familyTotal(o.attempts), familyTotal(c.answers)-familyTotal(o.answers), familyTotal(c.refusals)-familyTotal(o.refusals)
	b0, b1 := familyTotal(o.balance), familyTotal(c.balance)
	lower, upper := max(0, dR-b0), b0+dA-dF
	least, most := familyTotal(closing.before)-familyTotal(opening.after), familyTotal(closing.after)-familyTotal(opening.before)
	if dA < 0 || dR < 0 || dF < 0 || upper != dR+b1 || most < lower || least > upper {
		t.Fatalf("%s: endpoint bounds %d <= S <= %d against the recorder's %d to %d failed; B0=%d B1=%d dA=%d dR=%d dF=%d", what, lower, upper, least, most, b0, b1, dA, dR, dF)
	}
	t.Logf("%s: B0=%d B1=%d dA=%d dR=%d dF=%d; %d <= S <= %d, the recorder's %d to %d; elapsed %.6fs", what, b0, b1, dA, dR, dF, lower, upper, least, most, c.at-o.at)
}

// The redelivery sweep's own process, whose identity, lifetime and bank exist before its
// bus.Connect, counts every JetStream API request the server received from it: the one recorder
// of $JS.API.> starts before the process, which names its inboxes under a prefix of its own and
// serves its bank on ENVOY_METRICS_ADDR. While the stub GitHub holds the run's final call, the
// redelivery request, the test reads /metrics twice. The first request the server received counts
// in the first cut, which, read against the lifetime's zero cut at its start, keeps the endpoint
// bounds, so the bank was in place before the first request; the second cut keeps them against
// the first. Then the test releases the call, and the run exits 0 with the delivery redelivered.
func TestTheRedeliverySweepCountsEveryJetStreamAPIRequestTheServerSaw(t *testing.T) {
	t.Parallel()
	requireDispatchDatabase(t)
	_, natsURL := multiprocessNATS(t)
	const prefix = "_INBOX_jsapi_sweep"
	recorder := testnats.RecordJSAPI(t, natsURL, prefix)
	sweep := startHeldSweep(t, natsURL, prefix, false)
	scrape := func() string { return scrapeMetrics(t, sweep.metrics) }

	held := cutBetweenReads(t, recorder, prefix, scrape)
	subjects := recorder.Subjects()[prefix]
	if len(subjects) == 0 || familyTotal(held.cut.attempts) == 0 {
		t.Fatalf("the held run sent %d requests under %s and counted %d attempts, want both nonzero", len(subjects), prefix, familyTotal(held.cut.attempts))
	}
	first := bus.JetStreamAPIFamily(subjects[0])
	t.Logf("startup: the first request the server received under %s was %s; the held cut counts A=%d R=%d of %s, of which the recorder holds %d",
		prefix, subjects[0], held.cut.attempts[first], held.cut.answers[first], first, held.before[first])
	requireEndpointBounds(t, "the lifetime's zero cut to the held final GitHub call", zeroCut(held), held)
	again := cutBetweenReads(t, recorder, prefix, scrape)
	requireEndpointBounds(t, "two cuts while the final GitHub call is held", held, again)
	heldCut := listenertest.MustAPICut(t, scrape())
	// The stopped-marker check opens the bucket before the sweep and reads its absent marker.
	// The sweep then reopens the existing bucket: its legacy lookup, replica/leader read and
	// jetstream handle open add three successful STREAM.INFO requests, one KV lookup operation
	// and one stream-subjects operation. The marker adds one unanswered-key DIRECT.GET.
	wantSweep := map[string]uint64{
		"A STREAM.INFO sdk none":                  8,
		"R STREAM.INFO sdk none 10059":            2,
		"R STREAM.INFO sdk none none":             6,
		"A STREAM.INFO raw kv":                    1,
		"R STREAM.INFO raw kv none":               1,
		"A INFO sdk none":                         1,
		"R INFO sdk none none":                    1,
		"A STREAM.CREATE sdk none":                1,
		"R STREAM.CREATE sdk none none":           1,
		"A CONSUMER.CREATE sdk none":              1,
		"R CONSUMER.CREATE sdk none none":         1,
		"A CONSUMER.DELETE sdk none":              1,
		"R CONSUMER.DELETE sdk none none":         1,
		"A DIRECT.GET sdk none":                   2,
		"R DIRECT.GET sdk none 404":               2,
		"O stream_subjects api coded_error 10059": 1,
		"O stream_subjects api success none":      2,
		"O kv api returned_error none":            1,
		"O kv api success none":                   4,
	}
	listenertest.RequireExactAPIDelta(t, "redeliver-webhooks scripted startup, stopped-marker check, bucket open, scan and claim before held GitHub call", listenertest.APIAtStart(heldCut), heldCut, wantSweep)
	againCut := listenertest.MustAPICut(t, scrape())
	listenertest.RequireExactAPIDelta(t, "redeliver-webhooks while final GitHub call is held", heldCut, againCut, map[string]uint64{})
	sweep.finish(t, false)
	if !strings.Contains(sweep.process.Output.String(), " redelivered=1") {
		t.Fatalf("the run does not report the delivery redelivered:\n%s", sweep.process.Output.String())
	}
}

// Every series of redeliver-webhooks' registry (redeliveryMetrics, which the run serves) takes
// each of its labels from a list in code that holds other, and is registered once
// (metricstest.CheckLabels); and a held run serves each of those series once.
func TestEveryNewRedeliverySweepSeriesTakesItsLabelsFromAListOrKeepsThemWhole(t *testing.T) {
	t.Parallel()
	registry, _ := redeliveryMetrics()
	rows := make([]metricstest.Row, 0, len(sweepBankSeries))
	for _, declaration := range sweepBankSeries {
		rows = append(rows, metricstest.Row{Name: strings.Fields(declaration)[2]})
	}
	if err := metricstest.CheckLabels(registry, rows...); err != nil {
		t.Fatalf("redeliver-webhooks' series break the label inventory:\n%v", err)
	}
	requireDispatchDatabase(t)
	_, natsURL := multiprocessNATS(t)
	sweep := startHeldSweep(t, natsURL, "_INBOX_jsapi_sweep_labels", false)
	body := scrapeMetrics(t, sweep.metrics)
	for _, declaration := range sweepBankSeries {
		if count := strings.Count(body, declaration+"\n"); count != 1 {
			t.Errorf("redeliver-webhooks serves %q %d times, want once", declaration, count)
		}
	}
	sweep.finish(t, false)
}

// A held redeliver-webhooks --dry-run serves the series of sweepSeriesFile and no other; -update
// writes the file from what it serves.
func TestTheRedeliverySweepServesEverySeriesOfItsList(t *testing.T) {
	t.Parallel()
	requireDispatchDatabase(t)
	_, natsURL := multiprocessNATS(t)
	sweep := startHeldSweep(t, natsURL, "_INBOX_jsapi_sweep_series", true)
	var served []string
	for line := range strings.Lines(scrapeMetrics(t, sweep.metrics)) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "# TYPE ") {
			served = append(served, line)
		}
	}
	slices.Sort(served)
	text := strings.Join(served, "\n") + "\n"
	if *updateSweepSeries {
		if err := os.WriteFile(sweepSeriesFile, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(sweepSeriesFile)
	if err != nil {
		t.Fatal(err)
	}
	if text != string(raw) {
		t.Fatalf("redeliver-webhooks serves series other than %s's:\n%s", sweepSeriesFile, text)
	}
	sweep.finish(t, true)
}
