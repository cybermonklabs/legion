package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// handoverFactsDownFile is the rollback of the migration that adds the handover facts.
const handoverFactsDownFile = "internal/dispatch/store/migrations/20261227215723_issues_handover_facts.down.sql"

// After a rollback of the handover facts (the migration's down file, as an operator runs it) and
// a later upgrade, Dispatch fills each issue's facts from the history it wrote before, and the
// daemon writes one todo, for the one person's label nothing answered since. A label the person
// answered by moving the root to backlog and back to triage, and a root with a comment and no
// label, get no todo, row or notice, and a restart of the daemon writes no second todo. The facts
// the fill writes are the ones the trigger wrote before the rollback.
func TestAfterARollbackAndAnUpgradeTheDaemonWritesOneTodoForTheOneLabelNothingAnswered(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 1)

	genuine := r.create(asPerson, "Tidal gauge calibration", nil)
	genuineLabel := r.addLabel(genuine.Key, asPerson, "legion")
	answered := r.create(asPerson, "Buoy maintenance roster", nil)
	answeredLabel := r.addLabel(answered.Key, asPerson, "legion")
	r.setStatus(answered.Key, "backlog")
	back := r.setStatus(answered.Key, "triage")
	commented := r.create(asPerson, "Harbour dredging survey", nil)
	r.comment(commented.Key, "The survey boat is booked for Tuesday.")
	createdAt := func(key string) *int64 { return new(r.newestEvent(key, "issue.created", nil).Seq) }
	want := map[string]string{
		genuine.Key:   handoverFactsOf(scratchIssue{StatusSeq: createdAt(genuine.Key), LegionLabelSeq: new(genuineLabel.LastSeq), LegionLabelBy: new("user")}),
		answered.Key:  handoverFactsOf(scratchIssue{StatusSeq: new(back.LastSeq), LegionLabelSeq: new(answeredLabel.LastSeq), LegionLabelBy: new("user")}),
		commented.Key: handoverFactsOf(scratchIssue{StatusSeq: createdAt(commented.Key)}),
	}
	keys := []string{genuine.Key, answered.Key, commented.Key}
	for _, key := range keys {
		if got := handoverFactsOf(r.issue(key)); got != want[key] {
			t.Fatalf("before the rollback, Dispatch serves %s on %s; want %s, what its event log gives", got, key, want[key])
		}
	}

	if !r.scratch.stop() {
		t.Fatal("scratch Dispatch did not stop cleanly before the rollback")
	}
	r.handoverFactsRolledBack()
	r.scratch.start()
	if filled := scratchDispatchLines(r.scratch, "dispatch: filled the handover facts of the issues stored before this release"); filled != 1 {
		t.Fatalf("the upgraded Dispatch logged %d fills of the handover facts; want one; its output:\n%s", filled, r.scratch.output.String())
	}
	for _, key := range keys {
		if got := handoverFactsOf(r.issue(key)); got != want[key] {
			t.Fatalf("after the rollback and the upgrade, Dispatch serves %s on %s; want %s, what its trigger wrote before the rollback", got, key, want[key])
		}
	}

	r.boot()
	testwait.Eventually(t, "the daemon to hand "+genuine.Key+" over and finish the handover's row", func() bool {
		return len(r.daemonTodos(genuine.Key)) == 1 && len(r.personHandoverRows(genuine.Key)) == 0
	})
	r.upgradedHandoversStand(genuine.Key, answered.Key, commented.Key, "the first boot")
	r.restart()
	r.upgradedHandoversStand(genuine.Key, answered.Key, commented.Key, "a restart")
	t.Logf("over the facts the upgrade filled (%v), the daemon wrote todo on %s at %v, and nothing on %s or %s",
		want, genuine.Key, r.daemonTodos(genuine.Key), answered.Key, commented.Key)
}

func scratchDispatchLines(d *scratchDispatch, text string) int {
	return strings.Count(d.output.String(), text)
}

func (r *personHandoverRig) handoverFactsRolledBack() {
	t := r.t
	t.Helper()
	down, err := os.ReadFile(filepath.Join(r.scratch.dir, filepath.FromSlash(handoverFactsDownFile)))
	if err != nil {
		t.Fatalf("read the rollback of the handover facts: %v", err)
	}
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, r.scratch.database)
	if err != nil {
		t.Fatalf("open the scratch Dispatch's database to roll the handover facts back: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(ctx, string(down)); err != nil {
		t.Fatalf("roll the handover facts back: %v", err)
	}
	var tables int
	if err := conn.QueryRow(ctx, `select count(*) from pg_class
		where relnamespace = 'public'::regnamespace and relname in ('issue_handover_facts', 'issue_handover_facts_fill')`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatalf("after the rollback, %d of the handover facts' two tables remain; want none", tables)
	}
}

func handoverFactsOf(issue scratchIssue) string {
	known := func(seq *int64) string {
		if seq == nil {
			return "null"
		}
		return fmt.Sprint(*seq)
	}
	by := "null"
	if issue.LegionLabelBy != nil {
		by = *issue.LegionLabelBy
	}
	return fmt.Sprintf("status_seq %s, legion_label_seq %s, legion_label_by %s", known(issue.StatusSeq), known(issue.LegionLabelSeq), by)
}

// upgradedHandoversStand watches for secondTodoWindow that the handed-over root keeps its one todo,
// that the answered root stays in triage with no todo, row or notice, and that the unlabelled root
// gets nothing.
func (r *personHandoverRig) upgradedHandoversStand(genuine, answered, commented, after string) {
	t := r.t
	t.Helper()
	var report string
	began := time.Now()
	broken := testwait.Holds(secondTodoWindow, 50*time.Millisecond, func() bool {
		g, a, c := r.issue(genuine), r.issue(answered), r.issue(commented)
		gTodos, aTodos, cTodos := r.daemonTodos(genuine), r.daemonTodos(answered), r.daemonTodos(commented)
		report = fmt.Sprintf("%s shows %s with todo writes %v; %s shows %s with todo writes %v; %s shows %s with todo writes %v",
			genuine, g.Status, gTodos, answered, a.Status, aTodos, commented, c.Status, cTodos)
		// The handed-over root leaves triage once, by the daemon's one todo; the workflow it then
		// admits may move it on (in_progress, once its architect starts).
		return g.Status == "triage" || len(gTodos) != 1 || a.Status != "triage" || len(aTodos) != 0 || c.Status != "triage" || len(cTodos) != 0
	})
	watched := time.Since(began).Round(time.Millisecond)
	rows, notices := len(r.personHandoverRows(answered)), r.triageNotices(answered)
	if broken || rows != 0 || notices != 0 {
		t.Fatalf("%s after %s, %s; the outbox holds %d handover rows and %d triage notices on %s; want %s handed over once, %s left in triage, as the person moved it after the label, and %s left alone; the daemon's lines on a person's handover: %v",
			watched, after, report, rows, notices, answered, genuine, answered, commented, loggedLines(t, r.logs.String(), "a person's handover"))
	}
}

// A person's legion label added after an issue event with no labels member, as an older writer
// may have stored one, hands the issue over once: Dispatch takes the label for the person's from
// the label's own event and the issue's facts before it, never from the earlier event, and the
// daemon writes one todo, and no second one after a restart.
func TestAPersonsLabelAfterAnOlderWritersEventWithNoLabelsMemberIsHandedOverOnce(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 1)

	root := r.create(asPerson, "Lighthouse lamp replacement", nil)
	older := r.appendAnOlderWritersEvent(root.Key)
	label := r.addLabel(root.Key, asPerson, "legion")
	want := handoverFactsOf(scratchIssue{StatusSeq: new(r.newestEvent(root.Key, "issue.created", nil).Seq), LegionLabelSeq: new(label.LastSeq), LegionLabelBy: new("user")})
	if got := handoverFactsOf(r.issue(root.Key)); got != want {
		t.Fatalf("after a person's label at %d, after an older writer's event at %d with no labels member, %s holds %s; want %s, the person's label owed",
			label.LastSeq, older, root.Key, got, want)
	}

	r.boot()
	testwait.Eventually(t, "the daemon to hand "+root.Key+" over and finish the handover's row", func() bool {
		return len(r.daemonTodos(root.Key)) == 1 && len(r.personHandoverRows(root.Key)) == 0
	})
	for _, after := range []string{"the first boot", "a restart"} {
		if after == "a restart" {
			r.restart()
		}
		var report string
		if testwait.Holds(secondTodoWindow, 50*time.Millisecond, func() bool {
			todos := r.daemonTodos(root.Key)
			report = fmt.Sprintf("%s shows %s with todo writes %v", root.Key, r.issue(root.Key).Status, todos)
			return len(todos) != 1
		}) {
			t.Fatalf("after %s, %s; want one todo, for the person's one label", after, report)
		}
	}
}

// appendAnOlderWritersEvent appends an issue.updated on key with no labels member, as a writer
// older than every release that writes the whole array may have stored it, and returns its seq.
// It moves the issue's last_seq in the same statement, as every append does, and is not published.
func (r *personHandoverRig) appendAnOlderWritersEvent(key string) int64 {
	t := r.t
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, r.scratch.database)
	if err != nil {
		t.Fatalf("open the scratch Dispatch's database: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var seq int64
	if err := conn.QueryRow(ctx, `
		with written as (update issues set last_seq = last_seq + 1 where key = $1::text returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1::text, last_seq, 'issue.updated', '{"kind":"system","id":"an-older-writer"}',
		       jsonb_build_object('key', $1::text, 'status', 'triage', 'changed', '["priority"]'::jsonb), false
		  from written
		returning seq`, key).Scan(&seq); err != nil {
		t.Fatalf("append an older writer's event with no labels member on %s: %v", key, err)
	}
	return seq
}
