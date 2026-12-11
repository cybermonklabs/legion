package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ownerActsAs is the daemon's one runtime.ActsAs, which both runtimes are given: for the token of
// an architect that is the owner of the issue it names (record.OwnerClaim), the role of the act
// that owner does now, whose App its slot holds (ownerSlotRole). It is the one list of the owner's
// acts: a merge forward asked of the owner, a step of its own plan, and its retro, the retro after
// its issue's close among them; the runtimes and the outbox read it here and restate it nowhere. It
// answers false for every other token, an issue the daemon does not record, and an issue whose
// owner is another claim.
func ownerActsAs(pool *store.Pool, records record.Store) runtime.ActsAs {
	return func(ctx context.Context, token claim.Token) (claim.Role, bool, error) {
		return ownerSlotRole(ctx, pool, records, token)
	}
}

// ownerSlotRole reads, in one read-only repeatable-read transaction, the role of the act token's
// owner does now, whose App its slot holds while it does it, and false where it does none: the role
// the record's ask names (record.MergeForward.Asked) while the pull request of one of the issue's
// tasks holds a merge forward asked of the owner that has not ended (record.OwnerActsForMerge), in
// a tree that does not linger, whatever place the owner works then, since the owner merges the base
// forward and pushes the issue branch as the agent of the task's implementation step would; else
// the role its place is done as on the owner's open run (record.OwnerActOfRun: a step of the key
// owner as the step's role and type, the owner's retro of its own run, the retro after the close
// among them, by the open retro the record holds). Each act's identity comes from the stored run it
// is done on, with the plan rows of that run's own generation, never from a later plan's role. So
// its slot holds that role's App while it does the act, and its own role's App again after. A token
// that is no architect's, or no issue's, or not the issue's owner, does nothing. It is read at each
// write of a slot's gh files that asks (runtime.SlotRole), and by the outbox before it tells the
// owner an act (ownerSlotHolds). The key is the token's own (claim.Token.IssueKey), and the owner
// check then holds the token to the issue's own project as well.
//
// Every role of a tree that lingers is suspended, and the owner's next launch writes its own App,
// so the linger is the daemon's to read beside the one predicate of the ask, which reads none.
func ownerSlotRole(ctx context.Context, pool *store.Pool, records record.Store, token claim.Token) (role claim.Role, found bool, err error) {
	key, issueToken := token.IssueKey()
	if !issueToken || !record.IsArchitectClaim(token) {
		return "", false, nil
	}
	err = store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		role, found, err = ownerSlotRoleTx(ctx, tx, records, *issue, token)
		return err
	})
	return role, found, err
}

// ownerSlotRoleTx is ownerSlotRole's read in tx, over issue as the caller read it there: the
// owner-step's own read of its slot (ownerSlotHolds) makes it in the transaction it reads the
// owner's act in, so both come from one snapshot.
func ownerSlotRoleTx(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, token claim.Token) (claim.Role, bool, error) {
	owner, err := record.OwnerClaim(issue)
	if err != nil || owner != token {
		return "", false, err
	}
	prs, err := records.TaskPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return "", false, err
	}
	for _, pr := range prs {
		if !record.OwnerActsForMerge(issue, &pr, owner) {
			continue
		}
		lingers, err := record.TreeLingers(ctx, records, tx, issue.Tree)
		if err != nil {
			return "", false, err
		}
		if !lingers {
			return pr.MergeForward.Asked(), true, nil
		}
		break
	}
	retro, err := records.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return "", false, err
	}
	runs, err := records.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return "", false, err
	}
	for _, run := range runs {
		if run.Claim != owner || run.Role != claim.RoleArchitect {
			continue
		}
		if role, found, err := ownerRunRoleTx(ctx, tx, records, issue, owner, run, retro); err != nil || found {
			return role, found, err
		}
	}
	return "", false, nil
}

// ownerRunRoleTx is the role whose App owner's slot holds for run, an open run of owner's claim as
// issue's architect, and whether run is an act of the owner at all (record.OwnerActOfRun), read in
// tx over the plan of run's own generation and retro, the owner's open retro of issue as the caller
// read it: the one read of an owner's act that the ask for a role's App (ownerSlotRole) and the
// owner-step's slot (ownerSlotHolds) share.
func ownerRunRoleTx(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, owner claim.Token, run record.Run, retro *record.RunRetro) (claim.Role, bool, error) {
	stored, err := records.Plan(ctx, tx, issue.Key, run.Ref.Generation())
	if err != nil {
		return "", false, err
	}
	role, found := record.OwnerActOfRun(issue, owner, run, stored, retro)
	return role, found, nil
}
