// Command interest-load measures what a consumer delete costs the stream's publishers under limits
// and under interest retention: nats-server scans the stream under its write lock on each consumer
// delete of an interest stream (cleanupNoInterestMessages), up to 100,000 messages from the deleted
// consumer's ack floor, and checks each against every other consumer. It fills a stream on
// LEGION_TEST_NATS_URL with messages, adds session-like consumers, one consumer over every subject
// that acknowledges nothing (delivery-events' shape) and one durable over every subject (the
// retention durable's shape), then publishes at a steady rate while it deletes and makes again one
// consumer a second, the wide one every tenth, and prints the publish acknowledgement and delete
// times for each retention.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

func main() {
	stored := flag.Int("stored", 100000, "messages stored before the measurement")
	consumers := flag.Int("consumers", 900, "session-like consumers, each over one agent subject")
	rate := flag.Int("rate", 50, "publishes a second during the measurement")
	length := flag.Duration("for", time.Minute, "how long each retention is measured")
	flag.Parse()
	nc, err := nats.Connect(os.Getenv("LEGION_TEST_NATS_URL"))
	if err != nil {
		fail("connect: %v", err)
	}
	defer nc.Close()
	js, err := nc.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		fail("jetstream: %v", err)
	}
	for _, retention := range []nats.RetentionPolicy{nats.LimitsPolicy, nats.InterestPolicy} {
		measure(js, retention, *stored, *consumers, *rate, *length)
	}
}

func measure(js nats.JetStreamContext, retention nats.RetentionPolicy, stored, consumers, rate int, length time.Duration) {
	const stream = "LOAD"
	_ = js.DeleteStream(stream)
	if _, err := js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"load.>"}, Retention: retention, MaxAge: 72 * time.Hour}); err != nil {
		fail("create %s: %v", stream, err)
	}
	if _, err := js.AddConsumer(stream, &nats.ConsumerConfig{Durable: "keep", FilterSubject: "load.>", AckPolicy: nats.AckExplicitPolicy, MaxDeliver: -1}); err != nil {
		fail("create keep: %v", err)
	}
	session := func(i int) *nats.ConsumerConfig {
		return &nats.ConsumerConfig{Durable: fmt.Sprintf("s-%d", i), FilterSubject: fmt.Sprintf("load.agent.%d", i), AckPolicy: nats.AckExplicitPolicy}
	}
	for i := range consumers {
		if _, err := js.AddConsumer(stream, session(i)); err != nil {
			fail("create consumer %d: %v", i, err)
		}
	}
	// wide is shaped like Dispatch's delivery-events: one consumer over every stored subject that
	// acknowledges nothing, so its delete scans every stored message, as a take-over's does.
	wide := &nats.ConsumerConfig{Durable: "wide", FilterSubject: "load.>", AckPolicy: nats.AckExplicitPolicy}
	if _, err := js.AddConsumer(stream, wide); err != nil {
		fail("create wide: %v", err)
	}
	began := time.Now()
	for i := range stored {
		if _, err := js.PublishAsync(fmt.Sprintf("load.agent.%d", i%consumers), make([]byte, 512)); err != nil {
			fail("store %d: %v", i, err)
		}
		if i%2000 == 1999 {
			<-js.PublishAsyncComplete()
		}
	}
	<-js.PublishAsyncComplete()
	fmt.Printf("%s: stored %d messages over %d consumers in %s\n", retention, stored, consumers, time.Since(began).Round(time.Millisecond))

	ctx, cancel := context.WithTimeout(context.Background(), length)
	defer cancel()
	var wg sync.WaitGroup
	var deletes, wideDeletes []time.Duration
	wg.Go(func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			name := session(i % consumers)
			if i%10 == 9 {
				name = wide
			}
			start := time.Now()
			if err := js.DeleteConsumer(stream, name.Durable); err != nil {
				fail("delete %s: %v", name.Durable, err)
			}
			if name == wide {
				wideDeletes = append(wideDeletes, time.Since(start))
			} else {
				deletes = append(deletes, time.Since(start))
			}
			if _, err := js.AddConsumer(stream, name); err != nil {
				fail("create %s again: %v", name.Durable, err)
			}
		}
	})
	var acks []time.Duration
	tick := time.NewTicker(time.Second / time.Duration(rate))
	defer tick.Stop()
publish:
	for i := 0; ; i++ {
		select {
		case <-ctx.Done():
			break publish
		case <-tick.C:
		}
		start := time.Now()
		if _, err := js.Publish(fmt.Sprintf("load.agent.%d", i%consumers), make([]byte, 512)); err != nil {
			fail("publish %d: %v", i, err)
		}
		acks = append(acks, time.Since(start))
	}
	wg.Wait()
	fmt.Printf("%s: %d publishes, ack p50 %s p99 %s max %s; %d session-consumer deletes, p50 %s max %s; %d wide-consumer deletes, p50 %s max %s\n",
		retention, len(acks), quantile(acks, 0.5), quantile(acks, 0.99), quantile(acks, 1),
		len(deletes), quantile(deletes, 0.5), quantile(deletes, 1),
		len(wideDeletes), quantile(wideDeletes, 0.5), quantile(wideDeletes, 1))
	_ = js.DeleteStream(stream)
}

func quantile(values []time.Duration, q float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	return sorted[min(len(sorted)-1, int(q*float64(len(sorted)-1)+0.5))].Round(time.Microsecond)
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
