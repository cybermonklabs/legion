package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestChoiceOpeningSerializesWithDocumentSettlement(t *testing.T) {
	for _, settleFirst := range []bool{false, true} {
		name := "replacement before old settlement"
		if settleFirst {
			name = "old settlement before replacement"
		}
		t.Run(name, func(t *testing.T) {
			database := storetest.Open(t)
			handler, deps, _, stop := newStoppableTestServer(t, testServerOptions{store: database, documentTestHooks: true, settle: 20 * time.Millisecond})
			t.Cleanup(stop)
			entered, released := make(chan struct{}), make(chan struct{})
			var enterOnce, releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(released) }) }
			t.Cleanup(release)
			deps.Docs.(*docs.Service).BeforeSettleStartForTest(func(string) {
				enterOnce.Do(func() { close(entered) })
				<-released
			})

			issue := createInteractionIssue(t, handler, "TEST", "Choice settlement", "Context\n")
			artifact := issue.PrimaryArtifactID
			study := uuid.NewString()
			old := ":::ask{#choice-old multiple=\"true\"}\nKeep the original wording?\n\n- Keep it\n- Stop without choosing\n:::\n"
			next := ":::ask{#choice-new multiple=\"true\"}\nUse the replacement wording?\n\n- Take it\n- Stop without choosing\n:::\n"
			marker := ":::ask{#other-question}\nShould the other question stay open?\n:::\n"
			path := "/api/v2/issues/" + issue.Key + "/choice-offers"
			register := func(generation int, block, markdown, digest, question, option string) {
				t.Helper()
				resp := sessionRequest(t, handler, http.MethodPost, path, map[string]any{
					"actor": sessionActor(), "action": "register", "study_id": study, "generation": generation,
					"artifact_id": artifact, "block_id": block, "presentation_sha256": digest,
					"markdown": markdown, "expected_sequence": choiceIssueSequence(t, database, issue.Key),
					"question": question, "options": []string{option, "Stop without choosing"},
					"write_id": uuid.NewString(),
				})
				if resp.Code != http.StatusCreated {
					t.Fatalf("register study offer %d: status=%d body=%s", generation, resp.Code, resp.Body.String())
				}
			}
			register(1, "choice-old", old, strings.Repeat("a", 64), "Keep the original wording?", "Keep it")
			register(2, "choice-new", next, strings.Repeat("b", 64), "Use the replacement wording?", "Take it")
			edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
				"actor": sessionActor(), "ops": []map[string]string{{"op": "insert", "after": "end", "markdown": old + "\n" + next + "\n" + marker}},
			})
			if edited.Code != http.StatusOK {
				t.Fatalf("render offers: status=%d body=%s", edited.Code, edited.Body.String())
			}
			testwait.Receive(t, "delayed document settlement to start", entered)
			basis := choiceIssueSequence(t, database, issue.Key)
			intent := map[string]any{
				"actor": sessionActor(), "action": "replace", "study_id": study, "generation": 2,
				"previous_generation": 1, "artifact_id": artifact, "block_id": "choice-new",
				"presentation_sha256": strings.Repeat("b", 64), "write_id": uuid.NewString(),
				"question": "Use the replacement wording?", "options": []string{"Take it", "Stop without choosing"},
				"expected_sequence": basis,
			}
			if settleFirst {
				release()
				awaitIndexedAskBlock(t, handler, artifact, "choice-old", "Keep the original wording?")
				refused := sessionRequest(t, handler, http.MethodPost, path, intent)
				if refused.Code != http.StatusConflict {
					t.Fatalf("replace after old opening: status=%d body=%s", refused.Code, refused.Body.String())
				}
				intent["expected_sequence"] = choiceIssueSequence(t, database, issue.Key)
				repinned := sessionRequest(t, handler, http.MethodPost, path, intent)
				if repinned.Code != http.StatusConflict {
					t.Fatalf("replace already opened generation at fresh cut: status=%d body=%s", repinned.Code, repinned.Body.String())
				}
				choiceAskBlocks(t, handler, issue.Key, "choice-old", "other-question")
				checkChoiceCorrectionAndStop(t, handler, database, issue.Key, path, intent)
				return
			}

			writeID := intent["write_id"].(string)
			const abortConstraint = "abort_synthetic_choice_write"
			if _, err := database.Pool.Exec(t.Context(), fmt.Sprintf(`alter table event_write_ids add constraint %s check (write_id <> '%s')`, abortConstraint, writeID)); err != nil {
				t.Fatal(err)
			}
			aborted := sessionRequest(t, handler, http.MethodPost, path, intent)
			if aborted.Code != http.StatusInternalServerError || choiceIssueSequence(t, database, issue.Key) != basis {
				t.Fatalf("aborted opening advanced the issue: status=%d body=%s", aborted.Code, aborted.Body.String())
			}
			choiceAskBlocks(t, handler, issue.Key)
			if _, err := database.Pool.Exec(t.Context(), `alter table event_write_ids drop constraint `+abortConstraint); err != nil {
				t.Fatal(err)
			}

			loseChoiceResponse(t, handler, path, intent)
			var committedAsk string
			var committedEvent int64
			if err := database.Pool.QueryRow(t.Context(), `select e.id, e.payload->>'id' from event_write_ids w
				join events e on e.id = w.event_id where w.write_id = $1 and e.type = 'ask.opened'`,
				writeID).Scan(&committedEvent, &committedAsk); err != nil {
				t.Fatalf("read the committed opening after losing its HTTP response: %v", err)
			}
			release()
			awaitIndexedAskBlock(t, handler, artifact, "other-question", "Should the other question stay open?")
			choiceAskBlocks(t, handler, issue.Key, "choice-new", "other-question")
			if got := blockAskID(t, handler, issue.Key, "choice-new"); got != committedAsk {
				t.Fatalf("replacement opening = %s, committed event identifies %s", got, committedAsk)
			}
			stop()
			restarted, _, _ := newTestServer(t, testServerOptions{store: database})
			replayed := sessionRequest(t, restarted, http.MethodPost, path, intent)
			if replayed.Code != http.StatusCreated {
				t.Fatalf("durable retry failed: status=%d body=%s", replayed.Code, replayed.Body.String())
			}
			recovered := decodeBody[choiceOfferReceipt](t, replayed)
			if recovered.AskID != committedAsk || recovered.EventID != committedEvent || recovered.ArtifactID != artifact ||
				recovered.BlockID != "choice-new" || recovered.StudyID != study || recovered.Generation != 2 {
				t.Fatalf("durable retry recovered a different opening: %#v", recovered)
			}
			intent["presentation_sha256"] = strings.Repeat("c", 64)
			changed := sessionRequest(t, restarted, http.MethodPost, path, intent)
			if changed.Code != http.StatusConflict {
				t.Fatalf("changed request under committed write ID: status=%d body=%s", changed.Code, changed.Body.String())
			}
			choiceAskBlocks(t, restarted, issue.Key, "choice-new", "other-question")
		})
	}
}

func TestChoiceOpeningChecksPublicWording(t *testing.T) {
	f := newChoiceFixture(t)
	offer := f.offer(1, f.artifact, "choice-old", "Keep the original wording?", "Keep it")
	wrong := strings.Replace(offer.markdown, "- Keep it", "- Remove it", 1)
	offer.submit("register", 0, wrong, nil, http.StatusConflict)
	f.requireOffer(1, "", false)
	choiceAskBlocks(t, f.handler, f.issue)
	described := strings.Replace(offer.markdown, "- Keep it", "- Keep it: Approve without changes", 1)
	offer.submit("register", 0, described, nil, http.StatusConflict)
	f.requireOffer(1, "", false)
	single := strings.Replace(offer.markdown, `multiple="true"`, `multiple="false"`, 1)
	offer.submit("register", 0, single, nil, http.StatusConflict)
	f.requireOffer(1, "", false)

	offer.submit("register", 0, offer.markdown, nil, http.StatusCreated)
	f.render(offer.artifact, offer.markdown)
	offer.submit("open", 0, "", map[string]any{"question": "Remove it?"}, http.StatusConflict)
	offer.submit("open", 0, "", map[string]any{"options": []string{"Stop without choosing", "Keep it"}}, http.StatusConflict)
	offer.submit("open", 0, "", map[string]any{"options": nil}, http.StatusBadRequest)
	f.requireOffer(1, "current", false)
	choiceAskBlocks(t, f.handler, f.issue)
	offer.submit("open", 0, "", nil, http.StatusCreated)
	choiceAskBlocks(t, f.handler, f.issue, offer.block)
}

func TestChoiceReplacementChecksLivePredecessorInBothDocuments(t *testing.T) {
	f := newChoiceFixture(t)
	old := f.offer(1, f.artifact, "choice-old", "Keep the original wording?", "Keep it")
	document := createIssueDocument(t, f.handler, f.issue, "Successor", "Successor context\n")
	next := f.offer(2, document.ID, "choice-new", "Use the replacement wording?", "Take it")
	old.submit("register", 0, old.markdown, nil, http.StatusCreated)
	next.submit("register", 0, next.markdown, nil, http.StatusCreated)
	f.render(old.artifact, strings.Replace(old.markdown, old.question, "Use different wording?", 1))
	f.render(next.artifact, next.markdown)
	next.submit("replace", 1, "", nil, http.StatusConflict)
	f.requireOffer(1, "current", false)
	f.requireOffer(2, "staged", false)
	choiceAskBlocks(t, f.handler, f.issue)

	f.edit(old.artifact, replaceOp("Use different wording?", old.question))
	next.submit("replace", 1, "", nil, http.StatusCreated)
	f.requireOffer(1, "retired", false)
	f.requireOffer(2, "current", true)
	choiceAskBlocks(t, f.handler, f.issue, next.block)
}

func TestChoiceStopRequiresTheOriginalNativeAnswer(t *testing.T) {
	const question = "Keep the original wording?"
	const choice = "Keep it"
	for _, test := range []struct {
		name, answer string
		original    string
		edited      string
		directEdit  map[string]any
	}{
		{
			name: "question change", answer: "1. Keep it.\u2028\u2003\uFB06OP.\u001f",
			original: question, edited: "Use different wording?",
			directEdit: map[string]any{"question": "Use different wording?"},
		},
		{
			name: "option-only change", answer: "Stop.",
			original: choice, edited: "Remove it",
			directEdit: map[string]any{"options": []map[string]string{
				{"label": "Remove it"}, {"label": "Stop without choosing"},
			}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newChoiceFixture(t)
			old := f.offer(1, f.artifact, "choice-old", question, choice)
			next := f.offer(2, f.artifact, "choice-new", "Use the replacement wording?", "Take it")
			old.submit("register", 0, old.markdown, nil, http.StatusCreated)
			next.submit("register", 0, next.markdown, nil, http.StatusCreated)
			f.render(f.artifact, old.markdown+"\n"+next.markdown)
			opened := old.submit("open", 0, "", nil, http.StatusCreated)
			f.release()
			awaitSettled(t, f.database, f.artifact)

			path := "/api/v1/asks/" + opened.AskID
			same := sessionRequest(t, f.handler, http.MethodPatch, path, map[string]any{"actor": sessionActor(), "question": question})
			if same.Code != http.StatusOK {
				t.Fatalf("resend unchanged wording: %d %s", same.Code, same.Body.String())
			}
			before := readBlockAsk(t, f.handler, opened.AskID)
			sequence := choiceIssueSequence(t, f.database, f.issue)
			test.directEdit["actor"] = sessionActor()
			changed := sessionRequest(t, f.handler, http.MethodPatch, path, test.directEdit)
			if changed.Code != http.StatusConflict || choiceIssueSequence(t, f.database, f.issue) != sequence {
				t.Fatalf("edit an opened Choice ask: %d %s", changed.Code, changed.Body.String())
			}

			replaceTextAsABrowserDoes(t, f.docs, f.artifact, test.original, test.edited)
			settleDocument(t, f.handler, f.artifact, f.issue, "after-choice-edit")
			if live := liveTree(t, f.docs, f.artifact); !strings.Contains(live, test.original) || strings.Contains(live, test.edited) {
				t.Fatalf("settled Choice document after an attempted edit:\n%s", live)
			}
			ask := readBlockAsk(t, f.handler, opened.AskID)
			if ask.OpenedEventID == nil || *ask.OpenedEventID != opened.EventID ||
				ask.Question != question || !ask.Multiple || len(ask.Options) != 2 ||
				ask.Options[0].Label != choice || ask.Options[0].Description != "" ||
				ask.Options[1].Label != "Stop without choosing" || ask.Options[1].Description != "" ||
				!stringPointersEqual(ask.EditedAt, before.EditedAt) {
				t.Fatalf("settled ask differs from its opening: %#v", ask)
			}

			f.answer(opened.AskID, test.answer)
			awaitSettled(t, f.database, f.artifact)
			next.submit("open", 1, "", nil, http.StatusConflict)
			f.requireOffer(1, "current", true)
			f.requireOffer(2, "staged", false)
			choiceAskBlocks(t, f.handler, f.issue, old.block, "after-choice-edit")
		})
	}
}

func TestChoiceBrowserRestorationRetainsOpeningAndRespectsStop(t *testing.T) {
	f := newChoiceFixture(t)
	firstAsk, next, opened := f.openSuccessor()
	unrelated := ":::ask{#other-question}\nDoes the unrelated question stay open?\n:::\n"
	f.render(next.artifact, unrelated)
	f.release()
	awaitIndexedAskBlock(t, f.handler, next.artifact, "other-question", "Does the unrelated question stay open?")
	other := blockAskID(t, f.handler, f.issue, "other-question")

	remove := func(marker string) {
		t.Helper()
		removeBlockAsABrowserDoes(t, f.docs, next.artifact, next.block)
		settleDocument(t, f.handler, next.artifact, f.issue, marker)
		ask := readBlockAsk(t, f.handler, opened.AskID)
		if ask.State != "resolved" || ask.Resolution == nil || ask.Resolution.Kind != "retracted" {
			t.Fatalf("removed ask = %#v", ask)
		}
	}
	restore := func(marker, wantState string) {
		t.Helper()
		f.render(next.artifact, next.markdown)
		settleDocument(t, f.handler, next.artifact, f.issue, marker)
		ask := readBlockAsk(t, f.handler, opened.AskID)
		if ask.State != wantState || ask.OpenedEventID == nil || *ask.OpenedEventID != opened.EventID {
			t.Fatalf("restored ask = %#v, want %s with opening %d", ask, wantState, opened.EventID)
		}
	}
	remove("before-stop-removal")
	restore("before-stop-restoration", "open")
	requireTheAnswerOnTheNode(t, f.database, "Choice browser restoration", opened.AskID, "ask.restored")

	remove("after-stop-removal")
	f.answer(firstAsk, "1. Keep it.\nStop.")
	restore("after-stop-restoration", "resolved")
	publicRestorations := 0
	for _, event := range issueAskEvents(t, f.handler, f.issue) {
		if event.Type == "ask.restored" && event.Payload.ID == opened.AskID &&
			event.Payload.Restored && event.Payload.State == "open" {
			publicRestorations++
		}
	}
	if publicRestorations != 1 {
		t.Fatalf("public history shows %d permitted restorations, want one", publicRestorations)
	}
	var openings, restorations int
	var restoredAt *time.Time
	if err := f.database.Pool.QueryRow(t.Context(), `select
		count(*) filter (where type = 'ask.opened'),
		count(*) filter (where type = 'ask.restored' and payload->>'opened_event_id' = $3),
		max(created_at) filter (where type = 'ask.restored')
		from events where issue_key = $1 and payload->>'id' = $2`, f.issue, opened.AskID, fmt.Sprint(opened.EventID)).
		Scan(&openings, &restorations, &restoredAt); err != nil || openings != 1 || restorations != 1 || restoredAt == nil {
		t.Fatalf("successor history has %d openings and %d restorations with the original opening: %v", openings, restorations, err)
	}
	historical := readBlockAsk(t, f.handler, opened.AskID+"?as_of="+restoredAt.UTC().Format(time.RFC3339Nano))
	if historical.State != "open" || historical.OpenedEventID == nil || *historical.OpenedEventID != opened.EventID {
		t.Fatalf("ask at its permitted restoration = %#v", historical)
	}
	if ask := readBlockAsk(t, f.handler, other); ask.State != "open" {
		t.Fatalf("unrelated ask after the study stop = %s", ask.State)
	}
}

func TestChoiceIssueReopenRetainsOpeningAndRespectsStop(t *testing.T) {
	f := newChoiceFixture(t)
	first, next, opened := f.openSuccessor()
	f.render(next.artifact, ":::ask{#other-question}\nDoes the unrelated question reopen?\n:::\n")
	f.release()
	awaitIndexedAskBlock(t, f.handler, next.artifact, "other-question", "Does the unrelated question reopen?")
	other := blockAskID(t, f.handler, f.issue, "other-question")
	reopen := func(want string) {
		t.Helper()
		closeArtifactIssue(t, f.handler, f.issue)
		resp := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue,
			map[string]string{"status": "in_progress"}, "alice")
		if resp.Code != http.StatusOK {
			t.Fatalf("reopen issue: %d %s", resp.Code, resp.Body.String())
		}
		if ask := readBlockAsk(t, f.handler, opened.AskID); ask.State != want ||
			ask.OpenedEventID == nil || *ask.OpenedEventID != opened.EventID {
			t.Fatalf("reopened issue's Choice ask = %#v, want %s with opening %d", ask, want, opened.EventID)
		}
		if ask := readBlockAsk(t, f.handler, other); ask.State != "open" {
			t.Fatalf("reopened issue's unrelated ask = %s", ask.State)
		}
	}
	reopen("open")
	f.answer(first, "Stop.")
	reopen("resolved")
	var openings, restored int
	if err := f.database.Pool.QueryRow(t.Context(), `select
		count(*) filter (where type = 'ask.opened'),
		count(*) filter (where type = 'ask.restored' and payload->>'opened_event_id' = $3)
		from events where issue_key = $1 and payload->>'id' = $2`, f.issue, opened.AskID, fmt.Sprint(opened.EventID)).
		Scan(&openings, &restored); err != nil || openings != 1 || restored != 1 {
		t.Fatalf("issue reopen wrote %d openings and %d restorations for the Choice ask: %v", openings, restored, err)
	}
}

type choiceFixture struct {
	t                      *testing.T
	handler                http.Handler
	database               *store.Store
	docs                   *docs.Service
	issue, artifact, study string
	release                func()
}

func newChoiceFixture(t *testing.T) choiceFixture {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{documentTestHooks: true, documentSocket: true, settle: 20 * time.Millisecond})
	documents := deps.Docs.(*docs.Service)
	released := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(released) }) }
	t.Cleanup(release)
	documents.BeforeSettleStartForTest(func(string) { <-released })
	issue := createInteractionIssue(t, handler, "TEST", "Registered choice", "Context\n")
	return choiceFixture{t: t, handler: handler, database: database, docs: documents,
		issue: issue.Key, artifact: issue.PrimaryArtifactID, study: uuid.NewString(), release: release}
}

func (f choiceFixture) openSuccessor() (string, choiceFixtureOffer, choiceOfferReceipt) {
	f.t.Helper()
	first := f.offer(1, f.artifact, "choice-old", "Keep the original wording?", "Keep it")
	document := createIssueDocument(f.t, f.handler, f.issue, "Successor", "Successor context\n")
	next := f.offer(2, document.ID, "choice-new", "Use the replacement wording?", "Take it")
	first.submit("register", 0, first.markdown, nil, http.StatusCreated)
	next.submit("register", 0, next.markdown, nil, http.StatusCreated)
	f.render(first.artifact, first.markdown)
	f.render(next.artifact, next.markdown)
	firstAsk := first.submit("open", 0, "", nil, http.StatusCreated).AskID
	f.answer(firstAsk, "Keep it.")
	opened := next.submit("open", 1, "", nil, http.StatusCreated)
	return firstAsk, next, opened
}

type choiceFixtureOffer struct {
	choiceFixture
	generation                                 int
	artifact, block, question, label, markdown string
}

func (f choiceFixture) offer(generation int, artifact, block, question, label string) choiceFixtureOffer {
	return choiceFixtureOffer{choiceFixture: f, generation: generation, artifact: artifact, block: block, question: question, label: label,
		markdown: fmt.Sprintf(":::ask{#%s multiple=\"true\"}\n%s\n\n- %s\n- Stop without choosing\n:::\n", block, question, label)}
}

func (offer choiceFixtureOffer) submit(action string, previous int, markdown string, change map[string]any, want int) choiceOfferReceipt {
	t := offer.t
	t.Helper()
	seq := choiceIssueSequence(t, offer.database, offer.issue)
	input := map[string]any{
		"actor": sessionActor(), "action": action, "study_id": offer.study, "generation": offer.generation,
		"artifact_id": offer.artifact, "block_id": offer.block, "presentation_sha256": strings.Repeat("a", 64),
		"write_id": uuid.NewString(), "expected_sequence": seq, "question": offer.question,
		"options": []string{offer.label, "Stop without choosing"},
	}
	if previous > 0 {
		input["previous_generation"] = previous
	}
	if markdown != "" {
		input["markdown"] = markdown
	}
	for field, value := range change {
		input[field] = value
	}
	resp := sessionRequest(t, offer.handler, http.MethodPost, "/api/v2/issues/"+offer.issue+"/choice-offers", input)
	if resp.Code != want {
		t.Fatalf("%s %s = %d, want %d: %s", action, offer.block, resp.Code, want, resp.Body.String())
	}
	if want != http.StatusCreated {
		if got := choiceIssueSequence(t, offer.database, offer.issue); got != seq {
			t.Fatalf("refused %s moved issue sequence from %d to %d", action, seq, got)
		}
		return choiceOfferReceipt{}
	}
	return decodeBody[choiceOfferReceipt](t, resp)
}

func (f choiceFixture) requireOffer(generation int, wantState string, wantAsk bool) {
	f.t.Helper()
	var state string
	var hasAsk bool
	err := f.database.Pool.QueryRow(f.t.Context(), `select
		coalesce(max(state), ''), coalesce(bool_or(ask_id is not null), false)
		from choice_offers where issue_key = $1 and study_id = $2 and generation = $3`,
		f.issue, f.study, generation).Scan(&state, &hasAsk)
	if err != nil || state != wantState || hasAsk != wantAsk {
		f.t.Fatalf("generation %d = %s with ask=%t, want %q with ask=%t: %v", generation, state, hasAsk, wantState, wantAsk, err)
	}
}

func (f choiceFixture) render(artifact, markdown string) {
	f.t.Helper()
	f.edit(artifact, map[string]string{"op": "insert", "after": "end", "markdown": markdown})
}

func (f choiceFixture) edit(artifact string, op map[string]string) {
	f.t.Helper()
	resp := sessionRequest(f.t, f.handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
		"actor": sessionActor(), "ops": []map[string]string{op},
	})
	if resp.Code != http.StatusOK {
		f.t.Fatalf("edit %s: %d %s", artifact, resp.Code, resp.Body.String())
	}
}

func (f choiceFixture) answer(askID, text string) {
	f.t.Helper()
	ask := readBlockAsk(f.t, f.handler, askID)
	input := map[string]any{"text": text, "expected_edited_at": ask.EditedAt}
	if ask.Answer != nil {
		input["expected_answer_at"] = ask.Answer.At
	}
	resp := dispatchRequest(f.t, f.handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", input, "alice")
	if resp.Code != http.StatusOK {
		f.t.Fatalf("answer %s: %d %s", askID, resp.Code, resp.Body.String())
	}
}

func loseChoiceResponse(t *testing.T, handler http.Handler, path string, intent map[string]any) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		if recorder.Code != http.StatusCreated {
			t.Errorf("opening before the lost reply: status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}))
	defer server.Close()
	raw, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "lost-choice-response")
	response, err := server.Client().Do(request)
	if response != nil {
		response.Body.Close()
	}
	if !errors.Is(err, io.EOF) {
		t.Fatalf("expected the first HTTP answer to be lost after commit: %v", err)
	}
}

func checkChoiceCorrectionAndStop(t *testing.T, handler http.Handler, database *store.Store, issue, path string, intent map[string]any) {
	t.Helper()
	old := blockAskID(t, handler, issue, "choice-old")
	answerPath := "/api/v1/asks/" + old + "/answer"
	original := dispatchRequest(t, handler, http.MethodPost, answerPath, map[string]any{
		"text": "Keep the original wording.", "expected_edited_at": nil,
	}, "alice")
	if original.Code != http.StatusOK {
		t.Fatalf("answer original question: status=%d body=%s", original.Code, original.Body.String())
	}
	intent["action"] = "open"
	intent["write_id"] = uuid.NewString()
	intent["expected_sequence"] = choiceIssueSequence(t, database, issue)
	correct := func(text string) {
		t.Helper()
		ask := readBlockAsk(t, handler, old)
		reply := dispatchRequest(t, handler, http.MethodPost, answerPath, map[string]any{
			"text": text, "expected_edited_at": ask.EditedAt, "expected_answer_at": ask.Answer.At,
		}, "alice")
		if reply.Code != http.StatusOK {
			t.Fatalf("correct original reply: status=%d body=%s", reply.Code, reply.Body.String())
		}
	}
	correct("Please keep the same wording.")
	stale := sessionRequest(t, handler, http.MethodPost, path, intent)
	if stale.Code != http.StatusConflict {
		t.Fatalf("opening across a correction: status=%d body=%s", stale.Code, stale.Body.String())
	}
	intent["expected_sequence"] = choiceIssueSequence(t, database, issue)
	correct("1. Keep the same wording.\nStop.")
	stale = sessionRequest(t, handler, http.MethodPost, path, intent)
	if stale.Code != http.StatusConflict {
		t.Fatalf("opening across a stop: status=%d body=%s", stale.Code, stale.Body.String())
	}
	intent["expected_sequence"] = choiceIssueSequence(t, database, issue)
	stopped := sessionRequest(t, handler, http.MethodPost, path, intent)
	if stopped.Code != http.StatusConflict || !strings.Contains(stopped.Body.String(), "stopped study") {
		t.Fatalf("opening after rereading the stopped study: status=%d body=%s", stopped.Code, stopped.Body.String())
	}
	choiceAskBlocks(t, handler, issue, "choice-old", "other-question")
	oldAsk := readBlockAsk(t, handler, old)
	if oldAsk.Answer == nil || oldAsk.Answer.Text == nil || *oldAsk.Answer.Text != "1. Keep the same wording.\nStop." {
		t.Fatalf("the original question lost its corrected reply: %#v", oldAsk.Answer)
	}
	other := blockAskID(t, handler, issue, "other-question")
	if ask := readBlockAsk(t, handler, other); ask.State != "open" {
		t.Fatalf("the study stop moved the unrelated question: %s", ask.State)
	}
	var replies int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'ask.answered' and payload->>'id' = $2`, issue, old).Scan(&replies); err != nil || replies != 3 {
		t.Fatalf("study question kept %d answers, want 3: %v", replies, err)
	}
}

func choiceIssueSequence(t *testing.T, database *store.Store, key string) int64 {
	t.Helper()
	var seq int64
	if err := database.Pool.QueryRow(context.Background(), `select last_seq from issues where key = $1`, key).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	return seq
}

func choiceAskBlocks(t *testing.T, handler http.Handler, issue string, want ...string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/asks?state=all", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list asks: status=%d body=%s", response.Code, response.Body.String())
	}
	asks := decodeBody[[]model.Ask](t, response)
	if len(asks) != len(want) {
		t.Fatalf("issue asks = %#v, want only %v", asks, want)
	}
	for _, block := range want {
		blockAskID(t, handler, issue, block)
	}
}
