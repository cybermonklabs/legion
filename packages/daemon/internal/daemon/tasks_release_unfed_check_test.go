package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The release before left task a at its review, step 2, and the review's attestation names another
// head than the one the implementer's pass handed off. The import gives the review no input, so
// Dispatch does not let its launch go on. The architect of the issue is told once which task the
// import gives no input and which task's input it lacks.
func TestTheArchitectHearsOnceOfALeftCheckTheImportGivesNoInput(t *testing.T) {
	t.Parallel()
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), leftInReviewing)
	r.attestsAnotherHead(r.left.place, 1)
	r.boot()
	imported := r.importedWorkflow()
	var review, implemented *dispatch.TaskImportAttempt
	for i, attempt := range imported.Attempts {
		switch {
		case attempt.LegacyPlace == 2 && attempt.Current:
			review = &imported.Attempts[i]
		case attempt.LegacyPlace == 1:
			implemented = &imported.Attempts[i]
		}
	}
	if review == nil || implemented == nil || len(review.Launches) == 0 || len(review.Inputs) != 0 {
		t.Fatalf("the import of %s holds the attempts %+v, want the current review with a launch and no input, and the implementer's attempt",
			r.key, imported.Attempts)
	}
	heard := r.importNoticesOf(review.ID)
	if len(heard) != 1 || heard[0].Role != claim.RoleArchitect {
		t.Fatalf("the architect of %s heard %+v of the review %s that the import gives no input, want one notice", r.key, heard, review.ID)
	}
	for _, part := range []string{r.key, review.Task, implemented.Task} {
		if !strings.Contains(heard[0].Reason, part) {
			t.Errorf("the architect heard %q, want it to name %q", heard[0].Reason, part)
		}
	}
}

// The release before left task a at its review, step 3, after its tester's pass at step 2. The
// tester's attestation names another head than the one the implementer's pass handed off, so the
// import gives the tester's attempt no input. That attempt ended with its report before the
// release, so the architect hears nothing of it.
func TestTheArchitectHearsNothingOfAFinishedCheckTheImportGivesNoInput(t *testing.T) {
	t.Parallel()
	left := leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "tester", "reviewer"}, place: 3}
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), left)
	var entry int64
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce((run->>'entry')::bigint, 0) from task_workflow_imports,
		jsonb_array_elements(legacy->'runs') run where issue = $1 and (run->>'place')::int = 2`, r.key).Scan(&entry); err != nil {
		t.Fatalf("read the entry of the tester's run of %s: %v", r.key, err)
	}
	r.attestsAnotherHead(2, entry)
	r.boot()
	imported := r.importedWorkflow()
	var tester, review *dispatch.TaskImportAttempt
	for i, attempt := range imported.Attempts {
		switch {
		case attempt.LegacyPlace == 2:
			tester = &imported.Attempts[i]
		case attempt.LegacyPlace == 3 && attempt.Current:
			review = &imported.Attempts[i]
		}
	}
	if tester == nil || review == nil || !tester.Current || tester.Report == nil || len(tester.Launches) == 0 || len(tester.Inputs) != 0 ||
		len(review.Inputs) == 0 {
		t.Fatalf("the import of %s holds the attempts %+v, want a current tester's attempt that ended with a report and has no input, "+
			"and a review with its inputs", r.key, imported.Attempts)
	}
	if heard := r.importNoticesOf(tester.ID); len(heard) != 0 {
		t.Fatalf("the architect of %s heard %+v of the tester's attempt %s, which ended with its report before the release, want nothing",
			r.key, heard, tester.ID)
	}
}

// The release before left task a at its review, step 2, and the review's input is the pass that the
// implementer handed off. The architect hears nothing of the review.
func TestTheArchitectHearsNothingOfALeftCheckThatHasItsInput(t *testing.T) {
	t.Parallel()
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), leftInReviewing)
	r.boot()
	imported := r.importedWorkflow()
	review := slices.IndexFunc(imported.Attempts, func(attempt dispatch.TaskImportAttempt) bool {
		return attempt.LegacyPlace == 2 && attempt.Current
	})
	if review < 0 || imported.Attempts[review].Report != nil || len(imported.Attempts[review].Inputs) != 1 {
		t.Fatalf("the import of %s holds the attempts %+v, want the current review with no report and one input", r.key, imported.Attempts)
	}
	if heard := r.importNoticesOf(imported.Attempts[review].ID); len(heard) != 0 {
		t.Fatalf("the architect of %s heard %+v of the review %s, which has its input, want nothing", r.key, heard, imported.Attempts[review].ID)
	}
}

// The release before left task a at its review, step 2, and the review's attestation names another
// head than the one the implementer's pass handed off. Dispatch refuses the first import of the
// issue's task workflow, and the next try imports it. The architect hears once that the import
// gives the review no input.
func TestTheArchitectHearsOnceOfALeftCheckWithNoInputWhenTheImportIsTriedAgain(t *testing.T) {
	t.Parallel()
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), leftInReviewing)
	r.attestsAnotherHead(r.left.place, 1)
	client := &importRefusedOnce{HTTPClient: typedPlanDispatchClient(t, r.cfg)}
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), dispatch: client, outbox: &outbox{}, engine: new(workflow.Engine),
		dispatchProject: r.cfg.Project, log: quietLogger()}
	if err := w.prepareTaskWorkflow(t.Context(), r.key); !errors.Is(err, errImportRefused) {
		t.Fatalf("the first import of %s returned %v, want the refusal %v", r.key, err, errImportRefused)
	}
	if err := w.prepareTaskWorkflow(t.Context(), r.key); err != nil {
		t.Fatalf("the second import of %s: %v", r.key, err)
	}
	if client.calls != 2 {
		t.Fatalf("the runtime sent the import of %s %d times, want 2", r.key, client.calls)
	}
	imported := r.importedWorkflow()
	review := slices.IndexFunc(imported.Attempts, func(attempt dispatch.TaskImportAttempt) bool {
		return attempt.LegacyPlace == 2 && attempt.Current
	})
	if review < 0 || len(imported.Attempts[review].Inputs) != 0 {
		t.Fatalf("the import of %s holds the attempts %+v, want the current review with no input", r.key, imported.Attempts)
	}
	if heard := r.importNoticesOf(imported.Attempts[review].ID); len(heard) != 1 || heard[0].Role != claim.RoleArchitect {
		t.Fatalf("after two tries of the import of %s the architect heard %+v of the review %s, want one notice", r.key, heard,
			imported.Attempts[review].ID)
	}
}

// The release before left task a at its review, step 2, and the review's attestation names another
// head than the one the implementer's pass handed off. Dispatch refuses each import of the issue's
// task workflow until the daemon stops, and the daemon that boots next imports it. The architect
// hears once that the import gives the review no input.
func TestTheArchitectHearsOnceOfALeftCheckWithNoInputAcrossARestart(t *testing.T) {
	t.Parallel()
	var opened atomic.Bool
	var refused atomic.Int64
	front := newExchangeRecorder(t, func(w http.ResponseWriter, req *http.Request) bool {
		if opened.Load() || req.Method != http.MethodPut || !strings.HasSuffix(req.URL.Path, "/workflow/import") {
			return false
		}
		refused.Add(1)
		http.Error(w, `{"error":{"code":"IMPORT_UNAVAILABLE","message":"the test refuses each import until the daemon restarts"}}`,
			http.StatusServiceUnavailable)
		return true
	})
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{env: []string{"DISPATCH_PROOF_ORIGINS=" + front.url}})
	front.forward(t, scratch.base)
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), scratch, leftInReviewing)
	r.cfg.DispatchURL = front.url
	r.attestsAnotherHead(r.left.place, 1)
	told := func() []record.Notice {
		var heard []record.Notice
		for _, notice := range r.queuedNotices(record.MessageRefusedNotice) {
			if strings.Contains(notice.Reason, "The task workflow import of "+r.key) {
				heard = append(heard, notice)
			}
		}
		return heard
	}
	r.boot()
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool { return refused.Load() > 0 && len(told()) > 0 }) {
		t.Fatalf("the daemon told the architect of %s %+v before Dispatch refused %d imports, want a notice before a refusal",
			r.key, told(), refused.Load())
	}
	r.d.stop()
	before, heardBefore := refused.Load(), told()
	opened.Store(true)
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	imported := r.importedWorkflow()
	review := slices.IndexFunc(imported.Attempts, func(attempt dispatch.TaskImportAttempt) bool {
		return attempt.LegacyPlace == 2 && attempt.Current
	})
	if review < 0 || len(imported.Attempts[review].Inputs) != 0 {
		t.Fatalf("the import of %s holds the attempts %+v, want the current review with no input", r.key, imported.Attempts)
	}
	if heard := told(); len(heard) != 1 || heard[0].Role != claim.RoleArchitect || !strings.Contains(heard[0].Reason, imported.Attempts[review].ID) {
		t.Fatalf("after %d refused imports of %s and a restart, the architect heard %+v (before the restart %+v), want one notice of the review %s",
			before, r.key, heard, heardBefore, imported.Attempts[review].ID)
	}
}

var errImportRefused = errors.New("the scratch Dispatch refuses the first import")

type importRefusedOnce struct {
	*dispatch.HTTPClient
	calls int
}

func (c *importRefusedOnce) ImportTaskWorkflow(ctx context.Context, issue string, input json.RawMessage) (dispatch.TaskWorkflowImportReceipt, error) {
	c.calls++
	if c.calls == 1 {
		return dispatch.TaskWorkflowImportReceipt{}, errImportRefused
	}
	return c.HTTPClient.ImportTaskWorkflow(ctx, issue, input)
}

func (r *leftIssueRig) attestsAnotherHead(position int, entry int64) {
	r.t.Helper()
	other := r.repo.Head(r.t, "main")
	attestation, err := json.Marshal([]map[string]any{{"issue": r.key, "generation": 1, "task": r.left.task, "attester": r.left.task,
		"position": position, "entry": entry, "attempt": 0, "source_head": other, "read_head": other, "verdict": "pass"}})
	if err != nil {
		r.t.Fatal(err)
	}
	tag, err := r.st.Pool().Exec(context.Background(), `update task_workflow_imports set legacy = jsonb_set(legacy, '{attestations}', $2::jsonb)
		where issue = $1`, r.key, string(attestation))
	if err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("give the staged import of %s the attestation of step %d of %s: %d rows, %v", r.key, position, other, tag.RowsAffected(), err)
	}
}

func (r *leftIssueRig) importedWorkflow() dispatch.TaskWorkflowImport {
	r.t.Helper()
	var stage store.TaskWorkflowImportStage
	var err error
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
		stage, err = store.ReadTaskWorkflowImport(context.Background(), r.st.Pool(), r.key)
		return err == nil && stage.Imported
	}) {
		r.t.Fatalf("the import of %s is not complete within %s: %+v, %v", r.key, stepRecordsWait, stage, err)
	}
	var imported dispatch.TaskWorkflowImport
	if err := json.Unmarshal(stage.Payload, &imported); err != nil {
		r.t.Fatalf("decode the import of %s: %v", r.key, err)
	}
	return imported
}

func (r *leftIssueRig) importNoticesOf(attempt string) []record.Notice {
	r.t.Helper()
	var heard []record.Notice
	for _, notice := range r.queuedNotices(record.MessageRefusedNotice) {
		if strings.Contains(notice.Reason, attempt) {
			heard = append(heard, notice)
		}
	}
	return heard
}

func (r *leftIssueRig) queuedNotices(kind record.NoticeKind) []record.Notice {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select payload from release_queued where issue = $1 and kind = $2
		and payload->>'kind' = $3 order by id`, r.key, string(record.OutboxKindNotice), string(kind))
	if err != nil {
		r.t.Fatalf("read the %s notices queued for %s: %v", kind, r.key, err)
	}
	defer rows.Close()
	var notices []record.Notice
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			r.t.Fatal(err)
		}
		var notice record.Notice
		if err := json.Unmarshal(payload, &notice); err != nil {
			r.t.Fatalf("decode a %s notice queued for %s: %v", kind, r.key, err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return notices
}
