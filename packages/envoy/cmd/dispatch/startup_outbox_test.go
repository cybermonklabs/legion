package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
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
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	ctx, cancel := context.WithCancel(t.Context())
	registry := metrics.New()
	state := &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: workerRole}, env: envGetter(nil), boot: bootConfig{MachineID: "histogram.example"}, met: registry,
		envoyConfig: &config.EnvoyConfig{Envoy: config.EnvoySection{NatsURLs: []string{url}}}}
	closeStream, closeNATS := state.connectMessageBus()
	t.Cleanup(func() {
		cancel()
		closeStream()
		closeNATS()
	})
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
		dispatchHandler(http.NewServeMux(), registry, nil, nil, clock.Deadline{}, natsHealth{}, nil, untouchedFiles{}, "", nil, nil, issuers{}, nil).
			ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET /metrics = %d: %s", response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	const sample = "envoy_dispatch_outbox_publish_round_trip_seconds_count 1"
	if body := scrape(); !slices.Contains(strings.Split(body, "\n"), sample) {
		t.Fatalf("startup's histogram did not observe the real acknowledgement:\n%s", body)
	}
	item.Topic = "notifications.dispatch.issue.invalid subject"
	if err := testwait.Receive(t, "the invalid subject refused before a send", state.replyPath.WindowUntil(nil).PublishAsync(item)); !errors.Is(err, bus.ErrRefused) {
		t.Fatalf("invalid subject = %v, want ErrRefused", err)
	}
	if body := scrape(); !slices.Contains(strings.Split(body, "\n"), sample) {
		t.Fatalf("the pre-send refusal changed the acknowledged-send count:\n%s", body)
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
