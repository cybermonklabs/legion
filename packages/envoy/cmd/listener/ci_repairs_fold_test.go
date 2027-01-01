package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type failingStore struct {
	err    error
	writes int
}

func (s *failingStore) RecordHeld(context.Context, contracts.CIObservation) ([]cistore.HeldRecord, error) {
	s.writes++
	return nil, s.err
}

func (s *failingStore) RecordListedSuiteHeld(context.Context, contracts.CIObservation) ([]cistore.HeldRecord, error) {
	s.writes++
	return nil, s.err
}

func (s *failingStore) RecordStatusHeld(context.Context, contracts.StatusObservation) ([]cistore.HeldRecord, error) {
	s.writes++
	return nil, s.err
}

func (s *failingStore) RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]cistore.HeldRecord, error) {
	s.writes++
	return nil, s.err
}
func (s *failingStore) NoteDroppedRun(context.Context, contracts.CIObservation) (cistore.Decision, error) {
	s.writes++
	return "", s.err
}

func (s *failingStore) NoteJobAttempt(context.Context, contracts.JobAttempt) (cistore.Decision, error) {
	s.writes++
	return "", s.err
}

type settledMessage struct {
	acked, nacked int
	delay         time.Duration
}

func (m *settledMessage) Ack() error { m.acked++; return nil }

func (m *settledMessage) NakWithDelay(d time.Duration) error {
	m.nacked++
	m.delay = d
	return nil
}

func repairAnswer(t *testing.T, change func(*contracts.RepairInput)) []byte {
	t.Helper()
	in := contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: repairRepo, ObjectID: 11, Attempt: 1, HeadSHA: repairHeldCommit, Reason: contracts.RepairSuiteShort,
		Boundary: 1, BoundaryEpoch: 1, ReadAt: time.Date(2026, 12, 20, 1, 10, 0, 0, time.UTC), Status: 200, Phase: contracts.RepairPhaseObject,
		ListingLast: true, ListingResult: contracts.ListingChanged,
		Body: json.RawMessage(`{"id":11,"name":"build","head_sha":"c1a5e000000000000000000000000000000000c1","status":"completed",` +
			`"conclusion":"success","started_at":"2026-12-20T01:00:00Z","completed_at":"2026-12-20T01:04:00Z","app":{"id":15368},"check_suite":{"id":900}}`),
	}
	if change != nil {
		change(&in)
	}
	data, err := json.Marshal(contracts.GithubCIRepairEnvelope(in))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestEachRepairAnswerIsAcknowledgedGivenUpOrHandedBack(t *testing.T) {
	t.Parallel()
	body := func(raw string) func(*contracts.RepairInput) {
		return func(in *contracts.RepairInput) { in.Body = json.RawMessage(raw) }
	}
	marked := repairAnswer(t, func(in *contracts.RepairInput) {
		in.Body = append(bytes.TrimSuffix(in.Body, []byte("}")), `,"output":{"summary":"`+logTextWords+`"}}`...)
	})
	const (
		written, unwritten = 1, 0
		handedBack         = "listener ci repairs: the answer was not written; it is folded again later"
		unread             = "listener ci repairs: acknowledged an answer unread"
	)
	for _, tc := range []struct {
		name   string
		err    error
		data   []byte
		writes int
		want   eventline.AckOutcome
		line   string
	}{
		{name: "a write that succeeded", data: marked, writes: written, want: eventline.AckAck, line: "listener ci repairs: folded an answer"},
		{name: "a write a record's bounds refused", err: bus.ErrTooLarge, data: marked, writes: written, want: eventline.AckGiveUp, line: "listener ci repairs: a record's bounds refused the answer"},
		{name: "a held write that failed", err: kvwatch.ErrRefilling, data: marked, writes: written, want: eventline.AckNak, line: handedBack},
		{name: "any other failed write", err: errors.New("the CI bucket did not answer"), data: marked, writes: written, want: eventline.AckNak, line: handedBack},
		{name: "an answer with a second payload in another case", data: slices.Concat(bytes.TrimSuffix(marked, []byte("}")), []byte(`,"Payload":"{}"}`)), writes: written, want: eventline.AckAck, line: "listener ci repairs: folded an answer"},
		{name: "a message that is no envelope", data: []byte("{"), writes: unwritten, want: eventline.AckGiveUp, line: unread},
		{name: "an envelope with no repair message", data: []byte(`{"payload":"{}"}`), writes: unwritten, want: eventline.AckGiveUp, line: unread},
		{name: "a check run whose body does not decode", data: repairAnswer(t, body(`[]`)), writes: unwritten, want: eventline.AckGiveUp, line: unread},
		{name: "a status list whose body does not decode", data: repairAnswer(t, func(in *contracts.RepairInput) {
			in.Kind, in.ObjectID, in.ObjectName, in.Body = contracts.GithubStatusKind, 0, "deploy", json.RawMessage(`[]`)
		}), writes: unwritten, want: eventline.AckGiveUp, line: unread},
		{name: "a workflow run whose body does not decode", data: repairAnswer(t, func(in *contracts.RepairInput) {
			in.Kind, in.Body = contracts.GithubWorkflowRun, json.RawMessage(`[]`)
		}), writes: unwritten, want: eventline.AckGiveUp, line: unread},
		{name: "an answer with no body", data: repairAnswer(t, body("")), writes: unwritten, want: eventline.AckAck, line: unread},
		{name: "a body that names nothing the record keeps", data: repairAnswer(t, body(`{}`)), writes: unwritten, want: eventline.AckAck, line: unread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &failingStore{err: tc.err}
			var logs bytes.Buffer
			r := &ciRepairs{store: store, verdictAppID: "77", logger: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), retry: 7 * time.Second}
			msg := &settledMessage{}
			got := r.fold(t.Context(), contracts.GithubCIRepairSubject("example-org", "example-repo"), tc.data)
			if got != tc.want || store.writes != tc.writes {
				t.Fatalf("the fold answered %s after %d writes, want %s after %d", got, store.writes, tc.want, tc.writes)
			}
			if lines := linesIn(logs.String(), tc.line, nil); len(lines) != 1 {
				t.Errorf("the log holds %d lines %q, want 1: %s", len(lines), tc.line, logs.String())
			}
			requireNoLogText(t, map[string]string{"own logger": logs.String()})
			if !r.settle(msg, got) {
				t.Fatal("the answer was not sent")
			}
			want := settledMessage{acked: 1}
			if tc.want == eventline.AckNak {
				want = settledMessage{nacked: 1, delay: 7 * time.Second}
			}
			if *msg != want {
				t.Fatalf("the message was settled as %+v, want %+v", *msg, want)
			}
		})
	}
}

type firstWriteFails struct {
	ciRepairsStore
	failed bool
}

func (s *firstWriteFails) RecordHeld(ctx context.Context, observation contracts.CIObservation) ([]cistore.HeldRecord, error) {
	if !s.failed {
		s.failed = true
		return nil, errors.New("the CI bucket did not answer")
	}
	return s.ciRepairsStore.RecordHeld(ctx, observation)
}

type oneRunFails struct {
	ciRepairsStore
	run uint64
}

func (s oneRunFails) RecordHeld(ctx context.Context, observation contracts.CIObservation) ([]cistore.HeldRecord, error) {
	if observation.CheckRunID == s.run {
		return nil, errors.New("the CI bucket did not answer")
	}
	return s.ciRepairsStore.RecordHeld(ctx, observation)
}

type onePull struct {
	ciRepairsClient
	messages []bus.CIMessage
}

func (c onePull) FetchCI(context.Context, string, int, time.Duration) ([]bus.CIMessage, error) {
	return c.messages, errors.New("the connection closed")
}

type heldFolds struct {
	failingStore
	started, release chan string
}

func (s *heldFolds) RecordHeld(_ context.Context, observation contracts.CIObservation) ([]cistore.HeldRecord, error) {
	s.started <- fmt.Sprintf("run %d of %s: %s", observation.CheckRunID, observation.SHA[38:], observation.Conclusion)
	<-s.release
	return nil, nil
}

func TestAPullFoldsOneCommitAfterAnotherAndTheAnswersForOneObjectInOrder(t *testing.T) {
	t.Parallel()
	answer := func(id int64, name, sha, conclusion string) bus.CIMessage {
		return bus.CIMessage{Subject: contracts.GithubCIRepairSubject("example-org", "example-repo"), Data: repairAnswer(t, func(in *contracts.RepairInput) {
			in.ObjectID, in.ObjectName, in.HeadSHA = id, name, sha
			in.Body = json.RawMessage(fmt.Sprintf(`{"id":%d,"name":"build","head_sha":%q,"status":"completed","conclusion":%q,`+
				`"completed_at":"2026-12-20T01:04:00Z","app":{"id":15368},"check_suite":{"id":900}}`, id, sha, conclusion))
		})}
	}
	payloadInAnotherCase := func(msg bus.CIMessage) bus.CIMessage {
		msg.Data = append(bytes.TrimSuffix(msg.Data, []byte("}")), `,"Payload":"{}"}`...)
		return msg
	}
	pull := onePull{messages: []bus.CIMessage{
		answer(11, "build", repairHeldCommit, "failure"),
		answer(21, "build", repairUnheldCommit, "success"),
		payloadInAnotherCase(answer(12, "build", repairHeldCommit, "success")),
		answer(11, "", repairHeldCommit, "success"),
	}}
	store := &heldFolds{started: make(chan string, len(pull.messages)), release: make(chan string)}
	r := &ciRepairs{client: pull, store: store, verdictAppID: "77", logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.pull(testwait.Context(t))
	}()
	for i, want := range [][]string{
		{"run 11 of c1: failure", "run 12 of c1: success"},
		{"run 11 of c1: success"},
		{"run 21 of c2: success"},
	} {
		var got []string
		for range want {
			got = append(got, testwait.Receive(t, "a fold to start", store.started))
		}
		slices.Sort(got)
		if !slices.Equal(got, want) || len(store.started) > 0 {
			t.Fatalf("step %d folds %q and %d more side by side, want %q alone", i+1, got, len(store.started), want)
		}
		for range want {
			store.release <- ""
		}
	}
	testwait.Receive(t, "the pull to end", done)
}

type closingStore struct {
	ciRepairsStore
	client *bus.Client
	closed chan struct{}
}

func (s *closingStore) RecordHeld(context.Context, contracts.CIObservation) ([]cistore.HeldRecord, error) {
	s.client.Close()
	close(s.closed)
	return nil, nil
}

func TestAColdStartsListedRunCountNeverReplacesTheRecordedOneOfTheSameCompletion(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client := connectWebhookBus(t, uri)
	store := listenertest.OpenCIStore(t, client.Conn, cistore.WithReplicas(1), cistore.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the CI store's cache: %v", err)
	}
	kv, err := client.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	const completed, later = "2026-12-20T01:06:00Z", "2026-12-20T01:09:00Z"
	run := contracts.CIObservation{
		Owner: "example-org", Repo: "example-repo", Number: "7", SHA: repairHeldCommit,
		AppID: contracts.GithubActionsAppID, CheckName: "build", CheckRunID: 11, SuiteID: "900",
		Status: "completed", Conclusion: "success", StartedAt: "2026-12-20T01:00:00Z", CompletedAt: completed, ObservedAt: completed,
	}
	if _, err := store.Record(testwait.Context(t), run); err != nil {
		t.Fatalf("record the run of suite 900: %v", err)
	}
	for id, count := range map[string]int{"900": 1, "901": 2} {
		if _, err := store.RecordSuite(testwait.Context(t), contracts.CIObservation{
			Owner: run.Owner, Repo: run.Repo, Number: run.Number, SHA: run.SHA, AppID: run.AppID,
			SuiteID: id, SuiteLatestRuns: count, Status: "completed", Conclusion: "success", ObservedAt: completed,
		}); err != nil {
			t.Fatalf("record suite %s: %v", id, err)
		}
	}
	stored := func() (cistore.State, uint64) {
		t.Helper()
		entry, err := kv.Get(cistore.Key(run.Owner, run.Repo, run.Number, run.SHA))
		if err != nil {
			t.Fatalf("read the record: %v", err)
		}
		var st cistore.State
		if err := json.Unmarshal(entry.Value(), &st); err != nil {
			t.Fatalf("decode the record: %v", err)
		}
		return st, entry.Revision()
	}
	partial, revision := stored()
	partial.RunsWhole = false
	data, err := json.Marshal(partial)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Update(cistore.Key(run.Owner, run.Repo, run.Number, run.SHA), data, revision); err != nil {
		t.Fatalf("mark the record's run list incomplete: %v", err)
	}
	testwait.Until(t, "the store to find the record by its commit", func() ([]cistore.HeldRecord, bool) {
		records, err := store.RecordHeld(testwait.Context(t), run)
		return records, err == nil && len(records) == 1
	})
	r := &ciRepairs{store: store, verdictAppID: "77", logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for _, tc := range []struct {
		name, reason, at string
		count, want      int
		ready            bool
	}{
		{"a cold start's listing that counts none", contracts.RepairColdStart, completed, 0, 2, false},
		{"a cold start's listing that counts fewer", contracts.RepairColdStart, completed, 1, 2, false},
		{"a read of the suite itself that counts none", contracts.RepairOverdue, completed, 0, -1, true},
		{"a cold start's listing of a later completion", contracts.RepairColdStart, later, 3, 3, false},
	} {
		data := repairAnswer(t, func(in *contracts.RepairInput) {
			in.Kind, in.ObjectID, in.Attempt, in.Reason, in.BackfillStartedAt = contracts.GithubCheckSuite, 901, 0, tc.reason, in.ReadAt
			in.ListingLast, in.ListingResult = false, ""
			in.Body = json.RawMessage(fmt.Sprintf(`{"id":901,"head_sha":%q,"status":"completed","conclusion":"success",`+
				`"updated_at":%q,"latest_check_runs_count":%d,"app":{"id":15368}}`, repairHeldCommit, tc.at, tc.count))
		})
		if got := r.fold(testwait.Context(t), contracts.GithubCIRepairSubject(run.Owner, run.Repo), data); got != eventline.AckAck {
			t.Fatalf("%s: the fold answered %s, want %s", tc.name, got, eventline.AckAck)
		}
		st, _ := stored()
		if got := st.Suites["901"]; got.LatestRuns != tc.want || cistore.SettlementReady(st) != tc.ready {
			t.Fatalf("%s: suite 901 %+v, ready %v; want a count of %d, ready %v", tc.name, got, cistore.SettlementReady(st), tc.want, tc.ready)
		}
		if st.RunsWhole || len(st.Checks) != 1 || st.Checks["build"].CheckRunID != 11 || len(st.Runs) != 0 {
			t.Fatalf("%s: whole %v, checks %+v, runs %+v; want the incomplete run list as it was, with run 11 alone", tc.name, st.RunsWhole, st.Checks, st.Runs)
		}
	}
}

// A store waits after each won write of a commit's record, so answers folded one after the other take
// that wait each, and a pull of a commit with many runs outlasts its acknowledgement wait.
func TestTheAnswersOfOnePullForOneCommitShareItsWrites(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client := connectWebhookBus(t, uri)
	store, err := cistore.Open(testwait.Context(t), client.Conn, logging.New("test"), cistore.WithReplicas(1), cistore.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the CI store's cache: %v", err)
	}
	held := contracts.CIObservation{
		Owner: "example-org", Repo: "example-repo", Number: "7", SHA: repairHeldCommit,
		AppID: contracts.GithubActionsAppID, CheckName: "build", CheckRunID: 11, SuiteID: "900",
		Status: "completed", Conclusion: "success", StartedAt: "2026-12-20T01:00:00Z", CompletedAt: "2026-12-20T01:04:00Z", ObservedAt: "2026-12-20T01:04:00Z",
	}
	if _, err := store.Record(testwait.Context(t), held); err != nil {
		t.Fatalf("record the held commit's run: %v", err)
	}
	testwait.Until(t, "the store to find the record by its commit", func() ([]cistore.HeldRecord, bool) {
		records, err := store.RecordHeld(testwait.Context(t), held)
		return records, err == nil && len(records) == 1
	})
	kv, err := client.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	stored := func() natsgo.KeyValueEntry {
		t.Helper()
		entry, err := kv.Get(cistore.Key(held.Owner, held.Repo, held.Number, held.SHA))
		if err != nil {
			t.Fatalf("read the record: %v", err)
		}
		return entry
	}
	const runs, failing, unread = 80, 40, 60
	const suites = (ciRepairsPull - runs) / 2
	suiteOf := func(i int) int { return 2000 + (i-runs)%suites }
	r := &ciRepairs{client: client, store: oneRunFails{store, 1000 + failing}, verdictAppID: "77", logger: slog.New(slog.NewTextHandler(io.Discard, nil)), retry: time.Hour}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	if err := r.bind(ctx); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	for i := range ciRepairsPull {
		data := repairAnswer(t, func(in *contracts.RepairInput) {
			in.ObjectID = int64(1000 + i)
			in.Body = json.RawMessage(fmt.Sprintf(`{"id":%d,"name":"job %d","head_sha":%q,"status":"completed","conclusion":"success",`+
				`"started_at":"2026-12-20T01:00:00Z","completed_at":"2026-12-20T01:04:00Z","app":{"id":15368},"check_suite":{"id":900}}`, 1000+i, i, repairHeldCommit))
			if i >= runs {
				in.Kind, in.ObjectID, in.Attempt, in.Reason = contracts.GithubCheckSuite, int64(suiteOf(i)), 0, contracts.RepairOverdue
				in.Body = json.RawMessage(fmt.Sprintf(`{"id":%d,"head_sha":%q,"status":"completed","conclusion":"success","updated_at":"2026-12-20T01:06:00Z",`+
					`"latest_check_runs_count":%d,"app":{"id":15368}}`, suiteOf(i), repairHeldCommit, 5-(i-runs)/suites))
			}
		})
		if i == unread {
			data = []byte("{")
		}
		if _, err := client.JS().Publish(contracts.GithubCIRepairSubject(held.Owner, held.Repo), data); err != nil {
			t.Fatalf("publish answer %d: %v", i, err)
		}
	}
	before := stored().Revision()
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.pull(ctx)
	}()
	testwait.Until(t, "every answer but the failed one to be acknowledged", func() (bus.CIConsumerState, bool) {
		state, err := client.CIConsumerInfo(testwait.Context(t), bus.ListenerCIRepairsDurable)
		return state, err == nil && state.NumPending == 0 && state.NumAckPending == 1
	})
	cancel()
	testwait.Receive(t, "the pull to end", done)

	entry := stored()
	var st cistore.State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	for i := range runs {
		if _, kept := st.Checks[fmt.Sprintf("job %d", i)]; kept != (i != failing && i != unread) {
			t.Errorf("the record holds the run of answer %d: %t; want each run but the ones of the failed answer %d and the unread answer %d", i, kept, failing, unread)
		}
	}
	for i := range suites {
		if id := fmt.Sprint(suiteOf(runs + i)); st.Suites[id].LatestRuns != 4 {
			t.Errorf("suite %s counts %d runs, want the 4 of its later answer, not the 5 of its earlier one", id, st.Suites[id].LatestRuns)
		}
	}
	if writes := entry.Revision() - before; writes > ciRepairsPull/10 {
		t.Errorf("the %d answers of one pull took %d writes of their commit's record, want a few", ciRepairsPull, writes)
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAnAnswerThatWasNotSentWritesNoLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "repairs-unsent-lines", time.Hour)
	_, uri := testnats.Start(t)
	client := connectWebhookBus(t, uri)
	store := &closingStore{ciRepairsStore: &failingStore{}, client: client, closed: make(chan struct{})}
	var logs bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := startCIRepairs(ctx, client, store, "77", slog.New(slog.NewTextHandler(&logs, nil)))
	testwait.Until(t, "the listener to create "+bus.ListenerCIRepairsDurable, func() (bus.CIConsumerState, bool) {
		state, err := client.CIConsumerInfo(testwait.Context(t), bus.ListenerCIRepairsDurable)
		return state, err == nil && state.Exists
	})
	if err := testnats.Connect(t, uri).Publish(contracts.GithubCIRepairSubject("example-org", "example-repo"), repairAnswer(t, nil)); err != nil {
		t.Fatalf("publish a repair answer: %v", err)
	}
	testwait.Receive(t, "the fold to close its connection", store.closed)
	cancel()
	testwait.Receive(t, "the repairs fold to stop", done)
	if want := "an answer was not settled"; !strings.Contains(logs.String(), want) {
		t.Fatalf("the reader's log has no %q:\n%s", want, logs.String())
	}
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.durable_ack" {
			t.Errorf("an acknowledgement that was not sent wrote the line %v", entry)
		}
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestEachAnswerOnTheRepairsDurableWritesItsLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "repairs-durable-lines", time.Hour)
	_, uri := testnats.Start(t)
	client := connectWebhookBus(t, uri)
	r := &ciRepairs{client: client, store: &firstWriteFails{ciRepairsStore: &failingStore{}}, verdictAppID: "77",
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)), retry: 10 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.run(ctx)
	}()
	stop := func() {
		cancel()
		testwait.Receive(t, "the repairs fold to stop", done)
	}
	t.Cleanup(cancel)
	publish := func(data []byte) uint64 {
		t.Helper()
		ack, err := client.JS().Publish(contracts.GithubCIRepairSubject("example-org", "example-repo"), data)
		if err != nil {
			t.Fatalf("publish a repair answer: %v", err)
		}
		return ack.Sequence
	}
	testwait.Until(t, "the listener to create "+bus.ListenerCIRepairsDurable, func() (bus.CIConsumerState, bool) {
		state, err := client.CIConsumerInfo(testwait.Context(t), bus.ListenerCIRepairsDurable)
		return state, err == nil && state.Exists
	})
	handedBack, givenUp := publish(repairAnswer(t, nil)), publish([]byte("{"))
	testwait.Until(t, "the durable to have both messages acknowledged", func() (bus.CIConsumerState, bool) {
		state, err := client.CIConsumerInfo(testwait.Context(t), bus.ListenerCIRepairsDurable)
		return state, err == nil && state.Exists && state.NumPending == 0 && state.NumAckPending == 0 && state.AckFloorStreamSeq >= givenUp
	})
	stop()

	var got []string
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.durable_ack" {
			got = append(got, fmt.Sprintf("%v %v of %v %v at delivery %v", entry["durable"], entry["outcome"], entry["subject_family"], entry["stream_seq"], entry["delivery_count"]))
		}
	}
	slices.Sort(got)
	family := eventline.SubjectFamily(contracts.GithubCIRepairSubject("example-org", "example-repo"))
	want := []string{
		fmt.Sprintf("listener-ci-repairs ack of %s %d at delivery 2", family, handedBack),
		fmt.Sprintf("listener-ci-repairs give_up of %s %d at delivery 1", family, givenUp),
		fmt.Sprintf("listener-ci-repairs nak of %s %d at delivery 1", family, handedBack),
	}
	if !slices.Equal(got, want) {
		t.Errorf("the repairs durable's answers wrote %q, want %q", got, want)
	}
}

type notingStore struct {
	failingStore
	droppedErr, attemptErr error
	attempts               []contracts.JobAttempt
}

func (s *notingStore) NoteDroppedRun(context.Context, contracts.CIObservation) (cistore.Decision, error) {
	return "", s.droppedErr
}

func (s *notingStore) NoteJobAttempt(_ context.Context, job contracts.JobAttempt) (cistore.Decision, error) {
	s.attempts = append(s.attempts, job)
	return "", s.attemptErr
}

func repairedDroppedRun(t *testing.T) []byte {
	t.Helper()
	body := json.RawMessage(`{"id":11,"name":"tester","head_sha":"c1a5e000000000000000000000000000000000c1","status":"completed",` +
		`"conclusion":"success","started_at":"2026-12-20T01:00:00Z","completed_at":"2026-12-20T01:04:00Z","app":{"id":15368},"check_suite":{"id":900}}`)
	data, err := json.Marshal(contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: repairRepo, ObjectID: 11, Attempt: 2, HeadSHA: repairHeldCommit, Reason: contracts.RepairSuiteShort,
		Boundary: 1, BoundaryEpoch: 1, ReadAt: time.Date(2026, 12, 20, 1, 10, 0, 0, time.UTC), Status: 200, Phase: contracts.RepairPhaseObject,
		ListingLast: true, ListingResult: contracts.ListingChanged, Body: body,
	}))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A repaired run the verdict rule drops still writes its job's attempt when an overflowed record of
// the commit refused the dropped-run note, since the note went onto the commit's other records; a
// job attempt that failed for another reason hands the answer back.
func TestARepairedDroppedRunPlacesItsJobPastAnOverflowedRecord(t *testing.T) {
	t.Parallel()
	data := repairedDroppedRun(t)
	bound := fmt.Errorf("%w: %w: head example-org.example-repo.pr7.%s's record already overflowed", contracts.ErrCIRecordBound, bus.ErrTooLarge, repairHeldCommit)
	unavailable := errors.New("the CI bucket did not answer")
	unread := &bus.UnreadableSubjectError{Stream: "KV_" + bus.CIStateBucket, Subject: "unread-record"}
	for _, tc := range []struct {
		name                   string
		droppedErr, attemptErr error
		attempts               int
		acked                  bool
	}{
		{name: "both written", attempts: 1, acked: true},
		{name: "the dropped-run note refused by an overflowed record", droppedErr: bound, attempts: 1, acked: true},
		{name: "both refused by an overflowed record", droppedErr: bound, attemptErr: bound, attempts: 1, acked: true},
		{name: "the job attempt failed after a refused note", droppedErr: bound, attemptErr: unavailable, attempts: 1, acked: false},
		{name: "the dropped-run note failed", droppedErr: unavailable, attempts: 0, acked: false},
		{name: "the dropped-run note past an unread record", droppedErr: unread, attempts: 1, acked: false},
		{name: "the dropped-run note past an unread record, and the job attempt refused by an overflowed one", droppedErr: unread, attemptErr: bound, attempts: 1, acked: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &notingStore{droppedErr: tc.droppedErr, attemptErr: tc.attemptErr}
			r := &ciRepairs{store: store, verdictAppID: "77", logger: slog.New(slog.NewTextHandler(io.Discard, nil)), retry: 7 * time.Second}
			msg := &settledMessage{}
			r.settle(msg, r.fold(t.Context(), contracts.GithubCIRepairSubject("example-org", "example-repo"), data))
			if len(store.attempts) != tc.attempts {
				t.Fatalf("the fold wrote %d job attempts (%+v), want %d", len(store.attempts), store.attempts, tc.attempts)
			}
			if tc.attempts == 1 && (store.attempts[0].JobID != 11 || store.attempts[0].Attempt != 2) {
				t.Fatalf("the fold wrote job attempt %+v, want job 11 in attempt 2", store.attempts[0])
			}
			if tc.acked && (msg.acked != 1 || msg.nacked != 0) {
				t.Fatalf("acked %d and handed back %d times, want acknowledged once", msg.acked, msg.nacked)
			}
			if !tc.acked && (msg.nacked != 1 || msg.acked != 0) {
				t.Fatalf("acked %d and handed back %d times, want handed back once", msg.acked, msg.nacked)
			}
		})
	}
}

func TestARepairedDroppedRunPlacesItsJobPastAnUnreadRecord(t *testing.T) {
	t.Parallel()
	ctx, url := testwait.Context(t), testnats.URL(t)
	open := func(conn *natsgo.Conn) *cistore.Store {
		t.Helper()
		store, err := cistore.Open(ctx, conn, logging.New("test"), cistore.WithReplicas(1), cistore.WithTTL(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(store.StopWatch)
		if err := store.WaitForCacheReady(ctx); err != nil {
			t.Fatal(err)
		}
		return store
	}
	conn := bustest.Connect(t, url)
	seed := open(conn)
	const unreadNumber, healthyNumber = "7", "8"
	for _, number := range []string{unreadNumber, healthyNumber} {
		if _, err := seed.Record(ctx, contracts.CIObservation{
			Owner: "example-org", Repo: "example-repo", Number: number, SHA: repairHeldCommit,
			CheckName: "original", CheckRunID: 5, Status: "completed", Conclusion: "success", ObservedAt: "2026-12-20T00:50:00Z",
		}); err != nil {
			t.Fatal(err)
		}
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	info.Config.AllowDirect = false
	testnats.UpdateStream(t, js, info.Config)
	relay := bustest.StartUnreadableKeys(t, url, bus.CIStateBucket)
	repairs := &ciRepairs{store: open(testnats.Connect(t, relay.URL())), verdictAppID: "77", logger: slog.New(slog.NewTextHandler(io.Discard, nil)), retry: 7 * time.Second}
	subject := func(number string) string {
		return testnats.KVSubject(bus.CIStateBucket, cistore.Key("example-org", "example-repo", number, repairHeldCommit))
	}
	placed := func(number string) bool {
		t.Helper()
		message, err := js.GetLastMsg("KV_"+bus.CIStateBucket, subject(number))
		if err != nil {
			t.Fatal(err)
		}
		var state cistore.State
		if err := json.Unmarshal(message.Data, &state); err != nil {
			t.Fatal(err)
		}
		return slices.Contains(state.DroppedRuns["900"], 11) && state.JobAttempts[11] == 2
	}
	fold := func() settledMessage {
		msg := &settledMessage{}
		repairs.settle(msg, repairs.fold(ctx, contracts.GithubCIRepairSubject("example-org", "example-repo"), repairedDroppedRun(t)))
		return *msg
	}
	relay.Fail(bustest.LastRead, subject(unreadNumber), -1)
	if got := fold(); got.nacked != 1 || got.acked != 0 || !placed(healthyNumber) || placed(unreadNumber) {
		t.Errorf("beside an unread record the answer was settled as %+v, with the run and its attempt in the healthy record %t and in the unread one %t; want it handed back, and in the healthy one alone",
			got, placed(healthyNumber), placed(unreadNumber))
	}
	relay.Heal()
	if got := fold(); got.acked != 1 || got.nacked != 0 || !placed(unreadNumber) {
		t.Errorf("once the record is readable the answer was settled as %+v, with the run and its attempt in that record %t; want it acknowledged, and there", got, placed(unreadNumber))
	}
}

type refusedCIBind struct {
	ciRepairsClient
	err   error
	binds chan struct{}
}

func (c refusedCIBind) CIConsumerInfo(context.Context, string) (bus.CIConsumerState, error) {
	select {
	case c.binds <- struct{}{}:
	default:
	}
	return bus.CIConsumerState{}, c.err
}

func TestARepairsBindRefusedWhereAnotherSendCouldHaveDrawnTheRefusalIsTriedAgainAndNotLoggedAsDenied(t *testing.T) {
	t.Parallel()
	const (
		deniedLine  = "listener ci repairs: NATS denies the durable's calls to the listener's user; Dispatch's repair answers are not folded"
		unboundLine = "listener ci repairs: the durable was not bound; it is tried again"
	)
	subject := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + bus.ListenerCIRepairsDurable
	for _, row := range []struct {
		name  string
		err   error
		line  string
		level string
		other string
		binds int
	}{
		{"a bind refused where another send could have drawn the refusal", fmt.Errorf("%w: %w", fmt.Errorf("bus: %w to %q: %w: nats: permissions violation: Permissions Violation for Publish to %q",
			bus.ErrPublishUncertain, subject, bus.ErrPublishUnconfirmed, subject), natsgo.ErrTimeout), unboundLine, "WARN", deniedLine, 2},
		{"control: a bind the grant denies", fmt.Errorf("bus: %w to %q: %w", bus.ErrPublishDenied, subject, natsgo.ErrPermissionViolation), deniedLine, "ERROR", unboundLine, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := &lockedBuffer{}
			client := refusedCIBind{err: row.err, binds: make(chan struct{}, 2)}
			r := &ciRepairs{client: client, logger: slog.New(slog.NewJSONHandler(logs, nil)), retry: time.Millisecond}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				r.run(ctx)
			}()
			t.Cleanup(func() {
				cancel()
				testwait.Receive(t, "the repairs loop to stop", done)
			})
			for range row.binds {
				testwait.Receive(t, "the repairs loop to bind its durable", client.binds)
			}
			lines := testwait.Until(t, "the repairs loop to log "+row.line, func() ([]map[string]any, bool) {
				lines := linesIn(logs.String(), row.line, map[string]any{"level": row.level})
				return lines, len(lines) > 0
			})
			assertRecordErrorCarries(t, lines[0], row.err.Error())
			if other := linesIn(logs.String(), row.other, nil); len(other) != 0 {
				t.Fatalf("the bind that failed with %v logged %q too:\n%s", row.err, row.other, logs.String())
			}
		})
	}
}
