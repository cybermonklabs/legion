package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/nats-io/nats.go"
)

func TestADeliveryHandOffOnlyRemovesWhatTheDaemonsProjectMayNotSeeOfTheOriginalSender(t *testing.T) {
	t.Parallel()
	const sender, target = "ses_delivery_handoff_sender", "ses_delivery_handoff_recipient"
	const infraRole = "legion-infra-infra-7-architect"
	full := &contracts.EnvelopeSender{
		SessionID: sender, Machine: "test-machine", Cwd: "/original/folder", Title: "original title",
		Roles: []string{infraRole, privRole},
	}
	idOnly := &contracts.EnvelopeSender{SessionID: sender}
	for _, row := range []struct {
		name           string
		senderProjects []string
		original       *contracts.EnvelopeSender
		want           *contracts.EnvelopeSender
		missingList    bool
		unknownList    bool
		unknownSender  bool
	}{
		{"a private sender becomes id-only", []string{"PRIV"}, full, idOnly, false, false, false},
		{"a mixed sender loses its private role", []string{"PRIV", "INFRA"}, full, &contracts.EnvelopeSender{SessionID: sender, Machine: "test-machine", Cwd: "/original/folder", Title: "original title", Roles: []string{infraRole}}, false, false, false},
		{"a sparse stamp gains no details", []string{"PRIV", "INFRA"}, &contracts.EnvelopeSender{SessionID: sender, Title: "original title"}, &contracts.EnvelopeSender{SessionID: sender, Title: "original title"}, false, false, false},
		{"an id-only stamp stays id-only", []string{"PRIV", "INFRA"}, idOnly, idOnly, false, false, false},
		{"a message without a stamp stays without one", []string{"PRIV", "INFRA"}, nil, nil, false, false, false},
		{"a missing list leaves only the id", []string{"PRIV", "INFRA"}, full, idOnly, true, false, false},
		{"an unreadable list leaves only the id", []string{"PRIV", "INFRA"}, full, idOnly, false, true, false},
		{"an unjudged sender leaves only the id", []string{"PRIV", "INFRA"}, full, idOnly, false, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := unplaceableHarness(t)
			ctx := testwait.Context(t)
			private := listedCopy("PRIV")
			private.now = harness.sessionClock.Now
			private.recordRead([]string{"PRIV"}, "", private.now())
			known := openKnownSessionsOn(t, harness.client.Conn, harness.sessionClock.Now)
			entry := session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/original/folder", Title: "original title", Projects: row.senderProjects}
			if _, err := harness.registry.Upsert(store.Interest{SessionID: sender, MachineID: entry.MachineID, Dir: entry.Dir}, nil); err != nil {
				t.Fatalf("record the sender's interest: %v", err)
			}
			for _, role := range full.Roles {
				claimRoleWith(t, harness, sender, role, entry)
			}
			if err := harness.sessions.Put(target, session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Projects: []string{"INFRA", "PRIV"}, BrokerToken: true, ProjectsCheckedAt: harness.sessionClock.Now().UnixMilli()}); err != nil {
				t.Fatalf("register the direct recipient with both projects: %v", err)
			}
			recipient, err := harness.sessions.Get(target)
			if err != nil {
				t.Fatalf("read the registered direct recipient: %v", err)
			}
			request := authorizeMailRequest(httptest.NewRequest(http.MethodPost, sendRoute, nil).WithContext(ctx), &listenerDeps{
				privateProjects: private, sessions: harness.sessions, registry: harness.registry, known: known,
			})
			stamp := senderStamp(request.Context(), clock.Real(), harness.registry, harness.sessions, sender, private.directReaders(recipient)...)
			if !reflect.DeepEqual(stamp, full) {
				t.Fatalf("the direct recipient's two projects permit sender %+v, want %+v", stamp, full)
			}
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), "delivery-handoff-sender")
			item.SourceSession, item.Sender = sender, row.original
			item.PayloadSummary, item.Payload = "ordinary unread direct message", "authored private words stay unchanged"
			agents, err := legionagents.Open(t.Context(), harness.client.Conn, append(handoffRegistryOptions(t), legionagents.WithReplicas(1))...)
			if err != nil {
				t.Fatalf("open the Legion agent registry: %v", err)
			}
			putLegionAgent(t, agents, legionAgentEntry(target, "INFRA-31", "implementer"))
			stateAnswering(t, agents, "infra", true)
			cfg := harness.config
			cfg.private, cfg.known = private, known
			cfg.handoff = &legionHandoff{client: cfg.client, registry: cfg.registry, sessions: cfg.sessions, agents: newLegionAgentRegistry(agents), logger: cfg.logger, clock: cfg.clock}
			cfg.handoffGiveUpClock = heldToTheGiveUp(t)
			handler := jetStreamDeliveryHandler(cfg)
			began, resume, finished := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
			run := startEnvelopeDeliveryThrough(t, harness, func(delivery context.Context, msg *nats.Msg) {
				began <- struct{}{}
				select {
				case <-resume:
				case <-ctx.Done():
					return
				}
				handler(delivery, msg)
				finished <- struct{}{}
			}, target, item)
			testwait.Receive(t, "the stored direct copy's first durable delivery", began)
			if err := harness.sessions.Delete(ctx, target); err != nil {
				t.Fatalf("stop the direct recipient before its copy is read: %v", err)
			}
			entry.Title, entry.Dir = "newer title", "/newer/folder"
			if err := harness.sessions.Put(sender, entry); err != nil {
				t.Fatalf("publish newer sender details before handoff: %v", err)
			}
			if row.missingList {
				cfg.private = nil
				handler = jetStreamDeliveryHandler(cfg)
			}
			if row.unknownList {
				private.view.Store(nil)
			}
			if row.unknownSender {
				if err := harness.sessions.Delete(ctx, sender); err != nil {
					t.Fatalf("remove the sender's only scope record: %v", err)
				}
			}
			resume <- struct{}{}
			testwait.Receive(t, "the delivery handler to retain the daemon's handoff", finished)
			awaitDurableState(t, harness.client, run.consumer, 0, run.seq)
			stored, err := harness.client.JS().GetLastMsg(bus.Stream, listenerwire.LegionHandoffSubject("infra", target))
			if err != nil {
				t.Fatalf("read the daemon's retained handoff: %v", err)
			}
			wire := decodeHandoff(t, stored.Data)
			var handed contracts.Envelope
			if err := json.Unmarshal(wire.Envelope, &handed); err != nil {
				t.Fatalf("decode the daemon's nested envelope: %v", err)
			}
			if wire.Project != "infra" || wire.TargetSession != target || wire.OriginalTopic != item.Topic || handed.EventID != item.EventID || handed.Topic != item.Topic || handed.PayloadSummary != item.PayloadSummary || handed.Payload != item.Payload || !reflect.DeepEqual(handed.Sender, row.want) {
				t.Fatalf("the daemon received %+v with sender %+v and envelope %+v, want event %s with unchanged text and sender %+v", wire, handed.Sender, handed, item.EventID, row.want)
			}
			original, err := harness.client.JS().GetMsg(bus.Stream, run.seq)
			if err != nil {
				t.Fatalf("read the original stored direct copy: %v", err)
			}
			var direct contracts.Envelope
			if err := json.Unmarshal(original.Data, &direct); err != nil {
				t.Fatalf("decode the original stored direct copy: %v", err)
			}
			if !reflect.DeepEqual(direct.Sender, row.original) {
				t.Fatalf("handoff changed the original stored sender to %+v, want %+v", direct.Sender, row.original)
			}
			requireNoException(t, run)
		})
	}
}
