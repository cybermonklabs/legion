package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func registeredBackground(t *testing.T, database *store.Store, broker *events.Broker) api.Background {
	t.Helper()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: time.Hour})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatal(err)
	}
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)},
		AgentTokens: tokens, ServerURL: "https://dispatch.example", Docs: documents, Events: broker,
	})
	if err != nil {
		t.Fatal(err)
	}
	background := api.Register(http.NewServeMux(), t.Context(), deps)
	t.Cleanup(background.Wait)
	return background
}

func TestACopyNoSessionTookEndsWithItsCommentOnDispatchsOwnWiring(t *testing.T) {
	t.Parallel()
	const role = "never-claimed"
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	admin := bustest.Fixture(testnats.Connect(t, url, natsgo.CustomInboxPrefix("_TEST_ADMIN")))
	t.Cleanup(admin.Close)
	seedRoleHolder(t, admin, "ses_another_holder", "undelivered-host", "another-role")
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank) values ('T-1', 'TT', 1, 'Routed issue', 'role:`+role+`', '{"kind":"user","id":"alice"}', 'U')`,
	)

	ctx, cancel := context.WithCancel(t.Context())
	serving := make(chan struct{})
	close(serving)
	state := &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: workerRole}, env: envGetter(nil), boot: bootConfig{MachineID: "undelivered.example"},
		met: metrics.New(), database: database, broker: broker, serving: serving, background: registeredBackground(t, database, broker),
		envoyConfig: &config.EnvoyConfig{Envoy: config.EnvoySection{NatsURLs: []string{url}}}}
	closeStream, closeNATS := state.connectMessageBus()
	t.Cleanup(func() {
		closeStream()
		closeNATS()
	})
	state.startOutbox(state.openOutboxPools())
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the outbox stopped", state.outboxStopped)
	})

	write := func(body string) model.Event {
		t.Helper()
		written := []model.Event{{IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: body}}}}
		appendEvents(t, database, broker, written)
		testwait.Until(t, "the event published", func() ([]int64, bool) {
			published := publishedOf(t, database, written)
			return published, len(published) == 1
		})
		return written[0]
	}
	event := write("first")
	kept, err := state.natsClient.NextStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role), 1)
	if err != nil {
		t.Fatalf("read the copy that the stream keeps for the unclaimed role: %v", err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(kept.Data, &item); err != nil {
		t.Fatal(err)
	}
	if item.SourceEventID != fmt.Sprint(event.ID) {
		t.Fatalf("the kept lane's first copy is of event %s, want %d", item.SourceEventID, event.ID)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
		select $1, $2, attempt, 1000000 + attempt, $3, now() - interval '3 hours', now() - interval '1 hour', now(), 'kept'
		from generate_series(1, 2) attempt
	`, event.ID, role, item.DedupeKey); err != nil {
		t.Fatalf("record the event's two earlier keeps: %v", err)
	}
	if err := state.natsClient.PublishKeptCopyExpiry(testwait.Context(t), bus.KeptCopyExpiry{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role, Attempt: 3, DedupeKey: item.DedupeKey,
		Sequence: kept.Sequence, KeptAt: kept.Time.UnixMilli(), DroppedAt: kept.Time.Add(time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatalf("store the listener's notice that no session took the copy: %v", err)
	}
	write("next")
	comments := testwait.Until(t, "the comment about the event that reached no session", func() ([]string, bool) {
		var bodies []string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(body), '{}') from comments where issue_key = 'T-1'`).Scan(&bodies); err != nil {
			t.Fatal(err)
		}
		return bodies, len(bodies) != 0
	})
	if len(comments) != 1 || !strings.Contains(comments[0], "Dispatch did not deliver") || !strings.Contains(comments[0], role) {
		t.Fatalf("the issue holds the comments %q, want one that names the event's role and says that no session took it", comments)
	}
}
