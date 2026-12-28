package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const restoreProject = "RESTORE"

type conversionRun struct {
	seed   []string
	doctor map[int][]string
}

func (run conversionRun) convert(t *testing.T) (*Store, string, error) {
	t.Helper()
	old, dsn := sOldStore(t)
	execAll(t, old, run.seed...)
	steps := preservationSteps()
	capture := steps.before
	steps.before = func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error {
		if err := capture(ctx, tx, c, version); err != nil {
			return err
		}
		for _, doctored := range run.doctor[version] {
			if _, err := tx.Exec(ctx, doctored, c.id); err != nil {
				return err
			}
		}
		return nil
	}
	_, err := bootingStore(t, dsn, restoreProject).migrateForBoot(testwait.Context(t), restoreProject, steps)
	if !tableHeld(t, old, "upgrade_cutover") {
		return old, "", err
	}
	return old, strings.Join(rowsOf(t, old, `select conversion_id::text from upgrade_cutover where state = 'converted'`), ""), err
}

func convertedStore(t *testing.T, run conversionRun) (*Store, string) {
	t.Helper()
	st, conversion, err := run.convert(t)
	if err != nil {
		t.Fatalf("convert the store at a boot of %s: %v", restoreProject, err)
	}
	if conversion == "" {
		t.Fatal("the boot converted the store and left no converted cutover row")
	}
	return st, conversion
}

func rowsOf(t *testing.T, st *Store, query string, args ...any) []string {
	t.Helper()
	rows, err := st.Pool().Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read a row of %q: %v", query, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	return read
}

func oneRow(t *testing.T, st *Store, query string, args ...any) string {
	t.Helper()
	read := rowsOf(t, st, query, args...)
	if len(read) != 1 {
		t.Fatalf("%q read %d rows, want one: %q", query, len(read), read)
	}
	return read[0]
}

func locatorOf(token, incarnation string) string {
	return `{"runtime":"tmux","claim":"` + token + `","incarnation":"` + incarnation +
		`","tmux":{"window":"@1","pane":"%1"}}`
}

func seedRows(statements ...string) []string { return statements }

func standingHoldOf(t *testing.T, st *Store, token claim.Token) (ClaimHold, bool) {
	t.Helper()
	var holds map[claim.Token]ClaimHold
	if err := TransactWith(t.Context(), st.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly},
		func(ctx context.Context, tx pgx.Tx) error {
			var err error
			holds, err = StandingClaimHoldsTx(ctx, tx, []claim.Token{token})
			return err
		}); err != nil {
		t.Fatalf("read the standing hold of %s: %v", token, err)
	}
	hold, held := holds[token]
	return hold, held
}

func TestAConversionHoldsEachClaimAnOperatorOrAControllerStopped(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'legion', 'a stopped tree', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by, stopped_at, locator) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z',
				'`+locatorOf("legion-legion-legion-208-tester", "4242:1")+`'),
			('legion-legion-legion-208-reviewer', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'controller', '2026-12-20T11:00:00Z', null),
			('legion-legion-legion-208-implementer', 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, 7, 'ses-i', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'daemon', null, null),
			('legion-legion-legion-208-planner', 'legion', 'LEGION-208', 'LEGION-208', 'planner', 1, 7, 'ses-p', '',
				'suspended', 0, 0, 0, 0, 1, 3, '', null, null)`,
	)})

	held := rowsOf(t, st, `select token || ' ' || class || ' ' || issue || ' ' || claim_generation::text || ' ' ||
		issue_generation::text || ' ' || entry::text || ' ' || incarnation || ' ' || to_char(held_at, 'YYYY-MM-DD')
		from claim_holds where conversion_id = $1 order by token`, conversion)
	want := []string{
		"legion-legion-legion-208-reviewer controller LEGION-208 1 1 3  2026-12-20",
		"legion-legion-legion-208-tester operator LEGION-208 1 1 3 4242:1 2026-12-20",
	}
	if strings.Join(held, "|") != strings.Join(want, "|") {
		t.Fatalf("the holds the conversion restored = %q, want %q", held, want)
	}
	archived := rowsOf(t, st, `select row_key || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 and relation = 'claims' order by row_key`, conversion)
	if len(archived) != 1 || archived[0] != "legion-legion-legion-208-planner no_authority" {
		t.Fatalf("the archived captures = %q, want only the planner's stop, whose source names no authority", archived)
	}
}

func TestAResumeConsumesEachConvertedHoldOnceAtTheGenerationOfItsIssue(t *testing.T) {
	t.Parallel()
	const (
		treeArchitect = claim.Token("legion-legion-legion-208-architect")
		servedTester  = claim.Token("legion-legion-legion-208-tester")
		neverServed   = claim.Token("legion-legion-legion-209-tester")
	)
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'legion', 'a root after its next change', 'implementing', 2, 1, 'in_progress', 'A', 1),
			('LEGION-209', 'LEGION-209', 'legion', 'an issue whose tester never served', 'implementing', 1, 1, 'in_progress', 'B', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by, stopped_at) values
			('`+string(treeArchitect)+`', 'legion', 'LEGION-208', 'LEGION-208', 'architect', 1, 7, 'ses-a', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z'),
			('`+string(servedTester)+`', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 2, 3, 'operator', '2026-12-20T10:00:00Z'),
			('`+string(neverServed)+`', 'legion', 'LEGION-209', 'LEGION-209', 'tester', 1, 7, 'ses-u', '',
				'suspended', 0, 0, 0, 0, 0, 0, 'operator', '2026-12-20T10:00:00Z')`,
	)})

	generations := rowsOf(t, st, `select token || ' ' || coalesce(issue_generation::text, 'null') from claim_holds
		where conversion_id = $1 order by token`, conversion)
	want := []string{string(treeArchitect) + " 2", string(servedTester) + " 2", string(neverServed) + " 1"}
	if strings.Join(generations, "|") != strings.Join(want, "|") {
		t.Errorf("the holds captured the issue generations %q, want %q: the generation the issue held, which a resume "+
			"compares with the one it holds then, not the generation the claim served", generations, want)
	}
	for _, token := range []claim.Token{servedTester, treeArchitect, neverServed} {
		taken, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{Token: token, By: HoldByOperator,
			Session: "ses_operator", ConsumptionID: "resume-" + string(token), IssueStands: issueStands})
		if err != nil || !taken.Consumed {
			t.Errorf("the operator's resume of %s = %+v, %v, want the hold consumed", token, taken, err)
		}
	}
	again, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{Token: servedTester, By: HoldByOperator,
		Session: "ses_operator", ConsumptionID: "resume-again", IssueStands: issueStands})
	if err != nil || again.Consumed || again.ConsumptionID != "resume-"+string(servedTester) {
		t.Errorf("a second resume of %s = %+v, %v, want it to consume nothing and answer the first consumption",
			servedTester, again, err)
	}
	if _, still := standingHoldOf(t, st, servedTester); still {
		t.Error("the hold still stands after the operator's resume, so no start of the claim would ever run")
	}
}

func TestAConversionHoldsTheRunKeyOfTheRunEachHeldClaimRuns(t *testing.T) {
	t.Parallel()
	const (
		architect = "legion-legion-legion-208-architect"
		reviewer  = "legion-legion-legion-208-reviewer"
		tester    = "legion-legion-legion-208-tester"
	)
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'legion', 'a tree under test', 'testing', 2, 'in_progress', 'A', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-208', 2, 1, 'owner', 'plan-legion-208', '`+architect+`', '2026-12-19T06:00:00Z')`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position)
			values ('LEGION-208', 2, 'a', 1, 'Check it.', 'running', 'step', 2)`,
		`insert into plan_steps (issue, generation, task, position, role, type, agent)
			values ('LEGION-208', 2, 'a', 1, 'implementer', 'implementation', 'implementer'),
			('LEGION-208', 2, 'a', 2, 'tester', 'testing', 'tester'),
			('LEGION-208', 2, 'a', 3, 'reviewer', 'review', 'reviewer')`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, branch, role, entry_task, started_at)
			values ('LEGION-208', 1, 'a', 'step', 2, 1, '`+tester+`', 'ended', 1, 'legion/LEGION-208', 'tester', 'Test it.',
				'2026-12-20T09:00:00Z'),
			('LEGION-208', 1, 'a', 'step', 3, 1, '`+reviewer+`', 'ended', 1, 'legion/LEGION-208', 'reviewer', 'Review it.',
				'2026-12-20T09:30:00Z'),
			('LEGION-208', 2, 'a', 'step', 1, 1, 'legion-legion-legion-208-implementer', 'ended', 2, 'legion/LEGION-208',
				'implementer', 'Make it.', '2026-12-20T05:00:00Z'),
			('LEGION-208', 2, 'a', 'step', 2, 2, '`+tester+`', 'ended', 2, 'legion/LEGION-208', 'tester', 'Test it.',
				'2026-12-20T08:00:00Z'),
			('LEGION-208', 2, 'a', 'step', 2, 3, '`+tester+`', 'open', 3, 'legion/LEGION-208', 'tester', 'Test it again.',
				'2026-12-20T07:00:00Z')`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by, stopped_at, session_run) values
			('`+tester+`', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 2, 3, 'operator', '2026-12-20T10:00:00Z', '{"ends": 1, "turnFinished": true}'),
			('`+reviewer+`', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'suspended', 0, 0, 0, 0, 1, 1, 'controller', '2026-12-20T10:00:00Z', '{"turnFinished": true}'),
			('`+architect+`', 'legion', 'LEGION-208', 'LEGION-208', 'architect', 1, 7, 'ses-a', '',
				'suspended', 0, 0, 0, 0, 2, 0, 'operator', '2026-12-20T10:00:00Z', '{}')`,
	)})

	held := rowsOf(t, st, `select token || ' ' || coalesce(run_key::text, 'null') from claim_holds
		where conversion_id = $1 order by token`, conversion)
	open := oneRow(t, st, `select $1::jsonb::text`,
		`{"issue": "LEGION-208", "generation": 2, "task": "a", "kind": "step", "place": 2, "starts": 3}`)
	want := []string{architect + " null", reviewer + " null", tester + " " + open}
	if strings.Join(held, "|") != strings.Join(want, "|") {
		t.Fatalf("the run keys the holds keep = %q, want %q: the tester's open run at its issue's generation, and none "+
			"for a claim with no run at that generation", held, want)
	}
}

func TestAConversionArchivesAStopWhoseClaimMovedOn(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{
		seed: seedRows(
			`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ('LEGION-208', 'LEGION-208', 'legion', 'a stopped tree', 'implementing', 1, 'in_progress', 'A', 1)`,
			`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
				launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
				suspended_by, stopped_at) values
				('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
					'suspended', 0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z')`,
		),
		doctor: map[int][]string{20261225235258: {
			`update upgrade_captured_rows set row_image = jsonb_set(row_image, '{serving_generation}', '2'::jsonb)
				where conversion_id = $1 and relation = 'claims'`,
		}},
	})

	if held := rowsOf(t, st, `select token from claim_holds where conversion_id = $1`, conversion); len(held) != 0 {
		t.Fatalf("the conversion restored %q, want no hold: the claim no longer serves the generation the stop names", held)
	}
	if got := oneRow(t, st, `select row_key || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 and relation = 'claims'`, conversion); got != "legion-legion-legion-208-tester superseded" {
		t.Fatalf("the archived capture = %q, want the tester's stop superseded", got)
	}
}

func TestAConversionHoldsTheTasksAndTheIssuesThatWaitForAPerson(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, held_from, hold_reason, generation, status, rank,
			last_dispatch_seq) values
			('LEGION-300', 'LEGION-300', 'legion', 'two tasks, one held', 'implementing', null, null, 1, 'in_progress', 'A', 1),
			('LEGION-301', 'LEGION-301', 'legion', 'held at its own phase', 'held', 'implementing', 'escalated', 1, 'in_progress', 'B', 6),
			('LEGION-302', 'LEGION-302', 'legion', 'a held task with no claim', 'implementing', null, null, 1, 'in_progress', 'C', 1),
			('LEGION-303', 'LEGION-303', 'legion', 'held for its children', 'implementing', null, null, 1, 'in_progress', 'D', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			select key, 1, 1, 'owner', 'artifact-' || key, 'architect', now() from issues`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, hold_reason,
			running_kind, position, pass) values
			('LEGION-300', 1, 'a', 1, 'Build it.', '{}', 'held', '', 'step', 1, 1),
			('LEGION-300', 1, 'b', 1, 'Test it.', '{a}', 'running', '', 'step', 1, 1),
			('LEGION-301', 1, 'c', 1, 'Build it.', '{}', 'running', '', 'step', 1, 1),
			('LEGION-302', 1, 'd', 1, 'Build it.', '{}', 'held', 'escalated', 'step', 1, 1),
			('LEGION-303', 1, 'e', 1, 'Build it.', '{}', 'held', 'children', 'step', 1, 1)`,
		`insert into plan_steps (issue, generation, task, position, role, type) values
			('LEGION-300', 1, 'a', 1, 'implementer', 'implementation'),
			('LEGION-300', 1, 'b', 1, 'tester', 'test'),
			('LEGION-301', 1, 'c', 1, 'implementer', 'implementation'),
			('LEGION-302', 1, 'd', 1, 'implementer', 'implementation'),
			('LEGION-303', 1, 'e', 1, 'implementer', 'implementation')`,
		`insert into issue_holds (issue, held_at) values ('LEGION-300', '2026-12-21T09:00:00Z'),
			('LEGION-301', '2026-12-21T10:00:00Z'), ('LEGION-302', '2026-12-21T11:00:00Z')`,
		`insert into root_asks (issue, ask, kind, open, seq, waiting_on, waiting_on_seq)
			values ('LEGION-301', 'ask-7', 'question', true, 4, 'human', 4)`,
		`insert into dispatch_issues (key, project, status, blockers, dispatch_seq, applied_seq) values
			('LEGION-300', 'legion', 'in_progress', '{}', 9, 9),
			('LEGION-301', 'legion', 'in_progress', '{}', 2, 2)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry)
			values ('legion-legion-legion-300-implementer', 'legion', 'LEGION-300', 'LEGION-300', 'implementer', 1, 7,
				'ses-i', '', 'idle', 0, 0, 0, 0, 1, 3)`,
	)})

	holds := rowsOf(t, st, `select issue || ' ' || quote_literal(task) || ' ' || quote_literal(hold_reason) || ' ' ||
		quote_literal(waits_for) || ' ' || plan_version::text || ' ' || to_char(held_at, 'HH24:MI') || ' ' ||
		captured_seq::text
		from person_holds where conversion_id = $1 order by issue, task`, conversion)
	want := []string{
		"LEGION-300 'a' '' '' 1 09:00 9",
		"LEGION-301 '' 'escalated' 'ask-7' 1 10:00 6",
		"LEGION-302 'd' 'escalated' '' 1 11:00 1",
	}
	if strings.Join(holds, "|") != strings.Join(want, "|") {
		t.Fatalf("the person holds = %q, want %q: a held task is task-scoped, an issue held at its own phase is "+
			"issue-scoped, a hold for an issue's children is no person's, and each hold is captured at the newer "+
			"of its issue's applied Dispatch fact and its last Dispatch sequence", holds, want)
	}
	sibling := oneRow(t, st, `select state from plan_tasks where issue = 'LEGION-300' and task = 'b'`)
	if sibling != "running" {
		t.Fatalf("the sibling of the held task = %q, want it still running", sibling)
	}
}

type stopFence struct {
	token  string
	lo, hi int64
}

func checkStopFences(t *testing.T, st *Store, fenced []stopFence, unfenced []string) {
	t.Helper()
	for _, want := range fenced {
		fence := stopFenceOf(t, st, want.token)
		if fence <= 0 || fence < want.lo || fence >= want.hi {
			t.Errorf("the stopped start row of %s = %d, want a nonzero row at or above %d and below %d: every start "+
				"handed before the stop is at or below it and every start after the stop above it",
				want.token, fence, want.lo, want.hi)
		}
	}
	for _, token := range unfenced {
		if fence := stopFenceOf(t, st, token); fence != 0 {
			t.Errorf("the stopped start row of %s = %d, want 0: no claims stop retired it", token, fence)
		}
	}
}

func stopFenceOf(t *testing.T, st *Store, token string) int64 {
	t.Helper()
	fence, err := strconv.ParseInt(oneRow(t, st, `select stopped_start_row::text from claims where token = $1`, token), 10, 64)
	if err != nil {
		t.Fatalf("read the stopped start row of %s: %v", token, err)
	}
	return fence
}

func nextOutboxRow(t *testing.T, st *Store) int64 {
	t.Helper()
	next, err := strconv.ParseInt(oneRow(t, st, `select nextval(pg_get_serial_sequence('outbox', 'id'))::text`), 10, 64)
	if err != nil {
		t.Fatalf("read the id the next outbox row takes: %v", err)
	}
	return next
}

func TestAClaimsStopArchivesTheStartsWrittenBeforeItAndHoldsNoClaim(t *testing.T) {
	t.Parallel()
	const stopped = "legion-legion-legion-208-tester"
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a stopped worker with a newer start', 'implementing', 1, 'in_progress', 'A', 1),
			('LEGION-209', 'LEGION-209', 'legion', 'a stopped worker with no newer start', 'implementing', 1, 'in_progress', 'B', 1),
			('LEGION-210', 'LEGION-210', 'legion', 'a stopped worker whose stop outlived no start', 'implementing', 1,
				'in_progress', 'C', 1),
			('LEGION-211', 'LEGION-211', 'legion', 'a stopped worker with no start at all', 'implementing', 1,
				'in_progress', 'D', 1),
			('LEGION-213', 'LEGION-213', 'legion', 'a stopped worker whose only start is a wake from before the stop',
				'implementing', 1, 'in_progress', 'E', 1),
			('LEGION-214', 'LEGION-214', 'legion', 'a stopped worker woken after its stop with a start from before it',
				'implementing', 1, 'in_progress', 'F', 1),
			('LEGION-215', 'LEGION-215', 'legion', 'a stopped worker woken after its stop', 'implementing', 1,
				'in_progress', 'G', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			stopped_at, last_start_row, retired_at_write_mark, locator) values
			('`+stopped+`', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'retired', 0, 0, 0, 0, 1, 3, '2026-12-20T10:00:00Z', 900, 100, null),
			('legion-legion-legion-208-reviewer', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'queued', 0, 0, 0, 0, 1, 3, null, 0, 0, null),
			('legion-legion-legion-208-planner', 'legion', 'LEGION-208', 'LEGION-208', 'planner', 1, 7, 'ses-p', '',
				'retired', 0, 0, 0, 0, 1, 3, '2026-12-20T11:00:00Z', 900, 0, null),
			('legion-legion-legion-208-implementer', 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, 7, 'ses-i', '',
				'idle', 0, 0, 0, 0, 1, 3, null, 950, 70,
				'`+locatorOf("legion-legion-legion-208-implementer", "4545:3")+`'),
			('legion-legion-legion-209-tester', 'legion', 'LEGION-209', 'LEGION-209', 'tester', 1, 7, 'ses-u', '',
				'retired', 0, 0, 0, 0, 1, 3, '2026-12-20T10:00:00Z', 900, 100, null),
			('legion-legion-legion-210-tester', 'legion', 'LEGION-210', 'LEGION-210', 'tester', 1, 7, 'ses-v', '',
				'retired', 0, 0, 0, 0, 1, 3, '2026-12-20T10:00:00Z', 900, 100, null),
			('legion-legion-legion-211-tester', 'legion', 'LEGION-211', 'LEGION-211', 'tester', 1, 7, 'ses-w', '',
				'retired', 0, 0, 0, 0, 1, 3, '2026-12-20T10:00:00Z', 0, 100, null),
			('legion-legion-legion-213-tester', 'legion', 'LEGION-213', 'LEGION-213', 'tester', 1, 7, 'ses-x', '',
				'retired', 0, 0, 0, 0, 1, 3, '2026-12-20T10:00:00Z', 900, 100, null),
			('legion-legion-legion-214-tester', 'legion', 'LEGION-214', 'LEGION-214', 'tester', 1, 7, 'ses-y', '',
				'retired', 0, 0, 0, 0, 1, 3, '2026-12-20T10:00:00Z', 900, 100, null),
			('legion-legion-legion-215-tester', 'legion', 'LEGION-215', 'LEGION-215', 'tester', 1, 7, 'ses-z', '',
				'retired', 0, 0, 0, 0, 1, 3, '2026-12-20T10:00:00Z', 900, 100, null)`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at,
			marked_by, interrupted)
			values ('`+stopped+`', 'outbox:42', 'Carry on.', 'implementing', 1, now(), '', false)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, write_mark) values
			(1001, 'supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"tester","generation":1}', 0, now(), '', 90),
			(1002, 'supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"tester","generation":1}', 0, now(), '', 110),
			(1003, 'supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"reviewer","generation":1}', 0, now(), '', 50),
			(1004, 'supervise', 'LEGION-209', '{"op":"start","tree":"LEGION-209","role":"tester","generation":1}', 0, now(), '', 80),
			(1005, 'supervise', 'LEGION-209',
				'{"op":"start","tree":"LEGION-209","role":"tester","generation":1,"wakeKind":"backstop","wakeDetail":"idle"}',
				0, now(), '', 85),
			(1006, 'supervise', 'LEGION-210', '{"op":"start","tree":"LEGION-210","role":"tester","generation":1}', 0, now(), '', 120),
			(1007, 'supervise', 'LEGION-213',
				'{"op":"start","tree":"LEGION-213","role":"tester","generation":1,"wakeKind":"backstop","wakeDetail":"idle"}',
				0, now(), '', 85),
			(1008, 'supervise', 'LEGION-214', '{"op":"start","tree":"LEGION-214","role":"tester","generation":1}', 0, now(), '', 90),
			(1009, 'supervise', 'LEGION-214',
				'{"op":"start","tree":"LEGION-214","role":"tester","generation":1,"wakeKind":"backstop","wakeDetail":"idle"}',
				0, now(), '', 110),
			(1010, 'supervise', 'LEGION-215',
				'{"op":"start","tree":"LEGION-215","role":"tester","generation":1,"wakeKind":"backstop","wakeDetail":"idle"}',
				0, now(), '', 110)`,
	)})

	if held := rowsOf(t, st, `select token from claim_holds where conversion_id = $1 order by token`, conversion); len(held) != 0 {
		t.Errorf("the conversion held %q, want no claim held: a claims stop withholds only the starts written before it", held)
	}
	left := rowsOf(t, st, `select id::text from outbox where id between 1000 and 1100 order by id`)
	if strings.Join(left, ",") != "1002,1003,1006,1009,1010" {
		t.Errorf("the starts left queued = %q, want the starts written after each stop, the backstop wakes among them, "+
			"and the start of the claim no stop reached", left)
	}
	archived := rowsOf(t, st, `select relation || ' ' || row_key || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 order by relation, row_key`, conversion)
	if want := []string{
		"outbox 1001 superseded", "outbox 1004 superseded", "outbox 1005 superseded", "outbox 1007 superseded",
		"outbox 1008 superseded",
	}; strings.Join(archived, "|") != strings.Join(want, "|") {
		t.Errorf("the archived rows = %q, want %q: each start, the deleted backstop wakes among them, whose mark is not "+
			"greater than the stop's, and no claim", archived, want)
	}
	if got := oneRow(t, st, `select c.state || ' ' || (select count(*) from outbox o where o.issue = c.issue and o.kind = 'supervise'
			and o.payload->>'op' = 'start' and o.payload->>'role' = c.role)::text
		from claims c where c.token = $1`, stopped); got != "queued 1" {
		t.Errorf("the stopped claim reads %q, want it queued with the one start written after its stop", got)
	}
	next := nextOutboxRow(t, st)
	checkStopFences(t, st, []stopFence{
		{token: stopped, lo: 1001, hi: 1002},
		{token: "legion-legion-legion-209-tester", lo: 1006, hi: next},
		{token: "legion-legion-legion-210-tester", lo: 900, hi: 1006},
		{token: "legion-legion-legion-211-tester", lo: 1006, hi: next},
		{token: "legion-legion-legion-213-tester", lo: 1006, hi: next},
		{token: "legion-legion-legion-214-tester", lo: 1008, hi: 1009},
		{token: "legion-legion-legion-215-tester", lo: 1009, hi: 1010},
	}, []string{"legion-legion-legion-208-reviewer", "legion-legion-legion-208-planner", "legion-legion-legion-208-implementer"})
}

func TestAClaimsStopOfAClaimWithNoStartFencesEveryRowTheOutboxHandedOut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		sequence string
		handed   int64
	}{
		{name: "the outbox handed out its sequence's last value", sequence: "5000, true", handed: 5000},
		{name: "the outbox has not handed out its sequence's last value", sequence: "5000, false", handed: 4999},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, _ := convertedStore(t, conversionRun{seed: seedRows(
				`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
					('LEGION-212', 'LEGION-212', 'legion', 'a stopped worker over an empty outbox', 'implementing', 1,
						'in_progress', 'A', 1)`,
				`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
					launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
					stopped_at, last_start_row, retired_at_write_mark) values
					('legion-legion-legion-212-tester', 'legion', 'LEGION-212', 'LEGION-212', 'tester', 1, 7, 'ses-t', '',
						'retired', 0, 0, 0, 0, 1, 3, '2026-12-20T10:00:00Z', 4990, 100),
					('legion-legion-legion-212-reviewer', 'legion', 'LEGION-212', 'LEGION-212', 'reviewer', 1, 7, 'ses-r', '',
						'queued', 0, 0, 0, 0, 1, 3, null, 4980, 0)`,
				`select setval(pg_get_serial_sequence('outbox', 'id'), `+tc.sequence+`)`,
			)})
			if rows := oneRow(t, st, `select count(*)::text from outbox`); rows != "0" {
				t.Fatalf("the outbox holds %s rows after the conversion, want it empty, as the store left it", rows)
			}
			checkStopFences(t, st, []stopFence{
				{token: "legion-legion-legion-212-tester", lo: tc.handed, hi: nextOutboxRow(t, st)},
			}, []string{"legion-legion-legion-212-reviewer"})
		})
	}
}

func TestAConversionTranslatesEachBackstopWakeAClaimStillOwes(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a woken worker', 'implementing', 1, 'in_progress', 'A', 1),
			('LEGION-209', 'LEGION-209', 'legion', 'a worker with a newer start', 'implementing', 1, 'in_progress', 'B', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'idle', 0, 0, 0, 0, 1, 3),
			('legion-legion-legion-209-tester', 'legion', 'LEGION-209', 'LEGION-209', 'tester', 1, 7, 'ses-t', '',
				'idle', 0, 0, 0, 0, 1, 3)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, created_at) values
			(1001, 'supervise', 'LEGION-208',
				'{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"wakeKind":"backstop","wakeDetail":"idle"}',
				2, '2026-12-26T10:00:00Z', 'tried', '2026-12-26T09:00:00Z'),
			(1002, 'supervise', 'LEGION-209',
				'{"op":"start","tree":"LEGION-209","role":"tester","generation":1,"wakeKind":"backstop","wakeDetail":"idle"}',
				0, now(), '', now()),
			(1003, 'supervise', 'LEGION-209', '{"op":"start","tree":"LEGION-209","role":"tester","generation":1}',
				0, now(), '', now())`,
	)})

	translated := oneRow(t, st, `select payload::text || ' attempts ' || attempts::text || ' due ' ||
		to_char(next_at at time zone 'UTC', 'HH24:MI') || ' made ' || to_char(created_at at time zone 'UTC', 'HH24:MI')
		from outbox where id = 1001`)
	const want = `{"op": "start", "role": "tester", "tree": "LEGION-208", "generation": 1} attempts 2 due 10:00 made 09:00`
	if translated != want {
		t.Fatalf("the translated start = %s, want %s", translated, want)
	}
	if left := rowsOf(t, st, `select id::text from outbox where id = 1002`); len(left) != 0 {
		t.Fatalf("the wake of a claim that holds a newer start is still queued: %q", left)
	}
	archived := rowsOf(t, st, `select row_key || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 and relation = 'outbox' order by row_key`, conversion)
	if strings.Join(archived, "|") != "1002 superseded" {
		t.Fatalf("the archived wakes = %q, want only row 1002 superseded: the wake translated in its own row "+
			"stays owed", archived)
	}
}

func TestAConversionKeepsTheRowOfTheWakeStartARoleAReleaseStoppedStillOwes(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-400', 'LEGION-400', 'legion', 'a committed release with a wake', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by) values
			('legion-legion-legion-400-tester', 'legion', 'LEGION-400', 'LEGION-400', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released')`,
		`insert into issue_releases (project, issue, generation, boundary_row, started_row, role, first_row, last_row,
			kind, committed, suspended) values
			('legion', 'LEGION-400', 1, 900, 0, 'tester', 900, 905, 'idle', true, '{legion-legion-legion-400-tester}')`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, created_at) values
			(1050, 'supervise', 'LEGION-400',
				'{"op":"start","tree":"LEGION-400","role":"tester","generation":1,"wakeKind":"backstop","wakeDetail":"idle"}',
				2, '2026-12-26T10:00:00Z', 'tried', '2026-12-26T09:00:00Z')`,
	)})

	starts := rowsOf(t, st, `select id::text || ' attempts ' || attempts::text || ' ' || (payload ? 'wakeKind')::text
		from outbox where issue = 'LEGION-400' and kind = 'supervise' and payload->>'op' = 'start' order by id`)
	if want := "1050 attempts 2 false"; strings.Join(starts, "|") != want {
		t.Errorf("the starts of the stopped role = %q, want %q: its wake start, translated in its own row, and no second start",
			starts, want)
	}
	if owed := oneRow(t, st, `select coalesce(owed_start_row::text, 'none') from release_obligations
		where conversion_id = $1 and claim_token = 'legion-legion-legion-400-tester'`, conversion); owed != "1050" {
		t.Errorf("the release obligation owes start %s, want the wake's row 1050", owed)
	}
	if archived := rowsOf(t, st, `select row_key from upgrade_archived_rows where conversion_id = $1 and relation = 'outbox'`,
		conversion); len(archived) != 0 {
		t.Errorf("the conversion archived %q, want no start archived", archived)
	}
}

func TestAConversionOwesOneResumeStartToEachRoleAReleaseStopped(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-400', 'LEGION-400', 'legion', 'a committed release', 'implementing', 1, 'in_progress', 'A', 1),
			('LEGION-401', 'LEGION-401', 'legion', 'a release in flight', 'implementing', 1, 'in_progress', 'B', 1),
			('LEGION-402', 'LEGION-402', 'legion', 'a release whose role runs again', 'implementing', 1, 'in_progress', 'C', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by, locator) values
			('legion-legion-legion-400-tester', 'legion', 'LEGION-400', 'LEGION-400', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released', null),
			('legion-legion-legion-400-reviewer', 'legion', 'LEGION-400', 'LEGION-400', 'reviewer', 1, 7, 'ses-r', '',
				'idle', 0, 0, 0, 0, 1, 3, '', null),
			('legion-legion-legion-401-tester', 'legion', 'LEGION-401', 'LEGION-401', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released', null),
			('legion-legion-legion-402-tester', 'legion', 'LEGION-402', 'LEGION-402', 'tester', 1, 7, 'ses-w', '',
				'idle', 0, 0, 0, 0, 1, 3, '', '`+locatorOf("legion-legion-legion-402-tester", "4242:1")+`')`,
		`insert into issue_releases (project, issue, generation, boundary_row, started_row, role, first_row, last_row,
			kind, committed, suspended) values
			('legion', 'LEGION-400', 1, 900, 0, 'tester', 900, 905, 'idle', true, '{legion-legion-legion-400-tester}'),
			('legion', 'LEGION-401', 1, 1010, 0, 'tester', 1010, 1015, 'idle', false, '{legion-legion-legion-401-tester}'),
			('legion', 'LEGION-402', 1, 920, 0, 'tester', 920, 925, 'idle', true, '{legion-legion-legion-402-tester}')`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
			(1010, 'issue_release', 'LEGION-401', '{"tree":"LEGION-401","generation":1,"treeGeneration":1}', 0, now(), ''),
			(1011, 'supervise', 'LEGION-401', '{"op":"release","tree":"LEGION-401","role":"tester","generation":1}', 0, now(), '')`,
	)})

	owed := rowsOf(t, st, `select r.issue || ' ' || r.kind || ' ' || r.stage || ' ' || r.claim_token || ' ' ||
		case when r.owed_start_row is null then 'no start' else 'start ' ||
			(select o.payload->>'role' from outbox o where o.id = r.owed_start_row) end
		from release_obligations r where r.conversion_id = $1 order by r.issue`, conversion)
	want := []string{
		"LEGION-400 idle committed legion-legion-legion-400-tester start tester",
		"LEGION-401 idle uncommitted legion-legion-legion-401-tester start tester",
	}
	if strings.Join(owed, "|") != strings.Join(want, "|") {
		t.Fatalf("the release obligations = %q, want %q: a role the release no longer stops owes it nothing", owed, want)
	}
	if left := rowsOf(t, st, `select id::text from outbox where id in (1010, 1011) order by id`); len(left) != 0 {
		t.Fatalf("the rows of the release in flight are still queued: %q", left)
	}
	archived := rowsOf(t, st, `select row_key || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 and relation = 'outbox' order by row_key`, conversion)
	if strings.Join(archived, "|") != "1010 cancelled|1011 cancelled" {
		t.Fatalf("the archived rows of the cancelled release = %q, want rows 1010 and 1011 cancelled", archived)
	}
	starts := rowsOf(t, st, `select issue || ' ' || (payload->>'role') from outbox where kind = 'supervise'
		and payload->>'op' = 'start' and issue in ('LEGION-400', 'LEGION-402') order by issue`)
	if strings.Join(starts, ",") != "LEGION-400 tester" {
		t.Fatalf("the starts = %q, want one, for the role the committed release still stops, and none for the role "+
			"that runs again", starts)
	}
}

func TestAConversionOwesTheStartOfAnUnfiredBackstopAtItsDueTime(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-400', 'LEGION-400', 'legion', 'a committed release', 'implementing', 1, 'in_progress', 'A', 1),
			('LEGION-401', 'LEGION-401', 'legion', 'a release in flight', 'implementing', 1, 'in_progress', 'B', 1),
			('LEGION-402', 'LEGION-402', 'legion', 'a committed release whose role holds a start', 'implementing', 1,
				'in_progress', 'C', 1),
			('LEGION-403', 'LEGION-403', 'legion', 'a role that runs again', 'implementing', 1, 'in_progress', 'D', 1),
			('LEGION-404', 'LEGION-404', 'legion', 'a released role an operator then stopped', 'implementing', 1,
				'in_progress', 'E', 1),
			('LEGION-405', 'LEGION-405', 'legion', 'a released role an operator then suspended', 'implementing', 1,
				'in_progress', 'F', 1),
			('LEGION-406', 'LEGION-406', 'legion', 'two claims of one role a release stopped', 'implementing', 1,
				'in_progress', 'G', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by, locator) values
			('legion-legion-legion-400-tester', 'legion', 'LEGION-400', 'LEGION-400', 'tester', 1, 7, 'ses-a', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released', null),
			('legion-legion-legion-400-reviewer', 'legion', 'LEGION-400', 'LEGION-400', 'reviewer', 1, 7, 'ses-a', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released', null),
			('legion-legion-legion-401-tester', 'legion', 'LEGION-401', 'LEGION-401', 'tester', 1, 7, 'ses-b', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released', null),
			('legion-legion-legion-402-tester', 'legion', 'LEGION-402', 'LEGION-402', 'tester', 1, 7, 'ses-c', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released', null),
			('legion-legion-legion-403-tester', 'legion', 'LEGION-403', 'LEGION-403', 'tester', 1, 7, 'ses-d', '',
				'idle', 0, 0, 0, 0, 1, 3, '', '`+locatorOf("legion-legion-legion-403-tester", "4242:1")+`'),
			('legion-legion-legion-406-reviewer', 'legion', 'LEGION-406', 'LEGION-406', 'reviewer', 1, 7, 'ses-g', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released', null),
			('legion-legion-legion-406-alice', 'legion', 'LEGION-406', 'LEGION-406', 'reviewer', 1, 7, 'ses-h', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released', null)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by, stopped_at, last_start_row, retired_at_write_mark) values
			('legion-legion-legion-404-tester', 'legion', 'LEGION-404', 'LEGION-404', 'tester', 1, 7, 'ses-e', '',
				'retired', 0, 0, 0, 0, 1, 3, '', '2026-12-20T10:00:00Z', 900, 100),
			('legion-legion-legion-405-tester', 'legion', 'LEGION-405', 'LEGION-405', 'tester', 1, 7, 'ses-f', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z', 900, 0)`,
		`insert into issue_releases (project, issue, generation, boundary_row, started_row, role, first_row, last_row,
			kind, committed, suspended) values
			('legion', 'LEGION-400', 1, 900, 0, 'tester', 900, 905, 'idle', true,
				'{legion-legion-legion-400-tester,legion-legion-legion-400-reviewer}'),
			('legion', 'LEGION-401', 1, 910, 0, 'tester', 910, 915, 'idle', false, '{legion-legion-legion-401-tester}'),
			('legion', 'LEGION-402', 1, 920, 0, 'tester', 920, 925, 'idle', true, '{legion-legion-legion-402-tester}'),
			('legion', 'LEGION-404', 1, 930, 0, 'tester', 930, 935, 'idle', true, '{legion-legion-legion-404-tester}'),
			('legion', 'LEGION-405', 1, 940, 0, 'tester', 940, 945, 'idle', true, '{legion-legion-legion-405-tester}'),
			('legion', 'LEGION-406', 1, 950, 0, 'reviewer', 950, 955, 'idle', true,
				'{legion-legion-legion-406-reviewer,legion-legion-legion-406-alice}')`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
			(1020, 'supervise', 'LEGION-402', '{"op":"start","tree":"LEGION-402","role":"tester","generation":1}',
				0, '2026-12-26T10:00:00Z', '')`,
		`insert into pod_wake_backstops (project, issue, role, release_id, due_at, fired, claim, armed_at) values
			('legion', 'LEGION-400', 'tester', 0, '2030-01-01T10:00:00Z', false, '', '2026-12-20T09:00:00Z'),
			('legion', 'LEGION-400', 'reviewer', 0, '2030-01-09T10:00:00Z', false, '', '2026-12-20T09:00:00Z'),
			('legion', 'LEGION-401', 'tester', 0, '2030-01-02T10:00:00Z', false, 'legion-legion-legion-401-tester',
				'2026-12-20T09:00:00Z'),
			('legion', 'LEGION-402', 'tester', 0, '2030-01-03T10:00:00Z', false, '', '2026-12-20T09:00:00Z'),
			('legion', 'LEGION-403', 'tester', 0, '2030-01-04T10:00:00Z', false, '', '2026-12-20T09:00:00Z'),
			('legion', 'LEGION-404', 'tester', 0, '2030-01-05T10:00:00Z', false, 'legion-legion-legion-404-tester',
				'2026-12-20T09:00:00Z'),
			('legion', 'LEGION-405', 'tester', 0, '2030-01-06T10:00:00Z', false, 'legion-legion-legion-405-tester',
				'2026-12-20T09:00:00Z'),
			('legion', 'LEGION-406', 'reviewer', 0, '2030-01-07T10:00:00Z', false, 'legion-legion-legion-406-reviewer',
				'2026-12-20T09:00:00Z'),
			('legion', 'LEGION-406', 'reviewer', 0, '2030-01-08T10:00:00Z', false, 'legion-legion-legion-406-alice',
				'2026-12-20T09:00:00Z')`,
	)})

	starts := rowsOf(t, st, `select issue || ' ' || coalesce(payload->>'claim', payload->>'role') || ' due ' ||
		to_char(next_at at time zone 'UTC', 'YYYY-MM-DD HH24:MI')
		from outbox where kind = 'supervise' and payload->>'op' = 'start' and issue like 'LEGION-40%' order by 1`)
	want := []string{
		"LEGION-400 reviewer due 2030-01-09 10:00",
		"LEGION-400 tester due 2030-01-01 10:00",
		"LEGION-401 tester due 2030-01-02 10:00",
		"LEGION-402 tester due 2026-12-26 10:00",
		"LEGION-406 legion-legion-legion-406-alice due 2030-01-08 10:00",
		"LEGION-406 reviewer due 2030-01-07 10:00",
	}
	if strings.Join(starts, "|") != strings.Join(want, "|") {
		t.Errorf("the starts = %q, want %q: one owed resume start for each claim its release still stops, due when "+
			"that claim's own backstop was due, the start a role already held kept as it was, and none for a role "+
			"that runs again or that an operator stopped or suspended after the release", starts, want)
	}
	archived := rowsOf(t, st, `select (row_image->>'issue') || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 and relation = 'pod_wake_backstops' order by 1`, conversion)
	if want := []string{
		"LEGION-402 cancelled", "LEGION-403 cancelled", "LEGION-404 cancelled", "LEGION-405 cancelled",
	}; strings.Join(archived, "|") != strings.Join(want, "|") {
		t.Errorf("the archived backstops = %q, want %q", archived, want)
	}
	obligations := rowsOf(t, st, `select claim_token from release_obligations where conversion_id = $1 order by 1`, conversion)
	if want := []string{
		"legion-legion-legion-400-reviewer", "legion-legion-legion-400-tester", "legion-legion-legion-401-tester",
		"legion-legion-legion-402-tester", "legion-legion-legion-406-alice", "legion-legion-legion-406-reviewer",
	}; strings.Join(obligations, "|") != strings.Join(want, "|") {
		t.Errorf("the release obligations = %q, want %q: a release owes nothing to a claim an operator stopped or "+
			"suspended after it", obligations, want)
	}
	if owed := oneRow(t, st, `select to_char(o.next_at at time zone 'UTC', 'YYYY-MM-DD HH24:MI') from release_obligations r
		join outbox o on o.id = r.owed_start_row
		where r.conversion_id = $1 and r.claim_token = 'legion-legion-legion-400-tester'`, conversion); owed != "2030-01-01 10:00" {
		t.Errorf("the committed release owes a start due %s, want the backstop's due time", owed)
	}
}

func TestAConversionKeepsThePhaseTaskOfAHeldClaim(t *testing.T) {
	t.Parallel()
	const movedOn = `update upgrade_captured_rows set row_image = jsonb_set(row_image, '{delivery_id}', '"outbox:77"'::jsonb)
		where conversion_id = $1 and relation = 'pending_task_deliveries'`
	held := seedRows(
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation,
			served_entry, suspended_by, stopped_at) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z')`,
	)
	paused := seedRows(
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation,
			served_entry, suspended_by) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released')`,
		`insert into project_pauses (id, project, began_at, by_kind, by_session, reason)
			values (77, 'LEGION', '2026-12-20T08:00:00Z', 'operator', '', 'the operator paused it')`,
		`insert into project_pause_stops (id, pause_id, project, claim, issue, role, asked_at, ended_at, ended_as,
			launch_owed) values (501, 77, 'LEGION', 'legion-legion-legion-208-tester', 'LEGION-208', 'tester',
				'2026-12-20T08:01:00Z', '2026-12-20T08:02:00Z', 'stopped', false)`,
	)
	for _, tc := range []struct {
		name   string
		claim  []string
		doctor map[int][]string
		want   string
	}{
		{name: "a held claim whose captured delivery is still the current one", claim: held, want: "true"},
		{name: "a held claim that holds another delivery now", claim: held,
			doctor: map[int][]string{20261225235301: {movedOn}}, want: "false"},
		{name: "a paused claim whose captured delivery is still the current one", claim: paused, want: "true"},
		{name: "a paused claim that holds another delivery now", claim: paused,
			doctor: map[int][]string{20261225235301: {movedOn}}, want: "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			seed := append(seedRows(
				`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
					values ('LEGION-208', 'LEGION-208', 'legion', 'a stopped worker', 'implementing', 1, 'in_progress', 'A', 1)`,
			), tc.claim...)
			seed = append(seed, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation,
				queued_at, marked_by, interrupted)
				values ('legion-legion-legion-208-tester', 'outbox:42', 'Carry on.', 'implementing', 1, now(), '', false)`)
			st, _ := convertedStore(t, conversionRun{seed: seed, doctor: tc.doctor})
			if got := oneRow(t, st, `select end_kept_task::text from claims
				where token = 'legion-legion-legion-208-tester'`); got != tc.want {
				t.Fatalf("end_kept_task = %s, want %s: the old end kept the delivery only while it is the one captured", got, tc.want)
			}
		})
	}
}

func TestAConversionRefusesTwoCurrentDeliveriesOfOneAttempt(t *testing.T) {
	t.Parallel()
	st, _, err := conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'one attempt, two deliveries', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			stopped_at, last_start_row, retired_at_write_mark) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'idle', 0, 0, 0, 0, 1, 3, null, 0, 0),
			('legion-legion-legion-208-reviewer', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'idle', 0, 0, 0, 0, 1, 3, null, 0, 0),
			('legion-legion-legion-208-implementer', 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, 7, 'ses-i', '',
				'retired', 0, 0, 0, 0, 1, 3, '2026-12-20T10:00:00Z', 0, 100)`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at, marked_by,
			interrupted) values
			('legion-legion-legion-208-tester', 'outbox:42', 'Carry on.', 'implementing', 1, now(), '', false),
			('legion-legion-legion-208-reviewer', 'outbox:42', 'Carry on.', 'implementing', 1, now(), '', false)`,
		`select setval(pg_get_serial_sequence('outbox', 'id'), 2000, true)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
			(3000, 'controller_notice', 'LEGION-208', '{"kind":"tick","body":"y"}', 0, now(), '')`,
	)}.convert(t)
	if err == nil || !strings.Contains(err.Error(), "two current deliveries claim one attempt") {
		t.Fatalf("the conversion ended %v, want a refusal naming the two deliveries of one attempt", err)
	}
	if !strings.Contains(err.Error(), "outbox:42") {
		t.Fatalf("the refusal = %v, want the delivery named", err)
	}
	if next := nextOutboxRow(t, st); next != 2001 {
		t.Fatalf("the next outbox row id after the refused conversion = %d, want 2001: the stopped claim's fence moved "+
			"the outbox ids past row 3000 only inside the conversion, which wrote nothing", next)
	}
}

func TestAPauseOpenedBeforeTheUpgradeLeavesTheControllerRunning(t *testing.T) {
	t.Parallel()
	st, _ := convertedStore(t, conversionRun{seed: seedRows(
		`insert into project_pauses (project, began_at, by_kind, by_session, reason)
			values ('LEGION', '2026-12-20T08:00:00Z', 'operator', '', 'the operator paused it')`,
	)})
	if got := oneRow(t, st, `select holds_controller::text from project_pauses`); got != "false" {
		t.Fatalf("a pause the old daemon opened holds the controller: %s", got)
	}
	if got := oneRow(t, st, `select count(*)::text from schema_version where version = $1`,
		upgradeRepairVersion); got != "1" {
		t.Fatalf("the repair migration is recorded %s times, want once", got)
	}
}

func TestThePauseScopeBackfillHoldsTheControllerWhereAStopNamesIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	if _, err := st.migrate(ctx, migrationsThrough(t, upgradeRepairVersion-1)); err != nil {
		t.Fatalf("migrate the store to the version before the repair migration: %v", err)
	}
	execAll(t, st,
		`insert into project_pauses (project, began_at, by_kind, by_session, reason)
			values ('LEGION', now(), 'operator', '', 'the operator paused it')`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('legion-legion-controller', 'legion', '', '', 'controller', 1, 0, 'ses-c', '', 'idle', 0, 0, 0, 0)`,
		`insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at)
			select id, 'LEGION', 'legion-legion-controller', '', 'controller', now() from project_pauses`,
	)
	applyVersion(t, st, upgradeRepairVersion)

	if got := oneRow(t, st, `select holds_controller::text from project_pauses`); got != "true" {
		t.Fatalf("a pause whose stop names the controller reads %s, want true: the backfill can tell the two apart", got)
	}
}

func TestAConversionLeavesTheWorkspaceCheckItKeepsDecodable(t *testing.T) {
	t.Parallel()
	st, _ := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a closing pod', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
			(1001, 'issue_bundle', 'LEGION-208',
				'{"tree":"LEGION-208","generation":1,"treeGeneration":1,"close":true,"launcher":true,"allHeads":true}',
				0, now(), '')`,
	)})

	payload := oneRow(t, st, `select payload::text from outbox where id = 1001`)
	if strings.Contains(payload, "allHeads") {
		t.Fatalf("the kept workspace check = %s, want no allHeads member: this build's record.IssueWorkspaceCheck "+
			"has none and its decoder refuses an unknown one", payload)
	}
	row := record.OutboxRow{ID: 1001, Kind: record.OutboxKindIssueBundle, Issue: "LEGION-208",
		Payload: json.RawMessage(payload)}
	if _, err := record.DecodeOutboxPayload(row); err != nil {
		t.Fatalf("the kept workspace check does not decode: %v", err)
	}
	refused := row
	refused.Payload = json.RawMessage(strings.Replace(payload, "{", `{"allHeads": true, `, 1))
	if _, err := record.DecodeOutboxPayload(refused); err == nil {
		t.Fatal("a workspace check carrying allHeads decodes, so this check could not fail: the restore must not write it back")
	}
}

func TestAConversionRecordsEachTaskWhoseSavedStartWaitedForItsJoin(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-500', 'LEGION-500', 'legion', 'a task waiting for its join', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-500', 1, 1, 'owner', 'artifact-500', 'architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, hold_reason,
			running_kind, position, pass, step_wait, step_wait_since, join_attempt) values
			('LEGION-500', 1, 'a', 1, 'Build it.', '{}', 'running', '', 'step', 2, 1, 'join', now(), 1),
			('LEGION-500', 1, 'b', 1, 'Test it.', '{a}', 'running', '', 'step', 3, 1, '', null, 0)`,
		`insert into plan_steps (issue, generation, task, position, role, type) values
			('LEGION-500', 1, 'a', 2, 'implementer', 'build'), ('LEGION-500', 1, 'b', 3, 'tester', 'test')`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
			(1001, 'task_branch', 'LEGION-500', '{"task":"a","generation":1,"attempt":1}', 0, now(), ''),
			(1002, 'task_branch', 'LEGION-500', '{"task":"b","generation":1,"attempt":0}', 0, now(), '')`,
	)})

	waiting := rowsOf(t, st, `select issue || ' ' || task || ' row ' || archived_row::text
		from upgrade_join_wait_tasks where conversion_id = $1 order by task`, conversion)
	if strings.Join(waiting, "|") != "LEGION-500 a row 1001" {
		t.Fatalf("the join-waiting tasks = %q, want only task a, with its archived row", waiting)
	}
}

func TestAConversionRecordsEachEffectTheOldExecutorMayHaveSent(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a leased end of session', 'implementing', 1, 'in_progress', 'A', 1),
			('LEGION-209', 'LEGION-209', 'legion', 'a leased wake the conversion supersedes', 'implementing', 1,
				'in_progress', 'B', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by, locator) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'operator',
				'`+locatorOf("legion-legion-legion-208-tester", "4242:1")+`'),
			('legion-legion-legion-208-reviewer', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'launch_uncertain', 0, 0, 0, 0, 1, 3, '',
				'`+locatorOf("legion-legion-legion-208-reviewer", "4343:2")+`'),
			('legion-legion-legion-208-implementer', 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, 7, 'ses-i', '',
				'working', 0, 0, 0, 0, 1, 3, '',
				'`+locatorOf("legion-legion-legion-208-implementer", "4545:3")+`'),
			('legion-legion-legion-209-tester', 'legion', 'LEGION-209', 'LEGION-209', 'tester', 1, 7, 'ses-w', '',
				'idle', 0, 0, 0, 0, 1, 3, '',
				'`+locatorOf("legion-legion-legion-209-tester", "5656:4")+`')`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until) values
			(1001, 'supervise', 'LEGION-208', '{"op":"suspend","tree":"LEGION-208","role":"tester","generation":1}',
				1, now(), '', 'lease-1', '2026-12-26T12:00:00Z'),
			(1002, 'supervise', 'LEGION-208', '{"op":"suspend","tree":"LEGION-208","role":"reviewer","generation":1}',
				0, now(), '', '', null),
			(1003, 'supervise', 'LEGION-208', '{"op":"suspend","tree":"LEGION-208","role":"implementer","generation":1}',
				1, now(), '', 'lease-3', '2026-12-26T12:00:00Z'),
			(1004, 'supervise', 'LEGION-209',
				'{"op":"start","tree":"LEGION-209","role":"tester","generation":1,"wakeKind":"backstop","wakeDetail":"idle"}',
				1, now(), '', 'lease-w', '2026-12-26T12:00:00Z'),
			(1005, 'supervise', 'LEGION-209', '{"op":"start","tree":"LEGION-209","role":"tester","generation":1}',
				0, now(), '', '', null)`,
	)})

	effects := rowsOf(t, st, `select operation || ' ' || claim_token || ' ' || incarnation || ' ' ||
		coalesce(outbox_row::text, 'no row') || ' ' || coalesce(lease_token, '')
		from effect_reconciliations where conversion_id = $1 order by operation, claim_token`, conversion)
	want := []string{
		"launch_uncertain legion-legion-legion-208-reviewer 4343:2 no row ",
		"supervise_start legion-legion-legion-209-tester 5656:4 1004 lease-w",
		"suspend legion-legion-legion-208-implementer 4545:3 1003 lease-3",
		"suspend legion-legion-legion-208-tester 4242:1 1001 lease-1",
	}
	if strings.Join(effects, "|") != strings.Join(want, "|") {
		t.Errorf("the effect records = %q, want %q: each names the claim and the incarnation its reconciler asks the "+
			"runtime about, and an unleased end of session needs no reconciliation", effects, want)
	}
	locators, err := json.Marshal(map[string]string{
		"legion-legion-legion-208-tester":      locatorOf("legion-legion-legion-208-tester", "4242:1"),
		"legion-legion-legion-208-reviewer":    locatorOf("legion-legion-legion-208-reviewer", "4343:2"),
		"legion-legion-legion-208-implementer": locatorOf("legion-legion-legion-208-implementer", "4545:3"),
		"legion-legion-legion-209-tester":      locatorOf("legion-legion-legion-209-tester", "5656:4"),
	})
	if err != nil {
		t.Fatal(err)
	}
	carried := rowsOf(t, st, `select r.operation || ' ' || r.claim_token || ' ' ||
			coalesce((r.locator = l.locator::jsonb)::text, 'no locator')
		from effect_reconciliations r left join jsonb_each_text($2::jsonb) l (token, locator) on l.token = r.claim_token
		where r.conversion_id = $1 order by r.operation, r.claim_token`, conversion, string(locators))
	wantCarried := []string{
		"launch_uncertain legion-legion-legion-208-reviewer true",
		"supervise_start legion-legion-legion-209-tester true",
		"suspend legion-legion-legion-208-implementer true",
		"suspend legion-legion-legion-208-tester true",
	}
	if strings.Join(carried, "|") != strings.Join(wantCarried, "|") {
		t.Fatalf("the locators the effect records carry = %q, want %q: the reconciler probes the runtime with the "+
			"locator, and an incarnation alone names no process to probe", carried, wantCarried)
	}
}

func TestAConversionListsEachControllerNoticeItDoesNotDeliver(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a tree with provider errors', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
			(1001, 'controller_notice', 'LEGION-208', '{"kind":"provider-errors","issue":"LEGION-208","body":"x"}', 0, now(), ''),
			(1002, 'controller_notice', 'LEGION-208', '{"kind":"tick","body":"y"}', 0, now(), '')`,
	)})

	listed := rowsOf(t, st, `select row_key || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 and relation = 'outbox' order by row_key`, conversion)
	if strings.Join(listed, "|") != "1001 not_delivered" {
		t.Fatalf("the notices the conversion lists = %q, want row 1001 as not delivered", listed)
	}
	if left := oneRow(t, st, `select count(*)::text from outbox where id = 1002`); left != "1" {
		t.Fatalf("the controller's other notice is gone: %s rows left", left)
	}
}

func TestAConversionWritesTheConfiguredProjectKeyOnEveryRecordItRepairs(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('ACME-7', 'ACME-7', 'legion', 'a tree of another key', 'implementing', 1, 'in_progress', 'A', 1),
			('ACME-8', 'ACME-7', 'legion', 'a child under release', 'implementing', 1, 'in_progress', 'B', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by, stopped_at, locator, last_start_row, retired_at_write_mark) values
			('legion-legion-acme-7-tester', 'legion', 'ACME-7', 'ACME-7', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z', null, 0, 0),
			('legion-legion-acme-7-reviewer', 'legion', 'ACME-7', 'ACME-7', 'reviewer', 1, 7, 'ses-r', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'controller', '2026-12-20T11:00:00Z', null, 0, 0),
			('legion-legion-acme-7-planner', 'legion', 'ACME-7', 'ACME-7', 'planner', 1, 7, 'ses-p', '',
				'launch_uncertain', 0, 0, 0, 0, 1, 3, '', null,
				'`+locatorOf("legion-legion-acme-7-planner", "4242:1")+`', 0, 0),
			('legion-legion-acme-7-merger', 'legion', 'ACME-7', 'ACME-7', 'merger', 1, 7, 'ses-m', '',
				'retired', 0, 0, 0, 0, 1, 3, '', '2026-12-20T12:00:00Z', null, 900, 100),
			('legion-legion-acme-8-tester', 'legion', 'ACME-7', 'ACME-8', 'tester', 1, 7, 'ses-8', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released', null, null, 0, 0)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until,
			write_mark) values
			(1001, 'supervise', 'ACME-7', '{"op":"start","tree":"ACME-7","role":"merger","generation":1}',
				0, now(), '', 'lease-s', '2026-12-26T12:00:00Z', 90),
			(1002, 'supervise', 'ACME-7', '{"op":"suspend","tree":"ACME-7","role":"reviewer","generation":1}',
				0, now(), '', 'lease-r', '2026-12-26T12:00:00Z', 0),
			(1009, 'issue_bundle', 'ACME-8', '{"tree":"ACME-7","generation":1,"treeGeneration":1,"role":"tester"}',
				0, now(), '', 'lease-b', '2026-12-26T12:00:00Z', 0),
			(1010, 'issue_release', 'ACME-8', '{"tree":"ACME-7","generation":1,"treeGeneration":1,"podUid":"pod-9"}',
				0, now(), '', 'lease-t', '2026-12-26T12:00:00Z', 0)`,
		`insert into issue_releases (project, issue, generation, first_row, boundary_row, last_row, started_row, role,
			kind, committed, suspended) values
			('legion', 'ACME-8', 1, 1009, 1010, 1010, 0, 'tester', 'idle', false, '{legion-legion-acme-8-tester}')`,
		`insert into project_releases (project, started_at, bound_at)
			values ('legion', '2026-12-20T05:00:00Z', '2026-12-20T05:30:00Z')`,
	)})

	written := rowsOf(t, st, `select r.record || ' ' || r.project from (
			select 'claim hold of ' || token as record, project from claim_holds where conversion_id = $1
			union all
			select 'release obligation ' || kind || ' of ' || coalesce(nullif(issue, ''), 'the project'), project
				from release_obligations where conversion_id = $1
			union all
			select 'effect ' || operation, project from effect_reconciliations where conversion_id = $1) r
		order by r.record collate "C"`, conversion)
	want := []string{
		"claim hold of legion-legion-acme-7-reviewer " + restoreProject,
		"claim hold of legion-legion-acme-7-tester " + restoreProject,
		"effect launch_uncertain " + restoreProject,
		"effect release_teardown " + restoreProject,
		"effect supervise_start " + restoreProject,
		"effect suspend " + restoreProject,
		"effect workspace_removal " + restoreProject,
		"release obligation idle of ACME-8 " + restoreProject,
	}
	if strings.Join(written, "|") != strings.Join(want, "|") {
		t.Fatalf("the records the repair wrote = %q, want %q: every one names the project the daemon is configured "+
			"with, which the gates match on, and a project release, which the store keeps, owes no record", written, want)
	}
	sources := oneRow(t, st, `select (select string_agg(distinct project, ',' order by project) from claims) || ' ' ||
		(select string_agg(distinct split_part(issue, '-', 1), ',' order by split_part(issue, '-', 1))
			from effect_reconciliations where conversion_id = $1 and issue <> '')`, conversion)
	if sources != "legion ACME" {
		t.Fatalf("the values the records could have been copied from = %q, want %q: the claims hold the lowercase "+
			"token and the records name another key's issues, so neither reads as the configured project", sources,
			"legion ACME")
	}
}

func TestAConversionCarriesTheReleasesTreeIntoItsTeardownRecord(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('ACME-7', 'ACME-7', 'legion', 'a tree', 'implementing', 1, 'in_progress', 'A', 1),
			('ACME-8', 'ACME-7', 'legion', 'a child the release tears down', 'implementing', 1, 'in_progress', 'B', 1)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until) values
			(1010, 'issue_release', 'ACME-8', '{"tree":"ACME-7","generation":1,"treeGeneration":1,"podUid":"pod-9"}',
				0, now(), '', 'lease-t', '2026-12-26T12:00:00Z')`,
	)})

	teardown := oneRow(t, st, `select coalesce(payload->>'tree', '<none>') || ' ' || issue || ' ' || pod_uid
		from effect_reconciliations where conversion_id = $1 and operation = 'release_teardown'`, conversion)
	if teardown != "ACME-7 ACME-8 pod-9" {
		t.Fatalf("the teardown record reads %q, want %q: its reconciler reads the tree from the payload, and the "+
			"issue key names another tree", teardown, "ACME-7 ACME-8 pod-9")
	}
}

func TestAConversionRecordsTheTeardownOfOnlyAReleaseThatMayHaveSentIt(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-401', 'LEGION-401', 'legion', 'a release with nothing in flight, released before', 'implementing', 1,
				'in_progress', 'A', 1),
			('LEGION-402', 'LEGION-402', 'legion', 'a release with its receipt', 'implementing', 1, 'in_progress', 'B', 1),
			('LEGION-403', 'LEGION-403', 'legion', 'a release with a leased teardown', 'implementing', 1, 'in_progress', 'C', 1),
			('LEGION-404', 'LEGION-404', 'legion', 'a release with nothing in flight', 'implementing', 1, 'in_progress', 'D', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, locator)
			values ('legion-legion-legion-401-tester', 'legion', 'LEGION-401', 'LEGION-401', 'tester', 1, 7, 'ses-t', '',
				'idle', 0, 0, 0, 0, 1, 3, '`+locatorOf("legion-legion-legion-401-tester", "4242:1")+`')`,
		`insert into issue_releases (id, project, issue, generation, boundary_row, started_row, role, first_row, last_row,
			kind, committed, suspended) overriding system value values
			(71, 'legion', 'LEGION-401', 1, 1010, 0, 'tester', 1010, 1010, 'idle', false, '{}'),
			(72, 'legion', 'LEGION-402', 1, 1020, 0, 'tester', 1020, 1020, 'idle', false, '{}'),
			(73, 'legion', 'LEGION-403', 1, 1030, 0, 'tester', 1030, 1030, 'idle', true, '{}'),
			(74, 'legion', 'LEGION-404', 1, 1040, 0, 'tester', 1040, 1040, 'idle', false, '{}')`,
		`insert into pod_releases (project, issue, generation, roles, at, issue_release_id) values
			('legion', 'LEGION-401', 1, 'tester', '2026-12-01T08:00:00Z', 69),
			('legion', 'LEGION-402', 1, 'tester', '2026-12-20T08:00:00Z', 72)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until) values
			(1010, 'issue_release', 'LEGION-401', '{"tree":"LEGION-401","generation":1,"treeGeneration":1,"podUid":"pod-B"}',
				0, now(), '', '', null),
			(1020, 'issue_release', 'LEGION-402', '{"tree":"LEGION-402","generation":1,"treeGeneration":1,"podUid":"pod-C"}',
				0, now(), '', '', null),
			(1030, 'issue_release', 'LEGION-403', '{"tree":"LEGION-403","generation":1,"treeGeneration":1,"podUid":"pod-D"}',
				0, now(), '', 'lease-t', '2026-12-26T12:00:00Z'),
			(1040, 'issue_release', 'LEGION-404', '{"tree":"LEGION-404","generation":1,"treeGeneration":1,"podUid":"pod-E"}',
				0, now(), '', '', null)`,
	)})

	teardowns := rowsOf(t, st, `select issue || ' ' || pod_uid || ' release ' || coalesce(release_id::text, 'none')
		from effect_reconciliations where conversion_id = $1 and operation = 'release_teardown' order by issue`, conversion)
	want := []string{"LEGION-402 pod-C release 72", "LEGION-403 pod-D release 73"}
	if strings.Join(teardowns, "|") != strings.Join(want, "|") {
		t.Errorf("the teardown records = %q, want %q: only a release whose own receipt stands or whose teardown row holds "+
			"a lease may have deleted its pod, and an earlier release of the issue is not this release", teardowns, want)
	}
}

func TestAConversionCapturesEachPauseStopBeforeItOwesItsLaunch(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a paused tree', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released'),
			('legion-legion-legion-208-reviewer', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released')`,
		`insert into project_pauses (id, project, began_at, by_kind, by_session, reason)
			values (77, 'LEGION', '2026-12-20T08:00:00Z', 'operator', '', 'the operator paused it')`,
		`insert into project_pause_stops (id, pause_id, project, claim, issue, role, asked_at, ended_at, ended_as,
			launch_owed) values
			(501, 77, 'LEGION', 'legion-legion-legion-208-tester', 'LEGION-208', 'tester',
				'2026-12-20T08:01:00Z', '2026-12-20T08:02:00Z', 'stopped', false),
			(502, 77, 'LEGION', 'legion-legion-legion-208-reviewer', 'LEGION-208', 'reviewer',
				'2026-12-20T08:01:00Z', '2026-12-20T08:03:00Z', 'taken_over', false)`,
	)})

	captured := rowsOf(t, st, `select version::text || ' ' || statement || ' ' || relation || ' ' || row_key || ' ' ||
		(row_image->>'launch_owed') || ' ' || (row_image->>'claim') || ' ' || (row_image->>'ended_as')
		from upgrade_captured_rows where conversion_id = $1 and relation = 'project_pause_stops'
		order by row_key`, conversion)
	want := []string{fmt.Sprintf(
		"%d repair:pause-stops project_pause_stops 501 false legion-legion-legion-208-tester stopped",
		upgradeRepairVersion)}
	if strings.Join(captured, "|") != strings.Join(want, "|") {
		t.Fatalf("the captured pause stops = %q, want %q: the row the repair is about to owe a launch, as it "+
			"stood, and no row the repair leaves alone", captured, want)
	}
	whole := oneRow(t, st, `select ((k.row_image || jsonb_build_object('launch_owed', true)) = to_jsonb(s))::text
		from upgrade_captured_rows k join project_pause_stops s on s.id = k.row_key::bigint
		where k.conversion_id = $1 and k.relation = 'project_pause_stops'`, conversion)
	if whole != "true" {
		t.Fatalf("the captured image with launch_owed owed again equals the repaired row: %s, want true: the "+
			"downgrade puts the row back from this image alone", whole)
	}
	owed := rowsOf(t, st, `select id::text || ' ' || launch_owed::text from project_pause_stops order by id`)
	if strings.Join(owed, "|") != "501 true|502 false" {
		t.Fatalf("the pause stops after the conversion = %q, want the stopped claim's launch owed and the "+
			"taken-over claim's untouched", owed)
	}
}

func TestAConversionRecordsEachLeasedRoleStopTheOldExecutorMayHaveSent(t *testing.T) {
	t.Parallel()
	st, conversion := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a release that stops two roles', 'implementing', 1,
				'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			locator) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'idle', 0, 0, 0, 0, 1, 3, '`+locatorOf("legion-legion-legion-208-tester", "4242:1")+`'),
			('legion-legion-legion-208-reviewer', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'idle', 0, 0, 0, 0, 1, 3, '`+locatorOf("legion-legion-legion-208-reviewer", "4343:2")+`')`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until) values
			(1001, 'supervise', 'LEGION-208', '{"op":"release","tree":"LEGION-208","role":"tester","generation":1}',
				2, '2026-12-26T10:00:00Z', 'tried', 'lease-1001', '2026-12-26T12:00:00Z'),
			(1002, 'supervise', 'LEGION-208', '{"op":"release","tree":"LEGION-208","role":"reviewer","generation":1}',
				0, '2026-12-26T11:00:00Z', '', '', null)`,
	)})

	stopped := rowsOf(t, st, `select operation || ' ' || project || ' ' || issue || ' ' || claim_token || ' ' ||
		incarnation || ' ' || coalesce(outbox_row::text, 'no row') || ' ' || coalesce(nullif(lease_token, ''), 'no lease') ||
		' ' || coalesce(to_char(lease_until at time zone 'UTC', 'HH24:MI'), 'no lease') || ' attempts ' ||
		coalesce(attempts::text, 'none') || ' due ' || coalesce(to_char(next_at at time zone 'UTC', 'HH24:MI'), 'never') ||
		' ' || (payload->>'op') || ' ' || state
		from effect_reconciliations where conversion_id = $1 order by claim_token`, conversion)
	want := []string{"suspend " + restoreProject + " LEGION-208 legion-legion-legion-208-tester 4242:1 1001 lease-1001 12:00 " +
		"attempts 2 due 10:00 release pending"}
	if strings.Join(stopped, "|") != strings.Join(want, "|") {
		t.Fatalf("the records of the role stops = %q, want %q: the leased stop may have reached the runtime, and "+
			"the unleased one was never taken", stopped, want)
	}
	archived := rowsOf(t, st, `select row_key || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 and relation = 'outbox' order by row_key`, conversion)
	if strings.Join(archived, "|") != "1001 cancelled|1002 cancelled" {
		t.Fatalf("the archived role stops = %q, want both rows kept as the file removed them", archived)
	}
	if left := rowsOf(t, st, `select id::text from outbox where id in (1001, 1002)`); len(left) != 0 {
		t.Fatalf("a role stop this build has no kind for is still queued: %q", left)
	}
}
