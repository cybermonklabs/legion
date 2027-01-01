package intake

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

var stageFaultTestsEnabled bool

const (
	msgTerminated = "MSG_TERMINATED"
	maxDeliveries = "MAX_DELIVERIES"
	advisoryFence = "advisory-fence"
)

type advisory struct {
	kind       string
	consumer   string
	streamSeq  uint64
	deliveries uint64
}

func watchAdvisories(t *testing.T, js jetstream.JetStream) *nats.Subscription {
	t.Helper()
	sub, err := js.Conn().SubscribeSync("$JS.EVENT.ADVISORY.CONSUMER.>")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := js.Conn().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return sub
}

func advisoriesUntilFence(t *testing.T, stream jetstream.Stream, sub *nats.Subscription) []advisory {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: advisoryFence, AckPolicy: jetstream.AckNonePolicy}); err != nil {
		t.Fatal(err)
	}
	fence := "$JS.EVENT.ADVISORY.CONSUMER.CREATED." + notificationStream + "." + advisoryFence
	var seen []advisory
	for {
		message, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("the creation advisory of %s, which follows every earlier advisory of the stream, did not arrive: %v", advisoryFence, err)
		}
		if message.Subject == fence {
			return seen
		}
		kind, _, _ := strings.Cut(strings.TrimPrefix(message.Subject, "$JS.EVENT.ADVISORY.CONSUMER."), ".")
		if kind != msgTerminated && kind != maxDeliveries {
			continue
		}
		var body struct {
			Consumer   string `json:"consumer"`
			StreamSeq  uint64 `json:"stream_seq"`
			Deliveries uint64 `json:"deliveries"`
		}
		if err := json.Unmarshal(message.Data, &body); err != nil {
			t.Fatalf("decode the advisory on %s: %v", message.Subject, err)
		}
		seen = append(seen, advisory{kind: kind, consumer: body.Consumer, streamSeq: body.StreamSeq, deliveries: body.Deliveries})
	}
}

func wakeReaderRows(t *testing.T) []natsgrant.DaemonConsumer {
	t.Helper()
	spec, err := normalizedSpec(ConsumerSpec{Project: captureProject})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := natsgrant.DaemonConsumers(captureProject)
	if err != nil {
		t.Fatal(err)
	}
	var readers []natsgrant.DaemonConsumer
	for _, row := range rows {
		if slices.Contains(spec.wakeReaders, row.Name) {
			readers = append(readers, row)
		}
	}
	if len(readers) == 0 || len(readers) != len(spec.wakeReaders) {
		t.Fatalf("the rows of the daemon's wake readers %v are %v, want one row for each", spec.wakeReaders, readers)
	}
	return readers
}

func TestReleaseBuildIgnoresOwnerFaultsFile(t *testing.T) {
	if stageFaultTestsEnabled {
		return
	}

	name := consumernames.DaemonConsumerName(captureProject, consumernames.DaemonWake)
	file := filepath.Join(t.TempDir(), "owner-faults")
	if err := os.WriteFile(file, []byte("hold-wake "+name+"\nterm-wake "+name+"\nmax-deliver-one "+name+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OWNER_FAULTS_FILE", file)

	if got := OwnerFaultsFileFromEnv(); got != "" {
		t.Errorf("release build read OWNER_FAULTS_FILE = %q", got)
	}
	spec := consumerSpec(&lockedBuffer{})
	spec.OwnerFaultsFile = file
	spec.holds = newWakeHolds(spec, nil)
	t.Cleanup(spec.holds.close)
	if spec.holds != nil {
		t.Fatal("release build set up wake faults from an explicit fault file")
	}
	delivery := newDelivery(t, name, legionWakeSubject, nil, 1, time.Now())
	run := consumerRun{spec: spec}
	if !acknowledged(delivery, &delivery.metadata, run, run.position(&delivery.metadata, false)) {
		t.Fatal("release build did not acknowledge the wake immediately")
	}
	if acks, terms, naks := delivery.asked(); acks != 1 || terms != 0 || len(naks) != 0 {
		t.Fatalf("release build sent %d acknowledgements, %d terminations, and %v negative acknowledgements, want a single acknowledgement", acks, terms, naks)
	}
}

func TestAReleaseBuildLiftsADeliveryLimitAndGivesNoWakeAFault(t *testing.T) {
	if stageFaultTestsEnabled {
		return
	}
	t.Parallel()
	js, stream := ownWakeStream(t)
	readers := wakeReaderRows(t)
	left := readers[0]
	ctx := testwait.Context(t)
	if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: left.Name, FilterSubject: left.Filter, AckPolicy: jetstream.AckExplicitPolicy, MaxDeliver: 1,
	}); err != nil {
		t.Fatal(err)
	}
	var lines strings.Builder
	for _, row := range readers {
		for _, fault := range []string{"hold-wake", "term-wake", "max-deliver-one"} {
			lines.WriteString(fault + " " + row.Name + "\n")
		}
	}
	file := filepath.Join(t.TempDir(), "owner-faults")
	if err := os.WriteFile(file, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	advisories := watchAdvisories(t, js)
	pool := migratedPool(t)
	createWrites(t, pool)
	spec := consumerSpec(&lockedBuffer{})
	spec.OwnerFaultsFile = file
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	runConsumers(t, consumers, factMarks())

	for _, row := range readers {
		if limit := consumerInfo(t, stream, row.Name).Config.MaxDeliver; limit != -1 {
			t.Errorf("after a release build opened %s its delivery limit is %d, want -1 (no limit)", row.Name, limit)
		}
	}
	var want []string
	for _, row := range readers {
		id := "release-" + row.Name
		want = append(want, id)
		published := publish(t, js, row.Filter, nativeWakeEnvelope(t, id))
		assertAcknowledgedThrough(t, stream, row.Name, published)
	}
	if seen := advisoriesUntilFence(t, stream, advisories); len(seen) != 0 {
		t.Errorf("JetStream advised %v for the wakes of a release build, want no advisory", seen)
	}
	if writes := writeHandlers(t, pool); !slices.Equal(writes, want) {
		t.Errorf("handled wakes %q, want %q, each once", writes, want)
	}
}
