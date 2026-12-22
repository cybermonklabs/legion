package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func metricJetStream(t *testing.T) (jetstream.JetStream, jetstream.Stream) {
	t.Helper()
	_, address := testnats.StartInProcess(t)
	client, err := nats.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	js, err := jetstream.New(client)
	if err != nil {
		t.Fatal(err)
	}
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	return js, stream
}

func TestIntakeMessagesCountByOutcomeAndScope(t *testing.T) {
	js, stream := metricJetStream(t)
	pool := testpg.ForProject(migratedPool(t))
	feed := newDispatchFeed()
	spec := boundSpec(&lockedBuffer{}, 2, time.Nanosecond)
	spec.AckWait = 10 * time.Second
	spec.ReadDispatchEvent = feed.read
	spec.RankWatch = func(key string, _ []string) bool { return key == "OTHER-1" }
	consumers, err := OpenConsumers(context.Background(), js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	requireSample := func(sample string) {
		t.Helper()
		response := httptest.NewRecorder()
		reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
		if !strings.Contains(response.Body.String(), "\n"+sample+"\n") {
			t.Fatalf("missing sample %q", sample)
		}
	}
	ctx, cancel := context.WithCancel(metrics.With(context.Background(), reg))
	done := make(chan error, 1)
	var retries atomic.Int32
	handler := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		if issue, ok := fact.(DispatchIssue); ok && issue.Key == "CAPTURE-4" && retries.Add(1) == 1 {
			return Result{}, errors.New("retry once")
		}
		if issue, ok := fact.(DispatchIssue); ok && issue.Key == "CAPTURE-5" {
			return Result{}, errors.New("always fails")
		}
		return Result{}, nil
	})
	go func() { done <- consumers.Run(ctx, handler) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("consumers: %v", err)
		}
	}()
	eventText := func(key string, id int) string {
		return fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":1,"notify":true,"type":"issue.updated","actor":{"kind":"user","id":"someone"},"payload":{"key":%q,"status":"backlog","title":"a held event","parent":null,"rank":"A","labels":[],"resolved_repo":"sjawhar/legion"}}`, id, key, key)
	}
	feedEvent := func(key string, id int) *jetstream.PubAck {
		return publish(t, js, "notifications.dispatch.issue."+key+".issue.updated", feed.published(t, eventText(key, id)))
	}
	consumer := dispatchConsumerName(spec.Project)
	for _, row := range []struct {
		key string
		id  int
	}{{"CAPTURE-1", 101}, {"OTHER-1", 102}, {"OTHER-2", 103}} {
		ack := feedEvent(row.key, row.id)
		waitAckFloor(t, stream, consumer, ack.Sequence)
	}
	poison := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte("not-json"))
	waitAckFloor(t, stream, consumer, poison.Sequence)
	retry := feedEvent("CAPTURE-4", 104)
	waitAckFloor(t, stream, consumer, retry.Sequence)
	if retries.Load() != 2 {
		t.Fatalf("retry handler ran %d times, want 2", retries.Load())
	}
	failed := feedEvent("CAPTURE-5", 105)
	waitAckFloor(t, stream, consumer, failed.Sequence)
	duplicate := feedEvent("CAPTURE-1", 101)
	waitAckFloor(t, stream, consumer, duplicate.Sequence)
	delivered := eventText("CAPTURE-6", 106)
	envelope := feed.published(t, delivered)
	feed.store("CAPTURE-6", 106, []byte(strings.Replace(delivered, `"type":"issue.updated"`, `"type":"unhandled"`, 1)))
	noFact := publish(t, js, "notifications.dispatch.issue.CAPTURE-6.issue.updated", envelope)
	waitAckFloor(t, stream, consumer, noFact.Sequence)
	requireSample(`legion_intake_messages_total{consumer="dispatch",outcome="filtered",project="TEST",scope="own"} 1`)
	notStored := publish(t, js, "notifications.dispatch.issue.CAPTURE-7.issue.updated", envelopeJSON(t, "dispatch-107", "dispatch", eventText("CAPTURE-7", 107)))
	waitAckFloor(t, stream, consumer, notStored.Sequence)
	requireSample(`legion_intake_messages_total{consumer="dispatch",outcome="filtered",project="TEST",scope="own"} 2`)
	original := string(capturedGitHubEnvelope(t, "pr-opened.json"))
	comment := strings.Replace(original, `\"kind\":\"pr\"`, `\"kind\":\"comment\"`, 1)
	if comment == original {
		t.Fatal("the GitHub fixture has no PR kind to change")
	}
	github := publish(t, js, "notifications.github.sjawhar.legion.pr.42", []byte(comment))
	waitAckFloor(t, stream, githubConsumerName(spec.Project), github.Sequence)
	requireSample(`legion_intake_messages_total{consumer="github",outcome="filtered",project="TEST",scope="own"} 1`)
	// Main keeps reviews and checks of as-yet unrecorded pull requests. Their intake commits
	// count as applied, not filtered; neither runs through the workflow handlers here.
	for i, row := range []struct{ subject, fixture string }{
		{"notifications.github.sjawhar.legion.pr.42.review", "review.json"},
		{"notifications.github.sjawhar.legion.pr.42.checks", "checks.json"},
	} {
		ack := publish(t, js, row.subject, capturedGitHubEnvelope(t, row.fixture))
		waitAckFloor(t, stream, githubConsumerName(spec.Project), ack.Sequence)
		requireSample(fmt.Sprintf(`legion_intake_messages_total{consumer="github",outcome="applied",project="TEST",scope="own"} %d`, i+1))
	}
	wake := publish(t, js, legionWakeSubject, []byte("not-json"))
	waitAckFloor(t, stream, WakeConsumerName(spec.Project), wake.Sequence)
	var swept, watchedSweep record.IntakeFailure
	now := time.Now()
	err = store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		swept, err = record.NewStore().NoteFailure(ctx, tx, record.IntakeMessage{Project: spec.Project, Consumer: consumer,
			Subject: "notifications.dispatch.issue.CAPTURE-8.issue.updated", StreamSeq: 1000, StoredAt: now,
			Payload: []byte("{}"), EventSource: "dispatch", EventID: "dispatch-108"}, 1, "failure", now.Add(-time.Second))
		if err != nil {
			return err
		}
		watchedSweep, err = record.NewStore().NoteFailure(ctx, tx, record.IntakeMessage{Project: spec.Project, Consumer: consumer,
			Subject: "notifications.dispatch.issue.OTHER-1.issue.updated", StreamSeq: 1001, StoredAt: now,
			Payload: []byte("{}"), EventSource: "dispatch", EventID: rankEventID(spec.Project, "dispatch-109")}, 1, "failure", now.Add(-time.Second))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	sweep := consumers.failureSweep()
	if err := sweep.giveUpPassed(ctx, []int64{swept.ID, watchedSweep.ID}, now, 1001); err != nil {
		t.Fatal(err)
	}
	requireSample(`legion_intake_messages_total{consumer="dispatch",outcome="gave_up",project="TEST",scope="own"} 3`)
	requireSample(`legion_intake_messages_total{consumer="dispatch",outcome="gave_up",project="TEST",scope="watched"} 1`)
	if err := sweep.giveUpPassed(ctx, []int64{swept.ID, watchedSweep.ID}, now, 1001); err != nil {
		t.Fatal(err)
	}
	requireSample(`legion_intake_messages_total{consumer="dispatch",outcome="gave_up",project="TEST",scope="own"} 3`)
	requireSample(`legion_intake_messages_total{consumer="dispatch",outcome="gave_up",project="TEST",scope="watched"} 1`)
	response := httptest.NewRecorder()
	reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	body := response.Body.String()
	for _, sample := range []string{
		`legion_intake_messages_total{consumer="dispatch",outcome="delivered",project="TEST",scope="own"} 9`,
		`legion_intake_messages_total{consumer="dispatch",outcome="delivered",project="TEST",scope="watched"} 1`,
		`legion_intake_messages_total{consumer="dispatch",outcome="delivered",project="TEST",scope="other"} 1`,
		`legion_intake_messages_total{consumer="dispatch",outcome="filtered",project="TEST",scope="other"} 1`,
		`legion_intake_messages_total{consumer="dispatch",outcome="filtered",project="TEST",scope="own"} 2`,
		`legion_intake_messages_total{consumer="dispatch",outcome="applied",project="TEST",scope="own"} 3`,
		`legion_intake_messages_total{consumer="dispatch",outcome="applied",project="TEST",scope="watched"} 1`,
		`legion_intake_messages_total{consumer="dispatch",outcome="redelivered",project="TEST",scope="own"} 2`,
		`legion_intake_messages_total{consumer="dispatch",outcome="gave_up",project="TEST",scope="own"} 3`,
		`legion_intake_messages_total{consumer="dispatch",outcome="gave_up",project="TEST",scope="watched"} 1`,
		`legion_intake_wait_seconds_count{consumer="dispatch",project="TEST"} 11`,
		`legion_intake_messages_total{consumer="github",outcome="delivered",project="TEST",scope="own"} 3`,
		`legion_intake_messages_total{consumer="github",outcome="filtered",project="TEST",scope="own"} 1`,
		`legion_intake_messages_total{consumer="github",outcome="applied",project="TEST",scope="own"} 2`,
		`legion_intake_messages_total{consumer="wake",outcome="delivered",project="TEST",scope="own"} 1`,
		`legion_intake_messages_total{consumer="wake",outcome="gave_up",project="TEST",scope="own"} 1`,
		`legion_intake_wait_seconds_count{consumer="github",project="TEST"} 3`,
		`legion_intake_wait_seconds_count{consumer="wake",project="TEST"} 1`,
		`legion_facts_applied_total{project="TEST"} 5`,
		`legion_fact_apply_seconds_count{project="TEST"} 5`,
	} {
		if !strings.Contains(body, "\n"+sample+"\n") {
			t.Errorf("missing sample %q", sample)
		}
	}
}

func TestIntakeWaitClampsFutureStreamTime(t *testing.T) {
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	ctx := metrics.With(context.Background(), reg)
	spec := consumerSpec(&lockedBuffer{})
	original := string(capturedGitHubEnvelope(t, "pr-opened.json"))
	comment := strings.Replace(original, `\"kind\":\"pr\"`, `\"kind\":\"comment\"`, 1)
	if comment == original {
		t.Fatal("the GitHub fixture has no PR kind to change")
	}
	message := newDelivery(t, githubConsumerName(spec.Project), "notifications.github.sjawhar.legion.pr.42", []byte(comment), 1, time.Now().Add(time.Minute))
	metadata, err := message.Metadata()
	if err != nil {
		t.Fatal(err)
	}
	run := consumerRun{spec: spec, repositories: spec.Repositories, names: &issueNames{}, remade: &remadeFailures{},
		refused: NewRecentKeys[string](DroppedSettlementsKept), metricConsumer: metrics.ConsumerGitHub}
	if !consumeMessage(ctx, message, metadata, run, nil) {
		t.Fatal("the filtered delivery was not acknowledged")
	}
	response := httptest.NewRecorder()
	reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	for _, sample := range []string{
		`legion_intake_wait_seconds_count{consumer="github",project="TEST"} 1`,
		`legion_intake_wait_seconds_sum{consumer="github",project="TEST"} 0`,
	} {
		if !strings.Contains(response.Body.String(), "\n"+sample+"\n") {
			t.Errorf("future stream time: missing %q", sample)
		}
	}
}

func TestIntakeWaitMeasuresStreamAge(t *testing.T) {
	js, stream := metricJetStream(t)
	pool := testpg.ForProject(migratedPool(t))
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = 10 * time.Second
	consumers, err := OpenConsumers(context.Background(), js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	event := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	timer := time.NewTimer(350 * time.Millisecond)
	defer timer.Stop()
	<-timer.C
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	ctx, cancel := context.WithCancel(metrics.With(context.Background(), reg))
	done := make(chan error, 1)
	go func() { done <- consumers.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("consumers: %v", err)
		}
	}()
	waitAckFloor(t, stream, dispatchConsumerName(spec.Project), event.Sequence)
	response := httptest.NewRecorder()
	reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	for _, line := range strings.Split(response.Body.String(), "\n") {
		if strings.HasPrefix(line, `legion_intake_wait_seconds_sum{consumer="dispatch",project="TEST"} `) {
			var got float64
			if _, err := fmt.Sscanf(line, `legion_intake_wait_seconds_sum{consumer="dispatch",project="TEST"} %f`, &got); err != nil || got < 0.35 {
				t.Fatalf("stream age = %q, want at least 0.35 seconds", line)
			}
			return
		}
	}
	t.Fatal("missing intake wait sum")
}

func TestDeliveredFactIncludesDispatchReadBack(t *testing.T) {
	js, stream := metricJetStream(t)
	pool := testpg.ForProject(migratedPool(t))
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = 10 * time.Second
	spec.ReadDispatchEvent = func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
		timer := time.NewTimer(300 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			return readCapturedEvent(ctx, key, id)
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	consumers, err := OpenConsumers(context.Background(), js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	ctx, cancel := context.WithCancel(metrics.With(context.Background(), reg))
	done := make(chan error, 1)
	go func() { done <- consumers.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("consumers: %v", err)
		}
	}()
	event := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	waitAckFloor(t, stream, dispatchConsumerName(spec.Project), event.Sequence)
	response := httptest.NewRecorder()
	reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	for _, line := range strings.Split(response.Body.String(), "\n") {
		if strings.HasPrefix(line, `legion_fact_apply_seconds_sum{project="TEST"} `) {
			var got float64
			if _, err := fmt.Sscanf(line, `legion_fact_apply_seconds_sum{project="TEST"} %f`, &got); err != nil || got < 0.3 {
				t.Fatalf("delivery-to-commit sum = %q, want at least 0.3 seconds", line)
			}
			return
		}
	}
	t.Fatal("missing fact apply sum")
}

func TestIntakeLagKeepsLastValueOnUnavailable(t *testing.T) {
	js, stream := metricJetStream(t)
	standIn := &lagStandIn{JetStream: js}
	clock := clocktest.New(time.Now())
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = clock
	consumers, err := OpenConsumers(context.Background(), standIn, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatal(err)
	}
	publishStored(t, js, stream, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	publishStored(t, js, stream, "notifications.github.sjawhar.legion.pr.2", pullRequestOpenedEnvelope(t, 2))
	awaitWaiting(t, stream, githubConsumerName(spec.Project), 2)
	clock.Advance(10 * time.Second)
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	ctx := metrics.With(context.Background(), reg)
	if err := consumers.SampleLag(ctx); err != nil {
		t.Fatal(err)
	}
	scrape := func() string {
		response := httptest.NewRecorder()
		reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
		return response.Body.String()
	}
	before := scrape()
	pending := `legion_intake_pending{consumer="github",project="TEST"} 2`
	if !strings.Contains(before, "\n"+pending+"\n") {
		t.Fatalf("initial scrape lacks %q", pending)
	}
	var oldest string
	for _, line := range strings.Split(before, "\n") {
		if strings.HasPrefix(line, `legion_intake_oldest_pending_seconds{consumer="github",project="TEST"} `) {
			oldest = line
		}
	}
	if oldest == "" || strings.HasSuffix(oldest, " 0") {
		t.Fatalf("oldest age is not positive: %q", oldest)
	}
	publishStored(t, js, stream, "notifications.github.sjawhar.legion.pr.3", pullRequestOpenedEnvelope(t, 3))
	awaitWaiting(t, stream, githubConsumerName(spec.Project), 3)
	oldestRefused := errors.New("stored message refused")
	standIn.getMsg = func(context.Context) (*jetstream.RawStreamMsg, error) { return nil, oldestRefused }
	if err := consumers.SampleLag(ctx); !errors.Is(err, oldestRefused) {
		t.Fatalf("oldest read failure = %v, want the refusal", err)
	}
	pending = `legion_intake_pending{consumer="github",project="TEST"} 3`
	afterOldestFailure := scrape()
	if !strings.Contains(afterOldestFailure, "\n"+pending+"\n") || !strings.Contains(afterOldestFailure, "\n"+oldest+"\n") {
		t.Fatal("oldest read failure did not update pending and retain the age")
	}
	standIn.getMsg = nil
	infoRefused := errors.New("consumer info refused")
	standIn.info = infoRefused
	if err := consumers.SampleLag(ctx); !errors.Is(err, infoRefused) {
		t.Fatalf("info read failure = %v, want the refusal", err)
	}
	after := scrape()
	if !strings.Contains(after, "\n"+pending+"\n") || !strings.Contains(after, "\n"+oldest+"\n") {
		t.Fatal("an unavailable consumer changed its last measured gauges")
	}
	standIn.info = nil
	clock.Set(clock.Now().Add(-time.Minute))
	if err := consumers.SampleLag(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(scrape(), "\n"+`legion_intake_oldest_pending_seconds{consumer="github",project="TEST"} 0`+"\n") {
		t.Fatal("a future stream timestamp produced a negative oldest age")
	}
}
