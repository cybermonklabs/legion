package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// startedAgainAt ends the claim's run, as its root's linger ended the child's session, and starts the claim's next run
// from a start written at row, as the retro start after the child's own close does.
func startedAgainAt(ctx context.Context, machine *supervise.Machine, row int64) error {
	held := machine.Claim()
	if err := machine.Handle(ctx, supervise.RequestEnd{Claim: held.Token, Reason: "the tree of the child's root lingers", CutsTurn: true}); err != nil {
		return fmt.Errorf("end the claim's run: %w", err)
	}
	if err := machine.StartedBy(ctx, row, nil); err != nil {
		return fmt.Errorf("record the start at row %d: %w", row, err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: held.Token}); err != nil {
		return fmt.Errorf("spawn the claim's next run: %w", err)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: held.Token, Generation: generation},
		supervise.RequestRegister{Claim: held.Token, Generation: generation, Session: held.Session,
			SessionFile: "/tmp/" + strings.TrimPrefix(held.Session, "ses-") + ".jsonl"},
		supervise.RequestReady{Claim: held.Token, Generation: generation, Session: held.Session},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			return fmt.Errorf("handle %T of the claim's next run: %w", ev, err)
		}
	}
	if c := machine.Claim(); c.RunsNothing() || c.LastStartRow != row || c.Generation == held.Generation {
		return fmt.Errorf("the claim's next run is %s at generation %d from start row %d, want a run after generation %d from row %d",
			c.State, c.Generation, c.LastStartRow, held.Generation, row)
	}
	return nil
}

// The order: the root's linger ends and writes its tree's close of the child's agent at row 40. The child's own close
// comes after, and its retro starts the agent again from a start written at row 41; in the control, the agent's run
// started from row 39, before the close. Then the close reaches the agent. The close leaves the retro's later run;
// the close that reserves the tree's cleanup still ends a later run of an agent that is no retro, since the cleanup
// would wait for that run for ever.
func TestATreesCloseLeavesTheRunOfAStartWrittenAfterTheCloseWasDecided(t *testing.T) {
	t.Parallel()
	const tree, child = "LEGION-208", "LEGION-209"
	for _, tc := range []struct {
		name     string
		role     claim.Role
		reserved bool
		after    int64
		closes   bool
	}{
		{name: "the close of a lingering tree ends a run that started before it", role: claim.RoleImplementer, after: -1, closes: true},
		{name: "the close of a lingering tree leaves the retro that started after it", role: claim.RoleRetro, after: 1},
		{name: "the close that reserves the tree's cleanup ends a run that started before it", role: claim.RoleImplementer, reserved: true, after: -1, closes: true},
		{name: "the close that reserves the tree's cleanup leaves the retro that started after it", role: claim.RoleRetro, reserved: true, after: 1},
		// The cleanup's close of the claims no close row names (closeUnnamedTreeClaims) ends a worker that is no
		// retro, whose row's close was refused as outdated: the reserved cleanup would wait for it for ever.
		{name: "the close that reserves the tree's cleanup ends a worker's run that started after it", role: claim.RoleImplementer, reserved: true, after: 1, closes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			ended := time.Now().Add(-time.Minute)
			putOutboxIssue(t, pool, records, record.Issue{Key: tree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: tree, Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &ended})
			parent := tree
			putOutboxIssue(t, pool, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: tree, Parent: &parent, Title: child, Phase: phase.Done, Generation: 1, Status: "done", Rank: "V"})
			// The close row is queued, as every row the outbox runs is, so the cleanup reads which claim it names.
			closing := mustOutboxRow(t, child, record.SuperviseRequest{Op: "tree_close", Tree: tree, Role: tc.role,
				Generation: 1, Linger: 1}, time.Now())
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `select setval(pg_get_serial_sequence('outbox', 'id'), greatest(39, coalesce(max(id), 0))) from outbox`); err != nil {
					return err
				}
				var err error
				closing.ID, err = records.EnqueueID(ctx, tx, closing)
				return err
			}); err != nil {
				t.Fatalf("queue the tree's close of the child's agent: %v", err)
			}
			closeRow, startRow := closing.ID, closing.ID+tc.after
			var admitted []string
			if tc.reserved {
				admitted = []string{tree}
			}
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			token := launchedClaim(t, sup, tree, child, tc.role)
			machine, _ := sup.Machine(token)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
				trees: outboxTreeStore(t, pool, admitted...), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := startedAgainAt(t.Context(), machine, startRow); err != nil {
				t.Fatal(err)
			}
			started, endsBefore := machine.Claim(), endsOf(rt, token)

			err := runner.execute(t.Context(), closing)
			c := machine.Claim()
			if tc.closes {
				if err != nil || !c.RunsNothing() {
					t.Fatalf("the close at row %d = %v, and the agent whose run started at row %d is %s; want it done and the agent stopped",
						closeRow, err, startRow, c.State)
				}
				return
			}
			if c.RunsNothing() || c.Generation != started.Generation || endsOf(rt, token) != endsBefore {
				t.Fatalf("the agent is %s at generation %d after %d more stops or releases; want the retro's run from row %d at generation %d going on, and nothing of it ended",
					c.State, c.Generation, endsOf(rt, token)-endsBefore, startRow, started.Generation)
			}
			if err != nil {
				t.Fatalf("the close at row %d = %v, want it finished without acting: a wait runs it again for as long as the retro's run stands", closeRow, err)
			}
		})
	}
}
