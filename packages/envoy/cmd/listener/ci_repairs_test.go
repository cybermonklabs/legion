package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	repairHeldCommit   = "c1a5e000000000000000000000000000000000c1"
	repairUnheldCommit = "c1a5e000000000000000000000000000000000c2"
	repairRepo         = "example-org/example-repo"
)

// The listener creates its repairs durable at its start and folds Dispatch's repair answers onto the
// records it holds alone: a suite's answer completes the suite a held record lacked, a listing's
// answer places its run in the attempt it names, a verdict run of another App is kept as a dropped
// run of its suite, and a status context's answer records its terminal status. An answer of a commit
// the store holds no record of makes none, and a replay or an answer with no body is acknowledged
// with nothing written. Every message is acknowledged, so the durable holds none.
func TestARepairAnswerFoldsOnlyOntoHeldRecords(t *testing.T) {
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
	head := contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: "7", SHA: repairHeldCommit}
	if _, err := store.Record(testwait.Context(t), contracts.CIObservation{
		Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA,
		AppID: contracts.GithubActionsAppID, CheckName: "build", CheckRunID: 11, SuiteID: "900",
		Status: "completed", Conclusion: "success", StartedAt: "2026-12-20T01:00:00Z",
		CompletedAt: "2026-12-20T01:04:00Z", ObservedAt: "2026-12-20T01:04:00Z",
	}); err != nil {
		t.Fatalf("record the held head's run: %v", err)
	}
	logs := &logtest.Buffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := startCIRepairs(ctx, client, store, "77", slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the repairs fold to stop", done)
	})
	testwait.Until(t, "the listener to create "+bus.ListenerCIRepairsDurable, func() (bus.CIConsumerState, bool) {
		state, err := client.CIConsumerInfo(testwait.Context(t), bus.ListenerCIRepairsDurable)
		return state, err == nil && state.Exists && state.Config.FilterSubject == contracts.GithubCIRepairFilter()
	})

	readAt := time.Date(2026, 12, 20, 1, 10, 0, 0, time.UTC)
	publish := func(in contracts.RepairInput) uint64 {
		t.Helper()
		in.Repo, in.Boundary, in.BoundaryEpoch = repairRepo, 1, 1
		in.ReadAt, readAt = readAt, readAt.Add(time.Second)
		envelope := contracts.GithubCIRepairEnvelope(in)
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := client.JS().Publish(envelope.Topic, data)
		if err != nil {
			t.Fatalf("publish the %s answer: %v", in.Reason, err)
		}
		return ack.Sequence
	}
	run := func(id int, name, sha string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"name":%q,"head_sha":%q,"status":"completed","conclusion":"success",`+
			`"started_at":"2026-12-20T01:00:00Z","completed_at":"2026-12-20T01:04:00Z","app":{"id":15368},"check_suite":{"id":900}}`, id, name, sha))
	}
	suite := func(id int, sha string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"head_sha":%q,"status":"completed","conclusion":"success",`+
			`"updated_at":"2026-12-20T01:06:00Z","latest_check_runs_count":2,"app":{"id":15368}}`, id, sha))
	}
	listing := contracts.RepairInput{Kind: contracts.GithubCheckRun, ObjectID: 11, Attempt: 1, HeadSHA: repairHeldCommit, Reason: contracts.RepairSuiteShort,
		Status: 200, Phase: contracts.RepairPhaseObject, ListingLast: true, ListingResult: contracts.ListingChanged, Body: run(11, "build", repairHeldCommit)}
	heldRecord := `"records":1`
	for attempt := 1; !strings.Contains(logs.String(), heldRecord); attempt++ {
		if attempt > 50 {
			t.Fatalf("50 folds of the listing's answer named no held record:\n%s", logs.String())
		}
		folded := strings.Count(logs.String(), "folded an answer")
		publish(listing)
		testwait.Until(t, "the fold of the listing's answer", func() (int, bool) {
			n := strings.Count(logs.String(), "folded an answer")
			return n, n > folded
		})
	}
	publish(contracts.RepairInput{Kind: contracts.GithubCheckRun, Reason: contracts.RepairReplay, Delivery: "d-replayed",
		ReplayOf: &contracts.ReplayOf{PublishedAt: readAt, StreamEpoch: 1, StreamSeq: 1},
		Body:     json.RawMessage(fmt.Sprintf(`{"action":"completed","check_run":%s,"repository":{"full_name":%q}}`, run(12, "lint", repairHeldCommit), repairRepo))})
	publish(contracts.RepairInput{Kind: contracts.GithubCheckRun, ObjectID: 13, HeadSHA: repairHeldCommit, Reason: contracts.RepairReadFailed,
		Status: 503, Phase: contracts.RepairPhaseObject})
	publish(contracts.RepairInput{Kind: contracts.GithubCheckSuite, ObjectID: 901, HeadSHA: repairUnheldCommit, Reason: contracts.RepairColdStart,
		Status: 200, Phase: contracts.RepairPhaseObject, BackfillStartedAt: readAt, Body: suite(901, repairUnheldCommit)})
	publish(contracts.RepairInput{Kind: contracts.GithubCheckRun, ObjectID: 14, Attempt: 2, HeadSHA: repairHeldCommit, Reason: contracts.RepairSuiteShort,
		Status: 200, Phase: contracts.RepairPhaseObject, ListingLast: true, ListingResult: contracts.ListingChanged, Body: run(14, "tester", repairHeldCommit)})
	status := func(id int, context, state, createdAt, login string) map[string]any {
		return map[string]any{"id": id, "context": context, "state": state, "description": state, "target_url": "https://example.invalid/" + context,
			"created_at": createdAt, "creator": map[string]any{"login": login, "id": id, "type": "Bot"}}
	}
	publish(contracts.RepairInput{Kind: contracts.GithubStatusKind, ObjectName: "deploy", HeadSHA: repairHeldCommit, Reason: contracts.RepairBodyOmitted,
		Status: 200, Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]map[string]any{
			status(3002, "deploy", "success", "2026-12-20T01:07:00Z", "deployer"),
			status(3001, "deploy", "failure", "2026-12-20T01:02:00Z", "checker"),
		})})
	publish(contracts.RepairInput{Kind: contracts.GithubStatusKind, ObjectName: "preview", HeadSHA: repairHeldCommit, Reason: contracts.RepairBodyOmitted,
		Status: 200, Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]map[string]any{
			status(3004, "preview", "pending", "2026-12-20T01:08:00Z", "previewer"),
			status(3003, "preview", "success", "2026-12-20T01:03:00Z", "previewer-2"),
		})})
	publish(contracts.RepairInput{Kind: contracts.GithubStatusKind, ObjectName: "deploy", HeadSHA: repairHeldCommit, Reason: contracts.RepairBodyOmitted,
		Status: 200, Phase: contracts.RepairPhaseObject})
	publish(contracts.RepairInput{Kind: contracts.GithubWorkflowRun, ObjectID: 777, Attempt: 2, HeadSHA: repairHeldCommit, Reason: contracts.RepairOverdue,
		Need: "10", Status: 200, Phase: contracts.RepairPhaseObject, Body: json.RawMessage(fmt.Sprintf(`{"id":777,"run_attempt":2,"check_suite_id":900,`+
			`"head_sha":%q,"event":"pull_request","path":".github/workflows/ci.yaml","run_started_at":"2026-12-20T01:20:00Z","status":"in_progress"}`, repairHeldCommit))})
	publish(contracts.RepairInput{Kind: contracts.GithubCheckSuite, ObjectID: 902, HeadSHA: repairHeldCommit, Reason: contracts.RepairOverdue,
		Status: 200, Phase: contracts.RepairPhaseObject, Body: json.RawMessage(fmt.Sprintf(`{"id":902,"head_sha":%q,"status":"in_progress",`+
			`"updated_at":"2026-12-20T01:06:00Z","app":{"id":15368}}`, repairHeldCommit))})
	publish(contracts.RepairInput{Kind: contracts.GithubCheckSuite, ObjectID: 903, HeadSHA: repairHeldCommit, Reason: contracts.RepairOverdue,
		Status: 200, Phase: contracts.RepairPhaseObject, Body: json.RawMessage(fmt.Sprintf(`{"id":903,"head_sha":%q,"status":"completed",`+
			`"conclusion":"success","updated_at":"2026-12-20T01:06:00Z","latest_check_runs_count":5,"app":{"id":57789}}`, repairHeldCommit))})
	last := publish(contracts.RepairInput{Kind: contracts.GithubCheckSuite, ObjectID: 900, HeadSHA: repairHeldCommit, Reason: contracts.RepairOverdue,
		Need: "2", Status: 200, Phase: contracts.RepairPhaseObject, Body: suite(900, repairHeldCommit)})

	testwait.Until(t, "the durable to have every answer acknowledged", func() (bus.CIConsumerState, bool) {
		state, err := client.CIConsumerInfo(testwait.Context(t), bus.ListenerCIRepairsDurable)
		return state, err == nil && state.NumPending == 0 && state.NumAckPending == 0 && state.AckFloorStreamSeq >= last
	})
	kv, err := client.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	keys, err := kv.Keys()
	if err != nil {
		t.Fatalf("list the CI bucket: %v", err)
	}
	if want := []string{cistore.Key(head.Owner, head.Repo, head.Number, head.SHA)}; !slices.Equal(keys, want) {
		t.Fatalf("the CI bucket holds %q, want only the held head's record %q: an answer of a commit with no record made one", keys, want)
	}
	entry, err := kv.Get(keys[0])
	if err != nil {
		t.Fatalf("read the held record: %v", err)
	}
	var st cistore.State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		t.Fatalf("decode the held record: %v", err)
	}
	if got := st.Suites["900"]; got.Status != "completed" || got.LatestRuns != 2 {
		t.Errorf("the held record's suite 900 = %+v, want it completed with 2 runs counted", got)
	}
	if got := st.Checks["build"]; got.RunAttempt != 1 {
		t.Errorf("the listing's answer left run 11 at attempt %d, want 1", got.RunAttempt)
	}
	if _, recorded := st.Checks["lint"]; recorded {
		t.Errorf("the replay wrote run 12 onto the record: %+v", st.Checks)
	}
	if _, recorded := st.Checks["tester"]; recorded || len(st.DroppedRuns["900"]) != 1 || st.DroppedRuns["900"][0] != 14 || st.JobAttempts[14] != 2 {
		t.Errorf("the tester run of another App: checks %+v, dropped runs %v, job attempts %v; want it unrecorded, dropped on suite 900 and placed in attempt 2",
			st.Checks, st.DroppedRuns, st.JobAttempts)
	}
	if got := st.Statuses["deploy"]; got.State != "success" || got.CreatedAt != "2026-12-20T01:07:00Z" {
		t.Errorf("the status answer recorded %+v, want deploy in success at 01:07, its newest status in a state the record keeps", got)
	}
	if got, recorded := st.Statuses["preview"]; recorded {
		t.Errorf("an answer whose newest status is pending recorded %+v, want nothing: an older status of the list is never folded", got)
	}
	if facts := st.SuiteFacts["900"]; !slices.ContainsFunc(facts.Attempts, func(a cistore.Attempt) bool { return a.Number == 2 }) {
		t.Errorf("the workflow run's answer left suite 900's facts %+v, want attempt 2 among them", facts)
	}
	if _, recorded := st.Suites["902"]; recorded {
		t.Errorf("an in-progress suite's answer was recorded: %+v", st.Suites)
	}
	if _, recorded := st.Suites["903"]; recorded {
		t.Errorf("another App's suite answer was recorded: %+v", st.Suites)
	}
	unread := logs.String()
	for why, times := range map[string]int{"a replay is no read": 1, "the answer carries no body": 2,
		"the answer's newest status is in no state the record keeps": 1, "the record takes no such suite": 2} {
		if got := strings.Count(unread, why); got != times {
			t.Errorf("%d lines acknowledged an answer unread because %q, want %d:\n%s", got, why, times, unread)
		}
	}
}

func TestAnAttemptOneSuiteRepairCannotSettleAttemptTwo(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"answer-before-attempt-two", "answer-after-attempt-two"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			client := connectWebhookBus(t, uri)
			ctx := testwait.Context(t)
			store, err := cistore.Open(ctx, client.Conn, logging.New("test"), cistore.WithReplicas(1))
			if err != nil {
				t.Fatal(err)
			}
			kv, err := client.JS().KeyValue(bus.CIStateBucket)
			if err != nil {
				t.Fatal(err)
			}
			head := contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: "7", SHA: repairHeldCommit}
			readState := func() cistore.State {
				t.Helper()
				entry, err := kv.Get(cistore.Key(head.Owner, head.Repo, head.Number, head.SHA))
				if err != nil {
					t.Fatal(err)
				}
				var state cistore.State
				if err := json.Unmarshal(entry.Value(), &state); err != nil {
					t.Fatal(err)
				}
				return state
			}
			run := contracts.CIObservation{
				Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA, SuiteID: "900",
				AppID: contracts.GithubActionsAppID, CheckName: "build", CheckRunID: 11, RunAttempt: 1,
				Status: "completed", Conclusion: "success", ObservedAt: "2026-12-20T01:04:00Z",
			}
			if _, err := store.Record(ctx, run); err != nil {
				t.Fatal(err)
			}
			workflow := contracts.SuiteEventObservation{
				Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA, SuiteID: "900",
				Event: "pull_request", RunID: "777", Attempt: 1, RunStartedAt: "2026-12-20T01:00:00Z",
			}
			testwait.Until(t, "the listener's commit index to include the head", func() (int, bool) {
				heads, err := store.RecordSuiteEventHeld(ctx, workflow)
				return len(heads), err == nil && len(heads) == 1
			})
			r := ciRepairs{store: store, logger: slog.Default()}
			fold := func(attempt int, updated string) {
				t.Helper()
				envelope := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
					Kind: contracts.GithubCheckSuite, Repo: repairRepo, ObjectID: 900, Attempt: attempt, Need: "2",
					HeadSHA: head.SHA, Reason: contracts.RepairOverdue, Status: 200, Phase: contracts.RepairPhaseObject,
					Boundary: 1, BoundaryEpoch: 1, ReadAt: time.Date(2026, 12, 20, 1, 10, attempt, 0, time.UTC),
					Body: json.RawMessage(fmt.Sprintf(`{"id":900,"head_sha":%q,"status":"completed","conclusion":"success",
						"updated_at":%q,"latest_check_runs_count":1,"app":{"id":15368}}`, head.SHA, updated)),
				})
				data, err := json.Marshal(envelope)
				if err != nil {
					t.Fatal(err)
				}
				if got := r.fold(ctx, envelope.Topic, data); got != eventline.AckAck {
					t.Fatalf("the listener ended the suite answer with %s, want %s", got, eventline.AckAck)
				}
			}
			if order == "answer-before-attempt-two" {
				fold(1, "2026-12-20T01:06:00Z")
				if state := readState(); !cistore.SettlementReady(state) {
					t.Fatalf("the suite answer did not complete attempt one: %+v", state.Suites)
				}
			}
			workflow.Attempt, workflow.RunStartedAt = 2, "2026-12-20T01:02:00Z"
			if _, err := store.RecordSuiteEvent(ctx, workflow); err != nil {
				t.Fatal(err)
			}
			run.CheckRunID, run.RunAttempt = 12, 2
			if _, err := store.Record(ctx, run); err != nil {
				t.Fatal(err)
			}
			if order == "answer-after-attempt-two" {
				fold(1, "2026-12-20T01:06:00Z")
			}
			if state := readState(); cistore.SettlementReady(state) {
				t.Errorf("the attempt-one answer made attempt two ready: %+v", state.Suites)
			}
			fold(2, "2026-12-20T01:07:00Z")
			if state := readState(); !cistore.SettlementReady(state) {
				t.Errorf("the attempt-two answer did not make attempt two ready: %+v", state.Suites)
			}
		})
	}
}
