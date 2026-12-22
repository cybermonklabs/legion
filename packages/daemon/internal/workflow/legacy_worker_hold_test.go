package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Tests of retry, escalation, and other consumers of pre-existing holds still need those
// rows. Seed what the earlier daemon wrote rather than asking a worker failure to write it.
func seedLegacyWorkerHold(t *testing.T, pool *pgxpool.Pool, issue, task string, since *time.Time) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		root, err := records.Issue(ctx, tx, issue)
		if err != nil || root == nil {
			return fmt.Errorf("read issue %s for its legacy hold: %v", issue, err)
		}
		if task == "" {
			stored, err := records.Plan(ctx, tx, issue, root.Generation)
			if err != nil {
				return err
			}
			if stored == nil || len(stored.Tasks) != 1 {
				return fmt.Errorf("legacy hold of %s needs a named task unless its plan has one task", issue)
			}
			task = stored.Tasks[0].Task
		}
		id := storedTaskID(t, tx, records, issue, root.Generation, task)
		if err := records.HoldTask(ctx, tx, id, ""); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, issue, root.Generation)
		if err != nil {
			return err
		}
		at, hold := derivedStanding(*root, walksOf(issue, stored))
		if hold != nil {
			hold.Since = since
		}
		return records.PutStanding(ctx, tx, *root, record.PhaseCopy{Phase: at, Hold: hold})
	})
}

// assertWorkerDeathNotice reads the positive worker-died alongside the removed companion notice.
func assertWorkerDeathNotice(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, at phase.Phase, cause supervise.FailureCause) record.Notice {
	t.Helper()
	died := noticesOfKind(t, pool, issue, "worker-died")
	if len(died) != 1 || died[0].Role != role || died[0].Phase != at {
		t.Fatalf("worker-died on %s = %+v, want one for %s at %s", issue, died, role, at)
	}
	if cause != "" && (died[0].Failure == nil || died[0].Failure.Cause != string(cause)) {
		t.Fatalf("worker-died of %s at %s: got failure %+v, want cause %s", role, at, died[0].Failure, cause)
	}
	if held := noticesOfKind(t, pool, issue, "held"); len(held) != 0 {
		t.Fatalf("worker-died on %s also told held: %+v", issue, held)
	}
	return died[0]
}

// A failure fact recorded before launch numbers were carried ends the exact open run rather
// than routing by the highest entry of the role. Its successor must name only that task.
func assertLegacyWorkerRetry(t *testing.T, pool *pgxpool.Pool, issue string, ended workerEnd, retry workerRetry) {
	t.Helper()
	key := fmt.Sprintf("worker-failed:%s:entry:%d:%d", ended.Claim, ended.Generation, ended.Entry)
	assertWorkerFailureDecision(t, pool, issue, key, ended, &retry)
}

func assertFailureOfRunningWorker(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, at phase.Phase, cause supervise.FailureCause) record.Notice {
	t.Helper()
	notice := assertWorkerDeathNotice(t, pool, issue, role, at, cause)
	if strings.Contains(notice.Reason, "does not work") {
		t.Fatalf("worker-died on %s says %q for the claim that worked the step", issue, notice.Reason)
	}
	return notice
}
