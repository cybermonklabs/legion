package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const capsAnUnsetStream = true

type streamInfoJetStream struct {
	nats.JetStreamContext
	config                    nats.StreamConfig
	purgedSubjects            []string
	roleMessages              int
	injectRoleMessageOnUpdate bool
	updateErr                 error
}

func (js *streamInfoJetStream) StreamInfo(_ string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	return &nats.StreamInfo{Config: js.config}, nil
}

func (js *streamInfoJetStream) UpdateStream(cfg *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	if js.updateErr != nil {
		return nil, js.updateErr
	}
	if js.injectRoleMessageOnUpdate {
		js.roleMessages++
		js.injectRoleMessageOnUpdate = false
	}
	js.config = *cfg
	return &nats.StreamInfo{Config: js.config}, nil
}

func (js *streamInfoJetStream) PurgeStream(_ string, opts ...nats.JSOpt) error {
	for _, opt := range opts {
		request, ok := opt.(*nats.StreamPurgeRequest)
		if !ok || request.Subject == "" {
			continue
		}
		js.purgedSubjects = append(js.purgedSubjects, request.Subject)
		if request.Subject == "notifications.role.>" || request.Subject == "notifications.envoy.exceptions.notifications.role.>" {
			js.roleMessages = 0
		}
	}
	return nil
}

func heldNoConsumer(context.Context, int) (consumerNamesPage, error) {
	return consumerNamesPage{Limit: namesPage}, nil
}

const silentServers = 6

func TestConnectWithContextBoundsMultipleUnresponsiveServers(t *testing.T) {
	t.Parallel()
	accepted := make(chan net.Conn, 4*silentServers)
	var reached atomic.Int32
	urls := make([]string, 0, silentServers)
	for range silentServers {
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for first := true; ; first = false {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				if first {
					reached.Add(1)
				}
				accepted <- conn
			}
		}()
		urls = append(urls, "nats://"+listener.Addr().String())
	}
	t.Cleanup(func() {
		for {
			select {
			case conn := <-accepted:
				_ = conn.Close()
			default:
				return
			}
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type ended struct {
		err     error
		reached int32
	}
	result := make(chan ended, 1)
	go func() {
		conn, err := connectWithContext(ctx, newCallbackLines(slog.Default(), "deadline-test"), "deadline-test", urls, nil, nil, clock.Real(), connectCallbacks{}, nil)
		reachedAtReturn := reached.Load()
		if conn != nil {
			conn.Close()
		}
		result <- ended{err, reachedAtReturn}
	}()
	got := testwait.Receive(t, "the connect against unresponsive servers to end at its deadline", result)
	if got.err == nil {
		t.Fatal("connect unexpectedly succeeded against unresponsive servers")
	}
	if !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("connect against unresponsive servers = %v, want its outer deadline", got.err)
	}
	if got.reached >= silentServers {
		t.Fatalf("connect returned its deadline only once the walk had reached all %d silent servers: it waited out the attempt, not its outer deadline", silentServers)
	}
}

func TestConnectWithContextDoesNotPoisonAutomaticReconnect(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)

	connectCtx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	reconnected := make(chan struct{}, 1)
	conn, err := connectWithContext(connectCtx, newCallbackLines(slog.Default(), "reconnect-dialer-test"), "reconnect-dialer-test", []string{uri}, nil, nil, clock.Real(), connectCallbacks{
		reconnected: func(*nats.Conn) { reconnected <- struct{}{} },
	}, nil)
	if err != nil {
		t.Fatalf("connect with deadline: %v", err)
	}
	defer conn.Close()
	cancel()
	<-connectCtx.Done()

	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force reconnect: %v", err)
	}
	testwait.Receive(t, "the connection to reconnect on its own after its initial context expired", reconnected)
}

func TestEnsureStreamWithConfig_updatesMaxAgeWhenExistingStreamDiffers(t *testing.T) {
	t.Parallel()
	oldConfig := *streamCfg
	oldConfig.MaxAge = time.Minute
	js := &streamInfoJetStream{config: oldConfig}
	desiredConfig := oldConfig
	desiredConfig.MaxAge = 72 * time.Hour

	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, heldNoConsumer, &desiredConfig, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure stream: %v", err)
	}

	if js.config.MaxAge != desiredConfig.MaxAge {
		t.Fatalf("stream MaxAge = %s, want %s", js.config.MaxAge, desiredConfig.MaxAge)
	}
}

const prePrivateWakeGeneration = 9

// Keep the pre-wake stream settings pinned so the rollout test can play that listener.
var streamGenerations = map[int]struct {
	maxAge, duplicates time.Duration
	subjects           []string
}{
	prePrivateWakeGeneration: {
		maxAge:     72 * time.Hour,
		duplicates: 72 * time.Hour,
		subjects: []string{
			"notifications.agent.>",
			"notifications.dispatch.>",
			"notifications.github.>",
			"notifications.slack.>",
			"notifications.legion.>",
			"notifications.ghostwispr.>",
			"notifications.whatsapp.>",
			"notifications.team.>",
			"notifications.envoy.exceptions.notifications.agent.>",
			"notifications.envoy.exceptions.notifications.team.>",
			"notifications.envoy.kept.>",
			"notifications.envoy.resume.>",
			"notifications.envoy.takeover.>",
			"envoy.private.direct_send.>",
			"notifications.envoy.github_rate.>",
		},
	},
	10: {
		maxAge:     72 * time.Hour,
		duplicates: 72 * time.Hour,
		subjects: []string{
			"notifications.agent.>",
			"notifications.dispatch.>",
			"notifications.github.>",
			"notifications.slack.>",
			"notifications.legion.>",
			"notifications.ghostwispr.>",
			"notifications.whatsapp.>",
			"notifications.team.>",
			"notifications.envoy.exceptions.notifications.agent.>",
			"notifications.envoy.exceptions.notifications.team.>",
			"notifications.envoy.kept.>",
			"notifications.envoy.resume.>",
			"notifications.envoy.takeover.>",
			"envoy.private.direct_send.>",
			"notifications.envoy.github_rate.>",
			"private.*.notifications.legion.*.wake",
		},
	},
}

func TestTheStreamConfigEqualsItsGenerationsPinnedRow(t *testing.T) {
	t.Parallel()
	row, ok := streamGenerations[streamConfigGeneration]
	if !ok {
		t.Fatalf("generation %d has no pinned row; add one with the settings it ships", streamConfigGeneration)
	}
	if streamCfg.MaxAge != row.maxAge || streamCfg.Duplicates != row.duplicates || !slices.Equal(streamCfg.Subjects, row.subjects) {
		t.Fatalf("generation %d ships MaxAge=%s Duplicates=%s Subjects=%v, but its pinned row is MaxAge=%s Duplicates=%s Subjects=%v; a changed setting takes a new generation",
			streamConfigGeneration, streamCfg.MaxAge, streamCfg.Duplicates, streamCfg.Subjects, row.maxAge, row.duplicates, row.subjects)
	}
	got := RetentionDurableConfig().FilterSubjects
	want := slices.Clone(row.subjects)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("generation %d's retention durable keeps %v, but its pinned row gives %v; a changed filter takes a new generation", streamConfigGeneration, got, want)
	}
	if RetentionDurable != "keep-to-max-age-g"+strconv.Itoa(streamConfigGeneration) {
		t.Fatalf("the retention durable is %s; want it named for generation %d", RetentionDurable, streamConfigGeneration)
	}
}

func TestStreamKeepsDirectSendReceiptsAndGitHubRateEvents(t *testing.T) {
	t.Parallel()
	subjects := StreamCarriedSubjects()
	filters := RetentionDurableConfig().FilterSubjects
	for _, lane := range []string{"envoy.private.direct_send.>", "notifications.envoy.github_rate.>"} {
		if !slices.Contains(subjects, lane) {
			t.Errorf("stream generation %d does not carry %s", streamConfigGeneration, lane)
		}
		if !slices.Contains(filters, lane) {
			t.Errorf("retention durable %s does not keep %s", RetentionDurable, lane)
		}
	}
}

func TestPrivateWakeGenerationKeepsTheHeldLaneContract(t *testing.T) {
	t.Parallel()
	const wakeFamily = "private.*.notifications.legion.*.wake"
	held := []string{"notifications.envoy.mark.>", "notifications.envoy.ownerwake.>",
		"notifications.envoy.brokerwake.>", "notifications.envoy.notice.>"}
	check := func(subjects []string) error {
		if !slices.Contains(subjects, wakeFamily) {
			return fmt.Errorf("expected the exact wake family %q", wakeFamily)
		}
		for _, subject := range subjects {
			if subject != wakeFamily && subjectsOverlap(subject, wakeFamily) {
				return fmt.Errorf("%q overlaps the private wake family", subject)
			}
			for _, lane := range held {
				if subjectsOverlap(subject, lane) {
					return fmt.Errorf("%q overlaps held-only lane %q", subject, lane)
				}
			}
		}
		return nil
	}
	if err := check(streamCfg.Subjects); err != nil {
		t.Fatal(err)
	}
	for _, subject := range streamGenerations[prePrivateWakeGeneration].subjects {
		if !slices.Contains(streamCfg.Subjects, subject) {
			t.Errorf("generation %d lost preceding subject %q", streamConfigGeneration, subject)
		}
	}
	for _, overlap := range append(slices.Clone(held), "private.>", "private.*.notifications.legion.>") {
		if err := check(append(slices.Clone(streamCfg.Subjects), overlap)); err == nil {
			t.Errorf("control accepted conflicting subject %q", overlap)
		}
	}

	deployed := append([]string{wakeFamily}, held...)
	got := reconcileSubjects(deployed, streamCfg.Subjects)
	if !slices.Equal(got.subjects[:min(len(deployed), len(got.subjects))], deployed) || len(got.replaced) != 0 {
		t.Fatalf("reconcile changed held captures %v to %v; replacements %v", deployed, got.subjects, got.replaced)
	}
}
func TestNoListenerConsumerFilterTakesTheGithubRateLane(t *testing.T) {
	t.Parallel()
	lane := contracts.GithubRateTopicPrefix + ">"
	if !slices.Contains(StreamCarriedSubjects(), lane) {
		t.Fatalf("StreamCarriedSubjects() = %q, want %s among them", StreamCarriedSubjects(), lane)
	}
	for name, filters := range map[string][]string{
		"StreamSubjects()": StreamSubjects(),
		"consumerFilterSubjects(StreamCarriedSubjects())": consumerFilterSubjects(StreamCarriedSubjects()),
	} {
		if slices.ContainsFunc(filters, func(filter string) bool { return subjectsOverlap(filter, lane) }) {
			t.Errorf("%s = %q, which takes %s", name, filters, lane)
		}
	}
}

func TestConnectOwningStreamKeepsTheSubjectsAnotherDeploymentOfTheStreamNeeds(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	other := *streamCfg
	other.Subjects = []string{"notifications.retired.>"}
	for _, subject := range streamCfg.Subjects {
		if subject != "notifications.legion.>" {
			other.Subjects = append(other.Subjects, subject)
		}
	}
	otherConn := testnats.Connect(t, uri)
	t.Cleanup(otherConn.Close)
	otherJS, err := otherConn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the other deployment's JetStream: %v", err)
	}
	if _, err := ensureStreamWithConfig(answeredStart(t), slog.Default(), otherJS, consumerNamesOn(nil, otherConn), &other, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("the other deployment creates the stream: %v", err)
	}

	client, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("this binary connects: %v", err)
	}
	t.Cleanup(client.Close)
	assertStreamSubjectsInclude(t, client.JS(), append([]string{"notifications.retired.>"}, streamCfg.Subjects...))

	if _, err := ensureStreamWithConfig(answeredStart(t), slog.Default(), otherJS, consumerNamesOn(nil, otherConn), &other, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("the other deployment restarts: %v", err)
	}
	assertStreamSubjectsInclude(t, client.JS(), append([]string{"notifications.retired.>"}, streamCfg.Subjects...))
	notice := contracts.Envelope{
		EventID:        "notice-skew",
		Source:         "agent",
		SourceEventID:  "notice-skew",
		Topic:          "notifications.legion.omp.LEGION-208",
		DedupeKey:      "legion-outbox:skew",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "notice published after the other deployment restarted",
		TraceID:        "notice-skew",
	}
	if err := client.Publish(notice); err != nil {
		t.Fatalf("publish a Legion notice after the other deployment restarted: %v", err)
	}
}

func assertStreamSubjectsInclude(t *testing.T, js nats.JetStreamContext, want []string) {
	t.Helper()
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	for _, subject := range want {
		if !slices.Contains(info.Config.Subjects, subject) {
			t.Fatalf("stream subjects = %v, missing %q", info.Config.Subjects, subject)
		}
	}
}

func TestEnsureStreamWithConfigStartsWhenADeployedSubjectOverlapsItsOwn(t *testing.T) {
	t.Parallel()
	shaped := func(legion string) nats.StreamConfig {
		cfg := *streamCfg
		cfg.Subjects = nil
		for _, subject := range streamCfg.Subjects {
			if subject == "notifications.legion.>" {
				subject = legion
			}
			cfg.Subjects = append(cfg.Subjects, subject)
		}
		return cfg
	}
	wide, narrow := shaped("notifications.legion.>"), shaped("notifications.legion.*.*")

	for _, tc := range []struct {
		name            string
		deployed, start nats.StreamConfig
	}{
		{name: "widen", deployed: narrow, start: wide},
		{name: "narrow", deployed: wide, start: narrow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri := testnats.URL(t)
			conn := testnats.Connect(t, uri)
			t.Cleanup(conn.Close)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			if err := js.DeleteStream(Stream); err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
				t.Fatalf("reset stream: %v", err)
			}
			if _, err := ensureStreamWithConfig(answeredStart(t), slog.Default(), js, consumerNamesOn(nil, conn), &tc.deployed, capsAnUnsetStream, atStart); err != nil {
				t.Fatalf("the deployed binary creates the stream: %v", err)
			}
			for _, step := range []struct {
				name string
				cfg  nats.StreamConfig
			}{
				{name: "the new binary starts", cfg: tc.start},
				{name: "the rollback starts", cfg: tc.deployed},
				{name: "the new binary starts again", cfg: tc.start},
			} {
				if _, err := ensureStreamWithConfig(answeredStart(t), slog.Default(), js, consumerNamesOn(nil, conn), &step.cfg, capsAnUnsetStream, atStart); err != nil {
					t.Fatalf("%s: %v", step.name, err)
				}
				info, err := js.StreamInfo(Stream)
				if err != nil {
					t.Fatalf("%s: read stream: %v", step.name, err)
				}
				got, want := slices.Clone(info.Config.Subjects), slices.Clone(step.cfg.Subjects)
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Fatalf("%s: stream subjects = %v, want the starting binary's %v", step.name, info.Config.Subjects, step.cfg.Subjects)
				}
			}
		})
	}
}

type capturedLogs struct {
	logtest.Buffer
	logger *slog.Logger
}

func (l *capturedLogs) records(t *testing.T) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(l.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

func (l *capturedLogs) recordsWithMsg(t *testing.T, message string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, record := range l.records(t) {
		if record["msg"] == message {
			records = append(records, record)
		}
	}
	return records
}

func captureLogs() *capturedLogs {
	logs := &capturedLogs{}
	logs.logger = slog.New(slog.NewJSONHandler(logs, nil))
	return logs
}

func TestEnsureStreamWithConfigNamesEverySubjectThatReplacedAnOverlappingOne(t *testing.T) {
	t.Parallel()
	logs := captureLogs()
	deployed := *streamCfg
	deployed.Subjects = []string{"notifications.agent.>", "notifications.legion.>"}
	own := *streamCfg
	own.Subjects = []string{"notifications.agent.>", "notifications.legion.*", "notifications.legion.*.*"}
	js := &streamInfoJetStream{config: deployed}
	if _, err := ensureStreamWithConfig(t.Context(), logs.logger, js, heldNoConsumer, &own, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure stream: %v", err)
	}
	records := logs.recordsWithMsg(t, "envoy nats stream subject replaced by an overlapping one")
	if len(records) != 1 {
		t.Fatalf("replacement records = %v, want one for notifications.legion.>", records)
	}
	if records[0]["dropped"] != "notifications.legion.>" {
		t.Fatalf("dropped = %v, want notifications.legion.>", records[0]["dropped"])
	}
	kept, _ := records[0]["kept"].([]any)
	if !reflect.DeepEqual(kept, []any{"notifications.legion.*", "notifications.legion.*.*"}) {
		t.Fatalf("kept = %v, want both subjects that replaced it", records[0]["kept"])
	}
}

func TestEnsureStreamWithConfigLogsNoReconciliationWhenTheUpdateFails(t *testing.T) {
	t.Parallel()
	logs := captureLogs()
	deployed := *streamCfg
	deployed.Subjects = []string{"notifications.retired.>", "notifications.legion.>"}
	own := *streamCfg
	own.Subjects = []string{"notifications.legion.*"}
	js := &streamInfoJetStream{config: deployed, updateErr: errors.New("update refused")}
	if _, err := ensureStreamWithConfig(t.Context(), logs.logger, js, heldNoConsumer, &own, capsAnUnsetStream, atStart); err == nil {
		t.Fatal("ensure stream succeeded, want the update's error")
	}
	for _, message := range []string{
		"envoy nats stream subject replaced by an overlapping one",
		"envoy nats stream keeps subjects this binary does not compile",
	} {
		if records := logs.recordsWithMsg(t, message); len(records) != 0 {
			t.Fatalf("%q logged %v although the update failed", message, records)
		}
	}
}

func streamTestJetStream(t *testing.T) (nats.JetStreamContext, consumerNamesPages) {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js, consumerNamesOn(nil, conn)
}

func answeredStart(t *testing.T) context.Context {
	t.Helper()
	ctx := testwait.Context(t)
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return ctx
	}
	return withStartGuard(ctx, time.Until(end))
}

func deployedStream(t *testing.T, js nats.JetStreamContext) *nats.StreamInfo {
	t.Helper()
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	return info
}

func TestEnsureStreamWithConfigCreatesTheStreamWithAFreshID(t *testing.T) {
	t.Parallel()
	var ids []string
	for _, name := range []string{"first stream", "second stream"} {
		t.Run(name, func(t *testing.T) {
			js, pages := streamTestJetStream(t)
			if _, err := ensureStreamWithConfig(answeredStart(t), slog.Default(), js, pages, streamCfg, capsAnUnsetStream, atStart); err != nil {
				t.Fatalf("create stream: %v", err)
			}
			id := deployedStream(t, js).Config.Metadata[StreamIDMetadataKey]
			if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
				t.Fatalf("stream id = %q, want 32 hex digits", id)
			}
			ids = append(ids, id)
		})
	}
	if len(ids) == 2 && ids[0] == ids[1] {
		t.Fatalf("both streams got id %q", ids[0])
	}
}

func TestEnsureStreamWithConfigGivesADeployedStreamWithoutAnIDOne(t *testing.T) {
	t.Parallel()
	js, pages := streamTestJetStream(t)
	deployed := *streamCfg
	deployed.Description = "deployed by operations"
	deployed.MaxMsgs = 100_000
	deployed.MaxBytes = 64 << 20
	deployed.MaxMsgsPerSubject = 1_000
	deployed.Metadata = map[string]string{"owner": "operations"}
	if _, err := js.AddStream(&deployed); err != nil {
		t.Fatalf("create the stream without an id: %v", err)
	}
	before := deployedStream(t, js).Config

	if _, err := ensureStreamWithConfig(answeredStart(t), slog.Default(), js, pages, streamCfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure stream: %v", err)
	}

	info := deployedStream(t, js)
	id := info.Config.Metadata[StreamIDMetadataKey]
	if id == "" {
		t.Fatalf("stream metadata = %v, want an id", info.Config.Metadata)
	}
	want := before
	want.Metadata = maps.Clone(before.Metadata)
	want.Metadata[StreamIDMetadataKey] = id
	want.Metadata[streamGenerationKey] = strconv.Itoa(streamConfigGeneration)
	if !reflect.DeepEqual(info.Config, want) {
		t.Fatalf("stream config = %+v, want the deployed one with only the id and the generation added: %+v", info.Config, want)
	}
	if _, err := ensureStreamWithConfig(answeredStart(t), slog.Default(), js, pages, streamCfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("second start: %v", err)
	}
	if again := deployedStream(t, js).Config.Metadata[StreamIDMetadataKey]; again != id {
		t.Fatalf("stream id = %q after a second start, want %q", again, id)
	}
}

func TestEnsureStreamWithConfigKeepsTheIDAndMetadataWhenItReconcilesTheStream(t *testing.T) {
	t.Parallel()
	js, pages := streamTestJetStream(t)
	deployed := *streamCfg
	deployed.MaxAge = time.Hour
	deployed.Duplicates = time.Hour
	deployed.Subjects = slices.DeleteFunc(slices.Clone(streamCfg.Subjects), func(subject string) bool {
		return subject == "notifications.legion.>"
	})
	deployed.Metadata = map[string]string{StreamIDMetadataKey: "deployed-id", "owner": "operations"}
	if _, err := js.AddStream(&deployed); err != nil {
		t.Fatalf("create the deployed stream: %v", err)
	}

	if _, err := ensureStreamWithConfig(answeredStart(t), slog.Default(), js, pages, streamCfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure stream: %v", err)
	}

	info := deployedStream(t, js)
	if info.Config.MaxAge != streamCfg.MaxAge || !slices.Contains(info.Config.Subjects, "notifications.legion.>") {
		t.Fatalf("stream config = %+v, want the binary's retention and subjects", info.Config)
	}
	if info.Config.Metadata[StreamIDMetadataKey] != "deployed-id" || info.Config.Metadata["owner"] != "operations" {
		t.Fatalf("stream metadata = %v, want the id deployed-id and owner kept", info.Config.Metadata)
	}
}

func TestEnsureStreamWithConfigNeverReplacesTheStreamsID(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("this binary connects: %v", err)
	}
	t.Cleanup(client.Close)
	id := deployedStream(t, client.JS()).Config.Metadata[StreamIDMetadataKey]
	if id == "" {
		t.Fatal("the created stream has no id")
	}

	otherConn := testnats.Connect(t, uri)
	t.Cleanup(otherConn.Close)
	otherJS, err := otherConn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the other deployment's JetStream: %v", err)
	}
	other := *streamCfg
	other.Subjects = append(slices.Clone(streamCfg.Subjects), "notifications.retired.>")
	if _, err := ensureStreamWithConfig(answeredStart(t), slog.Default(), otherJS, consumerNamesOn(nil, otherConn), &other, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("the other deployment starts: %v", err)
	}
	if got := deployedStream(t, otherJS).Config.Metadata[StreamIDMetadataKey]; got != id {
		t.Fatalf("stream id = %q after the other deployment's start, want %q", got, id)
	}

	restarted, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("this binary restarts: %v", err)
	}
	t.Cleanup(restarted.Close)
	if got := deployedStream(t, restarted.JS()).Config.Metadata[StreamIDMetadataKey]; got != id {
		t.Fatalf("stream id = %q after a restart, want %q", got, id)
	}

	if _, err := ensureStreamWithConfig(answeredStart(t), slog.Default(), &createdMeanwhileJetStream{JetStreamContext: otherJS}, consumerNamesOn(nil, otherConn), streamCfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("a start that found no stream before another created it: %v", err)
	}
	if got := deployedStream(t, otherJS).Config.Metadata[StreamIDMetadataKey]; got != id {
		t.Fatalf("stream id = %q after a start that found no stream, want %q", got, id)
	}
}

type createdMeanwhileJetStream struct {
	nats.JetStreamContext
	answered bool
}

func (js *createdMeanwhileJetStream) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if !js.answered {
		js.answered = true
		return nil, nats.ErrStreamNotFound
	}
	return js.JetStreamContext.StreamInfo(stream, opts...)
}

type staleStreamInfoJetStream struct {
	nats.JetStreamContext
	read    nats.StreamInfo
	updates []nats.StreamConfig
}

func (js *staleStreamInfoJetStream) StreamInfo(_ string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	info := js.read
	return &info, nil
}

func (js *staleStreamInfoJetStream) UpdateStream(cfg *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.updates = append(js.updates, *cfg)
	return &nats.StreamInfo{Config: *cfg}, nil
}

func TestEnsureStreamWithConfigRacingStartsWriteOneID(t *testing.T) {
	t.Parallel()
	js := &staleStreamInfoJetStream{read: nats.StreamInfo{
		Config:  *streamCfg,
		Created: time.Date(2026, 10, 27, 9, 30, 0, 123456789, time.UTC),
	}}
	for _, start := range []string{"the listener", "the provisioning step"} {
		if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, heldNoConsumer, streamCfg, capsAnUnsetStream, atStart); err != nil {
			t.Fatalf("%s starts: %v", start, err)
		}
	}
	if len(js.updates) != 2 {
		t.Fatalf("updates = %d, want one per start", len(js.updates))
	}
	first, second := js.updates[0].Metadata[StreamIDMetadataKey], js.updates[1].Metadata[StreamIDMetadataKey]
	if first == "" || first != second {
		t.Fatalf("racing starts wrote ids %q and %q, want one id", first, second)
	}
}

func TestListenerOwnLaneCoversEveryLaneTheListenerOwns(t *testing.T) {
	t.Parallel()
	lanes := ListenerOwnLanes()
	if len(lanes) != len(listenerOwnStreamLanes) {
		t.Fatalf("ListenerOwnLanes() = %q, want one entry for each of %q", lanes, listenerOwnStreamLanes)
	}
	for _, lane := range lanes {
		if strings.HasSuffix(lane, ">") || !strings.HasSuffix(lane, ".") {
			t.Fatalf("the listener's lane %q is not the prefix every topic of it begins with", lane)
		}
		for _, topic := range []string{lane + ">", lane + "a-topic", lane + "a.deeper.topic", lane + "*"} {
			if got := ListenerOwnLaneOf(topic); got != lane {
				t.Errorf("ListenerOwnLaneOf(%q) = %q, want the listener's own lane %q it lies under", topic, got, lane)
			}
		}
	}
	for _, topic := range []string{
		"notifications.agent.ses_a",
		"notifications.dispatch.issue.KEY-1.ask.answered",
		ExceptionTopicPrefix + contracts.LegacyAgentSubject("ses_a"),
		"notifications.envoy.deliver.ses_a",
		"notifications.envoy.>",
		"notifications.>",
	} {
		if lane := ListenerOwnLaneOf(topic); lane != "" {
			t.Errorf("ListenerOwnLaneOf(%q) = %q, want \"\": no lane of the listener's holds every subject it matches", topic, lane)
		}
	}
}
