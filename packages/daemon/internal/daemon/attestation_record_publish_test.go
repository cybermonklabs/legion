package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var attestationIssue = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
	Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}

func testerAttestation(run record.Run, entry int64) record.Attestation {
	return record.Attestation{Issue: attestationIssue.Key, Generation: attestationIssue.Generation, Task: run.Ref.Task().String(),
		Attester: run.Ref.Task().String(), Position: run.Ref.Place().Place, Entry: entry, Attempt: 2,
		SourceHead: "1111111111111111111111111111111111111111", ReadHead: "2222222222222222222222222222222222222222",
		Verdict: "pass", Report: "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b"}
}

func queuedAttestations(t *testing.T, pool *store.Pool) []record.OutboxRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select kind, issue, payload from outbox where kind = $1 and issue = $2 order by id`,
		string(record.OutboxKindAttestationRecord), attestationIssue.Key)
	if err != nil {
		t.Fatalf("read the attestation rows: %v", err)
	}
	defer rows.Close()
	var queued []record.OutboxRow
	for rows.Next() {
		var row record.OutboxRow
		var kind string
		if err := rows.Scan(&kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan an attestation row: %v", err)
		}
		row.Kind = record.OutboxKind(kind)
		queued = append(queued, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the attestation rows: %v", err)
	}
	return queued
}

func TestAnAttestationReachesDispatchWithEveryField(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	recordType, writeType := reflect.TypeFor[record.AttestationRecord](), reflect.TypeFor[dispatch.AttestationWrite]()
	requestMetadata := map[string]bool{
		"Generation": true, "Task": true, "Attester": true, "Place": true, "PullRequest": true, "RequestKey": true,
	}
	for i := range recordType.NumField() {
		field := recordType.Field(i)
		mirror, inBody := writeType.FieldByName(field.Name)
		switch {
		case requestMetadata[field.Name] && inBody:
			t.Errorf("record.AttestationRecord's %s is request metadata and a member of the body", field.Name)
		case !requestMetadata[field.Name] && (!inBody || mirror.Type != field.Type || mirror.Tag.Get("json") != field.Tag.Get("json")):
			t.Errorf("record.AttestationRecord's %s %s %q has no mirror in dispatch.AttestationWrite (present: %t)",
				field.Name, field.Type, field.Tag.Get("json"), inBody)
		}
	}
	if recordType.NumField() != writeType.NumField()+len(requestMetadata) {
		t.Fatalf("record.AttestationRecord has %d fields, dispatch.AttestationWrite has %d body fields and the request has %d metadata fields",
			recordType.NumField(), writeType.NumField(), len(requestMetadata))
	}

	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, attestationIssue)
	var run record.Run
	var written record.Attestation
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if run, err = recordtest.SeedEntry(ctx, tx, records, attestationIssue.Key, claim.RoleTester, record.RunEntry{Entry: 3, Task: "Test it."}, time.Time{}); err != nil {
			return err
		}
		written = testerAttestation(run, 3)
		return records.PutAttestation(ctx, tx, written)
	}); err != nil {
		t.Fatalf("write the tester's attestation: %v", err)
	}
	if run.Kept.ID == "" {
		t.Fatal("the tester's run keeps no step record id, so the test cannot tell its step from none")
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		lower := written
		lower.Attempt, lower.Verdict = 1, "fail"
		return records.PutAttestation(ctx, tx, lower)
	}); err != nil {
		t.Fatalf("write a lower attempt: %v", err)
	}
	queued := queuedAttestations(t, pool)
	if len(queued) != 1 {
		t.Fatalf("attestation rows queued = %d, want one: the write, and nothing for the lower attempt the store kept out", len(queued))
	}

	var mu sync.Mutex
	type request struct {
		method, path string
		body         map[string]any
	}
	var taken []request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			t.Errorf("read the write to %s: %v", req.URL.Path, err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("decode the write to %s: %v: %s", req.URL.Path, err, raw)
		}
		mu.Lock()
		taken = append(taken, request{req.Method, req.URL.Path, body})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, log: quietLogger(),
		dispatch:      dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport("agent-token", nil)),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	if err := runner.run(ctx, queued[0]); err != nil {
		t.Fatalf("publish the attestation: %v", err)
	}

	task := written.Task
	want := request{http.MethodPut, "/api/v1/issues/LEGION-208/attestations/1/" + task + "/" + task + "/" + strconv.Itoa(written.Position),
		map[string]any{"step": run.Kept.ID, "entry": float64(3), "attempt": float64(2), "source_head": written.SourceHead,
			"read_head": written.ReadHead, "verdict": "pass", "report": written.Report,
			"actor": map[string]any{"kind": "session", "id": "legion-daemon:LEGION"}}}
	if len(taken) != 1 || !reflect.DeepEqual(taken[0], want) {
		t.Fatalf("Dispatch took %+v, want the one write %+v", taken, want)
	}
}

func TestTheOutboxPublishesTheSavedPullAttestation(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const key = "saved-native-attestation"
	const path = "/api/v2/issues/LEGION-208/pull-request-attestations/2/build/review/1/example-org/source/17"
	payload := record.AttestationRecord{
		Generation: 2, Task: "build", Attester: "review", Place: 1,
		Step: "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b", Entry: 3, Attempt: 1,
		SourceHead: "1111111111111111111111111111111111111111",
		ReadHead:   "2222222222222222222222222222222222222222",
		Verdict:    "pass", Report: "721d7191-d136-45d5-9b66-ab40c26f09f1",
		PullRequest: &record.StepPullRequest{Repo: "example-org/source", Number: 17},
		RequestKey:  key,
	}
	row, err := record.NewOutboxRow(issue, payload, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	const committed = `{"code":"KEY_COMMITTED","error":"the write landed and its reply is unavailable"}`
	for _, test := range []struct {
		name    string
		status  int
		reply   string
		echo    string
		wantErr bool
	}{
		{name: "reply", status: http.StatusOK, reply: `{}`, echo: key},
		{name: "committed without reply", status: http.StatusConflict, reply: committed, echo: key},
		{name: "commit without matching key", status: http.StatusConflict, reply: committed, echo: "another-write", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				requests.Add(1)
				if got := req.Header.Get("Idempotency-Key"); req.Method != http.MethodPut || req.URL.Path != path || got != key {
					t.Errorf("Dispatch received %s %s with key %q, want PUT %s with key %q", req.Method, req.URL.Path, got, path, key)
				}
				var write dispatch.AttestationWrite
				if err := json.NewDecoder(req.Body).Decode(&write); err != nil {
					t.Errorf("decode the attestation write: %v", err)
				} else if write.Step != payload.Step || write.Entry != 3 || write.Attempt != 1 ||
					write.SourceHead != payload.SourceHead || write.ReadHead != payload.ReadHead || write.Verdict != "pass" || write.Report != payload.Report {
					t.Errorf("Dispatch received %+v, want the saved attestation decision", write)
				}
				w.Header().Set("Idempotency-Key", test.echo)
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.reply)
			}))
			t.Cleanup(server.Close)
			runner := &outbox{dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil)}
			if err := runner.run(t.Context(), row); (err != nil) != test.wantErr {
				t.Errorf("publish the saved attestation: got %v, want error %t", err, test.wantErr)
			}
			if got := requests.Load(); got != 1 {
				t.Errorf("Dispatch received %d requests, want one", got)
			}
		})
	}
}

func TestNativePullAttestationReplayKeepsTheFirstSavedRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, attestationIssue)
	snapshot := dispatch.WorkflowSnapshot{Issue: attestationIssue.Key, PullAttestations: []report.TaskPullAttestation{{
		Generation: 2, Task: "build", Attester: "review", Step: "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b", Attempt: 1,
		SourceHead: "1111111111111111111111111111111111111111",
		ReadHead:   "2222222222222222222222222222222222222222",
		Receipt:    "check-receipt", Producer: "build-attempt", Verdict: report.TaskPass,
		Repository: "example-org/source", PullRequest: 17,
	}}}
	first := &workflowRuntime{pool: pool, records: records}
	if err := first.queueNativePullAttestations(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	original := queuedAttestations(t, pool)
	if len(original) != 1 {
		t.Fatalf("queued %d original requests, want one", len(original))
	}
	var payload record.AttestationRecord
	if err := json.Unmarshal(original[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RequestKey == "" ||
		payload.PullRequest == nil || payload.PullRequest.Repo != "example-org/source" || payload.PullRequest.Number != 17 {
		t.Fatalf("the saved request lost its original key or pull: %+v", payload)
	}

	restarted := &workflowRuntime{pool: pool, records: record.NewStore()}
	if err := restarted.queueNativePullAttestations(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if after := queuedAttestations(t, pool); !reflect.DeepEqual(after, original) {
		t.Fatalf("replaying the decision changed the saved request or queued a second one: %+v", after)
	}
}

func TestNativePullAttestationQueuesTheRenamedTaskWithoutRewritingTheFirstRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, attestationIssue)
	snapshot := dispatch.WorkflowSnapshot{Issue: attestationIssue.Key, PullAttestations: []report.TaskPullAttestation{{
		Generation: 2, Task: "build", Attester: "review", Step: "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b", Attempt: 1,
		TaskBlockID: "plan-build", AttesterBlockID: "plan-review", Receipt: "check-receipt", Producer: "build-attempt",
		SourceHead: "1111111111111111111111111111111111111111", ReadHead: "2222222222222222222222222222222222222222",
		Verdict: report.TaskPass, Repository: "example-org/source", PullRequest: 17,
	}}}
	runtime := &workflowRuntime{pool: pool, records: records}
	if err := runtime.queueNativePullAttestations(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	original := queuedAttestations(t, pool)
	if len(original) != 1 {
		t.Fatalf("the original settled route queued %d requests, want one", len(original))
	}
	snapshot.PullAttestations[0].Task = "renamed-build"
	for range 2 {
		if err := runtime.queueNativePullAttestations(ctx, snapshot); err != nil {
			t.Fatal(err)
		}
	}
	after := queuedAttestations(t, pool)
	if len(after) != 2 || !reflect.DeepEqual(after[:1], original) {
		t.Fatalf("the changed plan task queued %d total requests, want the original bytes and exactly one new request", len(after))
	}
	var previous, renamed record.AttestationRecord
	if err := json.Unmarshal(original[0].Payload, &previous); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(after[1].Payload, &renamed); err != nil {
		t.Fatal(err)
	}
	if renamed.RequestKey == "" || renamed.RequestKey == previous.RequestKey {
		t.Fatalf("the renamed route reused the original request key: %+v", renamed)
	}
	previous.Task, previous.RequestKey = "renamed-build", renamed.RequestKey
	if !reflect.DeepEqual(renamed, previous) {
		t.Fatalf("the renamed route changed the settled scope: got %+v, want %+v", renamed, previous)
	}
}

func TestNativePullAttestationQueuesNewBlockIDsOnTheSameRoute(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	putOutboxIssue(t, pool, record.NewStore(), attestationIssue)
	snapshot := dispatch.WorkflowSnapshot{Issue: attestationIssue.Key, PullAttestations: []report.TaskPullAttestation{{
		Generation: 2, Task: "build", Attester: "review", Step: "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b", Attempt: 1,
		Receipt: "check-receipt", Producer: "build-attempt", Verdict: report.TaskPass,
		SourceHead: "1111111111111111111111111111111111111111", ReadHead: "2222222222222222222222222222222222222222",
		Repository: "example-org/source", PullRequest: 17,
	}}}
	runtime := &workflowRuntime{pool: pool, records: record.NewStore()}
	if err := runtime.queueNativePullAttestations(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	original := queuedAttestations(t, pool)
	if len(original) != 1 {
		t.Fatalf("the original unscoped request queued %d rows, want one", len(original))
	}
	snapshot.PullAttestations[0].TaskBlockID = "plan-build"
	snapshot.PullAttestations[0].AttesterBlockID = "plan-review"
	for range 2 {
		if err := runtime.queueNativePullAttestations(ctx, snapshot); err != nil {
			t.Fatal(err)
		}
	}
	after := queuedAttestations(t, pool)
	if len(after) != 2 || !reflect.DeepEqual(after[:1], original) {
		t.Fatalf("attaching both plan blocks queued %d total rows, want immutable original and one scoped request", len(after))
	}
	var before, scoped record.AttestationRecord
	if err := json.Unmarshal(original[0].Payload, &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(after[1].Payload, &scoped); err != nil {
		t.Fatal(err)
	}
	if scoped.RequestKey == "" || scoped.RequestKey == before.RequestKey {
		t.Fatalf("the scoped request reused the original request key: %+v", scoped)
	}
	before.TaskBlockID, before.AttesterBlockID, before.RequestKey = "plan-build", "plan-review", scoped.RequestKey
	if !reflect.DeepEqual(scoped, before) {
		t.Fatalf("the scoped request changed the settled decision or its named route: got %+v, want %+v", scoped, before)
	}
}

func TestAnAttestationOfNoRunEndsWithoutAWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, attestationIssue)
	unnamed := record.Attestation{Issue: attestationIssue.Key, Generation: 1, Task: "default", Attester: "default", Position: 3,
		Entry: 41, Attempt: 0, SourceHead: "1111111111111111111111111111111111111111", ReadHead: "2222222222222222222222222222222222222222", Verdict: "read"}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutAttestation(ctx, tx, unnamed)
	}); err != nil {
		t.Fatalf("write an attestation of no run: %v", err)
	}
	queued := queuedAttestations(t, pool)
	if len(queued) != 1 {
		t.Fatalf("attestation rows queued = %d, want one", len(queued))
	}
	payload, err := record.DecodeOutboxPayload(queued[0])
	if err != nil {
		t.Fatalf("decode the queued row: %v", err)
	}
	if step := payload.(record.AttestationRecord).Step; step != "" {
		t.Fatalf("the row of an attestation of no run names step %q, want none", step)
	}
	client := &stepRecordDispatch{outboxDispatch: &outboxDispatch{}}
	attestations := &attestationDispatch{stepRecordDispatch: client}
	runner := &outbox{dispatch: attestations, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	err = runner.run(ctx, queued[0])
	if err == nil || !permanentRefusal(queued[0], err) {
		t.Fatalf("the publication of an attestation of no run answered %v, want a refusal no retry changes", err)
	}
	if len(attestations.taken) != 0 {
		t.Fatalf("Dispatch took %+v, want no write of an attestation that names no step record", attestations.taken)
	}

	named := payload.(record.AttestationRecord)
	named.Step = "7a8b9c0d-1e2f-5a3b-8c4d-5e6f7a8b9c0d"
	if err := runner.run(ctx, mustOutboxRow(t, attestationIssue.Key, named, time.Now())); err != nil {
		t.Fatalf("publish the control, the same row naming a step: %v", err)
	}
	if len(attestations.taken) != 1 || attestations.taken[0].Step != named.Step {
		t.Fatalf("Dispatch took %+v, want the control's one write", attestations.taken)
	}
}

type attestationDispatch struct {
	*stepRecordDispatch
	taken []dispatch.AttestationWrite
}

func (d *attestationDispatch) PutAttestation(_ context.Context, _ string, _ dispatch.AttestationKey, write dispatch.AttestationWrite) error {
	d.taken = append(d.taken, write)
	return nil
}
