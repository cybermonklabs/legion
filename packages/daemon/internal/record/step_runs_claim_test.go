package record

import (
	"context"
	"math"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// stepRunsMigration is the version of the migration that keeps one row of step_starts for each run
// of a step (20261207052831_step_runs.up.sql).
const stepRunsMigration = 20261207052831

// releaseBeforeTheStepRuns is a store on a database of its own that the release before the step
// runs wrote: every embedded migration below stepRunsMigration, each applied with its version row
// as store.apply applies it, the version column widened at the first timestamped one, as
// releaseBeforeTheTaskCopies applies them. The caller seeds it in that release's columns and
// migrates it.
func releaseBeforeTheStepRuns(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	st := emptyStore(t)
	all, err := migrations.All()
	must(t, err)
	widened := false
	for _, migration := range all {
		if migration.Version >= stepRunsMigration {
			break
		}
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, migration.SQL); err != nil {
				return err
			}
			if migration.Version > math.MaxInt32 && !widened {
				if _, err := tx.Exec(ctx, "alter table schema_version alter column version type bigint"); err != nil {
					return err
				}
				widened = true
			}
			_, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", migration.Version)
			return err
		}); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	return st
}

// The run of a step names the role's own full claim token where the release before raised it on
// that token, so the run a reviewer's report is of, read by its claim (RunOfClaim), names the claim
// it reports under. Two walks of the route test of a late completion
// (api's TestALateCompletionIsOfTheTaskItsPhasesRowNames), with a reviewer: LEGION-212's plan of
// one task a, and LEGION-211's plan of task a and task b, which needs a, so the task that merges is
// b and not the one whose step the reviewer ran. In each, the release before started a's
// reviewer's step on the reviewer's own token (its start's write of step_starts.agent) and raised
// the reviewer's phases row at that step (workflow's enter), then moved a back to its
// implementer's step, which ended the reviewer's run. After the migration the reviewer's claim
// reads that run, of task a at step 2, ended, its claim the reviewer's own full token and its role
// the reviewer, with the entry its start raised; the run is read, not the phases row.
//
// The fault it catches is a run whose claim is not the role's full token (its control: the
// migration's claim fill `  claim = case when s.claim <> ” then s.claim else ...` read as
// `  claim = case when s.claim <> ” then substring(s.claim from '[^-]+$') else ...`, under which the
// run names the claim reviewer).
func TestTheStepRunRowNamesTheRolesOwnClaim(t *testing.T) {
	ctx := context.Background()
	st := releaseBeforeTheStepRuns(t)
	const one, several = "LEGION-212", "LEGION-211"
	inTx(t, st, func(tx pgx.Tx) {
		for _, statement := range []string{
			`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
				('LEGION-212', 'LEGION-212', 'LEGION', 'one task', 'implementing', 1, 'in_progress', 'A', 1),
				('LEGION-211', 'LEGION-211', 'LEGION', 'two tasks', 'implementing', 1, 'in_progress', 'B', 1)`,
			`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				select key, 1, 1, 'owner', 'doc-' || key, 'legion-legion-' || lower(key) || '-architect', now() from issues`,
			`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position) values
				('LEGION-212', 1, 'a', 1, 'Do a.', '{}', 'running', 'step', 1),
				('LEGION-211', 1, 'a', 1, 'Do a.', '{}', 'running', 'step', 1),
				('LEGION-211', 1, 'b', 1, 'Do b.', '{a}', 'waiting', '', 0)`,
			`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
				select t.issue, 1, t.task, s.position, s.role, s.type, '', s.role from plan_tasks t
				cross join (values (1, 'implementer', 'implementation'), (2, 'reviewer', 'review')) s (position, role, type)`,
			`insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record)
				select issue, 'a', 'step', place, starts, 'legion-legion-' || lower(issue) || '-' || role, at, run,
					jsonb_build_object('task', 'a', 'kind', 'step', 'step', place, 'generation', 1)
				from (values ('LEGION-212'), ('LEGION-211')) i (issue)
				cross join (values (2, 1, 'reviewer', timestamptz '2026-12-01T01:00:00Z', 'ended'),
					(1, 2, 'implementer', timestamptz '2026-12-01T02:00:00Z', 'open')) s (place, starts, role, at, run)`,
			`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, pass, conflict_rounds, backward_moves, cap_told, entry, entry_task,
				entry_given_task, entry_given_entry, entry_given_generation, entry_from, entry_moved_back, step_task, step_place)
				select key, 'reviewer', '', '', 1, '', 0, 0, '{}', 0, 2, 'Review a.', 'the reviewer''s task', 2, 1, 'implementing', false, 'a', 2
				from issues`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("seed the release before's rows: %v", err)
			}
		}
	})
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the release before's database through the step runs: %v", err)
	}

	for _, key := range []string{one, several} {
		reviewer, err := claim.NewToken("legion", key, claim.RoleReviewer)
		must(t, err)
		inTx(t, st, func(tx pgx.Tx) {
			run, ran, err := NewStore().RunOfClaim(ctx, tx, key, 1, reviewer)
			if err != nil || !ran {
				t.Fatalf("the run of %s's reviewer = %t, %v; want the run of a's reviewer's step", key, ran, err)
			}
			if ref := run.Ref; ref.Task().String() != "a" || ref.Kind() != PlaceStep || ref.Position() != 2 || ref.Starts() != 1 || ref.Generation() != 1 {
				t.Fatalf("the run of %s's reviewer = %+v, want the first run of task a's step 2 at generation 1", key, ref)
			}
			if run.Claim != reviewer || run.Role != claim.RoleReviewer || run.Mark != RunEnded {
				t.Fatalf("the run of %s's reviewer names claim %q, role %q and mark %q; want the reviewer's own full token %s, the reviewer, ended",
					key, run.Claim, run.Role, run.Mark, reviewer)
			}
			if run.Entry != (RunEntry{Entry: 2, Task: "Review a.", Given: "the reviewer's task", From: "implementing"}) {
				t.Fatalf("the run of %s's reviewer holds the entry %+v, want the one its start raised on the reviewer's row", key, run.Entry)
			}
		})
	}
}
