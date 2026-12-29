package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
