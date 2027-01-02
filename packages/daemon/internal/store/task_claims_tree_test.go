package store

import (
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTheBootPutsAChildsTaskWorkerIntoItsIssuesTree(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-200", "LEGION-209"
	for name, tc := range map[string]struct {
		project   string
		launch    bool
		ownTree   bool
		want      string
		dropEpoch bool
	}{
		"a worker of a task": {"LEGION", true, false, root, false},
		"a worker of a task whose child still has its own tree": {"LEGION", true, true, child, false},
		"a worker that no task started":                         {"LEGION", false, false, child, false},
		"another project's boot":                                {testProject, true, false, child, false},
		"a worker of a task on claims with no tree epoch":       {"LEGION", true, false, root, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st, ctx := migratedStore(t), t.Context()
			if tc.dropEpoch {
				execAll(t, st, `alter table claims drop column if exists tree_epoch`)
			}
			execAll(t, st, `insert into issues (key, project, tree, parent, title, phase, generation, status, rank, last_dispatch_seq) values
				('LEGION-200', 'LEGION', 'LEGION-200', null, 'Root', 'implementing', 1, 'in_progress', 'A', 1)`,
				`insert into issues (key, project, tree, parent, title, phase, generation, status, rank, last_dispatch_seq) values
				('LEGION-209', 'LEGION', 'LEGION-200', 'LEGION-200', 'Child', 'implementing', 1, 'in_progress', 'B', 1) on conflict (key) do update
				set tree = excluded.tree, parent = excluded.parent`)
			working := supervise.Claim{Token: "legion-legion-legion-209-implementer", Project: "legion", Issue: child, Tree: child,
				Role: claim.RoleImplementer, State: supervise.StateWorking, Generation: 3, Session: "ses-working"}
			if _, err := st.PutClaim(ctx, working); err != nil {
				t.Fatal(err)
			}
			if tc.launch {
				take, err := st.ReserveTaskTake(ctx, child, "build", 1)
				if err != nil {
					t.Fatal(err)
				}
				attempt := uuid.NewString()
				if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
					t.Fatal(err)
				}
				if _, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: child, Task: "build", Attempt: attempt, Launch: 1}, take.TeamRun, working.Token); err != nil {
					t.Fatal(err)
				}
			}
			if tc.ownTree {
				if _, err := st.OpenTreeLifecycle(ctx, "legion", child, treelifecycle.AuthorityWorkflow); err != nil {
					t.Fatal(err)
				}
			}
			const row = `select tree, ((to_jsonb(c) - 'tree') ||
				case when $2 then '{"tree_left":false,"operator_tree":false}'::jsonb else '{}'::jsonb end)::text
				from claims c where token = $1`
			var wantRow, gotRow, tree string
			if err := st.Pool().QueryRow(ctx, row, working.Token, tc.want != child).Scan(&tree, &wantRow); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := st.PutTaskClaimsIntoTheirIssuesTree(ctx, tc.project); err != nil {
					t.Fatal(err)
				}
			}
			if err := st.Pool().QueryRow(ctx, row, working.Token, false).Scan(&tree, &gotRow); err != nil {
				t.Fatal(err)
			}
			if tree != tc.want || gotRow != wantRow {
				t.Fatalf("the working claim after the boot is in tree %s, want %s; the rest of the row:\ngot  %s\nwant %s",
					tree, tc.want, gotRow, wantRow)
			}
			for named, holds := range map[string]bool{child: true, root: tc.want == root, "LEGION-300": false} {
				if _, found, err := st.GrantClaim(ctx, "legion", child, named, working.Session); err != nil || found != holds {
					t.Errorf("a grant for the running worker under tree %s: found %t, %v; want found %t", named, found, err, holds)
				}
			}
		})
	}
}
