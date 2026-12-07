package epochfence

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Revoker is the revocation a raise makes in its own transaction, and the raise's own audit row:
// the request machine's (requests.Machine), reached through this interface so this package
// imports no package that imports it.
type Revoker interface {
	// RevokeBelow ends inside tx each pending request, and revokes each live grant, of a lower
	// epoch than epoch of account and project, and answers what it revoked and ended.
	RevokeBelow(ctx context.Context, tx pgx.Tx, account, project string, epoch int64) (Revoked, error)
	// NoteRaised writes the raise's own audit row, legion_epoch.raised, inside tx.
	NoteRaised(ctx context.Context, tx pgx.Tx, account string, raised Raised) error
}

// Revoked is what a RevokeBelow revoked and ended, by id, and the grant-log lines of the rows it
// wrote, which Log writes once the raise's transaction has committed; a nil Log writes none.
type Revoked struct {
	Grants, Requests []string
	Log              func()
}

// Raised is a raise's answer: the project and the epoch its fence row holds now, and the grants
// it revoked and the pending requests it ended, by id. Retry is a raise to the epoch the row held
// already, which moved nothing and revoked nothing.
type Raised struct {
	Project       string
	Epoch         int64
	Retry         bool
	GrantsRevoked []string
	RequestsEnded []string
}

// raiseFence writes an account's fence row for a project at an epoch where it holds a lower one,
// or none; it moves no row that holds the epoch or a higher one, and locks the row either way.
const raiseFence = `insert into legion_epoch_fences (account, project, epoch) values ($1, $2, $3)
	on conflict (account, project) do update set epoch=excluded.epoch, raised_at=now()
	where legion_epoch_fences.epoch < excluded.epoch`

// Raise raises account's fence for e's project to e's epoch in one transaction. It writes the row
// where it holds a lower epoch, or none, then reads it FOR UPDATE: a higher epoch there is a
// *Refusal of StaleEpoch, which writes nothing; the same epoch, where nothing moved, is the retry
// of a raise that committed, which revokes nothing. Where the row moved, revoke.RevokeBelow
// revokes and ends what the older epochs of the account and project still hold and
// revoke.NoteRaised writes legion_epoch.raised, both in the transaction that moves the row, so
// they commit with it or not at all; the grant-log lines of what it revoked are written once it
// commits.
//
// A write of the account and project that read the row before the raise holds the row's share
// lock until it commits, so the raise waits for it and revokes what it wrote; one that reads the
// row after waits for the raise and reads the raised epoch (Check).
func Raise(ctx context.Context, pool *pgxpool.Pool, account string, e Epoch, revoke Revoker) (Raised, error) {
	if account == "" {
		return Raised{}, errors.New("epochfence: a raise names the account whose fence it moves")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Raised{}, err
	}
	defer tx.Rollback(ctx)
	moved, err := tx.Exec(ctx, raiseFence, account, e.Project, e.Value)
	if err != nil {
		return Raised{}, err
	}
	var fence int64
	if err := tx.QueryRow(ctx, fenceRead+` for update`, account, e.Project).Scan(&fence); err != nil {
		return Raised{}, err
	}
	raised := Raised{Project: e.Project, Epoch: e.Value}
	switch {
	case fence > e.Value:
		return Raised{}, &Refusal{Code: StaleEpoch, Project: e.Project, Sent: e.Value, Fence: fence}
	case moved.RowsAffected() == 0:
		raised.Retry = true
		return raised, nil
	}
	revoked, err := revoke.RevokeBelow(ctx, tx, account, e.Project, e.Value)
	if err != nil {
		return Raised{}, err
	}
	raised.GrantsRevoked, raised.RequestsEnded = revoked.Grants, revoked.Requests
	if err := revoke.NoteRaised(ctx, tx, account, raised); err != nil {
		return Raised{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Raised{}, err
	}
	if revoked.Log != nil {
		revoked.Log()
	}
	return raised, nil
}
