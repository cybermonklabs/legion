package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// phaseVerdictGoneVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const phaseVerdictGoneVersion = 20261220145250

// phaseVerdictGoneRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const phaseVerdictGoneRelease = "the release whose record keeps no verdict of the tester's"

// 20261220145250 keeps phases.verdict without a default, and adds phases.states_serial with no
// default, null on every row the release before wrote, since that release decided each by its
// verdict. It strips the tester's verdict from the phase-finished notice the release before
// queued, and keeps a plan role's pass or fail of its step under the key verdict: without the
// strip the tester's keeps the key, and a rewrite of the checker's leaves a notice that release
// does not read. The way back its header gives (migrations.WayBack), run as an operator runs it
// through psql, keeps every verdict, reopens each tester that waits on the check states (the next
// test holds which), drops states_serial, strips the new testing fields and leaves a plan role's
// verdict as it stands, and deletes the migration's row. The earlier release's write naming a
// verdict still takes, and the roll-forward's Migrate then applies the migration again, and only
// it.
func TestThePhaseVerdictGoneMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, phaseVerdictGoneVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('ACME-1', 'ACME-1', 'ACME', 'root', 'testing', 1, 'testing', 'A', 3)`)
	// The release before's write of a tester's row names the verdict.
	exec(`insert into phases (issue, role, claim, handoff_commit, verdict, summary)
		values ('ACME-1', 'tester', 'tester-claim', 'head', 'pass', 'tested')`)
	// The release before queued its phase-finished notices naming a verdict: the tester's, and a
	// plan role's of its step.
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('notice', 'ACME-1', '{"kind": "phase-finished", "role": "tester", "phase": "testing", "verdict": "fail"}', 0, now(), ''),
		('notice', 'ACME-1', '{"kind": "phase-finished", "role": "checker", "phase": "step", "verdict": "fail"}', 0, now(), '')`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the phase verdict's removal: %v", err)
	}
	const notices = `select payload::text from outbox where kind = 'notice' order by id`
	if got, want := rowsAsText(t, store, notices), []string{
		`{"kind": "phase-finished", "role": "tester", "phase": "testing"}`,
		`{"kind": "phase-finished", "role": "checker", "phase": "step", "verdict": "fail"}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the queued notices after the migration = %v, want %v: the tester's verdict stripped and the step's kept", got, want)
	}
	const columns = `select column_name::text from information_schema.columns where table_schema = current_schema()
		and table_name = 'phases' and column_name in ('verdict', 'states_serial') order by column_name`
	if got, want := rowsAsText(t, store, columns), []string{"states_serial", "verdict"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the phases columns after the migration = %v, want %v: verdict kept for the release before", got, want)
	}
	if got, want := rowsAsText(t, store, `select row(role, verdict, states_serial, summary)::text from phases`), []string{"(tester,pass,,tested)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tester's row after the migration = %v, want %v: kept as the release before wrote it, with no serial", got, want)
	}
	// PutPhase names verdict on every insert. A statement that omits the non-null column must not
	// silently gain a verdict from a schema default.
	if _, err := store.Pool().Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, summary) values ('ACME-1', 'reviewer', 'reviewer-claim', '', '')`); err == nil {
		t.Fatal("a phase insert without verdict succeeded; want the non-null column to be required")
	}
	exec(`insert into phases (issue, role, claim, handoff_commit, verdict, summary) values ('ACME-1', 'reviewer', 'reviewer-claim', '', '', '')`)
	if got, want := rowsAsText(t, store, `select row(role, verdict)::text from phases where role = 'reviewer'`), []string{"(reviewer,\"\")"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the reviewer's row this release inserted = %v, want %v", got, want)
	}
	exec(`insert into phases (issue, role, claim, handoff_commit, verdict, summary)
		values ('ACME-1', 'checker', 'checker-claim', '', 'pass', 'checked')`)
	if _, err := store.Pool().Exec(ctx, `update phases set states_serial = -1 where role = 'tester'`); err == nil {
		t.Fatal("states_serial took -1, want the column's check to refuse a serial below 0")
	}
	exec(`update phases set states_serial = 7 where role = 'tester'`)
	// This release's tester's notices of a move back and of a wait carry the testing move's head,
	// wait and checks as fields, a notice of another kind carries none of them, and a plan role's
	// phase-finished notice carries its verdict as the release before queues it.
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('notice', 'ACME-1', '{"kind": "phase-finished", "role": "tester", "phase": "testing", "reason": "k2 does not pass", "head": "h1", "failing": [{"check": "k2", "state": "no", "reason": "fail"}]}', 0, now(), ''),
		('notice', 'ACME-1', '{"kind": "phase-finished", "role": "tester", "phase": "testing", "reason": "the move waits for k1", "head": "h1", "waits_for": "checks", "waiting": ["k1"]}', 0, now(), ''),
		('notice', 'ACME-1', '{"kind": "held", "role": "tester", "reason": "escalated"}', 0, now(), ''),
		('notice', 'ACME-1', '{"kind": "phase-finished", "role": "checker", "phase": "step", "verdict": "pass"}', 0, now(), '')`)

	exec(wayBackOf(t, phaseVerdictGoneVersion, phaseVerdictGoneRelease))
	if got, want := rowsAsText(t, store, columns), []string{"verdict"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the phases columns after the way back = %v, want %v", got, want)
	}
	if got, want := rowsAsText(t, store, `select row(role, verdict)::text from phases order by role`), []string{"(checker,pass)", "(reviewer,\"\")", "(tester,pass)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the phase rows after the way back = %v, want %v: every verdict kept", got, want)
	}
	if got, want := rowsAsText(t, store, notices), []string{
		`{"kind": "phase-finished", "role": "tester", "phase": "testing"}`,
		`{"kind": "phase-finished", "role": "checker", "phase": "step", "verdict": "fail"}`,
		`{"kind": "phase-finished", "role": "tester", "phase": "testing", "reason": "k2 does not pass"}`,
		`{"kind": "phase-finished", "role": "tester", "phase": "testing", "reason": "the move waits for k1"}`,
		`{"kind": "held", "role": "tester", "reason": "escalated"}`,
		`{"kind": "phase-finished", "role": "checker", "phase": "step", "verdict": "pass"}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the queued notices after the way back = %v, want %v: testing fields stripped and the plan role's verdict kept", got, want)
	}
	// The release before's write after the way back takes, naming the verdict.
	exec(`update phases set verdict = 'fail' where issue = 'ACME-1' and role = 'tester'`)
	if got, want := rowsAsText(t, store, `select count(*)::text from schema_version where version = 20261220145250`), []string{"0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the migration's rows after the way back = %v, want %v", got, want)
	}

	applied, err := store.Migrate(ctx)
	if err != nil || applied != 1 {
		t.Fatalf("the roll-forward's migrate applied %d, %v; want the phase verdict's removal alone", applied, err)
	}
	if got, want := rowsAsText(t, store, columns), []string{"states_serial", "verdict"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the phases columns after the roll-forward = %v, want %v", got, want)
	}
	if got, want := rowsAsText(t, store, `select row(role, states_serial)::text from phases order by role`), []string{"(checker,)", "(reviewer,)", "(tester,)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the phase rows after the roll-forward (role, states_serial) = %v, want %v: the column again, null on every row", got, want)
	}
}

// The release before queues the verdict of a step that ended on two notices: the step's
// phase-finished notice and the awaiting-children notice that takes its place where an open child
// holds the next start. 20261220145250 takes the tester's verdict off both of the tester's and
// leaves every other queued notice as that release queued it, a plan role's verdict under the key
// verdict among them, so a daemon of that release still running on the migrated database reads
// each notice it queued as it wrote it. Without the strip the tester's notices keep their verdict;
// with a rewrite of the plan role's, that release's strict decoder refuses them.
func TestThePhaseVerdictGoneMigrationTakesOnlyTheTestersVerdictOffTheQueuedNotices(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, phaseVerdictGoneVersion-1)
	queued := []struct{ name, payload, kept string }{
		{name: "the tester's phase-finished",
			payload: `{"kind": "phase-finished", "role": "tester", "phase": "testing", "summary": "tested", "verdict": "fail"}`,
			kept:    `{"kind": "phase-finished", "role": "tester", "phase": "testing", "summary": "tested"}`},
		{name: "the awaiting-children notice of the tester's step",
			payload: `{"kind": "awaiting-children", "role": "architect", "phase": "testing", "summary": "tested", "verdict": "pass", "reason": "held"}`,
			kept:    `{"kind": "awaiting-children", "role": "architect", "phase": "testing", "summary": "tested", "reason": "held"}`},
		{name: "a plan role's phase-finished",
			payload: `{"kind": "phase-finished", "role": "checker", "phase": "step", "summary": "checked", "verdict": "fail"}`},
		{name: "the awaiting-children notice of a plan role's step",
			payload: `{"kind": "awaiting-children", "role": "architect", "phase": "step", "summary": "checked", "verdict": "pass", "reason": "held"}`},
		{name: "a held notice",
			payload: `{"kind": "held", "role": "tester", "reason": "escalated"}`},
	}
	for _, notice := range queued {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('notice', 'ACME-1', $1::jsonb, 0, now(), '')`,
			notice.payload); err != nil {
			t.Fatalf("queue %s: %v", notice.name, err)
		}
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the phase verdict's removal: %v", err)
	}
	stored := rowsAsText(t, store, `select payload::text from outbox where kind = 'notice' order by id`)
	if len(stored) != len(queued) {
		t.Fatalf("the queued notices after the migration = %v, want the %d queued", stored, len(queued))
	}
	for i, notice := range queued {
		want := notice.kept
		if want == "" {
			want = notice.payload
		}
		var got, wanted map[string]any
		if err := json.Unmarshal([]byte(stored[i]), &got); err != nil {
			t.Fatalf("read the queued %s %s: %v", notice.name, stored[i], err)
		}
		if err := json.Unmarshal([]byte(want), &wanted); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, wanted) {
			t.Errorf("the queued %s after the migration = %s, want %s", notice.name, stored[i], want)
		}
	}
}

// This release keeps a tested issue in testing until its check states decide, where the tester's
// test record carries a serial, with the tester's completion standing on its row and no verdict,
// and the release before moves a tested issue only at a completion with a verdict and owes a
// completed row nothing (record.PhaseOwed there), so after a rollback such a tester would never be
// prompted and its issue would sit in testing. The way back reopens each such row: a tester's row
// that holds a serial and whose completion stands (a handoff commit or a handoff record) while its
// issue is in testing loses the handoff that completion recorded — the commit, the record and its
// version, report and session, the summary, the review decision and the completion time, the
// columns the release before clears wherever it clears the record — and keeps its claim. Every
// other row keeps its handoff and its verdict: a tester's row in testing that names no completion,
// a tester's row in testing with no serial, whose verdict the release before decides by, a
// tester's row whose issue moved on, and the row of another role of the issue in testing. The way
// back runs twice with no error, and the second run reopens nothing. Without the reopening
// statement ACME-1's tester keeps its completion and the test fails at the first read; with a
// statement that reopens every completed tester in testing, ACME-4's tester loses its handoff.
func TestTheVerdictWayBackReopensEachTesterWhoseIssueWaitsInTesting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('ACME-1', 'ACME-1', 'ACME', 'root', 'testing', 1, 'testing', 'A', 3),
		('ACME-2', 'ACME-2', 'ACME', 'root', 'testing', 1, 'testing', 'B', 3),
		('ACME-3', 'ACME-3', 'ACME', 'root', 'reviewing', 1, 'in_progress', 'C', 3),
		('ACME-4', 'ACME-4', 'ACME', 'root', 'testing', 1, 'testing', 'D', 3)`)
	exec(`insert into phases (issue, role, claim, handoff_commit, handoff_record, handoff_version, handoff_report, handoff_session, verdict, summary,
		decision, completed_at, states_serial) values
		('ACME-1', 'tester', 'tester-1', 'h1', 'test-ACME-1', 2, '{"head":"h1"}', 'ses-tester-1', '', 'tested', '{"state": "approved"}', now(), 7),
		('ACME-1', 'implementer', 'implementer-1', 'h0', 'impl-ACME-1', 1, '{"head":"h0"}', 'ses-implementer-1', '', 'built', null, now(), 0),
		('ACME-2', 'tester', 'tester-2', '', '', 0, '', '', '', '', null, '0001-01-01 00:00:00+00', 0),
		('ACME-3', 'tester', 'tester-3', 'h3', 'test-ACME-3', 1, '{"head":"h3"}', 'ses-tester-3', 'pass', 'tested', null, now(), 0),
		('ACME-4', 'tester', 'tester-4', 'h4', 'test-ACME-4', 1, '{"head":"h4"}', 'ses-tester-4', 'pass', 'tested', null, now(), null)`)

	wayBack := wayBackOf(t, phaseVerdictGoneVersion, phaseVerdictGoneRelease)
	exec(wayBack)
	const rows = `select row(issue, role, claim, handoff_commit, handoff_record, handoff_version, handoff_report, handoff_session, summary,
		decision is null, completed_at = '0001-01-01 00:00:00+00', verdict)::text from phases order by issue, role`
	want := []string{
		`(ACME-1,implementer,implementer-1,h0,impl-ACME-1,1,"{""head"":""h0""}",ses-implementer-1,built,t,f,"")`,
		`(ACME-1,tester,tester-1,"","",0,"","","",t,t,"")`,
		`(ACME-2,tester,tester-2,"","",0,"","","",t,t,"")`,
		`(ACME-3,tester,tester-3,h3,test-ACME-3,1,"{""head"":""h3""}",ses-tester-3,tested,t,f,pass)`,
		`(ACME-4,tester,tester-4,h4,test-ACME-4,1,"{""head"":""h4""}",ses-tester-4,tested,t,f,pass)`,
	}
	if got := rowsAsText(t, store, rows); !reflect.DeepEqual(got, want) {
		t.Fatalf("the phase rows after the way back = %v, want %v: only the completed tester with a serial of the issue in testing reopened, every verdict kept", got, want)
	}
	exec(wayBack)
	if got := rowsAsText(t, store, rows); !reflect.DeepEqual(got, want) {
		t.Fatalf("the phase rows after the way back's second run = %v, want %v: nothing more reopened", got, want)
	}
}
