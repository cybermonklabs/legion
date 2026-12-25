package streams

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/internal/bus"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// DrainWait is how long a held command's Lower waits for the context source to land what it holds. A
// hold restarts each server, after which nats-server takes a source up again at its 10-second health
// check, with backoff, so the wait leaves several tries and the copies' own time.
const DrainWait = 2 * time.Minute

const (
	contextStream         = "KV_" + native.ContextRecordsBucket
	contextConsumerPrefix = "envoy_context_heads_"
	drainPoll             = 250 * time.Millisecond
)

var contextTransforms = []nats.SubjectTransformConfig{
	{Source: "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + ".*.*", Destination: native.ContextPrefix + "{{wildcard(1)}}.{{wildcard(2)}}"},
	{Source: native.ContextSyncKeySubject, Destination: native.ContextSyncSubject},
}

// Drain is what Lower did about the context source, by which nats-server copies the heads of
// KV_envoy_context_records into ENVOY_NOTIFICATIONS with no client, so that no hold stops it.
type Drain struct {
	// Skipped is why Lower drained nothing, "" where it drained the source or stopped at that.
	Skipped string `json:"skipped,omitempty"`
	// Consumer is the durable consumer of the bucket's stream that the source reads through.
	Consumer string `json:"consumer,omitempty"`
	// Sent is whether the sync record was sent: an answer that is lost may leave it stored.
	Sent bool `json:"-"`
	// SyncSeq is the bucket's sequence of the sync record, and CopySeq ENVOY_NOTIFICATIONS' of its
	// copy.
	SyncSeq uint64 `json:"sync_seq,omitempty"`
	CopySeq uint64 `json:"copy_seq,omitempty"`
}

// contextConsumer is the epoch consumer that read's one source reads through where that is the
// context source as its contract states it, and "" for any other sources. nats.go's configuration
// holds no source's consumer, so it reads the hub's own keys.
func contextConsumer(read reconcile.Reading) string {
	var sources []struct {
		Name       string                        `json:"name"`
		Transforms []nats.SubjectTransformConfig `json:"subject_transforms"`
		Consumer   struct {
			Name           string `json:"name"`
			DeliverSubject string `json:"deliver_subject"`
		} `json:"consumer"`
	}
	keys := json.NewDecoder(bytes.NewReader(read.Keys["sources"]))
	// A filter, a start or another account's stream is a source the drain does not know.
	keys.DisallowUnknownFields()
	if read.Config.Name != bus.Stream || keys.Decode(&sources) != nil || len(sources) != 1 {
		return ""
	}
	source := sources[0]
	digits, named := strings.CutPrefix(source.Consumer.Name, contextConsumerPrefix)
	epoch, err := strconv.ParseUint(digits, 10, 64)
	if !named || err != nil || epoch == 0 || strconv.FormatUint(epoch, 10) != digits || source.Consumer.DeliverSubject == "" ||
		source.Name != contextStream || !slices.Equal(source.Transforms, contextTransforms) {
		return ""
	}
	return source.Consumer.Name
}

// drainContextSource puts a sync record in the context source's bucket and returns once
// ENVOY_NOTIFICATIONS holds its copy and the source's consumer acknowledges the record, so every head
// put before the record has landed: the source copies in the bucket's order, and acknowledges what
// its stream has stored. Under a hold no client puts another head.
//
// It ends on the consumer's acknowledgement floor, which only the source's own flow-control replies
// move, and not on the copy alone, which any message on that subject would look like.
func drainContextSource(ctx context.Context, conn *nats.Conn, consumer string, within time.Duration) (Drain, error) {
	drain := Drain{Consumer: consumer}
	fail := func(err error) (Drain, error) {
		return drain, fmt.Errorf("%s: drain %s into %s: %w", lowerCommand, contextStream, bus.Stream, err)
	}
	floor, err := contextFloor(ctx, conn, consumer)
	if err != nil {
		return fail(err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return fail(err)
	}
	record := []byte(nuid.Next())
	drain.Sent = true
	putting, cancel := context.WithTimeout(ctx, RequestWait)
	ack, err := js.Publish(putting, native.ContextSyncKeySubject, record)
	cancel()
	if err != nil {
		return fail(fmt.Errorf("put the sync record on %s: %w", native.ContextSyncKeySubject, err))
	}
	if ack.Stream != contextStream {
		return fail(fmt.Errorf("the sync record was stored by %s", ack.Stream))
	}
	drain.SyncSeq = ack.Sequence
	waiting, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	for waiting.Err() == nil {
		read, err := contextFloor(waiting, conn, consumer)
		if err == nil {
			floor = read
		}
		if err == nil && floor >= drain.SyncSeq {
			drain.CopySeq, err = syncCopy(waiting, conn, record)
		}
		if err != nil && waiting.Err() == nil {
			return fail(err)
		}
		if drain.CopySeq > 0 {
			return drain, nil
		}
		select {
		case <-waiting.Done():
		case <-time.After(drainPoll):
		}
	}
	if floor < drain.SyncSeq {
		return fail(fmt.Errorf("%w after %s: its consumer %s acknowledges up to %d, below the sync record at %d, so what waits to be copied is unknown",
			waiting.Err(), within, consumer, floor, drain.SyncSeq))
	}
	return fail(fmt.Errorf("%w after %s: its consumer %s acknowledges the sync record at %d, and the last message on %s is no copy of it",
		waiting.Err(), within, consumer, drain.SyncSeq, native.ContextSyncSubject))
}

// contextFloor is the bucket's sequence through which the source has stored every copy, read from
// its consumer, which must be the one the contract states: another filter or acknowledgement would
// let the floor pass a head that never landed.
func contextFloor(ctx context.Context, conn *nats.Conn, consumer string) (uint64, error) {
	var info nats.ConsumerInfo
	err := Request(ctx, conn, "$JS.API.CONSUMER.INFO."+contextStream+"."+consumer, nil, &info)
	var refused *jetstream.APIError
	if errors.As(err, &refused) && refused.ErrorCode == jetstream.JSErrCodeConsumerNotFound {
		return 0, fmt.Errorf("the hub holds no consumer %s, which the source reads through", consumer)
	}
	if err != nil {
		return 0, err
	}
	var filters []string
	for _, transform := range contextTransforms {
		filters = append(filters, transform.Source)
	}
	if !slices.Equal(info.Config.FilterSubjects, filters) {
		return 0, fmt.Errorf("its consumer %s filters %q, want %q", consumer, info.Config.FilterSubjects, filters)
	}
	if info.Config.AckPolicy != nats.AckFlowControlPolicy {
		return 0, fmt.Errorf("its consumer %s acknowledges by %s, not by flow control", consumer, info.Config.AckPolicy)
	}
	return info.AckFloor.Stream, nil
}

// syncCopy is the sequence of record's copy in ENVOY_NOTIFICATIONS, 0 while the last message on the
// sync subject is another.
func syncCopy(ctx context.Context, conn *nats.Conn, record []byte) (uint64, error) {
	var answer struct {
		Message struct {
			Seq  uint64 `json:"seq"`
			Data []byte `json:"data"`
		} `json:"message"`
	}
	err := Request(ctx, conn, "$JS.API.STREAM.MSG.GET."+bus.Stream, map[string]string{"last_by_subj": native.ContextSyncSubject}, &answer)
	var refused *jetstream.APIError
	if errors.As(err, &refused) && refused.ErrorCode == jetstream.JSErrCodeMessageNotFound || err == nil && !bytes.Equal(answer.Message.Data, record) {
		return 0, nil
	}
	return answer.Message.Seq, err
}
