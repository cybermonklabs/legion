package intake

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testgolden"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// updateGolden is this package's `-update` flag: it writes the snapshot request's golden
// (TestTheSnapshotRequestIsTheContracts).
var updateGolden = flag.Bool("update", false, "rewrite the daemon-api fixture this package writes")

// stateRequestGoldenName is the daemon-api fixture of a snapshot request as the daemon reads it,
// which packages/contracts/src/legion-api.test.ts parses through legionStateRequest.
const stateRequestGoldenName = "state-snapshot-request.json"

// contractsFixture is the path of packages/contracts/fixtures/name from this package's directory.
func contractsFixture(name string) string {
	return filepath.Join("..", "..", "..", "contracts", "fixtures", name)
}

// recordedAnswers is a StateRequests that hands each request it is given to got, whose buffer
// holds more requests than any test here publishes.
type recordedAnswers struct {
	got chan StateRequest
}

func newRecordedAnswers() *recordedAnswers {
	return &recordedAnswers{got: make(chan StateRequest, 16)}
}

func (a *recordedAnswers) Answer(_ context.Context, request StateRequest) {
	a.got <- request
}

// publishStateRequest publishes on subject a snapshot request whose envelope names source and
// whose payload is project's request id, published at requestedAt, as Dispatch writes one: the
// envelope's event id, dedupe key and trace id are the request id.
func publishStateRequest(t *testing.T, js jetstream.JetStream, subject, source, project, id string, requestedAt time.Time) *jetstream.PubAck {
	t.Helper()
	payload, err := json.Marshal(stateRequestPayload{Project: project, RequestID: id, RequestedAt: requestedAt})
	if err != nil {
		t.Fatalf("encode the snapshot request: %v", err)
	}
	envelope, err := json.Marshal(map[string]any{
		"event_id": id, "source": source, "source_event_id": id, "topic": subject, "dedupe_key": id,
		"issued_at": requestedAt.UnixMilli(), "payload_summary": project + " legion_state.requested", "payload": string(payload), "trace_id": id,
	})
	if err != nil {
		t.Fatalf("encode the snapshot request's envelope: %v", err)
	}
	return publish(t, js, subject, envelope)
}

// deliveredSubjects pulls count messages from the durable name, which no loop consumes, with a
// waiting pull bounded by the row's hang guard (testwait.Remaining), acknowledges each, and answers
// their subjects in order. The last message each row publishes for the durable is one it covers,
// so once that one is delivered every message published before it has been matched against the
// durable's filters: the durable holding nothing more then is a fact, not a wait cut short.
func deliveredSubjects(t *testing.T, stream jetstream.Stream, name string, count int) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	consumer, err := stream.Consumer(ctx, name)
	if err != nil {
		t.Fatalf("look up %s: %v", name, err)
	}
	batch, err := consumer.Fetch(count, jetstream.FetchMaxWait(testwait.Remaining(t)))
	if err != nil {
		t.Fatalf("pull %d messages from %s: %v", count, name, err)
	}
	var subjects []string
	for message := range batch.Messages() {
		subjects = append(subjects, message.Subject())
		if err := message.Ack(); err != nil {
			t.Fatalf("acknowledge %s on %s: %v", message.Subject(), name, err)
		}
	}
	if err := batch.Error(); err != nil {
		t.Fatalf("pull %d messages from %s: %v", count, name, err)
	}
	if info := consumerInfo(t, stream, name); info.NumPending != 0 {
		t.Fatalf("%s holds %d messages more after %q, want none", name, info.NumPending, subjects)
	}
	return subjects
}

// A request Dispatch publishes once the consumers are open reaches the daemon's answer, and one it
// publishes while no daemon runs, as during a restart, reaches the next daemon's answer: the
// request durable keeps it. Each is acknowledged once handled. The durable takes the daemon's own
// project's request subject alone, acknowledged one by one in the consumers' window, and is one the
// server deletes after an hour with no daemon pulling from it.
func TestTheRequestDurableTakesARequestAfterBoot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	consumers, err := OpenConsumers(context.Background(), js, pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	config := consumerInfo(t, stream, stateRequestConsumerName(spec.Project)).Config
	if config.FilterSubject != stateRequestSubject(spec.Project) || len(config.FilterSubjects) != 0 || config.AckPolicy != jetstream.AckExplicitPolicy ||
		config.AckWait != spec.AckWait || config.InactiveThreshold != time.Hour {
		t.Fatalf("the request durable's configuration = filter %q %q, ack %v within %s, inactive after %s; want filter %q alone, explicit acknowledgement within %s, inactive after an hour",
			config.FilterSubject, config.FilterSubjects, config.AckPolicy, config.AckWait, config.InactiveThreshold, stateRequestSubject(spec.Project), spec.AckWait)
	}
	answers := newRecordedAnswers()
	consumers.AnswerStateRequests(answers)
	stop := runConsumers(t, consumers)

	first := uuid.NewString()
	requestedAt := time.Now().UTC().Truncate(time.Millisecond)
	published := publishStateRequest(t, js, stateRequestSubject(spec.Project), "dispatch", spec.Project, first, requestedAt)
	got := testwait.Receive(t, "the first request to reach the answer", answers.got)
	if got.ID != first || got.Project != spec.Project || !got.RequestedAt.Equal(requestedAt) || got.Left <= 0 || got.Left > StateRequestMaxAge {
		t.Fatalf("the answer was handed %+v, want request %s of %s published at %s, with time left within the request age", got, first, spec.Project, requestedAt)
	}
	assertAcknowledgedThrough(t, stream, stateRequestConsumerName(spec.Project), published)
	stop()

	second := uuid.NewString()
	published = publishStateRequest(t, js, stateRequestSubject(spec.Project), "dispatch", spec.Project, second, time.Now())
	restartedJS, err := jetstream.New(testnats.Connect(t, js.Conn().ConnectedUrl()))
	if err != nil {
		t.Fatalf("open JetStream on the restarted daemon's connection: %v", err)
	}
	restarted, err := OpenConsumers(context.Background(), restartedJS, pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers of the restarted daemon: %v", err)
	}
	next := newRecordedAnswers()
	restarted.AnswerStateRequests(next)
	runConsumers(t, restarted)
	if got := testwait.Receive(t, "the request published while no daemon ran to reach the next daemon's answer", next.got); got.ID != second {
		t.Fatalf("the restarted daemon's answer was handed %+v, want request %s", got, second)
	}
	assertAcknowledgedThrough(t, stream, stateRequestConsumerName(spec.Project), published)
}

// The filters the Dispatch durable is written with (dispatchConsumerConfig, here with the rank
// projects OTHER and ZETA beside the daemon's own) never deliver a snapshot request, of the
// daemon's project or of a rank project, and neither do the filters of an earlier release's
// Dispatch durable, which an earlier daemon still runs: that list is written out here as the base
// release wrote it, since a daemon of that release is what this release must leave unhanded.
func TestTheDispatchDurableNeverTakesTheRequest(t *testing.T) {
	t.Parallel()
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	current := dispatchConsumerConfig(spec, []string{"OTHER", "ZETA"})
	earlier := jetstream.ConsumerConfig{
		Durable:        "legion-go-" + spec.Project + "-dispatch-of-the-base-release",
		FilterSubjects: []string{"notifications.dispatch.issue.>", "notifications.dispatch.project." + spec.Project + ".project.updated"},
		AckPolicy:      jetstream.AckExplicitPolicy,
	}
	for _, config := range []jetstream.ConsumerConfig{current, earlier} {
		if _, err := stream.CreateConsumer(context.Background(), config); err != nil {
			t.Fatalf("create %s: %v", config.Durable, err)
		}
	}
	for _, project := range []string{spec.Project, "OTHER", "ZETA"} {
		publishStateRequest(t, js, stateRequestSubject(project), "dispatch", project, uuid.NewString(), time.Now())
	}
	const issueEvent = "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	publish(t, js, issueEvent, capturedIssueUpdatedEnvelope(t))
	for _, name := range []string{current.Durable, earlier.Durable} {
		if got := deliveredSubjects(t, stream, name, 1); !slices.Equal(got, []string{issueEvent}) {
			t.Fatalf("%s delivered %q, want the issue event alone", name, got)
		}
	}
}

// Of the four durables a boot opens, by the server's own subject rule, only the request durable
// takes a snapshot request, and none takes a message of the project's state lane, where the
// daemon publishes its answers: each durable is handed exactly the messages of its own subjects,
// published after the request and the state message.
func TestOnlyTheRequestDurableTakesTheRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	if _, err := OpenConsumers(context.Background(), js, pool, spec); err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	request := stateRequestSubject(spec.Project)
	const stateLane = "notifications.legion.capture.state"
	const issueEvent = "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	const githubEvent = "notifications.github.sjawhar.legion.pr.42"
	publishStateRequest(t, js, request, "dispatch", spec.Project, uuid.NewString(), time.Now())
	publish(t, js, stateLane, envelopeJSON(t, "state-snapshot-part", "agent", `{"project":"CAPTURE","snapshot":{"part":0}}`))
	publish(t, js, issueEvent, capturedIssueUpdatedEnvelope(t))
	publish(t, js, githubEvent, capturedGitHubEnvelope(t, "pr-opened.json"))
	publish(t, js, legionWakeSubject, envelopeJSON(t, "listener-wake", "envoy", fmt.Sprintf(`{"kind":"listener_ready","at":%d}`, time.Now().UnixMilli())))
	publishStateRequest(t, js, request, "dispatch", spec.Project, uuid.NewString(), time.Now())

	for _, row := range []struct {
		durable string
		want    []string
	}{
		{dispatchConsumerName(spec.Project), []string{issueEvent}},
		{githubConsumerName(spec.Project), []string{githubEvent}},
		{wakeConsumerName(spec.Project), []string{legionWakeSubject}},
		{stateRequestConsumerName(spec.Project), []string{request, request}},
	} {
		if got := deliveredSubjects(t, stream, row.durable, len(row.want)); !slices.Equal(got, row.want) {
			t.Errorf("%s delivered %q, want %q", row.durable, got, row.want)
		}
	}
}

// A request waits behind no issue event: while the Dispatch durable is held on the read-back of the
// first of a backlog of issue events, a request published after them reaches the daemon's answer,
// which publishes part 0, with no issue event applied yet.
func TestTheRequestWaitsBehindNoIssueEvent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	// The acknowledgement window also bounds the held read-back, which is not this test's subject:
	// it is the row's hang guard (testwait.Remaining).
	spec.AckWait = testwait.Remaining(t)
	held := make(chan struct{})
	reading := make(chan struct{}, 16)
	spec.ReadDispatchEvent = func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
		reading <- struct{}{}
		select {
		case <-held:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
		return readCapturedEvent(ctx, key, id)
	}
	consumers, err := OpenConsumers(context.Background(), js, pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	answers := newRecordedAnswers()
	consumers.AnswerStateRequests(answers)
	runConsumers(t, consumers, writeHandler("backlog", nil))
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	last := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
	testwait.Receive(t, "the Dispatch durable to read its first issue event back", reading)

	id := uuid.NewString()
	publishStateRequest(t, js, stateRequestSubject(spec.Project), "dispatch", spec.Project, id, time.Now())
	if got := testwait.Receive(t, "the request to reach the answer while the issue events wait", answers.got); got.ID != id {
		t.Fatalf("the answer was handed %+v, want request %s", got, id)
	}
	if applied := writeCount(t, pool); applied != 0 {
		t.Fatalf("%d issue events applied before the request was answered, want none: the Dispatch durable is held on its first", applied)
	}
	if info := consumerInfo(t, stream, dispatchConsumerName(spec.Project)); info.NumPending+uint64(info.NumAckPending) != 2 {
		t.Fatalf("the Dispatch durable has %d pending and %d awaiting acknowledgement, want both issue events waiting", info.NumPending, info.NumAckPending)
	}
	close(held)
	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), last)
}

// A request whose age has reached the request age on the daemon's clock, measured from its
// requestedAt, is acknowledged and dropped with a line naming the project and the request, and the
// answer never sees it; a younger one published after it is answered with the time Dispatch still
// waits.
func TestAStaleRequestIsDropped(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	now := time.Date(2026, 12, 11, 21, 4, 12, 0, time.UTC)
	spec.Now = func() time.Time { return now }
	consumers, err := OpenConsumers(context.Background(), js, pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	answers := newRecordedAnswers()
	consumers.AnswerStateRequests(answers)
	runConsumers(t, consumers)

	stale, fresh := uuid.NewString(), uuid.NewString()
	publishStateRequest(t, js, stateRequestSubject(spec.Project), "dispatch", spec.Project, stale, now.Add(-StateRequestMaxAge))
	last := publishStateRequest(t, js, stateRequestSubject(spec.Project), "dispatch", spec.Project, fresh, now.Add(-StateRequestMaxAge+time.Second))
	got := testwait.Receive(t, "the younger request to reach the answer", answers.got)
	if got.ID != fresh || got.Left != time.Second {
		t.Fatalf("the answer was handed %+v first, want request %s with one second left: the older one is dropped", got, fresh)
	}
	assertAcknowledgedThrough(t, stream, stateRequestConsumerName(spec.Project), last)
	requireLogLine(t, logs, "level=INFO", "project="+spec.Project, "request="+stale)
	if line := logLine(logs.String(), "request="+fresh); line != "" {
		t.Fatalf("the answered request was logged as dropped: %s", line)
	}
}

// A request the daemon does not serve is acknowledged and never reaches the answer: one whose
// envelope is not Dispatch's, logged once a minute however many come; one of another project; and
// one whose payload does not decode. A request of the daemon's own published after them is the
// fence: once the answer has it, every one before it was handled.
func TestARequestTheDaemonDoesNotServeIsAcknowledgedUnanswered(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	consumers, err := OpenConsumers(context.Background(), js, pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	answers := newRecordedAnswers()
	consumers.AnswerStateRequests(answers)
	runConsumers(t, consumers)

	subject := stateRequestSubject(spec.Project)
	publishStateRequest(t, js, subject, "agent", spec.Project, uuid.NewString(), time.Now())
	publishStateRequest(t, js, subject, "agent", spec.Project, uuid.NewString(), time.Now())
	other := uuid.NewString()
	publishStateRequest(t, js, subject, "dispatch", "OTHER", other, time.Now())
	publish(t, js, subject, envelopeJSON(t, "undecodable-request", "dispatch", `{"project":"CAPTURE","requestId":"request-1"}`))
	fence := uuid.NewString()
	last := publishStateRequest(t, js, subject, "dispatch", spec.Project, fence, time.Now())
	if got := testwait.Receive(t, "the fence request to reach the answer", answers.got); got.ID != fence {
		t.Fatalf("the answer was handed %+v, want the fence request %s alone", got, fence)
	}
	assertAcknowledgedThrough(t, stream, stateRequestConsumerName(spec.Project), last)
	var foreign []string
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, "source=agent") {
			foreign = append(foreign, line)
		}
	}
	if len(foreign) != 1 || !strings.Contains(foreign[0], "level=WARN") {
		t.Fatalf("the requests not from Dispatch wrote %d lines, want one at warn within the minute:\n%s", len(foreign), strings.Join(foreign, "\n"))
	}
	requireLogLine(t, logs, "level=WARN", "project=OTHER", "request="+other)
	requireLogLine(t, logs, "level=WARN", "event_id=undecodable-request")
}

// The daemon's copies of the request's subject, its age and its member names are the contract's:
// the subject builds every row the shared subject fixture holds for legionStateRequestedSubject,
// the age is the fixture legion-state-snapshot.json's requestMaxAgeMs, which gen-go.ts writes from
// LEGION_STATE_REQUEST_MAX_AGE_MS, and a request written from the daemon's own payload is the
// golden state-snapshot-request.json, which packages/contracts/src/legion-api.test.ts parses
// through legionStateRequest, a schema that refuses a member it does not name; the daemon's
// decode reads that golden back to the same request.
func TestTheSnapshotRequestIsTheContracts(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(contractsFixture("subject-project.json"))
	if err != nil {
		t.Fatalf("read the subject fixture: %v", err)
	}
	var subjects struct {
		Builders []struct {
			Fn   string   `json:"fn"`
			Args []string `json:"args"`
			Want string   `json:"want"`
		} `json:"builders"`
	}
	if err := json.Unmarshal(raw, &subjects); err != nil {
		t.Fatalf("decode the subject fixture: %v", err)
	}
	rows := 0
	for _, row := range subjects.Builders {
		if row.Fn != "legionStateRequestedSubject" {
			continue
		}
		rows++
		if len(row.Args) != 1 {
			t.Fatalf("the fixture's legionStateRequestedSubject row takes %d arguments %q, want the one project key", len(row.Args), row.Args)
		}
		if got := stateRequestSubject(row.Args[0]); got != row.Want {
			t.Errorf("stateRequestSubject(%q) = %q, want the contract's %q", row.Args[0], got, row.Want)
		}
	}
	if rows == 0 {
		t.Fatal("the subject fixture has no legionStateRequestedSubject row to hold stateRequestSubject to")
	}

	raw, err = os.ReadFile(contractsFixture("legion-state-snapshot.json"))
	if err != nil {
		t.Fatalf("read the snapshot fixture: %v", err)
	}
	var bounds struct {
		RequestMaxAgeMs *int64 `json:"requestMaxAgeMs"`
	}
	if err := json.Unmarshal(raw, &bounds); err != nil {
		t.Fatalf("decode the snapshot fixture: %v", err)
	}
	if bounds.RequestMaxAgeMs == nil || time.Duration(*bounds.RequestMaxAgeMs)*time.Millisecond != StateRequestMaxAge {
		t.Fatalf("the snapshot fixture's requestMaxAgeMs = %v, want the daemon's StateRequestMaxAge, %s", bounds.RequestMaxAgeMs, StateRequestMaxAge)
	}

	request := stateRequestPayload{Project: "INFRA", RequestID: "5b0e8c1d-2f3a-4b6c-8d9e-0a1b2c3d4e5f", RequestedAt: time.Date(2026, 12, 11, 21, 4, 12, 0, time.UTC)}
	path := filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-api", stateRequestGoldenName)
	testgolden.Check(t, path, request, *updateGolden, "go test ./internal/intake/ -run '^TestTheSnapshotRequestIsTheContracts$' -update")
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	read, err := decodeStateRequestPayload(written)
	if err != nil || read.Project != request.Project || read.RequestID != request.RequestID || !read.RequestedAt.Equal(request.RequestedAt) {
		t.Fatalf("the daemon reads %s as %+v, %v; want %+v", stateRequestGoldenName, read, err, request)
	}
}
