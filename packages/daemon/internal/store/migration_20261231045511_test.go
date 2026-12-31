package store

import (
	"context"
	"testing"
)

const operatorTreeVersion = 20261231045511

const operatorTreeRelease = "the release that binds each claim to an epoch of its tree"

func TestTheOperatorTreeMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, operatorTreeVersion-1)
	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, operatorTreeVersion, wayBackOf(t, operatorTreeVersion, operatorTreeRelease))
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
}

// The migration keeps of each claim's epoch only whether it joined the operator's open lifetime of
// its tree, and the way back gives each claim an epoch the release before decides the same way by.
func TestTheOperatorTreeMigrationMarksTheClaimsOfTheOperatorsOpenLifetimeAndTheWayBackKeepsTheirEpochs(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, operatorTreeVersion-1)
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("open the lifecycles", `insert into tree_lifecycles (project, tree, epoch, authority) values
		('legion', 'LEGION-300', 2, 'operator'), ('legion', 'LEGION-208', 1, 'workflow')`)
	claims := []struct {
		token, tree, issue, role string
		epoch                    int64
		operator                 bool
	}{
		{"legion-legion-legion-300-architect", "LEGION-300", "LEGION-300", "architect", 2, true},
		{"legion-legion-legion-301-reviewer", "LEGION-300", "LEGION-301", "reviewer", 1, false},
		{"legion-legion-legion-209-implementer", "LEGION-208", "LEGION-209", "implementer", 1, false},
		{"legion-legion-legion-400-architect", "LEGION-400", "LEGION-400", "architect", 0, false},
		{"legion-legion-controller", "", "", "controller", 0, false},
	}
	for _, c := range claims {
		exec("record the claim "+c.token, `insert into claims (token, project, tree, issue, role, generation, tree_epoch, session,
			session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $3, $4, 1, $5, '', '', 'queued', 0, 0, 0, 0)`, c.token, c.tree, c.issue, c.role, c.epoch)
	}
	migrateThrough(t, st, operatorTreeVersion)
	for _, c := range claims {
		var operator bool
		if err := st.Pool().QueryRow(ctx, `select operator_tree from claims where token = $1`, c.token).Scan(&operator); err != nil {
			t.Fatalf("read the claim %s after the migration: %v", c.token, err)
		}
		if operator != c.operator {
			t.Errorf("the claim %s at epoch %d of %q joined the operator's tree %t after the migration, want %t", c.token, c.epoch, c.tree, operator, c.operator)
		}
	}
	var kept bool
	if err := st.Pool().QueryRow(ctx, `select exists (select 1 from pg_attribute
		where attrelid = 'claims'::regclass and attname = 'tree_epoch' and not attisdropped)`).Scan(&kept); err != nil || kept {
		t.Fatalf("claims keeps tree_epoch after the migration: %t, %v", kept, err)
	}
	if err := runWayBack(t, st, wayBackOf(t, operatorTreeVersion, operatorTreeRelease)); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	for _, c := range claims {
		var epoch int64
		if err := st.Pool().QueryRow(ctx, `select tree_epoch from claims where token = $1`, c.token).Scan(&epoch); err != nil {
			t.Fatalf("read the claim %s after the way back: %v", c.token, err)
		}
		if epoch != c.epoch {
			t.Errorf("the claim %s holds epoch %d after the way back, want %d", c.token, epoch, c.epoch)
		}
	}
}
