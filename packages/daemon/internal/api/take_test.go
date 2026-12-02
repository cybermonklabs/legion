package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTakeRouteAcceptsTheAgentFormAndTheBootForm(t *testing.T) {
	h := newTakeHarness(t)
	for _, boot := range []bool{false, true} {
		issue := "LEGION-208"
		if boot {
			issue = "LEGION-209"
		}
		c := h.readyClaim(issue, claim.RoleImplementer)
		v := h.deliverTask(supervise.RequestDeliver{Claim: c.token, Task: "implement it"})
		req := takeOf(c, v)
		if boot {
			req.AgentCaller, req.BootCaller = claim.AgentCaller{}, c.byBoot()
		}
		rr, answer := h.postTake(req)
		wantAccepted(t, rr, answer, "implement it")
		if got := h.stored(c.token); got.TaskTaken != v.Number || got.TaskTakeState != supervise.TakeAccepted || got.Pending == nil || got.Pending.ConfirmedAt.IsZero() {
			t.Fatalf("take not recorded: %+v", got)
		}
	}
}

func TestTakeRouteRefusesAnUnknownCallerWithACodeAndRecordsNothing(t *testing.T) {
	h := newTakeHarness(t)
	c := h.readyClaim("LEGION-209", claim.RoleImplementer)
	v := h.deliverTask(supervise.RequestDeliver{Claim: c.token, Task: "the task"})
	before := h.stored(c.token)
	for _, tc := range []struct {
		name          string
		change        func(map[string]any)
		status        int
		code, message string
	}{
		{"no caller", func(b map[string]any) { delete(b, "claimToken"); delete(b, "sessionId"); delete(b, "secret") }, 400, "INVALID_CALLER", ""},
		{"both callers", func(b map[string]any) { b["bootToken"] = c.boot }, 400, "INVALID_CALLER", ""},
		{"no generation", func(b map[string]any) { delete(b, "generation") }, 400, "MISSING_FIELD", "generation is required"},
		{"no session", func(b map[string]any) { delete(b, "sessionId") }, 400, "MISSING_FIELD", "sessionId is required"},
		{"wrong secret", func(b map[string]any) { b["secret"] = "wrong" }, claim.InvalidSecret.Status, "INVALID_SESSION_SECRET", claim.InvalidSecret.Message},
		{"unknown claim", func(b map[string]any) { b["claimToken"] = "legion-legion-legion-999-tester" }, claim.InvalidSecret.Status, "INVALID_SESSION_SECRET", claim.InvalidSecret.Message},
		{"unknown boot", func(b map[string]any) {
			delete(b, "claimToken")
			delete(b, "sessionId")
			delete(b, "secret")
			b["bootToken"] = "wrong"
		}, claim.InvalidBootToken.Status, "INVALID_BOOT_TOKEN", claim.InvalidBootToken.Message},
		{"wrong boot generation", func(b map[string]any) {
			delete(b, "claimToken")
			delete(b, "sessionId")
			delete(b, "secret")
			b["bootToken"], b["generation"] = c.boot, c.generation+1
		}, claim.StaleGeneration.Status, "STALE_GENERATION", claim.StaleGeneration.Message},
		{"unknown member", func(b map[string]any) { b["prompt"] = "push" }, 400, "INVALID_BODY", ""},
	} {
		for _, route := range []string{"take", "task-seen", "task"} {
			t.Run(tc.name+" on "+route, func(t *testing.T) {
				b := map[string]any{"claimToken": c.token, "sessionId": c.session, "secret": c.secret, "generation": c.generation}
				if route != "task" {
					b["number"], b["epoch"], b["revision"] = v.Number, v.Epoch, v.Revision
				}
				tc.change(b)
				rr := h.request(http.MethodPost, "/legion/v1/claims/"+route, b, nil)
				message := refused(t, rr, tc.status, tc.code)
				if tc.message != "" && message != tc.message {
					t.Fatalf("refusal = %q, want %q", message, tc.message)
				}
				if got := h.stored(c.token); got.TaskTaken != 0 || got.TaskTakeState != before.TaskTakeState || got.TaskSeenRevision != before.TaskSeenRevision || !got.Pending.ConfirmedAt.IsZero() {
					t.Fatalf("refusal changed the claim: %+v", got)
				}
			})
		}
	}
	wrong := takeOf(c, v)
	wrong.SessionID = "ses_someone_else"
	rr, _ := h.postTake(wrong)
	refused(t, rr, claim.SameAgentRefusal.Status, "SESSION_MISMATCH")
	if got := h.stored(c.token); got.TaskTaken != 0 || got.TaskTakeState != "" {
		t.Fatalf("wrong session changed claim: %+v", got)
	}
}

func TestTakeRouteAnswersAStaleClaimRefusedStalePluginRatherThan409(t *testing.T) {
	h := newTakeHarness(t)
	c := h.readyClaim("LEGION-209", claim.RoleImplementer)
	v := h.deliverTask(supervise.RequestDeliver{Claim: c.token, Task: "the task"})
	stale := DaemonAPIVersion() + 1
	h.makeStale(t, c.token, c.session, c.secret, stale)
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: c.token, SessionID: c.session, Secret: c.secret, Generation: c.generation,
	}, nil), http.StatusConflict, claim.StalePluginContract(stale, DaemonAPIVersion()).Message)
	rr, answer := h.postTake(takeOf(c, v))
	wantTake(t, rr, answer, claim.TakeResponse{Outcome: string(supervise.TakeOutcomeRefused), Hold: supervise.HoldStalePlugin})
	if got := h.stored(c.token); got.TaskTaken != 0 || got.TaskTakeState != supervise.TakeRefused {
		t.Fatalf("wrong take record: %+v", got)
	}
	seen := h.request(http.MethodPost, "/legion/v1/claims/task-seen", claim.TaskSeenRequest{AgentCaller: c.agent(), Generation: c.generation, Number: v.Number, Epoch: v.Epoch, Revision: v.Revision + 1}, nil)
	if seen.Code != http.StatusNoContent {
		t.Fatalf("seen = %d: %s", seen.Code, seen.Body)
	}
	rr, task := h.postTask(claim.TaskRequest{AgentCaller: c.agent(), Generation: c.generation})
	if rr.Code != http.StatusOK || task.Task == nil || *task.Task != v {
		t.Fatalf("task = %d %+v, want %+v", rr.Code, task, v)
	}
}

func TestTurnOutcomeOfAStaleClaimNamingItsTakeFinishesTheTask(t *testing.T) {
	h := newTakeHarness(t)
	c := h.readyClaim("LEGION-209", claim.RoleImplementer)
	v := h.takesTurnEndsWithItsReportToCome(c)
	stale := DaemonAPIVersion() + 1
	if stale < entryNumber(taskTakeContract) {
		t.Fatal("test requires a stale contract that can take")
	}
	h.makeStale(t, c.token, c.session, c.secret, stale)
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: c.token, SessionID: c.session, Secret: c.secret, Generation: c.generation,
	}, nil), http.StatusConflict, claim.StalePluginContract(stale, DaemonAPIVersion()).Message)
	rr, _ := h.turnOutcome(claim.TurnOutcomeRequest{AgentCaller: c.agent(), Generation: c.generation, Sequence: 1, Outcome: claim.TurnClean, Task: v.Number})
	if rr.Code != http.StatusOK {
		t.Fatalf("report = %d: %s", rr.Code, rr.Body)
	}
	if got := h.stored(c.token); got.TaskFinished != v.Number || got.Pending != nil && got.Pending.Number == v.Number {
		t.Fatalf("task %d not finished: %+v", v.Number, got)
	}
	if _, ok := h.taskValues().Value(c.token); ok {
		t.Fatal("finished value remains in the bucket")
	}
}

func TestTakeRouteAnswersRefusedNotOwedAndDroppedOverARealMachine(t *testing.T) {
	h := newTakeHarness(t)
	holds := true
	h.supervisor.deps.PhaseHolds = func(context.Context, supervise.Claim, supervise.Delivery) (bool, error) { return holds, nil }
	c := h.readyClaim("LEGION-209", claim.RoleImplementer)
	v := h.deliverTask(supervise.RequestDeliver{Claim: c.token, Task: "implement it", Phase: phase.Implementing, Generation: 1})
	notOwed := v
	notOwed.Number++
	rr, answer := h.postTake(takeOf(c, notOwed))
	wantTake(t, rr, answer, claim.TakeResponse{Outcome: string(supervise.TakeOutcomeRefused), Hold: supervise.HoldNotOwed})
	if got := h.stored(c.token); got.TaskTaken != 0 || got.TaskTakeState != "" || got.TaskSeenRevision.Revision != 0 {
		t.Fatalf("refusal recorded a take: %+v", got)
	}
	holds = false
	rr, answer = h.postTake(takeOf(c, v))
	wantTake(t, rr, answer, claim.TakeResponse{Outcome: string(supervise.TakeOutcomeDropped)})
	if got := h.stored(c.token); got.Pending != nil || got.TaskTaken != 0 {
		t.Fatalf("dropped task remained: %+v", got)
	}
	if _, ok := h.taskValues().Value(c.token); ok {
		t.Fatal("dropped value remains in the bucket")
	}
	read, task := h.postTask(claim.TaskRequest{AgentCaller: c.agent(), Generation: c.generation})
	if read.Code != http.StatusOK || task != (claim.TaskResponse{}) {
		t.Fatalf("read after drop = %d %+v", read.Code, task)
	}
}

func TestTakeRouteAnswersARepeatedTakeTheSameTextAndAppliesNothingAgain(t *testing.T) {
	h := newTakeHarness(t)
	c := h.readyClaim("LEGION-209", claim.RoleImplementer)
	v := h.deliverTask(supervise.RequestDeliver{Claim: c.token, Task: "the task"})
	rr, first := h.postTake(takeOf(c, v))
	wantAccepted(t, rr, first, "the task")
	before := h.stored(c.token)
	writes, deletes := len(h.taskValues().Writes()), len(h.taskValues().Deletes())
	rr, again := h.postTake(takeOf(c, v))
	wantAccepted(t, rr, again, first.Text)
	h.supervisor.restart(t, c.token)
	rr, again = h.postTake(takeOf(c, v))
	wantAccepted(t, rr, again, first.Text)
	if got := h.stored(c.token); got.TaskTaken != before.TaskTaken || got.TaskTakeState != before.TaskTakeState || got.Pending == nil || !got.Pending.ConfirmedAt.Equal(before.Pending.ConfirmedAt) || got.Pending.TakenText != first.Text {
		t.Fatalf("repeated take changed record: %+v", got)
	}
	if len(h.taskValues().Writes()) != writes || len(h.taskValues().Deletes()) != deletes {
		t.Fatal("repeated take changed the bucket")
	}
}

func TestTakeRouteRecordsATaskSeenReport(t *testing.T) {
	h := newTakeHarness(t)
	c := h.readyClaim("LEGION-209", claim.RoleImplementer)
	v := h.deliverTask(supervise.RequestDeliver{Claim: c.token, Task: "the task"})
	for _, boot := range []bool{false, true} {
		req := claim.TaskSeenRequest{AgentCaller: c.agent(), Generation: c.generation, Number: v.Number, Epoch: v.Epoch, Revision: v.Revision}
		if boot {
			req.AgentCaller, req.BootCaller = claim.AgentCaller{}, c.byBoot()
			req.Revision++
		}
		rr := h.request(http.MethodPost, "/legion/v1/claims/task-seen", req, nil)
		if rr.Code != http.StatusNoContent || rr.Body.Len() != 0 {
			t.Fatalf("seen = %d: %s", rr.Code, rr.Body)
		}
		if got := h.stored(c.token); got.TaskSeenRevision != (supervise.TaskRevision{Epoch: req.Epoch, Revision: req.Revision}) || got.TaskTakeState != "" {
			t.Fatalf("wrong seen record: %+v", got)
		}
	}
}

func TestTakeRouteTaskReadAnswersTheValueAndTheFinishedNumber(t *testing.T) {
	h := newTakeHarness(t)
	c := h.readyClaim("LEGION-209", claim.RoleImplementer)
	agent := claim.TaskRequest{AgentCaller: c.agent(), Generation: c.generation}
	boot := claim.TaskRequest{BootCaller: c.byBoot(), Generation: c.generation}
	read := func(req claim.TaskRequest, want claim.TaskResponse) {
		t.Helper()
		rr, got := h.postTask(req)
		if rr.Code != http.StatusOK || !reflect.DeepEqual(got, want) {
			t.Fatalf("read = %d %+v (%s), want %+v", rr.Code, got, rr.Body, want)
		}
	}
	read(agent, claim.TaskResponse{})
	v := h.takesTurnEndsWithItsReportToCome(c)
	read(agent, claim.TaskResponse{Task: &v})
	read(boot, claim.TaskResponse{Task: &v})
	rr, _ := h.turnOutcome(claim.TurnOutcomeRequest{AgentCaller: c.agent(), Generation: c.generation, Sequence: 1, Outcome: claim.TurnClean, Task: v.Number})
	if rr.Code != http.StatusOK {
		t.Fatalf("report = %d: %s", rr.Code, rr.Body)
	}
	read(boot, claim.TaskResponse{Finished: v.Number})
}

func TestTakeRouteRegisterAnswerCarriesTheValueAndTheFinishedNumber(t *testing.T) {
	h := newTakeHarness(t)
	token, boot := h.launch("LEGION-209", claim.RoleImplementer)
	h.registered(boot, "ses_implementer")
	v := h.deliverTask(supervise.RequestDeliver{Claim: token, Task: "the task"})
	reg := h.registered(boot, "ses_implementer")
	if reg.Task == nil || *reg.Task != v || reg.Finished != 0 {
		t.Fatalf("register = %+v, want task %+v and no finish", reg, v)
	}
	c := takeClaim{token: token, boot: boot, session: "ses_implementer", secret: reg.Secret, generation: reg.Generation}
	h.takeReady(c)
	rr, answer := h.postTake(takeOf(c, v))
	wantAccepted(t, rr, answer, "the task")
	h.startAndEndTurn(token)
	rr, _ = h.turnOutcome(claim.TurnOutcomeRequest{BootCaller: c.byBoot(), Generation: c.generation, Sequence: 1, Outcome: claim.TurnClean, Task: v.Number})
	if rr.Code != http.StatusOK {
		t.Fatalf("report = %d: %s", rr.Code, rr.Body)
	}
	// The register fields are served only while the claim holds a take row.
	next := h.deliverTask(supervise.RequestDeliver{Claim: token, Task: "the next task"})
	boot = h.relaunch(token)
	reg = h.registered(boot, c.session)
	if reg.Task == nil || *reg.Task != next || reg.Finished != v.Number {
		t.Fatalf("register = %+v, want next task %+v and %d finished", reg, next, v.Number)
	}
}

func TestTakeRouteTurnOutcomeWithAProviderErrorStartsTheWaitAndKeepsTheNumber(t *testing.T) {
	h := newTakeHarness(t)
	c := h.readyClaim("LEGION-209", claim.RoleImplementer)
	v := h.takesTurnEndsWithItsReportToCome(c)
	rr, _ := h.turnOutcome(claim.TurnOutcomeRequest{AgentCaller: c.agent(), Generation: c.generation, Sequence: 1, Outcome: claim.TurnRefused, Message: "overloaded", Task: v.Number,
		ProviderError: &claim.ProviderError{Status: 503, Provider: "anthropic", Model: "claude-opus", Message: "overloaded", Retryable: true}})
	if rr.Code != http.StatusOK {
		t.Fatalf("report = %d: %s", rr.Code, rr.Body)
	}
	if got := h.stored(c.token); got.Pending == nil || got.Pending.Number != v.Number || !got.Pending.ConfirmedAt.IsZero() || got.Pending.ProviderErrorRetries != 1 || got.ProviderErrorRun != 1 || got.TaskFinished != 0 {
		t.Fatalf("wrong retry record: %+v", got)
	}
	if held, ok := h.taskValues().Value(c.token); !ok || held.Number != v.Number {
		t.Fatalf("bucket = %+v, want task %d", held, v.Number)
	}
	rr, answer := h.postTake(takeOf(c, v))
	wantTake(t, rr, answer, claim.TakeResponse{Outcome: string(supervise.TakeOutcomeRefused), Hold: supervise.HoldProviderError})
}

func TestARegistrationAtZeroReadsNoBucketAndAnswersAsMainDoes(t *testing.T) {
	h := newHarness(t)
	if h.supervisor.deps.TaskTakeContract != 0 || h.supervisor.deps.TaskValues != nil {
		t.Fatal("the push harness must have the switch off and no bucket")
	}
	token, boot := h.launch("LEGION-209", claim.RoleImplementer)
	if err := h.machine(token).Handle(h.ctx, supervise.RequestDeliver{Claim: token, Task: "push it"}); err != nil {
		t.Fatal(err)
	}
	assertPushRegister(t, h, boot)
	c := h.readyTake(token, boot, "ses_implementer")
	rr, take := h.postTake(takeOf(c, claim.TaskValue{Number: 1, Epoch: "epoch", Revision: 1}))
	wantTake(t, rr, take, claim.TakeResponse{Outcome: string(supervise.TakeOutcomeRefused), Hold: supervise.HoldNotOwed})
	rr, task := h.postTask(claim.TaskRequest{AgentCaller: c.agent(), Generation: c.generation})
	if rr.Code != http.StatusOK || task != (claim.TaskResponse{}) {
		t.Fatalf("push task read = %d %+v", rr.Code, task)
	}
	rr = h.request(http.MethodPost, "/legion/v1/claims/task-seen", claim.TaskSeenRequest{AgentCaller: c.agent(), Generation: c.generation, Number: 1, Epoch: "epoch", Revision: 1}, nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("push seen report = %d: %s", rr.Code, rr.Body)
	}
	if got := h.stored(token).TaskSeenRevision; got != (supervise.TaskRevision{}) {
		t.Fatalf("seen revision of a push row = %+v, want unchanged", got)
	}
}

func assertPushRegister(t *testing.T, h *harness, boot string) {
	t.Helper()
	rr := h.register(boot, "ses_implementer")
	if rr.Code != http.StatusOK {
		t.Fatalf("register = %d: %s", rr.Code, rr.Body)
	}
	var keys map[string]json.RawMessage
	decodeInto(t, rr, &keys)
	for _, key := range []string{"task", "finished"} {
		if _, ok := keys[key]; ok {
			t.Fatalf("push register serves %s: %s", key, rr.Body)
		}
	}
	for _, key := range []string{"claimToken", "secret", "promptAgents", "generation"} {
		if _, ok := keys[key]; !ok {
			t.Fatalf("push register omitted %s: %s", key, rr.Body)
		}
	}
}

func TestEveryAPIReaderTellsAPushRowByItsMarker(t *testing.T) {
	t.Run("register", func(t *testing.T) {
		h := newHarness(t)
		token, boot := h.launch("LEGION-209", claim.RoleImplementer)
		if err := h.machine(token).Handle(h.ctx, supervise.RequestDeliver{Claim: token, Task: "push it"}); err != nil {
			t.Fatal(err)
		}
		if p := h.machine(token).Claim().Pending; p == nil || p.Number != 0 {
			t.Fatalf("expected push row, got %+v", p)
		}
		assertPushRegister(t, h, boot)
	})
	t.Run("stale turn outcome", func(t *testing.T) {
		h := newHarness(t)
		c := h.readyClaim("LEGION-209", claim.RoleImplementer)
		m := h.machine(c.token)
		for _, ev := range []supervise.Event{supervise.RequestDeliver{Claim: c.token, ID: "push", Task: "push it"}, supervise.StreamTurnStart{Claim: c.token, DeliveryID: "push"}} {
			if err := m.Handle(h.ctx, ev); err != nil {
				t.Fatal(err)
			}
		}
		if p := m.Claim().Pending; p == nil || p.Number != 0 || p.ConfirmedAt.IsZero() {
			t.Fatalf("expected confirmed push row, got %+v", p)
		}
		// Main allows a working claim to report even when stale. Test the stale idle path
		// with a confirmed push row still held, not the working-claim exception.
		idle := m.Claim()
		idle.State = supervise.StateIdle
		if err := h.store.PutClaim(h.ctx, idle); err != nil {
			t.Fatal(err)
		}
		h.supervisor.restart(t, c.token)
		stale := DaemonAPIVersion() + 1
		h.makeStale(t, c.token, c.session, c.secret, stale)
		rr, _ := h.turnOutcome(claim.TurnOutcomeRequest{AgentCaller: c.agent(), Generation: c.generation, Sequence: 1, Outcome: claim.TurnClean})
		wantRefusal(t, rr, http.StatusConflict, claim.StalePluginContract(stale, DaemonAPIVersion()).Message)
	})
	t.Run("completion", func(t *testing.T) {
		p := &supervise.Delivery{Number: 0, ID: "push", Task: "test it", Phase: phase.Testing, Generation: 2, Entry: 3, ConfirmedAt: time.Now()}
		got, entry, reason := claimServes(supervise.Claim{Pending: p}, record.Issue{Key: "LEGION-209", Phase: phase.Testing, Generation: 2})
		if got != 2 || entry != 3 || reason != "" {
			t.Fatalf("confirmed push row serves (%d, %d, %q), want (2, 3, empty)", got, entry, reason)
		}
	})
}
