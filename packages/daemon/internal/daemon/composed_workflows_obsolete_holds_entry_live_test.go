//go:build e2e

package daemon

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

const keptEntryControlEnv = "LEGION_E2E_COMPOSED_KEPT_ENTRY_CONTROL"

func TestComposedWorkflowsObsoleteHoldsKeptEntry(t *testing.T) {
	t.Parallel()
	control := os.Getenv(keptEntryControlEnv)
	switch control {
	case "", "kept-entry-no-split-log", "kept-entry-changed-text":
	default:
		t.Fatalf("%s=%q names no control of this test", keptEntryControlEnv, control)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, testDSN(t))
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	pool := st.Pool()
	const project, key, text = "LEGION", "LEGION-951", "Continue the planner's change at its stored entry."
	recordtest.Seed(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: key, Project: project, Title: key, Generation: 1, Status: "in_progress"}, phase.Implementing)
	start := func(entry record.RunEntry) {
		t.Helper()
		if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
			_, err := recordtest.SeedEntry(ctx, tx, record.NewStore(), key, claim.RoleImplementer, entry, time.Time{})
			return err
		}); err != nil {
			t.Fatalf("start the implementer's run of %s at entry %d: %v", key, entry.Entry, err)
		}
	}
	start(record.RunEntry{Entry: 1, Task: text})
	var token string
	if err := pool.QueryRow(ctx, `select claim from step_starts where issue = $1 and run = 'open'`, key).Scan(&token); err != nil {
		t.Fatalf("read the claim of %s's open run: %v", key, err)
	}
	projectToken, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
		($1, $2, $3, $3, 'implementer', 1, 'ses_kept_entry', '', 'idle',
		jsonb_build_object('runtime', 'tmux', 'claim', $1::text, 'incarnation', '1:2'), 0, 0, 0, 0)`, token, projectToken, key); err != nil {
		t.Fatalf("write the claim %s: %v", token, err)
	}
	f := obsoleteHoldsFixture{Project: project, Issue: key, Tree: key, Task: "default", Generation: 1}
	f.Entry = readObsoleteHoldsEntry(t, pool, key, f.Task)

	again := text
	if control == "kept-entry-changed-text" {
		again = "Continue another change than the stored entry's."
	}
	start(record.RunEntry{Entry: 1, Task: again})
	logs := &syncBuffer{}
	if control != "kept-entry-no-split-log" {
		jsonLogger(logs).Info("workflow: a relaunch on another role profile ends its agent's run and starts the step again",
			"issue", key, "task", f.Entry.Task, "kind", f.Entry.Kind, "place", f.Entry.Place, "agent", token,
			"launch", 2, "switchedAt", 2, "runProfile", "", "launchProfile", runtime.RebuiltRoleProfile)
	}
	now := assertKeptObsoleteHoldsEntry(t, pool, logs, f)
	if now.Starts != f.Entry.Starts+1 {
		t.Fatalf("the check kept the entry at start %d, want %d: it passed on no start again", now.Starts, f.Entry.Starts+1)
	}
}
