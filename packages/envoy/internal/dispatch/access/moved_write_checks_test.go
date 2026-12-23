package access

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks changes the state each moved write of access checks while the
// write waits for its lock outside its transaction, and requires the answer the changed state
// calls for (storetest.RunCheckCase).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, check := range []struct {
		row  string
		make func(t *testing.T) (*store.Store, storetest.CheckCase)
	}{
		{"store/S11", transferCheck},
		{"store/S12", tieCheck},
	} {
		t.Run(check.row, func(t *testing.T) {
			db, c := check.make(t)
			storetest.RunCheckCase(t, db, c)
		})
	}
}

// transferCheck: an operator's transfer of PUB from olga to carol waits for PUB's owner lock, whose
// holder makes carol a restricted member meanwhile. The transfer reads carol's member kind under
// the lock and refuses her; olga keeps PUB.
func transferCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := seedAccess(t)
	return db, storetest.CheckCase{
		Row:  "store/S11",
		Form: "BeginHolding",
		Lock: storetest.HeldOwner(store.ProjectOwner("PUB"), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			_, _, err := TransferProject(ctx, db.Pool, events.NewBroker(), "PUB", carol, model.Actor{Kind: "user", ID: "operator"})
			answer := storetest.CheckErr(err)
			if errors.Is(err, ErrOwnerNotAllowed) {
				answer = "owner-not-allowed"
			}
			var owner string
			if readErr := db.Pool.QueryRow(ctx, `select coalesce(owner, '') from projects where key = 'PUB'`).Scan(&owner); readErr != nil {
				owner = storetest.CheckErr(readErr)
			}
			return fmt.Sprintf("err=%s owner=%s", answer, owner)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update people set member_kind = 'restricted' where email = $1`, carol)
			return err
		},
		Want: "err=owner-not-allowed owner=" + olga,
	}
}

// tieCheck: a session's tie to carol waits for her sessions' lock, whose holder ties the same
// session meanwhile. The tie reads the pair under the lock and writes no second row.
func tieCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := storetest.Open(t)
	exclusive := sessionOwnerKey(carol)
	return db, storetest.CheckCase{
		Row:  "store/S12",
		Form: "BeginHolding",
		Lock: storetest.HeldWaitLock{
			Take: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, exclusive.Xact, exclusive.Args...)
				return err
			},
			Statement: sessionOwnerSharedKey(carol).Session,
		},
		Write: func(ctx context.Context) string {
			err := TieSession(ctx, db.Pool, "ses_checked", carol)
			var ties int
			if readErr := db.Pool.QueryRow(ctx, `select count(*) from session_owners where session_id = 'ses_checked' and login = $1`, carol).Scan(&ties); readErr != nil {
				return fmt.Sprintf("err=%s ties=%s", storetest.CheckErr(err), storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("err=%s ties=%d", storetest.CheckErr(err), ties)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into session_owners (session_id, login) values ('ses_checked', $1)`, carol)
			return err
		},
		Want: "err=nil ties=1",
	}
}
