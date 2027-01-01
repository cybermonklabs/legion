package store

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestTheLifecycleMigrationOpensEpochOneForTreesAdmittedBeforeIt(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	ctx := context.Background()
	migrateThrough(t, store, 32)
	if _, err := store.Pool().Exec(ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1),
		       ('LEGION-209', 'LEGION-208', 'LEGION', 'child', 'implementing', 1, 'in_progress', 'B', 1)`); err != nil {
		t.Fatal(err)
	}
	controller := supervise.Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: supervise.StateIdle, Generation: 3}
	for _, c := range []supervise.Claim{
		{Token: claim.Token("legion-legion-legion-209-implementer"), Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 2},
		{Token: claim.Token("legion-legion-legion-300-architect"), Project: "legion", Tree: "LEGION-300", Issue: "LEGION-300", Role: claim.RoleArchitect, State: supervise.StateIdle, Generation: 1},
		controller,
	} {
		if _, err := store.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, $2, $3, $4, $5, $6, '', '', $7, 0, 0, 0, 0)`,
			string(c.Token), c.Project, c.Tree, c.Issue, string(c.Role), int64(c.Generation), string(c.State)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, want := range []struct{ tree, authority string }{{"LEGION-208", "workflow"}, {"LEGION-300", "operator"}} {
		var epoch int64
		var authority string
		var started bool
		if err := store.Pool().QueryRow(ctx, `select epoch, authority, cleanup_started from tree_lifecycles
			where project = 'legion' and tree = $1`, want.tree).Scan(&epoch, &authority, &started); err != nil {
			t.Fatalf("lifecycle of %s: %v", want.tree, err)
		}
		if epoch != 1 || authority != want.authority || started {
			t.Fatalf("lifecycle of %s = epoch %d, %s, cleanup started %t; want open epoch 1, %s", want.tree, epoch, authority, started, want.authority)
		}
	}
	for token, operator := range map[string]bool{"legion-legion-legion-209-implementer": false, "legion-legion-legion-300-architect": true} {
		c := supervise.Claim{Token: claim.Token(token)}
		loaded, err := everyStoredClaim(ctx, store)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range loaded {
			if l.Token == c.Token {
				c = l
			}
		}
		if c.OperatorTree != operator {
			t.Fatalf("claim %s after the migrations joined the operator's tree %t, want %t", token, c.OperatorTree, operator)
		}
		if err := store.CheckLaunch(ctx, c); err != nil {
			t.Fatalf("relaunch check of %s after the migration: %v", token, err)
		}
	}
	var lifecycles int
	if err := store.Pool().QueryRow(ctx, `select count(*) from tree_lifecycles where tree = ''`).Scan(&lifecycles); err != nil {
		t.Fatal(err)
	}
	if lifecycles != 0 {
		t.Fatalf("the migration opened %d lifecycles for tree '', the controller's claim's; want none", lifecycles)
	}
	loaded, err := everyStoredClaim(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(loaded, func(l supervise.Claim) bool { return l.Token == controller.Token })
	if i < 0 {
		t.Fatalf("the controller's claim is gone after the migration: %v", loaded)
	}
	if loaded[i].OperatorTree {
		t.Fatalf("the controller's claim after the migrations joined the operator's tree, want no tree")
	}
	if err := store.CheckLaunch(ctx, loaded[i]); err != nil {
		t.Fatalf("relaunch check of the controller's claim after the migration: %v", err)
	}
	admitted, err := store.AdmitClaim(ctx, loaded[i])
	if err != nil || admitted.OperatorTree {
		t.Fatalf("admit the controller's claim: %+v, %v; want it written in no tree", admitted, err)
	}
}
