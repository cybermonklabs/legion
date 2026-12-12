package store

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// claimSourceHoldVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const claimSourceHoldVersion = 20261120224328

// claimSourceHoldRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const claimSourceHoldRelease = "the release that stops a tree's work under the work hold"

// 20261120224328 makes 'hold' a source the claims table takes: a database the release before left
// refuses a claim suspended by the work hold, and one this migration took stores it and reads it
// back. The way back, the last paragraph of the migration's header (migrations.WayBack), hands each
// claim the hold stopped to the operator — the one source of the release before that keeps the
// claim's session and pending task and that no rule resumes — leaves every other claim's source as
// it was, writes the check as the release before wrote it, which refuses 'hold' again, and deletes
// the migration's own version row, so the roll-forward runs it again. The row the release before is
// asked to take is written with SQL that names the columns of the schema the migration finds, as
// the release before writes it; today's store writes a claim only once every migration has run.
func TestTheWorkHoldSourceMigrationTakesHoldAndItsWayBackHandsTheClaimToTheOperator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, claimSourceHoldVersion-1)
	suspended := func(token claim.Token, role claim.Role, by supervise.SuspendSource) supervise.Claim {
		return supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209", Role: role,
			Generation: 2, State: supervise.StateSuspended, Session: "ses_" + string(role), SuspendedBy: by}
	}
	held := suspended("legion-LEGION-209-implementer", claim.RoleImplementer, supervise.SuspendedByHold)
	closed := suspended("legion-LEGION-209-tester", claim.RoleTester, supervise.SuspendedByDaemon)
	steered := suspended("legion-LEGION-209-reviewer", claim.RoleReviewer, supervise.SuspendedByController)
	refusedByTheCheck := func(err error) bool {
		var pgErr *pgconn.PgError
		return errors.As(err, &pgErr) && pgErr.Code == "23514" && pgErr.ConstraintName == "claims_suspended_by_check"
	}
	insert := func(c supervise.Claim) error {
		_, err := store.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
		values ($1, $2, $3, $4, $5, $6, $7, '', $8, 0, 0, 0, 0, $9)`,
			string(c.Token), c.Project, c.Tree, c.Issue, string(c.Role), int64(c.Generation), c.Session,
			string(c.State), string(c.SuspendedBy))
		return err
	}
	if err := insert(held); !refusedByTheCheck(err) {
		t.Fatalf("the database the release before left stored a claim suspended by the hold = %v, want its source check to refuse it (23514)", err)
	}
	// The release before is main's after 20261115060739, which sorts before this migration: its
	// check takes the controller's source, and the migration keeps it, so a database that holds a
	// claim the controller suspended takes the migration and keeps that claim's source.
	if err := insert(steered); err != nil {
		t.Fatalf("the database the release before left refused a claim suspended by the controller: %v", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the hold's source: %v", err)
	}
	for _, c := range []supervise.Claim{held, closed} {
		if err := store.PutClaim(ctx, c); err != nil {
			t.Fatalf("put the claim suspended by %q: %v", c.SuspendedBy, err)
		}
	}
	const sources = `select row(role, suspended_by)::text from claims order by role`
	if got, want := rowsAsText(t, store, sources), []string{"(implementer,hold)", "(reviewer,controller)", "(tester,daemon)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the sources after the migration = %v, want %v", got, want)
	}

	if _, err := store.Pool().Exec(ctx, wayBackOf(t, claimSourceHoldVersion, claimSourceHoldRelease)); err != nil {
		t.Fatalf("run the way back: %v", err)
	}

	if got, want := rowsAsText(t, store, sources), []string{"(implementer,operator)", "(reviewer,controller)", "(tester,daemon)"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the sources after the way back = %v, want %v: the held claim the operator's, the controller's and the daemon's as they were", got, want)
	}
	if err := store.PutClaim(ctx, held); !refusedByTheCheck(err) {
		t.Fatalf("after the way back a claim suspended by the hold = %v, want the release before's source check to refuse it (23514)", err)
	}
	var recorded bool
	if err := store.Pool().QueryRow(ctx, `select exists (select 1 from schema_version where version = $1)`,
		claimSourceHoldVersion).Scan(&recorded); err != nil || recorded {
		t.Fatalf("the way back left the version row recorded = %v (%v), want it deleted", recorded, err)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate forward again: %v", err)
	}
	if err := store.PutClaim(ctx, held); err != nil {
		t.Fatalf("after the roll-forward put the claim suspended by the hold: %v", err)
	}
}

// Releasing a cyber-policy hold must leave the work hold's suspension and its session intact.
func TestWorkHoldClaimSurvivesTheCyberPolicyRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, releaseHoldsVersion-1)
	held := supervise.Claim{Token: "legion-LEGION-209-implementer", Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-209", Role: claim.RoleImplementer, Generation: 2, State: supervise.StateSuspended,
		Session: "ses_implementer", SessionFile: "/sessions/implementer.jsonl", SuspendedBy: supervise.SuspendedByHold}
	if _, err := store.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, 0, 0, 0, 0, $10)`,
		string(held.Token), held.Project, held.Tree, held.Issue, string(held.Role), int64(held.Generation),
		held.Session, held.SessionFile, string(held.State), string(held.SuspendedBy)); err != nil {
		t.Fatalf("store the work hold's claim before the release: %v", err)
	}
	const snapshot = `select row_to_json(c)::text from claims c order by token`
	before := rowsAsText(t, store, snapshot)
	migrateThrough(t, store, releaseHoldsVersion)
	if got := rowsAsText(t, store, snapshot); !reflect.DeepEqual(got, before) {
		t.Fatalf("the work hold's claim after the release = %v, want every column unchanged: %v", got, before)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate past the release of cyber-policy holds: %v", err)
	}
	c, found, err := store.ReadClaim(ctx, held.Token)
	if err != nil || !found {
		t.Fatalf("read the work hold's claim after the release = found %t, %v, want the claim", found, err)
	}
	if !c.WorkHeld() || c.Session != held.Session || c.SessionFile != held.SessionFile {
		t.Fatalf("the released database reads %+v, want the work hold and its recorded session intact", c)
	}
	held.Token, held.Role = "legion-LEGION-209-tester", claim.RoleTester
	if err := store.PutClaim(ctx, held); err != nil {
		t.Fatalf("store another work-held claim after the release: %v", err)
	}
}

// A database at the cyber-policy release (releaseHoldsVersion) that never recorded the eight
// earlier work-hold and approval-route migrations, holding a tester's claim the controller
// suspended and an issue's review-approval slot binding, takes those eight migrations: the claim
// keeps its suspension and its session, the binding keeps its head and owed mark, and the claims
// table then takes a claim suspended by the hold.
func TestADatabaseTodaysMainMigratedTakesTheWorkHoldMigrationsBelowItsNewest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	upgradeFrom(t, releaseDatabase{
		name:   "the slot-binding and cyber-policy-release baseline",
		newest: releaseHoldsVersion,
		lacks: []int{20261120210115, 20261120224328, 20261121000254, 20261122023421,
			20261122072401, 20261122085244, 20261125105345, 20261128170938},
		seed: func(t *testing.T, store *Store) {
			if _, err := store.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation,
				session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
				values ('legion-LEGION-209-tester', 'legion', 'LEGION-208', 'LEGION-209', 'tester', 2,
					'ses_tester', '/sessions/tester.jsonl', 'suspended', 0, 0, 0, 0, 'controller')`); err != nil {
				t.Fatalf("store the controller's suspended claim: %v", err)
			}
			if _, err := store.pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
				slot_binding_tree, slot_binding_generation, slot_binding_task, slot_binding_pr, slot_binding_entry,
				slot_binding_head, slot_binding_at, slot_binding_owed)
				values ('LEGION-209', 'LEGION-208', 'LEGION', 'bound task', 'retro', 2, 'needs_review', 'V', 0,
					'LEGION-208', 2, 'a', 42, 1, 'approved-head', now(), false)`); err != nil {
				t.Fatalf("store the review approval's slot binding: %v", err)
			}
		},
		check: func(t *testing.T, store *Store) {
			claims, err := store.IssueClaims(ctx, "legion", "LEGION-209")
			if err != nil || len(claims) != 1 {
				t.Fatalf("read the upgraded claims = %+v, %v, want the controller's one claim", claims, err)
			}
			if c := claims[0]; c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByController ||
				c.Session != "ses_tester" || c.SessionFile != "/sessions/tester.jsonl" {
				t.Fatalf("the upgraded claim = %+v, want the controller's suspension and its session unchanged", c)
			}
			if got := rowsAsText(t, store, `select row(slot_binding_head, slot_binding_owed)::text from issues where key = 'LEGION-209'`); !reflect.DeepEqual(got, []string{"(approved-head,f)"}) {
				t.Fatalf("the upgraded slot binding = %v, want (approved-head,f)", got)
			}
			held := supervise.Claim{Token: "legion-LEGION-209-implementer", Project: "legion", Tree: "LEGION-208",
				Issue: "LEGION-209", Role: claim.RoleImplementer, Generation: 2, State: supervise.StateSuspended,
				Session: "ses_implementer", SuspendedBy: supervise.SuspendedByHold}
			if err := store.PutClaim(ctx, held); err != nil {
				t.Fatalf("write a work-held claim after applying the earlier migrations: %v", err)
			}
		},
	})
}
