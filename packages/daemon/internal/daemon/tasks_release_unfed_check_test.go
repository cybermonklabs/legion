package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The release before left task a at its review, step 2, and the review's attestation names another
// head than the one the implementer's pass handed off. The import gives the review no input, so
// Dispatch does not let its launch go on. The architect of the issue is told once which task the
// import gives no input and which task's input it lacks.
func TestTheArchitectHearsOnceOfALeftCheckTheImportGivesNoInput(t *testing.T) {
	t.Parallel()
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), leftInReviewing)
	other := r.repo.Head(t, "main")
	attestation, err := json.Marshal([]map[string]any{{"issue": r.key, "generation": 1, "task": r.left.task, "attester": r.left.task,
		"position": r.left.place, "entry": 1, "attempt": 0, "source_head": other, "read_head": other, "verdict": "pass"}})
	if err != nil {
		t.Fatal(err)
	}
	tag, err := r.st.Pool().Exec(context.Background(), `update task_workflow_imports set legacy = jsonb_set(legacy, '{attestations}', $2::jsonb)
		where issue = $1`, r.key, string(attestation))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give the staged import of %s the review's attestation of %s: %d rows, %v", r.key, other, tag.RowsAffected(), err)
	}
	r.boot()
	var stage store.TaskWorkflowImportStage
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
		stage, err = store.ReadTaskWorkflowImport(context.Background(), r.st.Pool(), r.key)
		return err == nil && stage.Imported
	}) {
		t.Fatalf("the import of %s is not complete within %s: %+v, %v", r.key, stepRecordsWait, stage, err)
	}
	var imported dispatch.TaskWorkflowImport
	if err := json.Unmarshal(stage.Payload, &imported); err != nil {
		t.Fatalf("decode the import of %s: %v", r.key, err)
	}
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
	var heard []record.Notice
	for _, notice := range r.queuedNotices(record.MessageRefusedNotice) {
		if strings.Contains(notice.Reason, review.ID) {
			heard = append(heard, notice)
		}
	}
	if len(heard) != 1 || heard[0].Role != claim.RoleArchitect {
		t.Fatalf("the architect of %s heard %+v of the review %s that the import gives no input, want one notice", r.key, heard, review.ID)
	}
	for _, part := range []string{r.key, review.Task, implemented.Task} {
		if !strings.Contains(heard[0].Reason, part) {
			t.Errorf("the architect heard %q, want it to name %q", heard[0].Reason, part)
		}
	}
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
