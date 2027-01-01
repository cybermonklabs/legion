package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

const operatorTreeVersion = 20270101030454

const operatorTreeRelease = "the release that decides a claim's launch by the epoch of its tree"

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

// The migration rewrites no claim and keeps each epoch, and a claim of the release before is read as
// having joined under its tree's current authority.
func TestTheOperatorTreeMigrationKeepsEachEpochAndReadsAClaimOfTheReleaseBeforeUnderItsTreesAuthority(t *testing.T) {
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
		var epoch int64
		var recorded, left *bool
		if err := st.Pool().QueryRow(ctx, `select tree_epoch, operator_tree, tree_left from claims where token = $1`, c.token).Scan(&epoch, &recorded, &left); err != nil {
			t.Fatalf("read the claim %s after the migration: %v", c.token, err)
		}
		if epoch != c.epoch || recorded != nil || left != nil {
			t.Errorf("the claim %s after the migration holds epoch %d, operator tree %v and tree left %v; want epoch %d and no values", c.token, epoch, recorded, left, c.epoch)
		}
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("run the later migrations, which the store's reads need: %v", err)
	}
	for _, c := range claims {
		read, found, err := st.ReadClaim(ctx, claim.Token(c.token))
		if err != nil || !found {
			t.Fatalf("read the claim %s through the store: found %t, %v", c.token, found, err)
		}
		if read.OperatorTree != c.operator {
			t.Errorf("the claim %s of %q is read as joined under the operator %t, want %t", c.token, c.tree, read.OperatorTree, c.operator)
		}
	}
}
