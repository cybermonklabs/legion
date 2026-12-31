package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestFlowLegacyMergeWindowFollowsRepositoryRename(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Implementing)
	first := r.now
	const renamed = "acme/renamed-widgets"
	r.fact("first-boot", intake.DaemonBooted{Boot: 1})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into flow_legacy_repos (project, repo) values ($1, $2), ($1, $3)`,
			r.issue.Project, r.issue.Repo, renamed)
		return err
	})
	r.wantLegacyRepositories(first, renamed, r.issue.Repo)
	r.now = first.Add(10 * time.Hour)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.RenameIssueRepository(ctx, tx, r.issue.Key, r.issue.Repo, renamed)
		return err
	})
	r.wantLegacyRepositories(first, renamed)
	r.now = first.Add(24*time.Hour - time.Second)
	r.wantLegacyRepositories(first, renamed)
	r.now = first.Add(24 * time.Hour)
	r.wantLegacyRepositories(first)
}
