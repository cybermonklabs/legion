package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestAStopForChildrenOfAnIssueWhoseKeyNamesNoClaimNamesNone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const key = "LEGION-LINGER"
	seedAt(t, pool, stepRootOf(t, pool, key, phase.Implementing), phase.Implementing)
	engine := readsAfter(3 * time.Minute)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := record.NewStore().Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		moved, err := engine.StopForChildren(ctx, tx, *issue, []record.OpenChild{{Key: "LEGION-209", Status: "todo"}}, nil)
		if err == nil && !moved {
			return fmt.Errorf("the stop left %s in %s, want it moved to awaiting_children", key, issue.Phase)
		}
		return err
	}); err != nil {
		t.Fatalf("the stop of %s for LEGION-209: %v", key, err)
	}
	var retired []record.SuperviseRequest
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindSupervise)) {
		var request record.SuperviseRequest
		if err := json.Unmarshal(row.payload, &request); err != nil {
			t.Fatalf("decode supervise row %d: %v", row.id, err)
		}
		if request.Op == "retire_task" {
			retired = append(retired, request)
		}
	}
	if len(retired) != 1 || retired[0].Role != claim.RoleImplementer || retired[0].Claim != "" {
		t.Fatalf("the stop's retire rows = %+v, want one of the implementer's task naming no claim", retired)
	}
	if ended := cwPhaseEnded(t, pool, key); len(ended) != 1 || ended[0].Role != claim.RoleImplementer || ended[0].Claim != "" {
		t.Fatalf("the stop's phase-ended messages = %+v, want one to the implementer naming no claim", ended)
	}
}
