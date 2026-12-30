package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (w claimedQuestion) finishes(t *testing.T, reply string) {
	t.Helper()
	if err := w.Show(t.Context(), question.FrameReply, map[string]string{"text": reply}); err != nil {
		t.Fatal(err)
	}
	if _, refusal := w.a.end(t.Context(), agentwire.EndRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, State: agentwire.StateDone}); refusal != nil {
		t.Fatal(refusal)
	}
}

func (w claimedQuestion) reads(t *testing.T, path, held string) {
	t.Helper()
	read, err := w.Get(t.Context(), "Read "+path, path)
	if err != nil || read.Status != http.StatusOK || !strings.Contains(string(read.Body), held) {
		t.Fatalf("read %s: status %d (%v), want %q in %s", path, read.Status, err, held, read.Body)
	}
}

func TestAPostReadBeforeItsDeletionStaysASourceThoughTheHistoryTellsOfTheDeletion(t *testing.T) {
	t.Parallel()
	for _, post := range []struct{ kind, list string }{{"comments", "/comments"}, {"messages", "/messages"}} {
		for _, first := range []string{post.list, "/events"} {
			t.Run(post.kind+" read from "+first, func(t *testing.T) {
				t.Parallel()
				w := newCommandWitness(t)
				issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
				written := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues/"+issue+"/"+post.kind, map[string]any{"body": "The harbour code is " + harbourCode + "."}, "")
				requireCommandStatus(t, "write the post", written, http.StatusCreated)
				id := decodeBody[struct{ ID string }](t, written).ID

				run := w.claimed(t, w.bob, "what is the harbour code")
				run.reads(t, "/api/v2/issues/"+issue+first, harbourCode)
				requireCommandStatus(t, "delete the post", dispatchRequest(t, w.alice, http.MethodDelete, "/api/v1/"+post.kind+"/"+id, nil, ""), http.StatusOK)
				run.reads(t, "/api/v2/issues/"+issue+"/events", ".deleted")
				run.finishes(t, "The harbour code is "+harbourCode+".")

				if reply := barRunReply(t, w.bob, run.run.ID); strings.Contains(reply, harbourCode) {
					t.Errorf("the answer made from a post that is deleted reads %q", reply)
				}
				c := w.converse(t, w.bob)
				c.last = run.run.ID
				if input := c.file(t, "file an issue for that in "+commandWitnessProject); strings.Contains(input, harbourCode) {
					t.Error("the words of a deleted post reach the writer of a later change")
				}
			})
		}
	}
}

func TestAPostDeletedBeforeTheQuestionWithholdsNoAnswer(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	for _, kind := range []string{"comments", "messages"} {
		written := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues/"+issue+"/"+kind, map[string]any{"body": "The harbour code is " + harbourCode + "."}, "")
		requireCommandStatus(t, "write the post", written, http.StatusCreated)
		id := decodeBody[struct{ ID string }](t, written).ID
		requireCommandStatus(t, "delete the post", dispatchRequest(t, w.alice, http.MethodDelete, "/api/v1/"+kind+"/"+id, nil, ""), http.StatusOK)
	}
	run := w.claimed(t, w.bob, "what happened on "+issue)
	run.reads(t, "/api/v2/issues/"+issue+"/comments", "deleted_at")
	run.reads(t, "/api/v2/issues/"+issue+"/messages", "deleted_at")
	run.reads(t, "/api/v2/issues/"+issue+"/events?limit=2", ".created")
	run.reads(t, "/api/v2/issues/"+issue+"/events", "message.deleted")
	run.finishes(t, "Two posts were deleted.")
	if reply := barRunReply(t, w.bob, run.run.ID); reply != "Two posts were deleted." {
		t.Errorf("an answer that read no word of the deleted posts reads %q", reply)
	}
}

func TestAnAnswerMadeFromTheListOfPeopleIsWithheldFromARestrictedMember(t *testing.T) {
	t.Parallel()
	const carol = "carol@d.example"
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	createTestIssue(t, w.alice, "VAULT", "Vault work")
	seedMember(t, w.db, w.server.deps, carol, "restricted", "VAULT")
	run := w.claimed(t, w.bob, "what is Carol's e-mail address")
	run.reads(t, "/api/v1/people", carol)
	run.finishes(t, "It is "+carol+".")
	if reply := barRunReply(t, w.bob, run.run.ID); !strings.Contains(reply, carol) {
		t.Fatalf("a member who may read the list of people is answered %q", reply)
	}
	seedMember(t, w.db, w.server.deps, commandWitnessBob, "restricted", commandWitnessProject)
	requireCommandStatus(t, "the list of people as a restricted member", dispatchRequest(t, w.bob, http.MethodGet, "/api/v1/people", nil, ""), http.StatusForbidden)
	if reply := barRunReply(t, w.bob, run.run.ID); strings.Contains(reply, carol) {
		t.Errorf("a restricted member, who may not read the list of people, is answered %q", reply)
	}
}

func (w commandWitness) planFromTheVault(t *testing.T, summary, title string) string {
	t.Helper()
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode)
	run := w.claimed(t, w.bob, "change the ferry title from the vault")
	run.reads(t, "/api/v2/issues/VAULT-1", harbourCode)
	var step int
	if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(max(step), 0) + 1 from going_run_steps where run_id = $1::uuid`, run.run.ID).Scan(&step); err != nil {
		t.Fatal(err)
	}
	request := agentwire.CallRequest{Run: run.run.ID, LeaseToken: run.run.LeaseToken, Step: step, Call: 1, Kind: agentwire.KindPlan,
		Proposal: &agentwire.PlanProposal{Summary: summary, Changes: []agentwire.PlanChange{e4Rename(t, "FERRY-1", title)}}}
	if _, refusal := run.a.call(t.Context(), request); refusal != nil {
		t.Fatal(refusal)
	}
	if _, refusal := run.a.end(t.Context(), agentwire.EndRequest{Run: run.run.ID, LeaseToken: run.run.LeaseToken, State: agentwire.StateWaiting}); refusal != nil {
		t.Fatal(refusal)
	}
	return commandBarRuns + "/" + run.run.ID
}

func TestAPlansSummaryIsWithheldWithTheWordsItWasMadeFrom(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	path := w.planFromTheVault(t, "Harbour code "+harbourCode, "Ferry work rewritten")
	if before := dispatchRequest(t, w.bob, http.MethodGet, path+"/plan", nil, ""); !strings.Contains(before.Body.String(), harbourCode) {
		t.Fatalf("the plan does not show its summary: %s", before.Body)
	}
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	after := dispatchRequest(t, w.bob, http.MethodGet, path+"/plan", nil, "")
	requireCommandStatus(t, "read the plan", after, http.StatusOK)
	if strings.Contains(after.Body.String(), harbourCode) || !strings.Contains(after.Body.String(), goingPlanSummaryWords) {
		t.Errorf("a plan made from an issue its person no longer sees reads %s", after.Body)
	}
}

func TestAChangeIsNotWrittenWhenItsWordsAreLostBetweenItsCheckAndItsWrite(t *testing.T) {
	t.Parallel()
	for name, lost := range map[string]bool{"kept": false, "lost": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			path := w.planFromTheVault(t, "Changes 1 issue", "Harbour code "+harbourCode)
			w.server.agentSockets.Add(1)
			read := dispatchRequest(t, w.bob, http.MethodGet, path+"/plan", nil, "")
			requireCommandStatus(t, "read the plan", read, http.StatusOK)
			requireCommandStatus(t, "approve the plan", w.approveEveryRow(t, w.bob, path, decodeBody[goingplan.Plan](t, read)), http.StatusOK)
			writes, called := w.server.goingWrites, false
			between := http.NewServeMux()
			between.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				called = true
				if lost {
					w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
				}
				writes.ServeHTTP(out, r)
			})
			w.server.goingWrites = between
			w.plannerCarriesOut(t, 0)
			var title string
			if err := w.db.Pool.QueryRow(t.Context(), `select title from issues where key = 'FERRY-1'`).Scan(&title); err != nil {
				t.Fatal(err)
			}
			if !called || strings.Contains(title, harbourCode) == lost {
				t.Fatalf("the write was reached: %v, and the title is %q", called, title)
			}
			done := dispatchRequest(t, w.bob, http.MethodGet, path+"/plan", nil, "")
			requireCommandStatus(t, "read the plan again", done, http.StatusOK)
			if state, want := decodeBody[goingplan.Plan](t, done).Rows[0].State, map[bool]string{false: "done", true: "skipped"}[lost]; state != want {
				t.Errorf("the change is %s, want %s", state, want)
			}
		})
	}
}
