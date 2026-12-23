package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/poolguard"
)

// movedWriteCasesA are the cases of the census slice api-a: the api files named a through m,
// without the relay's. Row 17 checked nothing under its lock, and rows 40 and 41 are the session
// group create and update, whose fix carries their own tests.
var movedWriteCasesA = []movedWriteCase{
	{"api-a/1", withdrawalCheck},
	{"api-a/2", answerAgreementCheck},
	{"api-a/3", rebuildCheck},
	{"api-a/4", removalCheck},
	{"api-a/5", uploadCheck},
	{"api-a/6", namedVersionCheck},
	{"api-a/7", editsCheck},
	{"api-a/8", renameCheck},
	{"api-a/9", askedOfCheck},
	{"api-a/10", unfollowCheck},
	{"api-a/11", snoozeCheck},
	{"api-a/12", unsnoozeCheck},
	{"api-a/13", attestationCheck},
	{"api-a/14", rewriteStartCheck},
	{"api-a/15", rewriteWriteCheck},
	{"api-a/16", rewriteFailureCheck},
	{"api-a/18", answerCheck},
	{"api-a/19", openAskCheck},
	{"api-a/20", rewordCheck},
	{"api-a/21", ciExpiryCheck},
	{"api-a/22", checkStatesPublishCheck},
	{"api-a/23", reopenCommentCheck},
	{"api-a/24", commentEditCheck},
	{"api-a/25", resolveCommentCheck},
	{"api-a/26", replyCommentCheck},
	{"api-a/27", commentDeleteCheck},
	{"api-a/28", constraintCheck},
	{"api-a/29", decisionKeepCheck},
	{"api-a/30", goingRunCheck},
	{"api-a/31", handoffCheck},
	{"api-a/32", inboxDismissCheck},
	{"api-a/33", inboxReadCheck},
	{"api-a/34", claimCheck},
	{"api-a/35", designGatesCheck},
	{"api-a/36", roleHoldersCheck},
	{"api-a/37", outageJoinCheck},
	{"api-a/38", supersedeCheck},
	{"api-a/39", messageReplyCheck},
	{"api-a/42", sessionGroupDeleteCheck},
	{"api-a/43", closedIssueSweepCheck},
	{"api-a/44", askRepairCheck},
	{"api-a/45", messageEditCheck},
	{"api-a/46", messageDeleteCheck},
	{"api-a/47", issuePatchCheck},
	{"api-a/48", issueCreateCheck},
	{"api-a/49", existingExternalIssueCheck},
}

// deletingPost is a Change that marks the post of table (comments, messages) deleted, as its
// delete route does.
func deletingPost(table, id string) func(context.Context, pgx.Tx) error {
	return changing(`update `+table+` set deleted_at = now() where id = $1`, id)
}

// withdrawalCheck: a Stop's withdrawal of alice's queued message waits for the message's issue,
// whose holder withdraws the attempt meanwhile. The withdrawal reads the attempt under the lock,
// finds it withdrawn and records nothing.
func withdrawalCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{envoyURL: itemRowSessionListener(t, "btw").URL, settle: time.Hour})
	message := createIssueMessage(t, f.handler, f.issue, map[string]any{"body": "Queued work", "target": "session:s1", "delivery": "btw"}, "alice")
	press := &pressTime{done: make(chan struct{})}
	if err := f.database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&press.at); err != nil {
		t.Fatalf("read the press time: %v", err)
	}
	close(press.done)
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:  "api-a/1",
		Form: "beginHoldingAndLock",
		Lock: heldIssueOwner(f.issue),
		Write: func(ctx context.Context) string {
			ids, counts, err := f.served.recordWithdrawals(ctx, model.Actor{Kind: "user", ID: "alice"}, "s1", "held-turn", []string{message.ID}, press)
			return fmt.Sprintf("err=%s ids=%d recorded=%d", checkErr(err), len(ids), counts.recorded)
		},
		Change: changing(`update message_deliveries set withdrawn_at = now() where message_id = $1`, message.ID),
		Want:   "err=nil ids=0 recorded=0",
	}
}

// answerAgreementCheck: alice's agreement with an answer waits for the ask's owner, whose holder
// withdraws the answered ask meanwhile. The agreement reads the ask under the lock and is refused
// as one with an answer the ask no longer holds.
func answerAgreementCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	askID := openAskAs(t, f.handler, f.issue, "session-asking", "Which transport?")
	browserAnswer(t, f.handler, askID, "alice", "Yes", nil)
	event := answerEventIDsOf(t, f.database, askID)[0]
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:  "api-a/2",
		Form: "beginHolding",
		Lock: heldIssueOwner(f.issue),
		Write: func(ctx context.Context) string {
			agreement, err := f.served.writeAnswerAgreement(ctx, "alice", nil, askID, event, true)
			return fmt.Sprintf("err=%s agreed=%t %s", checkErr(err), agreement.Agreed,
				f.counted("marks", `select 1 from answer_agreements where ask_id = $1`, askID)(ctx))
		},
		Change: resolvingAsk(askID),
		Want:   "err=ANSWER_NOT_CURRENT agreed=false marks=0",
	}
}

// rebuildCheck: a rebuild of a document that does not load, from supplied markdown, waits for the
// issue's owner, whose holder closes the issue meanwhile. The rebuild reads the issue under the
// lock and refuses supplied markdown on a closed issue.
func rebuildCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	var broken *invalidLoadOnceStore
	f := newCheckFixture(t, testServerOptions{settle: time.Hour, persistence: func(database *store.Store) docs.VersionedStore {
		broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
		return broken
	}})
	document := uploadIssueDocument(t, f.handler, f.issue, "notes.md", "Before.\n")
	broken.failNextLoad(document.ID)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/rebuild",
		map[string]any{"markdown": "After.\n"}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/3",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("versions", `select 1 from artifact_versions where artifact_id = $1`, document.ID)),
		Change: closingIssue(f.issue),
		Want:   "status=409 code=ISSUE_CLOSED versions=1",
	}
}

// removalCheck: the removal of an untouched document waits for the issue's owner, whose holder
// closes the issue meanwhile. The removal reads the issue under the lock and is refused.
func removalCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	document := uploadIssueDocument(t, f.handler, f.issue, "notes.md", "Before.\n")
	request := newDispatchRequest(t, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/4",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("documents", `select 1 from artifacts where id = $1`, document.ID)),
		Change: closingIssue(f.issue),
		Want:   "status=409 code=ISSUE_CLOSED documents=1",
	}
}

// uploadCheck: an upload of a new document to the issue waits for its owner, whose holder closes
// the issue meanwhile. The upload reads the issue under the lock and is refused.
func uploadCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/artifacts",
		map[string]any{"name": "notes.md", "content": "Written while the issue closed.\n"}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/5",
		Form:   "beginUploadHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("documents", `select 1 from artifacts where issue_key = $1 and name = 'notes.md'`, f.issue)),
		Change: closingIssue(f.issue),
		Want:   "status=409 code=ISSUE_CLOSED documents=0",
	}
}

// namedVersionCheck: naming the spec's version waits for the issue's owner, whose holder closes
// the issue meanwhile. The naming reads the issue under the lock and is refused.
func namedVersionCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+f.spec+"/versions",
		map[string]any{"summary": "Named while the issue closed"}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/6",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("named", `select 1 from artifact_versions where artifact_id = $1 and named`, f.spec)),
		Change: closingIssue(f.issue),
		Want:   "status=409 code=ISSUE_CLOSED named=0",
	}
}

// editsCheck: an edit of the spec waits for the issue's owner, whose holder closes the issue
// meanwhile. The edit reads the issue under the lock and is refused.
func editsCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+f.spec+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "A spec.", "with": "An edited spec."}},
	}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/7",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request),
		Change: closingIssue(f.issue),
		Want:   "status=409 code=ISSUE_CLOSED",
	}
}

// renameCheck: a rename of a document waits for the issue's owner, whose holder closes the issue
// meanwhile. The rename reads the issue under the lock and is refused.
func renameCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	document := uploadIssueDocument(t, f.handler, f.issue, "notes.md", "Before.\n")
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/artifacts/"+document.ID, map[string]any{"name": "renamed.md"}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/8",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("renamed", `select 1 from artifacts where id = $1 and name = 'renamed.md'`, document.ID)),
		Change: closingIssue(f.issue),
		Want:   "status=409 code=ISSUE_CLOSED renamed=0",
	}
}

// askedOfCheck: alice's hand-on of a session's ask to bob waits for the ask's owner, whose holder
// withdraws the ask meanwhile. The hand-on reads the ask under the lock and refuses one no longer
// open.
func askedOfCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	id := createIssueAsk(t, f.handler, f.issue, "Which region?")
	request := newDispatchRequest(t, http.MethodPut, "/api/v1/asks/"+id+"/asked-of", map[string]any{"asked_of": "bob"}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/9",
		Form:   "beginAskHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("handed", `select 1 from asks where id = $1 and asked_of is not null`, id)),
		Change: resolvingAsk(id),
		Want:   "status=409 code=ASK_NOT_OPEN handed=0",
	}
}

// unfollowCheck: s1's unfollow of its ask waits for the ask's owner, whose holder takes s1 off the
// ask's followers meanwhile. The unfollow reads the followers under the lock and finds s1 none of
// them.
func unfollowCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	id := openAskAs(t, f.handler, f.issue, "s1", "Ship it?")
	s1 := model.Actor{Kind: "session", ID: "s1"}
	request := sessionCheckRequest(t, http.MethodDelete, "/api/v1/asks/"+id+"/followers/s1", map[string]any{"actor": s1})
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:   "api-a/10",
		Form:  "beginAskHolding",
		Lock:  heldIssueOwner(f.issue),
		Write: f.serve(request),
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := asks.Unfollow(ctx, tx, id, "s1", s1, time.Now().UTC())
			return err
		},
		Want: "status=404 code=FOLLOWER_NOT_FOUND",
	}
}

// snoozeCheck: alice's snooze of an ask waits for its project's owner, whose holder deletes the ask
// meanwhile. The snooze selects the ask under the lock, stores nothing and answers it absent.
func snoozeCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	id := createIssueAsk(t, f.handler, f.issue, "Which region?")
	request := newDispatchRequest(t, http.MethodPut, "/api/v1/me/asks/"+id+"/snooze",
		map[string]any{"snoozed_until": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/11",
		Form:   "beginHolding",
		Lock:   heldProjectOwner("TEST"),
		Write:  f.serve(request, f.counted("snoozes", `select 1 from user_ask_snooze where ask_id = $1`, id)),
		Change: changing(`delete from asks where id = $1`, id),
		Want:   "status=404 code=NOT_FOUND snoozes=0",
	}
}

// unsnoozeCheck: alice's un-snooze waits for the ask's project's owner, whose holder ends her
// snooze meanwhile, as another tab's un-snooze does. The un-snooze deletes her row under the lock,
// finds none and announces nothing.
func unsnoozeCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	id := createIssueAsk(t, f.handler, f.issue, "Which region?")
	if snoozed := dispatchRequest(t, f.handler, http.MethodPut, "/api/v1/me/asks/"+id+"/snooze",
		map[string]any{"snoozed_until": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)}, "alice"); snoozed.Code != http.StatusOK {
		t.Fatalf("snooze the ask: status=%d body=%s", snoozed.Code, snoozed.Body.String())
	}
	request := newDispatchRequest(t, http.MethodDelete, "/api/v1/me/asks/"+id+"/snooze", nil, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:  "api-a/12",
		Form: "beginHolding",
		Lock: heldProjectOwner("TEST"),
		Write: f.serve(request, f.counted("announced",
			`select 1 from events where type = 'user_state.updated' and payload->>'login' = 'alice'`)),
		Change: changing(`delete from user_ask_snooze where login = 'alice' and ask_id = $1`, id),
		Want:   "status=204 code= announced=1",
	}
}

// attestationCheck: the daemon's attestation of attempt 1 waits for the issue's owner, whose holder
// writes attempt 2 of the same attestation meanwhile. The write reads the attestation under the
// lock, sets nothing below attempt 2 and answers the attestation as it stands.
func attestationCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{settle: time.Hour})
	request := sessionCheckRequest(t, http.MethodPut, "/api/v2/issues/"+f.issue+"/attestations/1/a/c/1",
		attestationBody(daemonSessionOf("TEST"), uuid.NewString(), "pass"))
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:   "api-a/13",
		Form:  "beginHolding",
		Lock:  storetest.HeldOwner(store.IssueOwner(f.issue), store.OwnerHoldSharedStatement),
		Write: serving(f.handler, request, []string{"attempt", "verdict"}),
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := workflowstore.PutAttestation(ctx, tx, workflowstore.AttestationWrite{
				Issue: f.issue, Project: "TEST", Generation: 1, Task: "a", Attester: "c", Place: 1,
				Step: uuid.NewString(), Entry: 1, Attempt: 2, SourceHead: hexOf("a"), ReadHead: hexOf("c"), Verdict: "fail",
			}, model.Actor{Kind: "session", ID: "legion-daemon:TEST"}, time.Now())
			return err
		},
		Want: "status=200 code= body.attempt=2 body.verdict=fail",
	}
}

// rewriteStartCheck: alice's Rewrite of a session's ask waits for the ask's owner, whose holder
// withdraws the ask meanwhile. The Rewrite reads the ask under the lock, refuses one no longer
// open and starts no run.
func rewriteStartCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRewriteRigWith(t, []string{"steer"}, rewriteRigOptions{settle: time.Hour})
	id := rig.ask(rewriteQuestion)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/asks/"+id+"/rewrites", nil, "alice")
	awaitBackgroundWrites(t, rig.served)
	return rig.database, storetest.CheckCase{
		Row:  "api-a/14",
		Form: "beginAskHolding",
		Lock: heldIssueOwner(rig.issue),
		Write: serving(rig.handler, request, nil,
			rowsCounted(rig.database, "runs", `select 1 from ask_rewrites where ask_id = $1::uuid`, id)),
		Change: resolvingAsk(id),
		Want:   "status=409 code=ASK_NOT_OPEN runs=0",
	}
}

// rewriteWriteCheck: the first rewrite of alice's Rewrite's run waits for the ask's owner, whose
// holder withdraws the ask meanwhile. The run reads the ask under the lock and writes no rewrite
// into a question no longer open.
func rewriteWriteCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{settle: time.Hour})
	id := createSessionAsk(t, f.handler, f.issue, "Which region?")
	write, _ := readyRewriteRunWrite(t, context.Background(), f.served, f.itemRow(), id, rewriteFirstWrite)
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:  "api-a/15",
		Form: "beginAskHolding",
		Lock: heldIssueOwner(f.issue),
		Write: func(ctx context.Context) string {
			return "err=" + checkErr(write()) + " " + f.counted("rewritten", `select 1 from ask_rewrites where ask_id = $1 and state = 'rewritten'`, id)(ctx)
		},
		Change: resolvingAsk(id),
		Want:   "err=rewrite refused: the question was answered or closed while it was rewritten rewritten=0",
	}
}

// rewriteFailureCheck: the failure of alice's Rewrite's run waits for the ask's owner, whose holder
// finishes the run rewritten meanwhile. The failure updates the run only while it is rewriting,
// so it records none.
func rewriteFailureCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{settle: time.Hour})
	id := createSessionAsk(t, f.handler, f.issue, "Which region?")
	write, _ := readyRewriteRunWrite(t, context.Background(), f.served, f.itemRow(), id, rewriteFailureWrite)
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:  "api-a/16",
		Form: "beginAskHolding",
		Lock: heldIssueOwner(f.issue),
		Write: func(ctx context.Context) string {
			return "err=" + checkErr(write()) + " " + f.counted("failed", `select 1 from ask_rewrites where ask_id = $1 and state = 'failed'`, id)(ctx)
		},
		Change: changing(`update ask_rewrites set state = 'rewritten', finished_at = now() where ask_id = $1`, id),
		Want:   "err=nil failed=0",
	}
}

// answerCheck: alice's answer to a session's ask waits for the ask's owner, whose holder withdraws
// the ask meanwhile. The answer reads the ask under the lock and refuses one no longer open.
func answerCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	id := createIssueAsk(t, f.handler, f.issue, "Which region?")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{"selected": []string{"Yes"}}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/18",
		Form:   "beginAskClosing",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("answered", `select 1 from asks where id = $1 and state = 'answered'`, id)),
		Change: resolvingAsk(id),
		Want:   "status=409 code=ASK_NOT_OPEN answered=0",
	}
}

// openAskCheck: an ask opened on the issue waits for its owner, whose holder closes the issue
// meanwhile. The ask reads the issue under the lock and is refused as one on a closed issue.
func openAskCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/asks",
		map[string]any{"question": "Opened while the issue closed?"}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/19",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("asks", `select 1 from asks where issue_key = $1`, f.issue)),
		Change: closingIssue(f.issue),
		Want:   "status=409 code=ISSUE_CLOSED asks=0",
	}
}

// rewordCheck: the asking session's reword of its ask waits for the ask's owner, whose holder
// withdraws the ask meanwhile. The reword reads the ask under the lock and refuses one no longer
// open.
func rewordCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	id := createIssueAsk(t, f.handler, f.issue, "Which region?")
	request := sessionCheckRequest(t, http.MethodPatch, "/api/v1/asks/"+id,
		map[string]any{"question": "Which region, then?", "actor": sessionActor()})
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/20",
		Form:   "beginAskHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("reworded", `select 1 from asks where id = $1 and question = 'Which region, then?'`, id)),
		Change: resolvingAsk(id),
		Want:   "status=409 code=ASK_NOT_OPEN reworded=0",
	}
}

// pullRequestOfCheck records acme/widgets#7, open at head-7, as a pull request of the issue.
func pullRequestOfCheck(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ('acme/widgets', 7, 'head-7', 'feature', 'main', 'open', $1, now(), now())`, issue); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}
}

// ciExpiryCheck: the check states settler's write of when acme/widgets#7's CI record expires at
// head-7 waits for the head's row, whose holder moves the head to head-8 meanwhile. The write
// updates the row only while it is at head-7, so it writes no expiry.
func ciExpiryCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	pullRequestOfCheck(t, f.database, f.issue)
	settler := &checkStatesSettler{pool: f.database.Pool, events: events.NewBroker(), schedule: checkStatesTestSchedule}
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:  "api-a/21",
		Form: "RunHolding",
		Lock: heldRows(`select 1 from pull_request_heads where repo = 'acme/widgets' and number = 7 for update`),
		Write: func(ctx context.Context) string {
			computed := expiryAt(expires)
			err := settler.recordCIExpiry(poolguard.WithTransactionTracking(ctx), &computed)
			return "err=" + checkErr(err) + " " + f.counted("expiry",
				`select 1 from pull_request_heads where repo = 'acme/widgets' and number = 7 and ci_record_expires_at is not null`)(ctx)
		},
		Change: changing(`update pull_request_heads set head_sha = 'head-8' where repo = 'acme/widgets' and number = 7`),
		Want:   "err=nil expiry=0",
	}
}

// checkStatesPublishCheck: the settler's publication of the issue's states, which computes no head,
// waits for the issue's owner, whose holder publishes a set of checks at head-7 meanwhile. The
// publication reads the published sets under the lock and deletes the one its computation no
// longer holds.
func checkStatesPublishCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	pullRequestOfCheck(t, f.database, f.issue)
	settler := &checkStatesSettler{pool: f.database.Pool, events: events.NewBroker(), schedule: checkStatesTestSchedule}
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:  "api-a/22",
		Form: "BeginHolding",
		Lock: heldIssueOwner(f.issue),
		Write: func(ctx context.Context) string {
			_, err := settler.publish(poolguard.WithTransactionTracking(ctx), f.issue, nil, 0, checkStatesComputed{})
			return "err=" + checkErr(err) + " " + f.counted("sets", `select 1 from check_state_sets where issue_key = $1`, f.issue)(ctx)
		},
		Change: changing(`insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, checks, pull_requests, event_seq)
			values ($1, 'acme/widgets', 'head-7', $2::uuid, '{}', '{7}', 0)`, f.issue, f.spec),
		Want: "err=nil sets=0",
	}
}

// reopenCommentCheck: alice's reopen of her resolved thread waits for the issue's owner, whose
// holder closes the issue meanwhile. The reopen reads the issue under the lock and is refused.
func reopenCommentCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	comment := createThreadComment(t, f.handler, f.issue, map[string]any{"body": "Resolve me."}, "alice")
	if resolved := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/resolve", nil, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("resolve the thread: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reopen", nil, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/23",
		Form:   "beginCommentHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("open", `select 1 from comments where id = $1 and resolved_at is null`, comment.ID)),
		Change: closingIssue(f.issue),
		Want:   "status=409 code=ISSUE_CLOSED open=0",
	}
}

// commentEditCheck: alice's edit of her comment waits for the issue's owner, whose holder deletes
// the comment meanwhile. The edit reads the comment again under the lock and refuses a deleted
// post.
func commentEditCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	comment := createThreadComment(t, f.handler, f.issue, map[string]any{"body": "The first wording."}, "alice")
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]any{"body": "The wording the wait delays."}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/24",
		Form:   "beginCommentHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("edited", `select 1 from comments where id = $1 and edited_at is not null`, comment.ID)),
		Change: deletingPost("comments", comment.ID),
		Want:   "status=409 code=POST_DELETED edited=0",
	}
}

// resolveCommentCheck: alice's resolve of her thread waits for the issue's owner, whose holder
// closes the issue meanwhile. The resolve reads the issue under the lock and is refused.
func resolveCommentCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	comment := createThreadComment(t, f.handler, f.issue, map[string]any{"body": "Resolve me."}, "alice")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/comments/"+comment.ID+"/resolve", nil, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/25",
		Form:   "beginCommentHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("resolved", `select 1 from comments where id = $1 and resolved_at is not null`, comment.ID)),
		Change: closingIssue(f.issue),
		Want:   "status=409 code=ISSUE_CLOSED resolved=0",
	}
}

// replyCommentCheck: alice's reply to a comment waits for the issue's owner, whose holder deletes
// the parent meanwhile. The reply reads its parent under the lock and refuses a deleted post.
func replyCommentCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	parent := createThreadComment(t, f.handler, f.issue, map[string]any{"body": "Reply to me."}, "alice")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
		map[string]any{"body": "A reply.", "reply_to": parent.ID}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/26",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("comments", `select 1 from comments where issue_key = $1`, f.issue)),
		Change: deletingPost("comments", parent.ID),
		Want:   "status=409 code=POST_DELETED comments=1",
	}
}

// commentDeleteCheck: alice's delete of her comment waits for the issue's owner, whose holder
// deletes the comment meanwhile. The delete reads the comment again under the lock and refuses a
// deleted post.
func commentDeleteCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	comment := createThreadComment(t, f.handler, f.issue, map[string]any{"body": "Delete me."}, "alice")
	request := newDispatchRequest(t, http.MethodDelete, "/api/v1/comments/"+comment.ID, nil, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/27",
		Form:   "beginCommentDeleteHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request),
		Change: deletingPost("comments", comment.ID),
		Want:   "status=409 code=POST_DELETED",
	}
}

// constraintCheck: a constraint written under TEST-2 waits for that issue's owner, whose holder
// files the issue meanwhile. The write reads the issue under the lock and stands the constraint
// under it, where it read no issue before the wait.
func constraintCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/TEST-2/constraints",
		map[string]any{"standard": "WCAG 2.2 AA", "reference": "https://www.w3.org/TR/WCAG22/"}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:   "api-a/28",
		Form:  "beginHolding",
		Lock:  heldIssueOwner("TEST-2"),
		Write: f.serve(request),
		Change: changing(`insert into issues (key, project_key, number, title, created_by, rank)
			values ('TEST-2', 'TEST', 2, 'Filed while the constraint waited', '{"kind":"user","id":"alice"}'::jsonb, 'V')`),
		Want: "status=201 code=",
	}
}

// decisionKeepCheck: alice's Keep of a decision waits for the issue's owner, whose holder deletes
// the decision's document meanwhile. The Keep reads the document again under the lock and refuses
// a deleted one.
func decisionKeepCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "A spec.\n")
	requireAgentWrite(t, "the agent's decision", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "choices.md", "content": keptDocument, "actor": sessionActor(),
	}), http.StatusCreated)
	choices := readDecisionDocument(t, database, issue.Key, "choices-md")
	document, err := served.loadArtifact(context.Background(), database.Pool, choices.id)
	if err != nil {
		t.Fatalf("load choices.md: %v", err)
	}
	decision, found, err := served.readDecisionNode(context.Background(), database.Pool, model.Actor{Kind: "user", ID: "alice"}, document, "d1")
	if err != nil || !found {
		t.Fatalf("read d1: found %t, %v", found, err)
	}
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+choices.id+"/blocks/d1/keep",
		map[string]any{"text_sha256": decision.TextSHA256}, "alice")
	awaitBackgroundWrites(t, served)
	waitOutOwedSettlements(t, database)
	return database, storetest.CheckCase{
		Row:   "api-a/29",
		Form:  "beginHolding",
		Lock:  heldIssueOwner(issue.Key),
		Write: serving(handler, request, nil, rowsCounted(database, "keeps", `select 1 from decision_keeps where artifact_id = $1`, choices.id)),
		Change: changing(`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			values ($1, now(), '{"kind":"user","id":"bob"}', 1)
			on conflict (artifact_id) do update set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by`, choices.id),
		Want: "status=410 code=ARTIFACT_DELETED keeps=0",
	}
}

// goingRunCheck: alice's follow-up of her ended run waits for her runs' lock, whose holder files
// another follow-up of that run meanwhile. The follow-up reads the conversation under the lock and
// refuses to continue from a run that is no longer the newest.
func goingRunCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	started := dispatchRequest(t, f.handler, http.MethodPost, commandBarRuns, map[string]string{"words": "What changed?"}, "alice")
	if started.Code != http.StatusCreated {
		t.Fatalf("start the run: status=%d body=%s", started.Code, started.Body.String())
	}
	run := decodeBody[struct {
		ID string `json:"id"`
	}](t, started).ID
	if _, err := f.database.Pool.Exec(context.Background(), `update going_runs set state = 'done' where id = $1::uuid`, run); err != nil {
		t.Fatalf("end the run: %v", err)
	}
	request := newDispatchRequest(t, http.MethodPost, commandBarRuns, map[string]string{"words": "And then?", "continues": run}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:   "api-a/30",
		Form:  "beginHolding",
		Lock:  storetest.HeldKey(goingrun.PersonKey("alice")),
		Write: f.serve(request, f.counted("runs", `select 1 from going_runs where author_login = 'alice'`)),
		Change: changing(`insert into going_runs (id, author_login, words, context, conversation_id, continues, kind, level, mode,
			  line, state, shape, client, caller_kind, caller_id)
			select gen_random_uuid(), author_login, 'Another follow-up', context, coalesce(conversation_id, id), id, kind, level, mode,
			  line, 'done', shape, client, caller_kind, caller_id
			from going_runs where id = $1::uuid`, run),
		Want: "status=409 code=GOING_RUN_NOT_LATEST runs=2",
	}
}

// handoffCheck: a session's handoff waits for the issue's owner, whose holder closes the issue
// meanwhile. The handoff reads the issue under the lock and is refused.
func handoffCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	request := sessionCheckRequest(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/handoffs/implement",
		map[string]any{"actor": sessionActor(), "body": `{"done": true}`})
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/31",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("handoffs", `select 1 from handoffs where issue_key = $1`, f.issue)),
		Change: closingIssue(f.issue),
		Want:   "status=409 code=ISSUE_CLOSED handoffs=0",
	}
}

// inboxDismissCheck: alice's Dismiss of a Reply thread waits for her marks' lock, whose holder
// dismisses the thread meanwhile, as her other tab's Dismiss does. The Dismiss writes the mark
// only on a thread still in the Inbox, so it changes none.
func inboxDismissCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	thread := seedUnreadThread(t, f.handler, "/api/v1/issues/"+f.issue+"/comments", "Ready to ship?")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/me/inbox/dismiss",
		dismissBody(t, f.database, "alice", []string{inboxDismissReplyPrefix + thread}), "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/32",
		Form:   "beginHolding",
		Lock:   storetest.HeldKey(personMarksKey("alice", marksBesideTheInbox)),
		Write:  serving(f.handler, request, []string{"dismissed"}),
		Change: changing(`update user_threads set dismissed_at = now() where login = 'alice' and thread_id = $1::uuid`, thread),
		Want:   "status=200 code= body.dismissed=0",
	}
}

// inboxReadCheck: alice's Mark all read waits for her marks' lock, whose holder marks her one
// unread thread read past the mark meanwhile. The mark-all reads her threads under the lock and
// marks none.
func inboxReadCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	thread := seedUnreadThread(t, f.handler, "/api/v1/issues/"+f.issue+"/comments", "Ready to ship?")
	cutoff := databaseNow(t, f.database.Pool)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/me/inbox/read",
		map[string]any{"read_through": cutoff.UTC().Format(time.RFC3339Nano)}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/33",
		Form:   "beginHolding",
		Lock:   storetest.HeldKey(personMarksKey("alice", marksBesideTheInbox)),
		Write:  serving(f.handler, request, []string{"marked"}),
		Change: changing(`update user_threads set read_through = now() where login = 'alice' and thread_id = $1::uuid`, thread),
		Want:   "status=200 code= body.marked=0",
	}
}

// claimCheck: bob's claim of the issue waits for its owner, whose holder gives the claim to alice
// meanwhile. The claim reads the issue under the lock and is refused as one alice holds.
func claimCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/claim", map[string]any{}, "bob")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:   "api-a/34",
		Form:  "beginHolding",
		Lock:  heldIssueOwner(f.issue),
		Write: f.serve(request, valued(f.database, "holder", `select claimed_by->>'id' from issues where key = $1`, f.issue)),
		Change: changing(`update issues set claimed_by = '{"kind":"user","id":"alice"}'::jsonb, claimed_at = now()
			where key = $1`, f.issue),
		Want: "status=409 code=ISSUE_CLAIMED holder=alice",
	}
}

// designGatesCheck: a publish of no design gates waits for the issue's owner, whose holder stores
// a spec gate meanwhile. The publish replaces the set it reads under the lock, so the gate goes.
func designGatesCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	request := newDispatchRequest(t, http.MethodPut, "/api/v1/issues/"+f.issue+"/design-gates", map[string]any{"gates": []any{}}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/35",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("gates", `select 1 from design_gates where issue = $1`, f.issue)),
		Change: changing(`insert into design_gates (issue, step, artifact_id, holds) values ($1, 'spec', $2, null)`, f.issue, f.spec),
		Want:   "status=200 code= gates=0",
	}
}

// roleHoldersCheck: the issue's daemon's role holders, published on the shared token, wait for
// the issue's owner, whose holder turns the project's proven sessions on meanwhile. The publish
// reads the setting under the lock and is refused.
func roleHoldersCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	request := sessionCheckRequest(t, http.MethodPut, "/api/v1/issues/"+f.issue+"/role-holders", map[string]any{
		"holders": []issueRoleHolder{{Role: "implementer", Session: "s-implementer"}}, "actor": daemonSessionOf("TEST"),
	})
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/36",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("holders", `select 1 from issue_role_holders where issue_key = $1`, f.issue)),
		Change: changing(`update projects set proven_sessions = true where key = 'TEST'`),
		Want:   "status=403 code=ROLE_HOLDER_NOT_PROVEN holders=0",
	}
}

// outageJoinCheck: the daemon's second join of an outage item waits for its project's owner,
// whose holder ends the item meanwhile. The join reads the item under the lock and answers it
// ended, with no comment on its closed issue.
func outageJoinCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newOutageRig(t)
	first := rig.send(t, "first-join", outageJoin(1, 1, brokerTestProject+"-9/a/1/tester/1", "no start error is recorded"))
	if first.Code != http.StatusOK {
		t.Fatalf("open the outage: status=%d body=%s", first.Code, first.Body.String())
	}
	request := rig.caller.presenting(t, http.MethodPost, rig.path, "daemon", outageJoin(1, 2, brokerTestProject+"-9/a/1/tester/2", "no start error is recorded"))
	request.Header.Set(contracts.IdempotencyKeyHeader, "second-join")
	awaitBackgroundWrites(t, rig.served)
	waitOutOwedSettlements(t, rig.database)
	return rig.database, storetest.CheckCase{
		Row:    "api-a/37",
		Form:   "beginHolding",
		Lock:   heldProjectOwner(brokerTestProject),
		Write:  serving(rig.handler, request, []string{"ended"}),
		Change: changing(`update core_outage_items set ended = true where project = $1 and item = 1`, brokerTestProject),
		Want:   "status=200 code= body.ended=true",
	}
}

// supersedeCheck: the sweep's settle of a mention attempt a Retry overtook waits for the issue's
// owner, whose holder has a sender claim the attempt meanwhile. The settle writes the attempt only
// while it is claim-free, so it leaves it pending.
func supersedeCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	listener, _ := newMentionListener(t)
	f := newCheckFixture(t, testServerOptions{envoyURL: listener.URL})
	comment := postMentionOfS1(t, f.handler, f.issue, "the overtaken one")
	if retry := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice"); retry.Code != http.StatusCreated {
		t.Fatalf("retry the mention: status=%d body=%s", retry.Code, retry.Body.String())
	}
	asAnOlderBuildsAttempt(t, f.database, comment, 1, 0)
	relaySeededIntents(t, f.served, f.database, comment)
	attempts := waitForCommentDeliveries(t, f.database, comment, "the Retry's attempt sent",
		func(attempts []model.CommentDelivery) bool { return len(attempts) == 2 && attempts[1].State == "sent" })
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:  "api-a/38",
		Form: "beginHolding",
		Lock: heldIssueOwner(f.issue),
		Write: func(ctx context.Context) string {
			settled, err := f.served.settleSupersededMention(ctx, attempts[0])
			return fmt.Sprintf("err=%s settled=%t %s", checkErr(err), settled,
				valued(f.database, "state", `select state from comment_deliveries where comment_id = $1 and attempt = 1`, comment)(ctx))
		},
		Change: changing(`update comment_deliveries set claimed_at = now() where comment_id = $1 and attempt = 1`, comment),
		Want:   "err=nil settled=false state=pending",
	}
}

// messageReplyCheck: alice's reply to a message waits for the issue's owner, whose holder deletes
// the parent meanwhile. The reply reads its parent under the lock and refuses a deleted post.
func messageReplyCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	parent := createIssueMessage(t, f.handler, f.issue, map[string]any{"body": "Reply to me."}, "alice")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/messages",
		map[string]any{"body": "A reply.", "in_reply_to": parent.ID}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/39",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("messages", `select 1 from messages where issue_key = $1`, f.issue)),
		Change: deletingPost("messages", parent.ID),
		Want:   "status=409 code=POST_DELETED messages=1",
	}
}

// sessionGroupDeleteCheck: the delete of a session group waits for the session groups' lock,
// whose holder deletes the group meanwhile. The delete finds no group under the lock.
func sessionGroupDeleteCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	group := createSessionGroup(t, f.handler, "Gone crew", "held-s1")
	request := newDispatchRequest(t, http.MethodDelete, "/api/v1/delivery/session-groups/"+group.ID, nil, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:  "api-a/42",
		Form: "BeginHolding",
		Lock: storetest.HeldWaitLock{
			Take:      changing(`select pg_advisory_xact_lock(hashtext('delivery-session-groups'))`),
			Statement: `select pg_advisory_lock(hashtext('delivery-session-groups'))`,
		},
		Write:  f.serve(request),
		Change: changing(`delete from delivery_session_groups where id::text = $1 or 'urn:uuid:' || id::text = $1`, group.ID),
		Want:   "status=404 code=NOT_FOUND",
	}
}

// closedIssueSweepCheck: a closed issue's final sweep waits for its owner, whose holder reopens
// the issue meanwhile. The sweep reads the issue under the lock, finds it open and writes no ask
// state into its documents.
func closedIssueSweepCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "A closed issue's sweep", closeDecision)
	registerTwoBuilds(t, database)
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	awaitSettled(t, database, issue.PrimaryArtifactID)
	id := requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	ctx := context.Background()
	resolution, err := encodeJSON(model.AskResolution{Kind: model.AskResolutionWithdrawn, Reason: "Issue closed.", Actor: model.Actor{Kind: "user", ID: "alice"}, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update asks set state = 'resolved', resolution = $2 where id = $1`, id, resolution); err != nil {
		t.Fatalf("withdraw the ask as an older build's close: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, issue.Key); err != nil {
		t.Fatalf("close the issue: %v", err)
	}
	awaitBackgroundWrites(t, served)
	return database, storetest.CheckCase{
		Row:  "api-a/43",
		Form: "beginHolding",
		Lock: heldIssueOwner(issue.Key),
		Write: func(ctx context.Context) string {
			err := served.sweepClosedIssueAsksTx(ctx, issue.Key, nil, model.Actor{Kind: "user", ID: "alice"})
			markdown, _, readErr := deps.Docs.TextWithToken(ctx, issue.PrimaryArtifactID)
			state := "unread"
			if readErr == nil {
				state = "open"
				if match := closeDecisionState.FindStringSubmatch(markdown); match != nil {
					state = match[1]
				}
			}
			return fmt.Sprintf("err=%s block=%s", checkErr(err), state)
		},
		Change: changing(`update issues set status = 'in_progress', closed_at = null where key = $1`, issue.Key),
		Want:   "err=nil block=open",
	}
}

// askRepairCheck: the ask repair of a closed issue whose close withdrew none of its asks waits for
// the issue's owner, whose holder withdraws the open ask meanwhile. The repair reads the asks
// under the lock and withdraws none.
func askRepairCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	fixture := newRepairFixture(t)
	issue := createInteractionIssue(t, fixture.handler, "LOCK", "An older close", "Context.\n")
	id := createSessionAsk(t, fixture.handler, issue.Key, "Which region?")
	actor := model.Actor{Kind: "user", ID: "alice"}
	closeWithoutWithdrawing(t, fixture, issue.Key, &actor, time.Now().Add(-time.Hour))
	awaitBackgroundWrites(t, fixture.served)
	return fixture.database, storetest.CheckCase{
		Row:  "api-a/44",
		Form: "beginHolding",
		Lock: heldIssueOwner(issue.Key),
		Write: func(ctx context.Context) string {
			repaired, err := fixture.served.repairIssueAsksOf(ctx, issue.Key, nil)
			return fmt.Sprintf("err=%s withdrawn=%d", checkErr(err), repaired.Withdrawn)
		},
		Change: resolvingAsk(id),
		Want:   "err=nil withdrawn=0",
	}
}

// messageEditCheck: alice's edit of her message waits for its issue's owner, whose holder deletes
// the message meanwhile. The edit reads the message again under the lock and refuses a deleted
// post.
func messageEditCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	message := createIssueMessage(t, f.handler, f.issue, map[string]any{"body": "The first wording."}, "alice")
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/messages/"+message.ID,
		map[string]any{"body": "The wording the wait delays."}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/45",
		Form:   "beginMessageHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("edited", `select 1 from messages where id = $1 and edited_at is not null`, message.ID)),
		Change: deletingPost("messages", message.ID),
		Want:   "status=409 code=POST_DELETED edited=0",
	}
}

// messageDeleteCheck: alice's delete of her message waits for its issue's owner, whose holder
// deletes the message meanwhile. The delete reads the message again under the lock and refuses a
// deleted post.
func messageDeleteCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	message := createIssueMessage(t, f.handler, f.issue, map[string]any{"body": "Delete me."}, "alice")
	request := newDispatchRequest(t, http.MethodDelete, "/api/v1/messages/"+message.ID, nil, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/46",
		Form:   "beginMessageDeleteHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request),
		Change: deletingPost("messages", message.ID),
		Want:   "status=409 code=POST_DELETED",
	}
}

// issuePatchCheck: alice's PATCH of the issue's assignee waits for the issue's owner, whose holder
// closes the issue meanwhile. The PATCH reads the issue under the lock and refuses a field a closed
// issue does not take.
func issuePatchCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{"assignee": "bob"}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/47",
		Form:   "BeginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, valued(f.database, "assignee", `select assignee from issues where key = $1`, f.issue)),
		Change: closingIssue(f.issue),
		Want:   "status=409 code=ISSUE_CLOSED assignee=null",
	}
}

// issueCreateCheck: alice's create in TEST waits for the project's owner, whose holder moves the
// project's next number on by five meanwhile, as five creates do. The create reads the number under
// the lock and files the issue at it.
func issueCreateCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "TEST", "title": "Filed after the number moved"}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/48",
		Form:   "beginHolding",
		Lock:   heldProjectOwner("TEST"),
		Write:  serving(f.handler, request, []string{"key"}),
		Change: changing(`update projects set next_number = next_number + 5 where key = 'TEST'`),
		Want:   "status=201 code= body.key=TEST-7",
	}
}

// existingExternalIssueCheck: a second import of a GitHub issue waits for the owner of the issue
// the first import filed, whose holder closes it meanwhile. The answer reads the issue under the
// lock and reports it closed.
func existingExternalIssueCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t, testServerOptions{})
	body := map[string]string{"external": "owner/repo#12", "project": "TEST", "title": "Tracked upstream"}
	first := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("import the GitHub issue: status=%d body=%s", first.Code, first.Body.String())
	}
	imported := decodeBody[model.Issue](t, first).Key
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues", body, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/49",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(imported),
		Write:  serving(f.handler, request, []string{"key", "status"}),
		Change: closingIssue(imported),
		Want:   fmt.Sprintf("status=200 code= body.key=%s body.status=done", imported),
	}
}
