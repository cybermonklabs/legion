package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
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
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// During a rolling deploy the replacement listener cannot bind its durable consumer until the task
// it replaces lets go of it, which takes the old task's deregistration and shutdown; the load
// balancer and the private DNS name already send the replacement traffic by then. Neither a webhook
// nor /v1 reads the durable, so the replacement serves both, and runs its role lane, while it waits:
// GitHub does not redeliver a refused delivery on its own, and a refused /v1 call is a failed
// Dispatch delivery or a lost publish. /healthz stays 200 "starting" until the durable binds: a
// healthy answer there would let ECS take the replacement for ready before it fans anything out,
// and a 503 would keep ECS from ever stopping the task that holds the durable.
func TestTheV1APIIsServedWhileAnotherTaskHoldsTheDurable(t *testing.T) {
	t.Parallel()
	const (
		machineID = "v1-bind-window"
		secret    = "bind-window-secret"
		delivery  = "delivery-bind-window"
		target    = "ses_bind_window_target"
		holderID  = "ses_bind_window_holder"
		role      = "bind-window-role"
	)
	uri := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{uri}, append([]bus.ConnectOption{bus.WithReplicas(1)}, eventPublisherBounds(t)...)...)
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(client.Close)
	old, _ := durableHeldElsewhere(t, uri, "listener-"+machineID)

	// The prompt build tries a refused bind again every 100 ms (durableBindIntervalBuild), so the
	// replacement binds within that of the old task's exit below rather than on the next 2 s poll;
	// the row waits for the bind it reads, never for a span.
	listener := startListenerProcess(t, promptListenerBinary(t), client.Conn.ConnectedUrl(), machineID,
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET="+secret, "ENVOY_REVIEWER_APP_ID=1")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.WaitForOutput(t, "subscribe failed, retrying")

	body := []byte(`{"ref":"refs/heads/main","after":"` + strings.Repeat("b", 40) + `","before":"` + strings.Repeat("a", 40) + `",` +
		`"pusher":{"name":"example-author"},"sender":{"login":"example-author","type":"User"},` +
		`"repository":{"name":"bind-window","owner":{"login":"acme"},"full_name":"acme/bind-window"}}`)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	request, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/webhook/github", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("webhook request: %v", err)
	}
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", "push")
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	status, answer := do(t, request)
	if status != http.StatusOK {
		t.Fatalf("webhook while another task holds the durable: status %d %q, want 200\n%s", status, answer, listener.Output.String())
	}
	message, err := client.JS().GetLastMsg(bus.Stream, "notifications.github.acme.bind-window.push.branch.main")
	if err != nil {
		t.Fatalf("the accepted push is not on the stream: %v", err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(message.Data, &envelope); err != nil {
		t.Fatalf("decode the published push: %v", err)
	}
	if envelope.SourceEventID != delivery {
		t.Fatalf("the stream's last push is delivery %q, want %q", envelope.SourceEventID, delivery)
	}

	// A list /v1 answers while the durable is held has its gauge sample: the gauges read the stores
	// /v1 opened onto, not the dependencies /healthz waits for. Over an empty session bucket that
	// sample is 0, and it counts the session registered next.
	assertSessionsMatchTheirSample(t, listener, 0)
	postListener(t, listener.port, "/v1/interests/subscribe", consumerRegistration(target, "epoch-1"))
	assertSessionsMatchTheirSample(t, listener, 1)
	status, answer = callListener(t, listener.port, http.MethodPost, "/v1/messages/send", `{"target_session":"`+target+`","message":"sent while the durable is held"}`)
	if status != http.StatusOK {
		t.Fatalf("POST /v1/messages/send while another task holds the durable: status %d %q, want 200\n%s", status, answer, listener.Output.String())
	}
	var sent contracts.Envelope
	if err := json.Unmarshal([]byte(answer), &sent); err != nil {
		t.Fatalf("decode the send answer %q: %v", answer, err)
	}
	message, err = client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(target))
	if err != nil {
		t.Fatalf("the sent message is not on the stream: %v", err)
	}
	var stored contracts.Envelope
	if err := json.Unmarshal(message.Data, &stored); err != nil {
		t.Fatalf("decode the stored message: %v", err)
	}
	if stored.EventID != sent.EventID {
		t.Fatalf("the stream's last message for %s is event %q, want the sent %q", target, stored.EventID, sent.EventID)
	}

	// The role lane is open too: a role message published straight onto it, as an operator's or an
	// earlier listener's would be, reaches its holder through this listener's queue subscription
	// before the durable binds.
	postListener(t, listener.port, "/v1/interests/subscribe", consumerRegistration(holderID, "epoch-1"))
	postListener(t, listener.port, "/v1/roles/set", `{"session_id":"`+holderID+`","role":"`+role+`"}`)
	frames := receiveAsSession(t, client, holderID)
	onLane := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "publish.bind-window-role")
	onLane.SourceSession = "ses_bind_window_sender"
	if err := client.Publish(onLane); err != nil {
		t.Fatalf("publish a role message onto the lane while another task holds the durable: %v", err)
	}
	forwarded := testwait.Receive(t, "the role holder to receive a forward while another task holds the durable", frames)
	if forwarded.Topic != contracts.RoleTopicPrefix+role || !strings.HasPrefix(forwarded.DedupeKey, roleForwardDedupePrefix) {
		t.Fatalf("the holder received topic %q dedupe key %q, want the role forward of %s", forwarded.Topic, forwarded.DedupeKey, contracts.RoleTopicPrefix+role)
	}

	// Negative control: the replacement is neither healthy nor unhealthy while it waits. Healthy
	// would let ECS stop the old task before this one fans anything out; a 503 would never let ECS
	// stop it at all, and the container health check (curl -sf) would kill this one.
	status, answer = do(t, mustRequest(t, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/healthz"))
	if status != http.StatusOK || !strings.Contains(answer, `"status":"starting"`) {
		t.Fatalf("/healthz while another task holds the durable: status %d %q, want 200 starting", status, answer)
	}

	// The old task exits, which releases its binding.
	old.Close()
	listener.waitHealthy(t)
	listener.WaitForOutput(t, "durable bound")
}

// assertSessionsMatchTheirSample fails the test unless the listener's GET /v1/sessions answers a
// 200 list of want rows and its /metrics has the envoy_active_sessions sample want.
func assertSessionsMatchTheirSample(t *testing.T, listener *listenerProcess, want int) {
	t.Helper()
	status, answer := callListener(t, listener.port, http.MethodGet, "/v1/sessions", "")
	var rows []listenerwire.SessionInfo
	if status != http.StatusOK || json.Unmarshal([]byte(answer), &rows) != nil || len(rows) != want {
		t.Fatalf("GET /v1/sessions: status %d %q, want a 200 list of %d\n%s", status, answer, want, listener.Output.String())
	}
	status, scrape := do(t, mustRequest(t, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/metrics"))
	if sample := "\nenvoy_active_sessions " + strconv.Itoa(want) + "\n"; status != http.StatusOK || !strings.Contains(scrape, sample) {
		t.Fatalf("/metrics beside a %d-row session list: status %d, want the sample %q:\n%s", want, status, strings.TrimSpace(sample), scrape)
	}
}

// Both tasks of one machine id run during a rolling deploy, and the replacement's role lane opens
// before its durable binds, so both subscribe notifications.role.> at once. They are members of one
// core-NATS queue group (envoy-roles, which every listener shares), and NATS hands each message to
// one member of a group, so a role message published on the lane reaches its holder once whichever
// task takes it: no publish is forwarded by both. A re-publish under the same dedupe key can land
// on the other task, whose dedupe cache has not seen it, and is forwarded again; the holder's pump
// drops that copy by its dedupe key. The messages go straight onto the lane, as an operator's or
// an earlier listener's do: the publish route forwards a role message itself.
func TestARoleMessageReachesItsHolderOnceAcrossTwoTasksOfOneMachine(t *testing.T) {
	t.Parallel()
	const (
		machineID = "two-tasks"
		holderID  = "ses_two_tasks_holder"
		role      = "two-tasks-role"
		messages  = 64
	)
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, append([]bus.ConnectOption{bus.WithReplicas(1)}, eventPublisherBounds(t)...)...)
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(client.Close)
	// The prompt build tries a refused bind again every 100 ms (durableBindIntervalBuild), so the
	// replacement binds within that of the old task's exit at the end rather than on the next 2 s
	// poll; the row waits for the bind it reads, never for a span.
	binary := promptListenerBinary(t)
	uri := client.Conn.ConnectedUrl()
	old := startListenerProcess(t, binary, uri, machineID)
	old.waitHealthy(t)
	replacement := startListenerProcess(t, binary, uri, machineID)
	replacement.WaitForOutput(t, "subscribe failed, retrying")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("old task:\n%s\nreplacement:\n%s", old.Output.String(), replacement.Output.String())
		}
	})

	postListener(t, replacement.port, "/v1/interests/subscribe", consumerRegistration(holderID, "epoch-1"))
	postListener(t, replacement.port, "/v1/roles/set", `{"session_id":"`+holderID+`","role":"`+role+`"}`)
	frames := receiveAsSession(t, client, holderID)
	// The old task reads the claim from the role bucket and the holder from its session cache, which
	// can trail the bucket and not yet hold the session the replacement just registered; it then reads
	// the holder from the session bucket itself (liveSessionEntry), so its first lookup answers the
	// claim rather than releasing it as lapsed.
	if status, answer := callListener(t, old.port, http.MethodGet, "/v1/roles/"+role, ""); status != http.StatusOK {
		t.Fatalf("the old task's lookup of %s right after the replacement accepted %s's claim: status %d %s, want 200", role, holderID, status, answer)
	}

	publish := func(dedupeKey string) contracts.Envelope {
		t.Helper()
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, dedupeKey)
		item.SourceSession = "ses_two_tasks_sender"
		if err := client.Publish(item); err != nil {
			t.Fatalf("publish %s onto the role lane: %v", dedupeKey, err)
		}
		return item
	}
	tasks := []*listenerProcess{old, replacement}
	// ofEvents accepts a record of one of ids' events.
	ofEvents := func(ids map[string]bool) func(map[string]any) bool {
		return func(record map[string]any) bool {
			id, _ := record["event_id"].(string)
			return ids[id]
		}
	}
	// forwardsOf counts p's records of a delivered forward of one of events, and fails the test at
	// once on a record of a forward of one of them that failed: its frame may have reached the
	// holder with no delivered record of it.
	forwardsOf := func(p *listenerProcess, events map[string]bool) int {
		t.Helper()
		match := ofEvents(events)
		if failed := countRecords(p, "listener role forward failed", match); failed > 0 {
			t.Fatalf("a task logged %d failed role forwards of the messages it counts", failed)
		}
		return countRecords(p, "listener role forwarded", match)
	}
	// settled proves from the tasks' own state, rather than a quiet window, that neither task will
	// forward anything more of what was published before it, and that this test reads each task's
	// record of every forward it made. A task's lane takes the messages in the order they were
	// published, one at a time, and logs a message of the holder's own as an echo as it takes it
	// (echoEach), so by its echo it has taken every message before it and handed each forward it
	// makes of them to its forwarder (roleForwarder.enqueue). Then each task's
	// envoy_role_forwards_outstanding reads 0: a forward leaves that count only once its outcome is
	// logged (roleForwarder.finish). An echo each task logs after that read follows every one of
	// those records in its output, so once the test has read it, it has read them. Every frame the
	// holder receives is a forward one of the tasks published, and every published forward logs its
	// outcome, so after settled the records count every frame that will ever reach the holder of
	// what came before it.
	echoes := 0
	// echoEach publishes the holder's own messages onto the lane, one at a time, each once a task
	// has logged the one before as an echo, until each task has logged one of them.
	echoEach := func() {
		t.Helper()
		sent := map[string]bool{}
		ofSent := ofEvents(sent)
		echoed := map[*listenerProcess]bool{}
		for len(echoed) < len(tasks) {
			echo := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "two-tasks-echo-"+strconv.Itoa(echoes))
			echoes++
			echo.SourceSession = holderID
			if err := client.Publish(echo); err != nil {
				t.Fatalf("publish the holder's own %s onto the role lane: %v", echo.DedupeKey, err)
			}
			sent[echo.EventID] = true
			testwait.Until(t, "a task to skip "+echo.DedupeKey+" as the holder's own echo", func() (int, bool) {
				took := false
				for _, p := range tasks {
					// One scan of p's echo records reads both: whether one is this echo's, and
					// whether one is of any echo sent, this one among them.
					if countRecords(p, "listener skip role echo", func(record map[string]any) bool {
						took = took || record["event_id"] == echo.EventID
						return ofSent(record)
					}) > 0 {
						echoed[p] = true
					}
				}
				return len(echoed), took || len(echoed) == len(tasks)
			})
		}
	}
	// ctx is the /metrics scrapes': a scrape the listener never answers ends where the waits give up.
	ctx := testwait.Context(t)
	settled := func() {
		t.Helper()
		echoEach()
		for _, p := range tasks {
			url := "http://127.0.0.1:" + strconv.Itoa(p.port) + "/metrics"
			testwait.Until(t, "the task on port "+strconv.Itoa(p.port)+" to hold no role forward without its outcome", func() (string, bool) {
				status, scrape := do(t, mustRequest(t, http.MethodGet, url).WithContext(ctx))
				for line := range strings.SplitSeq(scrape, "\n") {
					if strings.HasPrefix(line, "envoy_role_forwards_outstanding ") {
						return line, status == http.StatusOK && line == "envoy_role_forwards_outstanding 0"
					}
				}
				return "status " + strconv.Itoa(status) + " with no envoy_role_forwards_outstanding sample", false
			})
		}
		echoEach()
	}
	published := map[string]bool{}
	for index := range messages {
		published[publish("publish.two-tasks-"+strconv.Itoa(index)).EventID] = true
	}
	keys := map[string]int{}
	for range messages {
		frame := testwait.Receive(t, "the holder to receive each of the role messages", frames)
		if !strings.HasPrefix(frame.DedupeKey, roleForwardDedupePrefix) {
			t.Fatalf("the holder received dedupe key %q, want one prefixed %s", frame.DedupeKey, roleForwardDedupePrefix)
		}
		keys[frame.DedupeKey]++
	}
	settled()
	if len(keys) != messages {
		t.Fatalf("the holder received %d distinct dedupe keys over %d frames, want %d: a publish was forwarded twice", len(keys), messages, messages)
	}
	// The holder has received a frame for each of the 64, and each further frame would be a
	// further forward, which settled has counted.
	byOld, byReplacement := forwardsOf(old, published), forwardsOf(replacement, published)
	if byOld+byReplacement != messages {
		t.Fatalf("the two tasks logged %d + %d role forwards, want %d in all: each forward past them is a frame past the %d published that the holder receives", byOld, byReplacement, messages, messages)
	}
	// NATS spreads a group's messages over its members; all 64 on one has probability 2^-63.
	if byOld == 0 || byReplacement == 0 {
		t.Fatalf("the old task forwarded %d and the replacement %d of %d: the replacement's role lane is not a member of the machine's queue group before its durable binds", byOld, byReplacement, messages)
	}

	// A re-publish under one dedupe key: either the task that forwarded the first copy skips it,
	// or the other task forwards it again, for the holder's pump to drop.
	const repeatKey = "two-tasks-repeat"
	events := map[string]bool{}
	for range 2 {
		events[publish(repeatKey).EventID] = true
	}
	settled()
	ofRepeat := ofEvents(events)
	repeats := forwardsOf(old, events) + forwardsOf(replacement, events)
	skipped := countRecords(old, "listener role dedupe skip", ofRepeat) + countRecords(replacement, "listener role dedupe skip", ofRepeat)
	if repeats+skipped != 2 {
		t.Fatalf("the two tasks handled the repeated key %d times (%d forwards, %d dedupe skips), want each of its 2 copies handled once", repeats+skipped, repeats, skipped)
	}
	// Each forward of the repeated key is the one frame of it the holder receives.
	for range repeats {
		frame := testwait.Receive(t, "the holder to receive each forward of the repeated key", frames)
		if frame.DedupeKey != roleForwardDedupePrefix+repeatKey {
			t.Fatalf("the holder received dedupe key %q, want %s", frame.DedupeKey, roleForwardDedupePrefix+repeatKey)
		}
	}
	if repeats != 1 && repeats != 2 {
		t.Fatalf("the holder received %d frames for the repeated key, want 1 or 2", repeats)
	}

	old.Terminate(t)
	old.WaitExit(t, "SIGTERM")
	replacement.waitHealthy(t)
	replacement.WaitForOutput(t, "durable bound")
}

// receiveAsSession stands in for session sessionID's agent pump on its agent subject: it hands
// each frame's envelope to the channel and answers nothing, as the pump answers nothing.
func receiveAsSession(t *testing.T, client *bus.Client, sessionID string) <-chan contracts.Envelope {
	t.Helper()
	frames := make(chan contracts.Envelope, 256)
	subscription, err := client.Conn.Subscribe(contracts.LegacyAgentSubject(sessionID), func(msg *natsgo.Msg) {
		var envelope contracts.Envelope
		_ = json.Unmarshal(msg.Data, &envelope)
		frames <- envelope
	})
	if err != nil {
		t.Fatalf("subscribe as %s: %v", sessionID, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("flush the subscription as %s: %v", sessionID, err)
	}
	return frames
}

// callListener calls a listener /v1 route as the test's shared-token caller and returns its status
// and body (callListenerWithinTest), on a context of the call's own (callContext).
func callListener(t *testing.T, port int, method, path, body string) (int, string) {
	t.Helper()
	ctx, cancel := callContext(t)
	defer cancel()
	return callListenerWithinTest(t, ctx, port, method, path, body)
}

// listenerRequest builds a request to the listener on ctx as the test's shared-token caller.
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

// callContext is the context one request of a test is sent on: it ends where every wait gives up
// (testwait.GiveUpAt), and its caller cancels it as the request returns, so a request the listener
// never answers ends there, it has no bound of its own, and a request in a polling wait leaves no
// timer armed and registers no cleanup that outlives it, as testwait.Context's would.
func callContext(t testing.TB) (context.Context, context.CancelFunc) {
	t.Helper()
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return context.WithDeadline(context.Background(), end)
	}
	return context.WithCancel(context.Background())
}

// countRecords counts the JSON records in the listener's output whose msg is name and that match
// accepts (logRecords).
func countRecords(p *listenerProcess, name string, match func(map[string]any) bool) int {
	return logRecords(p.Output.String(), name, match)
}

// logRecords counts the JSON records of logs whose msg is name and that match accepts.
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

// A listener built before the KV key check stored role claims, interests, sessions and CI records
// under keys this one refuses to write (testnats.LegacyKeys), and every listener on that NATS reads
// the first three buckets as it starts, and the CI bucket when it mounts the GitHub webhook route.
// It must start healthy over them and serve the ordinary keys beside them: one stored role must not
// keep every listener from starting.
func TestTheListenerStartsOverKeysAnEarlierListenerStored(t *testing.T) {
	t.Parallel()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(client.Close)
	bucket := func(name string, ttl time.Duration) natsgo.KeyValue {
		t.Helper()
		kv, err := client.JS().KeyValue(name)
		if errors.Is(err, natsgo.ErrBucketNotFound) {
			kv, err = client.JS().CreateKeyValue(&natsgo.KeyValueConfig{Bucket: name, TTL: ttl, Storage: natsgo.FileStorage})
		}
		if err != nil {
			t.Fatalf("open bucket %s: %v", name, err)
		}
		return kv
	}
	put := func(kv natsgo.KeyValue, key string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode %s value: %v", kv.Bucket(), err)
		}
		if _, err := kv.Put(key, data); err != nil {
			t.Fatalf("store the %d-byte %s key: %v", len(key), kv.Bucket(), err)
		}
	}
	now := time.Now().UnixMilli()
	roles, interests := bucket(bus.RoleClaimBucket, 0), bucket(bus.InterestBucket, 0)
	sessions, records := bucket(bus.SessionBucket, 5*time.Minute), bucket(bus.CIStateBucket, 0)
	put(roles, "reviewer", store.RoleClaim{HolderSessionID: "ses_live", ClaimedAt: now})
	put(interests, "ses_live", store.Interest{SessionID: "ses_live", MachineID: "startup-legacy", Topics: []string{contracts.LegacyAgentSubject("ses_live")}, UpdatedAt: now})
	// Written straight to the bucket as an earlier build's listener wrote it, serving port and
	// all: no registration carries a port since dispatch://INFRA-889, and this test is about
	// what a listener makes of the records it finds on its start.
	put(sessions, "ses_live", session.SessionEntry{Port: 1, MachineID: "startup-legacy", UpdatedAt: now})
	for _, kv := range []natsgo.KeyValue{roles, interests, sessions, records} {
		readable, unreadable := testnats.LegacyKeys(kv.Bucket(), "k")
		for _, key := range []string{readable, unreadable} {
			switch kv {
			case roles:
				put(kv, key, store.RoleClaim{HolderSessionID: "ses_gone", ClaimedAt: now})
			case interests:
				put(kv, key, store.Interest{SessionID: key, MachineID: "earlier", UpdatedAt: now})
			case sessions:
				put(kv, key, session.SessionEntry{Port: 2, MachineID: "earlier", UpdatedAt: now})
			default:
				put(kv, key, cistore.State{Owner: "acme", Repo: "widgets", Number: "7", SHA: strings.Repeat("c", 40)})
			}
		}
	}

	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), client.Conn.ConnectedUrl(), "startup-legacy", githubWebhookEnv...)
	listener.waitHealthy(t)
	request, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/v1/roles/reviewer", nil)
	if err != nil {
		t.Fatalf("role request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	if status, answer := do(t, request); status != http.StatusOK || !strings.Contains(answer, `"holder":"ses_live"`) {
		t.Fatalf("GET /v1/roles/reviewer beside the earlier listener's keys: status %d %q, want 200 naming ses_live\n%s", status, answer, listener.Output.String())
	}
}

// githubWebhookEnv mounts the listener's GitHub webhook route, the one route that uses the CI store.
var githubWebhookEnv = []string{"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=ci-route-secret", "ENVOY_REVIEWER_APP_ID=1"}

// seedDueCIRecord creates the CI bucket as `envoy-infra buckets` creates a deployment's
// (bus.CopiedBucketConfig at one copy), on a server the listener has not started on, so the
// harness's provisioning finds it there and leaves it as it is, and stores one commit of
// owner/repo#number at sha whose checks finished a minute ago and have not settled, so any
// summary loop reading the bucket settles it at its first pass after the record reaches its
// cache, on the next tick of the loop's grid. It returns the bucket and the record's key.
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

// ciChecksSubject is the settlement topic of seedDueCIRecord's commit.
var ciChecksSubject = contracts.GithubSubject("acme", "widgets", "pr.7.checks")

// ciSettlement is the stream's settlement of seedDueCIRecord's commit, and whether it holds one.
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

// A listener that mounts no GitHub webhook route receives no check webhook, so it has nothing to
// record in the CI bucket and leaves it alone: no watch (whose initial scan of every record, 62 MB
// in production, is what a listener reaching NATS over a relayed link cannot take), no summary loop
// (the listeners that receive GitHub webhooks settle every record), and a /healthz that calls the CI
// cache not applicable instead of waiting on it. Seeded with a record any summary loop would settle,
// it creates no consumer on the CI bucket's stream, publishes no settlement, and reports healthy.
func TestAListenerWithoutAGitHubRouteLeavesTheCIBucketAlone(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	kv, key := seedDueCIRecord(t, client, "acme", "widgets", "7", strings.Repeat("d", 40))

	listener := startListenerProcess(t, promptListenerBinary(t), client.Conn.ConnectedUrl(), "no-github-route")
	listener.waitHealthy(t)
	// The positive control, TestAListenerWithAGitHubRouteSettlesTheCIBucket, settles this seed on
	// its summary loop's first pass, in a listener of the same build. What proves the absence here
	// is the state the start left, read once the start is past the point where a listener with the
	// route starts that loop (Phase 6b2): it writes its legacy-subjects line just after
	// (startLegacySubjectsLog). A summary loop runs only over the CI store, and the start opened
	// none: it says so, no watch reads the bucket (its stream has no consumer), /healthz calls the
	// CI cache not applicable (the store it reads is the one the loop would run over), and nothing
	// settled or wrote the seed.
	listener.WaitForOutput(t, `"msg":"`+legacySubjectsLogLine+`"`)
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

// A listener that mounts the GitHub webhook route opens the CI store and runs the summary loop, so
// the record seedDueCIRecord leaves settles: the settlement reaches the stream and the record is
// marked settled. It is the positive control for the test above.
func TestAListenerWithAGitHubRouteSettlesTheCIBucket(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	kv, key := seedDueCIRecord(t, client, "acme", "widgets", "7", strings.Repeat("d", 40))

	listener := startListenerProcess(t, promptListenerBinary(t), client.Conn.ConnectedUrl(), "github-route", githubWebhookEnv...)
	listener.waitHealthy(t)
	settlement := testwait.Until(t, "a listener with the GitHub route to publish a settlement on "+ciChecksSubject, func() (*natsgo.RawStreamMsg, bool) {
		return ciSettlement(t, client)
	})
	// It settles within 15 s of turning healthy, read on the listener's own clock: from its record
	// of the durable's bind, which /healthz waits for, to its settlement's issued_at.
	var settled contracts.Envelope
	if err := json.Unmarshal(settlement.Data, &settled); err != nil {
		t.Fatalf("decode the settlement on %s: %v", ciChecksSubject, err)
	}
	var bound map[string]any
	testwait.Until(t, "the listener's record of its durable's bind", func() (string, bool) {
		bound = listenerJSONRecord(t, listener, "durable bound")
		return listener.Output.String(), bound != nil
	})
	stamp, _ := bound["time"].(string)
	boundAt, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatalf("the listener's durable bound record %v carries no time it stamped: %v", bound, err)
	}
	if after := time.UnixMilli(settled.IssuedAt).Sub(boundAt); after > 15*time.Second {
		t.Fatalf("a listener with the GitHub route published its settlement on %s %s after turning healthy, by its own clock, want within 15s\n%s", ciChecksSubject, after, listener.Output.String())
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

// A listener started with ENVOY_CI_VERIFY=on, a setting it no longer reads, warns once that it
// ignores the setting and settles a head from its webhooks alone. The head's one check suite
// completed naming one check run, and that run completed: the settlement follows the quiet period
// with no answer from Dispatch, which runs nowhere here.
func TestAListenerStartedWithENVOY_CI_VERIFYOnWarnsOnceAndSettlesWholeSuites(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	listener := startListenerProcess(t, promptListenerBinary(t), client.Conn.ConnectedUrl(), "ci-verify-ignored",
		ciLaneListenerEnv("ENVOY_CI_VERIFY=on", "ENVOY_CI_DEBOUNCE=200ms")...)
	listener.waitHealthy(t)

	sha := strings.Repeat("e", 40)
	suite := []byte(`{"action":"completed","check_suite":{"id":4242,"status":"completed","conclusion":"success",` +
		`"latest_check_runs_count":1,"updated_at":"2026-12-20T03:01:00Z","head_sha":"` + sha + `","app":{"id":15368},` +
		`"pull_requests":[{"number":7}]},"repository":{"name":"widgets","owner":{"login":"acme"}}}`)
	run := []byte(`{"action":"completed","check_run":{"id":424242,"name":"build","status":"completed","conclusion":"success",` +
		`"started_at":"2026-12-20T02:58:00Z","completed_at":"2026-12-20T03:00:00Z","head_sha":"` + sha + `",` +
		`"check_suite":{"id":4242},"app":{"id":15368},"pull_requests":[{"number":7}]},` +
		`"repository":{"name":"widgets","owner":{"login":"acme"}}}`)
	requireDelivered(t, listener, "check_suite", "delivery-ci-verify-ignored-suite", suite)
	requireDelivered(t, listener, "check_run", "delivery-ci-verify-ignored-run", run)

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

	var warnings int
	for line := range strings.SplitSeq(listener.Output.String(), "\n") {
		if strings.Contains(line, "ENVOY_CI_VERIFY is set and ignored") {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("the listener logged %d warnings naming ENVOY_CI_VERIFY, want exactly one:\n%s", warnings, listener.Output.String())
	}
}

// mustRequest builds an unauthenticated request.
func mustRequest(t *testing.T, method, url string) *http.Request {
	t.Helper()
	request, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	return request
}

// do sends request and returns its status and body.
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

// Two packages the listener calls into log two different ways, and both are load-bearing.
// internal/store's and internal/kvwatch's lines exist for the SRE to query a restart (the role
// restore and every cache's warm-up cost), so they go through the listener's own handler and
// arrive as JSON records with this machine's id. internal/bus's lines, and the stdlib log
// package's, must stay in Go's text format: the deployed CloudWatch metric filters for publish
// failures, webhook refusals and dropped stream subjects are space-delimited patterns anchored on
// that format's date and time prefix (defined in the deployment repository's listener infrastructure), so
// routing them into the JSON handler with slog.SetDefault stops three alarms without failing
// anything. This test holds both halves, so reintroducing that SetDefault reds it. Both halves
// also name the process (ENVOY_INSTANCE_ID): the JSON records in an instance field, the bus's text
// lines in their client name, with no word between the date and time and the message, since the
// text filters match by position. The listener mounts the GitHub route, so all three caches warm up.
func TestListenerLogsFromOtherPackagesKeepTheirHandlers(t *testing.T) {
	t.Parallel()
	const machineID = "logger-split"
	const instance = "logger-split-pod"
	server, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(client.Close)
	registry, err := store.Open(t.Context(), bustest.Fixture(client.Conn), store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the registry: %v", err)
	}
	if _, _, err := registry.SetRole("ses_"+machineID, machineID, "role-"+machineID, false); err != nil {
		t.Fatalf("claim a role for the restart to restore: %v", err)
	}
	registry.StopWatch()
	client.Close()

	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, machineID,
		append([]string{"ENVOY_INSTANCE_ID=" + instance}, githubWebhookEnv...)...)
	listener.waitHealthy(t)

	restored := listenerJSONRecord(t, listener, "restored role claims")
	if restored == nil {
		t.Fatalf("internal/store's role-restore line is not a JSON record in the listener's output:\n%s", listener.Output.String())
	}
	if restored["machine_id"] != machineID {
		t.Fatalf("the role-restore record's machine_id = %v, want %q; a query keyed on it cannot find this restart", restored["machine_id"], machineID)
	}
	if _, ok := restored["restored"].(float64); !ok {
		t.Fatalf("the role-restore record has no numeric restored field: %v", restored)
	}
	if _, ok := restored["delete_markers"].(float64); !ok {
		t.Fatalf("the role-restore record has no numeric delete_markers field: %v", restored)
	}
	// Every cache's warm-up line, which names what a restart spent before it served. The CI
	// cache's readiness is not on the healthy path, so its line can arrive just after.
	for _, cache := range []string{"interest registry", "session registry", "cistore"} {
		msg := cache + " cache warm-up"
		var warmUp map[string]any
		testwait.Until(t, "internal/kvwatch's "+strconv.Quote(msg)+" line as a JSON record in the listener's output", func() (string, bool) {
			warmUp = listenerJSONRecord(t, listener, msg)
			return listener.Output.String(), warmUp != nil
		})
		if warmUp["machine_id"] != machineID || warmUp["instance"] != instance {
			t.Fatalf("the %q record's machine_id, instance = %v, %v, want %q, %q", msg, warmUp["machine_id"], warmUp["instance"], machineID, instance)
		}
	}

	// internal/bus logs its connection lines through the default logger. Taking the server away is
	// how this test gets one to read.
	server.Stop(t)
	// The text line keeps its shape (date, time, then the message), since the deployed filters are
	// positional; the process is named there by its NATS client name. The poll waits for the main
	// client's own line: the listener's other clients log their disconnects too, and one of theirs
	// can come first.
	textLine := regexp.MustCompile(`(?m)^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} .*envoy nats disconnected`)
	instanceLine := regexp.MustCompile(`(?m)^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} INFO envoy nats disconnected name="envoy-listener ` + instance + `"`)
	testwait.Until(t, "the main client's disconnect line in Go's text format, date, time, message, naming the client envoy-listener "+instance+", after the server stopped", func() (string, bool) {
		output := listener.Output.String()
		if instanceLine.MatchString(output) {
			return "", true
		}
		if listenerJSONRecord(t, listener, "envoy nats disconnected") != nil {
			return "internal/bus's disconnect line is a JSON record: the default logger was replaced, and the deployed text metric filters for publish failures, webhook refusals and dropped stream subjects no longer match:\n" + output, false
		}
		if !textLine.MatchString(output) {
			return "no disconnect line in Go's text format:\n" + output, false
		}
		return "no disconnect line in Go's text format names the client envoy-listener " + instance + ":\n" + output, false
	})
}

// listenerJSONRecord is the first line of the listener's output that parses as a JSON object whose
// msg is name, or nil when no line does.
func listenerJSONRecord(t *testing.T, p *listenerProcess, name string) map[string]any {
	t.Helper()
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		if record["msg"] == name {
			return record
		}
	}
	return nil
}

// bucketGrant is the publish grant a NATS user needs to open a KV bucket, watch it and write it.
func bucketGrant(bucket string) []string {
	stream := "KV_" + bucket
	return []string{
		"$JS.API.STREAM.INFO." + stream,
		"$JS.API.STREAM.CREATE." + stream,
		"$JS.API.DIRECT.GET." + stream + ".>",
		"$JS.API.STREAM.MSG.GET." + stream,
		"$KV." + bucket + ".>",
		"$JS.API.CONSUMER.CREATE." + stream + ".>",
		"$JS.API.CONSUMER.DELETE." + stream + ".>",
		"$JS.FC." + stream + ".>",
	}
}

// grantBeforeKnownSessions is the grant of a listener whose hub's grant does not carry the
// known-session bucket: every bucket the listener opens (the legion_agents bucket, whose denied
// open would cost the start its own 10-second JetStream wait, and the spent-proof bucket every
// listener opens at start, included) except the known-session one.
func grantBeforeKnownSessions() []string {
	grant := append(listenerGrantBeforeSessionConsumers(), bucketGrant(bus.LegionAgentBucket)...)
	return append(grant, bucketGrant(bus.DPoPProofBucket)...)
}

// v1OpenWithoutTheBucket is how long after it began listening a listener whose NATS user may not
// open the known-session bucket may take to open /v1. Every caller through the port is refused
// 503 "service starting" until it does, and a listener runs this way on any hub whose grant does
// not carry the bucket, so the start must not wait the bucket out: a denied JetStream request is
// dropped rather than refused, so waiting it out costs the whole JetStream wait, 10 s on its own.
// A start opens /v1 about 2 s in, after one attempt's wait (session's knownBucketOpenWait), and
// 5.2 s in on a loaded machine; a bound under the 10 s wait fails every start that waits it out.
const v1OpenWithoutTheBucket = 9000

// A listener whose NATS user may not open the known-session bucket opens /v1 without waiting the
// bucket out, keeps running, and opens the bucket itself once the grant arrives - the order
// production applies them in - with no restart. The bucket is there before the listener starts, as
// `envoy-infra buckets` leaves it: the harness provisions the server while the user's grant
// carries everything, and the grant is then narrowed to the listener's before it starts.
func TestTheListenerOpensV1AndPicksUpTheBucketItMayNotOpenYet(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, ">")
	// The provisioning and the child take the seed from env; nothing reads this process's
	// environment for it.
	env := []string{"NATS_NKEY_SEED=" + seed}
	provisionListenerServer(t, grant.URL, env)
	grant.Grant(t, grantBeforeKnownSessions()...)
	// This build retries a grant refusal after 100 ms rather than ten minutes. The test waits
	// for the child to log that the bucket opened, not for the backoff to pass.
	listener := startListenerProcessAsIs(t, shortGrantBackoffListenerBinary(t), grant.URL, "test-machine", env...)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})

	listener.WaitForOutput(t, "envoy-listener /v1 open")
	record := listenerJSONRecord(t, listener, "envoy-listener /v1 open")
	if record == nil {
		t.Fatalf("the listener logged no JSON record for its /v1 open:\n%s", listener.Output.String())
	}
	opened, ok := record["since_listening_ms"].(float64)
	if !ok {
		t.Fatalf("the /v1 open record %v carries no since_listening_ms", record)
	}
	if opened > v1OpenWithoutTheBucket {
		t.Fatalf("/v1 opened %.0f ms after this listener began listening, want within %d: every caller is refused 503 service starting until it does",
			opened, v1OpenWithoutTheBucket)
	}
	t.Logf("/v1 opened %.0f ms after the listener began listening, over a bucket its user may not open", opened)
	if !strings.Contains(listener.Output.String(), bus.KnownSessionBucket) {
		t.Fatalf("the listener never named the bucket it could not open, so this test proved nothing about it:\n%s", listener.Output.String())
	}

	grant.Grant(t, append(grantBeforeKnownSessions(), bucketGrant(bus.KnownSessionBucket)...)...)
	listener.WaitForOutput(t, "the known-session bucket is open")
}

func TestTheListenerServesWithoutTheTaskBucketsReads(t *testing.T) {
	t.Parallel()
	const machineID, sessionID = "no-task-reads", "ses_no_task_reads"
	grant := testnats.ListenerGrant(t, machineID)
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	bustest.ProvisionURL(t, granted.AdminURL, 1)
	// The child takes its seed in its own environment; nothing in this process reads it.
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), granted.URL(), machineID, "NATS_NKEY_SEED="+seed)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.waitHealthy(t)

	standIn := startSessionStandIn(t, granted.AdminURL, sessionID, answerDone)
	postListener(t, listener.port, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
	admin := testnats.Connect(t, granted.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream as the admin: %v", err)
	}
	subject := contracts.LegacyAgentSubject(sessionID)
	item := listenerTestEnvelope(subject, "no-task-reads")
	if _, err := js.Publish(subject, marshalListenerEnvelope(t, item), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store a message for the session: %v", err)
	}
	requireFrames(t, standIn.receive(t, 1), item)
	listener.waitHealthy(t)
	if output := listener.Output.String(); strings.Contains(strings.ToLower(output), "permissions violation") {
		t.Fatalf("the server refused the listener a subject:\n%s", output)
	}
}
