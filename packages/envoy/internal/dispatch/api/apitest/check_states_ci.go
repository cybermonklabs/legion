//go:build testhooks

package apitest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/cirecord/cirecordtest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func StateCheckBlock(id, ciCheck string, results ...displaymodel.CheckResult) displaymodel.CheckBlock {
	return displaymodel.CheckBlock{BlockID: id, IssueKey: "ACME-1", ArtifactID: "verification", Text: "The unit tests pass.",
		When: docs.CheckWhenBeforeMerge, NegativeControl: "Break a unit test.", CICheck: ciCheck, Version: 1, Results: results}
}

func PlacedResult(id, role, verdict, sha string) displaymodel.CheckResult {
	moved := false
	return displaymodel.CheckResult{ID: "result-" + id + "-" + role, IssueKey: "ACME-1", CheckIssueKey: "ACME-1", CheckArtifactID: "verification",
		CheckBlockID: id, CheckVersion: 1, Role: role, CommitSHA: sha, Verdict: verdict, CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		CommitStands: &model.ResultCommitStands{Answer: model.CommitAtBasis}, CheckWordsMoved: &moved}
}

type ListenerCIRig struct {
	T      *testing.T
	Uri    string
	Conn   *natsgo.Conn
	Store  *cirecordtest.Store
	Reader *cirecord.Reader
	Ttl    time.Duration
}

func NewListenerCIRig(t *testing.T, opts ...cirecordtest.Option) *ListenerCIRig {
	t.Helper()
	const ttl = time.Hour
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	testcleanup.Add(t, conn.Close)
	store, err := cirecordtest.Open(t.Context(), envoybustest.Fixture(conn), logging.New("listener"), append([]cirecordtest.Option{cirecordtest.WithReplicas(1), cirecordtest.WithTTL(ttl), cirecordtest.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))}, opts...)...)
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	testcleanup.Add(t, store.StopWatch)
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the listener's CI cache is not ready: %v", err)
	}
	rig := &ListenerCIRig{T: t, Uri: uri, Conn: conn, Store: store, Ttl: ttl}
	rig.Reader = rig.Open(conn)
	return rig
}

func (r *ListenerCIRig) Open(conn *natsgo.Conn) *cirecord.Reader {
	r.T.Helper()
	js, err := conn.JetStream(testnats.MaxWait(r.T))
	if err != nil {
		r.T.Fatalf("jetstream: %v", err)
	}
	reader, err := cirecord.OpenReader(r.T.Context(), conn, js, cirecord.WithSettlerLookup(), cirecord.WithReaderClock(clocktest.TimeoutsAtGiveUp(r.T, clock.Real())))
	if err != nil {
		r.T.Fatalf("open the settler's CI reader: %v", err)
	}
	return reader
}

func (r *ListenerCIRig) Webhook(owner, repo string, number int, sha, name string, id uint64, status, conclusion, observedAt string) {
	r.T.Helper()
	r.RunWebhook(owner, repo, number, sha, name, id, status, conclusion, observedAt)
	if status == "completed" {
		r.SuiteEnds(owner, repo, number, sha, id, conclusion, observedAt)
	}
}

func (r *ListenerCIRig) RunWebhook(owner, repo string, number int, sha, name string, id uint64, status, conclusion, observedAt string) {
	r.T.Helper()
	r.RecordRun(webhookRun(owner, repo, number, sha, name, id, status, conclusion, observedAt))
	r.WorkflowRun(owner, repo, number, sha, id, CiWorkflowPath, "pull_request", id, 1, CiAttemptStartedAt)
}

// TryWebhook writes what Webhook writes, and can run on a goroutine that is not the test's: it
// returns the first error, in the words that Webhook fails the test with, and fails no test.
func (r *ListenerCIRig) TryWebhook(ctx context.Context, owner, repo string, number int, sha, name string, id uint64, status, conclusion, observedAt string) error {
	run := webhookRun(owner, repo, number, sha, name, id, status, conclusion, observedAt)
	if _, err := r.Store.Record(ctx, run); err != nil {
		return fmt.Errorf("record %s/%s#%s's run %d: %w", run.Owner, run.Repo, run.Number, run.CheckRunID, err)
	}
	if _, err := r.Store.RecordSuiteEvent(ctx, workflowRunEvent(owner, repo, number, sha, id, CiWorkflowPath, "pull_request", id, 1, CiAttemptStartedAt)); err != nil {
		return fmt.Errorf("fold %s/%s#%d's workflow run %d: %w", owner, repo, number, id, err)
	}
	if status == "completed" {
		if _, err := r.Store.RecordSuite(ctx, CiSuiteCompleted(owner, repo, number, sha, id, conclusion, observedAt)); err != nil {
			return fmt.Errorf("fold %s/%s#%d's check suite %d: %w", owner, repo, number, id, err)
		}
	}
	return nil
}

func webhookRun(owner, repo string, number int, sha, name string, id uint64, status, conclusion, observedAt string) contracts.CIObservation {
	completedAt := ""
	if status == "completed" {
		completedAt = observedAt
	}
	return contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha,
		CheckName: contracts.CheckNameKey(name), CheckRunID: id, URL: fmt.Sprintf("https://github.com/%s/%s/runs/%d", owner, repo, id),
		Status: status, Conclusion: conclusion, ObservedAt: observedAt, CompletedAt: completedAt,
		AppID: contracts.GithubActionsAppID, SuiteID: strconv.FormatUint(id, 10)}
}

func (r *ListenerCIRig) SuiteEnds(owner, repo string, number int, sha string, suite uint64, conclusion, observedAt string) {
	r.T.Helper()
	if _, err := r.Store.RecordSuite(testnats.Context(r.T), CiSuiteCompleted(owner, repo, number, sha, suite, conclusion, observedAt)); err != nil {
		r.T.Fatalf("fold %s/%s#%d's check suite %d: %v", owner, repo, number, suite, err)
	}
}

func CiSuiteCompleted(owner, repo string, number int, sha string, suite uint64, conclusion, observedAt string) contracts.CIObservation {
	return contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha,
		AppID: contracts.GithubActionsAppID, SuiteID: strconv.FormatUint(suite, 10), Status: "completed", Conclusion: conclusion,
		ObservedAt: observedAt, SuiteLatestRuns: 1}
}

func (r *ListenerCIRig) ActionsRun(owner, repo string, number int, sha, name string, id, suite uint64, status, conclusion, startedAt, completedAt string) {
	r.T.Helper()
	r.RecordRun(contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha,
		CheckName: contracts.CheckNameKey(name), CheckRunID: id, URL: fmt.Sprintf("https://github.com/%s/%s/runs/%d", owner, repo, id),
		Status: status, Conclusion: conclusion, ObservedAt: cmp.Or(completedAt, startedAt), StartedAt: startedAt, CompletedAt: completedAt,
		AppID: contracts.GithubActionsAppID, SuiteID: strconv.FormatUint(suite, 10)})
}

func (r *ListenerCIRig) RecordRun(observation contracts.CIObservation) {
	r.T.Helper()
	if _, err := r.Store.Record(testnats.Context(r.T), observation); err != nil {
		r.T.Fatalf("record %s/%s#%s's run %d: %v", observation.Owner, observation.Repo, observation.Number, observation.CheckRunID, err)
	}
}

func (r *ListenerCIRig) WorkflowRun(owner, repo string, number int, sha string, suite uint64, path, event string, runID uint64, attempt int, runStartedAt string) {
	r.T.Helper()
	if _, err := r.Store.RecordSuiteEvent(testnats.Context(r.T), workflowRunEvent(owner, repo, number, sha, suite, path, event, runID, attempt, runStartedAt)); err != nil {
		r.T.Fatalf("fold %s/%s#%d's workflow run %d: %v", owner, repo, number, runID, err)
	}
}

func workflowRunEvent(owner, repo string, number int, sha string, suite uint64, path, event string, runID uint64, attempt int, runStartedAt string) contracts.SuiteEventObservation {
	return contracts.SuiteEventObservation{Owner: owner, Repo: repo,
		Number: strconv.Itoa(number), SHA: sha, SuiteID: strconv.FormatUint(suite, 10), Event: event, Path: path,
		RunID: strconv.FormatUint(runID, 10), Attempt: attempt, RunStartedAt: runStartedAt}
}

func (r *ListenerCIRig) Overflow(owner, repo string, number int, sha string) {
	r.T.Helper()
	for i := range 200 {
		_, err := r.Store.Record(testnats.Context(r.T), contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha,
			CheckName: fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i), CheckRunID: uint64(1000 + i),
			Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z"})
		if errors.Is(err, envoybustest.ErrTooLarge) {
			return
		}
		if err != nil {
			r.T.Fatalf("record a run of %s/%s#%d: %v", owner, repo, number, err)
		}
	}
	r.T.Fatalf("200 runs of %s/%s#%d fit the record, want one refused past its bound", owner, repo, number)
}

func (r *ListenerCIRig) Bucket() jetstream.KeyValue {
	r.T.Helper()
	js, err := jetstream.New(r.Conn)
	if err != nil {
		r.T.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(testnats.Context(r.T), cievidence.BucketName)
	if err != nil {
		r.T.Fatalf("bind the CI bucket: %v", err)
	}
	return kv
}

func (r *ListenerCIRig) Put(owner, repo string, number int, sha, value string) {
	r.T.Helper()
	if _, err := r.Bucket().Put(testnats.Context(r.T), cirecord.Key(owner, repo, strconv.Itoa(number), sha), []byte(value)); err != nil {
		r.T.Fatalf("put a record of %s/%s#%d: %v", owner, repo, number, err)
	}
}

func (r *ListenerCIRig) ExpiresAt(owner, repo string, number int, sha string) time.Time {
	r.T.Helper()
	entry, err := r.Bucket().Get(testnats.Context(r.T), cirecord.Key(owner, repo, strconv.Itoa(number), sha))
	if err != nil {
		r.T.Fatalf("read the record of %s/%s#%d: %v", owner, repo, number, err)
	}
	return entry.Created().Add(r.Ttl)
}

func (r *ListenerCIRig) Expire(owner, repo string, number int, sha string) {
	r.T.Helper()
	js, err := jetstream.New(r.Conn)
	if err != nil {
		r.T.Fatalf("jetstream: %v", err)
	}
	stream, err := js.Stream(testnats.Context(r.T), "KV_"+cievidence.BucketName)
	if err != nil {
		r.T.Fatalf("bind the CI bucket's stream: %v", err)
	}
	subject := "$KV." + cievidence.BucketName + "." + cirecord.Key(owner, repo, strconv.Itoa(number), sha)
	if err := stream.Purge(testnats.Context(r.T), jetstream.WithPurgeSubject(subject)); err != nil {
		r.T.Fatalf("expire the record of %s/%s#%d: %v", owner, repo, number, err)
	}
}

var CiSettlementOwner, CiSettlementName, _ = strings.Cut(CiJobRepository, "/")

func (r *ListenerCIRig) Writer() *cirecord.Writer {
	r.T.Helper()
	js, err := r.Conn.JetStream(testnats.MaxWait(r.T))
	if err != nil {
		r.T.Fatalf("jetstream: %v", err)
	}
	logger := logging.New("reconcile")
	requests := cirecord.NewVerifyWatch(logger)
	testcleanup.Add(r.T, func() { requests.End(testwait.Context(r.T)) })
	writer, err := cirecord.OpenWriter(r.Conn, js, logger, requests, cirecord.WithWriterClock(clocktest.TimeoutsAtGiveUp(r.T, clock.Real())))
	if err != nil {
		r.T.Fatalf("open the reconcile's writer: %v", err)
	}
	return writer
}

func (r *ListenerCIRig) Unmarked(owner, repo string, number int, sha, name string, id uint64, status, conclusion string) {
	r.T.Helper()
	observed := ""
	if status == "completed" {
		observed = CiRunCompletedAt
	}
	head := contracts.CIHead{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha}
	suite := strconv.FormatUint(id, 10)
	writer := r.Writer()
	if _, err := writer.RecordHeadRuns(testnats.Context(r.T), head, cirecord.HeadListing{Runs: []contracts.CIObservation{{Owner: owner, Repo: repo,
		Number: head.Number, SHA: sha, CheckName: contracts.CheckNameKey(name), CheckRunID: id,
		Status: status, Conclusion: conclusion, ObservedAt: observed, CompletedAt: observed,
		AppID: contracts.GithubActionsAppID, SuiteID: suite}}}); err != nil {
		r.T.Fatalf("write the unmarked record of %s/%s#%d: %v", owner, repo, number, err)
	}
	if _, err := writer.RecordWorkflowRuns(testnats.Context(r.T), head, []contracts.SuiteEventObservation{{Owner: owner, Repo: repo,
		Number: head.Number, SHA: sha, SuiteID: suite, Event: "pull_request", Path: CiWorkflowPath, RunID: suite, Attempt: 1,
		RunStartedAt: CiAttemptStartedAt}}, []string{suite}); err != nil {
		r.T.Fatalf("write the unmarked record's suite of %s/%s#%d: %v", owner, repo, number, err)
	}
	if status == "completed" {
		observation := CiSuiteCompleted(owner, repo, number, sha, id, conclusion, observed)
		if _, err := writer.RecordHeadEvidence(testnats.Context(r.T), head, []contracts.CIObservation{observation}, nil); err != nil {
			r.T.Fatalf("write the unmarked record's check suite of %s/%s#%d: %v", owner, repo, number, err)
		}
	}
}

func (r *ListenerCIRig) Status(owner, repo string, number int, sha, context, state string) {
	r.T.Helper()
	head := contracts.CIHead{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha}
	if _, err := r.Writer().RecordHeadEvidence(testnats.Context(r.T), head, nil, []contracts.StatusObservation{{
		Owner: owner, Repo: repo, Number: head.Number, SHA: sha,
		Context: context, State: state, CreatedAt: CiRunCompletedAt, URL: "https://example.test/status",
	}}); err != nil {
		r.T.Fatalf("write the status of %s/%s#%d: %v", owner, repo, number, err)
	}
}

func (r *ListenerCIRig) State(owner, repo string, number int, sha string) cirecord.State {
	r.T.Helper()
	entry, err := r.Bucket().Get(testnats.Context(r.T), cirecord.Key(owner, repo, strconv.Itoa(number), sha))
	if err != nil {
		r.T.Fatalf("read the record of %s/%s#%d: %v", owner, repo, number, err)
	}
	var st cirecord.State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		r.T.Fatalf("decode the record of %s/%s#%d: %v", owner, repo, number, err)
	}
	return st
}

func (r *ListenerCIRig) SettleRecord(owner, repo string, number int, sha string) {
	r.T.Helper()
	key := cirecord.Key(owner, repo, strconv.Itoa(number), sha)
	st := r.State(owner, repo, number, sha)
	claimed, ok, err := r.Store.ClaimSettlement(key, st.Hash(), st.Generation, time.Now().Add(time.Hour).UnixMilli(), 0)
	if err != nil || !ok {
		r.T.Fatalf("claim the settlement of %s/%s#%d = %t, %v; want it claimed", owner, repo, number, ok, err)
	}
	if marked, err := r.Store.MarkSettled(key, claimed); err != nil || !marked {
		r.T.Fatalf("mark the settlement of %s/%s#%d = %t, %v; want it marked", owner, repo, number, marked, err)
	}
}

func (r *ListenerCIRig) Holds(key string) bool {
	r.T.Helper()
	_, err := r.Bucket().Get(testnats.Context(r.T), key)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return false
	}
	if err != nil {
		r.T.Fatalf("read %s: %v", key, err)
	}
	return true
}

func (r *ListenerCIRig) StatusAlone(owner, repo string, number int, sha, context, state string) {
	r.T.Helper()
	record, err := json.Marshal(cirecord.State{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha,
		Checks: map[string]cirecord.Check{}, Suites: map[string]cirecord.Suite{}, RunsWhole: true,
		Statuses: map[string]cirecord.Status{context: {Context: context, State: state, CreatedAt: CiRunCompletedAt, URL: "https://example.test/status"}}})
	if err != nil {
		r.T.Fatalf("encode the status of %s/%s#%d: %v", owner, repo, number, err)
	}
	r.Put(owner, repo, number, sha, string(record))
}
