package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// movedWriteCasesRelay are the cases of the relay census slice's writes in this package. The
// relay's fenced writes of an intent alone (relay/R16, relay/R17) wait for the publisher hold's row
// on the outbox's fence, so their cases are in the outbox package's table.
var movedWriteCasesRelay = []movedWriteCase{
	{"relay/R1", mentionRetryClaimCheck},
	{"relay/R2", commentReplyCheck},
	{"relay/R3", undeliverableMentionCheck},
	{"relay/R4", messageRetryClaimCheck},
	{"relay/R5", messageReplyCheck},
	{"relay/R6", mergeBotTellCheck},
	{"relay/R7", deliveryRankCutoverCheck},
	{"relay/R8", commentRelayClaimCheck},
	{"relay/R9", commentRelayResolutionCheck},
	{"relay/R10", commentRelayUndoCheck},
	{"relay/R11", messageRelayClaimCheck},
	{"relay/R12", messageRelayPrepareCheck},
	{"relay/R13", messageRelayRenewalCheck},
	{"relay/R14", messageRelayUnpinCheck},
	{"relay/R15", relaySettleCheck},
}

// relayRefusal is err as a direct call's answer names it: the status and the code /api/v1 answers
// a refusal with, else err itself (storetest.CheckErr).
func relayRefusal(err error) string {
	var refusal *apiError
	if errors.As(err, &refusal) {
		return fmt.Sprintf("status=%d code=%s", refusal.code.V1Status(), refusal.code.V1Name())
	}
	return "err=" + storetest.CheckErr(err)
}

// relayRouteAnswer is a route's answer as a case names it: its status and the code its body names.
func relayRouteAnswer(response *httptest.ResponseRecorder) string {
	var body apiErrorBody
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	return fmt.Sprintf("status=%d code=%s", response.Code, body.Code)
}

// attemptLine is the rig's attempt as a case's answer names it: its state and the session it
// names.
func (r relayRig) attemptLine(ctx context.Context) string {
	var state string
	var session *string
	if err := r.database.Pool.QueryRow(ctx,
		`select state, nullif(session_id, '') from `+r.table()+` where `+r.attemptWhere(), r.post,
	).Scan(&state, &session); err != nil {
		return "attempt=" + storetest.CheckErr(err)
	}
	named := "none"
	if session != nil {
		named = *session
	}
	return fmt.Sprintf("state=%s session=%s", state, named)
}

// attemptCount is how many attempts the rig's post has, as a case's answer names it.
func (r relayRig) attemptCount(ctx context.Context) string {
	column := "comment_id"
	if r.kind != relayMention {
		column = "message_id"
	}
	var attempts int
	if err := r.database.Pool.QueryRow(ctx, `select count(*) from `+r.table()+` where `+column+` = $1`, r.post).Scan(&attempts); err != nil {
		return "attempts=" + storetest.CheckErr(err)
	}
	return fmt.Sprintf("attempts=%d", attempts)
}

// claimElsewhere gives the rig's attempt a live claim of another sender, one the intent does not
// carry, in the holder's transaction.
func (r relayRig) claimElsewhere(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `update `+r.table()+` set claimed_at = clock_timestamp() where `+r.attemptWhere(), r.post)
	return err
}

// deletePost deletes the rig's post in the holder's transaction, as its author's delete does.
func (r relayRig) deletePost(ctx context.Context, tx pgx.Tx) error {
	statement := `update comments set deleted_at = now() where id = $1`
	if r.kind != relayMention {
		statement = `update messages set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb, body = '' where id = $1`
	}
	_, err := tx.Exec(ctx, statement, r.post)
	return err
}

// mentionRetryClaimCheck: a mention's Retry claims its attempt holding the comment's owner, whose
// holder deletes the comment meanwhile. The claim reads the comment under the owner lock and
// refuses the Retry, opening no attempt.
func mentionRetryClaimCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRelayRig(t, "RELAY", relayMention)
	comment := rig.loaded(t, rig.served).(*commentRelay).comment
	target := ResolvedMention{Target: rig.intent.Target, Delivery: rig.intent.Delivery}
	return rig.database, storetest.CheckCase{
		Row:  "relay/R1",
		Form: "beginHolding",
		Lock: heldIssueOwner(rig.issue),
		Write: func(ctx context.Context) string {
			_, err := rig.served.claimCommentDeliveryAttemptOnce(ctx, comment, target, model.Actor{Kind: "user", ID: "alice"},
				func(context.Context, pgx.Tx, claimedCommentDelivery) error { return nil })
			return relayRefusal(err) + " " + rig.attemptCount(ctx)
		},
		Change: rig.deletePost,
		Want:   "status=409 code=POST_DELETED attempts=1",
	}
}

// commentReplyCheck: the mentioned session's reply to its delivery waits for the comment's owner,
// whose holder deletes the comment meanwhile. The reply reads the comment under the owner lock and
// is refused.
func commentReplyCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRelayRig(t, "RELAY", relayMention)
	return rig.database, storetest.CheckCase{
		Row:  "relay/R2",
		Form: "beginCommentHolding",
		Lock: heldIssueOwner(rig.issue),
		Write: func(context.Context) string {
			return relayRouteAnswer(bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+rig.post+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "The reply a delete overtakes.",
			}))
		},
		Change: rig.deletePost,
		Want:   "status=409 code=POST_DELETED",
	}
}

// undeliverableMentionCheck: the delivery sweep settles a mention attempt whose comment no longer
// mentions its target, holding the comment's owner, whose holder gives the attempt a sender's live
// claim meanwhile. The settle's guard reads the claim and leaves the attempt pending.
func undeliverableMentionCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRelayRig(t, "RELAY", relayMention)
	ctx := context.Background()
	if _, err := rig.database.Pool.Exec(ctx, `delete from comment_mentions where comment_id = $1 and target = $2`, rig.post, rig.intent.Target); err != nil {
		t.Fatalf("take the mention out of the comment: %v", err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `update comment_deliveries set claimed_at = null where `+rig.attemptWhere(), rig.post); err != nil {
		t.Fatalf("free the attempt's claim: %v", err)
	}
	undeliverable := undeliverableAttempt{attempt: 1, commentID: rig.post, target: rig.intent.Target, cause: undeliverableMentionGone}
	return rig.database, storetest.CheckCase{
		Row:  "relay/R3",
		Form: "beginHolding",
		Lock: heldIssueOwner(rig.issue),
		Write: func(ctx context.Context) string {
			settled, err := rig.served.settleUndeliverableMentionOnce(ctx, undeliverable)
			return fmt.Sprintf("err=%s settled=%t %s", storetest.CheckErr(err), settled, rig.attemptLine(ctx))
		},
		Change: rig.claimElsewhere,
		Want:   "err=nil settled=false state=pending session=none",
	}
}

// messageRetryClaimCheck: a message's Retry claims its attempt holding the issue's owner, whose
// holder deletes the message meanwhile. The claim reads the message under the owner lock and
// refuses the Retry, opening no attempt.
func messageRetryClaimCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRelayRig(t, "RELAY", relayIssueMessage)
	message := rig.loaded(t, rig.served).(*messageRelay).message
	return rig.database, storetest.CheckCase{
		Row:  "relay/R4",
		Form: "beginHolding",
		Lock: heldIssueOwner(rig.issue),
		Write: func(ctx context.Context) string {
			err := rig.served.recordPendingMessageDelivery(ctx, message, model.Actor{Kind: "user", ID: "alice"}, "btw",
				func(context.Context, pgx.Tx, pendingMessageDelivery, *model.MessageDelivery) error { return nil })
			return relayRefusal(err) + " " + rig.attemptCount(ctx)
		},
		Change: rig.deletePost,
		Want:   "status=409 code=POST_DELETED attempts=1",
	}
}

// messageReplyCheck: the session's reply to its delivery of an issue message waits for the issue's
// owner, whose holder deletes the message meanwhile. The reply reads the message again under the
// owner lock and is refused.
func messageReplyCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRelayRig(t, "RELAY", relayIssueMessage)
	return rig.database, storetest.CheckCase{
		Row:  "relay/R5",
		Form: "beginMessageHolding",
		Lock: heldIssueOwner(rig.issue),
		Write: func(context.Context) string {
			return relayRouteAnswer(bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+rig.post+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "The reply a delete overtakes.",
			}))
		},
		Change: rig.deletePost,
		Want:   "status=409 code=POST_DELETED",
	}
}

// mergeBotTellCheck: the merge bot's tell of a departure waits for its issue's owner, whose holder
// records the same departure's tell meanwhile, as another process's teller does. The tell finds it
// recorded and writes neither a second record nor a comment.
func mergeBotTellCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	teller, database, left := newTellerCase(t, mergebot.ModeStage)
	return database, storetest.CheckCase{
		Row:  "relay/R6",
		Form: "RunHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(left.IssueKey), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			told, err := teller.Tell(ctx, left)
			var tells, commented int
			if readErr := database.Pool.QueryRow(ctx, `
				select count(*), count(comment_id) from merge_bot_tells where repo = $1 and number = $2 and head = $3 and staging = $4`,
				left.Repo, left.Number, left.Head, left.Staging).Scan(&tells, &commented); readErr != nil {
				return fmt.Sprintf("err=%s told=%t tells=%s", storetest.CheckErr(err), told, storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("err=%s told=%t tells=%d commented=%d", storetest.CheckErr(err), told, tells, commented)
		},
		Change: changing(`insert into merge_bot_tells (repo, number, head, staging) values ($1, $2, $3, $4)`,
			left.Repo, left.Number, left.Head, left.Staging),
		Want: "err=nil told=false tells=1 commented=0",
	}
}

// relayCutoverCommit is the build the delivery-rank cutover case's one live process serves.
const relayCutoverCommit = "2878287828782878287828782878287828782878"

// deliveryRankCutoverCheck: the startup announcer's delivery-rank cutover finds PLAIN's owner held
// and waits for it outside the announcing transaction, while its holder creates the project NEWP.
// The pass after the wait reads the projects after the table lock, so NEWP gets its row and its
// project.updated beside the others.
func deliveryRankCutoverCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('ALSO', 'Also', 'alice'), ('PLAIN', 'Plain', 'alice');
		insert into project_rank_orders (project_key, rank_order) values ('ALSO', 'priority_first'), ('PLAIN', 'board_rank_alone')`); err != nil {
		t.Fatalf("seed the projects as the release before leaves them: %v", err)
	}
	keys, err := auth.ParseSigningKeys("relay-check-key")
	if err != nil {
		t.Fatal(err)
	}
	registration, err := processes.Register(ctx, database.Pool, processes.Instance{Commit: relayCutoverCommit, SigningKeys: keys.Fingerprints()}, nil)
	if err != nil {
		t.Fatalf("register the process the fleet agrees on: %v", err)
	}
	testcleanup.Add(t, func() { _ = registration.Deregister(context.Background()) })
	cutover := DeliveryRankCutover(Deps{Store: database, Events: events.NewBroker()}, relayCutoverCommit)
	made := make(chan struct{}, 1)
	announcer := startup.New(startup.Deps{
		Pool: database.Pool, Commit: relayCutoverCommit, TupleKinds: func() []string { return nil },
		Agreed: func(ctx context.Context, tx pgx.Tx) (func(), error) {
			committed, err := cutover(ctx, tx)
			if err != nil {
				return committed, err
			}
			return func() {
				if committed != nil {
					committed()
				}
				select {
				case made <- struct{}{}:
				default:
				}
			}, nil
		},
	})
	return database, storetest.CheckCase{
		Row:  "relay/R7",
		Form: "announcerWaitOutside",
		Lock: storetest.HeldOwner(store.ProjectOwner("PLAIN"), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			running, stop := context.WithCancel(ctx)
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				announcer.Run(running)
			}()
			answer := "made=true"
			select {
			case <-made:
			case <-time.After(time.Minute):
				answer = "made=false"
			}
			stop()
			<-stopped
			return answer + " " + relayRankState(ctx, database)
		},
		Change: changing(`insert into projects (key, name, default_assignee) values ('NEWP', 'Created meanwhile', 'alice')`),
		Want:   "made=true rows=ALSO=one_board_order,NEWP=one_board_order,PLAIN=one_board_order updated=ALSO,NEWP,PLAIN",
	}
}

// relayRankState is every project's row of project_rank_orders (none for a project with no row)
// and the projects a project.updated names, each in key order, as a case's answer names them.
func relayRankState(ctx context.Context, database *store.Store) string {
	var rows, updated string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(string_agg(p.key || '=' || case when r.project_key is null then 'none' else coalesce(r.rank_order, 'null') end, ',' order by p.key), ''),
		       coalesce((select string_agg(project_key, ',' order by project_key) from events where type = 'project.updated'), '')
		from projects p left join project_rank_orders r on r.project_key = p.key`).Scan(&rows, &updated); err != nil {
		return "state=" + storetest.CheckErr(err)
	}
	return "rows=" + rows + " updated=" + updated
}

// commentRelayClaimCheck: the relay's claim of a mention's attempt waits for the list's owner,
// whose holder deletes the comment meanwhile. The claim reads the comment under the attempt row's
// lock and refuses the send as the delete's.
func commentRelayClaimCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRelayRig(t, "RELAY", relayMention)
	attempt := rig.loaded(t, rig.served)
	return rig.database, storetest.CheckCase{
		Row:  "relay/R8",
		Form: "writeHoldingCommentOwners",
		Lock: heldIssueOwner(rig.issue),
		Write: func(ctx context.Context) string {
			return relayClaimAnswer(attempt.inspectAndClaim(ctx))
		},
		Change: rig.deletePost,
		Want:   "err=nil done=false held_by_other=false refused_deleted=true",
	}
}

// relayClaimAnswer is a relay claim's answer as a case names it.
func relayClaimAnswer(state relayAttemptState, err error) string {
	return fmt.Sprintf("err=%s done=%t held_by_other=%t refused_deleted=%t", storetest.CheckErr(err),
		state.done, state.heldByOther, state.refuseReason == deletedPostDeliveryError)
}

// commentRelayResolutionCheck: the record of a mention's resolution waits for the list's owner,
// whose holder gives the attempt another sender's live claim meanwhile. The record reads the claim
// under the attempt row's lock, holds nothing and leaves the attempt unpinned.
func commentRelayResolutionCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRelayRig(t, "RELAY", relayMention)
	attempt, claim := rig.claimed(t, rig.served)
	comment := attempt.(*commentRelay).comment
	return rig.database, storetest.CheckCase{
		Row:  "relay/R9",
		Form: "writeHoldingCommentOwners",
		Lock: heldIssueOwner(rig.issue),
		Write: func(ctx context.Context) string {
			_, _, held, err := rig.served.recordCommentIntentResolution(ctx, rig.intent, comment, resolvedToS1(rig.intent), claim, nil)
			return fmt.Sprintf("err=%s held=%t %s", storetest.CheckErr(err), held, rig.attemptLine(ctx))
		},
		Change: rig.claimElsewhere,
		Want:   "err=nil held=false state=pending session=none",
	}
}

// commentRelayUndoCheck: the undo of a mention's resolution once the relay's turn stopped waits for
// the list's owner, whose holder gives the attempt another sender's live claim meanwhile. The undo
// reads the claim under the attempt row's lock and leaves the attempt as that sender holds it.
func commentRelayUndoCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRelayRig(t, "RELAY", relayMention)
	attempt, claim := rig.claimed(t, rig.served)
	relay := attempt.(*commentRelay)
	recorded, _, held, err := rig.served.recordCommentIntentResolution(context.Background(), rig.intent, relay.comment,
		resolvedToS1(rig.intent), claim, nil)
	if err != nil || !held {
		t.Fatalf("record the resolution the undo puts back: held %t, %v", held, err)
	}
	return rig.database, storetest.CheckCase{
		Row:  "relay/R10",
		Form: "writeHoldingCommentOwners",
		Lock: heldIssueOwner(rig.issue),
		Write: func(ctx context.Context) string {
			err := rig.served.undoStoppedMentionResolution(ctx, rig.intent, relay.comment, relay.read, recorded)
			return fmt.Sprintf("err=%s %s", storetest.CheckErr(err), rig.attemptLine(ctx))
		},
		Change: rig.claimElsewhere,
		Want:   "err=nil state=pending session=s1",
	}
}

// messageRelayClaimCheck: the relay's claim of an issue message's attempt waits for the issue's
// owner, whose holder deletes the message meanwhile. The claim reads the message under the attempt
// row's lock and refuses the send as the delete's.
func messageRelayClaimCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRelayRig(t, "RELAY", relayIssueMessage)
	attempt := rig.loaded(t, rig.served)
	return rig.database, storetest.CheckCase{
		Row:  "relay/R11",
		Form: "writeHolding",
		Lock: heldIssueOwner(rig.issue),
		Write: func(ctx context.Context) string {
			return relayClaimAnswer(attempt.inspectAndClaim(ctx))
		},
		Change: rig.deletePost,
		Want:   "err=nil done=false held_by_other=false refused_deleted=true",
	}
}

// messageRelayPrepareCheck: the relay's prepare of an issue message's send waits for the issue's
// owner, whose holder deletes the message meanwhile. The prepare reads the message under the owner
// lock, holds nothing and pins no session.
func messageRelayPrepareCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRelayRig(t, "RELAY", relayIssueMessage)
	attempt, claim := rig.claimed(t, rig.served)
	relay := attempt.(*messageRelay)
	return rig.database, storetest.CheckCase{
		Row:  "relay/R12",
		Form: "writeHolding",
		Lock: heldIssueOwner(rig.issue),
		Write: func(ctx context.Context) string {
			_, held, err := rig.served.prepareMessageIntentSend(ctx, rig.intent, relay.message, resolvedToS1(rig.intent), claim,
				relay.urgency, relay.connectedOnly)
			return fmt.Sprintf("err=%s held=%t %s", storetest.CheckErr(err), held, rig.attemptLine(ctx))
		},
		Change: rig.deletePost,
		Want:   "err=nil held=false state=pending session=none",
	}
}

// messageRelayRenewalCheck: the relay's re-check of an issue message's claim before a queue for an
// unknown session waits for the issue's owner, whose holder gives the attempt another sender's live
// claim meanwhile. The re-check reads the claim under the attempt row's lock and holds nothing.
func messageRelayRenewalCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRelayRig(t, "RELAY", relayIssueMessage)
	attempt, claim := rig.claimed(t, rig.served)
	relay := attempt.(*messageRelay)
	pending := pendingMessageDelivery{attemptClaim: claim, resolved: resolvedToS1(rig.intent)}
	return rig.database, storetest.CheckCase{
		Row:  "relay/R13",
		Form: "writeHolding",
		Lock: heldIssueOwner(rig.issue),
		Write: func(ctx context.Context) string {
			_, held, err := rig.served.renewMessageIntentClaim(ctx, relay.message, pending, rig.intent.ID)
			return fmt.Sprintf("err=%s held=%t %s", storetest.CheckErr(err), held, rig.attemptLine(ctx))
		},
		Change: rig.claimElsewhere,
		Want:   "err=nil held=false state=pending session=none",
	}
}

// messageRelayUnpinCheck: the undo of the session an issue message's prepare pinned, once the
// relay's turn stopped, waits for the issue's owner, whose holder gives the attempt another
// sender's live claim meanwhile. The undo reads the claim under the attempt row's lock and leaves
// the pin.
func messageRelayUnpinCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRelayRig(t, "RELAY", relayIssueMessage)
	attempt, claim := rig.claimed(t, rig.served)
	relay := attempt.(*messageRelay)
	pending, held, err := rig.served.prepareMessageIntentSend(context.Background(), rig.intent, relay.message,
		resolvedToS1(rig.intent), claim, relay.urgency, relay.connectedOnly)
	if err != nil || !held {
		t.Fatalf("prepare the send the undo takes back: held %t, %v", held, err)
	}
	return rig.database, storetest.CheckCase{
		Row:  "relay/R14",
		Form: "writeHolding",
		Lock: heldIssueOwner(rig.issue),
		Write: func(ctx context.Context) string {
			err := rig.served.unpinStoppedMessageIntent(ctx, rig.intent, relay.message, "", pending)
			return fmt.Sprintf("err=%s %s", storetest.CheckErr(err), rig.attemptLine(ctx))
		},
		Change: rig.claimElsewhere,
		Want:   "err=nil state=pending session=s1",
	}
}

// relaySettleCheck: the relay's settle of a mention it sent waits for the list's owner, whose
// holder fails the attempt meanwhile, as the delete of its post does. The settle's write matches no
// pending attempt, reads the attempt as it stands and settles the intent failed, as the attempt
// reads.
func relaySettleCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRelayRig(t, "RELAY", relayMention)
	attempt, claim := rig.claimed(t, rig.served)
	return rig.database, storetest.CheckCase{
		Row:  "relay/R15",
		Form: "writeHoldingCommentOwners",
		Lock: heldIssueOwner(rig.issue),
		Write: func(ctx context.Context) string {
			outcome, err := rig.served.settleRelayIntent(ctx, rig.intent, attempt, relaySettle{
				claim: claim, intentState: model.IntentSent, attemptState: model.DeliveryStateSent, updateAttempt: true,
			}, model.Fence{})
			return fmt.Sprintf("err=%s settled=%t intent=%s %s", storetest.CheckErr(err), outcome.Settled, outcome.State,
				rig.attemptLine(ctx))
		},
		Change: changing(`update comment_deliveries set state = 'failed', error = 'not sent: the comment is deleted', claimed_at = null
			where `+rig.attemptWhere(), rig.post),
		Want: "err=nil settled=true intent=failed state=failed session=none",
	}
}
