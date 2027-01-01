package main

import (
	"strings"
	"testing"
)

func TestNATSDaemonRankConsumerKeepsFixedSeed(t *testing.T) {
	w := fixtureModule(t, "github.com/sjawhar/legion/daemon/internal/intake", `require github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f`, `
import ("context"; "github.com/nats-io/nats.go/jetstream")
type consumerNaming interface {
 open(context.Context, jetstream.ConsumerConfig) (jetstream.Consumer, error)
}
type Consumers struct { names consumerNaming }
func (c *Consumers) open(ctx context.Context, conf jetstream.ConsumerConfig) (jetstream.Consumer, error) {
 return c.names.open(ctx, conf)
}
func readNotificationStream(ctx context.Context, js jetstream.JetStream) (jetstream.Stream, error) {
 return js.Stream(ctx, "FIXTURE")
}
func dispatchConsumerConfig(projects []string) jetstream.ConsumerConfig {
 filters := []string{"notifications.fixture.issue.>"}
 for _, project := range projects {
  filters = append(filters, "notifications.fixture.project."+project+".updated")
 }
 return jetstream.ConsumerConfig{Durable:"fixture-rank",FilterSubjects:filters}
}
func update(ctx context.Context, c *Consumers, projects []string) int {
 config := dispatchConsumerConfig(projects)
 c.open(ctx, config)
 return len(config.FilterSubjects)
}
func updateRuntime(ctx context.Context, c *Consumers, projects, filters []string) {
 mutated := dispatchConsumerConfig(projects)
 mutated.FilterSubjects = filters
 c.open(ctx, mutated)
}
`)
	found := false
	for _, r := range w.nats() {
		if r.From[0].Expr == "c.open(ctx, mutated)" && r.Name == "notifications.fixture.issue.>" {
			t.Fatalf("reassigned filters kept a stale config: %+v", r)
		}
		if r.From[0].Expr == "c.open(ctx, config)" {
			if len(r.Via) != 1 || r.Via[0].Name != "notifications.fixture.issue.>" || !r.Via[0].Pattern ||
				r.Via[0].Role != "subscribe" || r.Via[0].Store != "FIXTURE" || !strings.Contains(r.Via[0].How, "fixture-rank") {
				t.Fatalf("unexpected durable filter evidence: %+v", r)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("missing call that opens the configured durable")
	}
}
