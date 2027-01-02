package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func heldInItsReadmittedRun(t *testing.T) listedProofRig {
	t.Helper()
	parent := writeRoot
	done := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
		Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B", LastDispatchSeq: 3,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	r := newListedProofRig(t, []json.RawMessage{
		listedProofMove(3, listedProofPerson, record.DoneStatus, false),
		issueEvent(writeChild, 4, "message.created", listedProofPerson, map[string]any{"body": "a note"}),
		listedProofMove(5, listedProofPerson, "todo", false),
		listedProofNotice(6, 9),
	}, done)
	r.listing(5, false)
	r.notice(6)
	held := r.child()
	if held.StoppedBy != listedProofSource || held.Generation != done.Generation+1 || held.ReadmittedSeq != 5 {
		t.Fatalf("%s after the listing at 5 and its notice at 6 = stopped by %q, generation %d, re-admitted at %d; want the run the move at 5 opened (generation %d) held by %s",
			writeChild, held.StoppedBy, held.Generation, held.ReadmittedSeq, done.Generation+1, listedProofSource)
	}
	if root := admissionFactPhase(t, r.w.pool, writeRoot); root != phase.AwaitingChildren {
		t.Fatalf("%s while %s is held in its readmitted run = phase %s; want it awaiting its children", writeRoot, writeChild, root)
	}
	return r
}

func admissionFactPhase(t *testing.T, pool *store.Pool, key string) phase.Phase {
	t.Helper()
	got := readIssue(t, pool, key)
	if got == nil {
		t.Fatalf("%s has no record", key)
	}
	return got.Phase
}

func admissionFactCount(t *testing.T, pool *store.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q %v: %v", query, args, err)
	}
	return n
}

const (
	admissionFactMarks  = `select count(*) from processed_events where source = $1 and event_id = $2`
	admissionFactStarts = `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`
)

func TestAnOwedAdmissionPassReturnsTheParentOfAChildHeldInItsReadmittedRun(t *testing.T) {
	t.Parallel()
	r := heldInItsReadmittedRun(t)
	held := r.child()
	const id = "held-child-pass"
	pass := func() (intake.Result, error) {
		return r.w.applyOwedAdmissionPass(t.Context(), id, intake.OwedPass{Since: time.Now()})
	}
	starts := admissionFactCount(t, r.w.pool, admissionFactStarts, writeRoot)
	if _, err := pass(); err != nil {
		t.Fatalf("the owed admission pass while %s is held in its readmitted run under %s: %v; want the pass to settle", writeChild, writeRoot, err)
	}
	root, returned := admissionFactPhase(t, r.w.pool, writeRoot), admissionFactCount(t, r.w.pool, admissionFactStarts, writeRoot)
	marks := admissionFactCount(t, r.w.pool, admissionFactMarks, owedPassSource, id)
	if got := r.child(); got.StoppedBy != listedProofSource || got.Generation != held.Generation || root == phase.AwaitingChildren || returned != starts+1 || marks != 1 {
		t.Fatalf("after the owed admission pass, %s = stopped by %q at generation %d, and %s = phase %s with %d start rows (%d before), the pass marked %d times; "+
			"want %s held as it stood at generation %d, %s taken back from awaiting its children with one start, and the pass marked once",
			writeChild, got.StoppedBy, got.Generation, writeRoot, root, returned, starts, marks, listedProofSource, held.Generation, writeRoot)
	}
	owed, paid, _ := r.w.admission.OwedPasses()
	replay, err := pass()
	again, paidAgain, _ := r.w.admission.OwedPasses()
	if err != nil || !replay.Duplicate || again != owed || paidAgain != paid || admissionFactPhase(t, r.w.pool, writeRoot) != root ||
		admissionFactCount(t, r.w.pool, admissionFactStarts, writeRoot) != returned {
		t.Fatalf("the owed pass %s applied again = error %v, duplicate %t, owed %d (%d before), paid %d (%d before), %s at phase %s with %d start rows; "+
			"want a duplicate that changes nothing: %s at phase %s with %d start rows",
			id, err, replay.Duplicate, again, owed, paidAgain, paid, writeRoot, admissionFactPhase(t, r.w.pool, writeRoot),
			admissionFactCount(t, r.w.pool, admissionFactStarts, writeRoot), writeRoot, root, returned)
	}
}

func TestAWriteThatFailsInTheOwedPassSettlementRollsItBack(t *testing.T) {
	t.Parallel()
	r := heldInItsReadmittedRun(t)
	const id, planted = "failed-settle-pass", "planted: the start of the returned parent failed"
	starts := admissionFactCount(t, r.w.pool, admissionFactStarts, writeRoot)
	for _, statement := range []string{
		`create function owed_settle_fails() returns trigger language plpgsql as $$
begin
	if new.issue = '` + writeRoot + `' and new.kind = 'supervise' and new.payload->>'op' = 'start' then
		raise exception '` + planted + `';
	end if;
	return new;
end $$`,
		`create trigger owed_settle_fails before insert on outbox for each row execute function owed_settle_fails()`,
	} {
		if _, err := r.w.pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("plant the failed start of %s: %v", writeRoot, err)
		}
	}
	pass := func() error {
		_, err := r.w.applyOwedAdmissionPass(t.Context(), id, intake.OwedPass{Since: time.Now()})
		return err
	}
	err := pass()
	root, now, marks := admissionFactPhase(t, r.w.pool, writeRoot), admissionFactCount(t, r.w.pool, admissionFactStarts, writeRoot),
		admissionFactCount(t, r.w.pool, admissionFactMarks, owedPassSource, id)
	if err == nil || !strings.Contains(err.Error(), planted) || root != phase.AwaitingChildren || now != starts || marks != 0 {
		t.Fatalf("the owed pass whose start of %s failed in its settlement = error %v, %s at phase %s with %d start rows (%d before), the pass marked %d times; "+
			"want the planted error and the settlement rolled back: %s still awaiting its children, no new start and no mark",
			writeRoot, err, writeRoot, root, now, starts, marks, writeRoot)
	}
	if _, err := r.w.pool.Exec(t.Context(), `drop trigger owed_settle_fails on outbox`); err != nil {
		t.Fatalf("drop the planted failure: %v", err)
	}
	err = pass()
	root, now, marks = admissionFactPhase(t, r.w.pool, writeRoot), admissionFactCount(t, r.w.pool, admissionFactStarts, writeRoot),
		admissionFactCount(t, r.w.pool, admissionFactMarks, owedPassSource, id)
	if err != nil || root == phase.AwaitingChildren || now != starts+1 || marks != 1 {
		t.Fatalf("the owed pass %s tried again = error %v, %s at phase %s with %d start rows (%d before the failure), the pass marked %d times; "+
			"want %s taken back from awaiting its children with one start, and the pass marked once",
			id, err, writeRoot, root, now, starts, marks, writeRoot)
	}
}
