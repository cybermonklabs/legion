//go:build e2e

package daemon

// approved_version_news_start_live_test.go holds the call part one's seed starts a member's phase
// worker through (versionNewsStartWorker), in a file of its own: part one's negative control
// copies the driver's three files into the base commit, and the base's start of a phase worker
// takes other arguments. Where the base tree's package daemon defines no versionNewsStartWorker,
// the control writes the base's version beside the copied driver
// (scripts/e2e/lib/approved-version-news-control-start.go.txt, control_compat in
// scripts/e2e/approved-version-news.sh), so each commit's run starts its workers through that
// commit's own start path.

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// versionNewsStartWorker starts role, the phase worker of issue, in tx, as the promotion of a
// re-admitted tree's mid-phase member starts it (admit's startMidPhaseMembers): on the scope of the
// task of the role's step (workflow.Engine.PromotedScope), carrying no slot and naming no
// re-admission (workflow.Engine.StartPromotedWorker). It answers no hold: a start the engine
// holds raises no entry, and the boot's setup check fails the run on a claim left with none
// (standAtTheirEntries).
func versionNewsStartWorker(ctx context.Context, tx pgx.Tx, engine *workflow.Engine, issue record.Issue, role claim.Role) error {
	s, err := engine.PromotedScope(ctx, tx, issue, role)
	if err != nil {
		return fmt.Errorf("read the scope the %s of %s starts on: %w", role, issue.Key, err)
	}
	_, err = engine.StartPromotedWorker(ctx, tx, s, role, false, nil)
	return err
}
