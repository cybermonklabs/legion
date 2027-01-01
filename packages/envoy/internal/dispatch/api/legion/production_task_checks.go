package legion

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// productionTaskHold gives the reason the issue's generated production tasks are not ready, or ""
// while the checks verified close reads from its Verification configure work after the merge
// (checkkit.ConfiguresPostMergeWork).
func (s *Server) productionTaskHold(ctx context.Context, q core.Queryer, issue string) (string, error) {
	artifact, held, err := checkkit.Of(s.Server).VerificationDocument(ctx, q, issue, "")
	if err != nil {
		return "", err
	}
	if !held {
		return fmt.Sprintf("it has no check to run: %s has no Verification document", issue), nil
	}
	checks, err := checkkit.RequiredCheckBlocksOf(ctx, q, s.Deps.Docs, artifact)
	if err != nil {
		return "", err
	}
	if !checkkit.ConfiguresPostMergeWork(checks) {
		return fmt.Sprintf("it has no check to run: the Verification of %s lists no after_merge or default_branch check without a ci_check", issue), nil
	}
	return "", nil
}

func (s *Server) holdProductionTasks(ctx context.Context, workflow *workflowstore.TaskWorkflow) {
	var ready []*workflowstore.TaskSlot
	for i := range workflow.Tasks {
		if slot := &workflow.Tasks[i]; slot.Ready && workflowstore.IsGeneratedProductionTask(slot.Key) {
			ready = append(ready, slot)
		}
	}
	if len(ready) == 0 {
		return
	}
	reason, err := s.productionTaskHold(ctx, s.Deps.Store.Pool, workflow.Issue)
	if err != nil {
		slog.Warn("dispatch: hold the generated production tasks of an issue whose Verification checks could not be read", "issue", workflow.Issue, "error", err)
	} else if reason == "" {
		return
	}
	for _, slot := range ready {
		slot.Ready = false
		if err == nil {
			slog.Info("dispatch: a generated production task is not ready", "issue", workflow.Issue, "task", slot.Key, "reason", reason)
		}
	}
}

// confirmProductionTake refuses a new grant of a generated production task that has no check to
// run. It reads the Verification once, in the take's transaction under the issue's owner lock, which
// approvals of the document also take. It holds no lock against other writes of the document or the
// project's gates. An edit that lands around the take can grant one task whose check it removed,
// which holds no close because closeProductionChecks reads the same predicate at the close, or refuse
// a take whose check it added, which the next workflow read offers again.
func (s *Server) confirmProductionTake(ctx context.Context, tx pgx.Tx, issue, task string) error {
	reason, err := s.productionTaskHold(ctx, tx, issue)
	if err != nil {
		return err
	}
	if reason != "" {
		return core.Errorf(apicode.RunReportConflict, "%s is not ready: %s", task, reason)
	}
	return nil
}
