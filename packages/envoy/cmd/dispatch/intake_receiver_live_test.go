package main

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	intakereceiver "github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/verify"
	"github.com/sjawhar/envoy/internal/webhookseries"
)

// intakeReceiverClient is the client the receiver's steps send to it with, on a transport of its
// own, so another test's server closing the default transport's idle connections fails no request
// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
var intakeReceiverClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// intakeReceiver is one envoy-intake-receiver of this head: its public routes' and its metrics
// listener's base URLs.
type intakeReceiver struct {
	process          *cmdtest.Process
	public, observed string
}

// intakeReceiverBuild is the receiver every step here runs: this head's, with the maximum gauges'
// window of l-v-traffic's listener build (trafficWindow), so the traffic step waits past that
// window rather than two minutes. Under Bazel it is the declared binary of the same flags
// (cmd/dispatch's BUILD, _TEST_BINARIES).
var intakeReceiverBuild = cmdtest.Command{Name: "envoy-intake-receiver", Dir: filepath.Join("..", "intake-receiver"),
	Flags: []string{"-ldflags", "-X github.com/sjawhar/envoy/internal/metrics.maxWindowBuild=" + trafficWindow.String()}}

// startIntakeReceiver starts envoy-intake-receiver on the NATS at natsURL, whose intake stores the
// caller has made, with the webhook secrets githubSecret and slackSecret and its settings alone,
// since it refuses every other program's, and returns once /readyz answers 200: once its store
// checks have passed and its routes serve.
func startIntakeReceiver(t *testing.T, natsURL, githubSecret, slackSecret string) *intakeReceiver {
	t.Helper()
	binary := cmdtest.BuildCommand(t, intakeReceiverBuild)
	started := &intakeReceiver{}
	err := testport.RetryAddressInUse(func() error {
		host, ports, err := testport.LoopbackPorts(2)
		if err != nil {
			return err
		}
		public, observed := net.JoinHostPort(host, strconv.Itoa(ports[0])), net.JoinHostPort(host, strconv.Itoa(ports[1]))
		cmd := exec.Command(binary)
		cmd.Env = []string{"ENVOY_GITHUB_WEBHOOK_SECRET=" + githubSecret, "ENVOY_SLACK_SIGNING_SECRET=" + slackSecret,
			"NATS_URLS=" + natsURL, "ENVOY_INTAKE_LISTEN=" + public, "ENVOY_INTAKE_METRICS_LISTEN=" + observed}
		process := cmdtest.Start(t, "envoy-intake-receiver", cmd)
		output := testwait.Until(t, "the receiver to bind its listeners or exit", func() (string, bool) {
			select {
			case <-process.Exited:
				return process.Output.String(), true
			default:
				output := process.Output.String()
				return output, strings.Contains(output, intakereceiver.StartedLine)
			}
		})
		if !strings.Contains(output, intakereceiver.StartedLine) {
			if testport.AddressInUse(errors.New(output)) {
				return errors.New(output)
			}
			t.Fatalf("the receiver exited before it listened:\n%s", output)
		}
		started.process, started.public, started.observed = process, "http://"+public, "http://"+observed
		return nil
	})
	if err != nil {
		t.Fatalf("start the receiver: %v", err)
	}
	testwait.Until(t, "the receiver's /readyz to answer 200", func() (int, bool) {
		select {
		case <-started.process.Exited:
			t.Fatalf("the receiver exited before it was ready:\n%s", started.process.Output.String())
		default:
		}
		status, _ := started.get(t, "/readyz")
		return status, status == http.StatusOK
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("envoy-intake-receiver:\n%s", started.process.Output.String())
		}
	})
	return started
}

// get is the status and the body of the receiver's metrics listener's path, and 0 where it did not
// answer.
func (r *intakeReceiver) get(t *testing.T, path string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, r.observed+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := intakeReceiverClient.Do(request)
	if err != nil {
		return 0, ""
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, ""
	}
	return response.StatusCode, string(body)
}

// metrics is the receiver's /metrics, which must answer 200.
func (r *intakeReceiver) metrics(t *testing.T) string {
	t.Helper()
	status, body := r.get(t, "/metrics")
	if status != http.StatusOK {
		t.Fatalf("the receiver's /metrics answered %d:\n%s", status, body)
	}
	return body
}

// stop ends the receiver as a deploy does, with SIGTERM, and waits for it to exit.
func (r *intakeReceiver) stop(t *testing.T) {
	t.Helper()
	r.process.Terminate(t)
	r.process.WaitExit(t, "SIGTERM")
}

// post posts body to base's path with headers, and answers the status.
func post(t *testing.T, url string, body []byte, headers map[string]string) int {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := intakeReceiverClient.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

// postGitHub posts body to base's /webhook/github as GitHub delivers event from hook, signed with
// secret, and answers the status.
func postGitHub(t *testing.T, base, secret, event, id, hook string, body []byte) int {
	t.Helper()
	return post(t, base+"/webhook/github", body, map[string]string{
		"X-GitHub-Delivery": id, "X-GitHub-Event": event, "X-GitHub-Hook-ID": hook,
		"X-Hub-Signature-256": verify.GithubSignature(secret, body),
	})
}

// postSlack posts body to base's /webhook/slack, signed with secret now, and answers the status.
func postSlack(t *testing.T, base, secret string, body []byte) int {
	t.Helper()
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	return post(t, base+"/webhook/slack", body, map[string]string{
		"X-Slack-Request-Timestamp": timestamp, "X-Slack-Signature": verify.SlackSignature(secret, timestamp, body),
	})
}

// recordedFamilies is what recorder holds under prefix, by family, read after a flush, which on the
// one server records every request the server received before the flush began.
func recordedFamilies(t *testing.T, recorder *jsapitap.Recorder, prefix string) map[string]uint64 {
	t.Helper()
	if err := recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatalf("flush the API recorder: %v", err)
	}
	families := make(map[string]uint64)
	for _, subject := range recorder.Subjects()[prefix] {
		families[bus.JetStreamAPIFamily(subject)]++
	}
	return families
}

// liveAPIIntakeReceiver is l-v-jsapi's step of the webhook intake receiver: the real receiver,
// started on the NATS at natsURL with the intake stores made there, whose recorder already takes
// the receiver's inbox prefix (bus.IntakeReceiverInbox), takes one GitHub delivery above
// delivery.InlineLimit and the same delivery again. The first puts its body in the body store,
// which reads the attempt object's meta record first; the second puts its own attempt's object,
// finds itself a duplicate and deletes that object with its meta record read and two purges. Once
// the receiver has answered both, its closing cut counts, for each family, as many attempts as the
// recorder holds requests under its prefix, from its startup's store checks on, and leaves no
// attempt unresolved. Its bank serves from before stores.Check, so no read at its start is a zero
// cut.
func liveAPIIntakeReceiver(t *testing.T, natsURL string, recorder *jsapitap.Recorder) {
	intaketest.MakeStores(t, testnats.Connect(t, natsURL))
	receiver := startIntakeReceiver(t, natsURL, intaketest.GitHubSecret, intaketest.SlackSecret)
	body := []byte(`{"action":"opened","pad":"` + strings.Repeat("x", delivery.InlineLimit) + `"}`)
	for _, attempt := range []string{"the delivery", "its repeat"} {
		if status := postGitHub(t, receiver.public, intaketest.GitHubSecret, "issues", "jsapi-receiver-large", intaketest.FirstAppHookID, body); status != http.StatusOK {
			t.Fatalf("the receiver answered %s %d; want 200:\n%s", attempt, status, receiver.process.Output.String())
		}
	}
	recorded := recordedFamilies(t, recorder, bus.IntakeReceiverInbox)
	cut := readRecordedAPICut(t, receiver.metrics(t), recorded)
	if after := recordedFamilies(t, recorder, bus.IntakeReceiverInbox); !maps.Equal(after, recorded) {
		t.Fatalf("the receiver sent requests while its cut was read: %v before it, %v after it", recorded, after)
	}
	for _, family := range []struct {
		name string
		want uint64
	}{
		{"CONSUMER.INFO", 2}, // the start's check of the two route durables
		{"STREAM.PURGE", 2},  // the repeat's object, its chunks and then its meta record
	} {
		if got := recorded[family.name]; got != family.want {
			t.Fatalf("the recorder holds %d %s requests under the receiver's prefix; want %d: %v", got, family.name, family.want, recorded)
		}
	}
	families := slices.Sorted(maps.Keys(recorded))
	for family, total := range cut.Families {
		if total.A != 0 && !slices.Contains(families, family) {
			families = append(families, family)
		}
	}
	for _, family := range families {
		total := cut.Families[family]
		if total.A != recorded[family] {
			t.Fatalf("the receiver's closing cut counts %d %s attempts; the recorder holds %d under its prefix: cut %+v, recorder %v", total.A, family, recorded[family], cut.Families, recorded)
		}
		if total.B != 0 || total.F != 0 {
			t.Fatalf("the receiver's closing cut leaves %s with the balance %d and %d refusals; want both 0: %+v", family, total.B, total.F, total)
		}
	}
	var answers []string
	for _, key := range slices.Sorted(maps.Keys(cut.Events)) {
		answers = append(answers, key+" "+strconv.FormatUint(cut.Events[key], 10))
	}
	t.Logf("the receiver under %s: the recorder %v; the closing cut:\n%s", bus.IntakeReceiverInbox, recorded, strings.Join(answers, "\n"))
}

// trafficReceiverMessages is the message limit of the delivery stream the receiver's traffic step
// makes: the Slack mention and the seven GitHub deliveries the step stores, so the eighth GitHub
// delivery finds the stream full.
const trafficReceiverMessages = 8

// trafficReceiverSeries are the webhook deliveries series the receiver's traffic step holds
// exactly, for the receiver and for the listener beside it.
var trafficReceiverSeries = []string{webhookseries.DeliveriesMetric, webhookseries.BodyBytesMetric + "_count", webhookseries.BodyBytesMetric + "_sum"}

// trafficIntakeSeries are the series the step holds the receiver's changes to: its webhook
// deliveries series, the logical publication counters, which a receiver's store, no handling of
// a delivery, never changes, and the CI record's check observations, which it never makes.
var trafficIntakeSeries = slices.Concat(trafficReceiverSeries, trafficPublished, []string{"envoy_ci_observations_total"})

// intakeReceiverDeliveries is l-v-traffic's step of the webhook intake receiver, which serves the
// webhook deliveries series with the listener's labels and its own results: the real receiver, on
// the rig's NATS server, whose delivery stream takes trafficReceiverMessages messages, with the
// traffic listeners' webhook secrets. Each Slack request it is sent goes to the main listener too,
// and the two count it under the same route, event, action and hook. Then each signed GitHub
// delivery counts once by its route, event, action and hook, an event outside the event form as
// other, with the result its answer gave, and its body's size; a badly signed one counts nowhere,
// and no delivery counts a logical publication. Last, the body-size maximum gauges follow the
// window rule.
func (r *trafficRig) intakeReceiverDeliveries(t *testing.T) {
	intaketest.MakeStores(t, r.admin, intaketest.DeliveriesMessages(trafficReceiverMessages))
	receiver := startIntakeReceiver(t, r.server.AdminURL, trafficGitHubSecret, trafficSlackSecret)
	readReceiver := func() map[string]float64 { return trafficSamples(receiver.metrics(t)) }
	t.Run("slack_beside_the_listener", func(t *testing.T) {
		for _, row := range []struct {
			name                         string
			body                         []byte
			status                       int
			kind, listener, intakeResult string
		}{
			{"url_verification", []byte(`{"token":"t","challenge":"traffic-challenge","type":"url_verification"}`), http.StatusOK, "message", "ignored", "ignored"},
			{"no_JSON_object", []byte(`{"type":"event_callback","event_id":`), http.StatusBadRequest, "message", "refused", "refused"},
			{"app_mention", slackMentionBody(r.name("EvTrafficReceiver")), http.StatusOK, "mention", "published", "stored"},
		} {
			t.Run(row.name, func(t *testing.T) {
				listenerBefore, receiverBefore := trafficSamples(r.main.Metrics(t)), readReceiver()
				if status := slackDeliver(t, r.main, row.body); status != row.status {
					t.Fatalf("the listener answered %d; want %d", status, row.status)
				}
				if status := postSlack(t, receiver.public, trafficSlackSecret, row.body); status != row.status {
					t.Fatalf("the receiver answered %d; want %d", status, row.status)
				}
				size := float64(len(row.body))
				sized := func(result string) map[string]float64 {
					return map[string]float64{
						webhookCell("slack", row.kind, "none", "none", result): 1,
						`envoy_webhook_body_bytes_count{route="slack"}`:        1,
						`envoy_webhook_body_bytes_sum{route="slack"}`:          size,
					}
				}
				listenerAfter := awaitChange(t, "the listener's count", listenerBefore, sized(row.listener), func() map[string]float64 { return trafficSamples(r.main.Metrics(t)) })
				receiverAfter := awaitChange(t, "the receiver's count", receiverBefore, sized(row.intakeResult), readReceiver)
				listenerCells := deliveryCells(changeOf(listenerBefore, listenerAfter, trafficReceiverSeries))
				receiverCells := deliveryCells(changeOf(receiverBefore, receiverAfter, trafficReceiverSeries))
				if row.listener != row.intakeResult {
					listenerCells, receiverCells = withoutResult(listenerCells), withoutResult(receiverCells)
				}
				if !slices.Equal(listenerCells, receiverCells) {
					t.Fatalf("the receiver counts the Slack request as %v, where the listener counts it as %v", receiverCells, listenerCells)
				}
				requireChange(t, "the listener's Slack request", listenerBefore, listenerAfter, trafficReceiverSeries, sized(row.listener))
				requireChange(t, "the receiver's Slack request", receiverBefore, receiverAfter, trafficIntakeSeries, sized(row.intakeResult))
			})
		}
	})
	t.Run("github", func(t *testing.T) {
		before := readReceiver()
		if status := postGitHub(t, receiver.public, "another secret", "issues", "rcv-unsigned", trafficHookA, []byte(`{"action":"opened"}`)); status != http.StatusUnauthorized {
			t.Fatalf("the badly signed delivery answered %d; want 401", status)
		}
		want := make(map[string]float64)
		// The receiver reads a top-level action alone, and nothing past a break in the body: a body
		// above the inline limit whose only action is nested counts none, and so does one that
		// breaks before a top-level action of a listed value.
		nestedOnly := `{"number":7,"pull_request":{"action":"opened","body":"` + strings.Repeat("x", delivery.InlineLimit) + `"}}`
		for _, d := range []struct {
			event, id, hook, body string
			status                int
			label, action, result string
		}{
			{"issues", "rcv-1", trafficHookA, `{"action":"opened","issue":{"number":1,"title":"the receiver's first delivery"}}`, http.StatusOK, "issues", "opened", "stored"},
			{"issues", "rcv-1", trafficHookA, `{"action":"opened","issue":{"number":1,"title":"the receiver's first delivery"}}`, http.StatusOK, "issues", "opened", "duplicate"},
			{"pull_request", "rcv-2", trafficHookB, `{"action":"synchronize","number":2}`, http.StatusOK, "pull_request", "synchronize", "stored"},
			{"push", "rcv-3", trafficHookA, `{"ref":"refs/heads/main","before":"1111","after":"2222"}`, http.StatusOK, "push", "none", "stored"},
			{"Issues", "rcv-4", trafficHookA, `{"action":"opened"}`, http.StatusOK, "other", "other", "stored"},
			{"issues", "rcv-5", trafficHookB, `{"action":"frobbed"}`, http.StatusOK, "issues", "other", "stored"},
			{"issues", "rcv-7", trafficHookA, nestedOnly, http.StatusOK, "issues", "none", "stored"},
			{"issues", "rcv-8", trafficHookB, `{"number":8,,"action":"opened"}`, http.StatusOK, "issues", "none", "stored"},
			{"issues", "rcv-6", trafficHookA, `{"action":"closed","issue":{"number":6}}`, http.StatusServiceUnavailable, "issues", "closed", "refused"},
		} {
			if status := postGitHub(t, receiver.public, trafficGitHubSecret, d.event, d.id, d.hook, []byte(d.body)); status != d.status {
				t.Fatalf("the receiver answered %s %s %d; want %d", d.event, d.id, status, d.status)
			}
			want[webhookCell("github", d.label, d.hook, d.action, d.result)]++
			want[`envoy_webhook_body_bytes_count{route="github"}`]++
			want[`envoy_webhook_body_bytes_sum{route="github"}`] += float64(len(d.body))
		}
		after := awaitChange(t, "the receiver's GitHub deliveries", before, want, readReceiver)
		requireChange(t, "the receiver's GitHub deliveries", before, after, trafficIntakeSeries, want)
	})
	t.Run("window", func(t *testing.T) {
		// Not parallel: the larger, smaller and empty readings share the receiver's real-time window.
		requireMaxima := func(what string, want map[string]float64) {
			t.Helper()
			samples := readReceiver()
			for _, gauge := range slices.Sorted(maps.Keys(want)) {
				if got, served := samples[gauge]; !served || got != want[gauge] {
					t.Fatalf("%s: %s is %v (served %t), want %v", what, gauge, got, served, want[gauge])
				}
			}
			t.Logf("%s: expected and observed %v", what, want)
		}
		// The stream is full, so each GitHub delivery is refused and counts; a url_verification
		// stores nothing and counts. A count is made after its answer, so the reading waits for the
		// two counts and then holds the maxima at once.
		observe := func(what string, size int) map[string]float64 {
			t.Helper()
			before := readReceiver()
			github := []byte(`{"ref":"refs/heads/main","pusher":"` + strings.Repeat("p", size) + `"}`)
			if status := postGitHub(t, receiver.public, trafficGitHubSecret, "push", r.name("rcv-window-"), trafficHookA, github); status != http.StatusServiceUnavailable {
				t.Fatalf("%s: the receiver answered the push %d; want 503", what, status)
			}
			slack := []byte(`{"type":"url_verification","challenge":"` + strings.Repeat("c", size) + `"}`)
			if status := postSlack(t, receiver.public, trafficSlackSecret, slack); status != http.StatusOK {
				t.Fatalf("%s: the receiver answered the url_verification %d; want 200", what, status)
			}
			awaitChange(t, what, before, map[string]float64{
				`envoy_webhook_body_bytes_count{route="github"}`: 1,
				`envoy_webhook_body_bytes_count{route="slack"}`:  1,
			}, readReceiver)
			want := map[string]float64{
				`envoy_webhook_body_bytes_max{route="github"}`: float64(len(github)),
				`envoy_webhook_body_bytes_max{route="slack"}`:  float64(len(slack)),
			}
			requireMaxima(what, want)
			return want
		}
		expire := func() {
			t.Helper()
			testwait.Span(t, trafficPastWindow, "the receiver's real 10-second maximum window must pass without an observation; only the gauge reveals its expiry")
		}
		// The earlier steps' bodies, the object-sized one among them, leave the window first.
		expire()
		observe("larger receiver bodies inside the window", 8192)
		expire()
		smaller := observe("smaller receiver bodies just after the window", 4096)
		expire()
		for gauge := range smaller {
			smaller[gauge] = 0
		}
		requireMaxima("past a window with no receiver observation", smaller)
	})
}

// deliveryCells is each series of envoy_webhook_deliveries_total that change names, in order.
func deliveryCells(change map[string]float64) []string {
	var cells []string
	for series := range change {
		if seriesName(series) == webhookseries.DeliveriesMetric {
			cells = append(cells, series)
		}
	}
	slices.Sort(cells)
	return cells
}

// withoutResult is cells with their result label cut, so two programs' counts of one request
// compare by route, event, action and hook alone.
func withoutResult(cells []string) []string {
	cut := make([]string, len(cells))
	for i, cell := range cells {
		cut[i], _, _ = strings.Cut(cell, ",result=")
	}
	return cut
}
