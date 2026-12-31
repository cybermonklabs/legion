package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// closeUnnamedTreeClaims closes each running claim of tree that no close row names. The linger queues one
// tree_close row for each claim it reads at its expiry (workflow's closeTreeRows), and each row closes only the
// claim it names. A worker stored after that read, whose launch check passed before the cleanup was reserved,
// is in no row, and the cleanup waits while it runs (store's pendingTreeClaims), so without this close it
// would wait for ever. The reservation refuses every later launch into the tree, so once it is held the
// claims of the tree are all the claims the tree will have. Each claim is closed as a row's close closes it:
// its session ends, and the claim stays queued with its session, so nothing is dropped. The claims of an issue
// that has left the tree are left to the stops of that issue's own rows, and the claims of a member the linger
// leaves running are left running, as the linger leaves them (workflow's leftRunning). A close row decided before
// the start row of the claim's run does not count as naming it: the machine refuses that row's close as outdated
// (RequestTreeClose.DecidedAt), so this close ends that run, decided now, after its start. A retro is left to its own
// ends: a closed issue's retro starts after its tree's close rows were written, and the cleanup waits for it.
func (r *outbox) closeUnnamedTreeClaims(ctx context.Context, tree string, linger uint64) error {
	named := map[claim.Token]int64{}
	members := map[string]bool{}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		clear(named)
		clear(members)
		closes, err := r.records.TreeCloses(ctx, tx, tree)
		if err != nil {
			return err
		}
		for _, row := range closes {
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
			}
			request, ok := payload.(record.SuperviseRequest)
			if !ok {
				return fmt.Errorf("outbox row %d of kind %s decodes to %T", row.ID, row.Kind, payload)
			}
			token, _, err := claim.ResolveSlot(r.project, row.Issue, request.Role, request.Claim)
			if err != nil {
				return fmt.Errorf("derive claim for outbox row %d: %w", row.ID, err)
			}
			if at, seen := named[token]; !seen || row.ID > at {
				named[token] = row.ID
			}
		}
		issues, err := r.records.TreeIssues(ctx, tx, tree)
		if err != nil {
			return err
		}
		spared, err := r.records.SparedThroughLinger(ctx, tx, record.Issue{Key: tree, Generation: linger})
		if err != nil {
			return err
		}
		for _, member := range issues {
			if spared[member.Key] && member.StoppedBy == "" && record.InWorkflow(member) {
				continue
			}
			members[member.Key] = true
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the claims that the close rows of tree %s name: %w", tree, err)
	}
	for _, member := range slices.Sorted(maps.Keys(members)) {
		unnamed := r.claimsOfIssueWhere(member, func(c supervise.Claim) bool {
			at, seen := named[c.Token]
			return c.Tree == tree && !c.Over && !c.RunsNothing() && c.Role != claim.RoleRetro && (!seen || at > 0 && c.LastStartRow > at)
		})
		for _, machine := range unnamed {
			held := machine.Published()
			r.logger().Info("outbox tree close stops a claim that no close row names; the cleanup of its tree waits for it",
				"tree", tree, "issue", member, "claim", held.Token, "state", held.State)
			err := machine.Handle(ctx, supervise.RequestTreeClose{Claim: held.Token}.In(tree))
			if errors.Is(err, supervise.ErrEndOutdated) {
				// The claim moved out of the tree since it was read: nothing it runs is this close's to end.
				continue
			}
			if err != nil {
				return fmt.Errorf("close the tree of claim %s, which no close row names: %w", held.Token, err)
			}
		}
	}
	return nil
}
