package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
		dispatchHandler(http.NewServeMux(), state.met, nil, clock.Deadline{}, natsHealth{}, nil, untouchedFiles{}, "", nil, issuers{}, nil).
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
