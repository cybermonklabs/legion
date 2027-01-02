package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

// A listener started before its NATS answers waits for it, however long that takes: the process
// stays up past the ten connect tries, /healthz answers 503 "starting" and /v1 503 "service
// starting" meanwhile, and once NATS answers the listener is ready within 10 s.
func TestAListenerStartedBeforeItsNATSWaitsForItThenServes(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	listenertest.Provision(t, uri, nil)
	server.Stop(t)
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, "box-late")
	listener.WaitForOutput(t, "NATS connect failed; retrying")
	var status int
	var body string
	if testwait.Holds(3*time.Second, 250*time.Millisecond, func() bool {
		status, body = callListener(t, listener.port, http.MethodGet, "/healthz", "")
		return status != http.StatusServiceUnavailable || !strings.Contains(body, `"status":"starting"`)
	}) {
		t.Fatalf("/healthz while NATS is away = %d %s, want 503 starting", status, body)
	}
	if status, body := callListener(t, listener.port, http.MethodGet, "/v1/registry/ses_x", ""); status != http.StatusServiceUnavailable ||
		!strings.Contains(body, "service starting") || !strings.Contains(body, `"code":"`+listenerwire.CodeServiceStarting+`"`) {
		t.Fatalf("/v1 while NATS is away = %d %s, want 503 service starting with code %s", status, body, listenerwire.CodeServiceStarting)
	}
	select {
	case <-listener.Exited:
		t.Fatalf("the listener exited while NATS was away:\n%s", listener.Output.String())
	default:
	}

	server.Start(t)
	if !testwait.Holds(10*time.Second, 200*time.Millisecond, func() bool {
		status, body = callListener(t, listener.port, http.MethodGet, "/healthz", "")
		var health map[string]any
		_ = json.Unmarshal([]byte(body), &health)
		return status == http.StatusOK && health["status"] == "healthy"
	}) {
		t.Fatalf("/healthz 10 s after NATS answered = %d %s, want 200 healthy:\n%s", status, body, listener.Output.String())
	}
}

// A SIGTERM while the start waits for NATS ends the process at once.
func TestASIGTERMEndsAListenerWaitingForItsNATS(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	server.Stop(t)
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, "box-signalled")
	listener.WaitForOutput(t, "envoy-listener listening")
	if status, body := callListener(t, listener.port, http.MethodGet, "/healthz", ""); status != http.StatusServiceUnavailable || !strings.Contains(body, `"status":"starting"`) {
		t.Fatalf("/healthz while NATS is away = %d %s, want 503 starting", status, body)
	}
	listener.Terminate(t)
	select {
	case <-listener.Exited:
	case <-time.After(3 * time.Second):
		t.Fatalf("the listener was still running 3 s after SIGTERM:\n%s", listener.Output.String())
	}
}

// A listener whose NATS cluster has fewer members than the copies ENVOY_NATS_REPLICAS asks for
// stays up and not ready until they join, then serves. On a hub of two servers that a third joins
// later (testnats.StartClusterPart), the meta group has its leader and can place no stream of three
// copies: the server answers the start's create of ENVOY_NOTIFICATIONS "no suitable peers for
// placement" (JSClusterNoPeersErrF, 10005), an answer of the cluster's state and not of the
// listener's settings (bus.ClusterStateAnswer). The listener logs clusterStateAnswered at ERROR at
// each try, naming the stream, the setting and the server's text, after a wait of 1 s and then 2 s
// (the start rule's backoff), and answers /healthz 503 "starting" and /livez 204 throughout. Once the third
// server joins, the fixture provisions the copied buckets at three copies, a later try creates
// the notification stream at three copies, and the listener is ready.
func TestAListenerWhoseClusterHasTooFewMembersForItsCopiesStaysUnreadyUntilTheyJoin(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartClusterPart(t, 3, 2)
	urls := cluster.URLs()
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), urls[0]+","+urls[1], "box-cluster-forming",
		"ENVOY_NATS_REPLICAS=3", "ENVOY_INSTANCE_ID=pod-cluster-forming")

	const while = "its NATS cluster had two members for the three copies it asks"
	refusals := func() []map[string]any {
		return parttest.Lines(listener.Output.String(), clusterStateAnswered,
			map[string]any{"level": "ERROR", "stream": bus.Stream, "setting": bus.ReplicasEnvVar + "=3"})
	}
	if !testwait.Holds(30*time.Second, 200*time.Millisecond, func() bool {
		requireLiveAndStarting(t, listener, while)
		return len(refusals()) >= 2
	}) {
		t.Fatalf("the listener named the refused create of %s %d times at ERROR within 30 s, want it named at each try:\n%s",
			bus.Stream, len(refusals()), listener.Output.String())
	}
	for index, wait := range []string{"1s", "2s"} {
		record := refusals()[index]
		text, _ := record["error"].(string)
		if record["retry_in"] != wait || record["code"] != float64(10005) || !strings.Contains(text, "no suitable peers for placement") {
			t.Fatalf("refusal %d = %v, want retry_in %s, code 10005 and the server's text", index+1, record, wait)
		}
	}
	requireLiveAndStarting(t, listener, while)

	cluster.Servers[2].Start(t)
	cluster.AwaitReady(t)
	bustest.ProvisionURL(t, urls[0], 3)
	listener.waitHealthy(t)
	if info := testnats.AwaitStreamCopies(t, cluster.JetStream(t), bus.Stream, 3); testnats.Copies(info.Cluster) != 3 {
		t.Fatalf("the listener is ready and %s holds %d copies, want the 3 it asks for", bus.Stream, testnats.Copies(info.Cluster))
	}
}

func bucketDeniedConfig(user, bucket string) string {
	return publishDeniedConfig(user, "$JS.API.STREAM.*."+"KV_"+bucket, "$JS.API.CONSUMER.*."+"KV_"+bucket+".>", "$KV."+bucket+".>")
}

func publishDeniedConfig(user string, deny ...string) string {
	quoted := make([]string, len(deny))
	for i, subject := range deny {
		quoted[i] = strconv.Quote(subject)
	}
	return "jetstream {}\nauthorization {\n  users = [ { nkey: " + strconv.Quote(user) + ", permissions: { publish: { allow: [\">\"], deny: [" +
		strings.Join(quoted, ", ") + "] } } } ]\n}\n"
}

// A refused copied CI state bucket holds the start before any store opens: the listener stays
// live and unready and names the bucket. Copied-bucket refusal logging and request backoff are
// covered by TestAStartWaitsThroughARequiredBucketGrantBackoff. This build shortens that backoff
// so restoring the grant also proves that this same process becomes ready.
func TestAListenerWhoseGrantRefusesAStoreBucketNamesItAndStaysUnready(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	allowed := testnats.GrantedUsersConfig(testnats.StaticUser{
		NKey: public, Publish: []string{">"}, Subscribe: []string{">"},
	})
	server, uri := testnats.StartConfig(t, allowed, []string{"-js"}, false)
	env := []string{bus.NkeySeedEnvVar + "=" + seed}
	listenertest.Provision(t, uri, env)
	if err := server.Reload(t, bucketDeniedConfig(public, bus.CIStateBucket)); err != nil {
		t.Fatalf("refuse the CI state bucket after provisioning: %v", err)
	}
	listener := startListenerProcessAsIs(t, shortGrantBackoffListenerBinary(t), uri, "box-refused", append(env, githubWebhookEnv...)...)
	const while = "the NATS grant refused its " + bus.CIStateBucket + " bucket"
	awaitRefusedBucketNamed(t, listener, bus.CIStateBucket, while)
	requireLiveAndStarting(t, listener, while)
	if err := server.Reload(t, allowed); err != nil {
		t.Fatalf("restore the CI state bucket's grant: %v", err)
	}
	listener.waitHealthy(t)
}

func awaitRefusedBucketNamed(t *testing.T, listener *listenerProcess, bucket, while string) {
	t.Helper()
	subject := "$JS.API.STREAM.INFO.KV_" + bucket
	if !testwait.Holds(30*time.Second, 200*time.Millisecond, func() bool {
		requireLiveAndStarting(t, listener, while)
		for _, line := range strings.Split(listener.Output.String(), "\n") {
			if strings.Contains(line, "envoy nats async error") && strings.Contains(line, subject) {
				return true
			}
		}
		return false
	}) {
		t.Fatalf("the listener did not name the refused read of %s within 30 s:\n%s", subject, listener.Output.String())
	}
}

// A notification stream the listener's NATS user may not read or create holds the start.
// Its NATS user's grant lacks the stream's API subjects: its read
// ($JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS) and create. The listener stays up and not
// ready, /livez 204 and /healthz 503 "starting", and connects again (connectListener), naming the
// refusal at ERROR at each try (streamGrantRefused) with the stream, the grant that lacks it, the
// refused read and the server's text, after a wait of 1 s and then 2 s (the start rule's backoff). Once the
// server restarts with a grant that has them, a later try creates the stream and the listener is
// ready.
func TestAListenerWhoseGrantRefusesTheNotificationStreamStaysUnreadyUntilTheGrantHasIt(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	read, create := "$JS.API.STREAM.INFO."+bus.Stream, "$JS.API.STREAM.CREATE."+bus.Stream
	server, uri := testnats.StartConfig(t, publishDeniedConfig(public, read, create), []string{"-js"}, false)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, "box-stream-refused",
		"NATS_NKEY_SEED="+seed, "ENVOY_INSTANCE_ID=pod-stream-refused")
	const while = "the NATS grant refused the read and create of " + bus.Stream
	refusals := func() []map[string]any {
		return parttest.Lines(listener.Output.String(), streamGrantRefused,
			map[string]any{"level": "ERROR", "stream": bus.Stream, "grant": listenersGrant, "subject": read})
	}
	if !testwait.Holds(30*time.Second, 200*time.Millisecond, func() bool {
		requireLiveAndStarting(t, listener, while)
		return len(refusals()) >= 2
	}) {
		t.Fatalf("the listener named the refused read of %s %d times at ERROR within 30 s, want it named at each try:\n%s",
			bus.Stream, len(refusals()), listener.Output.String())
	}
	for index, wait := range []string{"1s", "2s"} {
		if record := refusals()[index]; record["retry_in"] != wait || !strings.Contains(fmt.Sprint(record["error"]), `Permissions Violation for Publish to "`+read+`"`) {
			t.Fatalf("refusal %d = %v, want retry_in %s and the server's violation of %s", index+1, record, wait, read)
		}
	}
	requireLiveAndStarting(t, listener, while)

	server.Restart(t, publishDeniedConfig(public))
	listener.waitHealthy(t)
}

// JetStream's "temporarily unavailable" (JSClusterNotAvailErr, 10008), what a routine JetStream
// leader change answers until its election ends, is an answer of the cluster's state: the start
// keeps the pod up and not ready and tries again. Of a hub of three servers two stop, so the meta
// group has no leader, and the one left answers the start's stream lookup 10008: the listener
// logs clusterStateAnswered at WARN, with the code and the stream, at each of its first three tries,
// after a wait of 1 s, 2 s and 4 s, and is live and starting throughout. Its first 30 s of such
// answers are logged at WARN and every try after at ERROR; the fake clock of
// TestAStartAnsweredTemporarilyUnavailableWarnsForThirtySecondsThenErrsAtEachTry shows that
// window.
func TestAListenerWhoseJetStreamIsTemporarilyUnavailableWarnsAndStaysUnready(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	cluster.Servers[1].Stop(t)
	cluster.Servers[2].Stop(t)
	left := cluster.Servers[0].URL()
	probe, err := natsgo.Connect(left)
	if err != nil {
		t.Fatalf("connect to the member left: %v", err)
	}
	t.Cleanup(probe.Close)
	js, err := probe.JetStream()
	if err != nil {
		t.Fatalf("open JetStream on the member left: %v", err)
	}
	parttest.WaitFor(t, "the member left to answer 10008", func() bool {
		_, err := js.AccountInfo()
		code, ok := bus.ClusterStateAnswer(err)
		return ok && code == int(natsgo.JSErrCodeJetStreamNotAvailable)
	})
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), left, "box-unavailable", "ENVOY_INSTANCE_ID=pod-unavailable")
	const while = "its JetStream had no meta leader"
	waits := []string{"1s", "2s", "4s"}
	answers := func() []map[string]any {
		return parttest.Lines(listener.Output.String(), clusterStateAnswered,
			map[string]any{"level": "WARN", "stream": bus.Stream, "code": float64(natsgo.JSErrCodeJetStreamNotAvailable)})
	}
	testwait.WithinPolling(t, 30*time.Second, 200*time.Millisecond, fmt.Sprintf("the listener to log %d WARN answers of 10008", len(waits)), func() bool {
		requireLiveAndStarting(t, listener, while)
		return len(answers()) >= len(waits)
	})
	if all := parttest.Lines(listener.Output.String(), clusterStateAnswered, nil); len(all) != len(answers()) {
		t.Fatalf("the listener logged %d %q lines, %d of them WARN answers of 10008 on %s, want each such:\n%s",
			len(all), clusterStateAnswered, len(answers()), bus.Stream, listener.Output.String())
	}
	for index, wait := range waits {
		if record := answers()[index]; record["retry_in"] != wait {
			t.Fatalf("WARN answer %d = %v, want retry_in %s", index+1, record, wait)
		}
	}
	requireLiveAndStarting(t, listener, while)
	if *startWatch > 0 {
		first := recordTime(t, answers()[0], "ts")
		watchListenerStart(first, func() { requireLiveAndStarting(t, listener, while) })
		output := listener.Output.String()
		where := map[string]any{"stream": bus.Stream, "code": float64(natsgo.JSErrCodeJetStreamNotAvailable)}
		all := parttest.Lines(output, clusterStateAnswered, where)
		warned := slices.DeleteFunc(slices.Clone(all), func(record map[string]any) bool { return record["level"] != "WARN" })
		erred := slices.DeleteFunc(slices.Clone(all), func(record map[string]any) bool { return record["level"] != "ERROR" })
		if *startWatch >= unavailableWarnsUntil+refusedRetryMost && len(erred) == 0 {
			t.Fatalf("the listener logged no ERROR answer of 10008 within %s of its first answer, want ERROR after %s:\n%s",
				*startWatch, unavailableWarnsUntil, listener.Output.String())
		}
		if total := parttest.Lines(output, clusterStateAnswered, nil); len(total) != len(warned)+len(erred) {
			t.Fatalf("the listener logged %d %q lines, %d of them WARN or ERROR answers of 10008 on %s, want each such:\n%s",
				len(total), clusterStateAnswered, len(warned)+len(erred), bus.Stream, output)
		}
		for index, record := range warned {
			if since := recordTime(t, record, "ts").Sub(first); since >= unavailableWarnsUntil {
				t.Fatalf("WARN answer %d = %v, %s after the first answer, want less than %s", index+1, record, since, unavailableWarnsUntil)
			}
		}
		for index, record := range erred {
			if since := recordTime(t, record, "ts").Sub(first); since < unavailableWarnsUntil || record["retry_in"] != refusedRetryMost.String() {
				t.Fatalf("ERROR answer %d = %v, %s after the first answer, want retry_in %s and at least %s after it", index+1, record, since, refusedRetryMost, unavailableWarnsUntil)
			}
		}
	}
}

func watchListenerStart(first time.Time, check func()) {
	testwait.Holds(max(0, time.Until(first.Add(*startWatch))), 200*time.Millisecond, func() bool {
		check()
		return false
	})
}

func callListener(t *testing.T, port int, method, path, body string) (int, string) {
	t.Helper()
	ctx, cancel := callContext(t)
	defer cancel()
	return callListenerWithinTest(t, ctx, port, method, path, body)
}

func listenerRequest(t *testing.T, ctx context.Context, port int, method, path, body string) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+strconv.Itoa(port)+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	return request
}

func callContext(t testing.TB) (context.Context, context.CancelFunc) {
	t.Helper()
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return context.WithDeadline(context.Background(), end)
	}
	return context.WithCancel(context.Background())
}

func countRecords(p *listenerProcess, name string, match func(map[string]any) bool) int {
	return logRecords(p.Output.String(), name, match)
}

func logRecords(logs, name string, match func(map[string]any) bool) int {
	count := 0
	for line := range strings.SplitSeq(logs, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["msg"] != name {
			continue
		}
		if match(record) {
			count++
		}
	}
	return count
}

var githubWebhookEnv = []string{"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=ci-route-secret", "ENVOY_REVIEWER_APP_ID=1"}

func seedDueCIRecord(t *testing.T, client *bus.Client, owner, repo, number, sha string) (natsgo.KeyValue, string) {
	t.Helper()
	kv, err := client.JS().CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: 7 * 24 * time.Hour})
	if err != nil {
		t.Fatalf("create the CI bucket: %v", err)
	}
	key := cistore.Key(owner, repo, number, sha)
	record := `{"owner":"` + owner + `","repo":"` + repo + `","number":"` + number + `","sha":"` + sha + `",` +
		`"checks":{"build":{"name":"build","check_run_id":42,"url":"https://github.com/` + owner + `/` + repo + `/runs/42","status":"completed","conclusion":"success","observed_at":"2026-09-28T13:00:00Z"}},` +
		`"suites":{},"last_event_at":` + strconv.FormatInt(time.Now().Add(-time.Minute).UnixMilli(), 10) + `,` +
		`"generation":1,"emitted_count":0,"settled_emitted":false,"schema":1}`
	if _, err := kv.Put(key, []byte(record)); err != nil {
		t.Fatalf("store the CI record of %s/%s#%s: %v", owner, repo, number, err)
	}
	return kv, key
}

var ciChecksSubject = contracts.GithubSubject("acme", "widgets", "pr.7.checks")

func ciSettlement(t *testing.T, client *bus.Client) (*natsgo.RawStreamMsg, bool) {
	t.Helper()
	message, err := client.JS().GetLastMsg(bus.Stream, ciChecksSubject)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read the stream's last %s: %v", ciChecksSubject, err)
	}
	return message, true
}

func TestAListenerWithAGitHubRouteSettlesTheCIBucket(t *testing.T) {
	t.Parallel()
	client := parttest.OwningClient(t)
	kv, key := seedDueCIRecord(t, client, "acme", "widgets", "7", strings.Repeat("d", 40))

	listener := startListenerProcess(t, promptListenerBinary(t), client.Conn.ConnectedUrl(), "github-route", githubWebhookEnv...)
	listener.waitHealthy(t)
	settlement := testwait.Until(t, "a listener with the GitHub route to publish a settlement on "+ciChecksSubject, func() (*natsgo.RawStreamMsg, bool) {
		return ciSettlement(t, client)
	})
	if err := json.Unmarshal(settlement.Data, new(contracts.Envelope)); err != nil {
		t.Fatalf("decode the settlement on %s: %v", ciChecksSubject, err)
	}
	testwait.Until(t, "the settled CI record to be marked settled", func() (string, bool) {
		entry, err := kv.Get(key)
		if err != nil {
			t.Fatalf("read the seeded CI record: %v", err)
		}
		var state cistore.State
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			t.Fatalf("decode the seeded CI record: %v", err)
		}
		return string(entry.Value()), state.SettledEmitted
	})
	if _, health := do(t, mustRequest(t, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/healthz")); strings.Contains(health, "ci_cache") {
		t.Fatalf("/healthz under a listener with the GitHub route: %s, want no ci_cache field, as before", health)
	}
}

func TestAListenerSettlesWholeSuitesWithoutVerificationOnlyWithVerifyOff(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"off", "on"} {
		t.Run(mode, func(t *testing.T) {
			checkSuiteSettlementWithVerify(t, mode)
		})
	}
}

func checkSuiteSettlementWithVerify(t *testing.T, mode string) {
	t.Helper()
	client := parttest.OwningClient(t)
	listener := startListenerProcess(t, promptListenerBinary(t), client.Conn.ConnectedUrl(), "ci-verify-"+mode,
		ciLaneListenerEnv("ENVOY_CI_VERIFY="+mode, "ENVOY_CI_DEBOUNCE=200ms")...)
	listener.waitHealthy(t)

	sha := strings.Repeat("e", 40)
	suite := []byte(`{"action":"completed","check_suite":{"id":4242,"status":"completed","conclusion":"success",` +
		`"latest_check_runs_count":1,"updated_at":"2026-12-20T03:01:00Z","head_sha":"` + sha + `","app":{"id":15368},` +
		`"pull_requests":[{"number":7}]},"repository":{"name":"widgets","owner":{"login":"acme"}}}`)
	run := []byte(`{"action":"completed","check_run":{"id":424242,"name":"build","status":"completed","conclusion":"success",` +
		`"started_at":"2026-12-20T02:58:00Z","completed_at":"2026-12-20T03:00:00Z","head_sha":"` + sha + `",` +
		`"check_suite":{"id":4242},"app":{"id":15368},"pull_requests":[{"number":7}]},` +
		`"repository":{"name":"widgets","owner":{"login":"acme"}}}`)
	requireDelivered(t, listener, "check_suite", "delivery-ci-verify-suite", suite)
	requireDelivered(t, listener, "check_run", "delivery-ci-verify-run", run)

	kv, err := client.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	verifyKey := "verify." + cistore.Key("acme", "widgets", "7", sha)
	if mode == "on" {
		testwait.Until(t, "a legacy verify request for the head", func() (natsgo.KeyValueEntry, bool) {
			entry, err := kv.Get(verifyKey)
			if err != nil && !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatal(err)
			}
			return entry, err == nil
		})
		if _, found := ciSettlement(t, client); found {
			t.Fatal("the listener published a settlement before Dispatch answered the verify request")
		}
		return
	}

	settlement := testwait.Until(t, "a settlement of the head on "+ciChecksSubject, func() (*natsgo.RawStreamMsg, bool) {
		return ciSettlement(t, client)
	})
	var settled contracts.Envelope
	if err := json.Unmarshal(settlement.Data, &settled); err != nil {
		t.Fatalf("decode the settlement on %s: %v", ciChecksSubject, err)
	}
	var summary cistore.Summary
	if err := json.Unmarshal([]byte(settled.Payload), &summary); err != nil {
		t.Fatalf("decode the settlement's summary %q: %v", settled.Payload, err)
	}
	if summary.SHA != sha || summary.Passed.Count != 1 || summary.Failed.Count != 0 || len(summary.CheckRuns) != 1 || summary.CheckRuns[0].ID != 424242 {
		t.Fatalf("the settlement is %+v, want head %s with its one run 424242 passed\n%s", summary, sha, listener.Output.String())
	}

	if _, err := kv.Get(verifyKey); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("verify request with verification off: got %v, want no request", err)
	}
}

func mustRequest(t *testing.T, method, url string) *http.Request {
	t.Helper()
	request, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	return request
}

func do(t *testing.T, request *http.Request) (int, string) {
	t.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", request.Method, request.URL.Path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("%s %s: read the answer: %v", request.Method, request.URL.Path, err)
	}
	return response.StatusCode, string(answer)
}

func TestAListenerWithoutAGitHubRouteLeavesTheCIBucketAlone(t *testing.T) {
	t.Parallel()
	client := parttest.OwningClient(t)
	kv, key := seedDueCIRecord(t, client, "acme", "widgets", "7", strings.Repeat("d", 40))

	listener := startListenerProcess(t, promptListenerBinary(t), client.Conn.ConnectedUrl(), "no-github-route")
	listener.waitHealthy(t)
	if output := listener.Output.String(); !strings.Contains(output, "CI store not opened") {
		t.Fatalf("a listener with no GitHub route did not say it opened no CI store, so it may run the CI summary loop:\n%s", output)
	}
	consumers := 0
	for range client.JS().ConsumerNames("KV_" + bus.CIStateBucket) {
		consumers++
	}
	if consumers != 0 {
		t.Fatalf("the CI bucket's stream has %d consumers under a listener with no GitHub route, want 0: it watches the bucket\n%s", consumers, listener.Output.String())
	}
	if _, settled := ciSettlement(t, client); settled {
		t.Fatalf("a listener with no GitHub route published a settlement on %s: it runs the CI summary loop\n%s", ciChecksSubject, listener.Output.String())
	}
	entry, err := kv.Get(key)
	if err != nil {
		t.Fatalf("read the seeded CI record: %v", err)
	}
	if entry.Revision() != 1 {
		t.Fatalf("the seeded CI record is at revision %d, want 1: a listener with no GitHub route wrote it", entry.Revision())
	}

	status, health := do(t, mustRequest(t, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/healthz"))
	if status != http.StatusOK || !strings.Contains(health, `"status":"healthy"`) || !strings.Contains(health, `"ci_cache":"not_applicable"`) {
		t.Fatalf("/healthz under a listener with no GitHub route: %d %s, want 200 healthy with ci_cache not_applicable", status, health)
	}
	if _, metrics := do(t, mustRequest(t, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/metrics")); strings.Contains(metrics, "envoy_ci_legacy_records_held") {
		t.Fatalf("/metrics under a listener with no GitHub route carries envoy_ci_legacy_records_held, which only a summary loop sets:\n%s", metrics)
	}
}

func listenerJSONRecord(p *listenerProcess, name string) map[string]any {
	if records := parttest.Lines(p.Output.String(), name, nil); len(records) > 0 {
		return records[0]
	}
	return nil
}

func TestListenerLogsFromOtherPackagesKeepTheirHandlers(t *testing.T) {
	t.Parallel()
	const machineID = "logger-split"
	const instance = "logger-split-pod"
	server, uri := testnats.Start(t)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, machineID,
		append([]string{"ENVOY_INSTANCE_ID=" + instance}, githubWebhookEnv...)...)
	listener.waitHealthy(t)

	const msg = "cistore cache warm-up"
	var warmUp map[string]any
	testwait.Until(t, "internal/kvwatch's "+strconv.Quote(msg)+" line as a JSON record in the listener's output", func() (string, bool) {
		warmUp = listenerJSONRecord(listener, msg)
		return listener.Output.String(), warmUp != nil
	})
	if warmUp["machine_id"] != machineID || warmUp["instance"] != instance {
		t.Fatalf("the %q record's machine_id, instance = %v, %v, want %q, %q", msg, warmUp["machine_id"], warmUp["instance"], machineID, instance)
	}

	server.Stop(t)
	textLine := regexp.MustCompile(`(?m)^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} .*envoy nats disconnected`)
	instanceLine := regexp.MustCompile(`(?m)^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} INFO envoy nats disconnected name="` + regexp.QuoteMeta("envoy-listener "+instance) + `"`)
	testwait.Until(t, "the main client's disconnect line in Go's text format, date, time, message, naming the client envoy-listener "+instance+", after the server stopped", func() (string, bool) {
		output := listener.Output.String()
		if instanceLine.MatchString(output) {
			return "", true
		}
		if listenerJSONRecord(listener, "envoy nats disconnected") != nil {
			return "internal/bus's disconnect line is a JSON record: the default logger was replaced, and the deployed text metric filters for publish failures, webhook refusals and dropped stream subjects no longer match:\n" + output, false
		}
		if !textLine.MatchString(output) {
			return "no disconnect line in Go's text format:\n" + output, false
		}
		return "no disconnect line in Go's text format names the client envoy-listener " + instance + ":\n" + output, false
	})
}

func TestTheListenerStartsOverKeysAnEarlierListenerStored(t *testing.T) {
	t.Parallel()
	client := parttest.OwningClient(t)
	kv, _ := seedDueCIRecord(t, client, "acme", "widgets", "7", strings.Repeat("d", 40))
	readable, unreadable := testnats.LegacyKeys(kv.Bucket(), "k")
	for _, key := range []string{readable, unreadable} {
		record := mustJSON(t, cistore.State{Owner: "acme", Repo: "widgets", Number: "8", SHA: strings.Repeat("c", 40)})
		if _, err := kv.Put(key, record); err != nil {
			t.Fatalf("store the %d-byte key of an earlier listener: %v", len(key), err)
		}
	}

	listener := startListenerProcess(t, promptListenerBinary(t), client.Conn.ConnectedUrl(), "startup-legacy", githubWebhookEnv...)
	listener.waitHealthy(t)
	testwait.Until(t, "the listener to settle the due record beside the earlier listener's keys", func() (*natsgo.RawStreamMsg, bool) {
		return ciSettlement(t, client)
	})
}

func TestTheListenerServesWithinItsOwnGrant(t *testing.T) {
	t.Parallel()
	for kind, row := range map[string]struct {
		env           []string
		dispatchAlone bool
		clickHouse    error
	}{
		natsgrant.KindListener: {},
		natsgrant.KindDispatchListener: {
			env: []string{bus.NoSessionConsumerGrantEnvVar + "=true"}, dispatchAlone: true, clickHouse: natsgo.ErrConsumerNotFound,
		},
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			const machineID = "own-grant"
			seed, public := testnats.User(t)
			granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: entryGrant(t, kind, machineID)})
			bustest.ProvisionURL(t, granted.AdminURL, 1)
			listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), granted.URL(), machineID, append(row.env, bus.NkeySeedEnvVar+"="+seed)...)
			listener.waitHealthy(t)
			if refused := parttest.Violations(granted.Log()); len(refused) != 0 {
				t.Errorf("the server refused the listener %d calls:\n%s", len(refused), strings.Join(refused, "\n"))
			}
			js, err := testnats.Connect(t, granted.AdminURL).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			if _, err := js.ConsumerInfo(bus.Stream, bus.ClickHouseDurable); !errors.Is(err, row.clickHouse) {
				t.Errorf("ClickHouse's durable after the start: %v, want %v", err, row.clickHouse)
			}
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, listenerOrigin(listener.port)+"/v1/sessions", nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+listenerTestToken)
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatalf("ask for the sessions: %v", err)
			}
			defer response.Body.Close()
			if refused := response.StatusCode == http.StatusForbidden; refused != row.dispatchAlone {
				t.Errorf("a caller that is not Dispatch hears %s, want a refusal: %t", response.Status, row.dispatchAlone)
			}
		})
	}
}
