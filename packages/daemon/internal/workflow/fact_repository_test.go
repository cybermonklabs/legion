package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

var renamedLegion = ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion"))

func renamedEngine(renames ghrepo.Renames) *Engine {
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.RepositoryRenames = renames
	return engine
}

type recordSnapshot struct {
	Issue  *record.Issue
	PR     *record.PullRequest
	Phases []record.PhaseRow
	Outbox int
}

func snapshot(t *testing.T, pool *pgxpool.Pool) recordSnapshot {
	t.Helper()
	var got recordSnapshot
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		var err error
		if got.Issue, err = records.Issue(context.Background(), tx, "LEGION-209"); err != nil {
			return err
		}
		if got.PR, err = records.PullRequestOnBranch(context.Background(), tx, "LEGION-209", claim.IssueBranch("LEGION-209")); err != nil {
			return err
		}
		if got.Phases, err = records.Phases(context.Background(), tx, "LEGION-209"); err != nil {
			return err
		}
		return tx.QueryRow(context.Background(), "select count(*) from outbox").Scan(&got.Outbox)
	})
	return got
}
