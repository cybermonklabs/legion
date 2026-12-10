package bus

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/servicedurables"
)

// On a stream that holds one consumer of each kind, read back through the consumer list the census
// reads (ListConsumers): an operator's ephemeral consumer and a passed-over counter, which have no
// durable name, a session's consumer and the census's own are no service durable, and the durables
// beside them are, each under its value (servicedurables.Label): a listener's machine durable as
// listener, Dispatch's delivery-events as itself, and a durable outside the list as other. The
// passed-over counter is made as pendingOn makes it, with Name alone; the ephemeral one with
// neither name, as natstail's ordered consumer and the nats command's are.
func TestAnEphemeralConsumerAndAPassedOverCounterAreNoServiceDurable(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	js, err := jetstream.New(testnats.Connect(t, testnats.URL(t)), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const session = "ses_service_durables"
	if _, err := consumers.Ensure(ctx, session, []string{"notifications.team.service-durables"}, 0); err != nil {
		t.Fatalf("make the session's consumer: %v", err)
	}
	if err := consumers.MakeCensusConsumer(ctx, CensusMinPinnedTTL); err != nil {
		t.Fatalf("make the census consumer: %v", err)
	}
	counter := passedOverConsumerPrefix + session
	if _, err := js.CreateConsumer(ctx, Stream, jetstream.ConsumerConfig{
		Name: counter, FilterSubject: "notifications.team.service-durables", AckPolicy: jetstream.AckNonePolicy,
		InactiveThreshold: time.Minute, MemoryStorage: true, Replicas: 1,
	}); err != nil {
		t.Fatalf("make the passed-over counter %s: %v", counter, err)
	}
	ephemeral, err := js.CreateConsumer(ctx, Stream, jetstream.ConsumerConfig{AckPolicy: jetstream.AckNonePolicy, InactiveThreshold: time.Minute})
	if err != nil {
		t.Fatalf("make an ephemeral consumer: %v", err)
	}
	durables := map[string]string{
		ListenerDurable("acme-box"): "listener",
		DispatchDeliveryDurable:     "delivery-events",
		"svc-outside-the-list":      "other",
	}
	for name := range durables {
		if _, err := js.CreateConsumer(ctx, Stream, jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
			t.Fatalf("make the durable %s: %v", name, err)
		}
	}
	sessionConsumer, _ := SessionConsumerName(session)
	none := map[string]bool{sessionConsumer: true, CensusDurable: true, counter: true, ephemeral.CachedInfo().Name: true}

	list, err := consumers.ListConsumers(ctx)
	if err != nil {
		t.Fatalf("list the stream's consumers: %v", err)
	}
	read := map[string]bool{}
	for _, info := range list.Consumers {
		read[info.Name] = true
		value, durable := durables[info.Name]
		switch {
		case none[info.Name] && IsServiceDurable(info):
			t.Errorf("%s (durable name %q) is a service durable, want none", info.Name, info.Config.Durable)
		case durable && !IsServiceDurable(info):
			t.Errorf("%s is no service durable, want one", info.Name)
		case durable && servicedurables.Label(info.Name) != value:
			t.Errorf("the durable %s is labelled %s, want %s", info.Name, servicedurables.Label(info.Name), value)
		case !none[info.Name] && !durable:
			t.Errorf("the stream holds the consumer %s, which the test did not make", info.Name)
		}
	}
	for name := range none {
		if !read[name] {
			t.Errorf("the consumer list does not name %s, which the test made", name)
		}
	}
	for name := range durables {
		if !read[name] {
			t.Errorf("the consumer list does not name %s, which the test made", name)
		}
	}
}

// DurableAcks counts each answer under the value of the durable it names (servicedurables.Label):
// an acknowledgement as acked, a term and an answer that ends the last delivery the limit allows
// as terminal. Every value of the durable label is served from the start, at 0 until counted, and
// a nil DurableAcks counts nothing.
func TestDurableAcksCountEachAnswerUnderItsDurablesValue(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	acks := NewDurableAcks(met)
	acks.Ack(ListenerDurable("box-1"))
	acks.Ack(ListenerDurable("box-2"))
	acks.Ack(DispatchJobDurable)
	acks.Term("svc-outside-the-list")
	acks.Ended(ListenerDurable("box-1"))
	var nothing *DurableAcks
	nothing.Ack(DispatchJobDurable)
	want := map[[2]string]int{
		{"listener", DurableAcked}:      2,
		{"delivery-jobs", DurableAcked}: 1,
		{"other", DurableTerminal}:      1,
		{"listener", DurableTerminal}:   1,
	}
	text := string(met.Text(DurableAcksMetric))
	for _, durable := range servicedurables.Values() {
		for _, outcome := range []string{DurableAcked, DurableTerminal, metrics.Other} {
			line := fmt.Sprintf("%s{durable=%q,outcome=%q} %d\n", DurableAcksMetric, durable, outcome, want[[2]string{durable, outcome}])
			if !strings.Contains(text, line) {
				t.Errorf("the counts hold no line %q:\n%s", strings.TrimSpace(line), text)
			}
		}
	}
}
