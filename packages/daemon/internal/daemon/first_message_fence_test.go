package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestAFirstMessageStartRechecksTheTaskAndRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stop   bool
		remove bool
	}{
		{name: "the task stopped", stop: true},
		{name: "the role was removed", remove: true},
		{name: "the step is still in the legacy plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newAgentStartRig(t, false)
			putTwoStepPlan(t, rig)
			token := mustClaimToken(t, rig.issue.Key, claim.RoleReviewer)
			row := firstMessageRow(t, rig, token, time.Now())
			if err := store.Transact(context.Background(), rig.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				row.ID, err = rig.runner.records.EnqueueID(ctx, tx, row)
				return err
			}); err != nil {
				t.Fatalf("queue the first-message start: %v", err)
			}
			if err := store.Transact(context.Background(), rig.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				if tc.stop {
					return rig.runner.records.StopTask(ctx, tx, storedTaskID(t, tx, rig.runner.records, rig.issue.Key, 1, "p"), "the owner stopped it")
				}
				if !tc.remove {
					return nil
				}
				_, err := tx.Exec(ctx, `delete from retained_roles where issue = $1 and generation = 1 and task = 'p' and role = 'reviewer'`, rig.issue.Key)
				return err
			}); err != nil {
				t.Fatalf("change the task after its start was queued: %v", err)
			}
			var reads []string
			unavailable := errors.New("Dispatch workflow is unavailable")
			rig.runner.readAffectedIssue = func(_ context.Context, issue string) error {
				reads = append(reads, issue)
				if len(reads) == 1 {
					return unavailable
				}
				return nil
			}
			if err := rig.runner.execute(t.Context(), row); !errors.Is(err, unavailable) {
				t.Fatalf("run the old first-message start during a failed read = %v, want %v", err, unavailable)
			}
			if _, found := rig.runner.supervisor.Machine(token); found {
				t.Fatalf("the failed read let the old start create claim %s", token)
			}
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("run the old first-message start: %v", err)
			}
			if _, found := rig.runner.supervisor.Machine(token); found {
				t.Fatalf("the old first-message start created claim %s", token)
			}
			if want := []string{rig.issue.Key, rig.issue.Key}; !slices.Equal(reads, want) {
				t.Fatalf("old wake requested %v, want two reads of the affected issue %v", reads, want)
			}
		})
	}
}
