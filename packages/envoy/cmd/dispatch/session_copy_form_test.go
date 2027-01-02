package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestTheSessionCopyFormIsOffUnlessOn(t *testing.T) {
	t.Parallel()
	const name = "DISPATCH_SESSION_COPY_FORM"
	for _, row := range []struct {
		label   string
		env     map[string]string
		on      bool
		refused bool
	}{
		{label: "unset"},
		{label: "on", env: map[string]string{name: "on"}, on: true},
		{label: "empty but set", env: map[string]string{name: ""}},
		{label: "blank", env: map[string]string{name: "  "}},
		{label: "padded", env: map[string]string{name: " on "}, on: true},
		{label: "off", env: map[string]string{name: "off"}, refused: true},
		{label: "true", env: map[string]string{name: "true"}, refused: true},
		{label: "1", env: map[string]string{name: "1"}, refused: true},
		{label: "uppercase", env: map[string]string{name: "ON"}, refused: true},
	} {
		t.Run(row.label, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(row.env))
			if row.refused {
				if err == nil || !strings.Contains(err.Error(), name) {
					t.Fatalf("resolveBootConfig with %s=%q: got %v, want a refusal naming the setting", name, row.env[name], err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := boot.SessionCopyForm; bool(got) != row.on {
				t.Errorf("session copies go on Dispatch's form: %t, want %t", got, row.on)
			}
		})
	}
}

func TestTheStartedOutboxStoresEachSessionsCopyWhereTheSettingPlacesIt(t *testing.T) {
	t.Parallel()
	const direct, holder, role = "ses_form_direct", "ses_form_holder", "form-role"
	for _, row := range []struct{ setting, gate, prefix string }{
		{setting: "", gate: "on", prefix: "notifications.agent."},
		{setting: "on", gate: "on", prefix: "notifications.dispatch.agent.TT."},
		{setting: "", gate: "off"},
	} {
		t.Run(fmt.Sprintf("the setting is %q and the delivery gate %s", row.setting, row.gate), func(t *testing.T) {
			t.Parallel()
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_SESSION_COPY_FORM": row.setting, envoybustest.ControllerDeliveryGateEnvVar: row.gate}))
			if err != nil {
				t.Fatal(err)
			}
			_, url := testnats.Start(t)
			envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
			admin := envoybustest.Fixture(testnats.Connect(t, url))
			t.Cleanup(admin.Close)
			takeNoAtomicBatches(t, admin)
			seedRoleHolder(t, admin, holder, "form-host", role)
			database := storetest.Open(t)
			seedIssues(t, database,
				`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
				`insert into issues (key, project_key, number, title, route, created_by, rank) values
					('T-1', 'TT', 1, 'Routed to a session', 'session:`+direct+`', '{"kind":"user","id":"alice"}', 'U'),
					('T-2', 'TT', 2, 'Routed to a role', 'role:`+role+`', '{"kind":"user","id":"alice"}', 'V')`,
			)
			ctx, cancel := context.WithCancel(t.Context())
			serving := make(chan struct{})
			close(serving)
			startup := &startupState{
				ctx: ctx, cancel: cancel, runner: jobRunner{roles: workerRole}, env: envGetter(nil),
				boot: bootConfig{MachineID: "session-form.example", Roles: dispatchroles.Set(dispatchroles.Worker), ControllerDeliveryGate: boot.ControllerDeliveryGate, SessionCopyForm: boot.SessionCopyForm, outboxBootConfig: outboxBootConfig{OutboxLaneWindow: boot.OutboxLaneWindow}},
				met:  metrics.New(), database: database, broker: events.NewBroker(), serving: serving, natsLog: envoybustest.Logger(t),
				envoyConfig: &config.EnvoyConfig{Envoy: config.EnvoySection{NatsURLs: []string{url}}},
			}
			closeNATS := startup.connectMessageBus()
			t.Cleanup(func() {
				cancel()
				closeNATS()
			})
			testwait.Until(t, "the outbox's reply path confirmed", func() (bool, bool) {
				connected := startup.replyPath.Connected()
				return connected, connected
			})
			stopControllerDelivery, err := startup.startControllerDeliveryService("session-form-worker", []string{url})
			if err != nil {
				t.Fatalf("start the worker's controller delivery service: %v", err)
			}
			t.Cleanup(stopControllerDelivery)
			startup.startOutbox(startup.openOutboxPools())
			t.Cleanup(func() {
				cancel()
				testwait.Receive(t, "the outbox stopped", startup.outboxStopped)
			})

			written := make([]model.Event, 2)
			for index, key := range []string{"T-1", "T-2"} {
				written[index] = model.Event{IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: model.MessageEventPayload{Message: model.Message{ID: key + "-form", IssueKey: new(key), Body: "A message."}}}
			}
			appendEvents(t, database, startup.broker, written)
			if !boot.ControllerDeliveryGate {
				testwait.Until(t, "both events backed off by the refusal of their routine copies", func() (int, bool) {
					var refused int
					if err := database.Pool.QueryRow(t.Context(), `select count(*) from event_delivery where id = any($1) and published_at is null
						and attempt_count > 0 and publish_error like '%' || $2 || ' is off%'`,
						[]int64{written[0].ID, written[1].ID}, envoybustest.ControllerDeliveryGateEnvVar).Scan(&refused); err != nil {
						t.Fatalf("read the events' back-off: %v", err)
					}
					return refused, refused == len(written)
				})
				copies := streamBySubject(t, url)
				maps.DeleteFunc(copies, func(subject string, _ []string) bool { return !strings.Contains(subject, ".agent.") })
				if published := publishedOf(t, database, written); len(copies) != 0 || len(published) != 0 {
					t.Errorf("with the delivery gate off the stream holds the sessions' copies %v and events %v are published, want both routine copies refused and both events owed", copies, published)
				}
				return
			}
			testwait.Until(t, "both events published", func() ([]int64, bool) {
				published := publishedOf(t, database, written)
				return published, len(published) == len(written)
			})
			copies := streamBySubject(t, url)
			maps.DeleteFunc(copies, func(subject string, _ []string) bool { return !strings.Contains(subject, ".agent.") })
			want := map[string][]string{
				row.prefix + direct: {fmt.Sprint(written[0].ID)},
				row.prefix + holder: {fmt.Sprint(written[1].ID)},
			}
			if !reflect.DeepEqual(copies, want) {
				t.Errorf("the stream holds the sessions' copies of events %v, want %v", copies, want)
			}
		})
	}
}

func TestADispatchProcessNamesTheProjectOfASendWithTheFormOn(t *testing.T) {
	t.Parallel()
	sends := make(chan map[string]any, 4)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode the send: %v", err)
			}
			sends <- body
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	env := map[string]string{
		"ENVOY_URL":                  listener.URL,
		"DISPATCH_SESSION_COPY_FORM": "on",
	}
	process := startDispatchProcessWith(t, storetest.Open(t).Pool.Config().ConnString(), dispatchOptions{Env: env})
	process.waitHealthy(t)
	key, _ := process.createIssue(t)
	process.mention(t, key, "Please look.", "session:s1")
	sent := testwait.Receive(t, "the mention's send to reach the listener", sends)
	project, _, _ := strings.Cut(key, "-")
	if got, named := sent["project"]; !named || got != project {
		t.Errorf("the send names the project %v, want %s with the form on", got, project)
	}
}
