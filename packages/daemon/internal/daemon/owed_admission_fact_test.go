package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
	admissionFactSlots  = `select count(*) from slots where issue = $1`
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

type failsInAdmission struct {
	record.Store
	fail atomic.Bool
}

var errPlantedAdmissionRead = errors.New("the admission pass could not read the live issues")

func (s *failsInAdmission) LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]record.Issue, error) {
	if store.InAdmission(ctx) && s.fail.CompareAndSwap(true, false) {
		return nil, errPlantedAdmissionRead
	}
	return s.Store.LiveIssues(ctx, tx, project)
}

func TestAnOwedAdmissionPassThatAdmitsARootTakesOneSlotAndOneStart(t *testing.T) {
	t.Parallel()
	const root, id = "LEGION-101", "owed-pass:admits-root"
	r := &admissionStateRig{stateRig: newStateRig(t)}
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	reads := &failsInAdmission{Store: r.records}
	r.admission = admit.New(reads, engine, 1, "LEGION", quietLogger())
	r.handlers = []intake.Handler{blockers.NewMirror(r.records, "LEGION"), engine, r.admission}
	w := &workflowRuntime{pool: r.pool, records: r.records, admission: r.admission, handlers: r.handlers,
		dispatchProject: "LEGION", bootID: "owed-admission-fact", log: quietLogger()}
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutRankState(ctx, tx, "LEGION", record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: time.Now()}})
	})
	r.applyUnsettled(t, "controller", "tick", intake.ControllerTick{})
	r.waiting(t, root, "A")
	r.mirror(t, root, "todo")
	r.applyUnsettled(t, "dispatch", "rank", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: root, Rank: "0", HandedOver: true})
	_, _, last := r.admission.OwedPasses()
	pass := func() (intake.Result, error) {
		return w.applyOwedAdmissionPass(t.Context(), id, intake.OwedPass{Since: last.Began})
	}
	state := func() (marks, slots, starts int) {
		return admissionFactCount(t, r.pool, admissionFactMarks, owedPassSource, id), admissionFactCount(t, r.pool, admissionFactSlots, root),
			admissionFactCount(t, r.pool, admissionFactStarts, root)
	}

	reads.fail.Store(true)
	_, err := pass()
	if marks, slots, starts := state(); err == nil || !strings.Contains(err.Error(), errPlantedAdmissionRead.Error()) || marks != 0 || slots != 0 || starts != 0 {
		t.Fatalf("the owed pass %s whose read of the live issues failed = error %v, marked %d times, %d slots and %d start rows of %s; want the planted error, no mark, no slot and no start",
			id, err, marks, slots, starts, root)
	}
	result, err := pass()
	owed, paid, _ := r.admission.OwedPasses()
	if marks, slots, starts := state(); err != nil || result.Duplicate || marks != 1 || slots != 1 || starts != 1 || owed != paid {
		t.Fatalf("the owed pass %s tried again = error %v, duplicate %t, marked %d times, %d slots and %d start rows of %s, %d passes owed and %d paid; "+
			"want it applied once: one mark, one slot, one start, and no pass left owed",
			id, err, result.Duplicate, marks, slots, starts, root, owed, paid)
	}
	replay, err := pass()
	again, paidAgain, _ := r.admission.OwedPasses()
	if marks, slots, starts := state(); err != nil || !replay.Duplicate || marks != 1 || slots != 1 || starts != 1 || again != owed || paidAgain != paid {
		t.Fatalf("the owed pass %s applied a third time = error %v, duplicate %t, marked %d times, %d slots and %d start rows of %s, owed %d (%d before), paid %d (%d before); "+
			"want a duplicate that changes nothing",
			id, err, replay.Duplicate, marks, slots, starts, root, again, owed, paidAgain, paid)
	}
}
