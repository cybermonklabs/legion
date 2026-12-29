package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNoReadOfARunShowsAPlansWordsFromASourceItsReaderLost(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	c := w.converse(t, w.bob)
	c.ask(t, "what is VAULT-1 about", harbourAnswer, &scriptedDecisions{})
	c.file(t, "file an issue for that in "+commandWitnessProject)
	reads := func() map[string]string {
		t.Helper()
		said := map[string]string{"the events": barRunSays(t, w.bob, c.last)}
		for name, path := range map[string]string{"the run": "", "the plan": "/plan"} {
			res := dispatchRequest(t, w.bob, http.MethodGet, commandBarRuns+"/"+c.last+path, nil, "")
			requireCommandStatus(t, "read "+name, res, http.StatusOK)
			said[name] = res.Body.String()
		}
		return said
	}
	for _, name := range []string{"the run", "the plan"} {
		if said := reads()[name]; !strings.Contains(said, "Change the lock") {
			t.Fatalf("while bob sees VAULT, %s holds %s, want the title the run wrote", name, said)
		}
	}
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	for name, said := range reads() {
		if strings.Contains(said, "Change the lock") {
			t.Errorf("after bob lost VAULT, %s still holds the title made from it: %s", name, said)
		}
	}
}

func TestARunThatRecordedNoSourceKeepsWordsThatOnlyLookLikeAKey(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	c := w.converse(t, w.bob)
	c.ask(t, "how are the names stored", "The names are UTF-8, and SHA-256 signs them.", &scriptedDecisions{})
	if _, err := w.db.Pool.Exec(t.Context(), `update going_run_steps set body = body - 'made_from' where run_id = $1::uuid`, c.last); err != nil {
		t.Fatal(err)
	}
	if says := barRunSays(t, w.bob, c.last); !strings.Contains(says, "SHA-256 signs them") || strings.Contains(says, goingWordsHidden) {
		t.Errorf("bob lost nothing, and his run says:\n%s\nwant its answer", says)
	}
}

func TestATokenHearsNoRunWithoutSourcesThatNamesAProjectItDoesNotRead(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	c := w.converse(t, w.alice)
	c.ask(t, "what is the harbour code", "VAULT-1 says the harbour code is "+harbourCode+".", &scriptedDecisions{})
	if _, err := w.db.Pool.Exec(t.Context(), `update going_run_steps set body = body - 'made_from' where run_id = $1::uuid`, c.last); err != nil {
		t.Fatal(err)
	}
	if says := barRunSays(t, w.alice, c.last); !strings.Contains(says, harbourCode) {
		t.Fatalf("alice reads VAULT, and her run says:\n%s\nwant its answer", says)
	}
	if says := barRunSays(t, w.tokenFor(t, commandWitnessProject), c.last); strings.Contains(says, harbourCode) {
		t.Errorf("a token of %s alone hears a run that names VAULT-1:\n%s", commandWitnessProject, says)
	}
}

func TestAPlanWithoutWordsKeepsNamesAndTakesOutTextAtAnyDepth(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]string{
		"a field": `{"issue":"FERRY-1","title":"the lock"}`,
		"a list":  `{"issue":"FERRY-1","labels":["the lock"]}`,
		"a claim": `{"issue":"FERRY-1","claim":{"kind":"user","id":"bob"},"note":"the lock"}`,
		"an edit": `{"issue":"FERRY-1","ops":[{"op":"replace","text":"the lock"}]}`,
	} {
		kept := string(withoutWords(json.RawMessage(held)))
		if strings.Contains(kept, "the lock") || !strings.Contains(kept, `"FERRY-1"`) {
			t.Errorf("%s: %s becomes %s, want the issue and none of the text", name, held, kept)
		}
	}
}

func (w commandWitness) planFromVault(t *testing.T) (string, goingplan.Plan) {
	t.Helper()
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	c := w.converse(t, w.bob)
	c.ask(t, "what is VAULT-1 about", harbourAnswer, &scriptedDecisions{})
	c.script.Store(&scriptedDecisions{yes: []string{"op:create"}, picks: map[string]string{"project:$0": commandWitnessProject}})
	c.writer.say(`{"issues":[{"title":"Change the lock of the gate"}]}`)
	res := dispatchRequest(t, w.bob, http.MethodPost, commandBarRuns,
		goingRunInput{Words: "file an issue for that in " + commandWitnessProject, Line: "do", Continues: c.last}, "")
	requireCommandStatus(t, "start a change run", res, http.StatusCreated)
	path := commandBarRuns + "/" + decodeBody[struct{ ID string }](t, res).ID
	testwait.Until(t, "the plan to wait for its person", func() (string, bool) {
		read := dispatchRequest(t, w.bob, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the run", read, http.StatusOK)
		state := decodeBody[struct{ State string }](t, read).State
		return state, state == "waiting"
	})
	read := dispatchRequest(t, w.bob, http.MethodGet, path+"/plan", nil, "")
	requireCommandStatus(t, "read the plan", read, http.StatusOK)
	return path, decodeBody[goingplan.Plan](t, read)
}

func TestTheReviewOfAPlanAnswersWithoutWordsFromASourceItsReaderLost(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	path, plan := w.planFromVault(t)
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	res := dispatchRequest(t, w.bob, http.MethodPut, path+"/plan-review",
		goingReviewInput{Decision: "reject", Plan: plan.Number, Version: plan.Version}, "")
	requireCommandStatus(t, "reject the plan", res, http.StatusOK)
	if said := res.Body.String(); strings.Contains(said, "Change the lock") || !strings.Contains(said, `"rejected"`) {
		t.Errorf("after bob lost VAULT, the answer to his rejection is %s, want the rejected plan without its title", said)
	}
}

func TestAStoredReviewIsGivenAgainOnlyWhileItsPersonSeesItsSources(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	path, plan := w.planFromVault(t)
	reject := func() (int, string) {
		t.Helper()
		req := newDispatchRequest(t, http.MethodPut, path+"/plan-review",
			goingReviewInput{Decision: "reject", Plan: plan.Number, Version: plan.Version}, "")
		req.Header.Set(contracts.IdempotencyKeyHeader, "reject-once")
		res := httptest.NewRecorder()
		w.bob.ServeHTTP(res, req)
		return res.Code, res.Body.String()
	}
	status, first := reject()
	if status != http.StatusOK || !strings.Contains(first, "Change the lock") {
		t.Fatalf("the first rejection answers %d %s, want the plan with its title", status, first)
	}
	if _, again := reject(); again != first {
		t.Fatalf("while bob sees VAULT, the same request answers %s, want the first answer again", again)
	}
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	if status, again := reject(); strings.Contains(again, "Change the lock") || status != http.StatusNotFound {
		t.Errorf("after bob lost VAULT, the same request answers %d %s, want 404 and no title", status, again)
	}
}
