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

// relayPost is the kind of post a relayRig writes.
type relayPost int

const (
	relayMention relayPost = iota
	relayIssueMessage
	relayDirectMessage
)

// relayRig is a post on a fresh issue with the one delivery intent its write committed, to
// session:s1, which no relay has taken, and the server that wrote them.
type relayRig struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
	issue    string
	post     string
	kind     relayPost
	intent   model.DeliveryIntent
}

// newRelayRig writes, on a fresh issue of project, a post of kind to session:s1: a comment that
// mentions it, an issue message or a direct message.
func newRelayRig(t *testing.T, project string, kind relayPost) relayRig {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, project, "A relay behind its post's list", "A spec.\n")
	rig := relayRig{handler: handler, database: database, deps: deps, served: served, issue: issue.Key, kind: kind}
	switch kind {
	case relayMention:
		rig.post = createThreadComment(t, handler, issue.Key, map[string]any{
			"body": "A mention a relay sends.", "mentions": []map[string]any{{"target": "session:s1"}},
		}, "alice").ID
	case relayIssueMessage:
		rig.post = createIssueMessage(t, handler, issue.Key, map[string]any{
			"body": "A message a relay sends.", "target": "session:s1", "delivery": "btw",
		}, "alice").ID
	case relayDirectMessage:
		response := postAgentMessage(t, handler, "s1", map[string]any{"body": "A direct message a relay sends.", "delivery": "btw"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("send the direct message: %d %s", response.Code, response.Body.String())
		}
		rig.post = decodeBody[model.Message](t, response).ID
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
	if r.kind == relayMention {
		return "comment_deliveries"
	}
	return "message_deliveries"
}

// attemptWhere is the condition that names the rig's attempt in table, its post as $1.
func (r relayRig) attemptWhere() string {
	if r.kind == relayMention {
		return `comment_id = $1 and target = 'session:s1' and attempt = 1`
	}
	return `message_id = $1 and attempt = 1`
}

// loaded is the rig's intent as a relay of served holds it once it has read its post
// (relayedAttempt.load).
func (r relayRig) loaded(t *testing.T, served *server) relayedAttempt {
	t.Helper()
	attempt := served.relayedAttemptOf(r.intent)
	if found, err := attempt.load(context.Background()); err != nil || !found {
		t.Fatalf("load the post of the intent: found %t, %v", found, err)
	}
	return attempt
}

// claimed is the rig's intent as a relay of served holds it before its send: its post loaded and
// its attempt's claim taken (relayedAttempt.inspectAndClaim).
func (r relayRig) claimed(t *testing.T, served *server) (relayedAttempt, attemptClaim) {
	t.Helper()
	attempt := r.loaded(t, served)
	state, err := attempt.inspectAndClaim(context.Background())
	if err != nil || state.claim.claimedAt.IsZero() {
		t.Fatalf("claim the attempt: %+v, %v", state, err)
	}
	return attempt, state.claim
}

// row reads the rig's attempt as the database holds it committed: its state, its claim and the
// session it names ("" for none).
func (r relayRig) row(t *testing.T) (state string, claimed *time.Time, session string) {
	t.Helper()
	var named *string
	if err := r.database.Pool.QueryRow(context.Background(),
		`select state, claimed_at, nullif(session_id, '') from `+r.table()+` where `+r.attemptWhere(), r.post,
	).Scan(&state, &claimed, &named); err != nil {
		t.Fatalf("read the attempt: %v", err)
	}
	if named != nil {
		session = *named
	}
	return state, claimed, session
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
		name string
		kind relayPost
	}{{"mention", relayMention}, {"issue message", relayIssueMessage}} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRelayRig(t, "SETTLE", row.kind)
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
			if state, _, _ := rig.row(t); state != model.DeliveryStateSent {
				t.Fatalf("the attempt is %s after the settle, want %s", state, model.DeliveryStateSent)
			}
		})
	}
}
