package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// messageRelayWriters are the message relay's five transactions over a message's attempt, each
// called as relayIntent calls it.
var messageRelayWriters = []relayWriter{
	claimWriter,
	{
		name: "prepareMessageIntentSend", prefix: RelayPrepareApplicationName,
		ready: func(t *testing.T, served *server, rig relayRig) func(context.Context) bool {
			attempt, claim := rig.claimed(t, served)
			relay := attempt.(*messageRelay)
			return func(ctx context.Context) bool {
				_, held, err := served.prepareMessageIntentSend(ctx, rig.intent, relay.message,
					resolvedToS1(rig.intent), claim, relay.urgency, relay.connectedOnly)
				if err != nil {
					t.Errorf("prepare the send: %v", err)
				}
				return held
			}
		},
		wrote: requireSession("s1"),
	},
	{
		name: "renewMessageIntentClaim", prefix: RelayPrepareApplicationName,
		ready: func(t *testing.T, served *server, rig relayRig) func(context.Context) bool {
			attempt, claim := rig.claimed(t, served)
			relay := attempt.(*messageRelay)
			pending := pendingMessageDelivery{attemptClaim: claim, resolved: resolvedToS1(rig.intent)}
			return func(ctx context.Context) bool {
				_, held, err := served.renewMessageIntentClaim(ctx, relay.message, pending, rig.intent.ID)
				if err != nil {
					t.Errorf("re-check the claim: %v", err)
				}
				return held
			}
		},
		wrote: requireClaimRenewed,
	},
	{
		name: "unpinStoppedMessageIntent", prefix: RelayUndoApplicationName,
		ready: func(t *testing.T, served *server, rig relayRig) func(context.Context) bool {
			attempt, claim := rig.claimed(t, served)
			relay := attempt.(*messageRelay)
			pending, held, err := served.prepareMessageIntentSend(context.Background(), rig.intent, relay.message,
				resolvedToS1(rig.intent), claim, relay.urgency, relay.connectedOnly)
			if err != nil || !held {
				t.Fatalf("prepare the send the undo takes back: held %t, %v", held, err)
			}
			return func(ctx context.Context) bool {
				err := served.unpinStoppedMessageIntent(ctx, rig.intent, relay.message, "", pending)
				if err != nil {
					t.Errorf("take the pinned session back: %v", err)
				}
				return err == nil
			}
		},
		wrote: requireSession(""),
	},
	settleWriter,
}

// relationWitnessKey is table's relation lock in the write witness's form, the one key a protected
// write of a transaction that holds no advisory key shows (storetest.HeldWaitLock.Under).
func relationWitnessKey(t *testing.T, database *store.Store, table string) string {
	t.Helper()
	var key string
	if err := database.Pool.QueryRow(t.Context(), `select 'relation/' || $1::regclass::oid`, table).Scan(&key); err != nil {
		t.Fatalf("read %s's relation key: %v", table, err)
	}
	return key
}

// heldMessageAttempt is an earlier build's sender's hold of the rig's attempt row, which it takes
// with no owner from its update to its commit.
func heldMessageAttempt(rig relayRig) storetest.HeldWaitLock {
	return storetest.HeldWaitLock{Take: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select 1 from message_deliveries where `+rig.attemptWhere()+` for no key update`, rig.post)
		return err
	}, Statement: messageAttemptWait}
}

// Each transaction of the message relay over a message's attempt (messageRelayWriters) runs on a
// backend of its own while another transaction holds, past storetest.HeldWaitSpan, what a writer
// of the attempt holds through its commit: for an issue message, the issue's owner, as every
// writer of this build holds it, and the attempt row alone, as an earlier build's sender holds it;
// for a direct message, which has no owner, the attempt row. Each waits for it outside its
// transaction, on the hold's statement for it (store.OwnerHoldStatement, messageAttemptWait),
// with no transaction of its own older than storetest.HeldWaitTransactionBound, and once it is let
// go writes the attempt in another virtualtransaction than its waits.
//
//nolint:paralleltest // each row holds a wall-clock bound (storetest.HeldWaitTransactionBound) over a hold past 5 s.
func TestTheMessageRelaysTransactionsWaitForTheirAttemptsWritersOutsideThem(t *testing.T) {
	for _, held := range []struct {
		name string
		kind relayPost
		lock func(t *testing.T, rig relayRig) storetest.HeldWaitLock
	}{
		{"issue message/owner", relayIssueMessage, func(_ *testing.T, rig relayRig) storetest.HeldWaitLock {
			return storetest.HeldOwner(store.IssueOwner(rig.issue), store.OwnerHoldStatement)
		}},
		{"issue message/attempt row", relayIssueMessage, func(t *testing.T, rig relayRig) storetest.HeldWaitLock {
			return heldMessageAttempt(rig).Under(storetest.OwnerWitnessKey(t, rig.database, store.IssueOwner(rig.issue)))
		}},
		{"direct message/attempt row", relayDirectMessage, func(t *testing.T, rig relayRig) storetest.HeldWaitLock {
			return heldMessageAttempt(rig).Under(relationWitnessKey(t, rig.database, "message_deliveries"))
		}},
	} {
		for _, row := range messageRelayWriters {
			t.Run(held.name+"/"+row.name, func(t *testing.T) {
				rig := newRelayRig(t, "MSG", held.kind)
				call, pid := oneConnectionServer(t, rig.deps)
				write := row.ready(t, call, rig)
				before := claimBefore(t, rig)
				lock := held.lock(t, rig).Writing("message_deliveries")
				wrote, samples := storetest.HoldPastTries(t, rig.database, pid, lock, func() bool { return write(context.Background()) })
				samples.RequireOutside(t, lock.Statement)
				if !wrote {
					t.Fatal("the relay's transaction answered that it wrote nothing once the lock was let go")
				}
				row.wrote(t, rig, before)
			})
		}
	}
}
