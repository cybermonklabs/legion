package intake_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// daemonHandlers is the daemon's Dispatch handlers in its order for project — the copy of
// Dispatch's issues, the workflow over acme/widgets with the design-gate steps, and admission with
// running slots — and the store and engine they share.
func daemonHandlers(project string, running int, log *slog.Logger) (record.Store, *workflow.Engine, *admit.Admission, []intake.Handler) {
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: drainRepositories{}, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, running, project, log)
	return records, engine, admission, []intake.Handler{blockers.NewMirror(records, project), engine, admission}
}

// seedRunningTree records root of project as a running tree on repo: its record implementing, the
// slot its work holds and its lifecycle open under the workflow, as promotion writes them, so a
// todo child under it is recorded into it.
func seedRunningTree(t *testing.T, pool *pgxpool.Pool, project, root, repo string) {
	t.Helper()
	ctx := context.Background()
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: root, Tree: root, Project: project, Title: "the root", Phase: phase.Implementing,
			Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "M", HandedOver: true, LastDispatchSeq: 1,
			Repo: repo, DefaultBranch: "main", GitHubRepo: repo}, phase.Implementing); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`, token, root)
		return err
	}); err != nil {
		t.Fatalf("seed the running tree of %s: %v", root, err)
	}
}

// issueOf is the record of key, nil for none.
func issueOf(t *testing.T, pool *pgxpool.Pool, key string) *record.Issue {
	t.Helper()
	var issue *record.Issue
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) (err error) {
		issue, err = record.NewStore().Issue(context.Background(), tx, key)
		return err
	}); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return issue
}
