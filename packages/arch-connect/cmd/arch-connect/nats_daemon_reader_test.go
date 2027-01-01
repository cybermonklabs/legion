package main

import (
	"strings"
	"testing"
)

func TestNATSDaemonLaneFilterReachesMessageReader(t *testing.T) {
	w := fixtureModule(t, daemonIntakePkg, natsResourceDeps, `
import ("context"; "github.com/nats-io/nats.go"; "github.com/nats-io/nats.go/jetstream")

type consumerNaming interface {
 open(context.Context, jetstream.ConsumerConfig) (jetstream.Consumer, error)
}
type Consumers struct {
 names consumerNaming
 lanes []intakeLane
}
type intakeLane struct { consumer jetstream.Consumer }

func (c *Consumers) open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
 return c.names.open(ctx, config)
}
func readNotificationStream(ctx context.Context, js jetstream.JetStream) (jetstream.Stream, error) {
 return js.Stream(ctx, "FIXTURE_EVENTS")
}
func dispatchConsumerConfig() jetstream.ConsumerConfig {
 filters := []string{"fixture.dispatch.issue.>"}
 return jetstream.ConsumerConfig{Durable: "fixture-dispatch", FilterSubjects: filters}
}
func (c *Consumers) replaceLane(_ string, consumer jetstream.Consumer) {
 c.lanes[0].consumer = consumer
}
func (c *Consumers) SetRankProjects(ctx context.Context) error {
 config := dispatchConsumerConfig()
 consumer, err := c.open(ctx, config)
 if err != nil { return err }
 c.replaceLane(config.Durable, consumer)
 return nil
}
func (c *Consumers) Discard(ctx context.Context) {
 unused := dispatchConsumerConfig()
 c.open(ctx, unused)
}
func (c *Consumers) Run(ctx context.Context) {
 for _, lane := range c.lanes { c.beginConsumer(ctx, lane) }
}
func (c *Consumers) beginConsumer(_ context.Context, lane intakeLane) {
 consumeOwn(lane.consumer)
}
func consumeOwn(consumer jetstream.Consumer) {
 begin := func(consumer jetstream.Consumer) {
  consumer.Consume(func(message jetstream.Msg) { message.Ack() })
 }
 begin(consumer)
}
func publish(nc *nats.Conn) { nc.Publish("fixture.dispatch.issue.updated", nil) }
`)
	var setup, read, open, publish bool
	for _, row := range w.nats() {
		from := row.From[0]
		switch {
		case from.Expr == "c.open(ctx, config)":
			setup = true
			ends, ok := row.To.([]end)
			if !ok || len(ends) != 1 || !strings.HasPrefix(ends[0].Expr, "func(message jetstream.Msg)") {
				t.Errorf("durable must lead to its message callback: %+v", row.To)
			}
		case strings.HasPrefix(from.Expr, "consumer.Consume("):
			read = true
			if _, ok := natsResourceFind(row.Via, "jetstream", "FIXTURE_EVENTS", "fixture.dispatch.issue.>", "subscribe"); !ok {
				t.Errorf("reader lacks its durable filter: %+v", row.Via)
			}
		case from.Expr == "c.open(ctx, unused)":
			_, open = row.To.(openEnd)
		case from.Expr == `nc.Publish("fixture.dispatch.issue.updated", nil)`:
			publish = true
			ends, ok := row.To.([]end)
			if !ok || len(ends) != 1 || !strings.HasPrefix(ends[0].Expr, "func(message jetstream.Msg)") {
				t.Errorf("publisher must list the shared message callback once: %+v", row.To)
			}
		}
	}
	if !setup || !read || !open || !publish {
		t.Fatalf("want setup, message reader, open discarded setup, and publication, got %t %t %t %t", setup, read, open, publish)
	}
}
