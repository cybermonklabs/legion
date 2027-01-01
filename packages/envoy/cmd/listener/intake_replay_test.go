package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/reader"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/mergestate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
	"github.com/nats-io/nats.go"
)

const (
	intakeRotatedSecret = "listener-intake-new-secret"
	intakeReplayApp     = "901"
	intakeSlackBody     = `{"type":"event_callback","event_id":"EvReplay","team_id":"T01234567","event":{"type":"app_mention","channel":"C01234567","user":"U01234567","text":"queued mention","ts":"1700000000.000100","thread_ts":"1700000000.000001"}}`
	intakeSlackTopic    = "notifications.slack.T01234567.C01234567.mention"
)

func withIntakeReplayQueues(t *testing.T, test func(*testing.T, *queuetest.Fixture, *clocktest.Fake)) {
	t.Helper()
	for _, provider := range []string{"PubSub", "SQS"} {
		t.Run(provider, func(t *testing.T) {
			t.Parallel()
			stamp := clocktest.New(time.Now())
			var fixture *queuetest.Fixture
			if provider == "PubSub" {
				fixture = queuetest.NewPubSub(t, nil)
			} else {
				fixture = queuetest.NewSQS(t, stamp.Now, nil)
			}
			test(t, fixture, stamp)
		})
	}
}

func openIntakeReplayRoutes(t *testing.T, gate *startingGate, client *bus.Client, publisher webhook.Publisher, lane webhook.CILane, ci *cistore.Store, merge webhook.MergeStateObserver, stamp *clocktest.Fake, secret string, opts ...webhook.GitHubOption) {
	t.Helper()
	guard := openIntakeRepeatGuard(testwait.Context(t), client, 1, gate.logger.Slog())
	hooks := webhookRoutes(&webhook.WebhookConfig{
		GitHub:     &webhook.GitHubWebhook{Secret: secret, MergeWindowAppID: intakeReplayApp},
		Slack:      &webhook.SlackWebhook{Secret: secret},
		BodyBudget: bodybudget.DefaultBodyBudget,
	}, nil, nil, nil, webhook.WithSlackClock(stamp), webhook.WithSlackAnswerClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	openWebhooks(gate, hooks, publisher, lane, ci, merge, nil, guard, opts...)
}

func startIntakeReplay(t *testing.T, gate *startingGate, stamp *clocktest.Fake, secret string, ci, other, failed queue.Queue) func() {
	t.Helper()
	return startIntakeReplayWithCI(t, gate, stamp, secret, reader.Lane{Queue: ci, InHand: 1}, other, failed)
}

func startIntakeReplayWithCI(t *testing.T, gate *startingGate, stamp *clocktest.Fake, secret string, ci reader.Lane, other, failed queue.Queue) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := make(chan struct{})
	go func() {
		defer close(done)
		reader.New(reader.Config{
			Handler: gate, Clock: clocktest.WithNow(clock.Real(), stamp.Now),
			GitHubSecret: secret, SlackSecret: secret,
			CI: ci, Other: reader.Lane{Queue: other, InHand: 1}, Failed: failed,
		}).Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "intake reader to stop", done)
	})
	return func() {
		cancel()
		testwait.Receive(t, "intake reader to stop", done)
	}
}

type intakeReplayQueue struct {
	queue.Queue
	settled chan intakeReplaySettlement
	batches chan int
}

type intakeReplaySettlement struct {
	id        string
	confirmed bool
	err       error
}

func watchIntakeReplayQueue(q queue.Queue) *intakeReplayQueue {
	return &intakeReplayQueue{Queue: q, settled: make(chan intakeReplaySettlement, 16)}
}

func (q *intakeReplayQueue) Take(ctx context.Context, most int) ([]queue.Taken, error) {
	items, err := q.Queue.Take(ctx, most)
	for i, item := range items {
		items[i] = intakeReplayTaken{Taken: item, settled: q.settled}
	}
	if q.batches != nil && len(items) > 0 {
		select {
		case q.batches <- len(items):
		default:
		}
	}
	return items, err
}

type intakeReplayTaken struct {
	queue.Taken
	settled chan<- intakeReplaySettlement
}

func (d intakeReplayTaken) Confirm(ctx context.Context) error {
	err := d.Taken.Confirm(ctx)
	d.settled <- intakeReplaySettlement{d.Message().Attributes["id"], true, err}
	return err
}

func (d intakeReplayTaken) GiveBack(ctx context.Context, after time.Duration) error {
	err := d.Taken.GiveBack(ctx, after)
	d.settled <- intakeReplaySettlement{d.Message().Attributes["id"], false, err}
	return err
}

func (q *intakeReplayQueue) confirm(t *testing.T, ids ...string) {
	t.Helper()
	pending := make(map[string]bool, len(ids))
	for _, id := range ids {
		pending[id] = true
	}
	for len(pending) != 0 {
		got := testwait.Receive(t, "queue settlements", q.settled)
		if !pending[got.id] || !got.confirmed || got.err != nil {
			t.Fatalf("queue settlement = %+v, want confirmation of one of %v", got, pending)
		}
		delete(pending, got.id)
	}
}

func intakeGitHub(event, id, body string, at time.Time) delivery.Stored {
	return delivery.Stored{Route: delivery.GitHub, Header: http.Header{
		"X-Github-Event": {event}, "X-Github-Delivery": {id},
	}, Body: []byte(body), Received: at}
}

func putIntakeReplay(t *testing.T, q queue.Queue, stored delivery.Stored) {
	t.Helper()
	if err := q.Put(testwait.Context(t), stored.Message()); err != nil {
		t.Fatalf("queue %s: %v", stored.ID(), err)
	}
}

func postIntakeReplay(ctx context.Context, server *httptest.Server, stored delivery.Stored, secret string, at time.Time) (int, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/webhook/"+string(stored.Route), strings.NewReader(string(stored.Body)))
	if err != nil {
		return 0, nil, err
	}
	if stored.Header != nil {
		request.Header = stored.Header.Clone()
	}
	if stored.Route == delivery.GitHub {
		request.Header.Set("X-Hub-Signature-256", "sha256="+hmacHex(secret, string(stored.Body)))
	} else {
		stamp := strconv.FormatInt(at.Unix(), 10)
		request.Header.Set("X-Slack-Request-Timestamp", stamp)
		request.Header.Set("X-Slack-Signature", "v0="+hmacHex(secret, "v0:", stamp, ":", string(stored.Body)))
	}
	response, err := server.Client().Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

func wantIntakeHTTP(t *testing.T, server *httptest.Server, stored delivery.Stored, secret string, at time.Time, want int) {
	t.Helper()
	got, body, err := postIntakeReplay(testwait.Context(t), server, stored, secret, at)
	if got != want || err != nil {
		t.Fatalf("HTTP delivery %s = %d %q (%v), want %d", stored.ID(), got, body, err, want)
	}
}

func openIntakeReplayCI(t *testing.T, client *bus.Client) *cistore.Store {
	t.Helper()
	if _, err := client.JS().CreateKeyValue(&nats.KeyValueConfig{
		Bucket: bus.CIStateBucket, Storage: nats.FileStorage, Replicas: 1, TTL: bus.CIStateBucketMaxAge,
	}); err != nil {
		t.Fatal(err)
	}
	ci, err := cistore.Open(testwait.Context(t), client.Conn, logging.NewWithWriter("test", io.Discard), cistore.WithReplicas(1), cistore.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ci.StopWatch)
	return ci
}

func readIntakeReplayCI(t *testing.T, client *bus.Client, key string) cistore.State {
	t.Helper()
	bucket, err := client.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := bucket.Get(key)
	if err != nil {
		t.Fatalf("read CI record %s: %v", key, err)
	}
	var state cistore.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		t.Fatal(err)
	}
	return state
}

type intakeEnvelope struct {
	Topic, Payload, MsgID, SourceID string
}

func readIntakeEnvelopes(t *testing.T, js nats.JetStreamContext, stream string) map[string]intakeEnvelope {
	t.Helper()
	result := map[string]intakeEnvelope{}
	for _, raw := range streamMessages(t, js, stream) {
		var item contracts.Envelope
		if err := json.Unmarshal(raw.Data, &item); err != nil {
			t.Fatal(err)
		}
		if item.Topic != raw.Subject {
			t.Fatalf("envelope topic %q differs from subject %q", item.Topic, raw.Subject)
		}
		id := raw.Header.Get(nats.MsgIdHdr)
		if _, exists := result[id]; id == "" || exists {
			t.Fatalf("empty or repeated message ID %q on %s", id, raw.Subject)
		}
		result[id] = intakeEnvelope{item.Topic, item.Payload, id, item.SourceEventID}
	}
	return result
}

func TestIntakeReplayPreservesWebhookEnvelopesAfterSecretRotation(t *testing.T) {
	t.Parallel()
	withIntakeReplayQueues(t, func(t *testing.T, fixture *queuetest.Fixture, stamp *clocktest.Fake) {
		const owner = "scrubbed-login-2"
		ctx := testwait.Context(t)
		logger := logging.NewWithWriter("test", io.Discard)
		gate := newStartingGate("webhook", logger)
		server := httptest.NewServer(gate)
		t.Cleanup(server.Close)
		ciWriter, ciQueue := fixture.Queue(t, "ci")
		otherWriter, otherQueue := fixture.Queue(t, "other")
		failed, _ := fixture.Queue(t, "failed")
		ciTaken, otherTaken := watchIntakeReplayQueue(ciQueue), watchIntakeReplayQueue(otherQueue)
		start := stamp.Now()
		pushBody := strings.TrimSuffix(string(recordedDelivery(t, "push")), "}") + `,"padding":"` + strings.Repeat("z", 12<<20) + `"}`
		push := intakeGitHub("push", "replay-push", pushBody, start)
		review := intakeGitHub("pull_request_review_comment", "replay-review", string(recordedDelivery(t, "pull_request_review_comment-created")), start)
		check := intakeGitHub("check_run", "replay-check", string(recordedDelivery(t, "check_run-completed")), start)
		const jobID = "10dc29af-4aa0-4c49-aaa4-e9856ae38605"
		job := intakeGitHub("workflow_job", jobID, string(recordedDelivery(t, "workflow_job-completed")), start)
		policy := intakeGitHub("repository_ruleset", "replay-policy", `{"action":"edited","repository":{"full_name":"acme/widgets"},"repository_ruleset":{"id":7,"target":"branch","updated_at":"2026-12-29T00:00:00Z"}}`, start)
		policy.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		policy.Header.Set("X-GitHub-Hook-Installation-Target-ID", intakeReplayApp)
		slack := delivery.Stored{Route: delivery.Slack, Body: []byte(intakeSlackBody), Received: start}
		const sha = "ec26c3e57ca3a959ca5aad62de7213c562f8c821"
		key := cistore.Key(owner, "Hello-World", "2", sha)
		open := func(secret string) *bus.Client {
			_, url := testnats.Start(t)
			client := connectWebhookBus(t, url)
			if _, err := client.JS().AddStream(&nats.StreamConfig{Name: ciLaneStreamName, Subjects: []string{ciLaneSubjects}}, nats.Context(ctx)); err != nil {
				t.Fatal(err)
			}
			openIntakeReplayRoutes(t, gate, client, client, client, openIntakeReplayCI(t, client), nil, stamp, secret)
			return client
		}
		direct := open(webhookSecret)
		for _, stored := range []delivery.Stored{push, review, check, job, policy, slack} {
			wantIntakeHTTP(t, server, stored, webhookSecret, start, http.StatusOK)
		}
		for _, stored := range []delivery.Stored{push, review, policy, slack} {
			putIntakeReplay(t, otherWriter, stored)
		}
		for _, stored := range []delivery.Stored{check, job} {
			putIntakeReplay(t, ciWriter, stored)
		}

		stamp.Advance(20 * time.Minute)
		replayed := open(intakeRotatedSecret)
		wantIntakeHTTP(t, server, push, webhookSecret, start, http.StatusUnauthorized)
		wantIntakeHTTP(t, server, slack, intakeRotatedSecret, start, http.StatusUnauthorized)
		wantIntakeHTTP(t, server, slack, webhookSecret, stamp.Now(), http.StatusUnauthorized)
		startIntakeReplay(t, gate, stamp, intakeRotatedSecret, ciTaken, otherTaken, failed)
		otherTaken.confirm(t, "replay-push", "replay-review", "replay-policy", "EvReplay")
		ciTaken.confirm(t, "replay-check", jobID)

		notifications := compareIntakeReplayEnvelopes(t, direct, replayed, bus.Stream)
		ciEvents := compareIntakeReplayEnvelopes(t, direct, replayed, ciLaneStreamName)
		for _, want := range []struct {
			subject, id, fragment string
		}{
			{"notifications.github.scrubbed-login-1.Hello-World.push.tag.simple-tag", "github.replay-push:notifications.github.scrubbed-login-1.Hello-World.push.tag.simple-tag", `"ref":"refs/tags/simple-tag"`},
			{"notifications.github.scrubbed-login-1.Hello-World.pr.2.comment", "github.replay-review:notifications.github.scrubbed-login-1.Hello-World.pr.2.comment", "Maybe you should use more emoji on this line."},
			{"notifications.github.acme.widgets.readiness", "github.replay-policy:notifications.github.acme.widgets.readiness", `"ruleset_id":"7"`},
			{intakeSlackTopic, "slack.EvReplay:" + intakeSlackTopic, `"text":"queued mention"`},
		} {
			got := notifications[want.id]
			if got.Topic != want.subject || !strings.Contains(got.Payload, want.fragment) {
				t.Errorf("stored envelope %s = %.700v, want %s and %q", want.id, got, want.subject, want.fragment)
			}
		}
		const jobTopic = "notifications.ci.scrubbed-login-2.Hello-World.workflow_job"
		gotJob := ciEvents[jobID]
		if gotJob.Topic != jobTopic || gotJob.SourceID != jobID || gotJob.Payload != string(job.Body) {
			t.Errorf("workflow_job on CI stream = %.700v, want original body on %s with message ID %s", gotJob, jobTopic, jobID)
		}
		wantCheck := readIntakeReplayCI(t, direct, key).Checks["Octocoders-linter"]
		gotCheck := readIntakeReplayCI(t, replayed, key).Checks["Octocoders-linter"]
		if gotCheck != wantCheck || gotCheck.Status != "completed" || gotCheck.Conclusion != "success" || gotCheck.CheckRunID != 1000001 {
			t.Errorf("queued check = %+v, HTTP check = %+v, want the recorded completed run 1000001", gotCheck, wantCheck)
		}
	})
}

func compareIntakeReplayEnvelopes(t *testing.T, direct, replayed *bus.Client, stream string) map[string]intakeEnvelope {
	t.Helper()
	want, got := readIntakeEnvelopes(t, direct.JS(), stream), readIntakeEnvelopes(t, replayed.JS(), stream)
	if len(got) != len(want) {
		t.Errorf("%s: queue published %d envelopes, HTTP published %d", stream, len(got), len(want))
	}
	for id, original := range want {
		if got[id] != original {
			t.Errorf("%s message %s: queue = %.700v, HTTP = %.700v", stream, id, got[id], original)
		}
	}
	return got
}

type intakeReplayPublisher struct {
	*bus.Client
	holdID  string
	entered chan error
	release chan struct{}
	writes  atomic.Int32
}

func (p *intakeReplayPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
	count := p.writes.Add(1)
	err := p.Client.PublishEachWithin(ctx, item, published)
	if item.SourceEventID == p.holdID && count == 1 {
		p.entered <- err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.release:
		}
	}
	return err
}

func TestIntakeReplaySharesRepeatGuardWithConcurrentHTTP(t *testing.T) {
	t.Parallel()
	withIntakeReplayQueues(t, func(t *testing.T, fixture *queuetest.Fixture, stamp *clocktest.Fake) {
		ctx := testwait.Context(t)
		client := connectWebhookBus(t, testnats.URL(t))
		gate := newStartingGate("webhook", logging.NewWithWriter("test", io.Discard))
		server := httptest.NewServer(gate)
		t.Cleanup(server.Close)
		writer, work := fixture.Queue(t, "other")
		failed, _ := fixture.Queue(t, "failed")
		taken := watchIntakeReplayQueue(work)
		push := intakeGitHub("push", "concurrent-push", string(recordedDelivery(t, "push")), stamp.Now())
		publisher := &intakeReplayPublisher{Client: client, holdID: "concurrent-push", entered: make(chan error, 1), release: make(chan struct{})}
		openIntakeReplayRoutes(t, gate, client, publisher, nil, nil, nil, stamp, webhookSecret)
		startIntakeReplay(t, gate, stamp, webhookSecret, nil, taken, failed)
		putIntakeReplay(t, writer, push)
		if err := testwait.Receive(t, "the queued push's first NATS publication", publisher.entered); err != nil {
			t.Fatal(err)
		}
		answers := make(chan error, 2)
		for range 2 {
			go func() {
				status, body, err := postIntakeReplay(ctx, server, push, webhookSecret, stamp.Now())
				var refusal listenerwire.APIError
				if status != http.StatusServiceUnavailable || err != nil || json.Unmarshal(body, &refusal) != nil ||
					refusal.Error == "" || refusal.Code != listenerwire.CodeMaybeStored {
					answers <- fmt.Errorf("concurrent HTTP answer = %d %q (%v), want 503 with the in-progress code", status, body, err)
					return
				}
				answers <- nil
			}()
		}
		for range 2 {
			if err := testwait.Receive(t, "concurrent HTTP duplicate answer", answers); err != nil {
				t.Error(err)
			}
		}
		close(publisher.release)
		taken.confirm(t, "concurrent-push")
		wantIntakeHTTP(t, server, push, webhookSecret, stamp.Now(), http.StatusOK)
		putIntakeReplay(t, writer, push)
		taken.confirm(t, "concurrent-push")
		if count := publisher.writes.Load(); count != 1 {
			t.Errorf("push made %d publish attempts, want exactly one across both ingress paths", count)
		}
		if messages := streamMessages(t, client.JS(), bus.Stream); len(messages) != 1 {
			t.Errorf("push left %d stored notifications, want exactly one", len(messages))
		}
	})
}

type intakeReplayCopyPublisher struct {
	*bus.Client
	entered chan error
	release chan struct{}
	writes  atomic.Int32
}

func (p *intakeReplayCopyPublisher) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, id string, published func(string, bool, bool, int)) (uint64, error) {
	if stream != topology.CICopiesStream || p.writes.Add(1) != 1 {
		return p.Client.PublishStoredEachWithin(ctx, item, stream, id, published)
	}
	seq, err := p.Client.PublishStoredEachWithin(ctx, item, stream, id, published)
	p.entered <- err
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-p.release:
		return seq, err
	}
}

func TestIntakeReplayConcurrentCheckRunCopiesPublishOnce(t *testing.T) {
	t.Parallel()
	stamp := clocktest.New(time.Now())
	fixture := queuetest.NewPubSub(t, nil)
	writer, work := fixture.Queue(t, "ci")
	failed, _ := fixture.Queue(t, "failed")
	taken := watchIntakeReplayQueue(work)
	taken.batches = make(chan int, 1)

	client := connectWebhookBus(t, testnats.URL(t))
	for _, config := range []nats.StreamConfig{
		{Name: topology.CICopiesStream, Subjects: []string{topology.CICopiesSubjects}},
		{Name: topology.CIReceiptsStream, Subjects: []string{topology.CIReceiptsSubjects}},
	} {
		if _, err := client.JS().AddStream(&config, nats.Context(testwait.Context(t))); err != nil {
			t.Fatal(err)
		}
	}
	logger := logging.NewWithWriter("test", io.Discard)
	var epoch ciCopyEpoch
	epoch.logger = logger
	if err := epoch.bind(testwait.Context(t), client.Conn); err != nil {
		t.Fatal(err)
	}
	publisher := &intakeReplayCopyPublisher{Client: client, entered: make(chan error, 1), release: make(chan struct{})}
	gate := newStartingGate("webhook", logger)
	openIntakeReplayRoutes(t, gate, client, publisher, nil, openIntakeReplayCI(t, client), nil, stamp, webhookSecret,
		webhook.WithCICopies(true, epoch.Load, epoch.Read))

	check := intakeGitHub("check_run", "concurrent-check-run", string(recordedDelivery(t, "check_run-completed")), stamp.Now())
	putIntakeReplay(t, writer, check)
	putIntakeReplay(t, writer, check)
	stop := startIntakeReplayWithCI(t, gate, stamp, webhookSecret, reader.Lane{Queue: taken, InHand: 2}, nil, failed)
	if n := testwait.Receive(t, "the first Pub/Sub pull", taken.batches); n != 2 {
		t.Fatalf("first Pub/Sub pull took %d messages, want both copies in hand in the same response", n)
	}
	if err := testwait.Receive(t, "the first CI copy to store while holding its claim", publisher.entered); err != nil {
		t.Fatal(err)
	}
	active := testwait.Receive(t, "the second copy's settlement during the first claim", taken.settled)
	if active != (intakeReplaySettlement{id: check.ID()}) || publisher.writes.Load() != 1 {
		t.Fatalf("second copy during the first claim settled as %+v after %d publish attempts, want give-back and just the first copy's attempt", active, publisher.writes.Load())
	}
	close(publisher.release)
	taken.confirm(t, check.ID())
	taken.confirm(t, check.ID())
	stop()
	if writes := publisher.writes.Load(); writes != 1 {
		t.Errorf("the two queue copies made %d CI publication attempts, want one", writes)
	}
	for _, stream := range []string{topology.CICopiesStream, topology.CIReceiptsStream} {
		if n := len(streamMessages(t, client.JS(), stream)); n != 1 {
			t.Errorf("%s has %d messages, want one", stream, n)
		}
	}
}

func TestIntakeReplaySkipsSlackResendAnHourLaterAcrossRotation(t *testing.T) {
	t.Parallel()
	withIntakeReplayQueues(t, func(t *testing.T, fixture *queuetest.Fixture, stamp *clocktest.Fake) {
		url := testnats.URL(t)
		client := connectWebhookBus(t, url)
		gate := newStartingGate("webhook", logging.NewWithWriter("test", io.Discard))
		server := httptest.NewServer(gate)
		t.Cleanup(server.Close)
		writer, work := fixture.Queue(t, "other")
		taken := watchIntakeReplayQueue(work)
		failed, _ := fixture.Queue(t, "failed")
		slack := delivery.Stored{Route: delivery.Slack, Body: []byte(intakeSlackBody), Received: stamp.Now()}
		openIntakeReplayRoutes(t, gate, client, client, nil, nil, nil, stamp, webhookSecret)
		wantIntakeHTTP(t, server, slack, webhookSecret, stamp.Now(), http.StatusOK)
		putIntakeReplay(t, writer, slack)

		stamp.Advance(time.Hour)
		rotated := connectWebhookBus(t, url)
		publisher := &intakeReplayPublisher{Client: rotated}
		openIntakeReplayRoutes(t, gate, rotated, publisher, nil, nil, nil, stamp, intakeRotatedSecret)
		wantIntakeHTTP(t, server, slack, intakeRotatedSecret, stamp.Now(), http.StatusOK)
		startIntakeReplay(t, gate, stamp, intakeRotatedSecret, nil, taken, failed)
		taken.confirm(t, "EvReplay")
		stamp.Advance(70 * time.Hour)
		wantIntakeHTTP(t, server, slack, intakeRotatedSecret, stamp.Now(), http.StatusOK)
		putIntakeReplay(t, writer, slack)
		taken.confirm(t, "EvReplay")
		if count := publisher.writes.Load(); count != 0 {
			t.Errorf("Slack resends tried to publish %d notifications after rotation, want zero", count)
		}
		if messages := streamMessages(t, rotated.JS(), bus.Stream); len(messages) != 2 {
			t.Errorf("Slack mention left %d notifications, want its channel and thread notifications only", len(messages))
		}
	})
}

func TestIntakeReplayRestartsAfterFirstHandlerWrite(t *testing.T) {
	t.Parallel()
	withIntakeReplayQueues(t, func(t *testing.T, fixture *queuetest.Fixture, stamp *clocktest.Fake) {
		url := testnats.URL(t)
		client := connectWebhookBus(t, url)
		logger := logging.NewWithWriter("test", io.Discard)
		writer, work := fixture.Queue(t, "other")
		failed, _ := fixture.Queue(t, "failed")
		taken := watchIntakeReplayQueue(work)
		const eventID = "EvPartial"
		const thread = "notifications.slack.T01234567.C01234567.thread.1700000000_000001.mention"
		mention := delivery.Stored{Route: delivery.Slack, Body: []byte(strings.Replace(intakeSlackBody, "EvReplay", eventID, 1)), Received: stamp.Now()}
		publisher := &intakeReplayPublisher{Client: client, holdID: eventID, entered: make(chan error, 1)}
		first := newStartingGate("webhook", logger)
		openIntakeReplayRoutes(t, first, client, publisher, nil, nil, nil, stamp, webhookSecret)
		stop := startIntakeReplay(t, first, stamp, webhookSecret, nil, taken, failed)
		putIntakeReplay(t, writer, mention)
		select {
		case got := <-taken.settled:
			t.Fatalf("settlement before the first handler write = %+v", got)
		case err := <-publisher.entered:
			if err != nil {
				t.Fatal(err)
			}
		case <-testwait.Context(t).Done():
			t.Fatal("the first JetStream write did not finish")
		}
		select {
		case got := <-taken.settled:
			t.Fatalf("settlement while the handler still holds its first write = %+v", got)
		default:
		}
		written := streamMessages(t, client.JS(), bus.Stream)
		if len(written) != 1 || written[0].Subject != thread {
			t.Fatalf("the first handler wrote %d messages, want only the Slack thread %s", len(written), thread)
		}
		stop()
		if got := testwait.Receive(t, "the interrupted lease's settlement", taken.settled); got.id != eventID || got.confirmed || got.err != nil {
			t.Fatalf("interrupted lease = %+v, want the delivery returned to its queue", got)
		}
		client.Close()

		stamp.Advance(time.Hour)
		restarted := connectWebhookBus(t, url)
		second := newStartingGate("webhook", logger)
		openIntakeReplayRoutes(t, second, restarted, restarted, nil, nil, nil, stamp, intakeRotatedSecret)
		startIntakeReplay(t, second, stamp, intakeRotatedSecret, nil, taken, failed)
		taken.confirm(t, eventID)
		messages := streamMessages(t, restarted.JS(), bus.Stream)
		if len(messages) != 2 || messages[0].Sequence != written[0].Sequence || messages[0].Subject != thread || messages[1].Subject != intakeSlackTopic {
			t.Fatalf("after restart the stream holds %d messages, want the original Slack thread followed by one channel mention", len(messages))
		}
		for _, message := range messages {
			want := "slack." + eventID + ":" + message.Subject
			if got := message.Header.Get(nats.MsgIdHdr); got != want {
				t.Errorf("message on %s used ID %q, want %q", message.Subject, got, want)
			}
		}
	})
}

func TestIntakeReplayRetriesPushUntilMergeStateIsOpen(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	stamp := clocktest.New(time.Now())
	fixture := queuetest.NewSQS(t, stamp.Now, nil)
	writer, work := fixture.Queue(t, "other")
	failed, _ := fixture.Queue(t, "failed")
	taken := watchIntakeReplayQueue(work)
	url := testnats.URL(t)
	client := connectWebhookBus(t, url)
	if err := mergestate.Open(ctx, client, 1); err != nil {
		t.Fatal(err)
	}
	pull := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	record := mergestate.Record{PullRequest: pull, Base: "main", OwedSeq: 1}
	bucket := &mergestate.Bound{Client: client}
	if _, err := bucket.Create(mergestate.Key(pull), mustJSON(t, record)); err != nil {
		t.Fatal(err)
	}
	const eventID = "push-awaits-merge-state"
	push := intakeGitHub("push", eventID, `{"ref":"refs/heads/main","repository":{"full_name":"acme/widgets","name":"widgets","owner":{"login":"acme"}}}`, stamp.Now())
	logger := logging.NewWithWriter("test", io.Discard)
	first := newStartingGate("webhook", logger)
	openIntakeReplayRoutes(t, first, client, client, nil, nil, newMergeStateReadiness(true), stamp, webhookSecret)
	stop := startIntakeReplay(t, first, stamp, webhookSecret, nil, taken, failed)
	putIntakeReplay(t, writer, push)
	if got := testwait.Receive(t, "settlement before merge state opens", taken.settled); got.id != eventID || got.confirmed || got.err != nil {
		t.Fatalf("settlement before merge state opens = %+v, want the push returned to its queue", got)
	}
	written := readIntakeEnvelopes(t, client.JS(), bus.Stream)
	if len(written) != 1 {
		t.Fatalf("first attempt stored %d notifications, want one push before the merge-state write", len(written))
	}
	stop()
	client.Close()

	stamp.Advance(time.Minute)
	replacement := connectWebhookBus(t, url)
	bucket = &mergestate.Bound{Client: replacement}
	merge := newMergeStateReadiness(true)
	merge.open(ctx, &mergestate.Listener{Bucket: bucket, Subscribers: &mergeStateSubscribers{}}, func(ctx context.Context) error {
		return mergestate.Open(ctx, replacement, 1)
	}, logger.Slog())
	second := newStartingGate("webhook", logger)
	openIntakeReplayRoutes(t, second, replacement, replacement, nil, nil, merge, stamp, intakeRotatedSecret)
	startIntakeReplay(t, second, stamp, intakeRotatedSecret, nil, taken, failed)
	taken.confirm(t, eventID)
	if err := merge.listener.Load().WorkPushes(ctx); err != nil {
		t.Fatal(err)
	}

	raw, _, err := bucket.Get(mergestate.Key(pull))
	if err != nil {
		t.Fatal(err)
	}
	var observed mergestate.Record
	if err := json.Unmarshal(raw, &observed); err != nil {
		t.Fatal(err)
	}
	if !observed.Owed || observed.OwedSeq != 2 {
		t.Fatalf("the replacement left owed=%v seq=%d, want exactly one owed merge-state read", observed.Owed, observed.OwedSeq)
	}
	replayed := readIntakeEnvelopes(t, replacement.JS(), bus.Stream)
	for id, item := range written {
		if len(replayed) != 1 || replayed[id] != item {
			t.Fatalf("after retry got %v, want only the original notification %v", replayed, written)
		}
	}
}

func TestIntakeReplayRetriesUntilRepeatBucketIsMade(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	stamp := clocktest.New(time.Now())
	fixture := queuetest.NewSQS(t, stamp.Now, nil)
	writer, work := fixture.Queue(t, "other")
	failed, _ := fixture.Queue(t, "failed")
	taken := watchIntakeReplayQueue(work)
	url := testnats.URL(t)
	admin := connectWebhookBus(t, url)
	client := connectWebhookBus(t, url, bus.WithEnvironment(func(name string) (string, bool) {
		if name == bus.StreamsOperatorMadeEnvVar {
			return "1", true
		}
		return "", false
	}))
	logger := logging.NewWithWriter("test", io.Discard)
	guard := openIntakeRepeatGuard(ctx, client, 1, logger.Slog())
	hooks := webhookRoutes(&webhook.WebhookConfig{
		GitHub:     &webhook.GitHubWebhook{Secret: webhookSecret},
		Slack:      &webhook.SlackWebhook{Secret: webhookSecret},
		BodyBudget: bodybudget.DefaultBodyBudget,
	}, nil, nil, nil, webhook.WithSlackClock(stamp))
	gate := newStartingGate("webhook", logger)
	publisher := &intakeReplayPublisher{Client: client}
	openWebhooks(gate, hooks, publisher, nil, nil, nil, nil, guard)
	push := intakeGitHub("push", "push-awaits-repeat-bucket", string(recordedDelivery(t, "push")), stamp.Now().Add(-4*24*time.Hour))
	stop := startIntakeReplay(t, gate, stamp, webhookSecret, nil, taken, failed)
	queueNoOps := func() (string, string) {
		now := stamp.Now()
		ping := intakeGitHub("ping", fmt.Sprintf("ping-%d", now.Unix()), `{"zen":"Keep it logically awesome."}`, now)
		rateLimit := delivery.Stored{
			Route: delivery.Slack, Received: now,
			Body: []byte(fmt.Sprintf(`{"type":"app_rate_limited","team_id":"T01234567","minute_rate_limited":%d}`, now.Unix()/60*60)),
		}
		putIntakeReplay(t, writer, ping)
		putIntakeReplay(t, writer, rateLimit)
		return ping.ID(), rateLimit.ID()
	}
	ping, rateLimit := queueNoOps()
	taken.confirm(t, ping, rateLimit)
	putIntakeReplay(t, writer, push)
	if got := testwait.Receive(t, "settlement with the repeat bucket missing", taken.settled); got.id != push.ID() || got.confirmed || got.err != nil {
		t.Fatalf("settlement with the repeat bucket missing = %+v, want the push returned to its queue", got)
	}
	for range 5 {
		stamp.Advance(15 * time.Minute)
		ping, rateLimit := queueNoOps()
		wantConfirmed := map[string]bool{ping: true, rateLimit: true, push.ID(): false}
		for len(wantConfirmed) != 0 {
			got := testwait.Receive(t, "settlements during the repeat bucket outage", taken.settled)
			want, known := wantConfirmed[got.id]
			if !known || got.confirmed != want || got.err != nil {
				t.Fatalf("outage settlement = %+v, want the no-op deliveries confirmed and the push returned", got)
			}
			delete(wantConfirmed, got.id)
		}
	}
	if messages := streamMessages(t, client.JS(), bus.Stream); len(messages) != 0 {
		t.Fatalf("missing repeat bucket allowed %d unguarded notifications", len(messages))
	}
	stop()

	if _, err := bus.EnsureKeyValue(ctx, admin.Conn, admin.JS(), topology.WebhookHandledConfig(1)); err != nil {
		t.Fatal(err)
	}
	stamp.Advance(10 * time.Minute)
	startIntakeReplay(t, gate, stamp, webhookSecret, nil, taken, failed)
	taken.confirm(t, push.ID())
	putIntakeReplay(t, writer, push)
	taken.confirm(t, push.ID())
	if count := publisher.writes.Load(); count != 1 {
		t.Fatalf("push made %d publish attempts after the bucket opened, want one", count)
	}
	if messages := streamMessages(t, client.JS(), bus.Stream); len(messages) != 1 {
		t.Fatalf("replay after the bucket opened left %d notifications, want one", len(messages))
	}
}

func intakeCIWithFields(t *testing.T, stored delivery.Stored, id, name, action string, fields map[string]any) delivery.Stored {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(stored.Body, &body); err != nil {
		t.Fatal(err)
	}
	body["action"] = action
	object := body[name].(map[string]any)
	for field, value := range fields {
		object[field] = value
	}
	return intakeGitHub(name, id, string(mustJSON(t, body)), stored.Received)
}

func TestIntakeReplayKeepsNewerCIRecords(t *testing.T) {
	t.Parallel()
	withIntakeReplayQueues(t, func(t *testing.T, fixture *queuetest.Fixture, stamp *clocktest.Fake) {
		const sha = "ec26c3e57ca3a959ca5aad62de7213c562f8c821"
		client := connectWebhookBus(t, testnats.URL(t))
		ci := openIntakeReplayCI(t, client)
		gate := newStartingGate("webhook", logging.NewWithWriter("test", io.Discard))
		server := httptest.NewServer(gate)
		t.Cleanup(server.Close)
		writer, work := fixture.Queue(t, "ci")
		failed, _ := fixture.Queue(t, "failed")
		taken := watchIntakeReplayQueue(work)
		openIntakeReplayRoutes(t, gate, client, client, nil, ci, nil, stamp, webhookSecret)
		startIntakeReplay(t, gate, stamp, webhookSecret, taken, nil, failed)

		at := stamp.Now()
		check := intakeGitHub("check_run", "new-check", string(recordedDelivery(t, "check_run-completed")), at)
		suite := intakeGitHub("check_suite", "new-suite", string(recordedDelivery(t, "check_suite-completed")), at)
		suite = intakeCIWithFields(t, suite, "new-suite", "check_suite", "completed", map[string]any{"app": map[string]any{"id": 15368}})
		status := func(id, state, created string) delivery.Stored {
			body := fmt.Sprintf(`{"id":%s,"sha":%q,"context":"ci/preview","state":%q,"created_at":%q,"repository":{"full_name":"scrubbed-login-2/Hello-World"}}`, id, sha, state, created)
			stored := intakeGitHub("status", "status-"+id, body, at)
			stored.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
			stored.Header.Set("X-GitHub-Hook-Installation-Target-ID", intakeReplayApp)
			return stored
		}
		key := cistore.Key("scrubbed-login-2", "Hello-World", "2", sha)
		replay := func(stored delivery.Stored) {
			t.Helper()
			putIntakeReplay(t, writer, stored)
			taken.confirm(t, stored.ID())
		}
		wantIntakeHTTP(t, server, check, webhookSecret, at, http.StatusOK)
		replay(suite)
		replay(status("4022", "success", "2019-05-15T15:22:00Z"))

		assertNewest := func() {
			t.Helper()
			state := readIntakeReplayCI(t, client, key)
			if got := state.Checks["Octocoders-linter"]; got.CheckRunID != 1000001 || got.Status != "completed" || got.Conclusion != "success" {
				t.Errorf("check run = %+v, want completed success for 1000001", got)
			}
			if got := state.Suites["1000001"]; got.Status != "completed" || got.Conclusion != "success" {
				t.Errorf("check suite = %+v, want completed success for 1000001", got)
			}
			if got := state.Statuses["ci/preview"]; got.ID != "4022" || got.State != "success" {
				t.Errorf("commit status = %+v, want success from status 4022", got)
			}
		}
		assertNewest()
		replay(intakeCIWithFields(t, check, "older-check", "check_run", "created", map[string]any{
			"status": "in_progress", "conclusion": nil, "completed_at": nil, "started_at": "2019-05-15T15:21:11Z",
		}))
		wantIntakeHTTP(t, server, intakeCIWithFields(t, suite, "older-suite", "check_suite", "completed", map[string]any{
			"conclusion": "failure", "updated_at": "2019-05-15T15:21:13Z",
		}), webhookSecret, at, http.StatusOK)
		wantIntakeHTTP(t, server, status("4021", "failure", "2019-05-15T15:21:59Z"), webhookSecret, at, http.StatusOK)
		assertNewest()
	})
}

type intakeMergeRead struct {
	calls int
}

func (g *intakeMergeRead) MergeStates(_ context.Context, _ int64, pulls []mergestate.PullRequest) (mergestate.Read, error) {
	g.calls++
	return conflictingRead(pulls, "reopened-head"), nil
}

func TestIntakeReplayKeepsReopenedPullRequestAfterLateClose(t *testing.T) {
	t.Parallel()
	withIntakeReplayQueues(t, func(t *testing.T, fixture *queuetest.Fixture, stamp *clocktest.Fake) {
		ctx := testwait.Context(t)
		client := connectWebhookBus(t, testnats.URL(t))
		registry, err := store.Open(ctx, client.Conn, store.WithReplicas(1))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(registry.StopWatch)
		subscriptions := &mergeStateSubscribers{}
		subscriptions.set(registry)
		pull := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
		if _, err := registry.Upsert(store.Interest{SessionID: "ses_intake_merge", MachineID: "intake-merge"}, []string{"notifications.github.acme.widgets.pr.7.>"}); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "merge subscriber to be visible", func() bool { return len(subscriptions.Sessions(pull)) == 1 })
		if err := mergestate.Open(ctx, client, 1); err != nil {
			t.Fatal(err)
		}
		logger := logging.NewWithWriter("test", io.Discard)
		bucket := &mergestate.Bound{Client: client}
		observer := &mergestate.Listener{Bucket: bucket, Subscribers: subscriptions, Publisher: client, Now: stamp.Now, Log: logger.Slog()}
		gh := &intakeMergeRead{}
		mergeReader := &mergestate.Reader{
			Bucket: func() (mergestate.Bucket, error) { return bucket, nil },
			GitHub: gh, Installation: oneInstallation, Now: stamp.Now, Log: logger.Slog(),
		}
		gate := newStartingGate("webhook", logger)
		server := httptest.NewServer(gate)
		t.Cleanup(server.Close)
		writer, work := fixture.Queue(t, "other")
		failed, _ := fixture.Queue(t, "failed")
		taken := watchIntakeReplayQueue(work)
		openIntakeReplayRoutes(t, gate, client, client, nil, nil, observer, stamp, webhookSecret)
		startIntakeReplay(t, gate, stamp, webhookSecret, nil, taken, failed)

		read := func() mergestate.Record {
			t.Helper()
			data, _, err := bucket.Get(mergestate.Key(pull))
			if err != nil {
				t.Fatal(err)
			}
			var record mergestate.Record
			if err := json.Unmarshal(data, &record); err != nil {
				t.Fatal(err)
			}
			return record
		}
		makePull := func(action, state, updated string) delivery.Stored {
			body := fmt.Sprintf(`{"action":%q,"number":7,"repository":{"full_name":"acme/widgets","name":"widgets","owner":{"login":"acme"}},"pull_request":{"number":7,"state":%q,"updated_at":%q,"base":{"ref":"main"}}}`, action, state, updated)
			return intakeGitHub("pull_request", "pr-"+action, body, stamp.Now())
		}
		wantIntakeHTTP(t, server, makePull("reopened", "open", "2026-12-29T12:01:00Z"), webhookSecret, stamp.Now(), http.StatusOK)
		mergeReader.Pass(ctx)
		if record := read(); gh.calls != 1 || record.Closed || record.ClosedAt != 0 || record.First == nil || record.First.Head != "reopened-head" {
			t.Fatalf("merge state after reopening = %+v after %d GitHub reads, want the reopened head", record, gh.calls)
		}

		putIntakeReplay(t, writer, makePull("closed", "closed", "2026-12-29T12:00:00Z"))
		taken.confirm(t, "pr-closed")
		stamp.Advance(mergestate.ConfirmWait)
		mergeReader.Pass(ctx)
		if record := read(); gh.calls != 2 || record.Closed || record.ClosedAt != 0 || record.Merged || record.Standing == nil || record.Standing.Head != "reopened-head" {
			t.Errorf("merge state after replaying the older close = %+v after %d GitHub reads, want the reopened head still open", record, gh.calls)
		}
	})
}

func TestIntakeReplayKeepsPrivateRepositoryEventsFromOutsideSessions(t *testing.T) {
	t.Parallel()
	withIntakeReplayQueues(t, func(t *testing.T, fixture *queuetest.Fixture, stamp *clocktest.Fake) {
		rig := newEdgeRig(t)
		rig.repositories.answer("PRIV", "acme/a.b")
		rig.clock.advance(edgeRepositoryAnswerLife)
		rig.tick(t)
		const session = "ses_intake_outside"
		token := rig.personToken(session, "PRIV")
		recipient := startSessionStandIn(t, rig.url, session, answerDone)
		requireStatus(t, rig.subscribe(t, token, session, "notifications.github.acme.a_b.push.>"), http.StatusOK, "registration for the other repository on the same subject")
		client := rig.harness.client
		gate := newStartingGate("webhook", logging.NewWithWriter("test", io.Discard))
		server := httptest.NewServer(gate)
		t.Cleanup(server.Close)
		writer, work := fixture.Queue(t, "other")
		failed, _ := fixture.Queue(t, "failed")
		taken := watchIntakeReplayQueue(work)
		openIntakeReplayRoutes(t, gate, client, client, nil, nil, nil, stamp, webhookSecret)
		startIntakeReplay(t, gate, stamp, webhookSecret, nil, taken, failed)
		push := func(name, id string) delivery.Stored {
			return intakeGitHub("push", id, fmt.Sprintf(`{"ref":"refs/heads/main","repository":{"full_name":%q,"private":true}}`, "acme/"+name), stamp.Now())
		}
		putIntakeReplay(t, writer, push("a_b", "other-project-push"))
		taken.confirm(t, "other-project-push")
		rig.awaitWithheld(t, "not_in_project", 1, "the queued push sharing the allowed repository's subject")
		wantIntakeHTTP(t, server, push("a.b", "own-project-push"), webhookSecret, stamp.Now(), http.StatusOK)

		item := recipient.receive(t, 1)[0].item
		if item.SourceEventID != "own-project-push" || !strings.Contains(item.Payload, `"repo":"acme/a.b"`) {
			t.Errorf("session received %s (%s), want only the push of its own repository", item.SourceEventID, item.Payload)
		}
	})
}
