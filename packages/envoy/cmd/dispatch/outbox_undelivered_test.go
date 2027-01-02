package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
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
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	roles := serveBusEnvoy(t, url)
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank) values ('T-1', 'TT', 1, 'Routed issue', 'role:`+role+`', '{"kind":"user","id":"alice"}', 'U')`,
	)

	ctx, cancel := context.WithCancel(t.Context())
	serving := make(chan struct{})
	close(serving)
	state := &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: workerRole}, env: envGetter(nil), boot: resolveWith(t, map[string]string{machineIDSetting: testMachineID}),
		met: metrics.New(), database: database, broker: broker, serving: serving, background: registeredBackground(t, database, broker), natsLog: envoybustest.Logger(t),
		envoyConfig: &config.EnvoyConfig{Envoy: config.EnvoySection{NatsURLs: []string{url}}}}
	closeNATS := state.connectMessageBus()
	t.Cleanup(closeNATS)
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
	sent := roles.Forwards(role)
	if len(sent) != 1 || sent[0].SourceEventID != fmt.Sprint(event.ID) {
		t.Fatalf("the role service was sent %+v, want event %d alone", sent, event.ID)
	}
	roles.noticeThatNobodyTook(t, role, sent[0])
	write("next")
	comments := testwait.Until(t, "the comment about the event that reached no session", func() ([]string, bool) {
		var bodies []string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(body), '{}') from comments where issue_key = 'T-1'`).Scan(&bodies); err != nil {
			t.Fatal(err)
		}
		return bodies, len(bodies) != 0
	})
	if len(comments) != 1 || !strings.Contains(comments[0], "No read of ") || !strings.Contains(comments[0], role) {
		t.Fatalf("the issue holds the comments %q, want one that names the event's role and says that no read of it was seen", comments)
	}
}
