package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// attestationIssue is the issue whose attestations these tests publish.
var attestationIssue = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
	Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}

// testerAttestation is the attestation the tester's run raised by entry writes on its own task,
// every field set: what the completion of that run writes (workflowcore's saveEvidence).
func testerAttestation(run record.Run, entry int64) record.Attestation {
	return record.Attestation{Issue: attestationIssue.Key, Generation: attestationIssue.Generation, Task: run.Ref.Task().String(),
		Attester: run.Ref.Task().String(), Position: run.Ref.Place().Place, Entry: entry, Attempt: 2,
		SourceHead: "1111111111111111111111111111111111111111", ReadHead: "2222222222222222222222222222222222222222",
		Verdict: "pass", Report: "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b"}
}

// queuedAttestations is each attestation_record row of the issue, in the order queued.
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

// A completion that writes an attestation reaches Dispatch with every field: the store's write
// (record.Store.PutAttestation, the write the completion makes) queues one attestation_record row
// naming the tester's run's step record, the run its start raised the attestation's entry on, and
// the outbox's run of that row sends Dispatch, through the daemon's real HTTP client, one PUT under
// the attestation's key whose body carries every field of the attestation and the daemon's session.
// A second write of a lower attempt, which the store keeps out, queues nothing more. Every field of
// the record either keys the route or is a member of the body, so a field added to the record and
// dropped on the way fails here.
func TestAnAttestationReachesDispatchWithEveryField(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	recordType, writeType := reflect.TypeFor[record.AttestationRecord](), reflect.TypeFor[dispatch.AttestationWrite]()
	keys := map[string]bool{"Generation": true, "Task": true, "Attester": true, "Place": true}
	for i := range recordType.NumField() {
		field := recordType.Field(i)
		mirror, inBody := writeType.FieldByName(field.Name)
		switch {
		case keys[field.Name] && inBody:
			t.Errorf("record.AttestationRecord's %s keys the route and is a member of the body too", field.Name)
		case !keys[field.Name] && (!inBody || mirror.Type != field.Type || mirror.Tag.Get("json") != field.Tag.Get("json")):
			t.Errorf("record.AttestationRecord's %s %s %q has no mirror in dispatch.AttestationWrite (present: %t)",
				field.Name, field.Type, field.Tag.Get("json"), inBody)
		}
	}
	if recordType.NumField() != writeType.NumField()+len(keys) {
		t.Fatalf("record.AttestationRecord has %d fields, dispatch.AttestationWrite %d beside the %d of the key", recordType.NumField(), writeType.NumField(), len(keys))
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
		dispatch:      dispatch.New(server.URL, dispatch.BearerTransport("agent-token", nil)),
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

	decoded, err := record.DecodeOutboxPayload(queued[0])
	if err != nil {
		t.Fatal(err)
	}
	named := decoded.(record.AttestationRecord)
	named.Repo, named.PullRequest = "acme/widgets", 42
	if err := runner.run(ctx, mustOutboxRow(t, attestationIssue.Key, named, time.Now())); err != nil {
		t.Fatalf("publish the pull request attestation: %v", err)
	}
	want.body["repo"], want.body["pull_request"] = "acme/widgets", float64(42)
	if len(taken) != 2 || !reflect.DeepEqual(taken[1], want) {
		t.Fatalf("Dispatch took %+v, want the second write %+v", taken, want)
	}
}

func TestAttestationOutboxRoundTripsAgainstLiveDispatch(t *testing.T) {
	t.Parallel()
	base, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, base, "legion")
	records, pool := record.NewStore(), isolatedOutboxPool(t)
	seed := attestationIssue
	seed.Key, seed.Tree = issue, issue
	putOutboxIssue(t, pool, records, seed)

	type proofRead struct {
		Repo        string `json:"repo"`
		PullRequest int    `json:"pull_request"`
		ReadHead    string `json:"read_head"`
	}
	want := []proofRead{
		{ReadHead: strings.Repeat("1", 40)},
		{Repo: "acme/gadgets", PullRequest: 42, ReadHead: strings.Repeat("2", 40)},
		{Repo: "acme/widgets", PullRequest: 42, ReadHead: strings.Repeat("3", 40)},
	}
	due := time.Now().UTC()
	for _, read := range want {
		payload := record.AttestationRecord{
			Generation: 1, Task: "default", Attester: "default", Place: 3,
			Step: "7a8b9c0d-1e2f-5a3b-8c4d-5e6f7a8b9c0d", Entry: 1, Attempt: 0,
			SourceHead: strings.Repeat("4", 40), ReadHead: read.ReadHead, Verdict: "pass",
			Repo: read.Repo, PullRequest: read.PullRequest,
		}
		enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, payload, due))
	}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, log: quietLogger(),
		dispatch: dispatch.New(base, dispatch.BearerTransport(token, nil)), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	for range want {
		if err := runner.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	status, body := dispatchAnswerWith(t, base, http.MethodGet, "/api/v2/issues/"+issue+"/attestations", nil, bearing(token))
	var listed struct {
		Attestations []proofRead `json:"attestations"`
	}
	if status != http.StatusOK {
		t.Fatalf("read attestations from Dispatch: HTTP %d: %s", status, body)
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(listed.Attestations, want) {
		t.Fatalf("Dispatch read = %+v, want %+v", listed.Attestations, want)
	}
	t.Logf("Dispatch returned HTTP %d with the legacy record and both pull request heads: %+v", status, listed.Attestations)
}

// An attestation row that names no step record, drained on the record lane, ends with no write and
// one Warn line that names its issue and its key and says Dispatch does not hold it, and the row is
// gone: the finish of a row that ended with no refusal of Dispatch's names no status or code.
func TestAnAttestationOfNoRunEndsWithOneWarning(t *testing.T) {
	t.Parallel()
	rig := newStepRecordRigOf(t, record.AttestationRecord{Generation: 1, Task: "default", Attester: "default", Place: 3, Entry: 41,
		SourceHead: "1111111111111111111111111111111111111111", ReadHead: "2222222222222222222222222222222222222222", Verdict: "read"}, nil)
	rig.run()
	if left := rig.left(); left != 0 {
		t.Fatalf("the row of an attestation of no run is still queued (%d rows), want it ended", left)
	}
	logs := rig.logs.String()
	warned := loggedLines(t, logs, `"level":"WARN"`)
	if len(warned) != 1 || warned[0]["attestation"] != "1/default/default/3" || warned[0]["issue"] != stepIssue ||
		!strings.Contains(fmt.Sprint(warned[0]["msg"]), "Dispatch does not hold the attestation") {
		t.Fatalf("warnings = %v, want the one line that names attestation 1/default/default/3 and says Dispatch does not hold it: %s", warned, logs)
	}
	if failed := loggedLines(t, logs, "outbox row failed"); len(failed) != 0 {
		t.Fatalf("logged %d failed attempts, want none for a row no retry changes: %s", len(failed), logs)
	}
}

// An attestation whose attester's step raised no run of its entry still lets its completion commit:
// the row is queued naming no step record, and its publication ends it with no write and as a
// refusal no retry changes, so the line that says Dispatch does not hold the attestation stands for
// it. The control is the same row naming a step, which the publication sends.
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

// attestationDispatch is the step record stand-in that also takes attestations.
type attestationDispatch struct {
	*stepRecordDispatch
	taken []dispatch.AttestationWrite
}

func (d *attestationDispatch) PutAttestation(_ context.Context, _ string, _ dispatch.AttestationKey, write dispatch.AttestationWrite) error {
	d.taken = append(d.taken, write)
	return nil
}
