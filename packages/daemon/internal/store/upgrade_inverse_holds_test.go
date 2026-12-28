package store

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const claimsStopToken = "legion-legion-legion-620-tester"

var claimsStopSeed = []string{
	`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-620', 'LEGION-620', 'legion', 'a claims stop', 'implementing', 1, 'in_progress', 'A', 1)`,
	`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state, launch_failures,
		prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, stopped_at, last_start_row, retired_at_write_mark)
		values ('` + claimsStopToken + `', 'legion', 'LEGION-620', 'LEGION-620', 'tester', 1, 7, 'ses-s', '', 'retired',
			0, 0, 0, 0, 1, 3, '2026-12-20T12:00:00Z', 900, 100)`,
	`select setval('outbox_write_mark_seq', 120)`,
	`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, write_mark) values
		(2101, 'supervise', 'LEGION-620', '{"op":"start","tree":"LEGION-620","role":"tester","generation":1}', 0, now(), '', 90),
		(2102, 'supervise', 'LEGION-620', '{"op":"start","tree":"LEGION-620","role":"tester","generation":1}', 0, now(), '', 110)`,
}

const (
	stoppedClaimRead = `select state || ' ' || retired_at_write_mark::text || ' ' ||
		coalesce(to_char(stopped_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI'), '-') || ' ' || coalesce(locator->>'incarnation', '-')
		from claims where token = '` + claimsStopToken + `'`
	startsPastTheStop = `select coalesce(string_agg(o.id::text, ',' order by o.id), 'none') from outbox o, claims c
		where c.token = '` + claimsStopToken + `' and o.issue = c.issue and o.kind = 'supervise' and o.payload->>'op' = 'start'
			and o.write_mark > c.retired_at_write_mark`
)

// A claims stop is no hold: the conversion holds no stopped claim, and the downgrade puts a stopped
// claim back retired, with its mark and stopped_at from the capture, while no start of it has run
// since. The start written after the stop stays queued above that mark, so 6ca8f1c4 runs it once,
// as it read on the 6ca8f1c4 store. A claim whose later start ran keeps that run: working with its
// incarnation, or queued once its session ended, where the way back of 20261225235304 would retire
// it again.
func TestTheDowngradePutsAClaimsStopBackWhileNoLaterStartHasRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		ran           []string
		claim         string
	}{
		{name: "the later start is still queued", project: "INVSTOPQUEUED"},
		{name: "the later start ran and its session runs", project: "INVSTOPRAN", ran: []string{`delete from outbox where id = 2102`,
			`update claims set state = 'working', locator = '` + locatorOf(claimsStopToken, "7777:1") + `', last_start_row = 2102
				where token = '` + claimsStopToken + `'`}, claim: "working 0 - 7777:1"},
		{name: "the later start ran and its session ended", project: "INVSTOPENDED", ran: []string{`delete from outbox where id = 2102`,
			`update claims set last_start_row = 2102 where token = '` + claimsStopToken + `'`}, claim: "queued 0 - -"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			old, dsn := sOldStore(t)
			execAll(t, old, claimsStopSeed...)
			claim, starts := cmp.Or(row.claim, readFact(t, old, stoppedClaimRead)), readFact(t, old, startsPastTheStop)
			if err := convertAtBoot(testwait.Context(t), t, dsn, row.project); err != nil {
				t.Fatalf("convert the 6ca8f1c4 store: %v", err)
			}
			if got := oneRow(t, old, `select count(*)::text from claim_holds where token = $1`, claimsStopToken); got != "0" {
				t.Fatalf("the conversion holds the stopped claim with %s holds, want none: a claims stop is no hold", got)
			}
			if got := readFact(t, old, stoppedClaimRead); got == claim {
				t.Fatalf("the converted store reads the stopped claim as %q, the reading the downgrade must make, so this check cannot fail", got)
			}
			execAll(t, old, row.ran...)

			result := downgradeOf(t, old, row.project)

			if result.Status != Downgraded {
				t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
			}
			if got := readFact(t, old, stoppedClaimRead); got != claim {
				t.Errorf("after the downgrade the stopped claim reads %q, want %q", got, claim)
			}
			if row.ran == nil {
				if got := readFact(t, old, startsPastTheStop); got != starts || starts != "2102" {
					t.Errorf("after the downgrade the starts 6ca8f1c4 admits past the stop read %q, want %q as on the 6ca8f1c4 store", got, starts)
				}
			}
		})
	}
}

// A claims stop stays a mark through a conversion, the downgrade to 6ca8f1c4 and a conversion
// again: neither conversion holds the stopped claim, and each fences its launches at a nonzero
// stopped start row. Its control is the same claim suspended by an operator instead, which each
// conversion holds.
func TestAClaimsStopStaysAMarkThroughTheDowngradeAndAnUpgradeAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		edit          []string
	}{
		{name: "a claims stop", project: "INVSTOPAGAIN"},
		{name: "control: an operator's suspension", project: "INVSTOPHELD", edit: []string{`update claims set state = 'suspended',
			suspended_by = 'operator', retired_at_write_mark = 0 where token = '` + claimsStopToken + `'`,
			`delete from outbox where issue = 'LEGION-620'`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			old, dsn := sOldStore(t)
			execAll(t, old, claimsStopSeed...)
			execAll(t, old, row.edit...)
			const mark = `select (select count(*) from claim_holds where token = $1)::text || ' held, fenced ' ||
				(select (stopped_start_row > 0)::text from claims where token = $1)`
			for round, step := range []string{"the conversion", "the conversion again"} {
				if round > 0 {
					if result := downgradeOf(t, old, row.project); result.Status != Downgraded {
						t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
					}
					if err := oldBootEpoch(t, old, row.project); err != nil {
						t.Fatalf("the 6ca8f1c4 daemon's epoch after the downgrade: %v", err)
					}
				}
				if err := convertAtBoot(testwait.Context(t), t, dsn, row.project); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				got := oneRow(t, old, mark, claimsStopToken)
				if stop := row.edit == nil; stop != (got == "0 held, fenced true") {
					t.Errorf("after %s the claim reads %q, want 0 holds and a fence exactly for the claims stop", step, got)
				}
				if row.edit != nil && !strings.HasPrefix(got, "1 held") {
					t.Errorf("after %s the suspended claim reads %q, want it held once", step, got)
				}
			}
		})
	}
}

const (
	heldByOperator        = "legion-legion-legion-701-tester"
	heldByController      = "legion-legion-legion-701-reviewer"
	resumedFromOperator   = "legion-legion-legion-702-tester"
	resumedFromController = "legion-legion-legion-702-reviewer"
)

var holdScopeSeed = []string{
	`insert into issues (key, tree, project, title, phase, held_from, hold_reason, generation, status, rank, last_dispatch_seq) values
		('LEGION-701', 'LEGION-701', 'legion', 'two held claims', 'implementing', null, null, 1, 'in_progress', 'A', 1),
		('LEGION-702', 'LEGION-702', 'legion', 'two resumed claims', 'implementing', null, null, 1, 'in_progress', 'B', 1),
		('LEGION-704', 'LEGION-704', 'legion', 'a held task', 'held', 'implementing', null, 1, 'in_progress', 'C', 1),
		('LEGION-705', 'LEGION-705', 'legion', 'held at its own phase', 'held', 'implementing', 'escalated', 1, 'in_progress', 'D', 1),
		('LEGION-706', 'LEGION-706', 'legion', 'a released task', 'held', 'implementing', null, 1, 'in_progress', 'E', 1),
		('LEGION-707', 'LEGION-707', 'legion', 'released at its own phase', 'held', 'implementing', 'escalated', 1, 'in_progress', 'F', 1)`,
	`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		select key, 1, 1, 'owner', 'artifact-' || key, 'architect', now() from issues where phase = 'held'`,
	`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, hold_reason, running_kind, position, pass)
		values ('LEGION-704', 1, 'a', 1, 'Build it.', '{}', 'held', '', 'step', 1, 1),
			('LEGION-704', 1, 'b', 1, 'Test it.', '{a}', 'running', '', 'step', 1, 1),
			('LEGION-705', 1, 'c', 1, 'Build it.', '{}', 'running', '', 'step', 1, 1),
			('LEGION-706', 1, 'd', 1, 'Build it.', '{}', 'held', '', 'step', 1, 1),
			('LEGION-707', 1, 'e', 1, 'Build it.', '{}', 'running', '', 'step', 1, 1)`,
	`insert into plan_steps (issue, generation, task, position, role, type) values
		('LEGION-704', 1, 'a', 1, 'implementer', 'implementation'), ('LEGION-704', 1, 'b', 1, 'tester', 'test'),
		('LEGION-705', 1, 'c', 1, 'implementer', 'implementation'), ('LEGION-706', 1, 'd', 1, 'implementer', 'implementation'),
		('LEGION-707', 1, 'e', 1, 'implementer', 'implementation')`,
	`insert into issue_holds (issue, held_at) select key, '2026-12-21T09:00:00Z' from issues where phase = 'held'`,
	`insert into root_asks (issue, ask, kind, open, seq, waiting_on, waiting_on_seq) values
		('LEGION-705', 'ask-705', 'question', true, 4, 'human', 4), ('LEGION-707', 'ask-707', 'question', true, 4, 'human', 4)`,
	`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state, launch_failures,
		prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, suspended_by, stopped_at) values
		('` + heldByOperator + `', 'legion', 'LEGION-701', 'LEGION-701', 'tester', 1, 7, 'ses-a', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z'),
		('` + heldByController + `', 'legion', 'LEGION-701', 'LEGION-701', 'reviewer', 1, 7, 'ses-b', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'controller', '2026-12-20T11:00:00Z'),
		('` + resumedFromOperator + `', 'legion', 'LEGION-702', 'LEGION-702', 'tester', 1, 7, 'ses-c', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T12:00:00Z'),
		('` + resumedFromController + `', 'legion', 'LEGION-702', 'LEGION-702', 'reviewer', 1, 7, 'ses-d', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'controller', '2026-12-20T13:00:00Z')`,
}

type holdFact struct {
	name, query, held string
	consumed          bool
}

func holdScopeFacts() []holdFact {
	claim := func(token string) string {
		return `select state || ' ' || suspended_by || ' ' || coalesce(to_char(stopped_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI'), '-')
			from claims where token = '` + token + `'`
	}
	task := func(issue, task string) string {
		return `select state || ' ' || quote_literal(hold_reason) from plan_tasks where issue = '` + issue + `' and task = '` + task + `'`
	}
	issue := func(key string) string {
		return `select phase || ' ' || coalesce(held_from, '-') || ' ' || coalesce(hold_reason, '-') from issues where key = '` + key + `'`
	}
	return []holdFact{
		{"the claim an operator suspended", claim(heldByOperator), "suspended", false},
		{"the claim the controller suspended", claim(heldByController), "suspended", false},
		{"the task a person holds, which no claim serves", task("LEGION-704", "a"), "held", false},
		{"the issue of the held task", issue("LEGION-704"), "held", false},
		{"the issue a person holds at its own phase", issue("LEGION-705"), "held", false},
		{"the claim whose operator hold a resume consumed", claim(resumedFromOperator), "suspended", true},
		{"the claim whose controller hold the controller's resume consumed", claim(resumedFromController), "suspended", true},
		{"the task whose hold a person's decision consumed", task("LEGION-706", "d"), "held", true},
		{"the issue of the released task", issue("LEGION-706"), "held", true},
		{"the issue whose own hold a person's decision consumed", issue("LEGION-707"), "held", true},
	}
}

func resumeHeldClaim(t *testing.T, st *Store, token claim.Token, by HoldClass, consumption string) ClaimHoldConsumption {
	t.Helper()
	taken, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{Token: token, By: by,
		Session: "ses_" + string(by), ConsumptionID: consumption, OutOfWorkflow: record.OutOfWorkflow})
	if err != nil {
		t.Fatalf("the %s's resume %s of %s: %v", by, consumption, token, err)
	}
	return taken
}

func decideHeldIssue(t *testing.T, st *Store, issue, consumption string) []PersonHold {
	t.Helper()
	var released []PersonHold
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := takeExclusiveForTest(ctx, tx); err != nil {
			return err
		}
		seq, err := laterDispatchSeqForTest(ctx, tx, issue)
		if err != nil {
			return err
		}
		released, err = ConsumePersonHoldsTx(ctx, tx, issue, "person alice", consumption, seq)
		return err
	}); err != nil {
		t.Fatalf("the person's decision %s on %s: %v", consumption, issue, err)
	}
	return released
}

// laterDispatchSeqForTest is the sequence of a person's Dispatch event that comes after every fact
// the store holds for the issue, so it releases every hold captured on that issue.
func laterDispatchSeqForTest(ctx context.Context, tx pgx.Tx, issue string) (int64, error) {
	var seq int64
	err := tx.QueryRow(ctx, `select greatest(coalesce((select d.applied_seq from dispatch_issues d where d.key = $1), 0),
		coalesce((select i.last_dispatch_seq from issues i where i.key = $1), 0),
		coalesce((select max(h.captured_seq) from person_holds h where h.issue = $1), 0)) + 1`, issue).Scan(&seq)
	return seq, err
}

const standingHoldsOfBothKinds = `select 'claim ' || token from claim_holds where consumed_at is null
	union all select 'person ' || issue || '/' || task from person_holds where consumed_at is null order by 1`

// A converted store keeps person holds of both forms and claim holds of both classes, and a resume
// or a person's decision consumed some of them before the downgrade. The downgrade puts each hold
// still standing back at the scope 6ca8f1c4 held it at: the task held with its hold_reason, the
// issue at its held phase with held_from and hold_reason, the claim suspended by its class with its
// stopped_at. No consumed hold comes back. Each fact's control is the converted store, which reads
// it otherwise.
func TestTheDowngradePutsBackEachStandingHoldAtItsScopeAndNoConsumedOne(t *testing.T) {
	t.Parallel()
	const project = "INVHOLDSCOPE"
	old, dsn := sOldStore(t)
	execAll(t, old, holdScopeSeed...)
	facts := holdScopeFacts()
	held := make([]string, len(facts))
	for i, fact := range facts {
		held[i] = readFact(t, old, fact.query)
		if state, _, _ := strings.Cut(held[i], " "); state != fact.held {
			t.Fatalf("the 6ca8f1c4 store reads %s as %q, not %s, so the check that its hold comes back or not cannot fail", fact.name, held[i], fact.held)
		}
	}
	if err := convertAtBoot(testwait.Context(t), t, dsn, project); err != nil {
		t.Fatalf("convert the 6ca8f1c4 store: %v", err)
	}
	for i, fact := range facts {
		if got := readFact(t, old, fact.query); got == held[i] {
			t.Fatalf("the converted store reads %s as %q, as the 6ca8f1c4 store held it, so this check cannot fail", fact.name, got)
		}
	}
	for _, resume := range []struct {
		token claim.Token
		by    HoldClass
	}{{resumedFromOperator, HoldByOperator}, {resumedFromController, HoldByController}} {
		if taken := resumeHeldClaim(t, old, resume.token, resume.by, "resume-"+string(resume.token)); !taken.Consumed {
			t.Fatalf("the %s's resume of %s = %+v, want its hold consumed", resume.by, resume.token, taken)
		}
	}
	for _, issue := range []string{"LEGION-706", "LEGION-707"} {
		if released := decideHeldIssue(t, old, issue, "dispatch-"+issue); len(released) == 0 {
			t.Fatalf("the person's decision on %s released no hold", issue)
		}
	}
	if got, want := rowsAsText(t, old, standingHoldsOfBothKinds), []string{"claim " + heldByController, "claim " + heldByOperator,
		"person LEGION-704/", "person LEGION-704/a", "person LEGION-705/"}; !slices.Equal(got, want) {
		t.Fatalf("the holds standing at the downgrade read %v, want %v", got, want)
	}

	result := downgradeOf(t, old, project)

	if result.Status != Downgraded {
		t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
	}
	for i, fact := range facts {
		got := readFact(t, old, fact.query)
		state, _, _ := strings.Cut(got, " ")
		switch {
		case !fact.consumed && got != held[i]:
			t.Errorf("after the downgrade %s reads %q, want %q as the 6ca8f1c4 store held it", fact.name, got, held[i])
		case fact.consumed && (state == fact.held || strings.HasPrefix(got, "unreadable")):
			t.Errorf("after the downgrade %s reads %q, want it readable and not %s: its hold was consumed", fact.name, got, fact.held)
		}
	}
	kept := rowsAsText(t, old, `select 'claim ' || token || ' ' || coalesce(consumption_id, 'standing') from claim_holds
		union all select 'person ' || issue || '/' || task || ' ' || coalesce(consumption_id, 'standing') from person_holds order by 1`)
	if want := []string{"claim " + resumedFromController + " resume-" + resumedFromController,
		"claim " + resumedFromOperator + " resume-" + resumedFromOperator, "person LEGION-706/ dispatch-LEGION-706",
		"person LEGION-706/d dispatch-LEGION-706", "person LEGION-707/ dispatch-LEGION-707"}; !slices.Equal(kept, want) {
		t.Errorf("after the downgrade the hold records read %v, want each consumption kept and no hold standing: %v", kept, want)
	}
}

const heldClaimsOfLegion701 = `select token || ' ' || state || ' ' || suspended_by || ' ' ||
	coalesce(to_char(stopped_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI'), '-') from claims where token in ($1, $2) order by token`

// A claim an operator suspended and a claim the controller suspended, of an issue that left the
// workflow for icebox on the 6ca8f1c4 store or after the conversion, come back suspended by their
// class with their stopped_at, as 6ca8f1c4 stored them, though the way back of 20261225235304
// retires each claim it finds over. Each row's control is the converted store, which marks both
// claims over only where the issue left the workflow, and the issue still in the workflow, which
// the way back leaves queued.
func TestTheDowngradePutsBackTheClaimHoldsOfAnIssueThatLeftTheWorkflow(t *testing.T) {
	t.Parallel()
	const icebox = `update issues set status = 'icebox' where key = 'LEGION-701'`
	for _, row := range []struct {
		name, project string
		before, after []string
		over          string
	}{
		{name: "the issue in icebox on the 6ca8f1c4 store", project: "INVOVEROLD", before: []string{icebox}, over: "true true"},
		{name: "the issue moved to icebox after the conversion", project: "INVOVERNEW", after: []string{icebox}, over: "true true"},
		{name: "control: the issue stays in the workflow", project: "INVOVERNONE", over: "false false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			old, dsn := sOldStore(t)
			execAll(t, old, holdScopeSeed...)
			execAll(t, old, row.before...)
			held := rowsAsText(t, old, heldClaimsOfLegion701, heldByOperator, heldByController)
			if want := []string{heldByController + " suspended controller 2026-12-20T11:00",
				heldByOperator + " suspended operator 2026-12-20T10:00"}; !slices.Equal(held, want) {
				t.Fatalf("the 6ca8f1c4 store reads the claims of LEGION-701 as %v, want %v", held, want)
			}
			if err := convertAtBoot(testwait.Context(t), t, dsn, row.project); err != nil {
				t.Fatalf("convert the 6ca8f1c4 store: %v", err)
			}
			execAll(t, old, row.after...)
			if got := oneRow(t, old, `select string_agg(over::text, ' ' order by token) || ' ' ||
				(select count(*) from claim_holds where consumed_at is null and token in ($1, $2))::text
				from claims where token in ($1, $2)`, heldByOperator, heldByController); got != row.over+" 2" {
				t.Fatalf("the converted store reads the claims of LEGION-701 over and their standing holds as %q, want %q", got, row.over+" 2")
			}

			result := downgradeOf(t, old, row.project)

			if result.Status != Downgraded {
				t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
			}
			if got := rowsAsText(t, old, heldClaimsOfLegion701, heldByOperator, heldByController); !slices.Equal(got, held) {
				t.Errorf("after the downgrade the claims of LEGION-701 read %v, want %v as the 6ca8f1c4 store held them", got, held)
			}
		})
	}
}

const (
	suspendedOnExit      = "legion-legion-legion-711-architect"
	suspendedByTheDaemon = "legion-legion-legion-711-tester"
	unheldSuspensions    = `select token || ' ' || state || ' ' || suspended_by || ' ' ||
		coalesce(to_char(stopped_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI'), '-') || ' ' || step_suspended::text
		from claims where token in ($1, $2) order by token`
)

var unheldSuspensionSeed = []string{
	`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-711', 'LEGION-711', 'legion', 'two suspensions no hold stands for', 'implementing', 1, 'in_progress', 'A', 1)`,
	`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state, launch_failures,
		prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, suspended_by, stopped_at, step_suspended,
		last_start_row) values
		('` + suspendedOnExit + `', 'legion', 'LEGION-711', 'LEGION-711', 'architect', 1, 7, 'ses-x', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'exit', '2026-12-20T14:00:00Z', false, 40),
		('` + suspendedByTheDaemon + `', 'legion', 'LEGION-711', 'LEGION-711', 'tester', 1, 7, 'ses-y', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'daemon', '2026-12-20T15:00:00Z', true, 41)`,
}

// A claim suspended on its exit and a claim the daemon suspended, which no hold stands for, come
// back suspended by their source with their stopped_at and step mark, as 6ca8f1c4 stored them,
// while neither has started since the conversion: 6ca8f1c4 would otherwise start each at its boot.
// The control is the same two claims after each started and its session ended since the
// conversion, which the downgrade leaves queued with no source and no stop.
func TestTheDowngradePutsBackASuspensionNoHoldStandsForWhileItsClaimHasNotStarted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		ran           []string
	}{
		{name: "neither claim started since the conversion", project: "INVUNHELD"},
		{name: "control: both claims started and their sessions ended", project: "INVUNHELDRAN", ran: []string{
			`update claims set last_start_row = last_start_row + 100 where issue = 'LEGION-711'`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			old, dsn := sOldStore(t)
			execAll(t, old, unheldSuspensionSeed...)
			suspended := rowsAsText(t, old, unheldSuspensions, suspendedOnExit, suspendedByTheDaemon)
			if want := []string{suspendedOnExit + " suspended exit 2026-12-20T14:00 false",
				suspendedByTheDaemon + " suspended daemon 2026-12-20T15:00 true"}; !slices.Equal(suspended, want) {
				t.Fatalf("the 6ca8f1c4 store reads the two claims as %v, want %v", suspended, want)
			}
			if err := convertAtBoot(testwait.Context(t), t, dsn, row.project); err != nil {
				t.Fatalf("convert the 6ca8f1c4 store: %v", err)
			}
			if got := oneRow(t, old, `select (select count(*) from claim_holds where token in ($1, $2))::text || ' ' ||
				(select string_agg(state, ' ' order by token) from claims where token in ($1, $2))`,
				suspendedOnExit, suspendedByTheDaemon); got != "0 queued queued" {
				t.Fatalf("the converted store reads the holds and the states of the two claims as %q, want no hold and both queued", got)
			}
			execAll(t, old, row.ran...)

			result := downgradeOf(t, old, row.project)

			if result.Status != Downgraded {
				t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
			}
			want := suspended
			if row.ran != nil {
				want = []string{suspendedOnExit + " queued  - false", suspendedByTheDaemon + " queued  - false"}
			}
			if got := rowsAsText(t, old, unheldSuspensions, suspendedOnExit, suspendedByTheDaemon); !slices.Equal(got, want) {
				t.Errorf("after the downgrade the two claims read %v, want %v", got, want)
			}
		})
	}
}

// A consumption run again after the downgrade and an upgrade again consumes no hold of the second
// conversion: the operator's resume and the person's decision of the first conversion, replayed
// with the same consumption, leave standing the second conversion's holds of the claim and of the
// task that 6ca8f1c4 held again. Its control is a new resume and a new decision, which each consume
// those holds.
func TestAConsumptionReplayedAfterAnUpgradeAgainConsumesNoLaterHold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, resume, decision string
		consumes                        bool
	}{
		{name: "the first conversion's consumptions replayed", project: "INVREPLAY", resume: "resume-702", decision: "dispatch-706"},
		{name: "control: a new resume and a new decision", project: "INVREPLAYNEW", resume: "resume-702-again",
			decision: "dispatch-706-again", consumes: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, holdScopeSeed...)
			first := oneRow(t, st, `select conversion_id::text from upgrade_cutover`)
			if taken := resumeHeldClaim(t, st, resumedFromOperator, HoldByOperator, "resume-702"); !taken.Consumed {
				t.Fatalf("the first conversion's resume = %+v, want its hold consumed", taken)
			}
			if released := decideHeldIssue(t, st, "LEGION-706", "dispatch-706"); len(released) == 0 {
				t.Fatal("the first conversion's decision on LEGION-706 released no hold")
			}
			if result := downgradeOf(t, st, row.project); result.Status != Downgraded {
				t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
			}
			if err := oldBootEpoch(t, st, row.project); err != nil {
				t.Fatalf("the 6ca8f1c4 daemon's epoch after the downgrade: %v", err)
			}
			execAll(t, st, `update claims set state = 'suspended', suspended_by = 'operator', stopped_at = '2026-12-22T09:00:00Z'
					where token = '`+resumedFromOperator+`'`,
				`update plan_tasks set state = 'held', hold_reason = '' where issue = 'LEGION-706' and task = 'd'`,
				`update issues set phase = 'held', held_from = 'implementing', hold_reason = null where key = 'LEGION-706'`,
				`insert into issue_holds (issue, held_at) values ('LEGION-706', '2026-12-22T09:00:00Z')
					on conflict (issue) do update set held_at = excluded.held_at`)
			if err := convertAtBoot(testwait.Context(t), t, dsn, row.project); err != nil {
				t.Fatalf("the upgrade again: %v", err)
			}
			laterHolds := `select (select count(*) from claim_holds where token = '` + resumedFromOperator + `'
					and conversion_id <> $1::uuid and consumed_at is null)::text || ' ' ||
				(select count(*) from person_holds where issue = 'LEGION-706' and task = 'd'
					and conversion_id <> $1::uuid and consumed_at is null)::text`
			if got := oneRow(t, st, laterHolds, first); got != "1 1" {
				t.Fatalf("the second conversion's standing holds of the claim and of the task read %q, want one of each", got)
			}

			resumed := resumeHeldClaim(t, st, resumedFromOperator, HoldByOperator, row.resume)
			decided := decideHeldIssue(t, st, "LEGION-706", row.decision)

			want := "1 1"
			if row.consumes {
				want = "0 0"
			}
			if got := oneRow(t, st, laterHolds, first); got != want {
				t.Errorf("after the resume %s (%+v) and the decision %s (%d released) the second conversion's standing holds read %q, want %q",
					row.resume, resumed, row.decision, len(decided), got, want)
			}
		})
	}
}

// A person's decision that intake applied stays recorded through the downgrade and an upgrade
// again, whether 6ca8f1c4 applied it before the conversion or this release applied it with the
// release of a person hold, so intake drops its replay before any hold is consumed. Its control is
// a row 20261223231252 deletes, which the conversion leaves out.
func TestThePersonDecisionsIntakeAppliedOutliveTheDowngradeAndAnUpgradeAgain(t *testing.T) {
	t.Parallel()
	const project = "INVDECIDED"
	old, dsn := sOldStore(t)
	execAll(t, old, holdScopeSeed...)
	execAll(t, old, `insert into processed_events (source, event_id) values
		('dispatch', 'dispatch-before-the-upgrade'), ('sinks-held-worker-lost', 'LEGION-706')`)
	const decisions = `select coalesce(string_agg(event_id, ',' order by event_id), 'none') from processed_events where source = 'dispatch'`
	if err := convertAtBoot(testwait.Context(t), t, dsn, project); err != nil {
		t.Fatalf("convert the 6ca8f1c4 store: %v", err)
	}
	if got := oneRow(t, old, `select count(*)::text from processed_events where source = 'sinks-held-worker-lost'`); got != "0" {
		t.Fatalf("control: the conversion keeps %s rows 20261223231252 deletes, so a deletion this test looks for would not show", got)
	}
	if err := Transact(t.Context(), old.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := takeExclusiveForTest(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ('dispatch', 'dispatch-706')`); err != nil {
			return err
		}
		seq, err := laterDispatchSeqForTest(ctx, tx, "LEGION-706")
		if err != nil {
			return err
		}
		released, err := ConsumePersonHoldsTx(ctx, tx, "LEGION-706", "person alice", "dispatch-706", seq)
		if err == nil && len(released) == 0 {
			err = errors.New("it released no hold")
		}
		return err
	}); err != nil {
		t.Fatalf("the person's decision on LEGION-706: %v", err)
	}
	const want = "dispatch-706,dispatch-before-the-upgrade"
	if result := downgradeOf(t, old, project); result.Status != Downgraded {
		t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
	}
	if got := oneRow(t, old, decisions); got != want {
		t.Errorf("after the downgrade intake's record of the person decisions reads %s, want %s", got, want)
	}
	if err := oldBootEpoch(t, old, project); err != nil {
		t.Fatalf("the 6ca8f1c4 daemon's epoch after the downgrade: %v", err)
	}
	if err := convertAtBoot(testwait.Context(t), t, dsn, project); err != nil {
		t.Fatalf("the upgrade again: %v", err)
	}
	if got := oneRow(t, old, decisions); got != want {
		t.Errorf("after the upgrade again intake's record of the person decisions reads %s, want %s", got, want)
	}
}
