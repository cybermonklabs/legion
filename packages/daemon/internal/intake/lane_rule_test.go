package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/laneaccept"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The readers of Dispatch's lane and GitHub's lane take a message only as its one publisher
// publishes it: the envelope on its own topic, under the Nats-Msg-Id the bus puts on it
// (laneaccept.MsgID). Any user that may make a JetStream API request can have the notification
// stream store a copy of its choosing on these lanes, by naming a lane subject as the reply of a
// direct get of a key it wrote. Such a copy carries the direct get's headers, or none at all when
// the request asks for none ({"no_hdr":true}), and so never the publisher's id.

// laneDuplicateWindow is the shortest duplicate window nats-server takes, which a test that has a
// genuine message stored a second time waits out before it has it copied.
const laneDuplicateWindow = 100 * time.Millisecond

// laneJetStream is a notification stream as testJetStream makes it, with the duplicate window
// duplicates (none is the server's default of two minutes), and the connection under it.
func laneJetStream(t *testing.T, duplicates time.Duration) (jetstream.JetStream, jetstream.Stream) {
	t.Helper()
	js := testnats.JetStream(t)
	return js, testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}, Duplicates: duplicates})
}

// laneContext bounds a request of the row's to the test binary's deadline less the margin its
// failure needs (testwait.Remaining), in place of the five seconds nats.go gives a request with no
// deadline, so a server the machine holds is waited out.
func laneContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(context.Background(), testwait.Remaining(t))
}

// publishMessage publishes message whole, its headers with it, and returns the stream's
// acknowledgement, waiting for the server as publish does.
func publishMessage(t *testing.T, js jetstream.JetStream, message *nats.Msg) *jetstream.PubAck {
	t.Helper()
	ctx, cancel := laneContext(t)
	defer cancel()
	ack, err := js.PublishMsg(ctx, message)
	if err != nil {
		t.Fatalf("publish %s: %v", message.Subject, err)
	}
	return ack
}

// storedOn is every message stream holds under subject, in stream order.
func storedOn(t *testing.T, stream jetstream.Stream, subject string) []*jetstream.RawStreamMsg {
	t.Helper()
	ctx, cancel := laneContext(t)
	defer cancel()
	var stored []*jetstream.RawStreamMsg
	for seq := uint64(1); ; {
		message, err := stream.GetMsg(ctx, seq, jetstream.WithGetMsgSubject(subject))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return stored
		}
		if err != nil {
			t.Fatalf("read the messages stored under %s: %v", subject, err)
		}
		stored = append(stored, message)
		seq = message.Sequence + 1
	}
}

// awaitStored waits until stream holds want messages under subject, and answers them.
func awaitStored(t *testing.T, stream jetstream.Stream, subject string, want int) []*jetstream.RawStreamMsg {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d messages stored under %s", want, subject), func() ([]*jetstream.RawStreamMsg, bool) {
		stored := storedOn(t, stream, subject)
		return stored, len(stored) >= want
	})
}

// forgedBucket is the key-value bucket a forger writes the bodies it has direct-got onto a lane
// into. A bucket's stream answers direct gets.
const forgedBucket = "forged"

// directGetOnto has the notification stream store body under lane as an answer to a direct get:
// it writes body under key of forgedBucket, then asks the bucket's stream for the key's last
// message with lane as the reply, which the server publishes the answer on. With noHeaders the
// request asks for the answer with no header ({"no_hdr":true}). It answers the copy the stream
// stored.
func directGetOnto(t *testing.T, js jetstream.JetStream, stream jetstream.Stream, lane, key string, body []byte, noHeaders bool) *jetstream.RawStreamMsg {
	t.Helper()
	ctx, cancel := laneContext(t)
	defer cancel()
	bucket, err := js.CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: forgedBucket})
	if err != nil {
		t.Fatalf("create the bucket %s: %v", forgedBucket, err)
	}
	if _, err := bucket.Put(ctx, key, body); err != nil {
		t.Fatalf("write %s to the bucket %s: %v", key, forgedBucket, err)
	}
	var request []byte
	if noHeaders {
		request = []byte(`{"no_hdr":true}`)
	}
	before := len(storedOn(t, stream, lane))
	conn := js.Conn()
	if err := conn.PublishRequest("$JS.API.DIRECT.GET.KV_"+forgedBucket+".$KV."+forgedBucket+"."+key, lane, request); err != nil {
		t.Fatalf("direct-get %s onto %s: %v", key, lane, err)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the direct get of %s: %v", key, err)
	}
	stored := awaitStored(t, stream, lane, before+1)
	return stored[len(stored)-1]
}

// replayStored has the notification stream store again the message stream holds under subject,
// as any user that may pull from a consumer of the stream can: a pull from a consumer it makes on
// that subject, with the subject as the pull's reply, which the server delivers the stored
// message on with its own headers. The stream's duplicate window, which the caller made
// laneDuplicateWindow, is waited out first, since inside it the stream drops the copy as the
// message it holds. It answers the messages stored under subject once the copy is among them.
func replayStored(t *testing.T, js jetstream.JetStream, stream jetstream.Stream, subject string) []*jetstream.RawStreamMsg {
	t.Helper()
	ctx, cancel := laneContext(t)
	defer cancel()
	before := len(storedOn(t, stream, subject))
	// A lower bound on the time since the message was stored, which no load shortens.
	time.Sleep(2 * laneDuplicateWindow)
	const durable = "replay"
	if _, err := js.CreateOrUpdateConsumer(ctx, notificationStream, jetstream.ConsumerConfig{
		Durable: durable, FilterSubject: subject, AckPolicy: jetstream.AckNonePolicy, DeliverPolicy: jetstream.DeliverAllPolicy,
	}); err != nil {
		t.Fatalf("create the consumer the replay pulls from: %v", err)
	}
	conn := js.Conn()
	if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+notificationStream+"."+durable, subject, []byte(`{"batch":1}`)); err != nil {
		t.Fatalf("pull %s onto itself: %v", subject, err)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the pull of %s: %v", subject, err)
	}
	return awaitStored(t, stream, subject, before+1)
}

// processedIDs is the id of every fact of source processed_events holds, sorted.
func processedIDs(t *testing.T, pool *pgxpool.Pool, source string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select event_id from processed_events where source = $1`, source)
	if err != nil {
		t.Fatalf("read processed_events: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read processed_events: %v", err)
	}
	slices.Sort(ids)
	return ids
}

// takesOnlyGenuine is the row of TestTheIssueIntakeTakesOnlyGenuinePublishes and
// TestTheRepositoryIntakeTakesOnlyGenuinePublishes: a forged copy direct-got onto lane with
// headers, one direct-got with none, and the genuine publish of genuine, each a captured envelope
// of a fact the consumer applies, published in that order. Only the genuine publish is applied:
// processed_events holds its id alone, the consumer is past all three, and each forged copy is
// logged as refused for reader, with its reason.
type takesOnlyGenuine struct {
	consumer, source, reader string
	headers, noHeaders       laneCopy
	genuine                  laneCopy
}

// laneCopy is one message of the row: its subject, its captured envelope and the id its fact is
// applied under.
type laneCopy struct {
	subject string
	data    []byte
	factID  string
}

func (row takesOnlyGenuine) run(t *testing.T) {
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := laneJetStream(t, 0)
	var logs lockedBuffer
	spec := consumerSpec(&logs)
	stop := startConsume(t, js, spec, pool, writeHandler("applied", nil))
	defer stop()

	withHeaders := directGetOnto(t, js, stream, row.headers.subject, "with-headers", row.headers.data, false)
	if withHeaders.Header.Get("Nats-Stream") == "" || withHeaders.Header.Get(nats.MsgIdHdr) != "" {
		t.Fatalf("the direct get stored under %s carries the headers %v, want the direct get's own and no Nats-Msg-Id", row.headers.subject, withHeaders.Header)
	}
	withNone := directGetOnto(t, js, stream, row.noHeaders.subject, "no-headers", row.noHeaders.data, true)
	if len(withNone.Header) != 0 {
		t.Fatalf("the no_hdr direct get stored under %s carries the headers %v, want none", row.noHeaders.subject, withNone.Header)
	}
	last := publish(t, js, row.genuine.subject, row.genuine.data)
	assertAcknowledgedThrough(t, stream, row.consumer, last)

	if got, want := processedIDs(t, pool, row.source), []string{row.genuine.factID}; !slices.Equal(got, want) {
		t.Fatalf("processed_events holds %q of %s, want %q: the genuine publish alone, and neither forged copy (%s, %s)",
			got, row.source, want, row.headers.factID, row.noHeaders.factID)
	}
	if got := writeCount(t, pool); got != 1 {
		t.Fatalf("the handler ran %d times, want once, for the genuine publish", got)
	}
	for _, refused := range []struct {
		subject string
		reason  laneaccept.Reason
	}{{row.headers.subject, laneaccept.DirectGetHeader}, {row.noHeaders.subject, laneaccept.MsgIDMismatch}} {
		if !slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
			return strings.Contains(line, "reader="+row.reader) && strings.Contains(line, "reason="+string(refused.reason)) &&
				strings.Contains(line, "subject="+refused.subject)
		}) {
			t.Errorf("the log holds no line refusing the copy on %s as %s for reader %s:\n%s", refused.subject, refused.reason, row.reader, logs.String())
		}
	}
}

// The Legion daemon's issue intake (the Dispatch durable) applies a Dispatch event only as
// Dispatch publishes it. A copy direct-got onto an issue's subject with the direct get's headers
// is refused as direct_get_header, and one with no header as msg_id; the genuine publish beside
// them is applied. Each forged copy names an event the fake Dispatch stores, so the read-back
// would apply it.
func TestTheIssueIntakeTakesOnlyGenuinePublishes(t *testing.T) {
	t.Parallel()
	takesOnlyGenuine{
		consumer: dispatchConsumerName("CAPTURE"), source: "dispatch", reader: "daemon_issue",
		headers: laneCopy{"notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t), "dispatch-24"},
		noHeaders: laneCopy{"notifications.dispatch.issue.CAPTURE-12.issue.updated",
			capturedDispatchEnvelope(t, "issue-updated-resolved-only.json"), "dispatch-194"},
		genuine: laneCopy{"notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t), "dispatch-15"},
	}.run(t)
}

// The Legion daemon's repository intake (the GitHub durable) applies a GitHub event only as the
// webhook listener publishes it: a push direct-got onto its subject with the direct get's headers
// is refused as direct_get_header, a push to the base with no header as msg_id, and the genuine
// pull request beside them is applied.
func TestTheRepositoryIntakeTakesOnlyGenuinePublishes(t *testing.T) {
	t.Parallel()
	takesOnlyGenuine{
		consumer: githubConsumerName("CAPTURE"), source: "github", reader: "daemon_repository",
		headers:   laneCopy{"notifications.github.sjawhar.legion.push.branch.legion/LEGION-208", capturedGitHubEnvelope(t, "push.json"), "github.task315-push"},
		noHeaders: laneCopy{"notifications.github.sjawhar.legion.push.branch.main", capturedGitHubEnvelope(t, "push-base.json"), "github.task714-push-base"},
		genuine:   laneCopy{"notifications.github.sjawhar.legion.pr.42", capturedGitHubEnvelope(t, "pr-opened.json"), "github.task315-pr-opened"},
	}.run(t)
}

// capturedDispatchEnvelope is the captured Dispatch envelope of testdata/dispatch named name.
func capturedDispatchEnvelope(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "dispatch", name))
	if err != nil {
		t.Fatalf("read captured Dispatch envelope %s: %v", name, err)
	}
	return data
}

// appliesReplayOnce is the row of the replay tests: genuine published as its publisher publishes
// it and applied, then stored a second time, its headers kept, by a pull with its reply on its own
// subject past the stream's duplicate window. The copy is the genuine envelope under the genuine
// id, so the lane's rule takes it; the fact is applied once all the same.
func appliesReplayOnce(t *testing.T, consumer, source string, genuine laneCopy) {
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := laneJetStream(t, laneDuplicateWindow)
	spec := consumerSpec(&lockedBuffer{})
	stop := startConsume(t, js, spec, pool, writeHandler("applied", nil))
	defer stop()

	first := publish(t, js, genuine.subject, genuine.data)
	assertAcknowledgedThrough(t, stream, consumer, first)
	if got := writeCount(t, pool); got != 1 {
		t.Fatalf("the handler ran %d times for the genuine publish, want once", got)
	}
	stored := replayStored(t, js, stream, genuine.subject)
	if len(stored) != 2 || stored[1].Header.Get(nats.MsgIdHdr) != stored[0].Header.Get(nats.MsgIdHdr) || string(stored[1].Data) != string(stored[0].Data) {
		t.Fatalf("the stream holds %d messages under %s, want the genuine publish and its copy, under one Nats-Msg-Id and with one body", len(stored), genuine.subject)
	}
	assertAcknowledgedThrough(t, stream, consumer, &jetstream.PubAck{Stream: notificationStream, Sequence: stored[1].Sequence})
	if got := writeCount(t, pool); got != 1 {
		t.Fatalf("the handler ran %d times, want once: the copy stored again is the fact applied already", got)
	}
	if got, want := processedIDs(t, pool, source), []string{genuine.factID}; !slices.Equal(got, want) {
		t.Fatalf("processed_events holds %q of %s, want %q", got, source, want)
	}
}

// The issue intake applies a Dispatch event stored a second time, by a pull of the genuine
// message with its reply on the message's own subject, once.
func TestTheIssueIntakeAppliesAReplayedGenuineCopyOnce(t *testing.T) {
	t.Parallel()
	appliesReplayOnce(t, dispatchConsumerName("CAPTURE"), "dispatch",
		laneCopy{"notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t), "dispatch-15"})
}

// The repository intake applies a GitHub event stored a second time, by a pull of the genuine
// message with its reply on the message's own subject, once: the copy carries the delivery's
// dedupe key, under which processed_events holds the fact applied.
func TestTheRepositoryIntakeAppliesAReplayedGenuineCopyOnce(t *testing.T) {
	t.Parallel()
	appliesReplayOnce(t, githubConsumerName("CAPTURE"), "github",
		laneCopy{"notifications.github.sjawhar.legion.push.branch.main", capturedGitHubEnvelope(t, "push-base.json"), "github.task714-push-base"})
}

// A user that may publish a subject the notification stream stores, an agent's own, plants a
// Dispatch event's Nats-Msg-Id there, and the stream answers Dispatch's publish under that id as a
// duplicate of the plant. Dispatch's publisher then republishes the event under the republish id
// of the plant's sequence (laneaccept.RepublishMsgID). The issue intake applies that republish,
// once; the plant, on the agent's subject, is no message of the Dispatch durable.
func TestTheIssueIntakeAppliesADispatchRepublishOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := laneJetStream(t, 0)
	spec := consumerSpec(&lockedBuffer{})
	stop := startConsume(t, js, spec, pool, writeHandler("applied", nil))
	defer stop()

	const subject = "notifications.dispatch.issue.CAPTURE-4.issue.created"
	genuine := testnats.LaneMessage(subject, capturedIssueCreatedEnvelope(t))
	id := genuine.Header.Get(nats.MsgIdHdr)
	if id == "" {
		t.Fatal("the genuine publish carries no Nats-Msg-Id")
	}
	plant := publishMessage(t, js, &nats.Msg{Subject: "notifications.agent.x", Data: genuine.Data, Header: nats.Header{nats.MsgIdHdr: {id}}})
	if suppressed := publishMessage(t, js, genuine); !suppressed.Duplicate || suppressed.Sequence != plant.Sequence {
		t.Fatalf("the stream answered the publish under the planted id %q with %+v, want a duplicate of the plant at %d", id, suppressed, plant.Sequence)
	}
	republish := testnats.LaneMessage(subject, capturedIssueCreatedEnvelope(t))
	republish.Header.Set(nats.MsgIdHdr, laneaccept.RepublishMsgID(id, plant.Sequence))
	last := publishMessage(t, js, republish)
	if last.Duplicate {
		t.Fatalf("the stream answered the republish as a duplicate: %+v", last)
	}
	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), last)
	if stored := storedOn(t, stream, subject); len(stored) != 1 || stored[0].Sequence != last.Sequence {
		t.Fatalf("the stream holds %d messages under %s, want the republish alone", len(stored), subject)
	}
	if got := writeCount(t, pool); got != 1 {
		t.Fatalf("the handler ran %d times, want once, for the republish", got)
	}
	if got, want := processedIDs(t, pool, "dispatch"), []string{"dispatch-24"}; !slices.Equal(got, want) {
		t.Fatalf("processed_events holds %q of dispatch, want %q", got, want)
	}
}

// githubDelivery is a GitHub delivery's envelope as the webhook listener writes it: a new event
// id, the delivery's GUID as its source event id and in its dedupe key, and payload.
func githubDelivery(t *testing.T, subject, guid string, payload any) []byte {
	t.Helper()
	text, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(listenerwire.Envelope{EventID: guid + "-event", Source: "github", SourceEventID: guid, Topic: subject,
		DedupeKey: "github." + guid, IssuedAt: 1, PayloadSummary: "workflow run completed", Payload: string(text), TraceID: guid + "-trace"})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A failed run of a watched workflow, stored a second time by a pull of the genuine message with
// its reply on the message's own subject, sends its alert once. The topic's stand-in, unlike the
// alert sink, keeps no claim of a key for the day, so each publish it counts is one the sink
// would post again on a later day of the stream's 72 hours.
func TestAReplayedFailedWatchedRunSendsNoSecondAlert(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := laneJetStream(t, laneDuplicateWindow)
	var logs lockedBuffer
	spec := consumerSpec(&logs)
	spec.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	topic := &alertTopic{}
	spec.Alerts = alertRoute(t, spec.Logger, topic)
	spec.WatchedWorkflows = []config.WatchedWorkflow{
		{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}},
	}
	stop := startConsume(t, js, spec, pool)
	defer stop()

	const nightly = "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
	var run map[string]any
	if err := json.Unmarshal([]byte(mustPayload(t, watchedRunEnvelope(t, "golden", map[string]any{
		"repo": "acme/gadgets", "path": ".github/workflows/nightly.yaml", "event": "schedule", "conclusion": "failure", "run_id": "71",
	}))), &run); err != nil {
		t.Fatal(err)
	}
	first := publish(t, js, nightly, githubDelivery(t, nightly, "0b9e6f3a-2d1c-11f1-9a4e-000000000071", run))
	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), first)
	if attempts, taken := topic.state(); attempts != 1 || len(taken) != 1 || taken[0]["key"] != "legion/CAPTURE/run/acme/gadgets/71/1" {
		t.Fatalf("the topic saw %d publishes and took %v, want the run's alert once", attempts, taken)
	}

	stored := replayStored(t, js, stream, nightly)
	if len(stored) != 2 || stored[1].Header.Get(nats.MsgIdHdr) != stored[0].Header.Get(nats.MsgIdHdr) {
		t.Fatalf("the stream holds %d messages under %s, want the genuine publish and its copy under one Nats-Msg-Id", len(stored), nightly)
	}
	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), &jetstream.PubAck{Stream: notificationStream, Sequence: stored[1].Sequence})
	if attempts, taken := topic.state(); attempts != 1 || len(taken) != 1 {
		t.Fatalf("the topic saw %d publishes and took %d alerts, want the run's one alert: its copy stored again sent another", attempts, len(taken))
	}
}

// mustPayload is the payload field of the envelope data.
func mustPayload(t *testing.T, data []byte) string {
	t.Helper()
	var envelope listenerwire.Envelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.Payload
}
