package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTaskAdmissionBootDoesNotResendLegacyWorkerEntry(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	issue := r.key(1)
	r.seedRoot(r.rootAt(issue, phase.Implementing))
	r.seed("the standing admission slot", func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutSlot(ctx, tx, record.Slot{Issue: issue, AdmittedAt: time.Now().UTC()})
	})
	const task = "Continue the earlier implementation entry."
	run := seedEntryRun(t, r.st.Pool(), issue, claim.RoleImplementer, record.RunEntry{Entry: 7, Task: task}, time.Now().UTC())
	if run.Entry.Entry != 7 || run.Entry.Task != task {
		t.Fatalf("seeded run entry = %+v, want the earlier implementation entry", run.Entry)
	}
	read := make(chan struct{}, 1)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if !cutoverSnapshot(req, issue) {
			return false
		}
		writeCutoverSnapshot(t, w, r.cfg.Project, issue, 1)
		select {
		case read <- struct{}{}:
		default:
		}
		return true
	})

	r.boot(func(o *overrides) {
		o.holdOutbox = func(row record.OutboxRow) bool { return implementerStartOf(row, issue) }
	})

	var starts int
	if err := r.st.Pool().QueryRow(t.Context(), `
		select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'implementer' and payload->>'entry' = '7'`, issue).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if starts != 0 {
		t.Fatalf("boot queued %d positional implementer starts for %s at entry 7", starts, issue)
	}
	if !taskAdmissionSlot(t.Context(), t, r, issue) {
		t.Fatalf("boot lost the existing admission slot for %s", issue)
	}
	testwait.ReceiveWithin(t, taskCutoverObservation, "the current workflow read", "boot must read the slotted issue from Dispatch", read)
}

func TestTaskAdmissionGrantWakesCurrentIssueAfterCommit(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	r.cfg.AdmissionCap = 1
	issue, unlabelled := r.key(1), r.key(2)
	woken := make(chan struct{}, 1)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if !cutoverSnapshot(req, issue) {
			return false
		}
		if taskAdmissionSlot(req.Context(), t, r, issue) {
			select {
			case woken <- struct{}{}:
			default:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issue": issue, "project": r.cfg.Project, "revision": 2, "repository": liveRepo,
			"open": true, "status": "todo", "labeled": true,
			"admission": map[string]any{"eligible": true, "blocked_by": []string{}},
		}); err != nil {
			t.Errorf("write workflow snapshot for %s: %v", issue, err)
		}
		return true
	})
	r.boot()
	if taskAdmissionSlot(t.Context(), t, r, issue) {
		t.Fatalf("%s already held a slot before becoming eligible", issue)
	}

	r.board.place(unlabelled, "todo", "", false)
	r.board.show(issue, "todo")
	r.board.sequence(issue, "A1", 2)
	changed := r.issueUpdated(issue, "todo", 2)
	r.store(changed)
	r.publish(changed)
	testwait.ReceiveWithin(t, taskCutoverObservation, "the post-grant workflow read", "the grant must wake the current issue after its slot commits", woken)
	if taskAdmissionSlot(t.Context(), t, r, unlabelled) {
		t.Fatalf("unlabelled issue %s received an admission slot", unlabelled)
	}
}

func taskAdmissionSlot(ctx context.Context, t *testing.T, r *busRig, issue string) bool {
	t.Helper()
	var slotted bool
	if err := r.st.Pool().QueryRow(ctx, "select exists (select 1 from slots where issue = $1)", issue).Scan(&slotted); err != nil {
		t.Errorf("read the admission slot for %s: %v", issue, err)
	}
	return slotted
}
