package bus

import (
	"context"
	"errors"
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
// records, and the row's per-notice size must be the larger: the row's byte limit is that size
// times its message limit.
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
	if config := row.Config(); config.MaxBytes != config.MaxMsgs*topology.KeptNoticeLargestBytes {
		t.Errorf("the row's byte limit %d is not its message limit %d times %d", config.MaxBytes, config.MaxMsgs, topology.KeptNoticeLargestBytes)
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
	if _, err := client.TakeKeptNotices(ctx, 10); !errors.Is(err, ErrCIPullRefused) {
		t.Fatalf("a take with no durable = %v, want ErrCIPullRefused", err)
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
