//go:build testhooks

package routedrives

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (w *DriveWorld) Cut(t *testing.T) string {
	t.Helper()
	var now string
	if err := w.Raw.Pool.QueryRow(t.Context(), `select to_char(now() at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`).Scan(&now); err != nil {
		t.Fatalf("read the database's present time, the cut this walk reads at: %v", err)
	}
	return now
}

func (w *DriveWorld) AnswersCursorBeforeAnAnswer(t *testing.T) string {
	t.Helper()
	path := "/api/v1/agents/" + apitest.DriveSession + "/answers"
	read := w.Rig.Serve(w.Caller.Presenting(t, http.MethodGet, path, w.Writer, nil))
	if read.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, read.Code, apitest.CutBody(read.Body.String()))
	}
	cursor := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, read).Cursor
	if cursor == "" {
		t.Fatalf("GET %s answered no cursor: %s", path, apitest.CutBody(read.Body.String()))
	}
	ask := testserver.OpenAskAs(t, w.Rig.Handler, w.Values["issue"], apitest.DriveSession, "Which ledger does the **page** draw its rows from?")
	w.As(t, apitest.DrivePerson, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
		"selected": []string{"Yes"}, "text": "The ledger the **plan** names.", "expected_edited_at": nil,
	}, http.StatusOK)
	w.publishPersonWords(t)
	after := path + "?after=" + url.QueryEscape(cursor)
	testwait.Until(t, "the session's answers after its cursor to hold the answer to "+ask, func() (string, bool) {
		changes := w.Rig.Serve(w.Caller.Presenting(t, http.MethodGet, after, w.Writer, nil))
		if changes.Code != http.StatusOK {
			return fmt.Sprintf("status %d: %s", changes.Code, apitest.CutBody(changes.Body.String())), false
		}
		changed := apitest.DecodeBody[displaymodel.SessionAnswersChanges](t, changes).Changed
		return fmt.Sprintf("%d changed", len(changed)), len(changed) > 0
	})
	return url.QueryEscape(cursor)
}

func (w *DriveWorld) SeedPlanStoredTexts(t *testing.T) {
	t.Helper()
	const token = "plan-text-fixture-daemon"
	daemon := testserver.NewBrokerCaller(t)
	tour := &testserver.RouteTour{Handler: w.Rig.Handler, BrokerTokens: w.Rig.Broker}
	tour.BrokerSays(token, testserver.LiveDaemonTokenOf(daemon.Jkt, w.Values["project"]))
	planned := func(title string) (rig testserver.TaskWorkflowRig, task string) {
		issue := apitest.DecodeBody[apitest.TourIssue](t, w.As(t, "alice", http.MethodPost, "/api/v1/issues", map[string]any{
			"project": w.Values["project"], "title": title, "force": true,
		}, http.StatusCreated))
		rig = testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.TourCaller{Token: token, Broker: daemon}}
		document := testserver.CreateIssueDocument(t, w.Rig.Handler, issue.Key, "plan.md",
			":::plan_role{#prober type=\"testing\" model=\"fixture-unavailable\"}\nProbe the **built** image.\n:::\n\n"+
				":::plan_task{#audit}\nCheck that the *image* starts `twice`.\n:::\n")
		apitest.WantStatus(t, "select the plan whose task and role have words", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
			"tasks": []map[string]any{{"id": "audit", "role": "prober", "type": "testing", "agent": "probe-team", "model": "fixture-unavailable"}},
		}), http.StatusOK)
		return rig, document.RefKey + "#audit@1"
	}
	taken, task := planned("A plan task that has words is taken")
	apitest.WantStatus(t, "take the task that has words", taken.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(task)+"/take",
		taken.Daemon, apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), taken.Revision(t, "audit"))), http.StatusOK)
	w.Values["plannedIssue"] = taken.Issue.Key
	finished, _ := planned("Finished work whose plan has words")
	apitest.CloseIssue(t, w.Rig.Handler, finished.Issue.Key)
}

func (w *DriveWorld) SeedWorkflowStoredTexts(t *testing.T) {
	t.Helper()
	issue := apitest.TourIssue{Key: w.Values["workflowIssue"]}
	tour := &testserver.RouteTour{Handler: w.Rig.Handler, Database: w.Raw, BrokerTokens: w.Rig.Broker}
	const token = "workflow-text-fixture-daemon"
	daemon := testserver.NewBrokerCaller(t)
	tour.BrokerSays(token, testserver.LiveDaemonTokenOf(daemon.Jkt, apitest.DriveProject))
	f := testserver.PeopleReviewFixture{
		Tour: tour, Issue: issue, Path: "/api/v2/issues/" + issue.Key,
		Architect: testserver.PeopleSession(t, tour, issue, apitest.TourSession),
		Daemon:    testserver.TourCaller{Token: token, Broker: daemon},
		Person:    testserver.TourPerson(apitest.DrivePerson),
	}
	apitest.WantStatus(t, "publish the architect for the workflow text fixtures", testserver.PeopleRequest(t, f.Tour, http.MethodPut,
		f.Path+"/role-holder-session-set", f.Daemon, map[string]any{
			"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: apitest.TourSession}},
			"actor":   map[string]string{"kind": "session", "id": core.LegionDaemonSessionOfForTest(f.Issue.Key)},
		}), http.StatusOK)

	const (
		mainLabel    = "Use `main`"
		releaseLabel = "Use the *release* branch"
	)
	ask := apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "open the workflow ask with options", testserver.PeopleRequest(t, f.Tour,
		http.MethodPost, f.Path+"/asks", f.Architect, map[string]any{
			"question": "Which **branch** should ship?",
			"options": []map[string]string{
				{"label": mainLabel, "description": "Ship the **reviewed** changes."},
				{"label": releaseLabel, "description": "Hold the new `main` changes."},
			},
		}), http.StatusCreated))
	// A wait with a deadline keeps the first timely answer, not the rewritten ask answer.
	deadline := api.ServerClockForTest(w.Rig.Served).Now().Add(time.Hour)
	apitest.WantStatus(t, "declare the timed wait for the workflow answer", f.Declaration(t, ask, uuid.NewString(),
		map[string]any{"deadline": deadline.UTC()}), http.StatusOK)
	state := "/api/v2/asks/" + ask.ID + "/state"
	first := apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "answer the workflow ask with a chosen label and text",
		testserver.PeopleRequest(t, f.Tour, http.MethodPut, state, f.Person, map[string]any{
			"state": "answered", "selected": []string{mainLabel}, "text": "Ship the **reviewed** commit.", "expected_edited_at": nil,
		}), http.StatusOK))
	if first.Answer == nil {
		t.Fatal("the workflow ask did not return its first answer")
	}
	apitest.WantStatus(t, "replace the current answer without changing the timed wait's answer", testserver.PeopleRequest(t, f.Tour,
		http.MethodPut, state, f.Person, map[string]any{
			"state": "answered", "selected": []string{releaseLabel}, "text": "Ship the **release** branch instead.",
			"expected_edited_at": nil, "expected_answer_at": first.Answer.At.Format(time.RFC3339Nano),
		}), http.StatusOK)

	resolved, _ := f.Wait(t)
	apitest.WantStatus(t, "resolve a separate declared wait", testserver.PeopleRequest(t, f.Tour, http.MethodPut,
		"/api/v2/asks/"+resolved.ID+"/state", f.Person, map[string]string{
			"state": "resolved", "reason": "The **release** no longer needs a decision.",
		}), http.StatusOK)
	f.Wait(t)

	document := apitest.UploadDocument(t, f.Tour.Handler, "/api/v1/issues/"+f.Issue.Key, "review.md", "# Review\n\nThe selected branch.\n").Artifact
	apitest.RequestApproval(t, f.Tour.Handler, document.ID)
	apitest.ReviewDocument(t, f.Tour.Handler, document.ID, apitest.DrivePerson, "approved", "The **reviewed** branch is ready.")
}

func (w *DriveWorld) SeedStoredTexts(t *testing.T) {
	t.Helper()
	issue, notes := w.Values["issue"], w.Values["notes"]
	write := func(what, method, target string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, w.Rig.Handler, method, target, body, "alice")
		if response.Code != want {
			t.Errorf("seed %s (%s %s): status=%d body=%s, want %d", what, method, target, response.Code, apitest.CutBody(response.Body.String()), want)
		}
		return response
	}

	var component string
	if err := w.Rig.Database.Pool.QueryRow(t.Context(), `select id from components where project_key = $1 order by id limit 1`, apitest.DriveProject).Scan(&component); err != nil {
		t.Fatalf("read a component of the drive project: %v", err)
	}
	w.Values["componentRef"] = url.QueryEscape("dispatch://" + apitest.DriveProject + "/component/" + component)
	apitest.UploadDocument(t, w.Rig.Handler, "/api/v1/issues/"+issue, "plan.md",
		":::plan_task{#tree-task}\nRead the **stored** plan.\n:::\n\n"+
			":::plan_role{#tree-role type=\"testing\" model=\"test-model\"}\nProbe the **stored** plan.\n:::\n")
	apitest.UploadDocument(t, w.Rig.Handler, "/api/v1/issues/"+issue, "notes.md", apitest.NotesWithAnAskBlock)
	notesAsk := w.askBlock(t, "/api/v1/issues/"+issue+"/asks", "notes-ask")
	write("the answer the notes' ask block carries", http.MethodPost, "/api/v1/asks/"+notesAsk+"/answer",
		map[string]any{"selected": []string{"The first"}, "text": "The **first** note, as it was written.", "expected_edited_at": nil},
		http.StatusOK)
	apitest.UploadDocument(t, w.Rig.Handler, "/api/v1/projects/"+apitest.DriveProject, "guide.md", apitest.GuideWithAnAskBlock)
	guideBlockAsk := w.askBlock(t, "/api/v1/artifacts/"+w.Values["guide"]+"/asks", "guide-ask")
	write("the answer the guide's ask block carries", http.MethodPost, "/api/v1/asks/"+guideBlockAsk+"/answer",
		map[string]any{"selected": []string{"This one"}, "text": "This **guide**, first of all.", "expected_edited_at": nil},
		http.StatusOK)
	testserver.EditSpec(t, w.Rig.Handler, issue, []map[string]any{{"op": "insert", "after": "end", "markdown": "The drive runs as the **guide** at dispatch://" +
		apitest.DriveProject + "/artifact/" + w.Values["guideSlug"] + " says.\n\n" + apitest.SpecAskBlock}})
	specAsk := w.askBlock(t, "/api/v1/issues/"+issue+"/asks", "spec-question")
	w.seedStoredTextRewrite(t, specAsk)
	w.seedDecisions(t)

	write("a review asking for changes, with its reason", http.MethodPost, "/api/v1/artifacts/"+notes+"/reviews",
		map[string]any{"state": "changes_requested", "reason": "The **rollback** step is missing."}, http.StatusCreated)
	write("the approval that follows it, with its reason", http.MethodPost, "/api/v1/artifacts/"+notes+"/reviews",
		map[string]any{"state": "approved", "reason": "The rollback step is *written* now."}, http.StatusCreated)

	w.As(t, apitest.DrivePerson, http.MethodPost, "/api/v1/artifacts/"+notes+"/reviews",
		map[string]any{"state": "approved", "reason": "The notes read **complete** to me."}, http.StatusCreated)
	apitest.CorrectedTitle(t, w.Rig.Handler, notes, "The drive's notes")

	ask := w.Values["ask"]
	write("the ask reworded to carry two options", http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{
		"question": "Is the **cut** in the right place?",
		"options": []map[string]string{
			{"label": "Yes, `keep it`", "description": "The cut stands where the *plan* put it."},
			{"label": "No, move it", "description": "The cut moves to the **next** block."},
		},
	}, http.StatusOK)
	write("the ask reworded again, over its described options", http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{
		"question": "Is the **cut** in the place the plan put it?",
		"options": []map[string]string{
			{"label": "Yes, `keep it`", "description": "The cut stands where the *plan* put it."},
			{"label": "No, move it", "description": "The cut moves to the **next** block."},
		},
	}, http.StatusOK)
	w.seedStoredTextRewrite(t, ask)
	answered := apitest.DecodeBody[askroutes.AskRead](t, write("the ask read before it is answered", http.MethodGet, "/api/v1/asks/"+ask, nil, http.StatusOK))
	write("the answer with its text and its chosen label", http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
		"selected": []string{"Yes, `keep it`"}, "text": "Keeping it **here**.", "expected_edited_at": answered.Ask.EditedAt,
	}, http.StatusOK)
	placed := apitest.DecodeBody[model.Ask](t, write("an ask placed under the issue, which the conversation view lists", http.MethodPost,
		"/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Which **order** does the conversation draw?",
			"options":  []map[string]string{{"label": "The *stored* one"}, {"label": "A new one"}},
			"under":    "dispatch://" + issue,
		}, http.StatusCreated))
	write("the placed ask's answer with its text and its chosen label", http.MethodPost, "/api/v1/asks/"+placed.ID+"/answer", map[string]any{
		"selected": []string{"The *stored* one"}, "text": "The order the **tree** keeps.", "expected_edited_at": nil,
	}, http.StatusOK)
	closed := apitest.DecodeBody[model.Ask](t, write("an ask placed under the issue, to close with no answer", http.MethodPost,
		"/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Does the conversation draw a **closed** question?", "under": "dispatch://" + issue,
		}, http.StatusCreated))
	write("the placed ask's resolution with its reason", http.MethodPost, "/api/v1/asks/"+closed.ID+"/resolve",
		map[string]any{"kind": "resolved", "reason": "The **tree** draws it, with this reason."}, http.StatusOK)
	write("a mark on the placed ask's answer, whose words and label the conversation view answers as a superseded answer", http.MethodPost,
		"/api/v2/issues/"+issue+"/node-operations", map[string]any{"ops": []map[string]any{{
			"op": "create", "kind": "supersession", "under": "dispatch://" + issue + "/ask/" + placed.ID, "of": "answer",
		}}}, http.StatusOK)

	described := apitest.DecodeBody[model.Ask](t, write("an open ask with two described options", http.MethodPost,
		"/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Which **reading** does the page draw?",
			"options": []map[string]string{
				{"label": "The stored one", "description": "The tree the *write* stored."},
				{"label": "A fresh one", "description": "A tree read at the `moment` of the read."},
			},
		}, http.StatusCreated))
	declined := apitest.DecodeBody[model.Ask](t, write("an ask to decline", http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Shall the drive **stop** here?"}, http.StatusCreated))
	write("the decline with its note, which is the resolution's reason", http.MethodPost, "/api/v1/asks/"+declined.ID+"/decline",
		map[string]any{"note": "The drive **goes on**; nobody need answer."}, http.StatusOK)

	write("the reason the issue's components give", http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]any{"components": map[string]any{"mode": "none", "reason": "It touches no **component**: it changes a read alone."}}, http.StatusOK)

	w.AsSession(t, apitest.DriveSession, http.MethodPost, "/api/v1/issues/"+issue+"/handoffs/"+w.Values["phase"],
		map[string]any{"body": `{"summary":"Shipped the **parser**.","proof":["` + "`go test ./...`" + ` passes.","The *second* proof."]}`},
		http.StatusCreated)

	recorded := testserver.RecordResult(t, w.Rig.Handler, issue, apitest.ResultBody("k1", "pass", apitest.HeadCommit,
		map[string]any{"observed": "The server **recorded** the result."}))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("seed a check result with an observed text: status=%d body=%s", recorded.Code, apitest.CutBody(recorded.Body.String()))
	}
	w.Values["resultRef"] = url.QueryEscape("dispatch://result/" + apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID)

	guideComment := apitest.DecodeBody[model.Comment](t, write("a comment whose head a reference excerpts", http.MethodPost,
		"/api/v1/artifacts/"+w.Values["guide"]+"/comments",
		map[string]any{"body": "The guide names the **open ask** the issue page lists."}, http.StatusCreated))
	write("a reply answering the guide comment's block", http.MethodPost, "/api/v1/artifacts/"+w.Values["guide"]+"/comments",
		map[string]any{"body": "Answering the guide comment's **block**.", "reply_to": guideComment.ID, "reply_to_block": "b1"},
		http.StatusCreated)

	blockReply := apitest.DecodeBody[model.Comment](t, write("a reply answering the remark's block", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Answering the remark's **block**.", "reply_to": w.Values["comment"], "reply_to_block": "b1",
		}, http.StatusCreated))
	w.Values["blockReply"] = blockReply.ID
	blockReplyMessage := apitest.DecodeBody[model.Message](t, write("a reply answering the message's block", http.MethodPost,
		"/api/v1/issues/"+issue+"/messages", map[string]any{
			"body": "Answering the message's **block**.", "in_reply_to": w.Values["message"], "in_reply_to_block": "b1",
		}, http.StatusCreated))
	w.Values["blockReplyMessage"] = blockReplyMessage.ID
	pieceComment := apitest.DecodeBody[model.Comment](t, write("a comment with a block that starts with a U+FEFF", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A note on **pieces**.\n\n\uFEFF_a_ b"}, http.StatusCreated))
	w.Values["pieceComment"] = pieceComment.ID
	pieceBlocks := apitest.DecodeBody[displaymodel.ItemBlocks](t, write("the blocks of the comment with a U+FEFF block", http.MethodGet,
		"/api/v1/comments/"+pieceComment.ID+"/blocks", nil, http.StatusOK))
	pieceBlock := ""
	for _, block := range pieceBlocks.Blocks {
		if strings.HasPrefix(block.Text, "\uFEFF") {
			pieceBlock = block.ID
		}
	}
	if pieceBlock == "" {
		t.Fatalf("seed: no block of the comment %s starts with a U+FEFF: %+v", pieceComment.ID, pieceBlocks.Blocks)
	}
	pieceReply := apitest.DecodeBody[model.Comment](t, write("a reply answering the block that starts with a U+FEFF", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Answering the **piece**.", "reply_to": pieceComment.ID, "reply_to_block": pieceBlock,
		}, http.StatusCreated))
	w.Values["pieceReply"] = pieceReply.ID

	suggestion := apitest.DecodeBody[model.Comment](t, write("a suggested replacement in the issue's spec", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Say it **shorter**.", "anchor": map[string]any{"artifact": "spec", "quote": "every open ask"},
			"suggestion": map[string]string{"replace_with": "each **open** ask<!-- a note no reader is shown -->"},
		}, http.StatusCreated))
	w.Values["suggestion"] = suggestion.ID
	guideSuggestion := apitest.DecodeBody[model.Comment](t, write("a suggested replacement in the guide", http.MethodPost,
		"/api/v1/artifacts/"+w.Values["guide"]+"/comments", map[string]any{
			"body": "Name the **project**.", "anchor": map[string]any{"artifact": w.Values["guideSlug"], "quote": "the drive project"},
			"suggestion": map[string]string{"replace_with": "the *drive* project"},
		}, http.StatusCreated))
	write("the refusal of the guide's suggested replacement", http.MethodPost, "/api/v1/comments/"+guideSuggestion.ID+"/reject",
		map[string]any{}, http.StatusOK)

	guideAsk := apitest.DecodeBody[model.Ask](t, write("an ask on the guide with two described options", http.MethodPost,
		"/api/v1/artifacts/"+w.Values["guide"]+"/asks", map[string]any{
			"question": "Does the **guide** say how the drive runs?",
			"options": []map[string]string{
				{"label": "Yes, `it does`", "description": "The guide's *first* section says so."},
				{"label": "No, it does not", "description": "The **second** section is missing."},
			},
		}, http.StatusCreated))
	write("the guide's ask reworded over its described options", http.MethodPatch, "/api/v1/asks/"+guideAsk.ID, map[string]any{
		"question": "Does the **guide** say how the drive runs its rows?",
		"options": []map[string]string{
			{"label": "Yes, `it does`", "description": "The guide's *first* section says so."},
			{"label": "No, it does not", "description": "The **second** section is missing."},
		},
	}, http.StatusOK)
	w.seedStoredTextRewrite(t, guideAsk.ID)
	guideEdited := apitest.DecodeBody[askroutes.AskRead](t, write("the guide's ask read before it is answered", http.MethodGet,
		"/api/v1/asks/"+guideAsk.ID, nil, http.StatusOK))
	write("the answer the guide's ask carries", http.MethodPost, "/api/v1/asks/"+guideAsk.ID+"/answer", map[string]any{
		"selected": []string{"Yes, `it does`"}, "text": "It says so **plainly**.", "expected_edited_at": guideEdited.Ask.EditedAt,
	}, http.StatusOK)
	guideThread := apitest.DecodeBody[model.Comment](t, write("a comment in the guide ask's thread", http.MethodPost,
		"/api/v1/artifacts/"+w.Values["guide"]+"/comments",
		map[string]any{"body": "A note in the **guide ask's** thread.", "ask_id": guideAsk.ID}, http.StatusCreated))
	write("a reply answering that comment's block", http.MethodPost, "/api/v1/artifacts/"+w.Values["guide"]+"/comments",
		map[string]any{"body": "Answering the thread note's **block**.", "reply_to": guideThread.ID, "reply_to_block": "b1"},
		http.StatusCreated)
	guideDeclined := apitest.DecodeBody[model.Ask](t, write("an ask on the guide to decline", http.MethodPost,
		"/api/v1/artifacts/"+w.Values["guide"]+"/asks",
		map[string]any{"question": "Shall the **guide** be split?"}, http.StatusCreated))
	write("the decline of the guide's ask, with its note", http.MethodPost, "/api/v1/asks/"+guideDeclined.ID+"/decline",
		map[string]any{"note": "The guide stands as **one** document."}, http.StatusOK)

	inThread := apitest.DecodeBody[model.Comment](t, write("a comment in the ask's thread", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A reply in the **ask's** thread.", "ask_id": ask}, http.StatusCreated))
	write("a reply answering that comment's block", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Answering it.", "reply_to": inThread.ID, "reply_to_block": "b1",
	}, http.StatusCreated)

	write("a comment on the anchored ask's question, mentioning the session", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "On the ask's **question** itself.", "ask_id": ask, "reply_to_block": "b1",
			"mentions": []map[string]any{{"target": "session:" + apitest.DriveSession}},
		}, http.StatusCreated)

	write("the open ask reworded over its described options", http.MethodPatch, "/api/v1/asks/"+described.ID, map[string]any{
		"question": "Which **reading** does the page draw first?",
		"options": []map[string]string{
			{"label": "The stored one", "description": "The tree the *write* stored, read back."},
			{"label": "A fresh one", "description": "A tree read at the `moment` of the read."},
		},
	}, http.StatusOK)
	w.seedStoredTextRewrite(t, described.ID)

	resolved := apitest.DecodeBody[model.Ask](t, write("an ask to resolve", http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Shall the drive **count** the rows twice?"}, http.StatusCreated))
	write("the resolution with its reason", http.MethodPost, "/api/v1/asks/"+resolved.ID+"/resolve",
		map[string]any{"kind": "resolved", "reason": "The count stands in the **plan** already."}, http.StatusOK)
	w.Values["resolvedAsk"] = resolved.ID

	hers := apitest.DecodeBody[model.Ask](t, write("an ask the person answers with words", http.MethodPost,
		"/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which **row** does the page draw first?"}, http.StatusCreated))
	w.Values["personsAsk"] = hers.ID
	w.As(t, apitest.DrivePerson, http.MethodPost, "/api/v1/asks/"+hers.ID+"/answer",
		map[string]any{"text": "The **first** row of the page.", "expected_edited_at": nil}, http.StatusOK)
	w.As(t, apitest.DrivePerson, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "Her **note** in the ask's thread.", "ask_id": hers.ID}, http.StatusCreated)

	write("the guide's approval, with its reason", http.MethodPost, "/api/v1/artifacts/"+w.Values["guide"]+"/reviews",
		map[string]any{"state": "approved", "reason": "The guide reads **well** enough."}, http.StatusCreated)

	openThread := apitest.DecodeBody[model.Comment](t, write("a comment in the open ask's thread", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A note in the **open ask's** thread.", "ask_id": described.ID}, http.StatusCreated))
	write("a reply answering the open thread's block", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Answering the open thread's **block**.", "reply_to": openThread.ID, "reply_to_block": "b1",
	}, http.StatusCreated)

	guideRef := "dispatch://" + apitest.DriveProject + "/artifact/" + w.Values["guideSlug"]
	write("a comment of the issue naming the project's guide", http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The **guide** at " + guideRef + " says how the drive runs."}, http.StatusCreated)
	write("a comment of the guide naming the issue", http.MethodPost, "/api/v1/artifacts/"+w.Values["guide"]+"/comments",
		map[string]any{"body": "The **drive issue** at dispatch://" + issue + " reads every row."}, http.StatusCreated)
	write("a comment naming the spec whole, which the spec's backlinks answer", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The **spec** at dispatch://" + issue + "/spec names the cut."}, http.StatusCreated)

	serving := apitest.DecodeBody[model.Issue](t, write("a child whose documents serve the issue's spec", http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.DriveProject, "title": "Its documents serve its parent's spec", "parent": issue}, http.StatusCreated)).Key
	serves := apitest.CheckServing("k1", refs.BlockRef("dispatch://"+issue+"/spec", w.Values["block"]))
	apitest.UploadDocument(t, w.Rig.Handler, "/api/v1/issues/"+serving, "serves.md", serves)
	named := apitest.UploadDocument(t, w.Rig.Handler, "/api/v1/issues/"+serving, "serves-and-named.md", serves).Artifact
	write("a comment of the issue naming a document that serves its spec", http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The **checks** at dispatch://" + serving + "/artifact/" + named.Slug + " serve the spec."}, http.StatusCreated)

	sent := apitest.DecodeBody[conversations.BroadcastReadForTest](t, write("the broadcast read, for the message it sent", http.MethodGet,
		"/api/v2/broadcasts/"+w.Values["broadcast"], nil, http.StatusOK))
	if len(sent.Recipients) == 0 {
		t.Fatalf("seed a reply to the broadcast's message: the broadcast reached no session")
	}
	write("a reply to the message the broadcast sent", http.MethodPost, "/api/v1/agents/"+apitest.DriveSession+"/messages",
		map[string]any{
			"body": "Answering the broadcast's **block**.", "delivery": "btw",
			"in_reply_to": sent.Recipients[0].Message.ID, "in_reply_to_block": "b1",
		}, http.StatusCreated)

	write("the spec's requirement at proposed, which the proposed read answers", http.MethodPost,
		apitest.StatePath(issue, refs.BlockRef("dispatch://"+issue+"/spec", w.Values["block"]), "state"),
		map[string]any{"state": "proposed"}, http.StatusOK)

	w.seedFooterBodies(t, write)

	w.seedRelatedQuestions(t, write)
	w.seedClosedIssue(t, write)
	w.publishPersonWords(t)

	spec := "dispatch://" + issue + "/spec"
	lens := apitest.DecodeBody[issues.LensInvokedForTest](t, write("a lens on the spec, with its verdict and a finding", http.MethodPost,
		"/api/v2/issues/"+issue+"/lenses", map[string]any{
			"on": spec, "kind": "trade-off", "verdict": "Keep **one** region.",
			"findings": []string{"A second region *doubles* the cost."},
		}, http.StatusCreated))
	premortem := apitest.DecodeBody[issues.LensInvokedForTest](t, write("a pre-mortem on the spec", http.MethodPost,
		"/api/v2/issues/"+issue+"/lenses", map[string]any{
			"on": spec, "kind": graphstore.LensKindPreMortem, "verdict": "The *migration* is the risk.",
			"triggered_by": lens.Address,
		}, http.StatusCreated))
	risk := apitest.DecodeBody[issues.RiskWrittenForTest](t, write("a risk under the pre-mortem", http.MethodPost,
		"/api/v1/issues/"+issue+"/risks", map[string]any{
			"lens": premortem.Address, "heading": "The **migration** locks the table.",
			"early_warning": "Writes *queue*.", "prevention": "Build the index *concurrently*.",
		}, http.StatusCreated))
	standard := apitest.DecodeBody[issues.ConstraintReadForTest](t, write("a constraint that is a standard", http.MethodPost,
		"/api/v1/issues/"+issue+"/constraints",
		map[string]any{"standard": "RFC **9110**", "reference": "section *9.2.2*"}, http.StatusCreated))
	write("a constraint that is a measurement", http.MethodPost, "/api/v1/issues/"+issue+"/constraints",
		map[string]any{"measurement": "p99 *write* latency", "value": "**41** ms", "taken_where": "staging, in *one* run"},
		http.StatusCreated)
	w.Values["lensRef"] = url.QueryEscape(lens.Address)
	w.Values["premortemRef"] = url.QueryEscape(premortem.Address)
	w.Values["riskRef"] = url.QueryEscape(risk.Address)
	w.Values["constraintRef"] = url.QueryEscape(standard.Address)
	w.seedConversationReasoning(t, write, placed.ID)

	write("the priority's description, edited once to cite the lens and a pinned block of the spec", http.MethodPatch, "/api/v1/priorities/"+w.Values["priority"],
		map[string]any{"description": "Every read row is driven, and each **tree** read, as " + lens.Address +
			" decides, from dispatch://" + issue + "/spec#b-r1@v1."}, http.StatusOK)

	write("the primary document's approval-gate reason", http.MethodPost,
		"/api/v1/artifacts/"+w.Values["spec"]+"/reviews",
		map[string]any{"state": "changes_requested", "reason": "Read the **original wording** before approval."},
		http.StatusCreated)
}

func (w *DriveWorld) seedStoredTextRewrite(t *testing.T, id string) {
	t.Helper()
	ask, err := asks.NewReads(w.Raw.Pool, asks.Settings{RewriteBound: core.AskRewriteBoundForTest()}).AskUnchecked(t.Context(), id)
	if err != nil {
		t.Fatalf("load the ask before its seeded rewrite: %v", err)
	}
	person := model.Actor{Kind: "user", ID: "alice"}
	run := uuid.NewString()
	original, err := core.EncodeJSONForTest(asks.WordingOf(asks.Ask(ask)))
	if err != nil {
		t.Fatal(err)
	}
	askedBy, err := core.EncodeJSONForTest(person)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Raw.Pool.Exec(t.Context(), `
		insert into ask_rewrites (ask_id, run, state, asked_by, original)
		values ($1, $2, 'rewriting', $3, $4)`, id, run, askedBy, original); err != nil {
		t.Fatalf("seed the ask's running rewrite: %v", err)
	}
	tx, err := api.ServerBeginForTest(w.Rig.Served, t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	_, err = api.ServerAppendEventForTest(w.Rig.Served, t.Context(), tx, core.OwnerEventForTest(core.OwnerOfForTest(ask.IssueKey, ask.ArtifactID),
		"ask.rewriting", person, model.AskRewriteEventPayload{
			ID: ask.ID, IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID,
			Rewrite: model.TextRewrite{
				State: model.RewriteRewriting, By: model.RewriteByPerson,
				At: time.Now().UTC(), Original: asks.WordingOf(asks.Ask(ask)),
			},
		}))
	if err != nil {
		t.Fatalf("seed the rewriting event: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the rewriting event: %v", err)
	}
	subject, err := reviewer.AskSubject(t.Context(), w.Raw, id)
	if err != nil {
		t.Fatalf("read the ask as a rewrite reads it: %v", err)
	}
	rewritten := subject.Text
	rewritten.Body += " Read the original wording."
	_, refusal, err := api.ServerApplyAskRewriteForTest(w.Rig.Served, t.Context(), apiasks.AskRewriteRunForTest{Run: asking.Run{Rewriting: asks.Rewriting{AskID: id, Run: run}}}, subject.Text, rewritten,
		model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: person})
	if err != nil || refusal != "" {
		t.Fatalf("seed the rewritten ask: refusal=%q error=%v", refusal, err)
	}
}

func (w *DriveWorld) seedFooterBodies(
	t *testing.T,
	write func(what, method, target string, body any, want int) *httptest.ResponseRecorder,
) {
	t.Helper()
	issue := w.Values["issue"]
	signed := apitest.DecodeBody[model.Comment](t, w.As(t, apitest.DrivePerson, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "P signs a note on the drive." + apitest.AgentFooter}, http.StatusCreated))
	w.Values["footerComment"] = signed.ID
	w.As(t, apitest.DrivePerson, http.MethodPatch, "/api/v1/comments/"+signed.ID,
		map[string]any{"body": "P signs a corrected note on the drive." + apitest.AgentFooter}, http.StatusOK)
	write("a reply ending with the agent's footer", http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{
			"body":     "Answering the remark's block, signed." + apitest.AgentFooter,
			"reply_to": w.Values["comment"], "reply_to_block": "b1",
		}, http.StatusCreated)
	write("a message ending with the agent's footer", http.MethodPost, "/api/v1/issues/"+issue+"/messages",
		map[string]any{"body": "A message the agent signs." + apitest.AgentFooter}, http.StatusCreated)
	w.As(t, apitest.DrivePerson, http.MethodPost, "/api/v2/broadcasts", map[string]any{
		"body": "Report your state, signed." + apitest.AgentFooter, "delivery": "btw", "session_ids": []string{apitest.DriveSession},
	}, http.StatusCreated)
	write("a comment naming the spec whole and ending with the agent's footer", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The spec at dispatch://" + issue + "/spec, signed." + apitest.AgentFooter}, http.StatusCreated)
	w.As(t, apitest.DrivePerson, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "P writes in the session's ask, signed." + apitest.AgentFooter, "ask_id": w.Values["followedAsk"],
	}, http.StatusCreated)
	write("a note in the thread of the ask P answered, ending with the agent's footer", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A note on her answered ask, signed." + apitest.AgentFooter, "ask_id": w.Values["personsAsk"]},
		http.StatusCreated)
}

func (w *DriveWorld) askBlock(t *testing.T, target, blockID string) string {
	t.Helper()
	testserver.AwaitSettledDocuments(t, w.Raw)
	id := ""
	testwait.UntilPolling(t, 20*time.Millisecond,
		"the settlement to write the ask of block "+blockID+" (the blocks the asks of "+target+" name)",
		func() ([]string, bool) {
			blocks, found := []string{}, ""
			for _, ask := range apitest.DecodeBody[[]model.Ask](t, apitest.DispatchRequest(t, w.Rig.Handler, http.MethodGet, target, nil, "alice")) {
				if ask.BlockID == nil {
					continue
				}
				blocks = append(blocks, *ask.BlockID)
				if *ask.BlockID == blockID {
					found = ask.ID
				}
			}
			id = found
			return blocks, found != ""
		})
	return id
}

func (w *DriveWorld) seedRelatedQuestions(
	t *testing.T,
	write func(what, method, target string, body any, want int) *httptest.ResponseRecorder,
) {
	t.Helper()
	answered := apitest.DecodeBody[model.Issue](t, write("the issue whose question the related reads answer", http.MethodPost,
		"/api/v2/issues", map[string]any{
			"project": apitest.DriveProject, "title": "Work the walk asks nothing about",
			"spec": "# Nothing\n\nNothing here is asked about.\n",
		}, http.StatusCreated))
	asked := apitest.DecodeBody[model.Ask](t, write("the answered question the related reads find", http.MethodPost,
		"/api/v1/issues/"+answered.Key+"/asks", map[string]any{
			"question": "Shall the **ledger** post each row of its page twice?",
			"options": []map[string]string{
				{"label": "Post once", "description": "Each row of the ledger posted **once**."},
				{"label": "Post twice", "description": "Each row of the ledger posted *twice*."},
			},
		}, http.StatusCreated))
	write("the answer that question carries", http.MethodPost, "/api/v1/asks/"+asked.ID+"/answer", map[string]any{
		"selected": []string{"Post once"}, "text": "The ledger posts each row **once**.", "expected_edited_at": nil,
	}, http.StatusOK)

	closed := apitest.DecodeBody[model.Issue](t, write("the issue whose resolved question the related reads answer", http.MethodPost,
		"/api/v2/issues", map[string]any{
			"project": apitest.DriveProject, "title": "Tidying up after the fixtures",
			"spec": "# Tidying\n\nA quiet corner of the project.\n",
		}, http.StatusCreated))
	resolved := apitest.DecodeBody[model.Ask](t, write("the resolved question the related reads find", http.MethodPost,
		"/api/v1/issues/"+closed.Key+"/asks", map[string]any{
			"question": "Which **ledger** does the page draw its rows from?",
		}, http.StatusCreated))
	write("the resolution that question carries", http.MethodPost, "/api/v1/asks/"+resolved.ID+"/resolve",
		map[string]any{"kind": "resolved", "reason": "The ledger the **plan** names draws them."}, http.StatusOK)
}

func (w *DriveWorld) seedConversationReasoning(
	t *testing.T,
	write func(what, method, target string, body any, want int) *httptest.ResponseRecorder,
	placed string,
) {
	t.Helper()
	issue := w.Values["issue"]
	const block = "ask{#tree-ask urgency=\"med\" multiple=\"false\"}\nWhich **transport** does the tree read?\n\n- REST: Plain *HTTP*\n- gRPC: Streaming\n"
	apitest.UploadDocument(t, w.Rig.Handler, "/api/v1/issues/"+issue, "tree-asks.md", ":::"+block+":::\n")
	asked := w.askBlock(t, "/api/v1/issues/"+issue+"/asks", "tree-ask")
	write("the answer the tree's ask block carries", http.MethodPost, "/api/v1/asks/"+asked+"/answer",
		map[string]any{"selected": []string{"REST"}, "text": "REST, until a client **streams**.", "expected_edited_at": nil}, http.StatusOK)
	apitest.UploadDocument(t, w.Rig.Handler, "/api/v1/issues/"+issue, "tree-asks.md",
		"::::"+block+"\n:::reading{#tree-reading}\nThe tree reads the answer as **REST** for every service.\n:::\n::::\n")
	testserver.AwaitSettledDocuments(t, w.Raw)
	write("a requirement under the answered ask block, which draws that ask and its reading in the conversation view", http.MethodPost,
		"/api/v2/issues/"+issue+"/node-operations", map[string]any{"ops": []map[string]any{{
			"op": "create", "kind": graphstore.KindRequirement, "text": "Every service speaks **REST**.",
			"under": "dispatch://" + issue + "/ask/" + asked,
		}}}, http.StatusOK)
	for _, on := range []string{"dispatch://" + issue, "dispatch://" + issue + "/ask/" + placed} {
		premortem := apitest.DecodeBody[issues.LensInvokedForTest](t, write("a pre-mortem on "+on+", with its verdict and a finding", http.MethodPost,
			"/api/v2/issues/"+issue+"/lenses", map[string]any{
				"on": on, "kind": graphstore.LensKindPreMortem, "verdict": "The *order* is the risk.",
				"findings": []string{"The tree draws a **stale** order."},
			}, http.StatusCreated))
		write("a risk under the pre-mortem on "+on, http.MethodPost, "/api/v1/issues/"+issue+"/risks", map[string]any{
			"lens": premortem.Address, "heading": "The **order** drifts.", "early_warning": "Rows *move*.", "prevention": "Keep the **rank**.",
		}, http.StatusCreated)
	}
}

func (w *DriveWorld) seedDecisions(t *testing.T) {
	t.Helper()
	issue := w.Values["issue"]
	apitest.UploadDocument(t, w.Rig.Handler, "/api/v1/issues/"+issue, "ledgers.md",
		"# Ledgers\n\n:::callout{#one-table kind=\"note\" title=\"\"}\nThe ledger is **one** table.\n:::\n")
	apitest.UploadDocument(t, w.Rig.Handler, "/api/v1/issues/"+issue, "choices.md",
		"# Choices\n\n::::decision{#one-ledger shaped=\"dispatch://"+issue+"/spec#b-r1 dispatch://"+issue+"/artifact/ledgers-md#b-one-table\"}\n"+
			"Keep **one** ledger.\n\n:::reading{#every-page}\nEvery page draws from the *one* ledger.\n:::\n::::\n")
}

func (w *DriveWorld) seedClosedIssue(
	t *testing.T,
	write func(what, method, target string, body any, want int) *httptest.ResponseRecorder,
) {
	t.Helper()
	closed := apitest.DecodeBody[model.Issue](t, write("an issue that gives the reason it names no component", http.MethodPost,
		"/api/v1/issues", map[string]any{
			"project": apitest.DriveProject, "title": "Hire a reader for the drive", "force": true,
			"components": map[string]any{"mode": "none", "reason": "It is **hiring**, not code."},
		}, http.StatusCreated))
	write("the move of that issue with its reason", http.MethodPut, apitest.IssueStatePath(closed.Key),
		map[string]any{"state": "backlog", "reason": "The drive reads **alone** for now."}, http.StatusOK)
	write("the close of that issue with its reason", http.MethodPut, apitest.IssueStatePath(closed.Key),
		map[string]any{"state": "done", "reason": "The *reader* is hired."}, http.StatusOK)
	w.Values["closedIssue"] = closed.Key
}

func (w *DriveWorld) publishPersonWords(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	wake := hubtest.Wakes(t, w.Raw, events.EventsChannel)[0]
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: w.Raw, Publisher: apitest.AcceptingPublisher{}, Broker: events.NewBroker(),
			Listen: w.Raw.Pool.Listener, Events: wake, RoleClaims: apitest.UnclaimedRoles{}, Sessions: apitest.UnclaimedRoles{},
			Intents: api.ServerBackgroundForTest(w.Rig.Served).RelayIntent,
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	testwait.UntilPolling(t, 10*time.Millisecond,
		"the outbox to publish every event that can carry a person's words to a session (those still unpublished)",
		func() (int, bool) {
			var unpublished int
			if err := w.Raw.Pool.QueryRow(context.Background(), `
				select count(*) from event_delivery
				where published_at is null
				  and type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
			`).Scan(&unpublished); err != nil {
				t.Fatalf("count the events that can carry a person's words to a session: %v", err)
			}
			return unpublished, unpublished == 0
		})
}
