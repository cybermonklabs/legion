package intake

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func openIntake(t *testing.T, js jetstream.JetStream, pool *pgxpool.Pool, spec ConsumerSpec) *Consumers {
	t.Helper()
	consumers, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	return consumers
}

func TestAFirstCreateLostBeforeItReachesTheServerIsCreatedNativelyAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	logs := &logtest.Buffer{}
	spec := freshSpec(t, logs, js)
	wake := WakeConsumerName(spec.Project)

	publishWakes(t, js, 2)
	interruptedFirstCreate(t, pool, wake)
	publishWakes(t, js, 2)

	openIntake(t, js, pool, spec)
	current := currentName(t, pool, wake)
	if info := heldInfo(t, stream, current); info == nil || info.Config.DeliverPolicy != jetstream.DeliverNewPolicy {
		t.Fatalf("the wake consumer made again is %+v, want a native DeliverNew create", info)
	}
	after := publishWakes(t, js, 1)
	if got := fetchSeqs(t, stream, current); !slices.Equal(got, after) {
		t.Fatalf("the wake consumer delivered %v, want only %v, published after its own create", got, after)
	}
}

func TestAMissingCurrentStartsAtItsOwnFloorOfZero(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	spec := freshSpec(t, &logtest.Buffer{}, js)
	wake := WakeConsumerName(spec.Project)

	openIntake(t, js, pool, spec)
	pending := publishWakes(t, js, 1)
	openIntake(t, js, pool, spec)
	if err := stream.DeleteConsumer(context.Background(), currentName(t, pool, wake)); err != nil {
		t.Fatalf("delete the wake consumer outside the daemon: %v", err)
	}
	openIntake(t, js, pool, spec)
	if got := fetchSeqs(t, stream, currentName(t, pool, wake)); !slices.Equal(got, pending) {
		t.Fatalf("the wake consumer made again delivered %v, want the message pending when it went, %v", got, pending)
	}
}

func TestAMissingCurrentWithNoSafeStartIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	logs := &logtest.Buffer{}
	spec := freshSpec(t, logs, js)
	wake := WakeConsumerName(spec.Project)
	selectedAndLost(t, pool, wake)
	calls := watchConsumerCalls(t, js.Conn())

	_, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
	if !errors.Is(err, consumernames.ErrNoSafeStart) {
		t.Fatalf("OpenConsumers = %v, want the refusal for no safe start", err)
	}
	for _, name := range calls.created(t) {
		if consumernames.LogicalOf(name) == wake {
			t.Fatalf("the boot created %s, a consumer of %s, whose record proves no start", name, wake)
		}
	}
	for _, name := range consumerNames(t, stream) {
		if consumernames.LogicalOf(name) == wake {
			t.Fatalf("the stream holds %s, a consumer of %s, whose record proves no start", name, wake)
		}
	}
	oneErrorLine(t, logs, wake, consumernames.OperationMissingCurrent)
}

func TestACheckpointWithNoSelectionRecordIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	logs := &logtest.Buffer{}
	spec := freshSpec(t, logs, js)
	dispatch := dispatchConsumerName(spec.Project)
	if _, err := pool.Exec(context.Background(), `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, 7, $2)`,
		dispatch, time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("keep the Dispatch consumer's checkpoint: %v", err)
	}
	calls := watchConsumerCalls(t, js.Conn())

	if consumers, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec); err == nil {
		t.Fatalf("OpenConsumers opened %v over a checkpoint with no selection record, want a refusal", consumers)
	}
	if created := calls.created(t); len(created) != 0 {
		t.Fatalf("the refused boot created %v, want nothing", created)
	}
	if names := consumerNames(t, stream); len(names) != 0 {
		t.Fatalf("the stream holds %v after the refused boot, want no consumer", names)
	}
	oneErrorLine(t, logs, dispatch, consumernames.OperationSelect)
}
