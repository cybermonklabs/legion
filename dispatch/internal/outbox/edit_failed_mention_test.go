package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// A session that a comment named and that no mention of it reached still gets the comment's edit
// where a rule would otherwise leave it out: it left the thread, or a document alone credits it on
// an issue that another session claims. A session whose mention arrived has no such exemption, and a
// session that no rule leaves out gets the edit beside its mention. The edit's write records its
// recipients where the setting has it record them, and the batch reads those of any other edit. Where
// a mention is still pending as the edit is written or read, its later outcome decides.
func TestAnEditReachesASessionWhoseMentionFailed(t *testing.T) {
	t.Parallel()
	const failed, arrived, member, claimant = "s-edit-failed", "s-edit-arrived", "s-edit-member", "s-edit-claimant"
	alice := model.Actor{Kind: "user", ID: "alice"}
	mentioned := []model.Actor{{Kind: "session", ID: failed}, {Kind: "session", ID: arrived}}
	for _, row := range []struct {
		name string
		// seed prepares the issue. It answers the comment's input beside its body and mentions, and
		// what each session does once those mentions have settled.
		seed func(t *testing.T, rig *relayRig) (input map[string]any, settled func())
		kept string
		want []string
	}{
		{
			name: "after it left the thread",
			seed: func(t *testing.T, rig *relayRig) (map[string]any, func()) {
				root := seedThreadComment(t, rig.database, relayIssue, "", alice, nil)
				for _, session := range append(mentioned, model.Actor{Kind: "session", ID: member}) {
					seedThreadComment(t, rig.database, relayIssue, "", session, &root)
				}
				return map[string]any{"reply_to": root}, func() {
					for _, session := range mentioned {
						chooseThread(t, rig.database, root, session.ID, false)
					}
				}
			},
			kept: member,
			want: []string{failed, member},
		},
		{
			name: "on an issue another session claims",
			seed: func(t *testing.T, rig *relayRig) (map[string]any, func()) {
				claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: claimant})
				document := uploadCreditedDocument(t, rig, mentioned)
				return map[string]any{"anchor": map[string]any{"artifact": document, "quote": "order"}}, func() {}
			},
			kept: claimant,
			want: []string{claimant, failed},
		},
	} {
		for _, reading := range []struct {
			name              string
			unmarked, pending bool
		}{
			{name: "as its write recorded"},
			{name: "with no recorded rows", unmarked: true},
			{name: "written while the mentions were pending", pending: true},
			{name: "written with no recorded rows while the mentions were pending", unmarked: true, pending: true},
		} {
			t.Run(row.name+", "+reading.name, func(t *testing.T) {
				t.Parallel()
				listener := newStandInListener(t, map[string]string{failed: answersModeRefused, arrived: answersStored, row.kept: answersStored}, nil)
				rig := newRelayRig(t, listener)
				if reading.unmarked {
					rig.broker.LeaveRecipients()
				}
				input, settled := row.seed(t, rig)
				comment := rig.mention(t, "Which order holds?", input, "session:"+failed, "session:"+arrived, "session:"+row.kept)
				intents := requireCommittedIntents(t, rig.database, comment, 3)
				awaitMentions := func() {
					for _, intent := range intents {
						ended := awaitIntentSettled(t, rig.database, intent.ID)
						if want := map[string]string{failed: model.IntentFailed, arrived: model.IntentSent, row.kept: model.IntentSent}[ended.Addressee]; ended.State != want {
							t.Fatalf("the intent of %s settled %s, want %s", ended.Addressee, ended.State, want)
						}
					}
				}
				if !reading.pending {
					stop := runOn(t, New(rig.deps(t)))
					awaitMentions()
					stop()
				}
				settled()

				edit := dispatchAs(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "Which order holds now?"})
				if edit.Code != http.StatusOK {
					t.Fatalf("edit the comment: status=%d body=%s", edit.Code, edit.Body.String())
				}
				edited := eventOfPost(t, rig.database, "comment.edited", comment)
				t.Cleanup(runOn(t, New(rig.deps(t))))
				awaitMentions()
				waitFor(t, "the comment's edit published", func() bool { return publishedAt(t, rig.database, edited) != nil })

				var want []string
				for _, session := range row.want {
					want = append(want, contracts.LegacyAgentSubject(session))
				}
				destinations, _ := publishedDestinations(t, rig.database, edited)
				if got := agentTopics(destinations); !slices.Equal(got, want) {
					t.Fatalf("the edit reached %v, want %v: the session whose mention failed, not the one whose mention arrived, and %s, which no rule leaves out", got, want, row.kept)
				}
			})
		}
	}
}

// The edit is read while the relay of the mention's last attempt still answers that nothing was sent,
// after the session left the thread, so nothing but the mention's attempts can give the session the
// edit. The edit's write records its recipients in one half of the rows, and the batch reads them in
// the other. A Retry of a role's mention names no session until its relay sends it, so the edit waits
// for it only while the session holds the role and a send of it can still come.
func TestAnEditReadWhileAMentionIsPendingGoesToItsSessionOnlyWhereTheMentionFails(t *testing.T) {
	t.Parallel()
	const left, moved, role = "s-edit-left", "s-edit-moved", "edit-reviewer"
	const session, held = "session:" + left, "role:" + role
	for _, row := range []struct {
		name     string
		target   string
		retried  bool
		answered string
		settled  string
		edits    int
		// passed readies the case in which the session gets the edit while the mention's last attempt
		// is still pending. It is nil where the edit waits for that attempt.
		passed func(t *testing.T, rig *relayRig, comment string)
	}{
		{name: "its one attempt fails", target: session, answered: answersModeRefused, settled: model.IntentFailed, edits: 1},
		{name: "its Retry reaches the session", target: session, retried: true, answered: answersStored, settled: model.IntentSent},
		{name: "its Retry fails too", target: session, retried: true, answered: answersModeRefused, settled: model.IntentFailed, edits: 1},
		{name: "the Retry of its role reaches the session", target: held, retried: true, answered: answersStored, settled: model.IntentSent},
		{name: "the Retry of its role fails too", target: held, retried: true, answered: answersModeRefused, settled: model.IntentFailed, edits: 1},
		{name: "its role moved to another session before the Retry was sent", target: held, retried: true, edits: 1,
			passed: func(_ *testing.T, rig *relayRig, _ string) { rig.listener.moveRole(role, moved) }},
		{name: "the Retry of its role is abandoned", target: held, retried: true, edits: 1,
			passed: func(t *testing.T, rig *relayRig, comment string) {
				t.Helper()
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update comment_deliveries set created_at = now() - interval '80 hours', claimed_at = null
					where comment_id = $1 and target = $2 and attempt = 2
				`, comment, held); err != nil {
					t.Fatalf("abandon the Retry: %v", err)
				}
			}},
	} {
		for _, recorded := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, recipients recorded at commit %t", row.name, recorded), func(t *testing.T) {
				t.Parallel()
				client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "notifications.agent.>", "_INBOX.>", "$JS.API.>")
				copies := subscribe(t, subscriber, contracts.LegacyAgentSubject(left))
				edits := subscribe(t, subscriber, contracts.DispatchIssueSubject("TT", relayIssue, "comment.edited"))
				listener := newStandInListener(t, map[string]string{left: answersModeRefused, moved: answersStored}, map[string]string{role: left})
				rig := newRelayRig(t, listener)
				if !recorded {
					rig.broker.LeaveRecipients()
				}
				root := seedThreadComment(t, rig.database, relayIssue, "", model.Actor{Kind: "user", ID: "alice"}, nil)
				seedThreadComment(t, rig.database, relayIssue, "", model.Actor{Kind: "session", ID: left}, &root)
				comment := rig.mention(t, "Which order holds?", map[string]any{"reply_to": root}, row.target)
				last := requireCommittedIntents(t, rig.database, comment, 1)[0]
				if row.retried {
					stop := runOn(t, New(rig.deps(t)))
					if ended := awaitIntentSettled(t, rig.database, last.ID); ended.State != model.IntentFailed {
						t.Fatalf("the first attempt of the mention settled %s, want %s", ended.State, model.IntentFailed)
					}
					stop()
					if attempt := createdAttempt(t, "the mention's Retry", dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
						map[string]any{"delivery": "steer", "target": row.target})); attempt != 2 {
						t.Fatalf("the Retry opened attempt %d, want 2", attempt)
					}
					last = intentsOfPost(t, rig.database, comment)[1]
				}
				if row.target == held {
					first := commentAttemptSession(t, rig.database, comment, held, 1)
					if retry := commentAttemptSession(t, rig.database, comment, held, 2); first == nil || *first != left || retry != nil {
						t.Fatalf("setup: the first attempt of %s does not name %s, or its Retry names a session before a relay sent it", held, left)
					}
				}
				if row.passed != nil {
					row.passed(t, rig, comment)
				}
				chooseThread(t, rig.database, root, left, false)
				if edit := dispatchAs(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "Which order holds now?"}); edit.Code != http.StatusOK {
					t.Fatalf("edit the comment: status=%d body=%s", edit.Code, edit.Body.String())
				}
				edited := eventOfPost(t, rig.database, "comment.edited", comment)

				var relays atomic.Bool
				deps := rig.deps(t)
				deps.Publisher = client
				deps.Intents = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
					if !relays.Load() {
						return model.IntentOutcome{Retry: true, Unsent: true, Error: "the test holds the mention"}, nil
					}
					return rig.relay(ctx, intent, turn, fence)
				}
				t.Cleanup(runOn(t, New(deps)))
				received := 0
				receivedEdits := func() int {
					t.Helper()
					flushSubscriber(t, subscriber)
					for range len(copies) {
						message := <-copies
						var item contracts.Envelope
						if err := json.Unmarshal(message.Data, &item); err != nil {
							t.Fatalf("decode the copy %q: %v", message.Data, err)
						}
						if item.SourceEventID == strconv.FormatInt(edited, 10) {
							received++
						}
					}
					return received
				}
				testwait.Receive(t, "the edit on its issue's subject while the mention is pending", edits)
				waitFor(t, "the record of the batch that sent the edit to its issue", func() bool {
					destinations, _ := publishedDestinations(t, rig.database, edited)
					return len(destinations) != 0
				})
				if unsent := intentByID(t, rig.database, last.ID); unsent.State != model.IntentPending {
					t.Fatalf("setup: the mention's last attempt reads %s as the edit is read, want %s", unsent.State, model.IntentPending)
				}
				if row.passed != nil {
					waitFor(t, "the comment's edit published while the mention is pending", func() bool { return publishedAt(t, rig.database, edited) != nil })
					if got := receivedEdits(); got != row.edits {
						t.Fatalf("%s received the edit %d times, want %d: no send of the pending attempt can reach it", left, got, row.edits)
					}
					return
				}
				if got := receivedEdits(); got != 0 {
					t.Fatalf("%s received the edit %d times while the mention's last attempt was pending, want it to wait for that attempt", left, got)
				}
				if at := publishedAt(t, rig.database, edited); at != nil {
					t.Fatalf("the edit was published at %v while the mention's last attempt was pending, want it to wait for that attempt", at)
				}
				listener.answer(left, row.answered)
				relays.Store(true)
				if ended := awaitIntentSettled(t, rig.database, last.ID); ended.State != row.settled {
					t.Fatalf("the last attempt of the mention settled %s, want %s", ended.State, row.settled)
				}
				waitFor(t, "the comment's edit published", func() bool { return publishedAt(t, rig.database, edited) != nil })

				if taken := sendsAnsweredOtherThan(listener.sendsUnder(last.DedupeID), sendModeRefused); (len(taken) == 1) != (row.settled == model.IntentSent) {
					t.Fatalf("the listener took %+v of the mention's last attempt, which settled %s", taken, row.settled)
				}
				if got := receivedEdits(); got != row.edits {
					t.Fatalf("%s received the edit %d times, want %d: it was read while the mention's last attempt, which then settled %s, was pending",
						left, got, row.edits, row.settled)
				}
			})
		}
	}
}

// An edit adds a role's mention, and the role's holder, which left the thread, gets it and answers it with an
// error before the outbox reads the edit. That session holds the edit's text already. The edit's write knows no
// session of the role, so where it recorded the edit's recipients, no copy follows. Where the outbox looks them
// up, the mention reads failed and the edit goes to that session, under the mention's key, so the host drops it.
func TestAnEditGoesUnderTheKeyOfItsOwnMentionThatItsSessionAnsweredWithAnError(t *testing.T) {
	t.Parallel()
	withAndWithoutRecordedRecipients(t, requireTheTextOfAnEditOnceAtTheHolderItMentions)
}

func requireTheTextOfAnEditOnceAtTheHolderItMentions(t *testing.T, recorded bool) {
	t.Helper()
	const left, role = "s-edit-answered", "edit-answerer"
	const target = "role:" + role
	listener := newStandInListener(t, map[string]string{left: answersStored}, map[string]string{role: left})
	rig := newRelayRig(t, listener)
	copies := 0
	if !recorded {
		rig.broker.LeaveRecipients()
		copies = 1
	}
	root := seedThreadComment(t, rig.database, relayIssue, "", model.Actor{Kind: "user", ID: "alice"}, nil)
	seedThreadComment(t, rig.database, relayIssue, "", model.Actor{Kind: "session", ID: left}, &root)
	chooseThread(t, rig.database, root, left, false)
	comment := rig.mention(t, "Which order holds?", map[string]any{"reply_to": root})
	if edit := dispatchAs(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment,
		map[string]any{"body": "Which order holds, [reviewer](dispatch://role/" + role + ")?"}); edit.Code != http.StatusOK {
		t.Fatalf("edit the comment: status=%d body=%s", edit.Code, edit.Body.String())
	}
	edited := eventOfPost(t, rig.database, "comment.edited", comment)
	added := requireCommittedIntents(t, rig.database, comment, 1)[0]
	if added.Target != target || added.EventID == nil || *added.EventID != edited {
		t.Fatalf("the edit committed the intent %+v, want one of %s on the edit's event %d", added, target, edited)
	}
	if outcome, err := rig.relay(t.Context(), added, nil, model.Fence{}); err != nil || outcome.State != model.IntentSent {
		t.Fatalf("the relay of the added mention answered %+v, %v, want it sent", outcome, err)
	}
	agentWrite(t, rig, http.MethodPost, "/api/v1/comments/"+comment+"/reply", left,
		map[string]any{"attempt": 1, "error": "The turn ended with no answer."})
	if answered := commentAttempt(t, rig.database, comment, target, 1); answered.state != model.DeliveryStateFailed || answered.sessionID == nil || *answered.sessionID != left {
		t.Fatalf("setup: the answered mention reads %+v, want it failed and naming %s", answered, left)
	}
	if at := publishedAt(t, rig.database, edited); at != nil {
		t.Fatalf("setup: the edit was published at %v, before the outbox ran", at)
	}

	keys := make(chan string, 8)
	rig.published.setNote(func(session string, item contracts.Envelope) string {
		if session == left && item.EventID == envelopeKey(edited) {
			keys <- item.DedupeKey
		}
		return ""
	})
	rig.runRelay(t, nil)
	waitFor(t, "the comment's edit published", func() bool { return publishedAt(t, rig.database, edited) != nil })

	if len(keys) != copies {
		t.Fatalf("the outbox sent %s %d copies of the edit, want %d", left, len(keys), copies)
	}
	for range copies {
		if key, want := <-keys, contracts.AgentSendDedupeKey(left, added.DedupeID); key != want {
			t.Errorf("the edit's copy goes under %q, want the key of its own mention, %q", key, want)
		}
	}
	lane := listener.lanes.of(left)
	if mentions, edits := countOfCopies(lane, sendOf(added.DedupeID)), countOfCopies(lane, envelopeKey(edited)); mentions != 1 || edits != 0 {
		t.Errorf("%s's subject holds the mention %d times and its edit %d times, want the mention once alone (%+v)", left, mentions, edits, lane)
	}
}

// uploadCreditedDocument uploads a document to the rig's issue and credits its one version to
// authors, as their own writes would leave it.
func uploadCreditedDocument(t *testing.T, rig *relayRig, authors []model.Actor) string {
	t.Helper()
	uploaded := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/artifacts",
		map[string]any{"name": "notes.md", "content": "# Notes\n\nThe order the publisher keeps.\n"})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the issue's document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	var answer struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(uploaded.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the upload's answer %s: %v", uploaded.Body.String(), err)
	}
	credits, err := json.Marshal(authors)
	if err != nil {
		t.Fatalf("encode the document's authors: %v", err)
	}
	if _, err := rig.database.Pool.Exec(context.Background(),
		`update artifact_versions set authors = $2 where artifact_id = $1`, answer.Artifact.ID, credits); err != nil {
		t.Fatalf("credit the issue's document: %v", err)
	}
	return answer.Artifact.ID
}
