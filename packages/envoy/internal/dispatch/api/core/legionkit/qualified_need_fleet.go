package legionkit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
)

// A plan need into another issue adds an edge between two issues to the wait graph
// (workflowstore.NewDependencyGraph) that no issue link holds. pmdoc.CanIntroduceQualifiedPlanNeed
// decides whether this build may write such a need. packages/envoy/ARCHITECTURE.md adds the fleet:
// every replica must read those needs, and its plan writer and relationship writer must check the
// same graph under the same locks. Block schema 25 is the first whose relationship writer
// (assertNoWaitPath) walks plan needs beside issue links; a process below it accepts a blocked_by or
// parent link that closes a cycle through such a need. So this build adds a need into another issue,
// and grants a task that needs another issue's work, only while no process below 25 serves.
//
// Activation records the deployment owner's proof that earlier processes have stopped or been
// fenced. A missing or expired registration cannot supply that proof. Once activation commits,
// the registry refuses incompatible starts even if every cross-issue need is later removed.
const qualifiedNeedReaderFloor = 25

// QualifiedNeedText says, for both plan routes' descriptions, when a plan write adds a need into
// another issue (resolvePlanNeed). The build's own gate, pmdoc.CanIntroduceQualifiedPlanNeed,
// compares the block schema it runs with the issue_tree_creatable_since that blocks.json gives
// plan_task needs. That number moves, so the text does not name it.
var QualifiedNeedText = fmt.Sprintf("A task can keep a need into another issue that it holds in the selected plan. "+
	"Dispatch adds a new need into another issue, of a task or of a whole issue, only when the block schema it runs "+
	"lets it write one. The deployment must also confirm that every Dispatch process that serves this database runs "+
	"block schema %d or later. Otherwise the write is 400 PLAN_INPUT. ", qualifiedNeedReaderFloor)

func QualifiedNeedFleetSharesGraph(ctx context.Context, tx pgx.Tx) (bool, error) {
	var shares bool
	if err := tx.QueryRow(ctx, `select public.qualified_need_fleet_shares_graph($1)`, processes.PruneAge.Seconds()).Scan(&shares); err != nil {
		return false, fmt.Errorf("read whether every Dispatch process serving checks plan needs and issue links as one graph: %w", err)
	}
	return shares, nil
}

func QualifiedNeedActivationMissing() string {
	return fmt.Sprintf("the deployment has not confirmed that every Dispatch process serving this database runs block schema %d or later",
		qualifiedNeedReaderFloor)
}
