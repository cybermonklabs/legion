package bus

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

func keptNoticesRow(t *testing.T) topology.Store {
	t.Helper()
	for _, row := range topology.Declared() {
		if row.Name() == topology.KeptNoticesStream {
			return row
		}
	}
	t.Fatalf("the topology declares no %s", topology.KeptNoticesStream)
	return topology.Store{}
}

func keptNoticesClient(t *testing.T) (*Client, context.Context) {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return client, ctx
}

func makeKeptNotices(t *testing.T, client *Client, withDurable bool) {
	t.Helper()
	row := keptNoticesRow(t)
	config := row.Config()
	config.Replicas, config.MaxBytes = 1, 64<<20
	if _, err := client.JS().AddStream(&config); err != nil {
		t.Fatalf("make %s from its row: %v", config.Name, err)
	}
	if !withDurable {
		return
	}
	durable := row.Consumers[0].Config
	if _, err := client.JS().AddConsumer(config.Name, &durable); err != nil {
		t.Fatalf("make %s from its row: %v", durable.Durable, err)
	}
}

// TestTheLargestKeptNoticeTakesItsRowsSize stores the largest expiry notice and the largest
// given-up notice a listener writes, each with a 64-character role, 20-digit sequences and, for the
// given-up notice, the longest reason (KeptGivenUpBelowFloor), and, for the expiry notice of a
// delivery's copy, a dedupe key of publish. and a 128-character idempotency key,
// on a stream made from the kept-notices row, through the bus's own publish, and reads how many
// bytes the stream holds after each. Each must take exactly the size the row's sizing input
// records, and the row's per-notice size must be the larger.
func TestTheLargestKeptNoticeTakesItsRowsSize(t *testing.T) {
	t.Parallel()
	client, ctx := keptNoticesClient(t)
	makeKeptNotices(t, client, false)
	row := keptNoticesRow(t)
	if row.Limit == nil || len(row.Limit.Loads) != 2 {
		t.Fatalf("the row's sizing input is %+v, want the expiry and the given-up loads", row.Limit)
	}
	recorded := map[string]string{}
	for _, load := range row.Limit.Loads {
		recorded[load.Kind] = load.Size.Value
	}
	role := strings.Repeat("r", 64)
	const sequence = uint64(18446744073709551615)
	const at = int64(1798000000000)
	held := func() uint64 {
		t.Helper()
		info, err := client.JS().StreamInfo(topology.KeptNoticesStream, nats.Context(ctx))
		if err != nil {
			t.Fatalf("read %s: %v", topology.KeptNoticesStream, err)
		}
		return info.State.Bytes
	}
	expiry := KeptCopyExpiry{
		EventID: strings.Repeat("e", 36), SourceEventID: "dispatch-post:comment:" + strings.Repeat("u", 36), Role: role,
		Attempt: 99, DedupeKey: PublishDedupePrefix + strings.Repeat("k", 128), Sequence: sequence,
		KeptAt: at, DroppedAt: at, ForwardUnconfirmed: true, KeepFor: (179 * time.Minute).String(),
	}
	if err := client.PublishKeptCopyExpiry(ctx, expiry); err != nil {
		t.Fatalf("store the largest expiry notice: %v", err)
	}
	expiryBytes := held()
	givenUp := KeptLaneGivenUp{
		Stream: strings.Repeat("a", 32), Role: role, KeepFor: (179 * time.Minute).String(), Cursor: sequence,
		From: sequence, Through: sequence, Reason: KeptGivenUpBelowFloor, Floor: sequence, FloorAt: at, GivenUpAt: at,
		Claiming: sequence, ForwardUnconfirmed: sequence,
	}
	if err := client.PublishKeptLaneGivenUp(ctx, givenUp); err != nil {
		t.Fatalf("store the largest given-up notice: %v", err)
	}
	givenUpBytes := held() - expiryBytes
	t.Logf("the largest expiry notice takes %d bytes, the largest given-up notice %d", expiryBytes, givenUpBytes)
	if got := strconv.FormatUint(expiryBytes, 10); got != recorded["expiry notices"] {
		t.Errorf("the largest expiry notice takes %s bytes, the row records %s", got, recorded["expiry notices"])
	}
	if got := strconv.FormatUint(givenUpBytes, 10); got != recorded["given-up notices"] {
		t.Errorf("the largest given-up notice takes %s bytes, the row records %s", got, recorded["given-up notices"])
	}
	if largest := max(expiryBytes, givenUpBytes); largest != topology.KeptNoticeLargestBytes {
		t.Errorf("the largest notice takes %d bytes, the row sizes each at %d", largest, topology.KeptNoticeLargestBytes)
	}
}

// TestANoticeTheMissingKeptNoticesStreamCannotStoreIsUnavailable stores each notice while the hub
// holds the notification stream and no kept-notices stream. Each publish must fail with
// ErrKeptNoticesUnavailable; the given-up notice must be stored nowhere, and the expiry notice only
// on its old subject, which the earlier Dispatch release reads. Once the stream is made from its
// row, the same two publishes must succeed and the stream must hold one of each: the control that
// the refusal came from the missing stream.
func TestANoticeTheMissingKeptNoticesStreamCannotStoreIsUnavailable(t *testing.T) {
	t.Parallel()
	client, ctx := keptNoticesClient(t)
	const role = "notices-unavailable"
	expiry := KeptCopyExpiry{EventID: "e", SourceEventID: "1", Role: role, Attempt: 1, DedupeKey: "d", Sequence: 7, KeptAt: 1, DroppedAt: 2}
	givenUp := KeptLaneGivenUp{Stream: "s", Role: role, Cursor: 3, From: 4, Through: 5, Floor: 6, GivenUpAt: 7}
	if err := client.PublishKeptLaneGivenUp(ctx, givenUp); !errors.Is(err, ErrKeptNoticesUnavailable) {
		t.Fatalf("a given-up notice with no kept-notices stream = %v, want ErrKeptNoticesUnavailable", err)
	}
	if err := client.PublishKeptCopyExpiry(ctx, expiry); !errors.Is(err, ErrKeptNoticesUnavailable) {
		t.Fatalf("an expiry notice with no kept-notices stream = %v, want ErrKeptNoticesUnavailable", err)
	}
	info, err := client.JS().StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: KeptTopicPrefix + ">"}, nats.Context(ctx))
	if err != nil {
		t.Fatalf("read %s's kept subjects: %v", Stream, err)
	}
	if want := map[string]uint64{KeptExpiredSubject(role): 1}; len(info.State.Subjects) != 1 || info.State.Subjects[KeptExpiredSubject(role)] != 1 {
		t.Fatalf("%s holds %v under the kept prefix, want %v: the expiry notice on its old subject and nothing else", Stream, info.State.Subjects, want)
	}

	makeKeptNotices(t, client, true)
	if err := client.PublishKeptLaneGivenUp(ctx, givenUp); err != nil {
		t.Fatalf("a given-up notice once the stream exists: %v", err)
	}
	if err := client.PublishKeptCopyExpiry(ctx, expiry); err != nil {
		t.Fatalf("an expiry notice once the stream exists: %v", err)
	}
	stored, err := client.JS().StreamInfo(topology.KeptNoticesStream, &nats.StreamInfoRequest{SubjectsFilter: ">"}, nats.Context(ctx))
	if err != nil {
		t.Fatalf("read %s: %v", topology.KeptNoticesStream, err)
	}
	if got := stored.State.Subjects; len(got) != 2 || got[KeptNoticeGivenUpSubject(role)] != 1 || got[KeptNoticeExpiredSubject(role)] != 1 {
		t.Fatalf("%s holds %v, want one notice of each kind", topology.KeptNoticesStream, got)
	}
}

// TestTwoEventsExpiredAtOneReusedSequenceEachStoreANotice stores the expiry notice of event A at
// role reviewer's copy 42, then the notice of event B at the same sequence, as after the
// notification stream was restored to a snapshot before 42 or made again and B was stored there,
// within the kept-notices stream's duplicate window. Dispatch's durable must hand over both
// notices, A's and then B's: a message id that names only the role and the sequence makes the
// stream answer B's publish with A's stored notice, and B's copy ends with no notice of its own.
// The control repeats A's notice, which the stream stores once.
func TestTwoEventsExpiredAtOneReusedSequenceEachStoreANotice(t *testing.T) {
	t.Parallel()
	client, ctx := keptNoticesClient(t)
	makeKeptNotices(t, client, true)
	const role = "reviewer"
	a := KeptCopyExpiry{EventID: "event-a", SourceEventID: "1", Role: role, Attempt: 1, DedupeKey: "d-a", Sequence: 42, KeptAt: 1, DroppedAt: 2}
	b := KeptCopyExpiry{EventID: "event-b", SourceEventID: "2", Role: role, Attempt: 1, DedupeKey: "d-b", Sequence: 42, KeptAt: 3, DroppedAt: 4}
	for _, notice := range []KeptCopyExpiry{a, a, b} {
		if err := client.PublishKeptCopyExpiry(ctx, notice); err != nil {
			t.Fatalf("store the expiry notice of event %s at %d: %v", notice.EventID, notice.Sequence, err)
		}
	}
	taken, err := client.TakeKeptNotices(ctx, 10)
	if err != nil {
		t.Fatalf("take the notices: %v", err)
	}
	var events []string
	for _, msg := range taken {
		var notice KeptCopyExpiry
		if err := json.Unmarshal(msg.Data, &notice); err != nil {
			t.Fatalf("decode the notice at %d: %v", msg.StreamSeq, err)
		}
		events = append(events, notice.EventID)
	}
	if want := []string{a.EventID, b.EventID}; !slices.Equal(events, want) {
		t.Fatalf("Dispatch's durable hands over the notices of events %v, want %v: one notice for each event expired at sequence %d", events, want, a.Sequence)
	}
}

// TestDispatchsKeptNoticesDurableIsMadeFromItsRowAtTheStreamsFirstMessage recreates the
// kept-notices stream empty, as the topology Job does after a whole-store loss, first without
// Dispatch's durable. A take must be refused, EnsureKeptNoticesDurable must make the durable from
// the row, and a take must then answer the stream's first message, stored before the durable
// existed. With no stream at all, EnsureKeptNoticesDurable must answer ErrKeptNoticesUnavailable.
func TestDispatchsKeptNoticesDurableIsMadeFromItsRowAtTheStreamsFirstMessage(t *testing.T) {
	t.Parallel()
	client, ctx := keptNoticesClient(t)
	if err := client.EnsureKeptNoticesDurable(ctx); !errors.Is(err, ErrKeptNoticesUnavailable) {
		t.Fatalf("EnsureKeptNoticesDurable with no stream = %v, want ErrKeptNoticesUnavailable", err)
	}
	makeKeptNotices(t, client, false)
	notice := KeptLaneGivenUp{Stream: "s", Role: "durable-made", Cursor: 1, From: 2, Through: 3, Floor: 4, GivenUpAt: 5}
	if err := client.PublishKeptLaneGivenUp(ctx, notice); err != nil {
		t.Fatalf("store a notice: %v", err)
	}
	if _, err := client.TakeKeptNotices(ctx, 10); !errors.Is(err, nats.ErrNoResponders) {
		t.Fatalf("a take with no durable = %v, want %v", err, nats.ErrNoResponders)
	}
	if err := client.EnsureKeptNoticesDurable(ctx); err != nil {
		t.Fatalf("make the durable from its row: %v", err)
	}
	if err := client.EnsureKeptNoticesDurable(ctx); err != nil {
		t.Fatalf("EnsureKeptNoticesDurable with the durable made: %v", err)
	}
	taken, err := client.TakeKeptNotices(ctx, 10)
	if err != nil || len(taken) != 1 || taken[0].StreamSeq != 1 || taken[0].Subject != KeptNoticeGivenUpSubject(notice.Role) {
		t.Fatalf("the first take = %+v, %v; want the notice at sequence 1", taken, err)
	}
	if err := taken[0].Ack(); err != nil {
		t.Fatalf("acknowledge the notice: %v", err)
	}
}

// TestATakeFromADurableThatHoldsNoNoticeAnswersBeforeItsWait takes Dispatch's kept notices from a
// durable that holds none, as on most expiry passes. The take must answer no notice and no error
// before the pull's wait: the server holds a no_wait pull that names an expiry until that expiry on
// a consumer that holds nothing, so the take names keptNoticesPullHold, not the wait. The control
// stores one notice just before a take, which the take must hand over: a no_wait pull with no expiry
// can miss it, since the stream signals its consumers after it answers the publish.
func TestATakeFromADurableThatHoldsNoNoticeAnswersBeforeItsWait(t *testing.T) {
	t.Parallel()
	client, ctx := keptNoticesClient(t)
	makeKeptNotices(t, client, true)
	began := time.Now()
	taken, err := client.TakeKeptNotices(ctx, 10)
	took := time.Since(began)
	if err != nil || len(taken) != 0 {
		t.Fatalf("a take from a durable that holds no notice = %d notices, %v; want none and no error", len(taken), err)
	}
	if took >= keptNoticesPullWait {
		t.Errorf("the take from a durable that holds no notice answered after %v, want it before the pull's wait of %v", took, keptNoticesPullWait)
	}
	notice := KeptLaneGivenUp{Stream: "s", Role: "at-once", Cursor: 1, From: 2, Through: 3, Floor: 4, GivenUpAt: 5}
	if err := client.PublishKeptLaneGivenUp(ctx, notice); err != nil {
		t.Fatalf("store a notice: %v", err)
	}
	taken, err = client.TakeKeptNotices(ctx, 10)
	if err != nil || len(taken) != 1 || taken[0].Subject != KeptNoticeGivenUpSubject(notice.Role) {
		t.Fatalf("the take after a notice was stored = %+v, %v; want the notice", taken, err)
	}
}

// TestATakeNothingAnswersFails freezes the client's connection to the hub, as a connection that went
// silent, and takes Dispatch's kept notices. The take must fail with ErrKeptNoticesUnanswered within
// the pull's wait and its margin: a take that answers no notice and no error there ends the expiry
// pass clean before its watcher probes the connection (outbox passKeptExpiriesWhileNATSAnswers), and
// the silent holder keeps the publisher hold. The controls are the takes on the live connection
// before the freeze and after the thaw, which must answer no notice and no error.
func TestATakeNothingAnswersFails(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	makeKeptNotices(t, client, true)
	if taken, err := client.TakeKeptNotices(ctx, 10); err != nil || len(taken) != 0 {
		t.Fatalf("a take on the live connection = %d notices, %v; want none and no error", len(taken), err)
	}

	thaw := server.Freeze(t)
	began := time.Now()
	taken, err := client.TakeKeptNotices(ctx, 10)
	took := time.Since(began)
	thaw()
	if !errors.Is(err, ErrKeptNoticesUnanswered) || len(taken) != 0 {
		t.Fatalf("a take on a silent connection = %d notices, %v; want none and ErrKeptNoticesUnanswered", len(taken), err)
	}
	if limit := keptNoticesPullWait + pullMargin + 2*time.Second; took > limit {
		t.Errorf("the take on a silent connection answered after %v, past %v", took, limit)
	}
	if !client.Connected() {
		t.Fatal("the client lost its connection while frozen; the test proves nothing about a current one")
	}
	if taken, err := client.TakeKeptNotices(ctx, 10); err != nil || len(taken) != 0 {
		t.Fatalf("a take after the thaw = %d notices, %v; want none and no error", len(taken), err)
	}
}
