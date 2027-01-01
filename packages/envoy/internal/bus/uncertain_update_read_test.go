//go:build testhooks

package bus

import (
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
)

const otherWriterMaxMsgs = 7000

type timedOutUncertainUpdate struct {
	nats.JetStreamContext
	admin  nats.JetStreamContext
	landed bool
	mu     sync.Mutex
	sent   []nats.StreamConfig
}

func (js *timedOutUncertainUpdate) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.mu.Lock()
	js.sent = append(js.sent, *cfg)
	first := len(js.sent) == 1
	js.mu.Unlock()
	if !first {
		return js.JetStreamContext.UpdateStream(cfg, opts...)
	}
	taken := *cfg
	if !js.landed {
		info, err := js.admin.StreamInfo(cfg.Name)
		if err != nil {
			return nil, fmt.Errorf("read the stream as another writer: %w", err)
		}
		taken = info.Config
		taken.MaxMsgs = otherWriterMaxMsgs
	}
	if _, err := js.admin.UpdateStream(&taken); err != nil {
		return nil, fmt.Errorf("write the stream while the update is open: %w", err)
	}
	return nil, uncertainOver(probeUncertainty(jsAPI("STREAM.UPDATE", cfg.Name)), nats.ErrTimeout)
}

func (js *timedOutUncertainUpdate) updates() []nats.StreamConfig {
	js.mu.Lock()
	defer js.mu.Unlock()
	return slices.Clone(js.sent)
}

func TestAnUncertainUpdateThatAlsoTimedOutIsSentAgainOnlyFromTheReadAfterIt(t *testing.T) {
	t.Parallel()
	const name, description = "UNCERTAIN_UPDATE", "the update a refusal left uncertain"
	for _, row := range []struct {
		name    string
		landed  bool
		updates int
	}{
		{name: "the read finds the update held", landed: true, updates: 1},
		{name: "the read finds another writer's change and not the update", updates: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, admin := probedServer(t)
			info, err := admin.AddStream(&nats.StreamConfig{Name: name, Subjects: []string{"uncertain.update.>"}, Storage: nats.MemoryStorage})
			if err != nil {
				t.Fatalf("create the stream %s: %v", name, err)
			}
			own, err := client.Connection().JetStream()
			if err != nil {
				t.Fatalf("open JetStream on the client's connection: %v", err)
			}
			lower := &timedOutUncertainUpdate{JetStreamContext: own, admin: admin, landed: row.landed}
			describe := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
				update := current.Config
				update.Description = description
				return update, true
			}
			holds := func(again *nats.StreamInfo) bool { return again.Config.Description == description }
			before := apiErrors(t, admin)

			_, err = updateStream(countedReads(t.Context()), slog.Default(), client.readsOwnRefusals(client.Connection(), plainCalls{lower}), info, describe, holds)

			if err != nil {
				t.Fatalf("updateStream after an uncertain update that timed out = %v, want nil: the read after it settles the update", err)
			}
			if probes := apiErrors(t, admin) - before; probes != 1 {
				t.Fatalf("JetStream requests answered with an error = %d, want 1: the probe of the uncertain update, which the grant admits", probes)
			}
			sent := lower.updates()
			if len(sent) != row.updates {
				t.Fatalf("updateStream sent %d updates, want %d: after an uncertain update that timed out it reads the stream, and sends again only where the read lacks the update", len(sent), row.updates)
			}
			if row.updates == 2 && (sent[0].MaxMsgs == otherWriterMaxMsgs || sent[1].MaxMsgs != otherWriterMaxMsgs || sent[1].Description != description) {
				t.Fatalf("the updates = %+v, want the second made from the read after the first: the description on the stream with the other writer's MaxMsgs %d", sent, otherWriterMaxMsgs)
			}
			stored, err := admin.StreamInfo(name)
			if err != nil {
				t.Fatalf("read the stream %s: %v", name, err)
			}
			if stored.Config.Description != description || !row.landed && stored.Config.MaxMsgs != otherWriterMaxMsgs {
				t.Fatalf("the stream holds description %q and MaxMsgs %d, want %q and the other writer's MaxMsgs where it wrote", stored.Config.Description, stored.Config.MaxMsgs, description)
			}
		})
	}
}
