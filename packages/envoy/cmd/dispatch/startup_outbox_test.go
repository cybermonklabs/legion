package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestAnAcknowledgedSendIsObservedInTheSendHistogram(t *testing.T) {
	t.Parallel()
	if len(outboxSendBuckets) == 0 || outboxSendBuckets[0] != 0.001 {
		t.Fatalf("send histogram buckets = %v, want the first bound at 1ms", outboxSendBuckets)
	}
	for index, bound := range outboxSendBuckets {
		if index == 0 {
			continue
		}
		previous := outboxSendBuckets[index-1]
		if bound <= previous || (bound <= 0.05 && bound > previous*1.25+1e-12) {
			t.Fatalf("send histogram buckets %g -> %g are not increasing by at most 1.25 through 50ms", previous, bound)
		}
	}
	if !slices.Contains(outboxSendBuckets, 0.05) {
		t.Errorf("send histogram has no bound at 50ms: %v", outboxSendBuckets)
	}
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	state, _ := startWithOutbox(t, url)
	testwait.Until(t, "the outbox's reply path confirmed", func() (bool, bool) { return true, state.replyPath.Connected() })
	item := contracts.Envelope{
		EventID: "send-histogram-event", DedupeKey: "send-histogram-event", Source: "dispatch", SourceEventID: "1",
		Topic: contracts.LegacyDispatchIssueSubject("T-1", "message.created"), Payload: `{}`,
	}
	if err := testwait.Receive(t, "the reply path's acknowledged owner-topic send", state.replyPath.WindowUntil(nil).PublishAsync(item)); err != nil {
		t.Fatal(err)
	}
	scrape := func() string {
		t.Helper()
		response := httptest.NewRecorder()
		dispatchHandler(http.NewServeMux(), state.met, nil, nil, clock.Deadline{}, natsHealth{}, nil, untouchedFiles{}, "", nil, issuers{}, nil).
			ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET /metrics = %d: %s", response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	const sample = `envoy_dispatch_outbox_publish_round_trip_seconds_count{destination="owner_topic"} 1`
	if body := scrape(); !slices.Contains(strings.Split(body, "\n"), sample) {
		t.Fatalf("startup's histogram did not observe the real acknowledgement:\n%s", body)
	}
	item.Topic = "notifications.dispatch.issue.invalid subject"
	if err := testwait.Receive(t, "the invalid subject refused before a send", state.replyPath.WindowUntil(nil).PublishAsync(item)); !errors.Is(err, envoybustest.ErrRefused) {
		t.Fatalf("invalid subject = %v, want ErrRefused", err)
	}
	if body := scrape(); !slices.Contains(strings.Split(body, "\n"), sample) {
		t.Fatalf("the pre-send refusal changed the acknowledged-send count:\n%s", body)
	}
}

type silentRoleService struct {
	reads chan struct{}
	sends atomic.Int32
}

func (*silentRoleService) MaxPayload() int64 { return 1 << 20 }

func (s *silentRoleService) Request(context.Context, []byte, func() bool) (envoybus.RoleServiceAnswer, error) {
	s.sends.Add(1)
	return envoybus.RoleServiceAnswer{}, envoybus.ErrNobodyListens
}

func (s *silentRoleService) Read(context.Context, string, []byte) (envoybus.RoleServiceAnswer, error) {
	select {
	case s.reads <- struct{}{}:
	default:
	}
	return envoybus.RoleServiceAnswer{}, envoybus.ErrNobodyListens
}

// The role has a live holder in the listener's buckets, so an outbox that read it there would send.
func TestAnEventThatOnlyReadsItsHolderTellsTheRoleServicesOutage(t *testing.T) {
	t.Parallel()
	const role = "outage-reads"
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	admin := envoybustest.Fixture(testnats.Connect(t, url))
	t.Cleanup(admin.Close)
	seedRoleHolder(t, admin, "ses_outage_reads", "outage-reads-host", role)
	connected, _ := startWithOutbox(t, url)
	awaitReplyPath(t, connected.replyPath, "the outbox's reply path confirmed", confirmedAndOpen)
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank) values ('T-1', 'TT', 1, 'Routed issue', 'role:`+role+`', '{"kind":"user","id":"alice"}', 'U')`,
	)

	caller, err := dispatchenvoy.NewRoleCaller("dispatch")
	if err != nil {
		t.Fatal(err)
	}
	service := &silentRoleService{reads: make(chan struct{}, 1)}
	fake, logged := clocktest.New(time.Now()), &logtest.Recorder{}
	sender, holders := dispatchenvoy.NewRoleClients(caller, service, fake, slog.New(logged))
	runOutboxOn(t, connected.replyPath, connected.natsClient, database, broker, 1, func(startup *startupState) {
		startup.roleSender, startup.roleHolders = sender, holders
	})
	appendEvents(t, database, broker, []model.Event{{IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "T-1-outage", IssueKey: new("T-1"), Body: "For the role."}}}})
	testwait.Receive(t, "the outbox to ask the role service who holds the role", service.reads)

	lineAt := func(level slog.Level, text string) func() ([]slog.Record, bool) {
		return func() ([]slog.Record, bool) {
			records := logged.Records()
			return records, slices.ContainsFunc(records, func(record slog.Record) bool { return record.Level == level && record.Message == text })
		}
	}
	testwait.Until(t, "the failed read told as a wait", lineAt(slog.LevelWarn, "dispatch outbox: role sends wait"))
	if _, told := lineAt(slog.LevelError, "dispatch outbox: role sends are not taken")(); told {
		t.Errorf("the first failed read is told as an outage: %v", logged.Records())
	}
	fake.Advance(5 * time.Minute)
	testwait.Until(t, "the outage told after five minutes of nothing but reads", lineAt(slog.LevelError, "dispatch outbox: role sends are not taken"))
	if sends := service.sends.Load(); sends != 0 {
		t.Errorf("the outbox made %d sends, want none while the holder cannot be read", sends)
	}
}

// answerRoleHolder answers each read of a role's holder in the place of the role service.
func answerRoleHolder(t *testing.T, admin *natsgo.Conn, boot bootConfig, session, process string) {
	t.Helper()
	reads, err := bus.RoleReadEndpoint(boot.RoleCaller.Subject)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 1, Holder: &native.RoleLeaseHolder{
		Session: session, ClientInstanceID: process, HolderState: native.HolderLive,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Subscribe(reads, func(asked *natsgo.Msg) { _ = asked.Respond(lease) }); err != nil {
		t.Fatal(err)
	}
}

// The listener's session bucket is opened with no record in it, since a read of a missing bucket fails
// where this one says that it holds no such session.
func TestAFeedGoesOnceToAControllerThatTheListenersStoreDoesNotHold(t *testing.T) {
	t.Parallel()
	const role, controller, process = "legion-tt-controller", "ses_feed_controller", "feed-controller-process"
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	admin := envoybustest.Fixture(testnats.Connect(t, url))
	t.Cleanup(admin.Close)
	roleresolutiontest.OpenSessionRegistry(t, admin)
	testnats.CreateKeyValueOn(t, admin, &natsgo.KeyValueConfig{Bucket: native.PresenceBucket})
	if _, err := presence.Write(testwait.Context(t), admin, controller, native.Presence{
		SessionID: controller, ClientInstanceID: process, Plugin: "pi-envoy", PluginVersion: "9.1.0", Host: "example-host", Dir: "/work", Title: "Controller",
	}); err != nil {
		t.Fatalf("write the controller's presence: %v", err)
	}

	boot := resolveWith(t, map[string]string{
		sessionDeliverySetting: sessionDeliveryEnvoy, roleDeliverySetting: roleDeliveryService, machineIDSetting: "dispatch", "DISPATCH_ROLES": "worker",
	})
	answerRoleHolder(t, admin, boot, controller, process)
	sends := make(chan native.RoleSendRequest, 8)
	envoybustest.ServeRoleSends(t, admin, func(_ context.Context, request native.RoleSendRequest) (native.RoleSendAnswer, error) {
		sends <- request
		return native.RoleSendAnswer{PublicationID: request.PublicationID, Outcome: native.RoleSendOutcomeDelivered, EventID: "evt-feed"}, nil
	}, slog.New(slog.DiscardHandler))

	state, _ := startWithOutboxAs(t, boot, clock.Real(), url)
	awaitReplyPath(t, state.replyPath, "the outbox's reply path confirmed", confirmedAndOpen)
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssues(t, database, `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`)
	runOutboxOf(t, state, database, broker)
	feed := []model.Event{{ProjectKey: new("TT"), Project: "TT", Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
		Payload: model.ControllerFeedEventPayload{Project: "TT", Text: "A feed for the controller."}}}
	appendEvents(t, database, broker, feed)
	testwait.Until(t, "the feed published", func() (held string, published bool) {
		if err := database.Pool.QueryRow(t.Context(),
			`select coalesce(publish_error, ''), published_at is not null from event_delivery where id = $1`, feed[0].ID).Scan(&held, &published); err != nil {
			t.Fatalf("read the feed: %v", err)
		}
		return held, published
	})
	if count := len(sends); count != 1 {
		t.Fatalf("the role service took the feed %d times, want once", count)
	}
	if sent := <-sends; sent.Role != role || sent.Project != "TT" || sent.DeliveryMode != native.RoleDeliveryConnectedOnly {
		t.Errorf("the feed went to role %q of project %q as %q, want %q of TT as %q", sent.Role, sent.Project, sent.DeliveryMode, role, native.RoleDeliveryConnectedOnly)
	}
}

// The holder has no presence and the read service no record. A reader without the setting would take the holder for
// stopped, while the other one says that nobody can tell.
func TestBothReadersOfARolesHolderGetTheNativeFollowersSetting(t *testing.T) {
	t.Parallel()
	const role, holder, process = "native-reviewer", "ses_native_holder", "native-holder-process"
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	admin := envoybustest.Fixture(testnats.Connect(t, url))
	t.Cleanup(admin.Close)
	testnats.CreateKeyValueOn(t, admin, &natsgo.KeyValueConfig{Bucket: native.PresenceBucket})
	boot := resolveWith(t, map[string]string{
		sessionDeliverySetting: sessionDeliveryEnvoy, roleDeliverySetting: roleDeliveryService, nativeFollowersSetting: "on",
		machineIDSetting: "dispatch", "DISPATCH_ROLES": "worker",
	})
	answerRoleHolder(t, admin, boot, holder, process)
	endpoint, err := native.DispatchEndpointSubject(native.DispatchEndpointSendsResolve, bus.ListenerSpelling(boot.MachineID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Subscribe(endpoint, func(asked *natsgo.Msg) {
		answer, _ := json.Marshal(listenerwire.SendsResolveAnswer{
			RequestID: listenerwire.ReadDispatchRequestNames(asked.Data).RequestID, Outcome: listenerwire.DispatchOutcomeSession,
			Session: &listenerwire.ResolvedSession{SessionID: holder, State: listenerwire.ResolvedUnknown, Capabilities: []string{}},
		})
		_ = asked.Respond(answer)
	}); err != nil {
		t.Fatal(err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatal(err)
	}

	state, _ := startWithOutboxAs(t, boot, clock.Real(), url)

	if found, err := state.envoyDirectory(dispatchenvoy.New("")).Role(testwait.Context(t), role); !errors.Is(err, dispatchenvoy.ErrAbsenceUnknown) {
		t.Errorf("the API reads the holder as %q (%v), want %q", found.State, err, dispatchenvoy.ErrAbsenceUnknown)
	}
	if _, err := state.holderSessions.HolderProcess(testwait.Context(t), holder, process); !errors.Is(err, dispatchenvoy.ErrAbsenceUnknown) {
		t.Errorf("the outbox reads the holder with %v, want %q", err, dispatchenvoy.ErrAbsenceUnknown)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestTheStartNamesTheCopiesAnOlderBuildOwes(t *testing.T) {
	database := storetest.Open(t)
	worker, api := jobRunner{roles: workerRole}, jobRunner{roles: apiRole}
	// started is what the start of the outbox logs above INFO in a process of runner's roles, its
	// goroutine stopped before it serves. A process whose roles hold no outbox opens no pool for it.
	started := func(t *testing.T, runner jobRunner) []slog.Record {
		t.Helper()
		var logged logtest.Recorder
		logtest.SetDefault(t, &logged)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		startup := &startupState{
			ctx: ctx, database: database, broker: events.NewBroker(), met: metrics.New(), runner: runner, serving: make(chan struct{}),
		}
		var outboxPool *store.Pool
		if runner.allows(jobOutboxPublisher) {
			outboxPool = database.Pool
		}
		startup.startOutbox(outboxPool)
		cancel()
		if outboxPool != nil {
			testwait.Receive(t, "the outbox the start made to stop", startup.outboxStopped)
		}
		var raised []slog.Record
		for _, record := range logged.Records() {
			if record.Level > slog.LevelInfo {
				raised = append(raised, record)
			}
		}
		return raised
	}

	t.Run("nothing is owed", func(t *testing.T) {
		if raised := started(t, worker); len(raised) != 0 {
			t.Fatalf("the start logged %v, want no warning and no error", raised)
		}
	})

	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('OWED', 'Owed', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('OWED-1', 'OWED', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
		insert into comments (id, issue_key, author, body)
		values ('00000000-0000-0000-0000-00000000000a', 'OWED-1', '{"kind":"user","id":"alice"}', 'Before the intents.');
		insert into comment_mentions (comment_id, target, delivery)
		values ('00000000-0000-0000-0000-00000000000a', 'session:s1', 'steer');
		insert into comment_deliveries (comment_id, target, attempt, delivery, state)
		values ('00000000-0000-0000-0000-00000000000a', 'session:s1', 1, 'steer', 'pending');
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('OWED-1', 1, 'comment.created', '{"kind":"user","id":"alice"}', '{"id":"00000000-0000-0000-0000-00000000000a"}', true);
		insert into comment_fallback_copies (comment_id, destination, event_id, session_id) values
			('00000000-0000-0000-0000-00000000000a', 'notifications.agent.s1', 1, 's1'),
			('00000000-0000-0000-0000-00000000000a', 'notifications.agent.s2', 1, 's2');
	`); err != nil {
		t.Fatalf("seed what an older build owes: %v", err)
	}
	t.Run("copies are owed", func(t *testing.T) {
		raised := started(t, worker)
		if len(raised) != 1 || raised[0].Level != slog.LevelError {
			t.Fatalf("the start logged %v, want one line at ERROR", raised)
		}
		counts := map[string]int64{}
		raised[0].Attrs(func(attr slog.Attr) bool {
			counts[attr.Key] = attr.Value.Int64()
			return true
		})
		if counts["fallback_copies"] != 2 || counts["comment_events"] != 1 || len(counts) != 2 {
			t.Fatalf("the line counts %v, want fallback_copies 2 and comment_events 1", counts)
		}
	})
	t.Run("copies are owed, in a process without the outbox", func(t *testing.T) {
		if raised := started(t, api); len(raised) != 0 {
			t.Fatalf("the start logged %v, want nothing: the process with the outbox names what is owed", raised)
		}
	})

	if _, err := database.Pool.Exec(t.Context(), `drop table comment_fallback_copies`); err != nil {
		t.Fatalf("take the table away: %v", err)
	}
	t.Run("the count fails", func(t *testing.T) {
		if raised := started(t, worker); len(raised) != 1 || raised[0].Level != slog.LevelWarn {
			t.Fatalf("the start logged %v, want one line at WARN", raised)
		}
	})
}
