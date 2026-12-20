package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The programs, users, inbox prefixes, subjects and secrets of l-v-traffic.
const (
	trafficToken        = "traffic-shared-token"
	trafficGitHubSecret = "traffic-github-secret"
	trafficSlackSecret  = "traffic-slack-secret"
	// The main listener owns the series and label steps. Fault listeners run behind their own
	// relay or proxy; W2 uses the rendered grant and three denies. The windows use an isolated
	// listener so background work from the fault cases cannot introduce a fresh observation.
	trafficMain   = "traffic-main"
	trafficFault  = "traffic-fault"
	trafficDenied = "traffic-denied"
	trafficUnread = "traffic-unread"
	// Each program's inbox prefix, which the one recorder attributes each API request by. The two
	// granted listeners' prefixes sit under _INBOX., the only inbox their grant admits.
	trafficMainPrefix       = "_INBOX_traffic_main"
	trafficFaultPrefix      = "_INBOX_traffic_fault"
	trafficDeniedPrefix     = "_INBOX.traffic_denied"
	trafficRestrictedPrefix = "_INBOX.traffic_restricted"
	trafficUnreadPrefix     = "_INBOX.traffic_unread"
	trafficDispatchPrefix   = "_INBOX_traffic_dispatch"
	// The two GitHub hooks the webhook deliveries come from, and their repository.
	trafficHookA = "530187643"
	trafficHookB = "530187644"
	trafficOwner = "traffic-org"
	trafficRepo  = "traffic-repo"
	// The three W2 denies: an API subject, a stream publish and a NEXT request.
	trafficDeniedAPI   = "$JS.API.CONSUMER.INFO." + bus.Stream + ".denied"
	trafficDeniedTopic = "notifications.team.traffic_denied"
	trafficDeniedNext  = "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + ".denied"
	// trafficOutboxSession is the session whose agent subject Dispatch's relay holds the stream's
	// answers on: only the outbox's fault rows route an event to it.
	trafficOutboxSession = "ses_traffic_outbox"
	// trafficWindow is the maximum gauges' window of this test's listener build
	// (metrics.maxWindowBuild), and trafficPastWindow a wait past it.
	trafficWindow     = 10 * time.Second
	trafficPastWindow = trafficWindow + time.Second
)

// The plugins and versions of the series' registrations: three versions of two plugins.
var (
	trafficPiNew   = trafficPlugin{"@sjawhar/pi-envoy", "11.0.0"}
	trafficPiOld   = trafficPlugin{"@sjawhar/pi-envoy", "10.9.0"}
	trafficClaude  = trafficPlugin{"@sjawhar/claude-envoy", "2.1.0"}
	trafficPlugins = []trafficPlugin{trafficPiNew, trafficPiOld, trafficClaude}
)

type trafficPlugin struct{ name, version string }

// l-v-traffic (docs/architecture.md, "Delivery and traffic series" and the sections after it): every
// series of R4 changes by exactly the change the test computes from its own count of the events it
// makes, on a NATS server of its own, the listener executables of this head's observation build
// with a 10-second maximum window, their webhook routes and Dispatch's server with a Postgres of its
// own, one JetStream API recorder started before either program, and each program's own inbox
// prefix. Each step reads every program's /metrics and the recorder at its completion barrier
// against a cut before it, so the counter bank's interval bounds hold across each step too. Then W1
// (one delivery, several envelopes), the publication rows of t-publishes through the real
// producers with native acknowledgements and deterministic faults, the deregistrations by result
// and caller, W2 (the denied sets) and W3 (the counted migration pages), the windows of the
// maximum gauges, and the label bound over ten times the sessions.
func TestEachTrafficSeriesChangesByItsScriptedEvents(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is required; this process proof must not skip")
	}
	dispatchSlots.reserve(t, 2)
	r := newTrafficRig(t)
	t.Run("series", r.series)
	t.Run("session_consumer_error", r.deletedConsumerError)
	t.Run("unanswered_writes", r.unansweredWrites)
	t.Run("intake_receiver", r.intakeReceiverDeliveries)
	t.Run("W1", r.oneDeliveryManyEnvelopes)
	t.Run("local_no_send", r.localNoSend)
	t.Run("keep_boundaries", r.keepBoundaries)
	t.Run("publications", r.listenerPublications)
	t.Run("internal_contexts", r.internalContexts)
	t.Run("past_withdrawn", r.pastWithdrawn)
	t.Run("mixed_keep", r.mixedKeep)
	t.Run("keep_after_cancel", r.keepAfterCancel)
	t.Run("internal_drain_handover", r.internalDrainHandover)
	t.Run("webhook_publications", r.webhookPublications)
	t.Run("outbox", r.outboxPublications)
	t.Run("deregistrations", r.deregistrations)
	t.Run("W2", r.deniedSets)
	t.Run("W3", func(t *testing.T) {
		t.Parallel()
		liveAPIListingPages(t, r.binary)
	})
	t.Run("windows", r.windows)
	t.Run("labels", r.labelBound)
}

// trafficRig is l-v-traffic's server, recorder, programs and fixtures.
type trafficRig struct {
	server   *testnats.Granted
	admin    *natsgo.Conn
	js       jetstream.JetStream
	stream   jetstream.Stream
	recorder *jsapitap.Recorder
	database *store.Store
	dispatch *dispatchProcess
	// outbox holds the stream's answers to Dispatch's publishes on trafficOutboxSession's agent
	// subject: Dispatch connects through it.
	outbox *testnats.ReplyHoldRelay
	binary string
	main   *listenertest.Listener
	// broker answers the listeners' introspections of the daemon tokens the deregistrations
	// present, and caller signs their proofs.
	broker                     *ciphertokentest.StubBroker
	caller                     *ciphertokentest.Caller
	accountToken               string
	deniedSeed                 string
	unreadSeed                 string
	deniedPublic, unreadPublic string
	events                     *events.Broker
	names                      atomic.Int64
}

// newTrafficRig starts the server, with the two granted users, the recorder, Dispatch, and the
// main listener.
func newTrafficRig(t *testing.T) *trafficRig {
	t.Helper()
	deniedSeed, deniedPublic := testnats.User(t)
	unreadSeed, unreadPublic := testnats.User(t)
	denied := testnats.ListenerGrant(t, trafficDenied)
	denied.Publish.Deny = append(denied.Publish.Deny, trafficDeniedAPI, trafficDeniedTopic, trafficDeniedNext)
	unread := testnats.ListenerGrant(t, trafficUnread)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: deniedPublic, Grant: denied}, testnats.GrantedUser{Public: unreadPublic, Grant: unread})
	recorder := testnats.RecordJSAPI(t, server.AdminURL, trafficRecorderPrefixes()...)
	database := storetest.Open(t)
	outbox := testnats.StartReplyHoldRelay(t, server.AdminURL, contracts.LegacyAgentSubject(trafficOutboxSession))
	dispatch := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: outbox.URL(),
		Env:     map[string]string{"DISPATCH_NATS_INBOX_PREFIX": trafficDispatchPrefix},
	})
	dispatch.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch:\n%s", dispatch.Output.String())
		}
		dispatch.Terminate(t)
		dispatch.WaitExit(t, "SIGTERM")
	})
	admin, js, stream := openTrafficStream(t, server.AdminURL)
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte("the listener's own account token"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &trafficRig{
		server: server, admin: admin, js: js, stream: stream, recorder: recorder, database: database, dispatch: dispatch, outbox: outbox,
		binary: listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
			"github.com/sjawhar/envoy/internal/metrics.maxWindowBuild=" + trafficWindow.String(),
		}}),
		broker: ciphertokentest.NewStubBroker(t), caller: ciphertokentest.NewCaller(t), accountToken: account,
		deniedSeed: deniedSeed, unreadSeed: unreadSeed, events: events.NewBroker(),
		deniedPublic: deniedPublic, unreadPublic: unreadPublic,
	}
	r.main = r.start(t, trafficListener{machine: trafficMain, url: server.AdminURL, prefix: trafficMainPrefix, webhooks: true})
	return r
}

// openTrafficStream opens the real stream a program has booted and adds the fixture's subject
// outside the deployed families, as newRecipientsRig does.
func openTrafficStream(t *testing.T, url string) (*natsgo.Conn, jetstream.JetStream, jetstream.Stream) {
	t.Helper()
	admin := testnats.Connect(t, url)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	stream := testwait.Until(t, "the notification stream the program makes", func() (jetstream.Stream, bool) {
		stream, err := js.Stream(testwait.Context(t), bus.Stream)
		return stream, err == nil
	})
	config := stream.CachedInfo().Config
	config.Subjects = append(config.Subjects, recipientsOther)
	if stream, err = js.UpdateStream(testwait.Context(t), config); err != nil {
		t.Fatalf("add the fixture's other-family subject: %v", err)
	}
	return admin, js, stream
}

// trafficListener is how the rig starts one listener: its machine id, the NATS URL it dials (the
// server's, a relay's or a proxy's), the nkey seed of a granted user or none for the admin the URL
// names, its inbox prefix, whether it serves the webhook routes and admits the broker's tokens,
// the holds it starts with, and settings of its own. A listener of a granted user starts on the
// server as the rig left it: the main listener's start provisioned it as the admin, and a granted
// user may not read the fixture's marker stream.
type trafficListener struct {
	machine, url, seed, prefix string
	webhooks, broker           bool
	holds                      []string
	env                        []string
}

// start starts spec's listener of the rig's build, logs its output when the test fails, and, with
// no holds, waits until it answers 200 on /healthz.
func (r *trafficRig) start(t *testing.T, spec trafficListener) *listenertest.Listener {
	t.Helper()
	env := []string{"ENVOY_INBOX_PREFIX=" + spec.prefix}
	if spec.seed != "" {
		env = append(env, bus.NkeySeedEnvVar+"="+spec.seed)
	}
	if spec.webhooks {
		env = append(env, "ENVOY_WEBHOOKS=github,slack", "ENVOY_GITHUB_WEBHOOK_SECRET="+trafficGitHubSecret,
			"ENVOY_SLACK_SIGNING_SECRET="+trafficSlackSecret, "ENVOY_REVIEWER_APP_ID=1")
	}
	if spec.broker {
		env = append(env, "ENVOY_AGENT_SECRETS_URL="+r.broker.Server.URL, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+r.accountToken)
	}
	listener := listenertest.Start(t, listenertest.Options{
		Binary: r.binary, NATSURL: spec.url, MachineID: spec.machine, Token: trafficToken, Observe: true,
		PublicURL: spec.broker, Holds: spec.holds, Env: append(env, spec.env...), Unprovisioned: spec.seed != "",
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener %s:\n%s", spec.machine, listener.Output.String())
		}
	})
	if len(spec.holds) == 0 {
		listener.WaitForOutput(t, liveAPIReady)
		listener.AwaitHealthy(t)
	}
	return listener
}

// name is a name no other step of this run uses: prefix and a number.
func (r *trafficRig) name(prefix string) string {
	return fmt.Sprintf("%s%d", prefix, r.names.Add(1))
}

// trafficProgram is one program whose JetStream API cuts a step brackets: its name, the inbox
// prefix the recorder attributes its requests by, and a read of its /metrics.
type trafficProgram struct {
	name, prefix string
	metrics      func(t *testing.T) string
}

// listenerProgram is listener's program, its inbox prefix prefix.
func listenerProgram(listener *listenertest.Listener, name, prefix string) trafficProgram {
	return trafficProgram{name: name, prefix: prefix, metrics: func(t *testing.T) string { return listener.Metrics(t) }}
}

// dispatchProgram is Dispatch's program.
func (r *trafficRig) dispatchProgram() trafficProgram {
	return trafficProgram{name: "Dispatch", prefix: trafficDispatchPrefix, metrics: func(t *testing.T) string {
		return string(r.dispatch.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
	}}
}

// recordedBy is the recorder's requests under prefix by API family, once every request the server
// received before the call has reached the recorder.
func (r *trafficRig) recordedBy(t *testing.T, prefix string) map[string]uint64 {
	t.Helper()
	if err := r.recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	counts := make(map[string]uint64)
	for _, subject := range r.recorder.Subjects()[prefix] {
		counts[bus.JetStreamAPIFamily(subject)]++
	}
	return counts
}

// trafficCut is one program's JetStream API cut between two reads of the recorder: before it the
// requests the recorder held under the program's prefix, after it those it held once the cut was
// read, by family.
type trafficCut struct {
	cut           listenertest.APICut
	before, after map[string]uint64
}

// apiCut reads p's cut, bracketed by the recorder, and holds it to answers <= recorder requests <=
// A - F for each family.
func (r *trafficRig) apiCut(t *testing.T, p trafficProgram) trafficCut {
	t.Helper()
	before := r.recordedBy(t, p.prefix)
	body := p.metrics(t)
	after := r.recordedBy(t, p.prefix)
	cut := readRecordedAPICut(t, body, after)
	for family, total := range cut.Families {
		if total.R > after[family] || before[family] > total.A-total.F {
			t.Fatalf("%s %s: answers %d <= recorder [%d,%d] <= A-F %d failed", p.name, family, total.R, before[family], after[family], total.A-total.F)
		}
	}
	return trafficCut{cut: cut, before: before, after: after}
}

// requireAPIWindow holds p's window from opening to closing to the counter bank's interval bounds
// (docs/architecture.md, "The counter bank"): a complete interval of one lifetime, and requests the
// recorder holds in the window, S, which the two brackets bound from both sides, that meet
// max(0, dR-B0) <= S <= dR+B1 = B0+dA-dF in each family. A family the recorder saw requests of in
// the window that the bank never counted fails too.
func requireAPIWindow(t *testing.T, what string, p trafficProgram, opening, closing trafficCut) {
	t.Helper()
	bounds, err := listenertest.APIInterval(opening.cut, closing.cut)
	if err != nil {
		t.Fatalf("%s: %s's API interval is incomplete: %v", what, p.name, err)
	}
	families := slices.Collect(maps.Keys(bounds))
	for family := range closing.after {
		if _, counted := bounds[family]; !counted {
			families = append(families, family)
		}
	}
	for _, family := range families {
		b := bounds[family]
		var low uint64
		if closing.before[family] > opening.after[family] {
			low = closing.before[family] - opening.after[family]
		}
		high := closing.after[family] - opening.before[family]
		if max(low, b.Lower) > min(high, b.Upper) {
			t.Fatalf("%s: %s %s: no recorder count S in [%d,%d] meets max(0,dR-B0)=%d <= S <= dR+B1=%d (%+v)", what, p.name, family, low, high, b.Lower, b.Upper, b)
		}
	}
}

// measured runs work between two bracketed cuts of each of programs, work ending at its own
// completion barrier, and holds each program's window to the counter bank's interval bounds
// (requireAPIWindow).
func (r *trafficRig) measured(t *testing.T, what string, programs []trafficProgram, work func()) {
	t.Helper()
	opening := make([]trafficCut, len(programs))
	for i, p := range programs {
		opening[i] = r.apiCut(t, p)
	}
	work()
	for i, p := range programs {
		requireAPIWindow(t, what, p, opening[i], r.apiCut(t, p))
	}
}

// trafficSamples is a /metrics body's samples, each by its series as the body writes it: the name
// and the label text.
func trafficSamples(body string) map[string]float64 {
	samples := make(map[string]float64)
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cut := strings.LastIndexByte(line, ' ')
		if cut < 0 {
			continue
		}
		value, err := strconv.ParseFloat(line[cut+1:], 64)
		if err != nil {
			continue
		}
		samples[line[:cut]] = value
	}
	return samples
}

// seriesName is series' metric name: its text before the labels.
func seriesName(series string) string {
	name, _, _ := strings.Cut(series, "{")
	return name
}

// sumSamples adds the samples of each body by series: the reading of a counter across listeners.
func sumSamples(bodies ...map[string]float64) map[string]float64 {
	sum := make(map[string]float64)
	for _, body := range bodies {
		for series, value := range body {
			sum[series] += value
		}
	}
	return sum
}

// changeOf is the change of each series of names from before to after, a series either leaves out
// counting as 0, with every unchanged series left out.
func changeOf(before, after map[string]float64, names []string) map[string]float64 {
	change := make(map[string]float64)
	for _, body := range []map[string]float64{before, after} {
		for series := range body {
			if !slices.Contains(names, seriesName(series)) {
				continue
			}
			if d := after[series] - before[series]; d != 0 {
				change[series] = d
			}
		}
	}
	return change
}

// requireChange fails unless every series of names changed from before to after by exactly want,
// a series want leaves out by 0, and after serves each series want names.
func requireChange(t *testing.T, what string, before, after map[string]float64, names []string, want map[string]float64) {
	t.Helper()
	got := changeOf(before, after, names)
	expected := make(map[string]float64)
	for series, d := range want {
		if _, served := after[series]; !served {
			t.Fatalf("%s: the program serves no %s, want it changed by %v", what, series, d)
		}
		if d != 0 {
			expected[series] = d
		}
	}
	if !maps.Equal(got, expected) {
		t.Fatalf("%s: the series changed by\n%s\nwant\n%s", what, describeChange(got), describeChange(expected))
	}
	t.Logf("%s: expected and observed\n%s", what, describeChange(got))
}

// describeChange writes change one series a line, in order.
func describeChange(change map[string]float64) string {
	var lines []string
	for _, series := range slices.Sorted(maps.Keys(change)) {
		lines = append(lines, fmt.Sprintf("  %s %+g", series, change[series]))
	}
	if len(lines) == 0 {
		return "  (none)"
	}
	return strings.Join(lines, "\n")
}

// awaitChange waits until every series of want has changed from before by at least its value, by
// read, and answers the reading then: a program counts an event once it has made it, a moment after
// the test sees the event, and the exact assertion after the wait catches every count past it.
func awaitChange(t *testing.T, what string, before map[string]float64, want map[string]float64, read func() map[string]float64) map[string]float64 {
	t.Helper()
	var after map[string]float64
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool {
		after = read()
		for series, d := range want {
			if d > 0 && after[series]-before[series] < d || d < 0 && after[series]-before[series] > d {
				return false
			}
		}
		return true
	}) {
		t.Logf("%s: accounting did not reach its expected change within one minute", what)
	}
	return after
}

// The R4 series of the listener the series steps hold exactly, apart from the stored message sizes
// and the stored counts, which only the stored-size step holds whole.
var (
	trafficCounted = []string{
		"envoy_registrations_total", "envoy_session_starts_total", "envoy_session_ends_total",
		"envoy_session_topics_count", "envoy_session_topics_sum", "envoy_role_sends_total", "envoy_relay_replies_total",
		"envoy_webhook_deliveries_total", "envoy_webhook_body_bytes_count", "envoy_webhook_body_bytes_sum",
		"envoy_ci_observations_total", "envoy_session_deregistrations_total",
		bus.LogicalPublishesMetric, bus.LogicalPublishRecordsMetric, bus.LogicalPublishRetriesMetric,
		"envoy_live_sessions", "envoy_roles_held",
	}
	trafficStored    = []string{"envoy_stream_messages_stored_total", "envoy_stream_message_size_bytes_count"}
	trafficSizes     = []string{"envoy_stream_messages_stored_total", "envoy_stream_message_size_bytes_count", "envoy_stream_message_size_bytes_sum"}
	trafficPublished = []string{bus.LogicalPublishesMetric, bus.LogicalPublishRecordsMetric, bus.LogicalPublishRetriesMetric}
)

func registrationCell(plugin trafficPlugin, resume string) string {
	return fmt.Sprintf(`envoy_registrations_total{plugin=%q,plugin_version=%q,resume=%q}`, plugin.name, plugin.version, resume)
}

func liveSessionsCell(plugin trafficPlugin) string {
	return fmt.Sprintf(`envoy_live_sessions{plugin=%q,plugin_version=%q}`, plugin.name, plugin.version)
}

func roleSendCell(path, caller string) string {
	return fmt.Sprintf(`envoy_role_sends_total{path=%q,caller=%q}`, path, caller)
}

func relayReplyCell(word string) string {
	return fmt.Sprintf(`envoy_relay_replies_total{word=%q}`, word)
}

func webhookCell(route, event, hook, action, result string) string {
	return fmt.Sprintf(`envoy_webhook_deliveries_total{route=%q,event=%q,hook=%q,action=%q,result=%q}`, route, event, hook, action, result)
}

func deregistrationCell(result, caller string) string {
	return fmt.Sprintf(`envoy_session_deregistrations_total{result=%q,caller=%q}`, result, caller)
}

func logicalCell(producer, transport string) string {
	return fmt.Sprintf(`%s{producer=%q,transport=%q}`, bus.LogicalPublishesMetric, producer, transport)
}

func recordsCell(producer string) string {
	return fmt.Sprintf(`%s{producer=%q}`, bus.LogicalPublishRecordsMetric, producer)
}

func retriesCell(producer string) string {
	return fmt.Sprintf(`%s{producer=%q}`, bus.LogicalPublishRetriesMetric, producer)
}

// published is one producer's expected change of the three publication counters.
func published(producer, transport string, logical, records, retries float64) map[string]float64 {
	want := map[string]float64{recordsCell(producer): records, retriesCell(producer): retries}
	if transport != "" {
		want[logicalCell(producer, transport)] = logical
	}
	return want
}

// trafficIssueCopies reads outbox issue events' project-keyed owner copies
// (contracts.DispatchIssueSubject) from evidence of the test's own, never from the counters under
// test: each send the wire shows on their subjects, and the messages the stream stores there. No
// fixture holds or drops a reply on those subjects, so the server answers every send: one that
// stored its copy is a record, and one answered with that copy already stored, or refused, a retry.
type trafficIssueCopies struct {
	admin  *natsgo.Conn
	stream jetstream.Stream
	wire   *natsgo.Subscription
	sends  map[string]int
}

// trafficIssueCopyCount is what the wire and the stream hold of some project-keyed subjects.
type trafficIssueCopyCount struct{ sends, stored int }

// watchIssueCopies follows the project-keyed subjects subject matches from now on.
func watchIssueCopies(t *testing.T, admin *natsgo.Conn, stream jetstream.Stream, subject string) *trafficIssueCopies {
	t.Helper()
	wire, err := admin.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wire.Unsubscribe() })
	if err := admin.Flush(); err != nil {
		t.Fatal(err)
	}
	return &trafficIssueCopies{admin: admin, stream: stream, wire: wire, sends: make(map[string]int)}
}

// count reads the sends seen on subjects since the watch began and what the stream stores there.
func (c *trafficIssueCopies) count(t *testing.T, subjects ...string) trafficIssueCopyCount {
	t.Helper()
	if err := c.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	pending, _, err := c.wire.Pending()
	if err != nil {
		t.Fatal(err)
	}
	for range pending {
		msg, err := c.wire.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		c.sends[msg.Subject]++
	}
	var n trafficIssueCopyCount
	for _, subject := range subjects {
		n.sends += c.sends[subject]
		info, err := c.stream.Info(testwait.Context(t), jetstream.WithSubjectFilter(subject))
		if err != nil {
			t.Fatalf("read what the stream stores on %s: %v", subject, err)
		}
		n.stored += int(info.State.Subjects[subject])
	}
	return n
}

// since is what the copies added to the outbox's publication counters since mark: their records
// and retries, and no logical publication, which counts once per event.
func (n trafficIssueCopyCount) since(mark trafficIssueCopyCount) map[string]float64 {
	records := n.stored - mark.stored
	return published(bus.ProducerDispatchOutbox, "", 0, float64(records), float64(n.sends-mark.sends-records))
}

// await waits until read's publication series changed since before by base plus what the copies on
// subjects added since mark, once they were sent at least sent times, and then requires that change
// as requireChange does.
func (c *trafficIssueCopies) await(t *testing.T, what string, before, base map[string]float64, mark trafficIssueCopyCount, sent int, read func() map[string]float64, subjects ...string) {
	t.Helper()
	var after, want map[string]float64
	settled := testwait.Holds(time.Minute, testwait.Poll, func() bool {
		now := c.count(t, subjects...)
		want = adding(base, now.since(mark))
		after = read()
		expected := make(map[string]float64)
		for series, d := range want {
			if d != 0 {
				expected[series] = d
			}
		}
		return now.sends-mark.sends >= sent && maps.Equal(changeOf(before, after, trafficPublished), expected)
	})
	if sends := c.count(t, subjects...).sends - mark.sends; sends < sent {
		t.Fatalf("%s: the wire shows %d sends of the project-keyed owner copies on %v, want at least %d", what, sends, subjects, sent)
	}
	if !settled {
		t.Logf("%s: accounting did not reach its expected change within one minute", what)
	}
	requireChange(t, what, before, after, trafficPublished, want)
}

// issueKeyOf reads the issue key of the outbox event id.
func (r *trafficRig) issueKeyOf(t *testing.T, id int64) string {
	t.Helper()
	var key string
	if err := r.database.Pool.QueryRow(testwait.Context(t), `select issue_key from events where id=$1`, id).Scan(&key); err != nil {
		t.Fatalf("read the issue key of event %d: %v", id, err)
	}
	return key
}

// adding adds the changes of parts, series by series.
func adding(parts ...map[string]float64) map[string]float64 {
	all := make(map[string]float64)
	for _, part := range parts {
		for series, d := range part {
			all[series] += d
		}
	}
	return all
}

// trafficSession is one session the steps register: its id, plugin, whether its registration
// carries a resume point, its topics, and its client instance id, if any.
type trafficSession struct {
	id       string
	plugin   trafficPlugin
	resume   bool
	topics   []string
	instance string
}

// register registers s through listener's /v1/interests/subscribe, with a session consumer of its
// own, and requires 200.
func register(t *testing.T, listener *listenertest.Listener, s trafficSession) {
	t.Helper()
	if status, answer := listener.Call(t, http.MethodPost, "/v1/interests/subscribe", trafficRegistrationBody(t, s)); status != http.StatusOK {
		t.Fatalf("register %s: %d %s", s.id, status, answer)
	}
}

func trafficRegistrationBody(t *testing.T, s trafficSession) string {
	t.Helper()
	delivery := map[string]any{"consumer": true, "epoch": "traffic-1"}
	if s.resume {
		delivery["resume"] = map[string]any{"stream_id": "traffic-earlier-stream", "seq": 3}
	}
	body := map[string]any{
		"session_id": s.id, "self_subscribed": true, "topics": append([]string{}, s.topics...), "delivery": delivery,
		"plugin": s.plugin.name, "plugin_version": s.plugin.version,
	}
	if s.instance != "" {
		body["client_instance_id"] = s.instance
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// callOK posts body to path on listener with the shared token and requires want.
func callOK(t *testing.T, listener *listenertest.Listener, path, body string, want int) string {
	t.Helper()
	status, answer := listener.Call(t, http.MethodPost, path, body)
	if status != want {
		t.Fatalf("POST %s with %s answered %d, want %d: %s", path, body, status, want, answer)
	}
	return answer
}

// trafficStandIns are the stand-ins of the sessions a step relays to, whose replies the relay
// replies series counts.
type trafficStandIns []*listenertest.StandIn

// sent sums replies to frames, excluding connection probes answered outside the relay.
func (s trafficStandIns) sent() map[string]float64 {
	sent := make(map[string]float64)
	for _, word := range []string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak} {
		for _, standIn := range s {
			n := standIn.Sent(word)
			if word == bus.RelayReplyDone {
				n -= standIn.Probes()
			}
			sent[relayReplyCell(word)] += float64(n)
		}
	}
	return sent
}

// metricsSettled brackets the metrics read with the stand-ins' frame-reply counts.
func (s trafficStandIns) metricsSettled(t *testing.T, listener *listenertest.Listener) (map[string]float64, map[string]float64) {
	t.Helper()
	type reading struct{ samples, sent map[string]float64 }
	read := testwait.Until(t, "a reading of the listener with no reply sent around it", func() (reading, bool) {
		before := s.sent()
		samples := trafficSamples(listener.Metrics(t))
		return reading{samples, before}, maps.Equal(before, s.sent())
	})
	return read.samples, read.sent
}

// storedSince is how many messages of each family the stream holds past head and through last.
func (r *trafficRig) storedSince(t *testing.T, head, last uint64) map[string]int {
	t.Helper()
	families := make(map[string]int)
	for sequence := head + 1; sequence <= last; sequence++ {
		message, err := r.stream.GetMsg(testwait.Context(t), sequence)
		if err != nil {
			continue
		}
		families[bus.SubjectFamily(message.Subject)]++
	}
	return families
}

// lastSequence is the stream's last sequence now.
func (r *trafficRig) lastSequence(t *testing.T) uint64 {
	t.Helper()
	info, err := r.stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq
}

// storedWant is the change of the stored count and the size histogram's count by family that
// families makes.
func storedWant(families map[string]int) map[string]float64 {
	want := make(map[string]float64)
	for family, n := range families {
		want[fmt.Sprintf(`envoy_stream_messages_stored_total{family=%q}`, family)] = float64(n)
		want[fmt.Sprintf(`envoy_stream_message_size_bytes_count{family=%q}`, family)] = float64(n)
	}
	return want
}

// storeSized stores an envelope on subject whose stored size, its subject and its data with no
// header, is size, and answers its sequence.
func (r *trafficRig) storeSized(t *testing.T, subject string, size int) uint64 {
	t.Helper()
	envelope := contracts.Envelope{EventID: id.New(), Source: "envoy", SourceEventID: id.New(), TraceID: id.New(), DedupeKey: id.New(), IssuedAt: time.Now().UnixMilli(), Topic: subject, PayloadSummary: ""}
	if role, _, kept := bus.ParseKeptRoleSubject(subject); kept {
		// A listener-kept, holderless copy raises periodic role wakes. Use the real
		// outbox-kept form, which the sweep deliberately leaves without a wake.
		envelope.EventID = r.name("dispatch-")
		envelope.Source = "dispatch"
		envelope.SourceEventID = strings.TrimPrefix(envelope.EventID, "dispatch-")
		envelope.Topic = contracts.RoleTopicPrefix + role
		envelope.DedupeKey = envelope.EventID
		envelope.TraceID = envelope.EventID
		if kind := bus.ClassifyKeptCopy(envelope); kind != bus.KeptCopyOutbox {
			t.Fatalf("sized kept fixture has kind %v, want the non-waking outbox copy", kind)
		}
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	pad := size - len(subject) - len(data)
	if pad < 0 {
		t.Fatalf("an envelope on %s is %d bytes before any summary, past the size %d", subject, len(subject)+len(data), size)
	}
	envelope.PayloadSummary = strings.Repeat("s", pad)
	if data, err = json.Marshal(envelope); err != nil {
		t.Fatal(err)
	}
	if err := envelope.Validate(); err != nil {
		t.Fatalf("invalid sized-envelope fixture: %v", err)
	}
	if got := len(subject) + len(data); got != size {
		t.Fatalf("the sized envelope is %d bytes, want %d", got, size)
	}
	ack, err := r.js.Publish(testwait.Context(t), subject, data)
	if err != nil {
		t.Fatalf("store a message of %d bytes on %s: %v", size, subject, err)
	}
	return ack.Sequence
}

// caughtUp waits until the census has acknowledged every message the stream holds, and answers the
// stream's last sequence then.
func (r *trafficRig) caughtUp(t *testing.T) uint64 {
	t.Helper()
	return listenertest.CensusCaughtUp(t, r.stream)
}

// logLines is how many lines of listener's output hold every one of parts.
func logLines(listener *listenertest.Listener, parts ...string) int {
	var n int
	for line := range strings.Lines(listener.Output.String()) {
		if holdsAll(line, parts...) {
			n++
		}
	}
	return n
}

// series is the R4 series against the events each of its steps makes, on the main listener and
// Dispatch, each step bracketed by both programs' JetStream API cuts.
func (r *trafficRig) series(t *testing.T) {
	// Not parallel: the steps share processes, sessions and cumulative metric baselines.
	listener := r.main
	programs := []trafficProgram{listenerProgram(listener, trafficMain, trafficMainPrefix), r.dispatchProgram()}
	read := func() map[string]float64 { return trafficSamples(listener.Metrics(t)) }

	// Two header-free stored sizes in every family, including the fixture-only other subject.
	subjects := trafficFamilySubjects()
	if len(subjects) != len(bus.SubjectFamilies()) {
		t.Fatalf("the fixture names %d stored families, want every family %v", len(subjects), bus.SubjectFamilies())
	}
	// Acknowledge the sized agent frames through a real registered receiver; an
	// unknown recipient would leave redeliveries that publish later agent wakes.
	sizeSession := strings.TrimPrefix(subjects["agent"], contracts.AgentTopicPrefix)
	sizeStandIn := listenertest.StartStandIn(t, r.admin, sizeSession, listenertest.Done)
	register(t, listener, trafficSession{id: sizeSession, plugin: trafficPiNew})
	sizes := []int{512, 1024}
	r.caughtUp(t)
	before := read()
	want := make(map[string]float64)
	r.measured(t, "stored sizes", programs, func() {
		for _, family := range bus.SubjectFamilies() {
			subject := subjects[family]
			if subject == "" {
				t.Fatalf("no scripted subject for family %s", family)
			}
			for _, size := range sizes {
				r.storeSized(t, subject, size)
				want[fmt.Sprintf(`envoy_stream_messages_stored_total{family=%q}`, family)]++
				want[fmt.Sprintf(`envoy_stream_message_size_bytes_count{family=%q}`, family)]++
				want[fmt.Sprintf(`envoy_stream_message_size_bytes_sum{family=%q}`, family)] += float64(size)
			}
		}
		r.caughtUp(t)
	})
	requireChange(t, "stored message sizes by family", before, awaitChange(t, "the stored sizes counted", before, want, read), trafficSizes, want)
	sizedReplies := map[string]float64{
		relayReplyCell(bus.RelayReplyReceived): float64(len(sizes)),
		relayReplyCell(bus.RelayReplyDone):     float64(len(sizes)),
	}
	requireChange(t, "the sized agent frames acknowledged before the next step", before,
		awaitChange(t, "the sized agent replies counted", before, sizedReplies, read), []string{"envoy_relay_replies_total"}, sizedReplies)
	if frames := sizeStandIn.Frames(); frames != len(sizes) {
		t.Fatalf("sized agent native frames=%d, want %d", frames, len(sizes))
	}

	// Registrations of three plugin versions, two of them with a resume point, with stated topic
	// counts, one of them renewed; the roles two of them take; and a stand-in for each.
	team := r.name("notifications.team.traffic-")
	sessions := []trafficSession{
		{id: r.name("ses_traffic_series_"), plugin: trafficPiNew, topics: []string{team}},
		{id: r.name("ses_traffic_series_"), plugin: trafficPiNew, resume: true, topics: []string{team, team + "-b"}},
		{id: r.name("ses_traffic_series_"), plugin: trafficPiOld},
		{id: r.name("ses_traffic_series_"), plugin: trafficClaude, resume: true, topics: []string{team, team + "-b", team + "-c"}},
		{id: r.name("ses_traffic_series_"), plugin: trafficClaude, topics: []string{team}},
	}
	var standIns trafficStandIns
	for i, s := range sessions {
		rule := listenertest.Done
		if i == 2 {
			// The relay replies' session: a nak to its first frame, received and progress and
			// done to the frame the server delivers again.
			rule = func(frame listenertest.Frame) []string {
				if frame.Number == 1 {
					return []string{bus.RelayReplyReceived, bus.RelayReplyNak}
				}
				return []string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone}
			}
		}
		standIns = append(standIns, listenertest.StartStandIn(t, r.admin, s.id, rule))
	}
	before, sent := standIns.metricsSettled(t, listener)
	want = make(map[string]float64)
	r.measured(t, "registrations", programs, func() {
		for _, s := range append(sessions, sessions[0]) {
			register(t, listener, s)
			resume := "no"
			if s.resume {
				resume = "yes"
			}
			want[registrationCell(s.plugin, resume)]++
			want["envoy_session_topics_count"]++
			want["envoy_session_topics_sum"] += float64(len(s.topics) + 1)
		}
		for _, s := range sessions {
			want["envoy_session_starts_total"]++
			want[liveSessionsCell(s.plugin)]++
		}
	})
	after := awaitChange(t, "the registrations counted and their sessions served live", before, want, read)
	requireChange(t, "registrations, starts, topics and live sessions", before, after, trafficCounted, adding(want, changeOf(sent, standIns.sent(), []string{"envoy_relay_replies_total"})))

	roleA, roleB := r.name("traffic-role-a-"), r.name("traffic-role-b-")
	before, sent = standIns.metricsSettled(t, listener)
	want = map[string]float64{"envoy_roles_held": 2}
	r.measured(t, "roles", programs, func() {
		callOK(t, listener, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessions[3].id, roleA), http.StatusOK)
		callOK(t, listener, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessions[4].id, roleB), http.StatusOK)
	})
	after = awaitChange(t, "the roles held", before, want, read)
	requireChange(t, "roles held", before, after, trafficCounted, adding(want, changeOf(sent, standIns.sent(), []string{"envoy_relay_replies_total"})))

	// Role sends from two caller classes, each with its line: a role publish under the shared
	// token, which forwards to the holder over core NATS, and a role message the core lane takes.
	before, sent = standIns.metricsSettled(t, listener)
	sharedLines, coreLines := logLines(listener, "listener role send caller", `"caller_class":"shared_token"`), logLines(listener, "listener role send caller", `"caller_class":"core_unverified"`)
	frames := standIns[3].Frames() + standIns[4].Frames()
	want = adding(map[string]float64{roleSendCell("publish", "shared_token"): 1, roleSendCell("core_lane", "core_unverified"): 1},
		published(bus.ProducerListenerPublish, bus.TransportCore, 1, 1, 0))
	r.measured(t, "role sends", programs, func() {
		callOK(t, listener, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"message":"a role publish","source":"agent","source_session":"ses_traffic_shared_sender"}`, contracts.RoleTopicPrefix+roleA), http.StatusOK)
		item := contracts.Envelope{EventID: r.name("traffic-core-lane-"), Source: "agent", SourceSession: "ses_traffic_core_sender",
			SourceEventID: r.name("traffic-source-"), TraceID: r.name("traffic-trace-"),
			Topic: contracts.RoleTopicPrefix + roleB, DedupeKey: r.name("traffic-core-lane-key-"), IssuedAt: time.Now().UnixMilli(), PayloadSummary: "a core lane role message"}
		if err := item.Validate(); err != nil {
			t.Fatalf("invalid core-lane fixture: %v", err)
		}
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.admin.Publish(contracts.RoleTopicPrefix+roleB, data); err != nil {
			t.Fatal(err)
		}
		if !testwait.Holds(time.Minute, testwait.Poll, func() bool {
			return standIns[3].Frames()+standIns[4].Frames()-frames >= 2
		}) {
			t.Fatalf("the role messages did not reach both holders: frames=%d,%d; listener:\n%s", standIns[3].Frames(), standIns[4].Frames(), listener.Output.String())
		}
	})
	after, endSent := standIns.metricsSettled(t, listener)
	after = awaitChange(t, "the role sends counted", before, want, read)
	requireChange(t, "role sends", before, after, trafficCounted, adding(want, changeOf(sent, endSent, []string{"envoy_relay_replies_total"})))
	for _, line := range []struct {
		class, caller string
		before        int
	}{{"shared_token", "ses_traffic_shared_sender", sharedLines}, {"core_unverified", "ses_traffic_core_sender", coreLines}} {
		if got := logLines(listener, "listener role send caller", fmt.Sprintf(`"caller_class":%q`, line.class)) - line.before; got != 1 {
			t.Fatalf("the listener wrote %d role send lines of the class %s, want 1", got, line.class)
		}
		if logLines(listener, "listener role send caller", fmt.Sprintf(`"caller_class":%q`, line.class), fmt.Sprintf(`"caller":%q`, line.caller)) == 0 {
			t.Fatalf("no role send line of the class %s names its caller %s", line.class, line.caller)
		}
	}

	// A send, which the relay replies session answers nak and then done; a team publish to the
	// topic four sessions follow; and the same publish again under its key, which the stream
	// answers a duplicate of: one retry that stores no record.
	key := id.New()
	head := r.caughtUp(t)
	before, sent = standIns.metricsSettled(t, listener)
	want = adding(published(bus.ProducerListenerSend, bus.TransportJetStream, 1, 1, 0),
		published(bus.ProducerListenerPublish, bus.TransportJetStream, 2, 1, 1))
	r.measured(t, "sends and publishes", programs, func() {
		callOK(t, listener, "/v1/messages/send", fmt.Sprintf(`{"target_session":%q,"message":"a send","source":"agent","source_session":"ses_traffic_sender"}`, sessions[2].id), http.StatusOK)
		for range 2 {
			callOK(t, listener, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"message":"a team publish","source":"agent","source_session":"ses_traffic_sender","idempotency_key":%q}`, team, key), http.StatusOK)
		}
		testwait.Until(t, "the relay replies session's done after its nak", func() (int, bool) {
			n := standIns[2].Sent(bus.RelayReplyDone)
			return n, n >= 1 && standIns[2].Sent(bus.RelayReplyNak) >= 1
		})
		testwait.Until(t, "each follower of the team topic handed the publish", func() (bool, bool) {
			done := standIns[0].Frames() > 0 && standIns[1].Frames() > 0 && standIns[3].Frames() > 1 && standIns[4].Frames() > 1
			return done, done
		})
	})
	last := r.caughtUp(t)
	_, endSent = standIns.metricsSettled(t, listener)
	replies := changeOf(sent, endSent, []string{"envoy_relay_replies_total"})
	for _, word := range []string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak} {
		if replies[relayReplyCell(word)] == 0 {
			t.Fatalf("the stand-ins sent no %s in the send step: %v", word, replies)
		}
	}
	want = adding(want, replies)
	after = awaitChange(t, "the sends and publishes counted", before, want, read)
	requireChange(t, "sends, publishes and relay replies by word", before, after, trafficCounted, want)
	requireChange(t, "the stored count of the sends and publishes", before, after, trafficStored, storedWant(r.storedSince(t, head, last)))

	// Webhook deliveries on two hooks, three actions of the list (workflow_job's queued among
	// them) and one outside it, a mention that makes several envelopes, a Slack mention, and check
	// observations: a first observation, a transition and a redelivery.
	head = r.caughtUp(t)
	before, sent = standIns.metricsSettled(t, listener)
	want = make(map[string]float64)
	r.measured(t, "webhook deliveries", programs, func() {
		for _, delivery := range r.seriesDeliveries() {
			adding2(want, r.deliver(t, listener, delivery))
		}
		body := slackMentionBody(r.name("traffic-slack-ev-"))
		if status := slackDeliver(t, listener, body); status != http.StatusOK {
			t.Fatalf("the Slack mention answered %d", status)
		}
		want[webhookCell("slack", "mention", "none", "none", "published")]++
		want[`envoy_webhook_body_bytes_count{route="slack"}`]++
		want[`envoy_webhook_body_bytes_sum{route="slack"}`] += float64(len(body))
		adding2(want, published(bus.ProducerWebhook, bus.TransportJetStream, 1, 1, 0))
	})
	last = r.caughtUp(t)
	_, endSent = standIns.metricsSettled(t, listener)
	want = adding(want, changeOf(sent, endSent, []string{"envoy_relay_replies_total"}))
	after = awaitChange(t, "the webhook deliveries counted", before, want, read)
	requireChange(t, "webhook deliveries, body sizes, check observations and webhook publishes", before, after, trafficCounted, want)
	requireChange(t, "the stored count of the webhook envelopes", before, after, trafficStored, storedWant(r.storedSince(t, head, last)))

	// Dispatch's outbox: an event routed to a session, published to both forms of its owner topic
	// and the session's agent subject over JetStream, and one routed to a role, published to both
	// forms of its owner topic over JetStream and forwarded to the holder over core NATS: one
	// logical publish each, under jetstream and other.
	head = r.caughtUp(t)
	issueCopies := watchIssueCopies(t, r.admin, r.stream, "notifications.dispatch.issue.TRAF.>")
	dispatchBefore := trafficSamples(r.dispatchProgram().metrics(t))
	before, sent = standIns.metricsSettled(t, listener)
	var ids []int64
	r.measured(t, "outbox events", programs, func() {
		ids = append(ids, r.outboxEvent(t, "session:"+sessions[0].id, "the session's event"))
		ids = append(ids, r.outboxEvent(t, "role:"+roleA, "the role's event"))
		r.awaitPublished(t, ids...)
	})
	wantDispatch := adding(published(bus.ProducerDispatchOutbox, bus.TransportJetStream, 1, 4, 0), map[string]float64{logicalCell(bus.ProducerDispatchOutbox, "other"): 1})
	readDispatch := func() map[string]float64 { return trafficSamples(r.dispatchProgram().metrics(t)) }
	var issueSubjects []string
	for _, id := range ids {
		issueSubjects = append(issueSubjects, contracts.DispatchIssueSubject("TRAF", r.issueKeyOf(t, id), "message.created"))
	}
	issueCopies.await(t, "Dispatch's outbox publishes", dispatchBefore, wantDispatch, trafficIssueCopyCount{}, len(ids), readDispatch, issueSubjects...)
	testwait.Until(t, "both outbox copies handed to their sessions", func() (bool, bool) {
		done := standIns[0].Frames() > 1 && standIns[3].Frames() > 2
		return done, done
	})
	last = r.caughtUp(t)
	_, endSent = standIns.metricsSettled(t, listener)
	want = changeOf(sent, endSent, []string{"envoy_relay_replies_total"})
	after = awaitChange(t, "the relay replies of the outbox copies", before, want, read)
	requireChange(t, "the listener's series over the outbox events", before, after, trafficCounted, want)
	requireChange(t, "the stored count of the outbox copies", before, after, trafficStored, storedWant(r.storedSince(t, head, last)))

	// A session's clean stop: one end, one deregistration, and one live session fewer.
	before, sent = standIns.metricsSettled(t, listener)
	want = map[string]float64{`envoy_session_ends_total{how="clean_stop"}`: 1, deregistrationCell("deleted", "session"): 1, liveSessionsCell(sessions[1].plugin): -1}
	r.measured(t, "a clean stop", programs, func() {
		if status, answer := listener.Call(t, http.MethodDelete, "/v1/sessions/"+sessions[1].id, ""); status != http.StatusOK {
			t.Fatalf("the clean stop answered %d: %s", status, answer)
		}
	})
	after = awaitChange(t, "the clean stop counted", before, want, read)
	requireChange(t, "session ends", before, after, trafficCounted, adding(want, changeOf(sent, standIns.sent(), []string{"envoy_relay_replies_total"})))
}

// adding2 adds part into all, series by series.
func adding2(all, part map[string]float64) {
	for series, d := range part {
		all[series] += d
	}
}

// trafficDelivery is one GitHub delivery: its event, delivery id, hook and body, and for a check
// run of a pull request the decision the CI record makes of it (new, transition or repeat), which
// the order the steps deliver in decides.
type trafficDelivery struct {
	event, delivery, hook string
	body                  map[string]any
	outcome               string
}

// trafficRepository is the repository every delivery names.
func trafficRepository() map[string]any {
	return map[string]any{"name": trafficRepo, "owner": map[string]any{"login": trafficOwner}, "full_name": trafficOwner + "/" + trafficRepo}
}

// seriesDeliveries are the series' GitHub deliveries.
func (r *trafficRig) seriesDeliveries() []trafficDelivery {
	sender := map[string]any{"login": "octocat", "type": "User"}
	checkRun := func(status, conclusion string) map[string]any {
		run := map[string]any{"id": 9101, "name": "unit-tests", "status": status, "head_sha": strings.Repeat("d", 40), "pull_requests": []any{map[string]any{"number": 42}}}
		if conclusion != "" {
			run["conclusion"] = conclusion
		}
		action := "created"
		if status == "completed" {
			action = "completed"
		}
		return map[string]any{"action": action, "check_run": run, "repository": trafficRepository(), "sender": sender}
	}
	completed := r.name("traffic-check-completed-")
	return []trafficDelivery{
		{event: "issues", delivery: r.name("traffic-issues-"), hook: trafficHookA, body: map[string]any{"action": "opened",
			"issue": map[string]any{"number": 43, "title": "an issue", "user": map[string]any{"login": "octocat"}}, "repository": trafficRepository(), "sender": sender}},
		{event: "issues", delivery: r.name("traffic-issues-other-"), hook: trafficHookB, body: map[string]any{"action": "teleported",
			"issue": map[string]any{"number": 44, "title": "an issue moved oddly", "user": map[string]any{"login": "octocat"}}, "repository": trafficRepository(), "sender": sender}},
		{event: "workflow_job", delivery: r.name("traffic-job-"), hook: trafficHookA, body: map[string]any{"action": "queued",
			"workflow_job": map[string]any{"id": 4401, "run_id": 5501, "name": "build", "status": "queued", "head_sha": strings.Repeat("e", 40), "head_branch": "main", "workflow_name": "CI"},
			"repository":   trafficRepository(), "sender": sender}},
		{event: "issue_comment", delivery: r.name("traffic-mention-"), hook: trafficHookB, body: mentionComment(45, false)},
		{event: "check_run", delivery: r.name("traffic-check-new-"), hook: trafficHookA, body: checkRun("in_progress", ""), outcome: "new"},
		{event: "check_run", delivery: completed, hook: trafficHookA, body: checkRun("completed", "success"), outcome: "transition"},
		{event: "check_run", delivery: completed, hook: trafficHookA, body: checkRun("completed", "success"), outcome: "repeat"},
	}
}

// mentionComment is an issue comment that mentions the listener's trigger, on a pull request
// where pr is set.
func mentionComment(number int, pr bool) map[string]any {
	issue := map[string]any{"number": number, "title": "an issue with a mention", "user": map[string]any{"login": "octocat"}}
	if pr {
		issue["pull_request"] = map[string]any{"url": fmt.Sprintf("https://api.github.com/repos/%s/%s/pulls/%d", trafficOwner, trafficRepo, number)}
	}
	return map[string]any{"action": "created", "issue": issue,
		"comment":    map[string]any{"id": 900 + number, "body": "@legion please look", "user": map[string]any{"login": "octocat"}},
		"repository": trafficRepository(), "sender": map[string]any{"login": "octocat", "type": "User"}}
}

// envelopesOf is the envelopes the listener's normalizer makes of d (contracts.GithubEnvelopes),
// with the listener's default trigger, each validated.
func envelopesOf(t *testing.T, d trafficDelivery) []contracts.Envelope {
	t.Helper()
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: d.event, Delivery: d.delivery, Body: d.body, EventID: "traffic", TraceID: "traffic"}, "@legion")
	for _, item := range items {
		if err := item.Validate(); err != nil {
			t.Fatalf("the delivery %s of %s makes an envelope that does not validate: %v", d.delivery, d.event, err)
		}
	}
	return items
}

// deliver delivers d to listener's /webhook/github, signed, and answers the change it makes to
// the delivery, body size, check observation and webhook publication series: a check run of a
// pull request records its observation (the record's own decision, by the order the steps send:
// new, then transition, then repeat), and any other delivery publishes its envelopes, if any, as
// one logical publish with a record for each envelope the stream did not hold.
func (r *trafficRig) deliver(t *testing.T, listener *listenertest.Listener, d trafficDelivery) map[string]float64 {
	t.Helper()
	body, err := json.Marshal(d.body)
	if err != nil {
		t.Fatal(err)
	}
	if status := githubDeliver(t, listener, d.event, d.delivery, d.hook, body); status != http.StatusOK {
		t.Fatalf("the %s delivery %s answered %d", d.event, d.delivery, status)
	}
	action, _ := d.body["action"].(string)
	switch {
	case action == "":
		action = "none"
	case !slices.Contains(trafficListedActions[d.event], action):
		action = "other"
	}
	want := map[string]float64{`envoy_webhook_body_bytes_count{route="github"}`: 1, `envoy_webhook_body_bytes_sum{route="github"}`: float64(len(body))}
	if observations := contracts.GithubCIObservations(d.event, d.body, "1"); len(observations) > 0 {
		if d.outcome == "" {
			t.Fatalf("the %s delivery %s makes %d check observations, and the step states no record decision", d.event, d.delivery, len(observations))
		}
		want[webhookCell("github", d.event, d.hook, action, "ci_recorded")] = 1
		want[fmt.Sprintf(`envoy_ci_observations_total{outcome=%q}`, d.outcome)] = float64(len(observations))
		return want
	}
	items := envelopesOf(t, d)
	if len(items) == 0 {
		want[webhookCell("github", d.event, d.hook, action, "ignored")] = 1
		return want
	}
	want[webhookCell("github", d.event, d.hook, action, "published")] = 1
	adding2(want, published(bus.ProducerWebhook, bus.TransportJetStream, 1, float64(len(items)), 0))
	return want
}

// trafficListedActions is the action list's actions of the events the steps deliver, as
// internal/webhookseries/githubactions.go holds them at the commit it names (docs/architecture.md, "The
// action list"): each action a step sends that the schema names, and none of the one it does not.
var trafficListedActions = map[string][]string{
	"issues":        {"opened"},
	"issue_comment": {"created"},
	"workflow_job":  {"queued"},
	"check_run":     {"created", "completed"},
}

// githubDeliver posts body to listener's /webhook/github as GitHub delivers event, signed with the
// listener's secret, and answers the status.
func githubDeliver(t *testing.T, listener *listenertest.Listener, event, delivery, hook string, body []byte) int {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(trafficGitHubSecret))
	mac.Write(body)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, listener.URL+"/webhook/github", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-GitHub-Hook-ID", hook)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("deliver %s %s: %v", event, delivery, err)
	}
	response.Body.Close()
	return response.StatusCode
}

// slackMentionBody is a Slack mention of event id eventID.
func slackMentionBody(eventID string) []byte {
	return []byte(`{"type": "event_callback", "event_id": "` + eventID + `", "team_id": "T01234567",` +
		` "event": {"type": "app_mention", "channel": "C01234567", "user": "U01234567", "text": "<@U0BOT> look at this"}}`)
}

// slackDeliver posts body to listener's /webhook/slack, signed with the listener's secret, and
// answers the status.
func slackDeliver(t *testing.T, listener *listenertest.Listener, body []byte) int {
	t.Helper()
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(trafficSlackSecret))
	mac.Write([]byte("v0:" + timestamp + ":" + string(body)))
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, listener.URL+"/webhook/slack", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Slack-Request-Timestamp", timestamp)
	request.Header.Set("X-Slack-Signature", "v0="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("deliver the Slack event: %v", err)
	}
	response.Body.Close()
	return response.StatusCode
}

// outboxEvent seeds an issue of its own routed to route and appends one human message on it, as
// Dispatch's own write does, and answers the event's id: Dispatch's outbox, woken by the insert,
// publishes it.
func (r *trafficRig) outboxEvent(t *testing.T, route, body string) int64 {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := r.database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TRAF', 'Traffic', 'alice') on conflict do nothing`); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	number := int(r.names.Add(1))
	key := fmt.Sprintf("TRAF-%d", number)
	var destination *string
	if route != "" {
		destination = &route
	}
	if _, err := r.database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ($1, 'TRAF', $2, 'A traffic issue', $3, '{"kind":"user","id":"alice"}', 'U')`, key, number, destination); err != nil {
		t.Fatalf("create the issue %s: %v", key, err)
	}
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var appended model.Event
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		return r.events.QueueAppend(batch, model.Event{
			IssueKey: &key, Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.Message{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", number), IssueKey: &key, Body: body},
		}, func(event model.Event) { appended = event })
	}); err != nil {
		t.Fatalf("append the event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the event: %v", err)
	}
	return appended.ID
}

// awaitPublished waits until the outbox has recorded each of ids published.
func (r *trafficRig) awaitPublished(t *testing.T, ids ...int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the outbox to record events %v published", ids), func() (int, bool) {
		var unpublished int
		if err := r.database.Pool.QueryRow(testwait.Context(t), `select count(*) from events where id = any($1) and published_at is null`, ids).Scan(&unpublished); err != nil {
			t.Fatal(err)
		}
		return unpublished, unpublished == 0
	})
}

// oneDeliveryManyEnvelopes is W1: one signed issue comment that mentions the trigger and one
// pull-request comment, each making three envelopes the normalizer computes, are one logical
// webhook publish each, with a record for each envelope the stream stored; the stream holds those
// envelopes' subjects; and the same pull-request delivery again is another handling, one logical
// publish whose three duplicates are three retries and no record.
func (r *trafficRig) oneDeliveryManyEnvelopes(t *testing.T) {
	// Not parallel: deliveries share the main listener's webhook and publication counters.
	listener := r.main
	programs := []trafficProgram{listenerProgram(listener, trafficMain, trafficMainPrefix)}
	read := func() map[string]float64 { return trafficSamples(listener.Metrics(t)) }
	issue := trafficDelivery{event: "issue_comment", delivery: r.name("traffic-w1-issue-"), hook: trafficHookA, body: mentionComment(int(r.names.Add(1)), false)}
	pr := trafficDelivery{event: "issue_comment", delivery: r.name("traffic-w1-pr-"), hook: trafficHookB, body: mentionComment(int(r.names.Add(1)), true)}
	for _, d := range []trafficDelivery{issue, pr} {
		items := envelopesOf(t, d)
		if len(items) != 3 {
			t.Fatalf("the normalizer makes %d envelopes of %s, want the three of a mention", len(items), d.delivery)
		}
		head := r.caughtUp(t)
		before := read()
		var want map[string]float64
		r.measured(t, "W1 "+d.delivery, programs, func() { want = r.deliver(t, listener, d) })
		if want[logicalCell(bus.ProducerWebhook, bus.TransportJetStream)] != 1 || want[recordsCell(bus.ProducerWebhook)] != 3 {
			t.Fatalf("the delivery's expected change %v is not one publish of three records", want)
		}
		requireChange(t, "W1: one delivery of three envelopes", before, awaitChange(t, "the delivery counted", before, want, read), trafficCounted, want)
		last := r.caughtUp(t)
		var stored []string
		for sequence := head + 1; sequence <= last; sequence++ {
			if message, err := r.stream.GetMsg(testwait.Context(t), sequence); err == nil && strings.HasPrefix(message.Subject, "notifications.github.") {
				stored = append(stored, message.Subject)
			}
		}
		var topics []string
		for _, item := range items {
			topics = append(topics, item.Topic)
		}
		if !slices.Equal(stored, topics) {
			t.Fatalf("W1: the stream holds %v after the delivery, want the normalizer's envelopes %v in order", stored, topics)
		}
	}
	before := read()
	head := r.lastSequence(t)
	var want map[string]float64
	r.measured(t, "W1 repeated delivery", programs, func() { want = r.deliver(t, listener, pr) })
	want[recordsCell(bus.ProducerWebhook)] = 0
	want[retriesCell(bus.ProducerWebhook)] = 3
	requireChange(t, "W1: a repeated delivery", before, awaitChange(t, "the repeated delivery counted", before, want, read), trafficCounted, want)
	if last := r.caughtUp(t); last != head {
		t.Fatalf("W1: the repeated delivery stored %d messages, want none", last-head)
	}
}

// daemonToken is a token the broker answers is the Legion daemon's of project TRAF, bound to the
// rig's caller.
func (r *trafficRig) daemonToken(t *testing.T) string {
	t.Helper()
	token := r.name("access-token-of-the-traffic-daemon-")
	r.broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: "legion-daemon:TRAF", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{"TRAF"}, Scope: ciphertoken.ScopeLegionStatus, ClientID: ciphertoken.ExchangeClientID, Thumbprint: r.caller.JKT(),
	})
	return token
}

// deregister sends DELETE path to listener under the shared token, within ctx, and answers the
// status, or 0 where ctx ended first.
func deregister(ctx context.Context, t *testing.T, listener *listenertest.Listener, method, path string) int {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, method, listener.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+trafficToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return 0
		}
		t.Fatalf("%s %s: %v", method, path, err)
	}
	response.Body.Close()
	return response.StatusCode
}

// deregistrations scripts requests to DELETE /v1/sessions/ ending in each result, from a session
// and as the daemon's clean stop, on a listener whose NATS connections pass a proxy that can hold
// each delete of the session bucket back: each result's count by caller changes by exactly the
// requests the test made of it, and a request the listener's authentication refuses changes none.
func (r *trafficRig) deregistrations(t *testing.T) {
	// Not parallel: the requests share the fault listener's registration store and counters.
	proxy := testnats.StartProxy(t, r.server.AdminURL)
	listener := r.start(t, trafficListener{machine: trafficFault, url: proxy.URL(), prefix: trafficFaultPrefix, broker: true})
	programs := []trafficProgram{listenerProgram(listener, trafficFault, trafficFaultPrefix)}
	read := func() map[string]float64 { return trafficSamples(listener.Metrics(t)) }
	kv, err := r.js.KeyValue(testwait.Context(t), bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	const instance, otherInstance = "4f1c2a9e8b7d6c5a", "b2b2b2b2b2b2b2b2"
	ctx := testwait.Context(t)
	want := map[string]float64{}
	expect := func(status, wantStatus int, result, caller string) {
		t.Helper()
		if status != wantStatus {
			t.Fatalf("the request counted %s/%s answered %d, want %d", result, caller, status, wantStatus)
		}
		want[deregistrationCell(result, caller)]++
	}
	session := func(instance string) string {
		id := r.name("ses_traffic_dereg_")
		register(t, listener, trafficSession{id: id, plugin: trafficPiNew, instance: instance})
		return id
	}
	// rewrite writes id's stored registration again, so a delete fenced at the revision it read
	// loses its compare-and-swap.
	rewrite := func(id string) {
		entry, err := kv.Get(ctx, id)
		if err != nil {
			t.Fatalf("read %s's registration: %v", id, err)
		}
		if _, err := kv.Put(ctx, id, entry.Value()); err != nil {
			t.Fatalf("write %s's registration again: %v", id, err)
		}
	}
	deletes := func(id string) string { return "$KV." + bus.SessionBucket + "." + id }
	before := read()
	r.measured(t, "deregistrations", programs, func() {
		// deleted: a present registration, its repeat over the absent key, and a conditional stop
		// of a key never written.
		present := session("")
		expect(deregister(ctx, t, listener, http.MethodDelete, "/v1/sessions/"+present), http.StatusOK, "deleted", "session")
		expect(deregister(ctx, t, listener, http.MethodDelete, "/v1/sessions/"+present), http.StatusOK, "deleted", "session")
		expect(deregister(ctx, t, listener, http.MethodDelete, "/v1/sessions/"+r.name("ses_traffic_never_")+"?client_instance_id="+instance), http.StatusOK, "deleted", "session")
		// The three kept answers: another instance's registration, one written after the moment
		// the delete belongs to, and one whose two fenced deletes each lose to a write the proxy
		// let land under them.
		other := session(otherInstance)
		expect(deregister(ctx, t, listener, http.MethodDelete, "/v1/sessions/"+other+"?client_instance_id="+instance), http.StatusOK, "kept_another_instance", "session")
		moment := time.Now().Add(-time.Minute).UnixMilli()
		later := session("")
		expect(deregister(ctx, t, listener, http.MethodDelete, fmt.Sprintf("/v1/sessions/%s?if_not_registered_after=%d", later, moment)), http.StatusOK, "kept_later_registration", "session")
		raced := session(instance)
		first := proxy.Withhold(deletes(raced), "")
		status := make(chan int, 1)
		go func() {
			status <- deregister(ctx, t, listener, http.MethodDelete, "/v1/sessions/"+raced+"?client_instance_id="+instance)
		}()
		testwait.Receive(t, "the raced stop's first fenced delete held at the proxy", first.Held())
		second := proxy.Withhold(deletes(raced), "")
		rewrite(raced)
		first.Release()
		testwait.Receive(t, "the raced stop's second fenced delete held at the proxy", second.Held())
		rewrite(raced)
		second.Release()
		expect(testwait.Receive(t, "the raced stop's answer", status), http.StatusOK, "kept_lost_race", "session")
		// refused: another method, a moment that is no millisecond count, and the daemon's
		// unconditional delete of another session.
		expect(deregister(ctx, t, listener, http.MethodGet, "/v1/sessions/"+other), http.StatusMethodNotAllowed, "refused", "session")
		expect(deregister(ctx, t, listener, http.MethodDelete, "/v1/sessions/"+other+"?if_not_registered_after=soon"), http.StatusBadRequest, "refused", "session")
		daemon := r.daemonToken(t)
		expect(r.signedDelete(t, listener, daemon, "/v1/sessions/"+other), http.StatusForbidden, "refused", "session")
		// unavailable: the route's own budget runs out while its delete is held and the caller
		// still waits.
		budget := session("")
		held := proxy.Withhold(deletes(budget), "")
		go func() { status <- deregister(ctx, t, listener, http.MethodDelete, "/v1/sessions/"+budget) }()
		testwait.Receive(t, "the budget row's delete held at the proxy", held.Held())
		expect(testwait.Receive(t, "the budget row's answer", status), http.StatusServiceUnavailable, "unavailable", "session")
		held.Release()
		// abandoned: the caller ends its request while the delete is held, before the store's
		// error.
		hungUp := session("")
		held = proxy.Withhold(deletes(hungUp), "")
		caller, hangUp := context.WithCancel(ctx)
		go func() { status <- deregister(caller, t, listener, http.MethodDelete, "/v1/sessions/"+hungUp) }()
		testwait.Receive(t, "the hung-up row's delete held at the proxy", held.Held())
		hangUp()
		if got := testwait.Receive(t, "the hung-up request to end", status); got != 0 {
			t.Fatalf("the hung-up request answered %d, want the caller's own end", got)
		}
		want[deregistrationCell("abandoned", "session")]++
		awaitChange(t, "the hung-up request counted", before, map[string]float64{deregistrationCell("abandoned", "session"): 1}, read)
		held.Release()
		// The daemon's clean stop of a present registration and its repeat, and a token the broker
		// answers inactive, which authentication refuses before the route.
		stopped := session("")
		expect(r.signedDelete(t, listener, daemon, cleanStop(stopped)), http.StatusOK, "deleted", "daemon_clean_stop")
		expect(r.signedDelete(t, listener, daemon, cleanStop(stopped)), http.StatusOK, "deleted", "daemon_clean_stop")
		revoked := r.name("access-token-revoked-")
		r.broker.Says(revoked, ciphertoken.Introspection{Active: false})
		if status := r.signedDelete(t, listener, revoked, "/v1/sessions/"+other); status != http.StatusUnauthorized {
			t.Fatalf("a revoked token answered %d, want 401 before the route", status)
		}
	})
	after := awaitChange(t, "every deregistration counted", before, want, read)
	requireChange(t, "deregistrations by result and caller", before, after, []string{"envoy_session_deregistrations_total"}, want)
}

// cleanStop is the Legion daemon's clean stop of session: the moment the stop belongs to, a minute
// ahead of a registration written now, and no client instance.
func cleanStop(session string) string {
	return "/v1/sessions/" + session + "?if_not_registered_after=" + strconv.FormatInt(time.Now().Add(time.Minute).UnixMilli(), 10)
}

// signedDelete sends DELETE path to listener under token with the rig's caller's proof, and answers
// the status.
func (r *trafficRig) signedDelete(t *testing.T, listener *listenertest.Listener, token, path string) int {
	t.Helper()
	request := r.caller.Signed(t, http.MethodDelete, listener.URL+path, token)
	response, err := http.DefaultClient.Do(request.WithContext(testwait.Context(t)))
	if err != nil {
		t.Fatalf("DELETE %s: %v", path, err)
	}
	response.Body.Close()
	return response.StatusCode
}

// deniedSets is W2: the listener runs under the rendered listener grant with its three denies,
// held at its periodic work and its census fetch from its start, as l-v-jsapi's listener is, and
// its restricted fixture client, on the same grant, makes accepted and denied API requests, denied
// stream publishes and denied NEXT requests. Each set is fenced by the server's permission
// violations and the operation-settled reports; the accepted requests are read from the recorder.
func (r *trafficRig) deniedSets(t *testing.T) {
	// Not parallel: each denied set fences the same granted user's requests and violations.
	listener := r.start(t, trafficListener{machine: trafficDenied, url: r.server.URL(), seed: r.deniedSeed, prefix: trafficDeniedPrefix,
		holds: []string{listenertest.BarrierAPIPeriodicBeforeWork, listenertest.BarrierCensusBeforeFetch}})
	listener.WaitForOutput(t, liveAPIReady)
	await := func(after uint64, what string, match func(listenertest.Event) bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
		defer cancel()
		if _, ok := listener.Control.AwaitWithin(t, ctx, after, what, match); !ok {
			t.Fatalf("W2: no %s", what)
		}
	}
	await(0, "startup requests to settle before measurement", func(e listenertest.Event) bool {
		return e.Barrier == listenertest.BarrierAPIStartupComplete
	})
	await(0, "the census's startup requests to settle", func(e listenertest.Event) bool {
		return e.Barrier == listenertest.BarrierCensusBeforeFetch
	})
	rig := &liveAPIRig{listener: listener, binary: r.binary, uri: r.server.AdminURL, seed: r.deniedSeed, prefix: trafficDeniedPrefix,
		recorder: r.recorder, prefixes: []string{trafficDeniedPrefix, trafficRestrictedPrefix}, background: backgroundLedger{lanes: backgroundLanes(trafficDenied)}}
	rig.openWithPrefix(t, "restricted", r.server.URL(), r.deniedSeed, trafficRestrictedPrefix)
	row := func(what string, want map[string]uint64, work func()) {
		t.Helper()
		total0, _ := rig.recordedSnapshot(t)
		opening := rig.cutBracketed(t)
		work()
		closing := rig.cutBracketed(t)
		total1, _ := rig.recordedSnapshot(t)
		accepted := make(map[string]uint64)
		for family, n := range total1 {
			if n > total0[family] {
				accepted[family] = n - total0[family]
			}
		}
		wantAll := maps.Clone(want)
		reconcileBackground(t, what, rig.prefixes[0], opening, closing, wantAll, maps.Clone(accepted))
		listenertest.RequireExactAPIDelta(t, what, opening.cut, closing.cut, wantAll)
		requireLiveAPIBounds(t, opening.cut, closing.cut, accepted)
	}
	violations := func(what string, from int) {
		t.Helper()
		testwait.Until(t, what, func() (int, bool) {
			n := len(r.server.PermissionViolations()) - from
			return n, n == 2
		})
	}
	// The forced order of the first window's outcomes, as J1's: the durable probe counts its answer
	// before this lifetime's first opening cut and its outcome in the first window.
	probe := rig.holdProbeAnswer(t)
	t.Cleanup(func() {
		if probe != nil {
			listener.Control.Release(t, probe.hold.ID)
		}
	})
	denials := len(r.server.PermissionViolations())
	row("W2 accepted and denied API sets", liveAPICounts(
		liveSDK("STREAM.INFO", "none", 2),
		map[string]uint64{"A CONSUMER.INFO sdk none": 2},
		liveOperation("stream_subjects", "success", "none", 2),
		liveOperation("durable", "returned_error", "none", 2),
	), func() {
		released := probe
		probe = nil
		rig.releaseProbeAnswer(t, released)
		seq := listener.Control.Seq(t)
		for range 2 {
			if got := rig.call(t, "restricted", "legacy_stream_info", bus.Stream, "", false); got.Error != "" {
				t.Fatal(got.Error)
			}
		}
		for range 2 {
			if got := rig.call(t, "restricted", "legacy_consumer_info", bus.Stream, "denied", false); got.Error == "" {
				t.Fatal("a denied API request returned success")
			}
		}
		violations("two native API permission violations", denials)
		await(seq, "the denied requests' operation-settled reports", func(e listenertest.Event) bool {
			return e.Barrier == listenertest.BarrierAPIOperationSettled && e.API != nil && e.API.Caller == "durable" && e.API.Outcome == "returned_error"
		})
	})
	if carried := rig.background.carriedIn["O durable api success none"]; carried < 1 {
		t.Fatalf("W2 carried in %d outcomes of the durable probe whose answer the hold kept before its opening, want at least 1", carried)
	}
	denials = len(r.server.PermissionViolations())
	row("W2 denied stream publishes are no API request", map[string]uint64{"O stored_publish publish returned_error none": 2}, func() {
		for range 2 {
			if got := rig.call(t, "restricted", "publish", bus.Stream, trafficDeniedTopic, false); got.Error == "" {
				t.Fatal("a denied stream publish returned success")
			}
		}
		violations("two native stream publish violations", denials)
	})
	denials = len(r.server.PermissionViolations())
	row("W2 denied NEXT requests are no API request", map[string]uint64{}, func() {
		for range 2 {
			if got := listener.Control.API(t, listenertest.APICommand{Action: "call", Client: "restricted", Call: r.name("traffic-w2-next-"), Method: "next", Stream: bus.Stream, Name: "denied", Timeout: "1s"}); got.Error == "" {
				t.Fatal("a denied NEXT returned success")
			}
		}
		violations("two native NEXT permission violations", denials)
	})
	rig.endLifetime(t, "W2 the denied listener's lifetime end")
	listener.Stopped(t)
}

// windows measures the real-time maximum window in an isolated process: earlier fault cases
// cannot produce a new internal copy during its explicitly empty window.
func (r *trafficRig) windows(t *testing.T) {
	// Not parallel: the larger, smaller and empty readings share one process and real-time window.
	server := testnats.StartGranted(t)
	const prefix = "_INBOX_traffic_windows"
	window := &trafficRig{server: server, binary: r.binary,
		recorder: testnats.RecordJSAPI(t, server.AdminURL, prefix)}
	listener := window.start(t, trafficListener{machine: "traffic-windows", url: server.AdminURL, prefix: prefix, webhooks: true})
	t.Cleanup(func() { stopTrafficListener(t, listener) })
	window.main = listener
	window.admin, window.js, window.stream = openTrafficStream(t, server.AdminURL)
	r = window
	// Give the sized agent frames a real receiver. Otherwise their normal redelivery can
	// publish a fresh agent-wake report in the supposedly empty legion-family window.
	sizeSession := strings.TrimPrefix(trafficFamilySubjects()["agent"], contracts.AgentTopicPrefix)
	listenertest.StartStandIn(t, r.admin, sizeSession, listenertest.Done)
	register(t, listener, trafficSession{id: sizeSession, plugin: trafficPiNew})
	programs := []trafficProgram{listenerProgram(listener, "windows", prefix)}
	requireGauges := func(what string, want map[string]float64) {
		t.Helper()
		samples := trafficSamples(listener.Metrics(t))
		for _, gauge := range slices.Sorted(maps.Keys(want)) {
			if got, served := samples[gauge]; !served || got != want[gauge] {
				t.Fatalf("%s: %s is %v (served %t), want %v", what, gauge, got, served, want[gauge])
			}
		}
		t.Logf("%s: expected and observed %v", what, want)
	}
	expire := func() {
		t.Helper()
		testwait.Span(t, trafficPastWindow, "the real 10-second maximum window must pass without an observation; only the gauge reveals its expiry")
	}
	empty := func(want map[string]float64) map[string]float64 {
		zero := make(map[string]float64, len(want))
		for key := range want {
			zero[key] = 0
		}
		return zero
	}
	team := r.name("notifications.team.traffic-window-")
	observe := func(what string, size, topics int) map[string]float64 {
		t.Helper()
		want := make(map[string]float64)
		r.measured(t, what, programs, func() {
			for family, subject := range trafficFamilySubjects() {
				r.storeSized(t, subject, size)
				want[fmt.Sprintf(`envoy_stream_message_size_bytes_max{family=%q}`, family)] = float64(size)
			}
			r.caughtUp(t)
			requireGauges(what+" stored sizes", want)
			push := map[string]any{"ref": "refs/heads/main", "after": strings.Repeat("b", 40), "before": strings.Repeat("a", 40),
				"pusher": map[string]any{"name": strings.Repeat("p", size/8)}, "sender": map[string]any{"login": "octocat", "type": "User"},
				"repository": trafficRepository()}
			body, err := json.Marshal(push)
			if err != nil {
				t.Fatal(err)
			}
			if status := githubDeliver(t, listener, "push", r.name("traffic-window-push-"), trafficHookA, body); status != http.StatusOK {
				t.Fatalf("the window's push answered %d", status)
			}
			requireGauges(what+" GitHub body", map[string]float64{`envoy_webhook_body_bytes_max{route="github"}`: float64(len(body))})
			slack := slackMentionBody(r.name("traffic-window-ev-") + strings.Repeat("x", size/8))
			if status := slackDeliver(t, listener, slack); status != http.StatusOK {
				t.Fatalf("the window's Slack delivery answered %d", status)
			}
			requireGauges(what+" Slack body", map[string]float64{`envoy_webhook_body_bytes_max{route="slack"}`: float64(len(slack))})
			var list []string
			for i := range topics - 1 {
				list = append(list, fmt.Sprintf("%s.%d", team, i))
			}
			register(t, listener, trafficSession{id: r.name("ses_traffic_window_"), plugin: trafficPiNew, topics: list})
			requireGauges(what+" topics", map[string]float64{"envoy_session_topics_max": float64(topics)})
			r.caughtUp(t)
			want[`envoy_webhook_body_bytes_max{route="github"}`] = float64(len(body))
			want[`envoy_webhook_body_bytes_max{route="slack"}`] = float64(len(slack))
			want["envoy_session_topics_max"] = float64(topics)
		})
		return want
	}
	want := observe("larger R4 observations", 8192, 9)
	expire()
	want = observe("smaller R4 observations", 4096, 2)
	expire()
	requireGauges("past a window with no R4 observation", empty(want))

	// The recipient histogram is a census histogram too. Its three kinds each get a
	// nonzero maximum, a strictly smaller observation in the same family, and an empty window.
	high, low := "notifications.team.traffic-window-high", "notifications.team.traffic-window-low"
	for i, topics := range [][]string{{high}, {high}, {low}} {
		register(t, listener, trafficSession{id: fmt.Sprintf("ses_traffic_window_recipient_%d", i), plugin: trafficPiNew, topics: topics})
	}
	if _, err := r.stream.CreateConsumer(testwait.Context(t), jetstream.ConsumerConfig{
		Durable: "traffic-window-service", FilterSubject: high, AckPolicy: jetstream.AckExplicitPolicy,
	}); err != nil {
		t.Fatal(err)
	}
	listener.ListReadNow(t)
	r.measured(t, "larger recipient observations", programs, func() {
		r.storeSized(t, high, 1024)
		r.storeHistoryFrame(t, "ses_traffic_window_role", "traffic-window-role", id.New())
		r.caughtUp(t)
	})
	want = map[string]float64{recipientsMax("team", "session"): 2, recipientsMax("team", "service_durable"): 2, recipientsMax("agent", "role"): 1}
	requireGauges("the largest recipient observations inside the window", want)
	expire()
	r.measured(t, "smaller recipient observations", programs, func() {
		r.storeSized(t, low, 512)
		r.storeSized(t, contracts.LegacyAgentSubject("ses_traffic_window_plain"), 512)
		r.caughtUp(t)
	})
	want = map[string]float64{recipientsMax("team", "session"): 1, recipientsMax("team", "service_durable"): 1, recipientsMax("agent", "role"): 0}
	requireGauges("the smaller recipient observations just after the window", want)
	expire()
	requireGauges("past a window with no recipient observation", empty(want))
}

// labelBound registers sessions and then ten times as many again, of the same plugins and
// versions, and holds the main listener's series count of each metric to what it was: no label
// grows with the sessions.
func (r *trafficRig) labelBound(t *testing.T) {
	// Not parallel: the two session batches compare the same listener's series inventory.
	listener := r.main
	count := func() map[string]int {
		counts := make(map[string]int)
		for series := range trafficSamples(listener.Metrics(t)) {
			counts[seriesName(series)]++
		}
		return counts
	}
	// One registration of each plugin and version with and without a resume point, so the
	// baseline serves every tuple the ten times as many sessions name.
	sessions := 2 * len(trafficPlugins)
	registerN := func(n int) {
		for i := range n {
			plugin := trafficPlugins[i%len(trafficPlugins)]
			resume := (i/len(trafficPlugins))%2 == 0
			register(t, listener, trafficSession{id: r.name("ses_traffic_label_"), plugin: plugin, resume: resume, topics: []string{r.name("notifications.team.traffic-label-")}})
		}
	}
	registerN(sessions)
	before := count()
	registerN(10 * sessions)
	after := count()
	if !maps.Equal(before, after) {
		var grown []string
		for _, name := range slices.Sorted(maps.Keys(after)) {
			if after[name] != before[name] {
				grown = append(grown, fmt.Sprintf("%s: %d -> %d", name, before[name], after[name]))
			}
		}
		t.Fatalf("the series count of these metrics changed over ten times the sessions:\n%s", strings.Join(grown, "\n"))
	}
	t.Logf("labels: %d metrics held their series counts over %d and then %d more sessions", len(after), sessions, 10*sessions)
}

type trafficAnswer struct {
	status int
	body   string
	err    error
}

// startTrafficRequest sends a real request without failing from its goroutine.
func startTrafficRequest(ctx context.Context, listener *listenertest.Listener, method, path, body string, headers ...http.Header) <-chan trafficAnswer {
	done := make(chan trafficAnswer, 1)
	go func() {
		request, err := http.NewRequestWithContext(ctx, method, listener.URL+path, strings.NewReader(body))
		if err != nil {
			done <- trafficAnswer{err: err}
			return
		}
		request.Header.Set("Authorization", "Bearer "+trafficToken)
		request.Header.Set("Content-Type", "application/json")
		for _, header := range headers {
			maps.Copy(request.Header, header)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			done <- trafficAnswer{err: err}
			return
		}
		defer response.Body.Close()
		var data bytes.Buffer
		_, err = data.ReadFrom(response.Body)
		done <- trafficAnswer{status: response.StatusCode, body: data.String(), err: err}
	}()
	return done
}

func receiveTrafficAnswer(t *testing.T, done <-chan trafficAnswer, status int) trafficAnswer {
	t.Helper()
	select {
	case answer := <-done:
		if answer.err != nil || answer.status != status {
			t.Fatalf("producer response=%d error=%v body=%s, want %d", answer.status, answer.err, answer.body, status)
		}
		return answer
	case <-time.After(time.Minute):
		t.Fatalf("producer request did not settle within one minute")
		return trafficAnswer{}
	}
}

func awaitTrafficReply(t *testing.T, listener *listenertest.Listener, relay *testnats.ReplyHoldRelay) {
	t.Helper()
	if !testwait.Holds(time.Minute, testwait.Poll, relay.Held) {
		t.Fatalf("no native acknowledgement reached the reply relay; listener:\n%s", listener.Output.String())
	}
}

func stopTrafficListener(t *testing.T, listener *listenertest.Listener) {
	t.Helper()
	if _, exited := listener.ExitCode(); !exited {
		listener.Stopped(t)
	}
}

func requireTrafficWarning(t *testing.T, listener *listenertest.Listener, producer, subject, messageID, cause string, count int) {
	t.Helper()
	requirePublishWarning(t, listener.Output.String(), producer, subject, messageID, cause, count)
}

// requirePublishWarning counts every unresolved-ownership WARN of producer in output, the log of a
// process that ran one step alone, whatever its subject, and requires count of them, each naming
// subject, messageID and cause: a WARN on another copy of the publication is one more, not one
// left out. Listener records are JSON, while the bus's default slog bridge and Dispatch's text
// handler write key=value fields. Fixture identities contain no whitespace.
func requirePublishWarning(t *testing.T, output, producer, subject, messageID, cause string, count int) {
	t.Helper()
	var matches int
	for line := range strings.Lines(output) {
		if !strings.Contains(line, "envoy logical publish ownership unresolved") {
			continue
		}
		attributes := make(map[string]string)
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil {
			for key, value := range record {
				attributes[key] = fmt.Sprint(value)
			}
		} else {
			for _, field := range strings.Fields(line) {
				if field == "WARN" {
					attributes["level"] = "WARN"
				}
				if key, value, ok := strings.Cut(field, "="); ok {
					attributes[key] = strings.Trim(value, `"`)
				}
			}
		}
		if attributes["producer"] != producer {
			continue
		}
		matches++
		if attributes["level"] != "WARN" || attributes["subject"] != subject || attributes["message_id"] != messageID || attributes["cause"] != cause {
			t.Errorf("unresolved WARN fields=%v, want producer=%s subject=%s message_id=%s cause=%s", attributes, producer, subject, messageID, cause)
		}
	}
	if matches != count {
		t.Fatalf("unresolved WARN count for %s=%d, want %d, on %s", producer, matches, count, subject)
	}
	t.Logf("unresolved WARN producer=%s subject=%s message_id=%s cause=%s count=%d", producer, subject, messageID, cause, matches)
}

type trafficPublication struct {
	kind, producer, transport, subject, target, role string
	path                                             string
}

func (p trafficPublication) body(key string) string {
	fields := map[string]any{"message": "a real-process native publication", "source": "agent",
		"source_session": "ses_traffic_native_sender", "idempotency_key": key}
	if p.kind == "send" || p.kind == "handoff" {
		fields["target_session"] = p.target
	} else if p.role != "" {
		fields["topic"] = contracts.RoleTopicPrefix + p.role
	} else {
		fields["topic"] = p.subject
	}
	body, _ := json.Marshal(fields)
	return string(body)
}

func (p trafficPublication) messageID(key string) string {
	dedupe := bus.PublishDedupePrefix + key
	if p.kind == "send" || p.kind == "handoff" {
		dedupe = contracts.AgentSendDedupeKey(p.target, key)
	}
	if p.kind == "forward" {
		dedupe = "envoy.role.forward." + dedupe
	}
	if p.kind == "keep" {
		return bus.KeptMsgID(dedupe, p.role)
	}
	if p.kind == "handoff" {
		return "legion.handoff." + dedupe + ":" + p.subject
	}
	return bus.ForwardMsgID(dedupe, p.subject)
}

func (r *trafficRig) publicationCase(kind string) trafficPublication {
	target, role := r.name("ses_traffic_native_"), r.name("traffic-native-role-")
	p := trafficPublication{kind: kind, producer: bus.ProducerListenerPublish, transport: bus.TransportJetStream,
		subject: r.name("notifications.team.traffic-native-"), target: target, path: "/v1/messages/publish"}
	switch kind {
	case "send":
		p.producer, p.subject, p.path = bus.ProducerListenerSend, contracts.LegacyAgentSubject(target), "/v1/messages/send"
	case "keep":
		p.role, p.subject = role, bus.KeptRoleSubject(role)
	case "forward":
		p.role, p.subject, p.transport = role, contracts.LegacyAgentSubject(target), bus.TransportCore
	case "handoff":
		p.producer, p.path = bus.ProducerListenerSend, "/v1/messages/send"
		p.subject = listenerwire.LegionHandoffSubject("infra", target)
	}
	return p
}

func (r *trafficRig) preparePublication(t *testing.T, listener *listenertest.Listener, p trafficPublication) {
	t.Helper()
	switch p.kind {
	case "send", "publish", "forward":
		register(t, listener, trafficSession{id: p.target, plugin: trafficPiNew, topics: []string{p.subject}})
		if p.kind == "forward" {
			callOK(t, listener, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, p.target, p.role), http.StatusOK)
		}
	case "handoff":
		entry := fmt.Sprintf(`{"session_id":%q,"legion_project":"infra","issue":"TRAF-1","role":"implementer","role_token":"legion-infra-traf-1-implementer","title":"Traffic implementer","harness":"omp","started_at":"2026-10-26T03:00:00Z"}`, p.target)
		for path, body := range map[string]string{
			"/v1/legion/agents/sessions/" + p.target: entry,
			"/v1/legion/projects/infra":              fmt.Sprintf(`{"answering":true,"updated_at":%q}`, time.Now().UTC().Format("2006-01-02T15:04:05.000Z07:00")),
		} {
			if status, answer := listener.Call(t, http.MethodPut, path, body); status != http.StatusOK {
				t.Fatalf("prepare hand-off PUT %s=%d: %s", path, status, answer)
			}
		}
	}
}

// Rows 1–6 run through real HTTP routes. A held native PubAck is discarded, then the
// observation build reconnects the producer's actual NATS connection in place, as
// the package fixtures do. The second answer is a native Duplicate, never a fake.
func (r *trafficRig) listenerPublications(t *testing.T) {
	// Not parallel: rows reuse machine IDs, rendered grants and recorder prefixes.
	for _, kind := range trafficPublicationKinds {
		t.Run(kind, func(t *testing.T) {
			// Not parallel: producer kinds reuse the fault and read-refused listeners' identities.
			for _, resolution := range trafficPublicationResolutions {
				t.Run(resolution, func(t *testing.T) {
					// Not parallel: resolutions reuse a machine binding and cumulative recorder prefix.
					p := r.publicationCase(kind)
					url, seed, machine, prefix := r.server.AdminURL, "", trafficFault, trafficFaultPrefix
					if resolution == "readback_failed" {
						url, seed, machine, prefix = r.server.URL(), r.unreadSeed, trafficUnread, trafficUnreadPrefix
					}
					prefix = trafficPublicationPrefix(prefix, kind, resolution)
					startPrefix := prefix
					if resolution == "mismatch" {
						startPrefix += "_seed"
					}
					relay := testnats.StartReplyHoldRelay(t, url, p.subject)
					listener := r.start(t, trafficListener{machine: machine, url: relay.URL(), seed: seed, prefix: startPrefix})
					t.Cleanup(func() { stopTrafficListener(t, listener) })
					r.preparePublication(t, listener, p)
					if resolution == "readback_failed" {
						r.unreadPermission(t, true)
						t.Cleanup(func() { r.unreadPermission(t, false) })
					}
					key := id.New()
					status := http.StatusOK
					if kind == "keep" {
						status = http.StatusAccepted
					}
					if resolution == "mismatch" {
						seeded := startTrafficRequest(testwait.Context(t), listener, http.MethodPost, p.path, p.body(key))
						awaitTrafficReply(t, listener, relay)
						if err := relay.Release(); err != nil {
							t.Fatal(err)
						}
						receiveTrafficAnswer(t, seeded, status)
						// A fresh real process has no confirmed-request cache from the seed.
						stopTrafficListener(t, listener)
						listener = r.start(t, trafficListener{machine: machine, url: relay.URL(), seed: seed, prefix: prefix})
					}
					before := trafficSamples(listener.Metrics(t))
					ctx, cancel := context.WithCancel(testwait.Context(t))
					defer cancel()
					var answer trafficAnswer
					r.measured(t, kind+"/"+resolution, []trafficProgram{listenerProgram(listener, machine, prefix)}, func() {
						done := startTrafficRequest(ctx, listener, http.MethodPost, p.path, p.body(key))
						awaitTrafficReply(t, listener, relay)
						if resolution == "finish" {
							relay.Drop()
							cancel()
							select {
							case <-done:
							case <-time.After(time.Minute):
								t.Fatal("cancelled producer request did not end")
							}
							return
						}
						if resolution != "ordinary" {
							relay.Drop()
							listener.Control.Publication(t, listenertest.PublicationCommand{Action: "reconnect"})
							awaitTrafficReply(t, listener, relay)
						}
						if err := relay.Release(); err != nil {
							t.Fatal(err)
						}
						if resolution == "readback_failed" {
							status = http.StatusServiceUnavailable
							if kind == "keep" {
								status = http.StatusNotFound
							}
						}
						answer = receiveTrafficAnswer(t, done, status)
					})
					records, retries := float64(1), float64(0)
					if resolution != "ordinary" && resolution != "finish" {
						retries = 1
					}
					if resolution == "mismatch" || resolution == "readback_failed" || resolution == "finish" {
						records = 0
					}
					want := published(p.producer, p.transport, 1, records, retries)
					read := func() map[string]float64 { return trafficSamples(listener.Metrics(t)) }
					requireChange(t, "native "+kind+"/"+resolution, before, awaitChange(t, "publication accounting", before, want, read), trafficPublished, want)
					var result struct {
						contracts.Envelope
						Duplicate bool `json:"duplicate"`
						Kept      bool `json:"kept"`
					}
					if resolution != "finish" && resolution != "readback_failed" {
						if err := json.Unmarshal([]byte(answer.body), &result); err != nil {
							t.Fatal(err)
						}
						if result.Duplicate != (resolution == "mismatch") {
							t.Fatalf("native delivery duplicate=%t, want %t: %s", result.Duplicate, resolution == "mismatch", answer.body)
						}
					}
					cause, count := "", 0
					if resolution == "readback_failed" {
						cause, count = "readback_failed", 1
					}
					if resolution == "finish" {
						cause, count = "no_readback", 1
					}
					stopTrafficListener(t, listener)
					requireTrafficWarning(t, listener, p.producer, p.subject, p.messageID(key), cause, count)
				})
			}
		})
	}
	t.Run("validation", func(t *testing.T) {
		// Not parallel: the validation rows share the main listener's publication counters.
		read := func() map[string]float64 { return trafficSamples(r.main.Metrics(t)) }
		for _, path := range []string{"/v1/messages/send", "/v1/messages/publish"} {
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				before := read()
				status, _ := r.main.Call(t, method, path, "{")
				wantStatus := http.StatusBadRequest
				if method == http.MethodGet {
					wantStatus = http.StatusMethodNotAllowed
				}
				if status != wantStatus {
					t.Fatalf("validation %s %s=%d, want %d", method, path, status, wantStatus)
				}
				requireChange(t, "validation before producer entry", before, read(), trafficPublished, map[string]float64{})
			}
		}
	})
}

// These are fixture inputs, not a second classifier. The census must classify each
// independently, and its histogram count and sum must match these scripted sizes.
func trafficFamilySubjects() map[string]string {
	return map[string]string{
		"agent":            contracts.LegacyAgentSubject("ses_traffic_sizes"),
		"dispatch":         "notifications.dispatch.issue.TRAF-1.traffic",
		"github":           "notifications.github.traffic-org.traffic-repo.traffic",
		"slack":            "notifications.slack.traffic.sizes",
		"legion":           "notifications.legion.traffic.state",
		"ghostwispr":       "notifications.ghostwispr.traffic",
		"whatsapp":         "notifications.whatsapp.traffic",
		"team":             "notifications.team.traffic-sizes",
		"envoy_exceptions": bus.ExceptionTopicPrefix + "notifications.team.traffic-sizes",
		"envoy_kept":       bus.KeptRoleSubject("traffic-size-role"),
		"envoy_resume":     bus.SessionResumeSubject("ses_traffic_sizes"),
		"envoy_takeover":   bus.TakeoverSubject("traffic-size-role", "ses_traffic_sizes", "1"),
		"other":            recipientsOther,
	}
}

func (r *trafficRig) deletedConsumerError(t *testing.T) {
	// Not parallel: the missing-consumer request uses the main listener's counter bank.
	listener := r.main
	session := r.name("ses_traffic_deleted_")
	hold := listener.Control.Arm(t, listenertest.BarrierRelayBeforePull, listenertest.Selector{SessionID: session})
	t.Cleanup(func() { listener.Control.Release(t, hold.ID) })
	seq := listener.Control.Seq(t)
	register(t, listener, trafficSession{id: session, plugin: trafficPiNew})
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
	defer cancel()
	if _, ok := listener.Control.AwaitWithin(t, ctx, seq, "the session's first pull parked before deletion", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventReached && e.Hold == hold.ID
	}); !ok {
		t.Fatalf("could not park the session's first pull; listener:\n%s", listener.Output.String())
	}
	name, ok := bus.SessionConsumerName(session)
	if !ok {
		t.Fatalf("invalid fixture session %s", session)
	}
	if err := r.js.DeleteConsumer(testwait.Context(t), bus.Stream, name); err != nil {
		t.Fatal(err)
	}
	before := listenertest.MustAPICut(t, listener.Metrics(t))
	want := map[string]uint64{
		"R CONSUMER.INFO raw session_consumers 10014": 1,
		"O session_consumers api returned_error none": 1,
	}
	r.measured(t, "deleted session consumer", []trafficProgram{listenerProgram(listener, trafficMain, trafficMainPrefix)}, func() {
		if status, body := listener.Call(t, http.MethodDelete, "/v1/sessions/"+session, ""); status != http.StatusOK {
			t.Fatalf("stop of the deleted consumer's session=%d: %s", status, body)
		}
		var after listenertest.APICut
		testwait.Holds(time.Minute, testwait.Poll, func() bool {
			after = listenertest.MustAPICut(t, listener.Metrics(t))
			for key, n := range want {
				if after.Events[key]-before.Events[key] < n {
					return false
				}
			}
			return true
		})
		for key, n := range want {
			if got := after.Events[key] - before.Events[key]; got != n {
				t.Fatalf("deleted consumer %s delta=%d, want %d", key, got, n)
			}
		}
		t.Logf("deleted-consumer expected and observed: %v", want)
	})
}

var trafficPublicationKinds = []string{"send", "publish", "keep", "forward", "handoff"}
var trafficPublicationResolutions = []string{"ordinary", "match", "mismatch", "readback_failed", "finish"}

func trafficPublicationPrefix(base, kind, resolution string) string {
	return base + "_" + kind + "_" + resolution
}

// Register every known lifetime before any program starts. Reusing a machine ID
// must not mix a restarted bank with a previous process's recorder requests.
func trafficRecorderPrefixes() []string {
	prefixes := []string{trafficMainPrefix, trafficFaultPrefix, trafficDeniedPrefix,
		trafficRestrictedPrefix, trafficUnreadPrefix, trafficDispatchPrefix}
	prefixes = append(prefixes, trafficFaultPrefix+"_edge")
	prefixes = append(prefixes, trafficFaultPrefix+"_internal_stored_duplicates", trafficFaultPrefix+"_internal_full_refusals",
		trafficFaultPrefix+"_past_seed", trafficFaultPrefix+"_past_repeat", trafficFaultPrefix+"_mixed_keep", trafficFaultPrefix+"_internal_drain", trafficFaultPrefix+"_keep_after_cancel")
	for _, name := range trafficWebhookCaseNames {
		prefixes = append(prefixes, trafficFaultPrefix+"_webhook_"+name)
	}
	for _, name := range trafficOutboxCaseNames {
		prefix := trafficDispatchPrefix + "_" + name
		prefixes = append(prefixes, prefix, prefix+"_later")
	}
	for _, base := range []string{trafficFaultPrefix, trafficUnreadPrefix} {
		for _, kind := range trafficPublicationKinds {
			for _, resolution := range trafficPublicationResolutions {
				prefix := trafficPublicationPrefix(base, kind, resolution)
				prefixes = append(prefixes, prefix, prefix+"_seed")
			}
		}
	}
	return prefixes
}

var trafficOutboxCaseNames = []string{"lost_fresh", "lost_seeded", "failed_record_replay", "partial_end_hold", "full_stream", "mixed"}

type trafficOutboxFixture struct {
	rig                           *trafficRig
	process                       *dispatchProcess
	relay                         *testnats.ReplyHoldRelay
	subject, ownerSubject, prefix string
	wire                          *natsgo.Subscription
	// issueSubject is the event's project-keyed owner subject, which issueCopies follows.
	issueSubject string
	issueCopies  *trafficIssueCopies
}

func (r *trafficRig) startOutboxFixture(t *testing.T, name string, sessionCopy bool) *trafficOutboxFixture {
	t.Helper()
	// Each database starts its event sequence again, so reserve distinct issue subjects too.
	first := r.names.Add(1000)
	key := fmt.Sprintf("TRAF-%d", first+1)
	owner := "notifications.dispatch.issue." + key + ".message.created"
	subject := owner
	if sessionCopy {
		subject = contracts.LegacyAgentSubject(trafficOutboxSession)
	}
	relay := testnats.StartReplyHoldRelay(t, r.server.AdminURL, subject)
	wire, err := r.admin.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wire.Unsubscribe() })
	if err := r.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	fixture := &trafficRig{server: r.server, admin: r.admin, js: r.js, stream: r.stream, recorder: r.recorder, database: database, events: events.NewBroker()}
	fixture.names.Store(first)
	issueSubject := contracts.DispatchIssueSubject("TRAF", key, "message.created")
	f := &trafficOutboxFixture{rig: fixture, relay: relay, subject: subject, ownerSubject: owner, prefix: trafficDispatchPrefix + "_" + name, wire: wire,
		issueSubject: issueSubject, issueCopies: watchIssueCopies(t, r.admin, r.stream, issueSubject)}
	f.start(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("outbox %s:\n%s", name, f.process.Output.String())
		}
		stopTrafficDispatch(t, f.process)
	})
	return f
}

func (f *trafficOutboxFixture) start(t *testing.T) {
	t.Helper()
	f.process = startDispatchProcessWith(t, f.rig.database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: f.relay.URL(), Env: map[string]string{"DISPATCH_NATS_INBOX_PREFIX": f.prefix},
	})
	f.process.waitHealthy(t)
	f.rig.dispatch = f.process
}

func stopTrafficDispatch(t *testing.T, p *dispatchProcess) {
	t.Helper()
	select {
	case <-p.Exited:
		return
	default:
	}
	p.Terminate(t)
	p.WaitExit(t, "SIGTERM")
}

func (f *trafficOutboxFixture) metrics(t *testing.T) map[string]float64 {
	t.Helper()
	return trafficSamples(string(f.process.call(t, http.MethodGet, "/metrics", "", http.StatusOK)))
}

func (f *trafficOutboxFixture) program() trafficProgram {
	return trafficProgram{name: "Dispatch " + f.prefix, prefix: f.prefix, metrics: func(t *testing.T) string {
		return string(f.process.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
	}}
}

func (f *trafficOutboxFixture) held(t *testing.T) {
	t.Helper()
	if !testwait.Holds(time.Minute, testwait.Poll, f.relay.Held) {
		t.Fatalf("outbox did not receive a held native PubAck:\n%s", f.process.Output.String())
	}
}

func (f *trafficOutboxFixture) release(t *testing.T) {
	t.Helper()
	if err := f.relay.Release(); err != nil {
		t.Fatal(err)
	}
}

func (f *trafficOutboxFixture) recordFailure(t *testing.T, fail bool) {
	t.Helper()
	statement := `drop trigger traffic_refuse_record on events`
	if fail {
		statement = `
			create function traffic_refuse_record() returns trigger language plpgsql as $$
			begin raise exception 'traffic fixture refuses the guarded publication record'; end $$;
			create trigger traffic_refuse_record before update of published_destinations on events
			for each row execute function traffic_refuse_record();`
	}
	if _, err := f.rig.database.Pool.Exec(testwait.Context(t), statement); err != nil {
		t.Fatal(err)
	}
}

func (f *trafficOutboxFixture) due(t *testing.T, id int64) {
	t.Helper()
	if _, err := f.rig.database.Pool.Exec(testwait.Context(t), `
		with due as (update events set next_attempt_at=null where id=$1 returning id)
		select pg_notify('dispatch_events','') from due`, id); err != nil {
		t.Fatal(err)
	}
}

func (f *trafficOutboxFixture) attempts(t *testing.T, id int64, want int) {
	t.Helper()
	var got int
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool {
		if err := f.rig.database.Pool.QueryRow(testwait.Context(t), `select attempt_count from events where id=$1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got >= want
	}) || got != want {
		t.Fatalf("outbox event %d attempts=%d, want %d; output:\n%s", id, got, want, f.process.Output.String())
	}
}

// Every attempt must retain the event's native identity, bytes and headers.
// The reply inbox is intentionally not compared: it belongs to a native request.
func (f *trafficOutboxFixture) unchangedWire(t *testing.T, id int64, want int) {
	t.Helper()
	if err := f.rig.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	if pending, _, err := f.wire.Pending(); err != nil || pending != want {
		t.Fatalf("outbox wire publications=%d (%v), want %d", pending, err, want)
	}
	var first *natsgo.Msg
	wantID := bus.ForwardMsgID(fmt.Sprintf("dispatch-%d", id), f.subject)
	for i := range want {
		msg, err := f.wire.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		if got := msg.Header.Get(natsgo.MsgIdHdr); got != wantID {
			t.Fatalf("outbox native message_id=%q, want %q", got, wantID)
		}
		if first == nil {
			first = msg
			continue
		}
		if !bytes.Equal(first.Data, msg.Data) || !maps.EqualFunc(first.Header, msg.Header, func(a, b []string) bool { return slices.Equal(a, b) }) {
			t.Fatalf("outbox changed its envelope or headers between attempts %d and 1", i+1)
		}
	}
	t.Logf("outbox: %d native sends kept message_id=%s and identical envelope/header bytes", want, wantID)
}

// issueCopyMark reads the project-keyed copy's evidence now, the mark a step's change starts from.
func (f *trafficOutboxFixture) issueCopyMark(t *testing.T) trafficIssueCopyCount {
	t.Helper()
	return f.issueCopies.count(t, f.issueSubject)
}

// requireChange waits for and requires the fixture's publication change since before: base, the
// faulted copy's and the logical publication's, plus the project-keyed copy's own since mark, which
// the step sent at least sent times.
func (f *trafficOutboxFixture) requireChange(t *testing.T, what string, before, base map[string]float64, mark trafficIssueCopyCount, sent int) {
	t.Helper()
	f.issueCopies.await(t, what, before, base, mark, sent, func() map[string]float64 { return f.metrics(t) }, f.issueSubject)
}

func requireOutboxWarning(t *testing.T, output, subject, messageID string, want int) {
	t.Helper()
	requirePublishWarning(t, output, bus.ProducerDispatchOutbox, subject, messageID, "no_readback", want)
}

func (r *trafficRig) outboxPublications(t *testing.T) {
	// Not parallel: rows share the stream and compare one publisher lifetime at a time.
	for _, seeded := range []bool{false, true} {
		name := "lost_fresh"
		if seeded {
			name = "lost_seeded"
		}
		t.Run(name, func(t *testing.T) {
			// Not parallel: the seed and repeated holder publish the same native event identity.
			f := r.startOutboxFixture(t, name, false)
			start := f.issueCopyMark(t)
			if seeded {
				f.recordFailure(t, true)
			}
			id := f.rig.outboxEvent(t, "", "an outbox lost-acknowledgement event")
			f.held(t)
			if seeded {
				f.release(t)
				f.held(t) // The failed record's replay is a native Duplicate, held unanswered.
				f.requireChange(t, "earlier holder's counted copy", map[string]float64{}, published(bus.ProducerDispatchOutbox, bus.TransportJetStream, 0, 1, 0), start, 1)
				stopTrafficDispatch(t, f.process)
				f.relay.Drop()
				f.recordFailure(t, false)
				f.prefix += "_later"
				f.start(t)
				f.due(t, id)
				f.held(t)
			}
			before, mark := f.metrics(t), f.issueCopyMark(t)
			f.rig.measured(t, name, []trafficProgram{f.program()}, func() {
				f.relay.Drop()
				f.held(t) // The unchanged native wait ends, and the next scan gets Duplicate.
				f.release(t)
				f.rig.awaitPublished(t, id)
			})
			attempts := 2
			if seeded {
				attempts = 4
			}
			f.unchangedWire(t, id, attempts)
			f.requireChange(t, "outbox "+name, before, published(bus.ProducerDispatchOutbox, bus.TransportJetStream, 1, 0, 1), mark, 1)
			messageID := bus.ForwardMsgID(fmt.Sprintf("dispatch-%d", id), f.subject)
			requireOutboxWarning(t, f.process.Output.String(), f.subject, messageID, 1)
			stopTrafficDispatch(t, f.process)
			requireOutboxWarning(t, f.process.Output.String(), f.subject, messageID, 1)
		})
	}
	t.Run("failed_record_replay", func(t *testing.T) {
		// Not parallel: the two scans share the same held event and guarded database update.
		f := r.startOutboxFixture(t, "failed_record_replay", false)
		f.recordFailure(t, true)
		before, mark := f.metrics(t), f.issueCopyMark(t)
		id := f.rig.outboxEvent(t, "", "an event whose first publication record fails")
		f.held(t)
		f.release(t)
		f.held(t)
		f.requireChange(t, "outbox failed database record", before, published(bus.ProducerDispatchOutbox, bus.TransportJetStream, 0, 1, 0), mark, 1)
		f.recordFailure(t, false)
		f.release(t)
		f.rig.awaitPublished(t, id)
		f.unchangedWire(t, id, 2)
		// The failed record left the project-keyed copy unrecorded too, so the replay sends it again.
		f.requireChange(t, "outbox successful committed replay", before, published(bus.ProducerDispatchOutbox, bus.TransportJetStream, 1, 1, 1), mark, 2)
		requireOutboxWarning(t, f.process.Output.String(), f.subject, bus.ForwardMsgID(fmt.Sprintf("dispatch-%d", id), f.subject), 0)
	})
	t.Run("partial_end_hold", r.outboxPartialHold)
	t.Run("mixed", r.outboxMixed)
	t.Run("full_stream", r.outboxFullStream)
}

func (r *trafficRig) unreadPermission(t *testing.T, refused bool) {
	t.Helper()
	denied := testnats.ListenerGrant(t, trafficDenied)
	denied.Publish.Deny = append(denied.Publish.Deny, trafficDeniedAPI, trafficDeniedTopic, trafficDeniedNext)
	unread := testnats.ListenerGrant(t, trafficUnread)
	if refused {
		unread.Publish.Deny = append(unread.Publish.Deny, "$JS.API.STREAM.MSG.GET."+bus.Stream)
	}
	r.server.Regrant(t, testnats.GrantedUser{Public: r.deniedPublic, Grant: denied}, testnats.GrantedUser{Public: r.unreadPublic, Grant: unread})
}

var trafficWebhookCaseNames = []string{
	"github_fresh", "github_seeded", "github_finish", "github_resend_new",
	"slack_fresh", "slack_seeded", "slack_finish", "slack_resend_new",
}

func publicationSeries(samples map[string]float64) map[string]bool {
	series := make(map[string]bool)
	for name := range samples {
		if slices.Contains(trafficPublished, seriesName(name)) {
			series[name] = true
		}
	}
	return series
}

func (r *trafficRig) webhookPublications(t *testing.T) {
	// Not parallel: deliveries share the stream, and each row measures its own listener lifetime.
	for _, name := range trafficWebhookCaseNames {
		t.Run(name, func(t *testing.T) {
			// Not parallel: the relay and the seed handling share one delivery's native identity.
			route, mode, _ := strings.Cut(name, "_")
			delivery := r.name("traffic-native-webhook-")
			var body []byte
			path, subject, messageID := "/webhook/github", "notifications.github."+trafficOwner+"."+trafficRepo+".push.branch.main", ""
			headers := func() http.Header {
				header := make(http.Header)
				if route == "github" {
					mac := hmac.New(sha256.New, []byte(trafficGitHubSecret))
					mac.Write(body)
					header.Set("X-GitHub-Event", "push")
					header.Set("X-GitHub-Delivery", delivery)
					header.Set("X-GitHub-Hook-ID", trafficHookA)
					header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
				} else {
					timestamp := strconv.FormatInt(time.Now().Unix(), 10)
					mac := hmac.New(sha256.New, []byte(trafficSlackSecret))
					mac.Write([]byte("v0:" + timestamp + ":" + string(body)))
					header.Set("X-Slack-Request-Timestamp", timestamp)
					header.Set("X-Slack-Signature", "v0="+hex.EncodeToString(mac.Sum(nil)))
				}
				return header
			}
			if route == "github" {
				payload := map[string]any{"ref": "refs/heads/main", "after": strings.Repeat("b", 40), "before": strings.Repeat("a", 40),
					"pusher": map[string]any{"name": "octocat"}, "sender": map[string]any{"login": "octocat", "type": "User"}, "repository": trafficRepository()}
				var err error
				body, err = json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				items := envelopesOf(t, trafficDelivery{event: "push", delivery: delivery, body: payload})
				if len(items) != 1 || items[0].Topic != subject {
					t.Fatalf("invalid single-envelope GitHub fixture: %+v", items)
				}
				messageID = bus.ForwardMsgID("github."+delivery, subject)
			} else {
				body = slackMentionBody(delivery)
				path, subject = "/webhook/slack", "notifications.slack.T01234567.C01234567.mention"
				messageID = bus.ForwardMsgID("slack."+delivery, subject)
			}
			wire, err := r.admin.SubscribeSync(subject)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = wire.Unsubscribe() })
			if err := r.admin.Flush(); err != nil {
				t.Fatal(err)
			}
			relay := testnats.StartReplyHoldRelay(t, r.server.AdminURL, subject)
			url := relay.URL()
			var unsent *testnats.UnansweredRelay
			if mode == "resend_new" {
				unsent = testnats.StartUnansweredRelayOn(t, url, subject)
				url = unsent.URL()
			}
			prefix := trafficFaultPrefix + "_webhook_" + name
			listener := r.start(t, trafficListener{machine: "traffic-webhook-" + name, url: url, prefix: prefix, webhooks: true,
				holds: []string{listenertest.BarrierAPIPeriodicBeforeWork, listenertest.BarrierCensusBeforeFetch}})
			t.Cleanup(func() { stopTrafficListener(t, listener) })
			listener.WaitForOutput(t, liveAPIReady)
			ctx, stop := context.WithTimeout(testwait.Context(t), time.Minute)
			defer stop()
			if _, ok := listener.Control.AwaitWithin(t, ctx, 0, "webhook fixture census parked before notification reads", func(e listenertest.Event) bool {
				return e.Barrier == listenertest.BarrierCensusBeforeFetch
			}); !ok {
				t.Fatalf("webhook fixture did not park its census:\n%s", listener.Output.String())
			}
			start := func(ctx context.Context) <-chan trafficAnswer {
				return startTrafficRequest(ctx, listener, http.MethodPost, path, string(body), headers())
			}
			var seedSequence uint64
			if mode == "seeded" {
				done := start(testwait.Context(t))
				awaitTrafficReply(t, listener, relay)
				if err := relay.Release(); err != nil {
					t.Fatal(err)
				}
				receiveTrafficAnswer(t, done, http.StatusOK)
				seed, err := r.stream.GetLastMsgForSubject(testwait.Context(t), subject)
				if err != nil {
					t.Fatal(err)
				}
				seedSequence = seed.Sequence
				if _, err := wire.NextMsgWithContext(testwait.Context(t)); err != nil {
					t.Fatal(err)
				}
			}
			before := trafficSamples(listener.Metrics(t))
			readbacks := func() int {
				if err := r.recorder.Flush(testwait.Context(t)); err != nil {
					t.Fatal(err)
				}
				var n int
				for _, api := range r.recorder.Subjects()[prefix] {
					if api == "$JS.API.STREAM.MSG.GET."+bus.Stream {
						n++
					}
				}
				return n
			}
			getsBefore := readbacks()
			request, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			r.measured(t, "webhook "+name, []trafficProgram{listenerProgram(listener, name, prefix)}, func() {
				if unsent != nil {
					unsent.Arm(1)
				}
				done := start(request)
				if unsent != nil {
					testwait.Eventually(t, "the first webhook send dropped before the server", func() bool { return unsent.Sent() == 1 })
				} else {
					awaitTrafficReply(t, listener, relay)
					relay.Drop()
				}
				if mode == "finish" {
					cancel()
					select {
					case answer := <-done:
						if answer.err == nil {
							t.Fatalf("cancelled webhook returned %d without a client error", answer.status)
						}
					case <-time.After(time.Minute):
						t.Fatal("cancelled webhook did not end")
					}
					return
				}
				listener.Control.Publication(t, listenertest.PublicationCommand{Action: "reconnect"})
				awaitTrafficReply(t, listener, relay)
				if err := relay.Release(); err != nil {
					t.Fatal(err)
				}
				receiveTrafficAnswer(t, done, http.StatusOK)
			})
			if got := readbacks() - getsBefore; got != 0 {
				t.Fatalf("webhook readback requests=%d, want 0", got)
			}
			records, retries := float64(0), float64(1)
			wireCount := 2
			if mode == "finish" {
				retries = 0
				wireCount = 1
			}
			if unsent != nil {
				records, retries, wireCount = 1, 0, 1
				if unsent.Sent() != 2 {
					t.Fatalf("webhook internal resend sent %d times, want 2", unsent.Sent())
				}
			}
			want := published(bus.ProducerWebhook, bus.TransportJetStream, 1, records, retries)
			after := awaitChange(t, "webhook publication finalized", before, want, func() map[string]float64 { return trafficSamples(listener.Metrics(t)) })
			if !maps.Equal(publicationSeries(before), publicationSeries(after)) {
				t.Fatal("webhook introduced a new publication metric series")
			}
			if err := r.admin.Flush(); err != nil {
				t.Fatal(err)
			}
			if pending, _, err := wire.Pending(); err != nil || pending != wireCount {
				t.Fatalf("webhook native sends=%d (%v), want %d", pending, err, wireCount)
			}
			var first *natsgo.Msg
			for range wireCount {
				msg, err := wire.NextMsgWithContext(testwait.Context(t))
				if err != nil {
					t.Fatal(err)
				}
				if msg.Header.Get(natsgo.MsgIdHdr) != messageID {
					t.Fatalf("webhook native message_id=%q, want %q", msg.Header.Get(natsgo.MsgIdHdr), messageID)
				}
				if first == nil {
					first = msg
				} else if !bytes.Equal(first.Data, msg.Data) {
					t.Fatal("webhook native resend changed its envelope")
				}
			}
			stored, err := r.stream.GetLastMsgForSubject(testwait.Context(t), subject)
			if err != nil {
				t.Fatal(err)
			}
			if stored.Header.Get(natsgo.MsgIdHdr) != messageID {
				t.Fatalf("stored webhook message_id=%q, want %q", stored.Header.Get(natsgo.MsgIdHdr), messageID)
			}
			if mode == "seeded" {
				if stored.Sequence != seedSequence {
					t.Fatalf("repeated webhook stored a new copy at %d, want its seed %d", stored.Sequence, seedSequence)
				}
			} else if !bytes.Equal(stored.Data, first.Data) {
				t.Fatal("webhook changed the native stored delivery")
			}
			requireChange(t, "webhook "+name, before, after, trafficPublished, want)
			stopTrafficListener(t, listener)
			requireTrafficWarning(t, listener, bus.ProducerWebhook, subject, messageID, "no_readback", 1)
		})
	}
}

// Park only producer-incremented retries. The test can make the unchanged event
// due and issue its real LISTEN wake without racing the wall-clock backoff.
func (f *trafficOutboxFixture) parkRetries(t *testing.T) {
	t.Helper()
	if _, err := f.rig.database.Pool.Exec(testwait.Context(t), `
		create function traffic_park_retry() returns trigger language plpgsql as $$
		begin
			if new.attempt_count > old.attempt_count then new.next_attempt_at=now()+interval '1 hour'; end if;
			return new;
		end $$;
		create trigger traffic_park_retry before update on events
		for each row execute function traffic_park_retry();`); err != nil {
		t.Fatal(err)
	}
}

func (r *trafficRig) outboxPartialHold(t *testing.T) {
	// Not parallel: the two real publisher lifetimes share one partially published event.
	register(t, r.main, trafficSession{id: trafficOutboxSession, plugin: trafficPiNew})
	standIn := listenertest.StartStandIn(t, r.admin, trafficOutboxSession, listenertest.Done)
	f := r.startOutboxFixture(t, "partial_end_hold", true)
	f.parkRetries(t)
	before, mark := f.metrics(t), f.issueCopyMark(t)
	id := f.rig.outboxEvent(t, "session:"+trafficOutboxSession, "partial event across publisher holds")
	f.held(t)
	f.relay.Drop()
	f.attempts(t, id, 1)
	f.requireChange(t, "partial success before endHold", before, published(bus.ProducerDispatchOutbox, bus.TransportJetStream, 0, 1, 0), mark, 1)
	messageID := bus.ForwardMsgID(fmt.Sprintf("dispatch-%d", id), f.subject)
	requireOutboxWarning(t, f.process.Output.String(), f.subject, messageID, 0)
	stopTrafficDispatch(t, f.process)
	requireOutboxWarning(t, f.process.Output.String(), f.subject, messageID, 1)
	testwait.Eventually(t, "the native stored partial copy to reach its real session", func() bool { return standIn.Frames() > 0 })
	f.prefix += "_later"
	f.start(t)
	before, mark = f.metrics(t), f.issueCopyMark(t)
	f.rig.measured(t, "later outbox hold", []trafficProgram{f.program()}, func() {
		f.due(t, id)
		f.held(t)
		f.release(t)
		f.rig.awaitPublished(t, id)
	})
	f.unchangedWire(t, id, 2)
	f.requireChange(t, "later hold does not recover discarded ownership", before, published(bus.ProducerDispatchOutbox, bus.TransportJetStream, 1, 0, 1), mark, 0)
	stopTrafficDispatch(t, f.process)
	requireOutboxWarning(t, f.process.Output.String(), f.subject, messageID, 0)
}

func (r *trafficRig) outboxMixed(t *testing.T) {
	// Not parallel: the event's native destinations share the same publication operation.
	target, role := r.name("ses_traffic_outbox_mixed_"), r.name("traffic-outbox-mixed-")
	register(t, r.main, trafficSession{id: target, plugin: trafficPiNew})
	standIn := listenertest.StartStandIn(t, r.admin, target, listenertest.Done)
	claimRecipientRole(t, r.main, target, role)
	f := r.startOutboxFixture(t, "mixed", false)
	before, mark := f.metrics(t), f.issueCopyMark(t)
	id := f.rig.outboxEvent(t, "role:"+role, "one mixed-transport outbox publication")
	f.held(t)
	f.release(t)
	f.rig.awaitPublished(t, id)
	f.unchangedWire(t, id, 1)
	f.requireChange(t, "one mixed-transport outbox event", before, published(bus.ProducerDispatchOutbox, "other", 1, 2, 0), mark, 1)
	testwait.Eventually(t, "the mixed event to reach its role holder", func() bool { return standIn.Frames() > 0 })
}

func (r *trafficRig) outboxFullStream(t *testing.T) {
	// Not parallel: the fixture temporarily fills the shared notification stream.
	target, topic := r.name("ses_traffic_full_"), r.name("notifications.team.traffic-full-")
	register(t, r.main, trafficSession{id: target, plugin: trafficPiNew, topics: []string{topic}})
	f := r.startOutboxFixture(t, "full_stream", false)
	f.parkRetries(t)
	restore := r.fillFixtureStream(t, 16<<10)

	for _, kind := range []string{"send", "publish"} {
		before := trafficSamples(r.main.Metrics(t))
		path, producer := "/v1/messages/send", bus.ProducerListenerSend
		fields := map[string]any{"target_session": target, "message": "a native stream-full refusal", "source": "agent", "source_session": "ses_traffic_full_sender", "idempotency_key": id.New()}
		if kind == "publish" {
			path, producer = "/v1/messages/publish", bus.ProducerListenerPublish
			delete(fields, "target_session")
			fields["topic"] = topic
		}
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		status, answer := r.main.Call(t, http.MethodPost, path, string(body))
		if status != http.StatusServiceUnavailable || !strings.Contains(answer, "full") {
			t.Fatalf("publisher-entered full-stream %s=%d: %s", kind, status, answer)
		}
		requireChange(t, "publisher-entered stream refusal "+kind, before, trafficSamples(r.main.Metrics(t)), trafficPublished, published(producer, bus.TransportJetStream, 1, 0, 1))
	}

	before, mark := f.metrics(t), f.issueCopyMark(t)
	event := f.rig.outboxEvent(t, "", "ten native answered stream-full refusals")
	for attempt := 1; attempt <= 10; attempt++ {
		if attempt > 1 {
			f.due(t, event)
		}
		f.held(t)
		f.release(t)
		f.attempts(t, event, attempt)
		requireChange(t, fmt.Sprintf("outbox full-stream refusal %d", attempt), before, f.metrics(t), trafficPublished, published(bus.ProducerDispatchOutbox, bus.TransportJetStream, 0, 0, float64(attempt)))
	}
	var unpublished bool
	if err := f.rig.database.Pool.QueryRow(testwait.Context(t), `select published_at is null from events where id=$1`, event).Scan(&unpublished); err != nil {
		t.Fatal(err)
	}
	if !unpublished {
		t.Fatal("threshold exhaustion was counted as outbox publication")
	}
	restore()
	f.due(t, event)
	f.held(t)
	f.release(t)
	f.rig.awaitPublished(t, event)
	f.unchangedWire(t, event, 11)
	f.requireChange(t, "outbox publishes after ten answered refusals", before, published(bus.ProducerDispatchOutbox, bus.TransportJetStream, 1, 1, 10), mark, 1)
}

// localNoSend holds each message route to both sides of the producer's entry for an envelope past
// the server's max payload. The route's early size check (refuseTooLargeToPublish) refuses an
// envelope already past it, with nothing sent, before the producer enters its publish: pre-publish
// validation, which counts no logical publish. An envelope of exactly the limit passes that check;
// the sender stamp then adds the source session to it, and the send's own payload check refuses it
// after the producer entered its publish: a definite local no-send, which counts one logical
// publish with no record and no retry. Each answer names the size it was refused by, so each row
// holds the refusal it meant.
func (r *trafficRig) localNoSend(t *testing.T) {
	// Not parallel: both routes share a deliberately small native payload limit.
	const maxPayload = 8192
	_, uri := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d", maxPayload), []string{"-js"}, true)
	const prefix = "_INBOX_traffic_local_no_send"
	recorder := testnats.RecordJSAPI(t, uri, prefix)
	listener := r.start(t, trafficListener{machine: "traffic-local-no-send", url: uri, prefix: prefix})
	t.Cleanup(func() { stopTrafficListener(t, listener) })
	local := &trafficRig{recorder: recorder}
	target, topic := r.name("ses_traffic_local_"), r.name("notifications.team.traffic-local-")
	register(t, listener, trafficSession{id: target, plugin: trafficPiNew, topics: []string{topic}})
	admin := testnats.Connect(t, uri)
	// The sender registered nothing and holds no role, so its stamp is its session id alone: the
	// bytes it adds to an envelope are the sender field written after trace_id.
	const sender = "ses_traffic_local_sender"
	stamp, err := json.Marshal(contracts.EnvelopeSender{SessionID: sender})
	if err != nil {
		t.Fatal(err)
	}
	stamped := len(`,"sender":`) + len(stamp)
	for _, kind := range []string{"send", "publish"} {
		producer, path, subject := bus.ProducerListenerSend, "/v1/messages/send", contracts.LegacyAgentSubject(target)
		if kind == "publish" {
			producer, path, subject = bus.ProducerListenerPublish, "/v1/messages/publish", topic
		}
		wire, err := admin.SubscribeSync(subject)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = wire.Unsubscribe() })
		if err := admin.Flush(); err != nil {
			t.Fatal(err)
		}
		// refused sends message on the route, which must answer 413 with nothing on the wire, and
		// returns the series before it and the envelope size the answer names against the limit.
		refused := func(what, message string) (map[string]float64, int) {
			t.Helper()
			fields := map[string]any{"target_session": target, "message": message, "source": "agent", "source_session": sender, "idempotency_key": id.New()}
			if kind == "publish" {
				delete(fields, "target_session")
				fields["topic"] = topic
			}
			body, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			before := trafficSamples(listener.Metrics(t))
			var answer string
			local.measured(t, what, []trafficProgram{listenerProgram(listener, kind, prefix)}, func() {
				status, answered := listener.Call(t, http.MethodPost, path, string(body))
				if status != http.StatusRequestEntityTooLarge {
					t.Fatalf("%s=%d: %s", what, status, answered)
				}
				answer = answered
			})
			if err := admin.Flush(); err != nil {
				t.Fatal(err)
			}
			if pending, _, err := wire.Pending(); err != nil || pending != 0 {
				t.Fatalf("%s reached NATS %d times (%v), want 0", what, pending, err)
			}
			size, limit := namedEnvelopeSize(t, what, answer)
			if limit != maxPayload {
				t.Fatalf("%s: the answer names a max payload of %d bytes, want %d: %s", what, limit, maxPayload, answer)
			}
			return before, size
		}

		early := "pre-publish size refusal " + kind
		oversized := strings.Repeat("m", 64<<10)
		before, size := refused(early, oversized)
		if size <= maxPayload {
			t.Fatalf("%s: refused an envelope of %d bytes, within the max payload of %d", early, size, maxPayload)
		}
		requireChange(t, early, before, trafficSamples(listener.Metrics(t)), trafficPublished, published(producer, bus.TransportJetStream, 0, 0, 0))

		// Every field of the envelope but the message keeps its length from one request to the
		// next: 32-hex ids and idempotency keys, a 13-digit issued_at, and a payload summary of the
		// message's first 159 runes and an ellipsis. So the message of the next request makes the
		// envelope the route weighs exactly the max payload, which the early check lets through.
		entered := "producer-entered local no-send " + kind
		before, size = refused(entered, strings.Repeat("m", maxPayload-(size-len(oversized))))
		if want := maxPayload + stamped; size != want {
			t.Fatalf("%s: refused an envelope of %d bytes, want %d: the max payload and the %d bytes of the sender stamp", entered, size, want, stamped)
		}
		requireChange(t, entered, before, trafficSamples(listener.Metrics(t)), trafficPublished, published(producer, bus.TransportJetStream, 1, 0, 0))
	}
}

// namedEnvelopeSize reads, from a 413 answer's error, the envelope size and the server's max
// payload a refusal of an envelope past that limit names (internal/bus's envelopeTooLarge).
func namedEnvelopeSize(t *testing.T, what, answer string) (size, maxPayload int) {
	t.Helper()
	var refusal listenerwire.APIError
	if err := json.Unmarshal([]byte(answer), &refusal); err != nil {
		t.Fatalf("%s: the answer does not decode: %v: %s", what, err, answer)
	}
	_, named, found := strings.Cut(refusal.Error, "an envelope of ")
	if !found {
		t.Fatalf("%s: the answer names no envelope size: %s", what, answer)
	}
	if _, err := fmt.Sscanf(named, "%d bytes against the server's max payload of %d bytes", &size, &maxPayload); err != nil {
		t.Fatalf("%s: the answer names no envelope size against the max payload (%v): %s", what, err, answer)
	}
	return size, maxPayload
}

func (r *trafficRig) keepBoundaries(t *testing.T) {
	// Not parallel: the two refusals compare the actual request producer's counters.
	before := trafficSamples(r.main.Metrics(t))
	status, answer := r.main.Call(t, http.MethodPost, "/v1/messages/publish", fmt.Sprintf(
		`{"topic":"notifications.role.TRAFFIC_INVALID","message":"no keepable role","source":"agent","source_session":"ses_traffic_boundary_sender","idempotency_key":%q}`, id.New()))
	if status != http.StatusNotFound {
		t.Fatalf("unkeepable-role refusal=%d: %s", status, answer)
	}
	requireChange(t, "unkeepable role refused before producer entry", before, trafficSamples(r.main.Metrics(t)), trafficPublished, map[string]float64{})

	const prefix = trafficFaultPrefix + "_edge"
	r.broker.Repositories("TRAF", trafficOwner+"/"+trafficRepo)
	edge := listenertest.Start(t, listenertest.Options{Binary: r.binary, NATSURL: r.server.AdminURL, MachineID: "traffic-edge-boundary", Observe: true, PublicURL: true,
		Env: []string{"ENVOY_INBOX_PREFIX=" + prefix, "ENVOY_EDGE_PROJECTS=TRAF", "ENVOY_PROXY_PORT=0",
			"ENVOY_AGENT_SECRETS_URL=" + r.broker.Server.URL, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + r.accountToken}})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("edge listener:\n%s", edge.Output.String())
		}
		stopTrafficListener(t, edge)
	})
	edge.WaitForOutput(t, liveAPIReady)
	edge.AwaitHealthy(t)
	token := r.name("access-token-traffic-edge-")
	sender := r.name("ses_traffic_edge_sender_")
	r.broker.Says(token, ciphertoken.Introspection{Active: true, Session: sender, Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{"TRAF"}, ClientID: ciphertoken.ExchangeClientID, Thumbprint: r.caller.JKT()})
	body := fmt.Sprintf(`{"topic":%q,"message":"an edge keeps no role message","source":"agent","source_session":%q,"idempotency_key":%q}`,
		contracts.RoleSubject("TRAF", "traffic-unheld"), sender, id.New())
	before = trafficSamples(edge.Metrics(t))
	r.measured(t, "edge keepsNothing boundary", []trafficProgram{listenerProgram(edge, "edge", prefix)}, func() {
		signed := r.caller.Signed(t, http.MethodPost, edge.URL+"/v1/messages/publish", token)
		receiveTrafficAnswer(t, startTrafficRequest(testwait.Context(t), edge, http.MethodPost, "/v1/messages/publish", body, signed.Header), http.StatusNotFound)
	})
	requireChange(t, "edge keep refused before producer entry", before, trafficSamples(edge.Metrics(t)), trafficPublished, map[string]float64{})
}

func (r *trafficRig) fillFixtureStream(t *testing.T, room int64) func() {
	t.Helper()
	info, err := r.stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	original := info.Config
	full := original
	full.MaxBytes = int64(info.State.Bytes) + room
	if _, err := r.js.UpdateStream(testwait.Context(t), full); err != nil {
		t.Fatal(err)
	}
	restored := false
	restore := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := r.js.UpdateStream(ctx, original); err != nil {
			t.Fatalf("restore fixture stream limit: %v", err)
		}
		restored = true
	}
	t.Cleanup(func() {
		if !restored {
			restore()
		}
	})
	legacy, err := r.admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	testnats.FillStream(t, legacy, bus.Stream, bus.SessionResumeSubject("ses_traffic_fill"))
	return restore
}

// A parked real relay cannot race the history fixture by making its own takeover copy.
func (r *trafficRig) registerParked(t *testing.T, listener *listenertest.Listener, session string) {
	t.Helper()
	hold := listener.Control.Arm(t, listenertest.BarrierRelayBeforePull, listenertest.Selector{SessionID: session})
	seq := listener.Control.Seq(t)
	register(t, listener, trafficSession{id: session, plugin: trafficPiNew})
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
	defer cancel()
	if _, ok := listener.Control.AwaitWithin(t, ctx, seq, "the history session parked before its first pull", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventReached && e.Hold == hold.ID
	}); !ok {
		t.Fatalf("history session did not park:\n%s", listener.Output.String())
	}
}

func (r *trafficRig) storeHistoryFrame(t *testing.T, holder, role, key string) (contracts.Envelope, uint64) {
	t.Helper()
	frame := contracts.Envelope{EventID: id.New(), Source: "agent", SourceEventID: id.New(), TraceID: id.New(),
		SourceSession: "ses_traffic_native_sender", Topic: contracts.RoleTopicPrefix + role,
		DedupeKey: contracts.RoleForwardDedupePrefix + bus.PublishDedupePrefix + key,
		IssuedAt:  time.Now().Add(-2 * time.Hour).UnixMilli(), PayloadSummary: "a stored late forward from an earlier sender"}
	if err := frame.Validate(); err != nil {
		t.Fatalf("invalid native history frame: %v", err)
	}
	data, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	subject := contracts.LegacyAgentSubject(holder)
	msg := &natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: []string{bus.ForwardMsgID(frame.DedupeKey, subject)}}}
	ack, err := r.js.PublishMsg(testwait.Context(t), msg)
	if err != nil {
		t.Fatal(err)
	}
	if ack.Duplicate {
		t.Fatal("history fixture reused an existing frame identity")
	}
	return frame, ack.Sequence
}

func (r *trafficRig) internalContexts(t *testing.T) {
	// Not parallel: native internal operations borrow one active real request's observer.
	for _, full := range []bool{false, true} {
		name := "stored_duplicates"
		if full {
			name = "full_refusals"
		}
		t.Run(name, func(t *testing.T) {
			// Not parallel: the primary request stays parked at its native PubAck during this row.
			old, current := r.name("ses_traffic_history_old_"), r.name("ses_traffic_history_current_")
			historyRole, primaryRole := r.name("traffic-history-role-"), r.name("traffic-context-role-")
			subject := contracts.LegacyAgentSubject(current)
			relay := testnats.StartReplyHoldRelay(t, r.server.AdminURL, subject)
			prefix := trafficFaultPrefix + "_internal_" + name
			listener := r.start(t, trafficListener{machine: "traffic-internal-" + name, url: relay.URL(), prefix: prefix})
			t.Cleanup(func() { stopTrafficListener(t, listener) })
			r.registerParked(t, listener, old)
			register(t, listener, trafficSession{id: current, plugin: trafficPiNew})
			claimRecipientRole(t, listener, current, historyRole)
			claimRecipientRole(t, listener, current, primaryRole)
			_, withdrawSequence := r.storeHistoryFrame(t, old, historyRole, id.New())
			_, copySequence := r.storeHistoryFrame(t, old, historyRole, id.New())
			primaryKey := id.New()
			p := trafficPublication{kind: "forward", producer: bus.ProducerListenerPublish, transport: bus.TransportCore,
				target: current, role: primaryRole, subject: subject, path: "/v1/messages/publish"}
			before := trafficSamples(listener.Metrics(t))
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			done := startTrafficRequest(ctx, listener, http.MethodPost, p.path, p.body(primaryKey))
			awaitTrafficReply(t, listener, relay)
			ensurePending := func() {
				t.Helper()
				select {
				case answer := <-done:
					t.Fatalf("primary request ended before the internal-copy barrier: %+v", answer)
				default:
				}
			}
			var restore func()
			if full {
				restore = r.fillFixtureStream(t, 4<<10)
			}
			for _, operation := range []struct {
				action   string
				sequence uint64
			}{{"withdraw", withdrawSequence}, {"takeover", copySequence}} {
				repeats := 2
				if full {
					repeats = 1
				}
				var firstSequence uint64
				for repeat := range repeats {
					ensurePending()
					result := listener.Control.Publication(t, listenertest.PublicationCommand{Action: operation.action, Key: primaryKey,
						Subject: contracts.LegacyAgentSubject(old), Sequence: operation.sequence, Role: historyRole, Holder: old})
					if full {
						if !result.StreamFull || result.Error == "" {
							t.Fatalf("internal %s did not return its native full-stream refusal: %+v", operation.action, result)
						}
					} else if result.Error != "" {
						t.Fatalf("internal %s failed: %+v", operation.action, result)
					} else if operation.action == "withdraw" {
						if !result.Withdrawn {
							t.Fatal("native withdrawal mark did not stand")
						}
					} else {
						if result.Sequence == 0 || result.Duplicate != (repeat > 0) {
							t.Fatalf("native takeover copy result: %+v at repeat %d", result, repeat)
						}
						if repeat == 0 {
							firstSequence = result.Sequence
						} else if result.Sequence != firstSequence {
							t.Fatal("native takeover Duplicate named another copy")
						}
					}
				}
			}
			ensurePending()
			requireChange(t, "internal withdrawal/takeover observations are excluded", before, trafficSamples(listener.Metrics(t)), trafficPublished, map[string]float64{})
			if restore != nil {
				restore()
			}
			if err := relay.Release(); err != nil {
				t.Fatal(err)
			}
			receiveTrafficAnswer(t, done, http.StatusOK)
			want := published(bus.ProducerListenerPublish, bus.TransportCore, 1, 1, 0)
			requireChange(t, "the real request still counts its own native forward", before, awaitChange(t, "primary forward accounting", before, want, func() map[string]float64 { return trafficSamples(listener.Metrics(t)) }), trafficPublished, want)
		})
	}
}

func (r *trafficRig) pastWithdrawn(t *testing.T) {
	// Not parallel: each handling meets the same native withdrawn frame and retained EventID.
	p := r.publicationCase("forward")
	other := r.name("ses_traffic_past_other_")
	relay := testnats.StartReplyHoldRelay(t, r.server.AdminURL, p.subject)
	listener := r.start(t, trafficListener{machine: "traffic-past", url: relay.URL(), prefix: trafficFaultPrefix + "_past_seed"})
	t.Cleanup(func() { stopTrafficListener(t, listener) })
	r.registerParked(t, listener, p.target)
	register(t, listener, trafficSession{id: other, plugin: trafficPiNew})
	claimRecipientRole(t, listener, other, p.role)
	key := id.New()
	earlier, firstSequence := r.storeHistoryFrame(t, p.target, p.role, key)
	before := trafficSamples(listener.Metrics(t))
	mark := listener.Control.Publication(t, listenertest.PublicationCommand{Action: "withdraw", Subject: p.subject, Sequence: firstSequence, Role: p.role, Holder: p.target})
	if mark.Error != "" || !mark.Withdrawn {
		t.Fatalf("native history withdrawal did not stand: %+v", mark)
	}
	requireChange(t, "internal native withdrawal mark", before, trafficSamples(listener.Metrics(t)), trafficPublished, map[string]float64{})
	claimRecipientRole(t, listener, p.target, p.role)

	// The real publish route encounters the old mark and stores the first forward
	// past it. This seed's one native record is excluded from the measured repeat.
	before = trafficSamples(listener.Metrics(t))
	done := startTrafficRequest(testwait.Context(t), listener, http.MethodPost, p.path, p.body(key))
	awaitTrafficReply(t, listener, relay)
	if err := relay.Release(); err != nil {
		t.Fatal(err)
	}
	awaitTrafficReply(t, listener, relay)
	if err := relay.Release(); err != nil {
		t.Fatal(err)
	}
	seed := receiveTrafficAnswer(t, done, http.StatusOK)
	var seedEnvelope contracts.Envelope
	if err := json.Unmarshal([]byte(seed.body), &seedEnvelope); err != nil {
		t.Fatal(err)
	}
	if seedEnvelope.EventID != earlier.EventID {
		t.Fatalf("past-withdrawn seed changed inherited EventID %s to %s", earlier.EventID, seedEnvelope.EventID)
	}
	wantSeed := published(bus.ProducerListenerPublish, bus.TransportCore, 1, 1, 1)
	requireChange(t, "first native forward past the withdrawal", before, trafficSamples(listener.Metrics(t)), trafficPublished, wantSeed)
	stopTrafficListener(t, listener)

	// A new process has no confirmed-request cache from the seed. Park its
	// relays from startup so history cannot be copied by a background receiver.
	prefix := trafficFaultPrefix + "_past_repeat"
	listener = r.start(t, trafficListener{machine: "traffic-past", url: relay.URL(), prefix: prefix, holds: []string{listenertest.BarrierListenerBeforeBind}})
	listener.Control.Arm(t, listenertest.BarrierRelayBeforePull, listenertest.Selector{SessionID: p.target})
	released := false
	for _, hold := range listener.Control.Holds(t) {
		if hold.Barrier == listenertest.BarrierListenerBeforeBind {
			listener.Control.Release(t, hold.ID)
			released = true
		}
	}
	if !released {
		t.Fatal("restarted history listener had no startup bind hold")
	}
	listener.WaitForOutput(t, liveAPIReady)
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
	defer cancel()
	if _, ok := listener.Control.AwaitWithin(t, ctx, 0, "the inherited frame's relay parked after restart", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventReached && e.Barrier == listenertest.BarrierRelayBeforePull && e.SessionID == p.target
	}); !ok {
		t.Fatalf("restarted history relay did not park:\n%s", listener.Output.String())
	}
	before = trafficSamples(listener.Metrics(t))
	var beforeInherited map[string]float64
	var answer trafficAnswer
	r.measured(t, "inherited-ID native Duplicate", []trafficProgram{listenerProgram(listener, "past-withdrawn", prefix)}, func() {
		done := startTrafficRequest(testwait.Context(t), listener, http.MethodPost, p.path, p.body(key))
		awaitTrafficReply(t, listener, relay)
		if err := relay.Release(); err != nil {
			t.Fatal(err)
		}
		awaitTrafficReply(t, listener, relay)
		beforeInherited = trafficSamples(listener.Metrics(t))
		relay.Drop()
		listener.Control.Publication(t, listenertest.PublicationCommand{Action: "reconnect"})
		awaitTrafficReply(t, listener, relay)
		if err := relay.Release(); err != nil {
			t.Fatal(err)
		}
		answer = receiveTrafficAnswer(t, done, http.StatusOK)
	})
	var response struct {
		contracts.Envelope
		Duplicate bool `json:"duplicate"`
	}
	if err := json.Unmarshal([]byte(answer.body), &response); err != nil {
		t.Fatal(err)
	}
	if !response.Duplicate || response.EventID != earlier.EventID {
		t.Fatalf("inherited-ID native delivery changed: %s", answer.body)
	}
	after := trafficSamples(listener.Metrics(t))
	requireChange(t, "whole inherited-ID handling", before, after, trafficPublished, published(bus.ProducerListenerPublish, bus.TransportCore, 1, 0, 2))
	requireChange(t, "inherited forward after its lost Duplicate reply", beforeInherited, after, trafficPublished, published(bus.ProducerListenerPublish, bus.TransportCore, 1, 0, 1))
	stopTrafficListener(t, listener)
	messageID := p.messageID(key) + ":past-withdrawn:" + strconv.FormatUint(firstSequence, 10)
	requireTrafficWarning(t, listener, bus.ProducerListenerPublish, p.subject, messageID, "no_readback", 1)
}

func (r *trafficRig) mixedKeep(t *testing.T) {
	// Not parallel: the first native forward remains unanswered while its holder releases the role.
	p := r.publicationCase("forward")
	relay := testnats.StartReplyHoldRelay(t, r.server.AdminURL, p.subject)
	prefix := trafficFaultPrefix + "_mixed_keep"
	listener := r.start(t, trafficListener{machine: "traffic-mixed-keep", url: relay.URL(), prefix: prefix})
	t.Cleanup(func() { stopTrafficListener(t, listener) })
	r.preparePublication(t, listener, p)
	before := trafficSamples(listener.Metrics(t))
	key := id.New()
	r.measured(t, "core forward followed by a request-owned keep", []trafficProgram{listenerProgram(listener, "mixed keep", prefix)}, func() {
		done := startTrafficRequest(testwait.Context(t), listener, http.MethodPost, p.path, p.body(key))
		awaitTrafficReply(t, listener, relay)
		relay.Drop()
		if status, body := listener.Call(t, http.MethodDelete, "/v1/interests/"+p.target, ""); status != http.StatusNoContent {
			t.Fatalf("release holder=%d: %s", status, body)
		}
		testwait.Eventually(t, "the actual role claim released before the next send pass", func() bool {
			status, _ := listener.Call(t, http.MethodGet, "/v1/roles/"+p.role, "")
			return status == http.StatusNotFound
		})
		receiveTrafficAnswer(t, done, http.StatusAccepted)
	})
	want := published(bus.ProducerListenerPublish, "other", 1, 1, 0)
	requireChange(t, "one core-plus-keep publication", before, trafficSamples(listener.Metrics(t)), trafficPublished, want)
	stopTrafficListener(t, listener)
	requireTrafficWarning(t, listener, bus.ProducerListenerPublish, p.subject, p.messageID(key), "no_readback", 1)
}

func (r *trafficRig) keepAfterCancel(t *testing.T) {
	// Not parallel: the original caller's end is fenced before releasing the independent keep's PubAck.
	p := r.publicationCase("keep")
	relay := testnats.StartReplyHoldRelay(t, r.server.AdminURL, p.subject)
	prefix := trafficFaultPrefix + "_keep_after_cancel"
	listener := r.start(t, trafficListener{machine: "traffic-keep-after-cancel", url: relay.URL(), prefix: prefix})
	t.Cleanup(func() { stopTrafficListener(t, listener) })
	key := id.New()
	before := trafficSamples(listener.Metrics(t))
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	seq := listener.Control.Seq(t)
	done := startTrafficRequest(ctx, listener, http.MethodPost, p.path, p.body(key))
	awaitTrafficReply(t, listener, relay)
	cancel()
	select {
	case answer := <-done:
		if answer.err == nil {
			t.Fatalf("cancelled keep caller returned %d", answer.status)
		}
	case <-time.After(time.Minute):
		t.Fatal("cancelled keep caller did not end")
	}
	step, stop := context.WithTimeout(testwait.Context(t), time.Minute)
	defer stop()
	if _, ok := listener.Control.AwaitWithin(t, step, seq, "the real keep caller context ended", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventPublicationContextEnded && e.Reason == key
	}); !ok {
		t.Fatal("keep caller context did not end before acknowledgement release")
	}
	if err := relay.Release(); err != nil {
		t.Fatal(err)
	}
	want := published(bus.ProducerListenerPublish, bus.TransportJetStream, 1, 1, 0)
	requireChange(t, "request-owned keep outlives caller cancellation", before, awaitChange(t, "independent keep native acknowledgement", before, want, func() map[string]float64 { return trafficSamples(listener.Metrics(t)) }), trafficPublished, want)
	stopTrafficListener(t, listener)
	requireTrafficWarning(t, listener, bus.ProducerListenerPublish, p.subject, p.messageID(key), "", 0)
}

func (r *trafficRig) internalDrainHandover(t *testing.T) {
	// Not parallel: an unread role copy and direct message move between two sessions of one principal.
	prefix := trafficFaultPrefix + "_internal_drain"
	listener := r.start(t, trafficListener{machine: "traffic-internal-drain", url: r.server.AdminURL, prefix: prefix, broker: true})
	t.Cleanup(func() { stopTrafficListener(t, listener) })
	old, next, role := r.name("ses_traffic_drain_old_"), r.name("ses_traffic_drain_next_"), r.name("traffic-drain-role-")
	tokenFor := func(session string) string {
		token := r.name("access-token-traffic-drain-")
		r.broker.Says(token, ciphertoken.Introspection{Active: true, Session: session, Person: "ada@example.com",
			ProjectScope: ciphertoken.ProjectScopePerson, ClientID: ciphertoken.ExchangeClientID, Thumbprint: r.caller.JKT()})
		return token
	}
	oldToken, nextToken := tokenFor(old), tokenFor(next)
	post := func(token, path, body string) trafficAnswer {
		t.Helper()
		signed := r.caller.Signed(t, http.MethodPost, listener.URL+path, token)
		return receiveTrafficAnswer(t, startTrafficRequest(testwait.Context(t), listener, http.MethodPost, path, body, signed.Header), http.StatusOK)
	}
	hold := listener.Control.Arm(t, listenertest.BarrierRelayBeforePull, listenertest.Selector{SessionID: old})
	seq := listener.Control.Seq(t)
	post(oldToken, "/v1/interests/subscribe", trafficRegistrationBody(t, trafficSession{id: old, plugin: trafficPiNew}))
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
	defer cancel()
	if _, ok := listener.Control.AwaitWithin(t, ctx, seq, "the old principal's unread consumer parked", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventReached && e.Hold == hold.ID
	}); !ok {
		t.Fatal("unread consumer did not park")
	}
	post(nextToken, "/v1/interests/subscribe", trafficRegistrationBody(t, trafficSession{id: next, plugin: trafficPiNew}))
	key := id.New()
	p := trafficPublication{kind: "keep", producer: bus.ProducerListenerPublish, transport: bus.TransportJetStream, role: role,
		subject: bus.KeptRoleSubject(role), path: "/v1/messages/publish"}
	kept := callOK(t, listener, p.path, p.body(key), http.StatusAccepted)
	var keptEnvelope contracts.Envelope
	if err := json.Unmarshal([]byte(kept), &keptEnvelope); err != nil {
		t.Fatal(err)
	}
	before := trafficSamples(listener.Metrics(t))
	post(oldToken, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, old, role))
	testwait.Eventually(t, "the native internal drain copy stored for its holder", func() bool {
		stored, err := r.stream.GetLastMsgForSubject(testwait.Context(t), contracts.LegacyAgentSubject(old))
		if err != nil {
			return false
		}
		var frame contracts.Envelope
		if err := json.Unmarshal(stored.Data, &frame); err != nil {
			t.Fatal(err)
		}
		return frame.EventID == keptEnvelope.EventID
	})
	requireChange(t, "internal kept-lane drain adds no request publication", before, trafficSamples(listener.Metrics(t)), trafficPublished, map[string]float64{})

	sent := callOK(t, listener, "/v1/messages/send", fmt.Sprintf(`{"target_session":%q,"message":"an unread direct handover","source":"agent","source_session":"ses_traffic_native_sender","idempotency_key":%q}`, old, id.New()), http.StatusOK)
	var direct contracts.Envelope
	if err := json.Unmarshal([]byte(sent), &direct); err != nil {
		t.Fatal(err)
	}
	before = trafficSamples(listener.Metrics(t))
	wire, err := r.admin.SubscribeSync(contracts.LegacyAgentSubject(next))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wire.Unsubscribe() })
	if err := r.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	sessions, err := r.js.KeyValue(testwait.Context(t), bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.Delete(testwait.Context(t), old); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the old registration gone while its known principal remains", func() bool {
		status, _ := listener.Call(t, http.MethodGet, "/v1/roles/"+role, "")
		return status == http.StatusNotFound
	})
	post(nextToken, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"previous_session_id":%q}`, next, role, old))
	wanted := map[string]bool{keptEnvelope.EventID: true, direct.EventID: true}
	seen := make(map[string]bool)
	testwait.Eventually(t, "both native internal role and direct handover copies stored for the successor", func() bool {
		for {
			pending, _, err := wire.Pending()
			if err != nil {
				t.Fatal(err)
			}
			if pending == 0 {
				break
			}
			msg, err := wire.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			var frame contracts.Envelope
			if err := json.Unmarshal(msg.Data, &frame); err != nil {
				t.Fatal(err)
			}
			if !wanted[frame.EventID] {
				t.Fatalf("handover invented another event: %s", msg.Data)
			}
			seen[frame.EventID] = true
		}
		return len(seen) == len(wanted)
	})
	requireChange(t, "internal takeover and direct handover add no request publication", before, trafficSamples(listener.Metrics(t)), trafficPublished, map[string]float64{})
	t.Logf("native internal drain, takeover and handover preserved EventIDs %v without request-counter changes", slices.Sorted(maps.Keys(seen)))
}
