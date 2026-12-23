package api

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// heldCommentList is what another writer of the comment list of issue holds through its commit:
// the issue's owner lock, and the list's comment_watermarks row, which that writer's commit locks
// as its deferred trigger raises the watermark (migration 20261106020619). A writer of the list's
// attempts that holds no owner lock meets that row at its own commit, inside its transaction; one
// that holds the owner first waits for the owner, outside its transaction, on statement.
func heldCommentList(issue, statement string) storetest.HeldWaitLock {
	return storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `select 1 from comment_watermarks where issue_key = $1 for update`, issue)
			return err
		},
		Statement: statement,
	}
}

// relayWriter is one transaction of the relay over a rig's attempt, named under the test hooks by
// prefix. ready brings the relay on served to the point where it makes that transaction, as
// relayIntent does, and answers the call that makes it under the context it is handed, which
// answers whether it wrote; wrote checks the attempt it left, given the attempt's claim before the
// call.
type relayWriter struct {
	name   string
	prefix string
	ready  func(t *testing.T, served *server, rig relayRig) func(ctx context.Context) bool
	wrote  func(t *testing.T, rig relayRig, claimedBefore *time.Time)
}

// claimWriter, settleWriter and their checks are the two transactions every relay makes, of
// either post kind.
var (
	claimWriter = relayWriter{
		name: "inspectAndClaim", prefix: RelayClaimApplicationName,
		ready: func(t *testing.T, served *server, rig relayRig) func(context.Context) bool {
			attempt := rig.loaded(t, served)
			return func(ctx context.Context) bool {
				state, err := attempt.inspectAndClaim(ctx)
				if err != nil {
					t.Errorf("claim the attempt: %v", err)
				}
				return !state.claim.claimedAt.IsZero()
			}
		},
		wrote: requireClaimRenewed,
	}
	settleWriter = relayWriter{
		name: "settleRelayIntent", prefix: RelaySettleApplicationName,
		ready: func(t *testing.T, served *server, rig relayRig) func(context.Context) bool {
			attempt, claim := rig.claimed(t, served)
			return func(ctx context.Context) bool {
				outcome, err := served.settleRelayIntent(ctx, rig.intent, attempt, relaySettle{
					claim: claim, intentState: model.IntentSent, attemptState: model.DeliveryStateSent, updateAttempt: true,
				}, model.Fence{})
				if err != nil {
					t.Errorf("settle the attempt: %v", err)
				}
				return outcome.Settled
			}
		},
		wrote: func(t *testing.T, rig relayRig, _ *time.Time) {
			if state, _, _ := rig.row(t); state != model.DeliveryStateSent {
				t.Fatalf("the attempt is %s after the settle, want %s", state, model.DeliveryStateSent)
			}
		},
	}
)

func requireClaimRenewed(t *testing.T, rig relayRig, before *time.Time) {
	t.Helper()
	if _, claimed, _ := rig.row(t); claimed == nil || before == nil || !claimed.After(*before) {
		t.Fatalf("the attempt is claimed at %v after the write, want after %v", claimed, before)
	}
}

func requireSession(want string) func(t *testing.T, rig relayRig, _ *time.Time) {
	return func(t *testing.T, rig relayRig, _ *time.Time) {
		t.Helper()
		if _, _, session := rig.row(t); session != want {
			t.Fatalf("the attempt names session %q after the write, want %q", session, want)
		}
	}
}

// commentRelayWriters are the comment relay's four transactions over a mention's attempt, each
// called as relayIntent calls it.
var commentRelayWriters = []relayWriter{
	claimWriter,
	{
		name: "recordCommentIntentResolution", prefix: RelayResolutionApplicationName,
		ready: func(t *testing.T, served *server, rig relayRig) func(context.Context) bool {
			attempt, claim := rig.claimed(t, served)
			comment := attempt.(*commentRelay).comment
			return func(ctx context.Context) bool {
				_, _, held, err := served.recordCommentIntentResolution(ctx, rig.intent, comment,
					resolvedToS1(rig.intent), claim, nil)
				if err != nil {
					t.Errorf("record the resolution: %v", err)
				}
				return held
			}
		},
		wrote: requireSession("s1"),
	},
	{
		name: "undoStoppedMentionResolution", prefix: RelayUndoApplicationName,
		ready: func(t *testing.T, served *server, rig relayRig) func(context.Context) bool {
			attempt, claim := rig.claimed(t, served)
			relay := attempt.(*commentRelay)
			recorded, _, held, err := served.recordCommentIntentResolution(context.Background(), rig.intent, relay.comment,
				resolvedToS1(rig.intent), claim, nil)
			if err != nil || !held {
				t.Fatalf("record the resolution the undo puts back: held %t, %v", held, err)
			}
			return func(ctx context.Context) bool {
				err := served.undoStoppedMentionResolution(ctx, rig.intent, relay.comment, relay.read, recorded)
				if err != nil {
					t.Errorf("put the resolution back: %v", err)
				}
				return err == nil
			}
		},
		wrote: requireSession(""),
	},
	settleWriter,
}

// resolvedToS1 is the listener's resolution of the intent's target to the live session s1.
func resolvedToS1(intent model.DeliveryIntent) ResolvedMention {
	s1 := "s1"
	return ResolvedMention{Target: intent.Target, Delivery: intent.Delivery, SessionID: &s1, attemptSessionID: s1}
}

// claimBefore is the rig's attempt's claim as the database holds it before a writer runs.
func claimBefore(t *testing.T, rig relayRig) *time.Time {
	t.Helper()
	_, claimed, _ := rig.row(t)
	return claimed
}

// Each transaction of the comment relay over a mention's attempt (commentRelayWriters) runs on a
// backend of its own while another transaction holds, past storetest.HeldWaitSpan, what a writer
// of the attempt holds through its commit: the list's owner and its watermark row, as every writer
// of this build holds them (heldCommentList); the attempt row alone, as an earlier build's sender
// holds it with no owner; and the watermark row alone, as the same sender's commit holds it. Each
// waits for it outside its transaction, on the hold's statement for it (store.OwnerHoldStatement,
// commentAttemptWait, store.CommentWatermarkWait), with no transaction of its own older than
// storetest.HeldWaitTransactionBound, and once it is let go writes the attempt, holding the list's
// owner, in another virtualtransaction than its waits.
//
//nolint:paralleltest // each row holds a wall-clock bound (storetest.HeldWaitTransactionBound) over a hold past 5 s.
func TestTheCommentRelaysTransactionsWaitForTheirAttemptsWritersOutsideThem(t *testing.T) {
	for _, held := range []struct {
		name string
		lock func(t *testing.T, rig relayRig) storetest.HeldWaitLock
	}{
		{"owner and watermark row", func(_ *testing.T, rig relayRig) storetest.HeldWaitLock {
			return heldCommentList(rig.issue, store.OwnerHoldStatement)
		}},
		{"attempt row", func(t *testing.T, rig relayRig) storetest.HeldWaitLock {
			return storetest.HeldWaitLock{Take: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select 1 from comment_deliveries where `+rig.attemptWhere()+` for no key update`, rig.post)
				return err
			}, Statement: commentAttemptWait}.Under(storetest.OwnerWitnessKey(t, rig.database, store.IssueOwner(rig.issue)))
		}},
		{"watermark row", func(t *testing.T, rig relayRig) storetest.HeldWaitLock {
			return storetest.HeldWaitLock{Take: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select 1 from comment_watermarks where issue_key = $1 for update`, rig.issue)
				return err
			}, Statement: store.CommentWatermarkWait}.Under(storetest.OwnerWitnessKey(t, rig.database, store.IssueOwner(rig.issue)))
		}},
	} {
		for _, row := range commentRelayWriters {
			t.Run(held.name+"/"+row.name, func(t *testing.T) {
				rig := newRelayRig(t, "LIST", relayMention)
				call, pid := oneConnectionServer(t, rig.deps)
				write := row.ready(t, call, rig)
				before := claimBefore(t, rig)
				lock := held.lock(t, rig).Writing("comment_deliveries")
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

// relayWriterNames is the prefix of the application_name each relay transaction that holds its
// attempt, and the claim renewal's and the adoption's, shows under the test hooks.
var relayWriterNames = []string{
	RelayClaimApplicationName, RelayPrepareApplicationName, RelayResolutionApplicationName,
	RelayUndoApplicationName, RelaySettleApplicationName, outbox.RenewalApplicationName,
	outbox.AdoptionApplicationName,
}

const namedBoot = "boot-7a"

func invocationName(prefix, boot string) *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + `:` + regexp.QuoteMeta(boot) + `:[1-9][0-9]*$`)
}

// Every test-hook writer's name, with the longest boot id and the largest seq, keeps within the 63
// bytes of an application_name Postgres keeps.
func TestEveryTestHookNameFitsAnApplicationName(t *testing.T) {
	t.Parallel()
	prefixes := append([]string{IssuePatchApplicationName, docs.SettlementApplicationName}, relayWriterNames...)
	for _, prefix := range prefixes {
		longest := prefix + ":" + strings.Repeat("b", store.TestHookBootMax) + ":18446744073709551615"
		if len(prefix) > store.TestHookPrefixMax || len(longest) > 63 {
			t.Errorf("the writer %s names an invocation in up to %d bytes, want at most 63", prefix, len(longest))
		}
	}
}
