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
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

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

	status, answer = do(t, mustRequest(t, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/healthz"))
	if status != http.StatusOK || !strings.Contains(answer, `"status":"starting"`) {
		t.Fatalf("/healthz while another task holds the durable: status %d %q, want 200 starting", status, answer)
	}

	old.Close()
	listener.waitHealthy(t)
	listener.WaitForOutput(t, "durable bound")
}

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
	ofEvents := func(ids map[string]bool) func(map[string]any) bool {
		return func(record map[string]any) bool {
			id, _ := record["event_id"].(string)
			return ids[id]
		}
	}
	forwardsOf := func(p *listenerProcess, events map[string]bool) int {
		t.Helper()
		match := ofEvents(events)
		if failed := countRecords(p, "listener role forward failed", match); failed > 0 {
			t.Fatalf("a task logged %d failed role forwards of the messages it counts", failed)
		}
		return countRecords(p, "listener role forwarded", match)
	}
	echoes := 0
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
	ctx := testwait.Context(t)
	settled := func() {
		t.Helper()
		echoEach()
		for _, p := range tasks {
			url := "http://127.0.0.1:" + strconv.Itoa(p.port) + "/metrics"
			last := "no scrape was answered"
			testwait.Until(t, "the task on port "+strconv.Itoa(p.port)+" to hold no role forward without its outcome", func() (string, bool) {
				status, scrape, gaveUp := doInWait(t, mustRequest(t, http.MethodGet, url).WithContext(ctx))
				if gaveUp != nil {
					return last + "; the next scrape had no answer by the give-up: " + gaveUp.Error(), false
				}
				for line := range strings.SplitSeq(scrape, "\n") {
					if strings.HasPrefix(line, "envoy_role_forwards_outstanding ") {
						last = line
						return line, status == http.StatusOK && line == "envoy_role_forwards_outstanding 0"
					}
				}
				last = "status " + strconv.Itoa(status) + " with no envoy_role_forwards_outstanding sample"
				return last, false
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
	byOld, byReplacement := forwardsOf(old, published), forwardsOf(replacement, published)
	if byOld+byReplacement != messages {
		t.Fatalf("the two tasks logged %d + %d role forwards, want %d in all: each forward past them is a frame past the %d published that the holder receives", byOld, byReplacement, messages, messages)
	}
	if byOld == 0 || byReplacement == 0 {
		t.Fatalf("the old task forwarded %d and the replacement %d of %d: the replacement's role lane is not a member of the machine's queue group before its durable binds", byOld, byReplacement, messages)
	}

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

func callListener(t *testing.T, port int, method, path, body string) (int, string) {
	t.Helper()
	ctx, cancel := callContext(t)
	defer cancel()
	return callListenerWithinTest(t, ctx, port, method, path, body)
}

func callListenerInWait(t *testing.T, port int, method, path, body string) (int, string, error) {
	t.Helper()
	ctx, cancel := callContext(t)
	defer cancel()
	return doInWait(t, listenerRequest(t, ctx, port, method, path, body))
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

func TestAListenerWithoutAGitHubRouteLeavesTheCIBucketAlone(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	kv, key := seedDueCIRecord(t, client, "acme", "widgets", "7", strings.Repeat("d", 40))

	listener := startListenerProcess(t, promptListenerBinary(t), client.Conn.ConnectedUrl(), "no-github-route")
	listener.waitHealthy(t)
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

// If this test fails because it is brittle, delete it.
func TestAListenerWithAGitHubRouteSettlesTheCIBucket(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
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
	client := setupTestNATS(t)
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

func doInWait(t *testing.T, request *http.Request) (int, string, error) {
	t.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		if testwait.PastGiveUp(request.Context()) {
			return 0, "", err
		}
		t.Fatalf("%s %s: %v", request.Method, request.URL.Path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		if testwait.PastGiveUp(request.Context()) {
			return 0, "", err
		}
		t.Fatalf("%s %s: read the answer: %v", request.Method, request.URL.Path, err)
	}
	return response.StatusCode, string(answer), nil
}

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
	t.Cleanup(registry.StopWatch)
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

	server.Stop(t)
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

func listenerJSONRecord(t *testing.T, p *listenerProcess, name string) map[string]any {
	t.Helper()
	record, _ := jsonRecordLine(p.Output.String(), name)
	return record
}

func jsonRecordLine(output, name string) (map[string]any, int) {
	index := 0
	for line := range strings.SplitSeq(output, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == name {
			return record, index
		}
		index++
	}
	return nil, -1
}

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

func grantBeforeKnownSessions() []string {
	grant := append(listenerGrantBeforeSessionConsumers(), bucketGrant(bus.LegionAgentBucket)...)
	return append(grant, bucketGrant(bus.DPoPProofBucket)...)
}

// If this test fails because it is brittle, delete it.
func TestTheListenerOpensV1AndPicksUpTheBucketItMayNotOpenYet(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, ">")
	env := []string{"NATS_NKEY_SEED=" + seed}
	listenertest.Provision(t, grant.URL, env)
	grant.Grant(t, grantBeforeKnownSessions()...)
	// The forcing of control 274: the child reaches its granted server only through a proxy that
	// adds 400 ms to each round trip, as a loaded run or a remote hub adds to the start's requests.
	proxy := testnats.StartProxy(t, grant.URL, testnats.ProxyLatency(400*time.Millisecond))
	t.Log("FORCED 274")
	listener := startListenerProcessAsIs(t, shortGrantHeldRequestWaitListenerBinary(t), proxy.URL(), "test-machine", env...)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})

	listener.WaitForOutput(t, "envoy-listener /v1 open")
	output := listener.Output.String()
	record, openedAt := jsonRecordLine(output, "envoy-listener /v1 open")
	if record == nil {
		t.Fatalf("the listener logged no JSON record for its /v1 open:\n%s", output)
	}
	opened, ok := record["since_listening_ms"].(float64)
	if !ok {
		t.Fatalf("the /v1 open record %v carries no since_listening_ms", record)
	}
	t.Logf("/v1 opened %.0f ms after the listener began listening, over a bucket its user may not open", opened)
	warned, warnedAt := jsonRecordLine(output, knownBucketNotOpenLine)
	if warned == nil || warnedAt > openedAt {
		t.Fatalf("the listener's output holds no %q record before its /v1 open record, so this test proved nothing about the bucket:\n%s", knownBucketNotOpenLine, output)
	}
	if warned["bucket"] != bus.KnownSessionBucket {
		t.Fatalf("the start's WARN %v names the bucket %v, want %q", warned, warned["bucket"], bus.KnownSessionBucket)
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
