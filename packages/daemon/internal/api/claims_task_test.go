package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type taskAnswer struct {
	Task       string `json:"task"`
	DeliveryID string `json:"deliveryId,omitempty"`
}

func askTask(h *harness, token claim.Token, session, secret string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/claims/task",
		map[string]string{"claimToken": string(token), "sessionId": session, "secret": secret}, nil)
}

func (c liveClaim) task(t *testing.T) taskAnswer {
	t.Helper()
	recorder := askTask(c.h, c.token, c.session, c.secret)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the task of %s = %d, want 200; body %s", c.token, recorder.Code, recorder.Body)
	}
	var answer taskAnswer
	decodeInto(t, recorder, &answer)
	return answer
}

func taskHarness(t *testing.T) (*harness, *turnClock, liveClaim) {
	t.Helper()
	h := newHarness(t)
	clock := &turnClock{}
	h.supervisor.deps.Clock = clock
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	finishesTurn(t, machineOf(t, tester), tester.token)
	if c := tester.claimNow(t); c.Pending != nil || c.State != supervise.StateIdle {
		t.Fatalf("the tester after its first turn holds %+v in %s, want nothing, idle", c.Pending, c.State)
	}
	return h, clock, tester
}

func publishTestingTask(t *testing.T, h *harness, c liveClaim, id string) taskPublish {
	t.Helper()
	machine := machineOf(t, c)
	hasConnection(h, c.token)
	before := len(h.tasks.to(c.token))
	if err := machine.Handle(context.Background(), supervise.RequestDeliver{Claim: c.token, ID: id, Task: "Test the head of " + c.issue + ".",
		Phase: phase.Testing, Generation: issueGeneration(t, h, c.issue)}); err != nil {
		t.Fatalf("deliver the testing task to %s: %v", c.token, err)
	}
	eventID := publishedTask(t, machine, id)
	sent := h.tasks.to(c.token)[before:]
	if len(sent) != 1 || sent[0].DeliveryID != id || sent[0].EventID != eventID ||
		sent[0].DedupeKey != id || sent[0].Topic != "notifications.role."+string(c.token) || sent[0].Holder != c.session {
		t.Fatalf("the daemon published %+v, want one Envoy card of %s for %s in session %s", sent, id, c.token, c.session)
	}
	return sent[0]
}

func missTaskCard(t *testing.T, h *harness, clock *turnClock, c liveClaim, first taskPublish) {
	t.Helper()
	before := len(h.tasks.to(c.token))
	if fired := clock.fire(h.supervisor.deps.Timeouts.RPC); fired != 1 {
		t.Fatalf("fired %d waits for the card's take, want the one its publication armed", fired)
	}
	machineOf(t, c).Wait()
	if sent := h.tasks.to(c.token)[before:]; len(sent) != 1 || sent[0].DeliveryID != first.DeliveryID ||
		sent[0].DedupeKey != first.DedupeKey || sent[0].EventID != "" {
		t.Fatalf("the daemon published %+v when the take wait ran out, want one deduplicated repeat of %+v", sent, first)
	}
	if p := c.claimNow(t).Pending; p == nil || p.ID != first.DeliveryID || p.EventID != first.EventID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the tester holds %+v once the wait for the take ran out, want %s pending and unconfirmed", p, first.DeliveryID)
	}
}

// The route never answers another live claim's task: another claim's token, a wrong secret, a
// session the claim does not record and an unknown claim are each claim.InvalidSecret. Its twin, in
// the same test: the claim's own token, session and secret are answered.
func TestClaimTaskRefusesACallerThatCannotProveItsClaim(t *testing.T) {
	h, _, tester := taskHarness(t)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	for _, tc := range []struct {
		name            string
		token           claim.Token
		session, secret string
		status          int
		message         string
	}{
		{"another claim's token", tester.token, implementer.session, implementer.secret, claim.InvalidSecret.Status, claim.InvalidSecret.Message},
		{"a wrong secret", tester.token, tester.session, "not-the-secret", claim.InvalidSecret.Status, claim.InvalidSecret.Message},
		{"a wrong session", tester.token, implementer.session, tester.secret, claim.InvalidSecret.Status, claim.InvalidSecret.Message},
		{"a claim the daemon does not hold", "legion-legion-legion-999-tester", tester.session, tester.secret, claim.InvalidSecret.Status, claim.InvalidSecret.Message},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantRefusal(t, askTask(h, tc.token, tc.session, tc.secret), tc.status, tc.message)
		})
	}
	if recorder := askTask(h, tester.token, tester.session, tester.secret); recorder.Code != http.StatusOK {
		t.Fatalf("the tester asking with its own secret = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
}

// The request's schema requires its claim, session and secret, non-empty, as LegionClaimTaskRequest
// requires them: a body without one, or with one empty, does not decode (ClaimTaskRequest's
// UnmarshalJSON), and the route answers it the 400 every undecodable body gets (refuseBadBody),
// naming the field, with no check of its own. A whole body decodes. Red before the requirement was
// the type's, where such a body decoded and the route's own check answered "<field> is required".
// Its plant (prs1-plant-task-schema.patch, run off-box): the type requires nothing.
func TestClaimTaskRequestRequiresItsClaimSessionAndSecret(t *testing.T) {
	h, _, tester := taskHarness(t)
	whole := func() map[string]string {
		return map[string]string{"claimToken": string(tester.token), "sessionId": tester.session, "secret": tester.secret}
	}
	raw, err := json.Marshal(whole())
	if err != nil {
		t.Fatalf("encode the whole body: %v", err)
	}
	var decoded ClaimTaskRequest
	if err := json.Unmarshal(raw, &decoded); err != nil ||
		decoded != (ClaimTaskRequest{ClaimToken: tester.token, SessionID: tester.session, Secret: tester.secret}) {
		t.Fatalf("the whole body decodes to %+v, %v; want the tester's claim, session and secret", decoded, err)
	}
	for _, name := range []string{"claimToken", "sessionId", "secret"} {
		for _, form := range []string{"absent", "empty"} {
			t.Run(name+" "+form, func(t *testing.T) {
				body := whole()
				if form == "absent" {
					delete(body, name)
				} else {
					body[name] = ""
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatalf("encode the body: %v", err)
				}
				var req ClaimTaskRequest
				if err := json.Unmarshal(raw, &req); err == nil || err.Error() != name+" is required" {
					t.Fatalf("a body with %s %s decodes with error %v, want %q", name, form, err, name+" is required")
				}
				wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/task", body, nil),
					http.StatusBadRequest, "invalid request body: "+name+" is required")
			})
		}
	}
}

// A claim the daemon relaunched for a later plugin contract is refused the stale-caller 409, as
// every claim route refuses it, so a process on the earlier contract is answered no task. Its twin,
// in the same test: the same claim, asked while its plugin is current, is answered.
func TestClaimTaskRefusesAStaleClaim(t *testing.T) {
	h, _ := newStaleHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleTester)
	session := "ses_tester"
	current := h.registerContract(boot, session, DaemonAPIVersion(), true)
	if recorder := askTask(h, token, session, current.Secret); recorder.Code != http.StatusOK {
		t.Fatalf("the claim asking while its plugin is current = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	stale := DaemonAPIVersion() - 1
	h.makeStale(t, token, session, current.Secret, stale)
	wantRefusal(t, askTask(h, token, session, current.Secret), http.StatusConflict, claim.StalePluginContract(stale, DaemonAPIVersion()).Message)
}

// A retired claim and a failed one are answered no task, to the session each records, with the
// secret of the claim's last launch (provesTerminalClaim), as claims/owed answers them nothing: a
// reminder that can reach no running worker ends. A wrong secret is refused, and so is another
// session.
func TestClaimTaskIsNoTaskForARetiredOrAFailedClaim(t *testing.T) {
	t.Run("retired", func(t *testing.T) {
		h := newHarness(t)
		token, boot := h.launch("LEGION-208", claim.RoleImplementer)
		registered := h.registered(boot, "ses_implementer")
		h.retire(token)
		recorder := askTask(h, token, "ses_implementer", registered.Secret)
		if recorder.Code != http.StatusOK {
			t.Fatalf("the task of the retired claim = %d %s, want 200", recorder.Code, recorder.Body)
		}
		var answer taskAnswer
		decodeInto(t, recorder, &answer)
		if answer != (taskAnswer{}) {
			t.Fatalf("the retired claim was answered %+v, want no task", answer)
		}
		wantRefusal(t, askTask(h, token, "ses_implementer", "wrong secret"), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
		wantRefusal(t, askTask(h, token, "ses_other", registered.Secret), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	})
	t.Run("failed", func(t *testing.T) {
		h := newHarness(t)
		token, boot := h.launch("LEGION-208", claim.RoleImplementer)
		registered := h.registered(boot, "ses_implementer")
		recorder, answer := h.turnOutcome(claim.TurnOutcomeRequest{
			ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret,
			Generation: registered.Generation, Sequence: 1, Outcome: claim.TurnRefused,
			Message: "400 the provider refused the turn", HTTPStatus: http.StatusBadRequest, Unprompted: true,
		})
		if recorder.Code != http.StatusOK || !answer.Failed {
			t.Fatalf("the refused turn = %d %+v, want 200 with the claim failed; body %s", recorder.Code, answer, recorder.Body)
		}
		own := askTask(h, token, "ses_implementer", registered.Secret)
		if own.Code != http.StatusOK {
			t.Fatalf("the task of the failed claim = %d %s, want 200", own.Code, own.Body)
		}
		var told taskAnswer
		decodeInto(t, own, &told)
		if told != (taskAnswer{}) {
			t.Fatalf("the failed claim was answered %+v, want no task", told)
		}
		wantRefusal(t, askTask(h, token, "ses_implementer", "wrong"), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
		wantRefusal(t, askTask(h, token, "ses_other", registered.Secret), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	})
}

// After the take wait runs out, the claim's own session is answered the text and delivery ID of
// the Envoy card it did not take. The plugin's carried word makes its next turn the task's turn.
// The task retires at that turn's end; neither the shim's hello nor the turn sends another card.
func TestClaimTaskIsThePendingTaskAPromptOfItRanNoTurnFor(t *testing.T) {
	h, clock, tester := taskHarness(t)
	sent := publishTestingTask(t, h, tester, "outbox:42")
	if got := tester.task(t); got != (taskAnswer{}) {
		t.Fatalf("the tester was answered %+v while the first Envoy card could still arrive, want no task", got)
	}
	missTaskCard(t, h, clock, tester, sent)
	beforeAnswer := len(h.tasks.to(tester.token))

	if got := tester.task(t); got.Task != sent.Message || got.DeliveryID != "outbox:42" {
		t.Fatalf("the tester was answered %+v, want the text its Envoy card carried, %q, and the delivery outbox:42", got, sent.Message)
	}

	machine := machineOf(t, tester)
	ctx := context.Background()
	if err := machine.Handle(ctx, supervise.StreamHello{Claim: tester.token, Generation: tester.claimNow(t).Generation}); err != nil {
		t.Fatalf("the shim's hello: %v", err)
	}
	machine.Wait()
	if sent := h.tasks.to(tester.token)[beforeAnswer:]; len(sent) != 0 {
		t.Fatalf("the daemon published %+v by the hello after the answer, want no new Envoy card", sent)
	}
	recorder := h.request(http.MethodPost, "/legion/v1/claims/task", map[string]string{"claimToken": string(tester.token),
		"sessionId": tester.session, "secret": tester.secret, "carried": "outbox:42"}, nil)
	var carried taskAnswer
	decodeInto(t, recorder, &carried)
	if recorder.Code != http.StatusOK || carried != (taskAnswer{}) {
		t.Fatalf("the carried word was answered %d %+v, want 200 and no task", recorder.Code, carried)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: tester.token}); err != nil {
		t.Fatalf("start the turn the plugin starts: %v", err)
	}
	if p := tester.claimNow(t).Pending; p == nil || p.ID != "outbox:42" || p.ConfirmedAt.IsZero() {
		t.Fatalf("the turn the plugin started left %+v, want outbox:42 confirmed by it", p)
	}
	if got := tester.task(t); got != (taskAnswer{}) {
		t.Fatalf("the tester was answered %+v after the task was confirmed, want no task", got)
	}
	finishesTurn(t, machine, tester.token)
	if p := tester.claimNow(t).Pending; p != nil {
		t.Fatalf("the tester holds %+v once that turn ended, want the task retired at its end", p)
	}
	machine.Wait()
	if sent := h.tasks.to(tester.token)[beforeAnswer:]; len(sent) != 0 {
		t.Fatalf("the daemon published %+v by the end of the turn, want no new Envoy card", sent)
	}
}

type askerGone struct{ context.Context }

func (askerGone) Err() error { return context.Canceled }

// Forget ends the D3 mark and allows one new Envoy card for the same delivery, under a fresh key.
// An already ended request is written nothing and logs no failure; an unrelated turn does not
// retire its pending task. TestAnAskWhoseRequestIsDoneIsAnsweredNothingAndLeavesNoMark covers the
// case where the request ends while the machine decides.
func TestClaimTaskMarkIsLeftByNoAnswerTheAgentDidNotGet(t *testing.T) {
	for _, lost := range []string{"forgotten by the plugin", "cancelled by the asker"} {
		t.Run(lost, func(t *testing.T) {
			h, clock, tester := taskHarness(t)
			first := publishTestingTask(t, h, tester, "outbox:42")
			missTaskCard(t, h, clock, tester, first)
			if lost == "forgotten by the plugin" {
				if got := tester.task(t); got.DeliveryID != "outbox:42" {
					t.Fatalf("the tester was answered %+v, want its pending task outbox:42", got)
				}
				beforeForget := len(h.tasks.to(tester.token))
				recorder := h.request(http.MethodPost, "/legion/v1/claims/task", map[string]string{"claimToken": string(tester.token),
					"sessionId": tester.session, "secret": tester.secret, "forget": "outbox:42"}, nil)
				var answer taskAnswer
				decodeInto(t, recorder, &answer)
				if recorder.Code != http.StatusOK || answer != (taskAnswer{}) {
					t.Fatalf("the forget was answered %d %+v, want 200 and no task", recorder.Code, answer)
				}
				machine := machineOf(t, tester)
				if err := machine.Handle(context.Background(), supervise.StreamHello{Claim: tester.token, Generation: tester.claimNow(t).Generation}); err != nil {
					t.Fatalf("the shim's hello: %v", err)
				}
				machine.Wait()
				if sent := h.tasks.to(tester.token)[beforeForget:]; len(sent) != 1 || sent[0].DeliveryID != first.DeliveryID ||
					sent[0].DedupeKey == first.DedupeKey || sent[0].DedupeKey == "" || sent[0].EventID == "" {
					t.Fatalf("the daemon published %+v by the hello after the forget, want one new Envoy card for %s under a fresh key", sent, first.DeliveryID)
				}
				return
			}
			encoded, err := json.Marshal(map[string]string{"claimToken": string(tester.token), "sessionId": tester.session, "secret": tester.secret})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequestWithContext(askerGone{context.Background()}, http.MethodPost, "/legion/v1/claims/task", bytes.NewReader(encoded))
			recorder := httptest.NewRecorder()
			h.handler.ServeHTTP(recorder, req)
			if recorder.Body.Len() != 0 {
				t.Fatalf("the ended ask was written %d %s, want nothing", recorder.Code, recorder.Body)
			}
			if failed := h.serverLog.lines("could not"); len(failed) != 0 {
				t.Fatalf("the ended ask logged %q, want no failure", failed)
			}
			machine := machineOf(t, tester)
			ctx := context.Background()
			if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: tester.token}); err != nil {
				t.Fatalf("start a turn of another origin: %v", err)
			}
			if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
				t.Fatalf("end that turn: %v", err)
			}
			if p := tester.claimNow(t).Pending; p == nil || p.ID != "outbox:42" {
				t.Fatalf("the end of the turn of another origin left %+v, want outbox:42 still pending, not retired as an asked task's turn would", p)
			}
		})
	}
}

func standingRunWait(t *testing.T, h *harness, c liveClaim, id string, wakeAt time.Time) record.Run {
	t.Helper()
	var run record.Run
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		found, ok, err := records.RunOfClaim(ctx, tx, c.issue, issueGeneration(t, h, c.issue), c.token)
		if err != nil || !ok {
			t.Fatalf("read the run of %s: found %t, %v", c.token, ok, err)
		}
		run = found
		return records.PutRunWait(ctx, tx, run.Ref, c.token, record.RunWait{ID: id, WaitingOn: "the check result",
			Session: c.session, TakenEntry: run.Entry.Entry, DeclaredAt: time.Now().UTC(), WakeAt: wakeAt})
	}); err != nil {
		t.Fatalf("declare a wait on the run of %s: %v", c.token, err)
	}
	return run
}

// While a wait the claim declared stands, before the time it named, the claim is answered no
// task, whatever it holds: the agent that declared a wait is told nothing again before that time.
// Its controls: the same claim is answered its task once the wait ends, and a wait whose time has
// come holds nothing back.
func TestClaimTaskIsNoTaskWhileTheClaimsDeclaredWaitStands(t *testing.T) {
	h, clock, tester := taskHarness(t)
	sent := publishTestingTask(t, h, tester, "outbox:42")
	missTaskCard(t, h, clock, tester, sent)
	run := standingRunWait(t, h, tester, "wait-a", time.Now().UTC().Add(time.Hour))

	if got := tester.task(t); got != (taskAnswer{}) {
		t.Fatalf("the tester whose wait stands was answered %+v, want no task", got)
	}

	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().EndRunWait(ctx, tx, run.Ref, "wait-a", "news", "test-news", time.Now().UTC())
		return err
	}); err != nil {
		t.Fatalf("end the wait: %v", err)
	}
	if got := tester.task(t); got.Task != sent.Message || got.DeliveryID != "outbox:42" {
		t.Fatalf("the tester whose wait ended was answered %+v, want its pending task", got)
	}

	standingRunWait(t, h, tester, "wait-b", time.Now().UTC().Add(-time.Minute))
	if got := tester.task(t); got.Task != sent.Message || got.DeliveryID != "outbox:42" {
		t.Fatalf("the tester whose wait's time has come was answered %+v, want its pending task", got)
	}
}

// A claim that holds no task and owes nothing is answered no task: the tester of an issue that
// has moved on to reviewing, between turns.
func TestClaimTaskIsNoTaskForAClaimThatHoldsNoTaskAndOwesNothing(t *testing.T) {
	h, _, tester := taskHarness(t)
	setIssue(t, h, "LEGION-208", func(issue *record.Issue) { issue.Phase = phase.Reviewing })
	if got := tester.task(t); got != (taskAnswer{}) {
		t.Fatalf("the tester of an issue in reviewing was answered %+v, want no task", got)
	}
}
