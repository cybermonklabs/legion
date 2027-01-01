package main

import (
	"strings"
	"testing"
)

// The production definition of the durable clickhouse-notifications
// (packages/envoy/internal/bus/clickhouse_durable.go:70-86) declares a nats.ConsumerConfig, turns
// it into a jetstream.ConsumerConfig with json.Marshal and json.Unmarshal, and gives that to
// CreateConsumer. The trace ignored the Unmarshal, so the row said the consumer had no durable
// name and no filter. Unmarshal sets each field from the source field of the same JSON key, so
// the durable name and the filters are those of the declared config. When other code changes the
// JSON data before Unmarshal, the copy is not followed, and the names stay open.
func TestNATSJSONRoundTripFillsConsumerConfig(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const copyDurable = "store-copy"

var copyFilters = []string{"fixture.copy.a.>", "fixture.copy.b.*"}

func CopyFilters() []string {
	return slices.Clone(copyFilters)
}

func CopyDurableConfig() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:        copyDurable,
		FilterSubjects: CopyFilters(),
		AckPolicy:      nats.AckExplicitPolicy,
	}
}

func createCopyDurable(ctx context.Context, js jetstream.JetStream, want nats.ConsumerConfig) error {
	body, err := json.Marshal(want)
	if err != nil {
		return err
	}
	var config jetstream.ConsumerConfig
	if err := json.Unmarshal(body, &config); err != nil {
		return err
	}
	_, err = js.CreateConsumer(ctx, "COPY", config)
	return err
}

func EnsureCopyDurable(ctx context.Context, js jetstream.JetStream) error {
	return createCopyDurable(ctx, js, CopyDurableConfig())
}

func EnsureChangedDurable(ctx context.Context, js jetstream.JetStream) error {
	body, err := json.Marshal(CopyDurableConfig())
	if err != nil {
		return err
	}
	body = append(body[:len(body)-1], []byte(`+"`"+`,"durable_name":"store-other"}`+"`"+`)...)
	var changed jetstream.ConsumerConfig
	if err := json.Unmarshal(body, &changed); err != nil {
		return err
	}
	_, err = js.CreateConsumer(ctx, "CHANGED", changed)
	return err
}
`)
	rows := w.nats()
	vias := natsResourceVias(t, rows, `js.CreateConsumer(ctx, "COPY", config)`)
	for _, name := range []string{"fixture.copy.a.>", "fixture.copy.b.*"} {
		v, ok := natsResourceFind(vias, "jetstream", "COPY", name, "create")
		if !ok || !strings.Contains(v.How, `durable "store-copy"`) {
			t.Fatalf("the round-tripped config's filter %s of durable store-copy is missing or unattributed: %+v", name, vias)
		}
	}
	if len(vias) != 2 {
		t.Fatalf("the round-tripped config has two filters, so two vias: %+v", vias)
	}
	changed := natsResourceVias(t, rows, `js.CreateConsumer(ctx, "CHANGED", changed)`)
	for _, v := range changed {
		if strings.Contains(v.How, `durable "store-copy"`) || v.Name != "" {
			t.Fatalf("JSON data that other code changes is not followed, but the trace named %+v", changed)
		}
	}
	if len(changed) == 0 || !strings.Contains(changed[0].Open, "json.Unmarshal") {
		t.Fatalf("the changed copy must stay open with the Unmarshal as its reason: %+v", changed)
	}
}
