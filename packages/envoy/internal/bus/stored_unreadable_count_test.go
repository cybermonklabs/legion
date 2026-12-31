package bus_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const unreadableReadsWriter = "stored_unreadable_test"

func unreadableReadsCounted(t *testing.T, registry *metrics.Registry) (int64, bool) {
	t.Helper()
	const name = "envoy_unreadable_subject_total"
	series := fmt.Sprintf("%s{stream=%q,writer=%q} ", name, bus.Stream, unreadableReadsWriter)
	return bus.UnreadableCount(t, registry, bus.Stream, unreadableReadsWriter),
		strings.Contains(string(registry.Text(name)), series)
}

type loggedLines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *loggedLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

type unreadableLine struct {
	Level             string `json:"level"`
	Stream            string `json:"stream"`
	Subject           string `json:"subject"`
	Kind              string `json:"kind"`
	Role              string `json:"role"`
	SessionID         string `json:"session_id"`
	PreviousSessionID string `json:"previous_session_id"`
	Read              string `json:"read"`
	Sequence          uint64 `json:"sequence"`
	FromSequence      uint64 `json:"from_sequence"`
	NewestSequence    uint64 `json:"newest_sequence"`
	Since             string `json:"since"`
	Writer            string `json:"writer"`
}

func (l *loggedLines) unreadable(t *testing.T) []unreadableLine {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var found []unreadableLine
	for line := range strings.Lines(l.buf.String()) {
		var record struct {
			Msg string `json:"msg"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("the client logged %q, which is not JSON: %v", line, err)
		}
		if record.Msg != bus.UnreadableSubjectLine {
			continue
		}
		var logged unreadableLine
		if err := json.Unmarshal([]byte(line), &logged); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		found = append(found, logged)
	}
	return found
}

func TestEachStoredReadTheLeaderCannotServeLogsOneErrorLine(t *testing.T) {
	t.Parallel()
	logs := &loggedLines{}
	s := newUnreadableStream(t,
		bus.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))),
		bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(metrics.New()), unreadableReadsWriter))
	since := time.Now().Add(-time.Minute)
	role, session, successor := "logged-role-"+id.New(), "ses_logged_"+id.New(), "ses_logged_successor_"+id.New()
	agent := contracts.LegacyAgentSubject(session)
	first := s.store(t, agent, 1)[0]
	info, err := s.js.StreamInfo(bus.Stream, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the test stream's capture subjects: %v", err)
	}
	extended := info.Config
	extended.Subjects = append(slices.Clone(extended.Subjects), contracts.RoleSubject("PRIV", role))
	if _, err := s.js.UpdateStream(&extended, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("capture the test's role subject: %v", err)
	}
	for _, row := range []struct {
		name    string
		kind    bustest.ReadKind
		subject string
		read    func(subject string) error
		want    unreadableLine
	}{
		{"NextStoredMessage of an agent subject", bustest.NextRead, agent, func(subject string) error {
			_, err := s.client.NextStoredMessage(testwait.Context(t), subject, first)
			return err
		}, unreadableLine{Kind: "agent", SessionID: session, Read: "next", FromSequence: first, NewestSequence: first}},
		{"StoredCopyAt of a message on the second subject that its caller names", bustest.NextRead, agent, func(subject string) error {
			s.reads.Fail(bustest.SequenceRead, "", -1)
			_, err := s.client.StoredCopyAt(testwait.Context(t), first, contracts.LegacyAgentSubject(successor), subject)
			return err
		}, unreadableLine{Kind: "agent", SessionID: session, Read: "next", FromSequence: first, NewestSequence: first}},
		{"FirstStoredMessageSince of an agent subject", bustest.SinceRead, agent, func(subject string) error {
			_, err := s.client.FirstStoredMessageSince(testwait.Context(t), subject, since)
			return err
		}, unreadableLine{Kind: "agent", SessionID: session, Read: "since", NewestSequence: first, Since: since.UTC().Format(time.RFC3339Nano)}},
		{"NextStoredMessage whose newest read also misses", bustest.NextRead, agent, func(subject string) error {
			s.reads.Fail(bustest.LastRead, subject, -1)
			_, err := s.client.NextStoredMessage(testwait.Context(t), subject, first)
			return err
		}, unreadableLine{Kind: "agent", SessionID: session, Read: "next", FromSequence: first}},
		{"FirstStoredMessageSince whose newest read also misses", bustest.SinceRead, agent, func(subject string) error {
			s.reads.Fail(bustest.LastRead, subject, -1)
			_, err := s.client.FirstStoredMessageSince(testwait.Context(t), subject, since)
			return err
		}, unreadableLine{Kind: "agent", SessionID: session, Read: "since", Since: since.UTC().Format(time.RFC3339Nano)}},
		{"LastStoredSequence of a kept role lane", bustest.LastRead, bus.KeptRoleSubject(role), func(subject string) error {
			_, err := s.client.LastStoredSequence(testwait.Context(t), subject)
			return err
		}, unreadableLine{Kind: "kept role lane", Role: role, Read: "end"}},
		{"ReadKeptRoleCursorAt of a kept lane's cursor", bustest.LastRead, bus.KeptRoleCursorSubject(role), func(subject string) error {
			_, err := s.client.ReadKeptRoleCursorAt(testwait.Context(t), role, subject)
			return err
		}, unreadableLine{Kind: "kept role cursor", Role: role, Read: "end"}},
		{"LastStoredMessage of a handover record", bustest.LastRead, bus.HandoverSubject(role, session, successor), func(subject string) error {
			_, err := s.client.LastStoredMessage(testwait.Context(t), subject)
			return err
		}, unreadableLine{Kind: "handover record", Role: role, PreviousSessionID: session, SessionID: successor, Read: "end"}},
		{"LastStoredMessage of a project-qualified agent subject", bustest.LastRead, contracts.AgentSubject("PRIV", session), func(subject string) error {
			_, err := s.client.LastStoredMessage(testwait.Context(t), subject)
			return err
		}, unreadableLine{Kind: "agent", SessionID: session, Read: "end"}},
		{"LastStoredMessage of a project-qualified role subject", bustest.LastRead, contracts.RoleSubject("PRIV", role), func(subject string) error {
			_, err := s.client.LastStoredMessage(testwait.Context(t), subject)
			return err
		}, unreadableLine{Kind: "role", Role: role, Read: "end"}},
	} {
		if row.subject != agent {
			s.store(t, row.subject, 1)
		}
		s.reads.Fail(row.kind, row.subject, -1)
		before := len(logs.unreadable(t))
		if err := row.read(row.subject); !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Errorf("%s answered %v; want bus.ErrUnreadableSubject", row.name, err)
		}
		s.reads.Heal()
		lines := logs.unreadable(t)[before:]
		want := row.want
		want.Level, want.Stream, want.Subject, want.Writer = "ERROR", bus.Stream, row.subject, unreadableReadsWriter
		if len(lines) != 1 || lines[0] != want {
			t.Errorf("%s logged %+v; want one line %q:\n%+v", row.name, lines, bus.UnreadableSubjectLine, want)
		}
	}
}

func TestAConsumerFirstOwnMessageReadNamesItsKnownSessionAcrossProjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		mode           consumernames.Mode
		subject, query string
	}{
		{"fixed", consumernames.ModeFixed, "notifications.agent.PRIV.ses_first_own_project", "notifications.agent.*.ses_first_own_project"},
		{"fresh", consumernames.ModeFresh, "notifications.agent.PRIV.ses_first_own_project", "notifications.agent.*.ses_first_own_project"},
		{"fixed, on Dispatch's form", consumernames.ModeFixed, "notifications.dispatch.agent.PRIV.ses_first_own_project", "notifications.dispatch.agent.*.ses_first_own_project"},
	} {
		t.Run(row.name, func(t *testing.T) {
			mode, subject, query := row.mode, row.subject, row.query
			s := newUnreadableStream(t)
			registry := metrics.New()
			logs := &loggedLines{}
			logger := slog.New(slog.NewJSONHandler(logs, nil))
			consumers, err := bus.ConnectSessionConsumers([]string{s.reads.URL()}, 0, logger,
				bus.WithConsumerNames(mode), bus.WithLogger(logger),
				bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), "listener"))
			if err != nil {
				t.Fatalf("connect session consumers: %v", err)
			}
			t.Cleanup(consumers.Close)
			ctx := testwait.Context(t)
			if mode == consumernames.ModeFresh {
				conn := s.client.Connection()
				if _, err := consumernames.CreateSessionBucket(ctx, conn, bus.ConnRequester{Conn: conn}, 1,
					consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
					t.Fatalf("create the selection bucket: %v", err)
				}
			}
			const session = "ses_first_own_project"
			const legacy = "notifications.agent.ses_first_own_project"
			first := s.store(t, subject, 1)[0]
			s.reads.Fail(bustest.NextRead, query, -1)
			start, err := consumers.Ensure(ctx, session, []string{legacy}, 0)
			requireUnreadable(t, "the consumer's first own message", start.StartSeq, err, query)
			if start.Created {
				t.Errorf("the unreadable first own message created a consumer: %+v", start)
			}
			reads := s.reads.Reads()
			if readsOf(reads, bustest.NextRead, legacy) != 0 ||
				readsOf(reads, bustest.NextRead, query) != 2 ||
				readsOf(reads, bustest.LastRead, query) != 2 {
				t.Errorf("the consumer's empty legacy lane and unreadable project lane produced reads %+v; want no legacy next, two project nexts and two project end reads", reads)
			}
			for _, read := range reads {
				if read.Kind == bustest.LastRead && read.Subject == query && !read.NoHeader {
					t.Errorf("the project end read asked for a full message: %+v", read)
				}
			}
			lines := logs.unreadable(t)
			want := unreadableLine{
				Level: "ERROR", Stream: bus.Stream, Subject: query, Kind: "agent", SessionID: session,
				Read: "next", FromSequence: 1, NewestSequence: first, Writer: "listener_session",
			}
			if len(lines) != 1 || lines[0] != want {
				t.Errorf("the consumer's project read logged %+v; want one ERROR naming its known session:\n%+v", lines, want)
			}
			requireListenerUnreadableMetrics(t, registry, 1, 0)

			s.reads.Fail(bustest.NextRead, query, 1)
			start, err = consumers.Ensure(ctx, session, []string{legacy}, 0)
			if err != nil || !start.Created || start.StartSeq != first {
				t.Errorf("a first own message whose second read recovers = %+v, %v; want a consumer created at %d", start, err, first)
			}
			s.reads.Heal()
			if lines := logs.unreadable(t); len(lines) != 1 {
				t.Errorf("the recovered consumer start left %d persistent ERROR lines; want only the first one", len(lines))
			}
			requireListenerUnreadableMetrics(t, registry, 1, 0)
		})
	}
}

func requireListenerUnreadableMetrics(t *testing.T, registry *metrics.Registry, sessionCount, roleCount int64) {
	t.Helper()
	reply := httptest.NewRecorder()
	registry.Handler().ServeHTTP(reply, httptest.NewRequest("GET", "/metrics", nil))
	scrape := reply.Body.String()
	for name, kind := range map[string]string{
		"envoy_unreadable_subject_total": "counter",
		"envoy_unreadable_subjects":      "gauge",
	} {
		if !strings.Contains(scrape, "# TYPE "+name+" "+kind+"\n") {
			t.Errorf("the production metric handler serves no %s family %s:\n%s", kind, name, scrape)
		}
		var samples []string
		for line := range strings.Lines(scrape) {
			if strings.HasPrefix(line, name+"{") {
				samples = append(samples, strings.TrimSuffix(line, "\n"))
			}
		}
		want := []string{
			fmt.Sprintf("%s{stream=%q,writer=%q} %d", name, bus.Stream, "listener_role", roleCount),
			fmt.Sprintf("%s{stream=%q,writer=%q} %d", name, bus.Stream, "listener_session", sessionCount),
		}
		for _, series := range bus.ClientUnreadableSeries("listener") {
			if series.Writer != "listener_role" && series.Writer != "listener_session" {
				want = append(want, fmt.Sprintf("%s{stream=%q,writer=%q} 0", name, series.Stream, series.Writer))
			}
		}
		slices.Sort(samples)
		slices.Sort(want)
		if !slices.Equal(samples, want) {
			t.Errorf("the production metric handler serves %q; want only the bounded stream/writer series %q", samples, want)
		}
	}
}

func TestUnreadableSubjectsGaugeMirrorsItsCounterWithoutCountingRecoveredReads(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	counter := bus.RegisterUnreadableSubjects(registry)
	sessions := newUnreadableStream(t, bus.WithUnreadableSubjects(counter, "listener"))
	requireMetrics := func(sessionCount, roleCount int64) {
		t.Helper()
		requireListenerUnreadableMetrics(t, registry, sessionCount, roleCount)
	}
	requireMetrics(0, 0)
	ctx := testwait.Context(t)
	subject := unreadableSubject()
	first := sessions.store(t, subject, 1)[0]
	sessions.reads.Fail(bustest.NextRead, subject, -1)
	_, err := sessions.client.NextStoredMessage(ctx, subject, first)
	requireUnreadable(t, "the session reader", 0, err, subject)
	requireMetrics(1, 0)
	sessions.reads.Heal()
	roleSubject := bus.KeptRoleSubject("gauge-role-" + id.New())
	sessions.store(t, roleSubject, 1)
	sessions.reads.Fail(bustest.LastRead, roleSubject, -1)
	_, err = sessions.client.LastStoredSequence(ctx, roleSubject)
	requireUnreadable(t, "the role reader", 0, err, roleSubject)
	requireMetrics(1, 1)
	sessions.reads.Heal()
	for _, row := range storedReads {
		t.Run(row.name, func(t *testing.T) {
			recovered := unreadableSubject()
			stored := sessions.store(t, recovered, 1)[0]
			sessions.reads.Fail(row.kind, recovered, 1)
			if _, err := row.read(ctx, sessions.client, recovered, stored, time.Now().Add(-time.Minute)); err != nil {
				t.Fatalf("a recovered %s answered %v", row.name, err)
			}
			sessions.reads.Heal()
			if seq, err := row.read(ctx, sessions.client, unreadableSubject(), 1, time.Now()); row.end {
				if seq != 0 || err != nil {
					t.Fatalf("a genuine empty end answered %d, %v", seq, err)
				}
			} else if !errors.Is(err, natsgo.ErrMsgNotFound) {
				t.Fatalf("a genuine empty end answered %v", err)
			}
			aged := unreadableSubject()
			stored = sessions.store(t, aged, 1)[0]
			sessions.reads.Fail(row.kind, aged, -1)
			leaveAt := 2
			if row.end {
				leaveAt = 1
			}
			sessions.leaveAt(t, row.kind, aged, leaveAt)
			if seq, err := row.read(ctx, sessions.client, aged, stored, time.Now().Add(-time.Minute)); row.end {
				if seq != 0 || err != nil {
					t.Fatalf("a subject whose messages left answered %d, %v", seq, err)
				}
			} else if !errors.Is(err, natsgo.ErrMsgNotFound) {
				t.Fatalf("a subject whose messages left answered %v", err)
			}
			sessions.reads.Before(nil)
			sessions.reads.Heal()
			requireMetrics(1, 1)
		})
	}
}

//nolint:paralleltest // it swaps the process default logger (logtest.SetDefault) to prove the production sink without WithLogger.
func TestPersistentUnreadableReadUsesDefaultLoggerAndSilencesRecoveredOrEndedReads(t *testing.T) {
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	registry := metrics.New()
	s := newUnreadableStream(t, bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), unreadableReadsWriter))
	ctx := testwait.Context(t)
	unreadableLines := func(subject string) []map[string]any {
		t.Helper()
		var found []map[string]any
		for _, line := range logtest.JSONLines(t, logs.String()) {
			if line["level"] == "ERROR" && line["stream"] == bus.Stream && line["subject"] == subject {
				found = append(found, line)
			}
		}
		return found
	}

	subject := unreadableSubject()
	first := s.store(t, subject, 1)[0]
	s.reads.Fail(bustest.NextRead, subject, -1)
	_, err := s.client.NextStoredMessage(ctx, subject, first)
	requireUnreadable(t, "persistent default-sink miss", 0, err, subject)
	s.reads.Heal()
	lines := unreadableLines(subject)
	if len(lines) != 1 || lines[0]["kind"] != "agent" || lines[0]["read"] != "next" || lines[0]["from_sequence"] != float64(first) || lines[0]["newest_sequence"] != float64(first) || lines[0]["writer"] != unreadableReadsWriter {
		t.Fatalf("default sink logged %+v for %s; want one ERROR line with agent coordinates and writer %s", lines, subject, unreadableReadsWriter)
	}
	if count, ok := unreadableReadsCounted(t, registry); !ok || count != 1 {
		t.Fatalf("counter = %d (declared %t); want 1", count, ok)
	}

	endSubject := bus.KeptRoleSubject("default-end-" + id.New())
	s.store(t, endSubject, 1)
	s.reads.Fail(bustest.LastRead, endSubject, -1)
	_, err = s.client.LastStoredSequence(ctx, endSubject)
	requireUnreadable(t, "end miss", 0, err, endSubject)
	s.reads.Heal()
	endLines := unreadableLines(endSubject)
	if len(endLines) != 1 || endLines[0]["kind"] != "kept role lane" || endLines[0]["read"] != "end" {
		t.Fatalf("default sink logged %+v for %s; want one end ERROR line", endLines, endSubject)
	}
	if _, invented := endLines[0]["newest_sequence"]; invented && endLines[0]["newest_sequence"] != float64(0) {
		t.Fatalf("an unreadable end invented newest_sequence %v", endLines[0]["newest_sequence"])
	}
	if count, _ := unreadableReadsCounted(t, registry); count != 2 {
		t.Fatalf("counter after end miss = %d; want 2", count)
	}

	recovered := unreadableSubject()
	stored := s.store(t, recovered, 1)[0]
	s.reads.Fail(bustest.NextRead, recovered, 1)
	if _, err := s.client.NextStoredMessage(ctx, recovered, stored); err != nil {
		t.Fatalf("recovered read answered %v", err)
	}
	s.reads.Heal()
	if got := unreadableLines(recovered); len(got) != 0 {
		t.Fatalf("recovered read logged %+v; want none", got)
	}

	empty := unreadableSubject()
	if _, err := s.client.NextStoredMessage(ctx, empty, 1); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("empty subject answered %v; want nats.ErrMsgNotFound", err)
	}
	if got := unreadableLines(empty); len(got) != 0 {
		t.Fatalf("genuine empty end logged %+v; want none", got)
	}

	aged := unreadableSubject()
	stored = s.store(t, aged, 1)[0]
	s.reads.Fail(bustest.NextRead, aged, -1)
	s.leaveAt(t, bustest.NextRead, aged, 2)
	if _, err := s.client.NextStoredMessage(ctx, aged, stored); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("aged-out subject answered %v; want nats.ErrMsgNotFound", err)
	}
	s.reads.Before(nil)
	s.reads.Heal()
	if got := unreadableLines(aged); len(got) != 0 {
		t.Fatalf("aged-out read logged %+v; want none", got)
	}
	if count, _ := unreadableReadsCounted(t, registry); count != 2 {
		t.Fatalf("recovered, empty and aged-out reads moved counter to %d; want 2", count)
	}
}

func TestCallerKnownStoredReadOwnerReachesEveryEndReaderWithoutChangingOtherWriters(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, writer, wantWriter, kind, role, session string
		owner                                         bus.StoredReadOwnerKind
		id                                            string
	}{
		{"listener role wake", "listener", "listener_role", "legion wake", "known-role", "", bus.RoleWakeReadOwner, "known-role"},
		{"other writer kept role", unreadableReadsWriter, unreadableReadsWriter, "kept role lane", "known-role", "", bus.KeptRoleReadOwner, "known-role"},
		{"other writer role wake", unreadableReadsWriter, unreadableReadsWriter, "legion wake", "known-role", "", bus.RoleWakeReadOwner, "known-role"},
		{"other writer session wake", unreadableReadsWriter, unreadableReadsWriter, "legion wake", "", "ses_known", bus.SessionWakeReadOwner, "ses_known"},
	} {
		t.Run(row.name, func(t *testing.T) {
			registry := metrics.New()
			logs := &loggedLines{}
			s := newUnreadableStream(t, bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), row.writer),
				bus.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
			subject := bus.LegionWakeTopic
			seq := s.store(t, subject, 1)[0]
			parent := testwait.Context(t)
			ctx, cancel := context.WithCancel(bus.WithStoredReadOwner(parent, row.owner, row.id))
			defer cancel()
			for i, read := range storedReads {
				s.reads.Fail(read.kind, subject, -1)
				_, err := read.read(ctx, s.client, subject, seq, time.Now().Add(-time.Minute))
				requireUnreadable(t, read.name, 0, err, subject)
				s.reads.Heal()
				lines := logs.unreadable(t)
				if len(lines) != i+1 {
					t.Fatalf("%s produced %d ERROR lines; want %d", read.name, len(lines), i+1)
				}
				line := lines[i]
				if line.Level != "ERROR" || line.Subject != subject || line.Kind != row.kind ||
					line.Role != row.role || line.SessionID != row.session || line.Writer != row.wantWriter {
					t.Errorf("%s logged %+v; want owner kind %s, role %q, session %q, writer %s",
						read.name, line, row.kind, row.role, row.session, row.wantWriter)
				}
				if got := bus.UnreadableCount(t, registry, bus.Stream, row.wantWriter); got != int64(i+1) {
					t.Errorf("%s count = %d; want %d", read.name, got, i+1)
				}
			}
			scrape := string(registry.Text("envoy_unreadable_subject_total"))
			if row.writer != "listener" && strings.Contains(scrape, `writer="listener_`) {
				t.Errorf("caller identity created a listener series on another writer:\n%s", scrape)
			}
			s.reads.Fail(bustest.NextRead, subject, -1)
			_, err := s.client.NextStoredMessage(parent, subject, seq)
			requireUnreadable(t, "the unannotated parent", 0, err, subject)
			lines := logs.unreadable(t)
			if last := lines[len(lines)-1]; last.Kind != "subject" || last.Role != "" || last.SessionID != "" {
				t.Errorf("the child context changed its parent's identity: %+v", last)
			}
		})
	}
}

func TestStoredHandoffOwnerRequiresAnExactSubjectAndNeverInfersWildcardIdentity(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stored, query, kind, session, writer string
	}{
		{"exact handoff", "notifications.legion.infra.agents.ses_exact", "notifications.legion.infra.agents.ses_exact", "legion handoff", "ses_exact", "listener_session"},
		{"extra project token", "notifications.legion.infra.more.agents.ses_exact", "notifications.legion.infra.more.agents.ses_exact", "subject", "", "listener_session"},
		{"extra session token", "notifications.legion.infra.agents.ses_exact.more", "notifications.legion.infra.agents.ses_exact.more", "subject", "", "listener_session"},
		{"wildcard project", "notifications.legion.infra.agents.ses_exact", "notifications.legion.*.agents.ses_exact", "subject", "", "listener_session"},
		{"wildcard session", "notifications.legion.infra.agents.ses_exact", "notifications.legion.infra.agents.*", "subject", "", "listener_session"},
		{"tail session", "notifications.legion.infra.agents.ses_exact", "notifications.legion.infra.agents.>", "subject", "", "listener_session"},
		{"shared wake", bus.LegionWakeTopic, bus.LegionWakeTopic, "subject", "", "listener_session"},
		{"wildcard agent", "notifications.agent.ses_exact", "notifications.agent.*", "subject", "", "listener_session"},
		{"unannotated project wildcard with literal session", "notifications.agent.PRIV.ses_exact", "notifications.agent.*.ses_exact", "subject", "", "listener_session"},
		{"exact Dispatch form", "notifications.dispatch.agent.PRIV.ses_exact", "notifications.dispatch.agent.PRIV.ses_exact", "agent", "ses_exact", "listener_session"},
		{"exact merge-state form", "notifications.github._._.merge_state.ses_exact.acme.widgets.7", "notifications.github._._.merge_state.ses_exact.acme.widgets.7", "agent", "ses_exact", "listener_session"},
		{"project wildcard over a Dispatch form", "notifications.dispatch.agent.PRIV.ses_exact", "notifications.dispatch.agent.*.ses_exact", "subject", "", "listener_session"},
		{"wildcard kept cursor", "notifications.envoy.kept.cursor.known-role", "notifications.envoy.kept.cursor.*", "subject", "", "listener_role"},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := &loggedLines{}
			s := newUnreadableStream(t,
				bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(metrics.New()), "listener"),
				bus.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
			seq := s.store(t, row.stored, 1)[0]
			s.reads.Fail(bustest.NextRead, row.query, -1)
			_, err := s.client.NextStoredMessage(testwait.Context(t), row.query, seq)
			requireUnreadable(t, row.name, 0, err, row.query)
			lines := logs.unreadable(t)
			if len(lines) != 1 || lines[0].Kind != row.kind || lines[0].SessionID != row.session ||
				lines[0].Role != "" || lines[0].Writer != row.writer {
				t.Errorf("%s logged %+v; want one %s ERROR, session %q, no role, writer %s",
					row.query, lines, row.kind, row.session, row.writer)
			}
		})
	}
}
