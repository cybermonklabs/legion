package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// relayRig is a post on a fresh issue with the one delivery intent its write committed, to
// session:s1, which no relay has taken, and the server that wrote them.
type relayRig struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	issue    string
	post     string
	message  bool
	intent   model.DeliveryIntent
}

// newRelayRig writes, on a fresh issue of project, a comment that mentions session:s1, or, where
// message is set, an issue message to session:s1.
func newRelayRig(t *testing.T, project string, message bool) relayRig {
	t.Helper()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, project, "A relay behind its post's list", "A spec.\n")
	rig := relayRig{handler: handler, database: database, deps: deps, issue: issue.Key, message: message}
	if message {
		rig.post = createIssueMessage(t, handler, issue.Key, map[string]any{
			"body": "A message a relay sends.", "target": "session:s1", "delivery": "btw",
		}, "alice").ID
	} else {
		rig.post = createThreadComment(t, handler, issue.Key, map[string]any{
			"body": "A mention a relay sends.", "mentions": []map[string]any{{"target": "session:s1"}},
		}, "alice").ID
	}
	intents := intentsOf(t, database, rig.post)
	if len(intents) != 1 {
		t.Fatalf("the post committed %d delivery intents, want one: %+v", len(intents), intents)
	}
	rig.intent = intents[0]
	return rig
}

// table is the attempt table of the rig's post.
func (r relayRig) table() string {
	if r.message {
		return "message_deliveries"
	}
	return "comment_deliveries"
}

// claimed is the rig's intent as a relay of served holds it before its send: its post loaded and
// its attempt's claim taken (relayedAttempt.load, inspectAndClaim).
func (r relayRig) claimed(t *testing.T, served *server) (relayedAttempt, attemptClaim) {
	t.Helper()
	ctx := context.Background()
	attempt := served.relayedAttemptOf(r.intent)
	if found, err := attempt.load(ctx); err != nil || !found {
		t.Fatalf("load the post of the intent: found %t, %v", found, err)
	}
	state, err := attempt.inspectAndClaim(ctx)
	if err != nil || state.claim.claimedAt.IsZero() {
		t.Fatalf("claim the attempt: %+v, %v", state, err)
	}
	return attempt, state.claim
}

// attemptState is the state of the rig's attempt as the database holds it committed.
func (r relayRig) attemptState(t *testing.T) string {
	t.Helper()
	read := `select state from comment_deliveries where comment_id = $1 and attempt = 1`
	if r.message {
		read = `select state from message_deliveries where message_id = $1 and attempt = 1`
	}
	var state string
	if err := r.database.Pool.QueryRow(context.Background(), read, r.post).Scan(&state); err != nil {
		t.Fatalf("read the attempt's state: %v", err)
	}
	return state
}

// A relay's settle writes the attempt and appends its receipt on the post's owner, which every
// other writer of the post's issue holds through its commit. Here that owner is held past
// storetest.HeldWaitSpan while a relay settles a mention and an issue message it claimed, each
// on a backend of its own: each waits for the owner on its hold's statement with no transaction
// of its own older than storetest.HeldWaitTransactionBound, and once the owner is let go writes
// the attempt in another virtualtransaction than its waits.
//
//nolint:paralleltest // each row holds a wall-clock bound (storetest.HeldWaitTransactionBound) over a hold past 5 s.
func TestARelaysSettleWaitsForItsPostsOwnerOutsideItsTransaction(t *testing.T) {
	for _, row := range []struct {
		name    string
		message bool
	}{{"mention", false}, {"issue message", true}} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRelayRig(t, "SETTLE", row.message)
			call, pid := oneConnectionServer(t, rig.deps)
			attempt, claim := rig.claimed(t, call)
			lock := storetest.HeldOwner(store.IssueOwner(rig.issue), store.OwnerHoldStatement).Writing(rig.table())
			failure, samples := storetest.HoldPastTries(t, rig.database, pid, lock, func() error {
				_, err := call.settleRelayIntent(context.Background(), rig.intent, attempt, relaySettle{
					claim: claim, intentState: model.IntentSent, attemptState: model.DeliveryStateSent, updateAttempt: true,
				}, model.Fence{})
				return err
			})
			samples.RequireOutside(t, store.OwnerHoldStatement)
			if failure != nil {
				t.Fatalf("settle once the owner was let go: %v", failure)
			}
			if state := rig.attemptState(t); state != model.DeliveryStateSent {
				t.Fatalf("the attempt is %s after the settle, want %s", state, model.DeliveryStateSent)
			}
		})
	}
}
