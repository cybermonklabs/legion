package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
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

func TestARunWithoutSourcesIsHiddenByWordsThatSayMoreThanTheKeyItsPersonTyped(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	private := w.vaultIssue(t)
	runs := map[string]bool{
		"[Vault work](dispatch://" + private + ") is the issue.":       true,
		"I cannot find " + private + ". Which issue do you mean?":      false,
		"The names are UTF-8, and nothing else is written about them.": false,
	}
	paths := map[string]string{}
	for reply := range runs {
		paths[reply] = w.ask(t, goingRunInput{Words: "read " + strings.ToLower(private), Line: "ask"})
		w.tell(t, paths[reply], replyFrame(t, reply))
		w.stop(t, paths[reply])
	}
	check := func(reader string, lost bool) {
		t.Helper()
		for reply, names := range runs {
			hidden, err := w.server.hidesRunWords(t.Context(), model.Actor{Kind: "user", ID: commandWitnessAlice, Credential: personCredential, Proven: true},
				strings.TrimPrefix(paths[reply], commandBarRuns+"/"))
			if err != nil || hidden != (lost && names) {
				t.Errorf("%s: the run that says %q is hidden: %t (%v), want %t", reader, reply, hidden, err, lost && names)
			}
		}
	}
	check("control: alice", false)
	w.leaveVault(t, private)
	check("alice, who lost VAULT", true)
}

func TestAPlanWithoutWordsKeepsNamesAndTakesOutTextAtAnyDepth(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]string{
		"a field": `{"issue":"FERRY-1","title":"the lock"}`,
		"a list":  `{"issue":"FERRY-1","labels":["the lock"]}`,
		"a claim": `{"issue":"FERRY-1","claim":{"kind":"user","id":"bob"},"note":"the lock"}`,
		"an edit": `{"issue":"FERRY-1","ops":[{"op":"replace","text":"the lock"}]}`,
		"a call":  `{"method":"PATCH","path":"/api/v2/issues/FERRY-1","body":{"status":"done","title":"the lock"}}`,
	} {
		kept := string(withoutWords(json.RawMessage(held)))
		if strings.Contains(kept, "the lock") || !strings.Contains(kept, `FERRY-1"`) {
			t.Errorf("%s: %s becomes %s, want the issue and none of the text", name, held, kept)
		}
	}
	for _, names := range []string{`{"method":"PATCH","path":"/api/v2/issues/FERRY-1","body":{"status":"done"}}`, `{"method":"PUT","path":"/api/v2/issues/FERRY-1/claim"}`} {
		if kept := withoutWords(json.RawMessage(names)); !goingplan.SameValue(json.RawMessage(names), kept) {
			t.Errorf("a call of names alone, %s, becomes %s; want it unchanged, as it carries no word", names, kept)
		}
	}
}

const fileFromVault = "file an issue for that in " + commandWitnessProject

func filesOneIssue() *scriptedDecisions {
	return &scriptedDecisions{yes: []string{"op:create"}, picks: map[string]string{"project:$0": commandWitnessProject}}
}

func closesAndFiles() *scriptedDecisions {
	return &scriptedDecisions{yes: []string{"op:create", "op:status"},
		picks: map[string]string{"project:$0": commandWitnessProject, "status:FERRY-1": "done"}}
}

func (w commandWitness) approveEveryRow(t *testing.T, as http.Handler, path string, plan goingplan.Plan) *httptest.ResponseRecorder {
	t.Helper()
	tick := true
	input := goingReviewInput{Decision: "approve", Plan: plan.Number, Version: plan.Version}
	for _, row := range plan.Rows {
		input.Rows = append(input.Rows, goingplan.Tick{Row: row.Number, Tick: &tick})
	}
	return dispatchRequest(t, as, http.MethodPut, path+"/plan-review", input, "")
}

func (w commandWitness) holdWrites(t *testing.T, path string) *lockstep.Hold {
	t.Helper()
	return lockstep.HoldRow(t, w.db, &lockstep.Hold{Name: "the run's writes"},
		`select pg_advisory_xact_lock(hashtextextended('going_plan_writes:' || $1, 0))`, strings.TrimPrefix(path, commandBarRuns+"/"))
}

func (w commandWitness) planFromVault(t *testing.T, words string, decisions *scriptedDecisions) (string, goingplan.Plan) {
	t.Helper()
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	c := w.converse(t, w.bob)
	c.ask(t, "what is VAULT-1 about", harbourAnswer, &scriptedDecisions{})
	c.script.Store(decisions)
	c.writer.say(`{"issues":[{"title":"Change the lock of the gate"}]}`)
	res := dispatchRequest(t, w.bob, http.MethodPost, commandBarRuns, goingRunInput{Words: words, Line: "do", Continues: c.last}, "")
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
	path, plan := w.planFromVault(t, fileFromVault, filesOneIssue())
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
	path, plan := w.planFromVault(t, fileFromVault, filesOneIssue())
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

func TestAPlanIsApprovedOnlyWhileItsPersonSeesWhatItWasMadeFrom(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, words string
		decisions   *scriptedDecisions
	}{
		{"a plan that holds words from it", fileFromVault, filesOneIssue()},
		{"a plan that holds none", "close FERRY-1", &scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:FERRY-1": "done"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			path, plan := w.planFromVault(t, tc.words, tc.decisions)
			w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
			refused := w.approveEveryRow(t, w.bob, path, plan)
			requireRefused(t, refused, http.StatusForbidden, "GOING_PLAN_SOURCE_LOST")
			if said := refused.Body.String(); strings.Contains(said, "VAULT") || strings.Contains(said, "lock") || !strings.Contains(said, "no longer see") {
				t.Errorf("the refusal says %s, want the reason and nothing of what bob lost", said)
			}
			read := dispatchRequest(t, w.bob, http.MethodGet, path, nil, "")
			if run := decodeBody[goingRunWithPlan](t, read); run.State != "waiting" || run.Plan.State != "waiting" {
				t.Fatalf("after the refusal the run is %s and its plan %s, want both waiting", run.State, run.Plan.State)
			}
			w.setVisibility(t, "VAULT", model.ProjectPublic, commandWitnessAlice)
			requireCommandStatus(t, "approve once bob sees VAULT again", w.approveEveryRow(t, w.bob, path, plan), http.StatusOK)
			if end := barRunEnds(t, w.bob, strings.TrimPrefix(path, commandBarRuns+"/")); end != "done" {
				t.Errorf("the approved run ends %q, want done", end)
			}
		})
	}
}

func TestAnApprovedRowIsWrittenOnlyWhileItsPersonSeesWhereItsWordsCameFrom(t *testing.T) {
	t.Parallel()
	for name, loses := range map[string]bool{"bob still sees VAULT": false, "bob lost VAULT after he approved": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			path, plan := w.planFromVault(t, "close FERRY-1 and "+fileFromVault, closesAndFiles())
			if len(plan.Rows) != 2 {
				t.Fatalf("the plan holds %+v, want a status and a new issue", plan.Rows)
			}
			hold := w.holdWrites(t, path)
			requireCommandStatus(t, "approve the plan", w.approveEveryRow(t, w.bob, path, plan), http.StatusOK)
			if loses {
				w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
			}
			hold.Release()
			if end := barRunEnds(t, w.bob, strings.TrimPrefix(path, commandBarRuns+"/")); end != "done" {
				t.Errorf("the run ends %q, want done", end)
			}
			closed := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/FERRY-1", nil, "")
			if status := decodeBody[struct{ Status string }](t, closed).Status; status != "done" {
				t.Errorf("FERRY-1 is %q, want done: its row carries no word of VAULT", status)
			}
			filed := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/FERRY-2", nil, "")
			if made := filed.Code == http.StatusOK; made == loses {
				t.Errorf("the new issue answers %d %s, want it filed: %t", filed.Code, filed.Body, !loses)
			}
			read := dispatchRequest(t, w.bob, http.MethodGet, path, nil, "")
			for _, row := range decodeBody[goingRunWithPlan](t, read).Plan.Rows {
				want := "done"
				if loses && row.Class == goingtools.CreatePlain {
					want = "skipped"
				}
				if row.State != want || (row.Reason == "") != (want == "done") {
					t.Errorf("row %d (%s) is %s with the reason %q, want %s", row.Number, row.Tool, row.State, row.Reason, want)
				}
			}
			w.setVisibility(t, "VAULT", model.ProjectPublic, commandWitnessAlice)
			read = dispatchRequest(t, w.bob, http.MethodGet, path, nil, "")
			for _, row := range decodeBody[goingRunWithPlan](t, read).Plan.Rows {
				if row.State == "skipped" && !strings.Contains(row.Reason, "you could no longer see") {
					t.Errorf("once bob sees VAULT again, row %d gives the reason %q, want why it was not made", row.Number, row.Reason)
				}
			}
		})
	}
}
