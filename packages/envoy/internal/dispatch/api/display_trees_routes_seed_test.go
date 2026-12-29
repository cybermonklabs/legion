package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newStoredTextWorld(t *testing.T) *driveWorld {
	t.Helper()
	world := newDriveRig(t)
	world.seed(t)
	world.seedReportReads(t)
	world.seedWorkflowReads(t)
	world.seedWorkflowStoredTexts(t)
	world.seedPlanStoredTexts(t)
	world.seedStoredTexts(t)
	run, err := world.rig.served.recordGoingRequest(t.Context(), model.Actor{Kind: "user", ID: drivePerson}, "",
		"Which ledger does the **page** draw its rows from?")
	if err != nil {
		t.Fatalf("seed a command-bar run, whose node carries its words: %v", err)
	}
	world.values["runRef"] = url.QueryEscape("dispatch://interaction/" + run.ID)
	awaitSettledDocuments(t, world.raw)
	drainSearchItems(t, t.Context(), world.raw)
	return world
}

var storedTextReadings atomic.Int64

func (w *driveWorld) cut(t *testing.T) string {
	t.Helper()
	var now string
	if err := w.raw.Pool.QueryRow(t.Context(), `select to_char(now() at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`).Scan(&now); err != nil {
		t.Fatalf("read the database's present time, the cut this walk reads at: %v", err)
	}
	return now
}

func (w *driveWorld) answersCursorBeforeAnAnswer(t *testing.T) string {
	t.Helper()
	path := "/api/v1/agents/" + driveSession + "/answers"
	read := w.rig.serve(w.caller.presenting(t, http.MethodGet, path, w.writer, nil))
	if read.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, read.Code, cutBody(read.Body.String()))
	}
	cursor := decodeBody[displaymodel.SessionAnswersResponse](t, read).Cursor
	if cursor == "" {
		t.Fatalf("GET %s answered no cursor: %s", path, cutBody(read.Body.String()))
	}
	ask := openAskAs(t, w.rig.handler, w.values["issue"], driveSession, "Which ledger does the **page** draw its rows from?")
	w.as(t, drivePerson, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
		"selected": []string{"Yes"}, "text": "The ledger the **plan** names.", "expected_edited_at": nil,
	}, http.StatusOK)
	w.publishPersonWords(t)
	after := path + "?after=" + url.QueryEscape(cursor)
	testwait.Until(t, "the session's answers after its cursor to hold the answer to "+ask, func() (string, bool) {
		changes := w.rig.serve(w.caller.presenting(t, http.MethodGet, after, w.writer, nil))
		if changes.Code != http.StatusOK {
			return fmt.Sprintf("status %d: %s", changes.Code, cutBody(changes.Body.String())), false
		}
		changed := decodeBody[displaymodel.SessionAnswersChanges](t, changes).Changed
		return fmt.Sprintf("%d changed", len(changed)), len(changed) > 0
	})
	return url.QueryEscape(cursor)
}

func (w *driveWorld) seedPlanStoredTexts(t *testing.T) {
	t.Helper()
	const token = "plan-text-fixture-daemon"
	daemon := newBrokerCaller(t)
	tour := &routeTour{handler: w.rig.handler, brokerTokens: w.rig.broker}
	tour.brokerSays(token, liveDaemonTokenOf(daemon.jkt, w.values["project"]))
	planned := func(title string) (rig taskWorkflowRig, task string) {
		issue := decodeBody[tourIssue](t, w.as(t, "alice", http.MethodPost, "/api/v1/issues", map[string]any{
			"project": w.values["project"], "title": title, "force": true,
		}, http.StatusCreated))
		rig = taskWorkflowRig{routeTour: tour, issue: issue, daemon: tourCaller{Token: token, Broker: daemon}}
		document := createIssueDocument(t, w.rig.handler, issue.Key, "plan.md",
			":::plan_role{#prober type=\"testing\" model=\"fixture-unavailable\"}\nProbe the **built** page.\n:::\n\n"+
				":::plan_task{#audit role=\"prober\" agent=\"probe-team\"}\nCheck that the *page* draws `each` row.\n:::\n")
		wantStatus(t, "select the plan whose task and role have words", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
			"tasks": []map[string]any{{"id": "audit", "role": "prober", "type": "testing", "agent": "probe-team", "model": "fixture-unavailable"}},
		}), http.StatusOK)
		return rig, document.RefKey + "#audit@1"
	}
	taken, task := planned("A plan task that has words is taken")
	wantStatus(t, "take the task that has words", taken.call(t, http.MethodPost, "/tasks/"+url.PathEscape(task)+"/take",
		taken.daemon, takeTaskBody(uuid.NewString(), uuid.NewString(), taken.revision(t, "audit"))), http.StatusOK)
	w.values["plannedIssue"] = taken.issue.Key
	finished, _ := planned("Finished work whose plan has words")
	closeIssue(t, w.rig.handler, finished.issue.Key)
}

func (w *driveWorld) seedWorkflowStoredTexts(t *testing.T) {
	t.Helper()
	issue := tourIssue{Key: w.values["workflowIssue"]}
	tour := &routeTour{handler: w.rig.handler, database: w.raw, brokerTokens: w.rig.broker}
	const token = "workflow-text-fixture-daemon"
	daemon := newBrokerCaller(t)
	tour.brokerSays(token, liveDaemonTokenOf(daemon.jkt, driveProject))
	f := peopleReviewFixture{
		tour: tour, issue: issue, path: "/api/v2/issues/" + issue.Key,
		architect: peopleSession(t, tour, issue, tourSession),
		daemon:    tourCaller{Token: token, Broker: daemon},
		person:    tourPerson(drivePerson),
	}
	wantStatus(t, "publish the architect for the workflow text fixtures", peopleRequest(t, f.tour, http.MethodPut,
		f.path+"/role-holder-session-set", f.daemon, map[string]any{
			"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: tourSession}},
			"actor":   map[string]string{"kind": "session", "id": legionDaemonSessionOf(f.issue.Key)},
		}), http.StatusOK)

	const (
		mainLabel    = "Use `main`"
		releaseLabel = "Use the *release* branch"
	)
	ask := decodeBody[model.Ask](t, wantStatus(t, "open the workflow ask with options", peopleRequest(t, f.tour,
		http.MethodPost, f.path+"/asks", f.architect, map[string]any{
			"question": "Which **branch** should ship?",
			"options": []map[string]string{
				{"label": mainLabel, "description": "Ship the **reviewed** changes."},
				{"label": releaseLabel, "description": "Hold the new `main` changes."},
			},
		}), http.StatusCreated))
	// A wait with a deadline keeps the first timely answer, not the rewritten ask answer.
	deadline := w.rig.served.clock().Now().Add(time.Hour)
	wantStatus(t, "declare the timed wait for the workflow answer", f.declaration(t, ask, uuid.NewString(),
		map[string]any{"deadline": deadline.UTC()}), http.StatusOK)
	state := "/api/v2/asks/" + ask.ID + "/state"
	first := decodeBody[model.Ask](t, wantStatus(t, "answer the workflow ask with a chosen label and text",
		peopleRequest(t, f.tour, http.MethodPut, state, f.person, map[string]any{
			"state": "answered", "selected": []string{mainLabel}, "text": "Ship the **reviewed** commit.", "expected_edited_at": nil,
		}), http.StatusOK))
	if first.Answer == nil {
		t.Fatal("the workflow ask did not return its first answer")
	}
	wantStatus(t, "replace the current answer without changing the timed wait's answer", peopleRequest(t, f.tour,
		http.MethodPut, state, f.person, map[string]any{
			"state": "answered", "selected": []string{releaseLabel}, "text": "Ship the **release** branch instead.",
			"expected_edited_at": nil, "expected_answer_at": first.Answer.At.Format(time.RFC3339Nano),
		}), http.StatusOK)

	resolved, _ := f.wait(t)
	wantStatus(t, "resolve a separate declared wait", peopleRequest(t, f.tour, http.MethodPut,
		"/api/v2/asks/"+resolved.ID+"/state", f.person, map[string]string{
			"state": "resolved", "reason": "The **release** no longer needs a decision.",
		}), http.StatusOK)
	f.wait(t)

	document := uploadDocument(t, f.tour.handler, "/api/v1/issues/"+f.issue.Key, "review.md", "# Review\n\nThe selected branch.\n").Artifact
	requestApproval(t, f.tour.handler, document.ID)
	reviewDocument(t, f.tour.handler, document.ID, drivePerson, "approved", "The **reviewed** branch is ready.")
}

func (w *driveWorld) seedStoredTexts(t *testing.T) {
	t.Helper()
	issue, notes := w.values["issue"], w.values["notes"]
	write := func(what, method, target string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, w.rig.handler, method, target, body, "alice")
		if response.Code != want {
			t.Errorf("seed %s (%s %s): status=%d body=%s, want %d", what, method, target, response.Code, cutBody(response.Body.String()), want)
		}
		return response
	}

	var component string
	if err := w.rig.database.Pool.QueryRow(t.Context(), `select id from components where project_key = $1 order by id limit 1`, driveProject).Scan(&component); err != nil {
		t.Fatalf("read a component of the drive project: %v", err)
	}
	w.values["componentRef"] = url.QueryEscape("dispatch://" + driveProject + "/component/" + component)

	uploadDocument(t, w.rig.handler, "/api/v1/issues/"+issue, "plan.md",
		":::plan_task{#tree-task}\nRead the **stored** plan.\n:::\n\n"+
			":::plan_role{#tree-role type=\"testing\" model=\"test-model\"}\nProbe the **stored** plan.\n:::\n")
	uploadDocument(t, w.rig.handler, "/api/v1/issues/"+issue, "notes.md", notesWithAnAskBlock)
	notesAsk := w.askBlock(t, "/api/v1/issues/"+issue+"/asks", "notes-ask")
	write("the answer the notes' ask block carries", http.MethodPost, "/api/v1/asks/"+notesAsk+"/answer",
		map[string]any{"selected": []string{"The first"}, "text": "The **first** note, as it was written.", "expected_edited_at": nil},
		http.StatusOK)
	uploadDocument(t, w.rig.handler, "/api/v1/projects/"+driveProject, "guide.md", guideWithAnAskBlock)
	guideBlockAsk := w.askBlock(t, "/api/v1/artifacts/"+w.values["guide"]+"/asks", "guide-ask")
	write("the answer the guide's ask block carries", http.MethodPost, "/api/v1/asks/"+guideBlockAsk+"/answer",
		map[string]any{"selected": []string{"This one"}, "text": "This **guide**, first of all.", "expected_edited_at": nil},
		http.StatusOK)
	editSpec(t, w.rig.handler, issue, []map[string]any{{"op": "insert", "after": "end", "markdown": "The drive runs as the **guide** at dispatch://" +
		driveProject + "/artifact/" + w.values["guideSlug"] + " says.\n\n" + specAskBlock}})
	specAsk := w.askBlock(t, "/api/v1/issues/"+issue+"/asks", "spec-question")
	w.seedStoredTextRewrite(t, specAsk)
	w.seedDecisions(t)

	write("a review asking for changes, with its reason", http.MethodPost, "/api/v1/artifacts/"+notes+"/reviews",
		map[string]any{"state": "changes_requested", "reason": "The **rollback** step is missing."}, http.StatusCreated)
	write("the approval that follows it, with its reason", http.MethodPost, "/api/v1/artifacts/"+notes+"/reviews",
		map[string]any{"state": "approved", "reason": "The rollback step is *written* now."}, http.StatusCreated)

	w.as(t, drivePerson, http.MethodPost, "/api/v1/artifacts/"+notes+"/reviews",
		map[string]any{"state": "approved", "reason": "The notes read **complete** to me."}, http.StatusCreated)
	correctedTitle(t, w.rig.handler, notes, "The drive's notes")

	ask := w.values["ask"]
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
	answered := decodeBody[askRead](t, write("the ask read before it is answered", http.MethodGet, "/api/v1/asks/"+ask, nil, http.StatusOK))
	write("the answer with its text and its chosen label", http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
		"selected": []string{"Yes, `keep it`"}, "text": "Keeping it **here**.", "expected_edited_at": answered.Ask.EditedAt,
	}, http.StatusOK)

	described := decodeBody[model.Ask](t, write("an open ask with two described options", http.MethodPost,
		"/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Which **reading** does the page draw?",
			"options": []map[string]string{
				{"label": "The stored one", "description": "The tree the *write* stored."},
				{"label": "A fresh one", "description": "A tree read at the `moment` of the read."},
			},
		}, http.StatusCreated))
	declined := decodeBody[model.Ask](t, write("an ask to decline", http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Shall the drive **stop** here?"}, http.StatusCreated))
	write("the decline with its note, which is the resolution's reason", http.MethodPost, "/api/v1/asks/"+declined.ID+"/decline",
		map[string]any{"note": "The drive **goes on**; nobody need answer."}, http.StatusOK)

	write("the reason the issue's components give", http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"components": map[string]any{"mode": "none", "reason": "It touches no **component**: it changes a read alone."}}, http.StatusOK)

	w.asSession(t, driveSession, http.MethodPost, "/api/v1/issues/"+issue+"/handoffs/"+w.values["phase"],
		map[string]any{"body": `{"summary":"Shipped the **parser**.","proof":["` + "`go test ./...`" + ` passes.","The *second* proof."]}`},
		http.StatusCreated)

	recorded := recordResult(t, w.rig.handler, issue, resultBody("k1", "pass", headCommit,
		map[string]any{"observed": "The server **recorded** the result."}))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("seed a check result with an observed text: status=%d body=%s", recorded.Code, cutBody(recorded.Body.String()))
	}
	w.values["resultRef"] = url.QueryEscape("dispatch://result/" + decodeBody[recordedResult](t, recorded).Result.ID)

	guideComment := decodeBody[model.Comment](t, write("a comment whose head a reference excerpts", http.MethodPost,
		"/api/v1/artifacts/"+w.values["guide"]+"/comments",
		map[string]any{"body": "The guide names the **open ask** the issue page lists."}, http.StatusCreated))
	write("a reply answering the guide comment's block", http.MethodPost, "/api/v1/artifacts/"+w.values["guide"]+"/comments",
		map[string]any{"body": "Answering the guide comment's **block**.", "reply_to": guideComment.ID, "reply_to_block": "b1"},
		http.StatusCreated)

	blockReply := decodeBody[model.Comment](t, write("a reply answering the remark's block", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Answering the remark's **block**.", "reply_to": w.values["comment"], "reply_to_block": "b1",
		}, http.StatusCreated))
	w.values["blockReply"] = blockReply.ID
	blockReplyMessage := decodeBody[model.Message](t, write("a reply answering the message's block", http.MethodPost,
		"/api/v1/issues/"+issue+"/messages", map[string]any{
			"body": "Answering the message's **block**.", "in_reply_to": w.values["message"], "in_reply_to_block": "b1",
		}, http.StatusCreated))
	w.values["blockReplyMessage"] = blockReplyMessage.ID
	pieceComment := decodeBody[model.Comment](t, write("a comment with a block that starts with a U+FEFF", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A note on **pieces**.\n\n\uFEFF_a_ b"}, http.StatusCreated))
	w.values["pieceComment"] = pieceComment.ID
	pieceBlocks := decodeBody[displaymodel.ItemBlocks](t, write("the blocks of the comment with a U+FEFF block", http.MethodGet,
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
	pieceReply := decodeBody[model.Comment](t, write("a reply answering the block that starts with a U+FEFF", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Answering the **piece**.", "reply_to": pieceComment.ID, "reply_to_block": pieceBlock,
		}, http.StatusCreated))
	w.values["pieceReply"] = pieceReply.ID

	suggestion := decodeBody[model.Comment](t, write("a suggested replacement in the issue's spec", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Say it **shorter**.", "anchor": map[string]any{"artifact": "spec", "quote": "every open ask"},
			"suggestion": map[string]string{"replace_with": "each **open** ask<!-- a note no reader is shown -->"},
		}, http.StatusCreated))
	w.values["suggestion"] = suggestion.ID
	guideSuggestion := decodeBody[model.Comment](t, write("a suggested replacement in the guide", http.MethodPost,
		"/api/v1/artifacts/"+w.values["guide"]+"/comments", map[string]any{
			"body": "Name the **project**.", "anchor": map[string]any{"artifact": w.values["guideSlug"], "quote": "the drive project"},
			"suggestion": map[string]string{"replace_with": "the *drive* project"},
		}, http.StatusCreated))
	write("the refusal of the guide's suggested replacement", http.MethodPost, "/api/v1/comments/"+guideSuggestion.ID+"/reject",
		map[string]any{}, http.StatusOK)

	guideAsk := decodeBody[model.Ask](t, write("an ask on the guide with two described options", http.MethodPost,
		"/api/v1/artifacts/"+w.values["guide"]+"/asks", map[string]any{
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
	guideEdited := decodeBody[askRead](t, write("the guide's ask read before it is answered", http.MethodGet,
		"/api/v1/asks/"+guideAsk.ID, nil, http.StatusOK))
	write("the answer the guide's ask carries", http.MethodPost, "/api/v1/asks/"+guideAsk.ID+"/answer", map[string]any{
		"selected": []string{"Yes, `it does`"}, "text": "It says so **plainly**.", "expected_edited_at": guideEdited.Ask.EditedAt,
	}, http.StatusOK)
	guideThread := decodeBody[model.Comment](t, write("a comment in the guide ask's thread", http.MethodPost,
		"/api/v1/artifacts/"+w.values["guide"]+"/comments",
		map[string]any{"body": "A note in the **guide ask's** thread.", "ask_id": guideAsk.ID}, http.StatusCreated))
	write("a reply answering that comment's block", http.MethodPost, "/api/v1/artifacts/"+w.values["guide"]+"/comments",
		map[string]any{"body": "Answering the thread note's **block**.", "reply_to": guideThread.ID, "reply_to_block": "b1"},
		http.StatusCreated)
	guideDeclined := decodeBody[model.Ask](t, write("an ask on the guide to decline", http.MethodPost,
		"/api/v1/artifacts/"+w.values["guide"]+"/asks",
		map[string]any{"question": "Shall the **guide** be split?"}, http.StatusCreated))
	write("the decline of the guide's ask, with its note", http.MethodPost, "/api/v1/asks/"+guideDeclined.ID+"/decline",
		map[string]any{"note": "The guide stands as **one** document."}, http.StatusOK)

	inThread := decodeBody[model.Comment](t, write("a comment in the ask's thread", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A reply in the **ask's** thread.", "ask_id": ask}, http.StatusCreated))
	write("a reply answering that comment's block", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Answering it.", "reply_to": inThread.ID, "reply_to_block": "b1",
	}, http.StatusCreated)

	write("the open ask reworded over its described options", http.MethodPatch, "/api/v1/asks/"+described.ID, map[string]any{
		"question": "Which **reading** does the page draw first?",
		"options": []map[string]string{
			{"label": "The stored one", "description": "The tree the *write* stored, read back."},
			{"label": "A fresh one", "description": "A tree read at the `moment` of the read."},
		},
	}, http.StatusOK)
	w.seedStoredTextRewrite(t, described.ID)

	resolved := decodeBody[model.Ask](t, write("an ask to resolve", http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Shall the drive **count** the rows twice?"}, http.StatusCreated))
	write("the resolution with its reason", http.MethodPost, "/api/v1/asks/"+resolved.ID+"/resolve",
		map[string]any{"kind": "resolved", "reason": "The count stands in the **plan** already."}, http.StatusOK)
	w.values["resolvedAsk"] = resolved.ID

	hers := decodeBody[model.Ask](t, write("an ask the person answers with words", http.MethodPost,
		"/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which **row** does the page draw first?"}, http.StatusCreated))
	w.values["personsAsk"] = hers.ID
	w.as(t, drivePerson, http.MethodPost, "/api/v1/asks/"+hers.ID+"/answer",
		map[string]any{"text": "The **first** row of the page.", "expected_edited_at": nil}, http.StatusOK)
	w.as(t, drivePerson, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "Her **note** in the ask's thread.", "ask_id": hers.ID}, http.StatusCreated)

	write("the guide's approval, with its reason", http.MethodPost, "/api/v1/artifacts/"+w.values["guide"]+"/reviews",
		map[string]any{"state": "approved", "reason": "The guide reads **well** enough."}, http.StatusCreated)

	openThread := decodeBody[model.Comment](t, write("a comment in the open ask's thread", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A note in the **open ask's** thread.", "ask_id": described.ID}, http.StatusCreated))
	write("a reply answering the open thread's block", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Answering the open thread's **block**.", "reply_to": openThread.ID, "reply_to_block": "b1",
	}, http.StatusCreated)

	guideRef := "dispatch://" + driveProject + "/artifact/" + w.values["guideSlug"]
	write("a comment of the issue naming the project's guide", http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The **guide** at " + guideRef + " says how the drive runs."}, http.StatusCreated)
	write("a comment of the guide naming the issue", http.MethodPost, "/api/v1/artifacts/"+w.values["guide"]+"/comments",
		map[string]any{"body": "The **drive issue** at dispatch://" + issue + " reads every row."}, http.StatusCreated)
	write("a comment naming the spec whole, which the spec's backlinks answer", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The **spec** at dispatch://" + issue + "/spec names the cut."}, http.StatusCreated)

	sent := decodeBody[broadcastRead](t, write("the broadcast read, for the message it sent", http.MethodGet,
		"/api/v1/broadcasts/"+w.values["broadcast"], nil, http.StatusOK))
	if len(sent.Recipients) == 0 {
		t.Fatalf("seed a reply to the broadcast's message: the broadcast reached no session")
	}
	write("a reply to the message the broadcast sent", http.MethodPost, "/api/v1/agents/"+driveSession+"/messages",
		map[string]any{
			"body": "Answering the broadcast's **block**.", "delivery": "btw",
			"in_reply_to": sent.Recipients[0].Message.ID, "in_reply_to_block": "b1",
		}, http.StatusCreated)

	write("the spec's requirement at proposed, which the proposed read answers", http.MethodPost,
		statePath(issue, refs.BlockRef("dispatch://"+issue+"/spec", w.values["block"]), "state"),
		map[string]any{"state": "proposed"}, http.StatusOK)

	w.seedFooterBodies(t, write)

	w.seedRelatedQuestions(t, write)
	w.seedClosedIssue(t, write)
	w.publishPersonWords(t)

	spec := "dispatch://" + issue + "/spec"
	lens := decodeBody[lensInvoked](t, write("a lens on the spec, with its verdict and a finding", http.MethodPost,
		"/api/v1/issues/"+issue+"/lenses", map[string]any{
			"on": spec, "kind": "trade-off", "verdict": "Keep **one** region.",
			"findings": []string{"A second region *doubles* the cost."},
		}, http.StatusCreated))
	premortem := decodeBody[lensInvoked](t, write("a pre-mortem on the spec", http.MethodPost,
		"/api/v1/issues/"+issue+"/lenses", map[string]any{
			"on": spec, "kind": graphstore.LensKindPreMortem, "verdict": "The *migration* is the risk.",
			"triggered_by": lens.Address,
		}, http.StatusCreated))
	risk := decodeBody[riskWritten](t, write("a risk under the pre-mortem", http.MethodPost,
		"/api/v1/issues/"+issue+"/risks", map[string]any{
			"lens": premortem.Address, "heading": "The **migration** locks the table.",
			"early_warning": "Writes *queue*.", "prevention": "Build the index *concurrently*.",
		}, http.StatusCreated))
	standard := decodeBody[constraintRead](t, write("a constraint that is a standard", http.MethodPost,
		"/api/v1/issues/"+issue+"/constraints",
		map[string]any{"standard": "RFC **9110**", "reference": "section *9.2.2*"}, http.StatusCreated))
	write("a constraint that is a measurement", http.MethodPost, "/api/v1/issues/"+issue+"/constraints",
		map[string]any{"measurement": "p99 *write* latency", "value": "**41** ms", "taken_where": "staging, in *one* run"},
		http.StatusCreated)
	w.values["lensRef"] = url.QueryEscape(lens.Address)
	w.values["premortemRef"] = url.QueryEscape(premortem.Address)
	w.values["riskRef"] = url.QueryEscape(risk.Address)
	w.values["constraintRef"] = url.QueryEscape(standard.Address)

	write("the priority's description, edited once to cite the lens and a pinned block of the spec", http.MethodPatch, "/api/v1/priorities/"+w.values["priority"],
		map[string]any{"description": "Every read row is driven, and each **tree** read, as " + lens.Address +
			" decides, from dispatch://" + issue + "/spec#b-r1@v1."}, http.StatusOK)

	write("the primary document's approval-gate reason", http.MethodPost,
		"/api/v1/artifacts/"+w.values["spec"]+"/reviews",
		map[string]any{"state": "changes_requested", "reason": "Read the **original wording** before approval."},
		http.StatusCreated)
}

func (w *driveWorld) seedStoredTextRewrite(t *testing.T, id string) {
	t.Helper()
	ask, err := w.rig.served.loadAsk(t.Context(), w.raw.Pool, id)
	if err != nil {
		t.Fatalf("load the ask before its seeded rewrite: %v", err)
	}
	person := model.Actor{Kind: "user", ID: "alice"}
	run := askRewriteRun{askID: id, run: uuid.NewString(), person: person}
	original, err := encodeJSON(askWordingRead(ask))
	if err != nil {
		t.Fatal(err)
	}
	askedBy, err := encodeJSON(person)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.raw.Pool.Exec(t.Context(), `
		insert into ask_rewrites (ask_id, run, state, asked_by, original)
		values ($1, $2, 'rewriting', $3, $4)`, id, run.run, askedBy, original); err != nil {
		t.Fatalf("seed the ask's running rewrite: %v", err)
	}
	tx, err := w.rig.served.begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	_, err = w.rig.served.appendEvent(t.Context(), tx, ownerOf(ask.IssueKey, ask.ArtifactID).event(
		"ask.rewriting", person, model.AskRewriteEventPayload{
			ID: ask.ID, IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID,
			Rewrite: model.TextRewrite{
				State: model.RewriteRewriting, By: model.RewriteByPerson,
				At: time.Now().UTC(), Original: askWordingRead(ask),
			},
		}))
	if err != nil {
		t.Fatalf("seed the rewriting event: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the rewriting event: %v", err)
	}
	subject, err := reviewer.AskSubject(t.Context(), w.raw, id)
	if err != nil {
		t.Fatalf("read the ask as a rewrite reads it: %v", err)
	}
	rewritten := subject.Text
	rewritten.Body += " Read the original wording."
	_, refusal, err := w.rig.served.applyAskRewrite(t.Context(), run, subject.Text, rewritten,
		model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: person})
	if err != nil || refusal != "" {
		t.Fatalf("seed the rewritten ask: refusal=%q error=%v", refusal, err)
	}
}

const agentFooter = ` <!-- legion: {"session":"s","phase":"p"} -->`

func (w *driveWorld) seedFooterBodies(
	t *testing.T,
	write func(what, method, target string, body any, want int) *httptest.ResponseRecorder,
) {
	t.Helper()
	issue := w.values["issue"]
	signed := decodeBody[model.Comment](t, w.as(t, drivePerson, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "P signs a note on the drive." + agentFooter}, http.StatusCreated))
	w.values["footerComment"] = signed.ID
	w.as(t, drivePerson, http.MethodPatch, "/api/v1/comments/"+signed.ID,
		map[string]any{"body": "P signs a corrected note on the drive." + agentFooter}, http.StatusOK)
	write("a reply ending with the agent's footer", http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{
			"body":     "Answering the remark's block, signed." + agentFooter,
			"reply_to": w.values["comment"], "reply_to_block": "b1",
		}, http.StatusCreated)
	write("a message ending with the agent's footer", http.MethodPost, "/api/v1/issues/"+issue+"/messages",
		map[string]any{"body": "A message the agent signs." + agentFooter}, http.StatusCreated)
	w.as(t, drivePerson, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": "Report your state, signed." + agentFooter, "delivery": "btw", "session_ids": []string{driveSession},
	}, http.StatusCreated)
	write("a comment naming the spec whole and ending with the agent's footer", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The spec at dispatch://" + issue + "/spec, signed." + agentFooter}, http.StatusCreated)
	w.as(t, drivePerson, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "P writes in the session's ask, signed." + agentFooter, "ask_id": w.values["followedAsk"],
	}, http.StatusCreated)
	write("a note in the thread of the ask P answered, ending with the agent's footer", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A note on her answered ask, signed." + agentFooter, "ask_id": w.values["personsAsk"]},
		http.StatusCreated)
}

const (
	notesWithAnAskBlock = "# Notes\n\nThe second version.\n\n" +
		":::ask{#notes-ask urgency=\"med\" multiple=\"false\"}\n" +
		"Which **note** does the page draw first?\n\n" +
		"- The first: The note its writer wrote *first*.\n" +
		"- The newest: The note written **last**.\n" +
		":::\n"
	guideWithAnAskBlock = "# Guide\n\nHow the drive project works.\n\n" +
		":::ask{#guide-ask urgency=\"med\" multiple=\"false\"}\n" +
		"Which **guide** does a newcomer read first?\n\n" +
		"- This one: The *guide* of this project.\n" +
		"- The index: The **index** of every guide.\n" +
		":::\n"
	specAskBlock = ":::ask{#spec-question urgency=\"med\" multiple=\"false\"}\n" +
		"Which **store** does the drive read its rows from?\n\n" +
		"- The stored one: The tree the *write* stored.\n" +
		"- A fresh one: A tree read at the `moment` of the read.\n" +
		":::"
)

func (w *driveWorld) askBlock(t *testing.T, target, blockID string) string {
	t.Helper()
	awaitSettledDocuments(t, w.raw)
	id := ""
	testwait.UntilPolling(t, 20*time.Millisecond,
		"the settlement to write the ask of block "+blockID+" (the blocks the asks of "+target+" name)",
		func() ([]string, bool) {
			blocks, found := []string{}, ""
			for _, ask := range decodeBody[[]model.Ask](t, dispatchRequest(t, w.rig.handler, http.MethodGet, target, nil, "alice")) {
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

func (w *driveWorld) seedRelatedQuestions(
	t *testing.T,
	write func(what, method, target string, body any, want int) *httptest.ResponseRecorder,
) {
	t.Helper()
	answered := decodeBody[model.Issue](t, write("the issue whose question the related reads answer", http.MethodPost,
		"/api/v1/issues", map[string]any{
			"project": driveProject, "title": "Work the walk asks nothing about",
			"spec": "# Nothing\n\nNothing here is asked about.\n",
		}, http.StatusCreated))
	asked := decodeBody[model.Ask](t, write("the answered question the related reads find", http.MethodPost,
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

	closed := decodeBody[model.Issue](t, write("the issue whose resolved question the related reads answer", http.MethodPost,
		"/api/v1/issues", map[string]any{
			"project": driveProject, "title": "Tidying up after the fixtures",
			"spec": "# Tidying\n\nA quiet corner of the project.\n",
		}, http.StatusCreated))
	resolved := decodeBody[model.Ask](t, write("the resolved question the related reads find", http.MethodPost,
		"/api/v1/issues/"+closed.Key+"/asks", map[string]any{
			"question": "Which **ledger** does the page draw its rows from?",
		}, http.StatusCreated))
	write("the resolution that question carries", http.MethodPost, "/api/v1/asks/"+resolved.ID+"/resolve",
		map[string]any{"kind": "resolved", "reason": "The ledger the **plan** names draws them."}, http.StatusOK)
}

func (w *driveWorld) seedDecisions(t *testing.T) {
	t.Helper()
	issue := w.values["issue"]
	uploadDocument(t, w.rig.handler, "/api/v1/issues/"+issue, "ledgers.md",
		"# Ledgers\n\n:::callout{#one-table kind=\"note\" title=\"\"}\nThe ledger is **one** table.\n:::\n")
	uploadDocument(t, w.rig.handler, "/api/v1/issues/"+issue, "choices.md",
		"# Choices\n\n::::decision{#one-ledger shaped=\"dispatch://"+issue+"/spec#b-r1 dispatch://"+issue+"/artifact/ledgers-md#b-one-table\"}\n"+
			"Keep **one** ledger.\n\n:::reading{#every-page}\nEvery page draws from the *one* ledger.\n:::\n::::\n")
}

func (w *driveWorld) seedClosedIssue(
	t *testing.T,
	write func(what, method, target string, body any, want int) *httptest.ResponseRecorder,
) {
	t.Helper()
	closed := decodeBody[model.Issue](t, write("an issue that gives the reason it names no component", http.MethodPost,
		"/api/v1/issues", map[string]any{
			"project": driveProject, "title": "Hire a reader for the drive", "force": true,
			"components": map[string]any{"mode": "none", "reason": "It is **hiring**, not code."},
		}, http.StatusCreated))
	write("the close of that issue", http.MethodPatch, "/api/v1/issues/"+closed.Key, map[string]any{"status": "done"}, http.StatusOK)
	w.values["closedIssue"] = closed.Key
}

func (w *driveWorld) publishPersonWords(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: w.raw, Publisher: acceptingPublisher{}, Broker: events.NewBroker(),
			Listen: w.raw.Pool.Listener, RoleClaims: unclaimedRoles{}, Sessions: unclaimedRoles{},
			Intents: w.rig.served.background().RelayIntent,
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
			if err := w.raw.Pool.QueryRow(context.Background(), `
				select count(*) from events
				where published_at is null
				  and type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
			`).Scan(&unpublished); err != nil {
				t.Fatalf("count the events that can carry a person's words to a session: %v", err)
			}
			return unpublished, unpublished == 0
		})
}
