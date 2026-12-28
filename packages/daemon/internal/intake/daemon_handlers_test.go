package intake_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func daemonHandlers(project string, running int, log *slog.Logger) (record.Store, *workflow.Engine, *admit.Admission, []intake.Handler) {
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: drainRepositories{}, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, running, project, log)
	return records, engine, admission, []intake.Handler{blockers.NewMirror(records, project), engine, admission}
}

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
