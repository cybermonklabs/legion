package api

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const (
	modelVisibleComment       = "model-visible-comment-mallow"
	modelVisibleMessage       = "model-visible-message-cedar"
	modelHiddenProjectMessage = "model-hidden-project-message-juniper"
	modelHiddenPartyMessage   = "model-hidden-party-message-larch"
)

func modelRecordRig(t *testing.T, restricted bool) (*rewriteRig, string) {
	t.Helper()
	rig := newRewriteRig(t, nil)
	ask := rig.ask(rewriteQuestion)
	seedPeople(t, rig.database, "carol")
	seedExec(t, rig.database, "the model record's source project", `insert into projects (key, name, default_assignee)
		values ('MRSOURCE', 'Model source', 'carol')`)
	if restricted {
		seedExec(t, rig.database, "private model sources", `update projects set visibility = 'private', owner = 'carol'
			where key in ('RWD', 'MRSOURCE')`)
		seedMember(t, rig.database, rig.served.deps, "alice", "restricted", "")
		seedMember(t, rig.database, rig.served.deps, "bob", "restricted", "")
		seedExec(t, rig.database, "the rewrite rig's reader grants", `insert into project_access
			(project_key, principal_kind, principal, added_by) values
			('RWD', 'person', 'alice', '{"kind":"user","id":"carol"}'),
			('RWD', 'person', 'bob', '{"kind":"user","id":"carol"}'),
			('MRSOURCE', 'person', 'alice', '{"kind":"user","id":"carol"}')
			on conflict do nothing`)
	}
	var hiddenProjects []string
	var hiddenParties []string
	if restricted {
		hiddenProjects = []string{"MRSOURCE"}
		hiddenParties = []string{"person:alice"}
	}
	seedExec(t, rig.database, "the writer's visible comment", `insert into comments (issue_key, ask_id, author, body) values
		($1, $2, jsonb_build_object('kind', 'session', 'id', $3::text), $4)`, rig.issue, ask, askWriter, modelVisibleComment)
	seedExec(t, rig.database, "the writer's visible and protected messages", `insert into messages
		(issue_key, author, body, copied_project_keys, copied_owner_required, copied_parties) values
		($1, jsonb_build_object('kind', 'session', 'id', $2::text), $3, '{}', false, '{}'),
		($1, jsonb_build_object('kind', 'session', 'id', $2::text), $4, coalesce($5::text[], '{}'), false, '{}'),
		($1, jsonb_build_object('kind', 'session', 'id', $2::text), $6, '{}', $7, coalesce($8::text[], '{}'))`,
		rig.issue, askWriter, modelVisibleMessage, modelHiddenProjectMessage, hiddenProjects, modelHiddenPartyMessage, restricted, hiddenParties)
	return rig, ask
}

func modelRecordRequests(rig *rewriteRig, marker string) []modeltest.Request {
	return slices.DeleteFunc(rig.stand.Requests(), func(request modeltest.Request) bool {
		return !strings.Contains(request.Text, marker)
	})
}

func requireModelRecordText(t *testing.T, input string, hidden bool) {
	t.Helper()
	for _, visible := range []string{modelVisibleComment, modelVisibleMessage} {
		if !strings.Contains(input, visible) {
			t.Errorf("model input omits visible control %q", visible)
		}
	}
	for _, protected := range []string{modelHiddenProjectMessage, modelHiddenPartyMessage} {
		if got := strings.Contains(input, protected); got != hidden {
			t.Errorf("model input contains protected text %q = %t, want %t", protected, got, hidden)
		}
	}
}

func modelSystemRecord(t *testing.T, rig *rewriteRig, ask, person string, at time.Time) reviewer.Record {
	t.Helper()
	subject, err := reviewer.AskSubject(rig.served.postContext(), rig.served.deps.System, ask)
	if err != nil {
		t.Fatal(err)
	}
	subject.Reader, subject.At = person, at
	record, err := reviewer.BuildRecord(rig.served.postContext(), rig.served.deps.System, subject)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func modelRewriteControl(t *testing.T, rig *rewriteRig, record reviewer.Record) string {
	t.Helper()
	if _, err := reviewer.Rewrite(t.Context(), rig.served.deps.RewriteDefine.config.Model,
		reviewer.DefaultRules, record, reviewer.Answer{}, "", nil); err != nil {
		t.Fatal(err)
	}
	requests := modelRecordRequests(rig, rewriteMarker)
	return requests[len(requests)-1].Text
}

func TestModelRecordRewriteFiltersForEveryProjectReader(t *testing.T) {
	t.Parallel()
	rig, ask := modelRecordRig(t, true)
	control := modelSystemRecord(t, rig, ask, "alice", time.Time{})
	requireModelRecordText(t, modelRewriteControl(t, rig, control), true)
	requester := rig.served.requestContext(withRequestViewer(rig.served.postContext(), model.BrowserActor("alice")))
	subject, err := reviewer.AskSubject(requester, rig.served.deps.Store, ask)
	if err != nil {
		t.Fatal(err)
	}
	subject.Reader = "alice"
	record, err := reviewer.BuildRecord(requester, rig.served.deps.Store, subject)
	if err != nil {
		t.Fatal(err)
	}
	requireModelRecordText(t, modelRewriteControl(t, rig, record), true)
	other := rig.served.requestContext(withRequestViewer(rig.served.postContext(), model.BrowserActor("bob")))
	if _, err := reviewer.AskSubject(other, rig.served.deps.Store, ask); err != nil {
		t.Fatalf("the second person must read the ask: %v", err)
	}
	var hidden int
	if err := rig.served.deps.Store.Pool.QueryRow(other, `select count(*) from messages where body = $1`,
		modelHiddenProjectMessage).Scan(&hidden); err != nil || hidden != 0 {
		t.Fatalf("the second person reads %d protected messages (%v), want none", hidden, err)
	}
	before := len(modelRecordRequests(rig, rewriteMarker))
	rig.rewrite(ask)
	rig.waitRewrite(ask, model.RewriteRewritten)
	rig.served.detached.Wait()
	requests := modelRecordRequests(rig, rewriteMarker)
	if len(requests) != before+1 {
		t.Fatalf("rewrite made %d new model calls, want one", len(requests)-before)
	}
	requireModelRecordText(t, requests[before].Text, false)
}

func modelPendingDefinition(t *testing.T, rig *rewriteRig, ask, person string) definitionRun {
	t.Helper()
	run := definitionRun{id: uuid.NewString(), person: person, project: "RWD", attempt: 1,
		started: time.Now(), words: []string{"store"}, input: defineInput{AskID: ask},
		model: rig.served.deps.RewriteDefine.config.Model}
	seedExec(t, rig.database, "the stopped model definition", `insert into definitions
		(id, person, ask_id, project, words, started_at, heartbeat_at, attempts)
		values ($1, $2, $3, $4, $5, $6, now(), 1)`, run.id, run.person, ask, run.project, run.words, run.started)
	return run
}

func TestModelRecordDefinitionRecoveryFiltersHiddenRows(t *testing.T) {
	t.Parallel()
	rig, ask := modelRecordRig(t, true)
	run := modelPendingDefinition(t, rig, ask, "alice")
	control := modelSystemRecord(t, rig, ask, run.person, run.started)
	if _, err := reviewer.Define(t.Context(), run.model, reviewer.DefaultRules, control, run.words, reviewer.Answer{}, nil); err != nil {
		t.Fatal(err)
	}
	requireModelRecordText(t, modelRecordRequests(rig, defineMarker)[0].Text, true)
	rig.served.runDefinition(run, nil, model.Actor{})
	requests := modelRecordRequests(rig, defineMarker)
	if len(requests) != 2 {
		t.Fatalf("recovered definition made %d model calls after its control, want one", len(requests)-1)
	}
	requireModelRecordText(t, requests[1].Text, false)
	var failure string
	var definitions []byte
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(failure, ''), definitions from definitions where id = $1`, run.id).
		Scan(&failure, &definitions); err != nil || failure != "" || !strings.Contains(string(definitions), "The table") {
		t.Fatalf("recovery did not finish its system-owned work: failure=%q definitions=%s error=%v", failure, definitions, err)
	}
}

func TestModelRecordAllPublicInputParity(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"rewrite", "definition"} {
		t.Run(path, func(t *testing.T) {
			rig, ask := modelRecordRig(t, false)
			var actual, control string
			if path == "rewrite" {
				record := modelSystemRecord(t, rig, ask, "alice", time.Time{})
				control = modelRewriteControl(t, rig, record)
				rig.rewrite(ask)
				rig.waitRewrite(ask, model.RewriteRewritten)
				rig.served.detached.Wait()
				requests := modelRecordRequests(rig, rewriteMarker)
				if len(requests) != 2 {
					t.Fatalf("public rewrite requests = %d, want the control and one rewrite", len(requests))
				}
				actual = requests[1].Text
			} else {
				run := modelPendingDefinition(t, rig, ask, "bob")
				record := modelSystemRecord(t, rig, ask, run.person, run.started)
				if _, err := reviewer.Define(t.Context(), run.model, reviewer.DefaultRules, record, run.words, reviewer.Answer{}, nil); err != nil {
					t.Fatal(err)
				}
				rig.served.runDefinition(run, nil, model.Actor{})
				requests := modelRecordRequests(rig, defineMarker)
				if len(requests) != 2 {
					t.Fatalf("public definition requests = %d, want the control and one recovery", len(requests))
				}
				control, actual = requests[0].Text, requests[1].Text
			}
			requireModelRecordText(t, actual, true)
			if actual != control {
				t.Errorf("all-public %s input differs from the existing system record\nactual:\n%s\ncontrol:\n%s", path, actual, control)
			}
		})
	}
}

func TestModelRecordRewriteRechecksRequesterAccess(t *testing.T) {
	t.Parallel()
	rig, ask := modelRecordRig(t, true)
	seedExec(t, rig.database, "the already queued rewrite", `insert into ask_rewrites (ask_id, run, state, asked_by, original)
		values ($1, $2, 'rewriting', '{"kind":"user","id":"bob"}', $3)`, ask, ask,
		json.RawMessage(`{"body":"Ship the reviewer?\nWe spin up the node.","options":[],"multiple":false}`))
	seedExec(t, rig.database, "revoke the queued requester's access", `delete from project_access where project_key = 'RWD' and principal = 'bob'`)
	run := askRewriteRun{askID: ask, run: ask, person: model.BrowserActor("bob"),
		started: time.Now(), model: rig.served.deps.RewriteDefine.config.Model}
	rig.served.runAskRewrite(rig.served.postContext(), run)
	rig.served.detached.Wait()
	if requests := modelRecordRequests(rig, rewriteMarker); len(requests) != 0 {
		t.Fatalf("a revoked requester sent %d model requests, want none", len(requests))
	}
	if reason := rig.waitRewrite(ask, model.RewriteFailed); reason != "Dispatch could not read the question" {
		t.Errorf("revoked requester's failure = %q", reason)
	}
}

func TestARewritesEventNamesItsAskerWithoutTheProjectOfTheirCredential(t *testing.T) {
	t.Parallel()
	rig, ask := modelRecordRig(t, false)
	seedExec(t, rig.database, "the already queued rewrite", `insert into ask_rewrites (ask_id, run, state, asked_by, original)
		values ($1, $2, 'rewriting', '{"kind":"user","id":"alice"}', $3)`, ask, ask,
		json.RawMessage(`{"body":"Ship the reviewer?\nWe spin up the node.","options":[],"multiple":false}`))
	person, project := model.BrowserActor("alice"), "RWD"
	person.Project = &project
	rig.served.runAskRewrite(rig.served.postContext(), askRewriteRun{askID: ask, run: ask, person: person,
		started: time.Now(), model: rig.served.deps.RewriteDefine.config.Model})
	rig.served.detached.Wait()
	edits := rig.edits(ask)
	if len(edits) != 1 || edits[0].Rewrite == nil || edits[0].Rewrite.AskedBy != (model.Actor{Kind: "user", ID: "alice"}) {
		t.Fatalf("the rewrite's events = %+v, want one that alice asked for, with nothing of her credential", edits)
	}
}

func TestModelRecordBackgroundWordsStayInSubjectProject(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"rewrite", "definition"} {
		t.Run(path, func(t *testing.T) {
			rig, ask := modelRecordRig(t, true)
			for _, row := range []struct {
				project, word string
			}{
				{"RWD", "visible-vocabulary-magnolia"},
				{"MRSOURCE", "private-vocabulary-dogwood"},
				{"", "unplaced-vocabulary-spruce"},
			} {
				seedExec(t, rig.database, "the person's word question", `insert into word_questions
					(source, text_key, person, project, written_at, day, verdict, words, model, state, attempts)
					values ('define', $1, 'alice', nullif($2, ''), now() - interval '1 minute', current_date,
						'asks_word_meaning', array[$3::text], 'model', 'done', 1)`, "define:"+uuid.NewString(), row.project, row.word)
			}
			var actual, control string
			if path == "rewrite" {
				control = modelRewriteControl(t, rig, modelSystemRecord(t, rig, ask, "alice", time.Time{}))
				rig.rewrite(ask)
				rig.waitRewrite(ask, model.RewriteRewritten)
				rig.served.detached.Wait()
				requests := modelRecordRequests(rig, rewriteMarker)
				if len(requests) != 2 {
					t.Fatalf("word-scoped rewrite calls = %d, want two including the control", len(requests))
				}
				actual = requests[1].Text
			} else {
				run := modelPendingDefinition(t, rig, ask, "alice")
				record := modelSystemRecord(t, rig, ask, run.person, run.started)
				if _, err := reviewer.Define(t.Context(), run.model, reviewer.DefaultRules, record, run.words, reviewer.Answer{}, nil); err != nil {
					t.Fatal(err)
				}
				rig.served.runDefinition(run, nil, model.Actor{})
				requests := modelRecordRequests(rig, defineMarker)
				if len(requests) != 2 {
					t.Fatalf("word-scoped definition calls = %d, want two including the control", len(requests))
				}
				control, actual = requests[0].Text, requests[1].Text
			}
			for _, word := range []string{"visible-vocabulary-magnolia", "private-vocabulary-dogwood", "unplaced-vocabulary-spruce"} {
				if !strings.Contains(control, word) {
					t.Errorf("system control omits reader word %q", word)
				}
				if got, want := strings.Contains(actual, word), word == "visible-vocabulary-magnolia"; got != want {
					t.Errorf("background %s input contains reader word %q = %t, want %t", path, word, got, want)
				}
			}
		})
	}
}

// TestADefinitionIsMadeWithTheEarlierWordsOfItsOwnProject: everybody who sees the project may read the stored meaning, so
// once something is hidden from anyone, the model does not get the words that the person asked about elsewhere.
func TestADefinitionIsMadeWithTheEarlierWordsOfItsOwnProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		restrict func(t *testing.T, rig *rewriteRig)
		holds    bool
	}{
		{"everything is public", func(*testing.T, *rewriteRig) {}, true},
		{"the other project is private", func(t *testing.T, rig *rewriteRig) {
			makeProjectPrivateTo(t, rig.database, rig.served.deps.Events, "VAULT", "alice")
		}, false},
		{"the other project is being made private", func(t *testing.T, rig *rewriteRig) {
			seedExec(t, rig.database, "begin to make the other project private", `insert into project_privacy_preparations
				(project_key, revision, state, asked_by, asked_at) values ('VAULT', 1, 'preparing', 'alice', now())`)
		}, false},
		{"a limited member sees one of the two", func(t *testing.T, rig *rewriteRig) {
			seedMember(t, rig.database, rig.served.deps, "carol", "restricted", "RWD")
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRewriteRig(t, nil)
			elsewhere := rig.askAt("/api/v1/issues/"+createInteractionIssue(t, rig.handler, "VAULT", "Another project", "A spec.\n").Key+"/asks", nil)
			here := rig.ask(rewriteQuestion)
			row.restrict(t, rig)
			rig.define("alice", map[string]any{"ask_id": elsewhere, "words": []string{"store"}})
			rig.define("alice", map[string]any{"ask_id": here, "words": []string{"node"}})
			rig.define("alice", map[string]any{"ask_id": here, "words": []string{"lane"}})
			requests := modelRecordRequests(rig, defineMarker)
			if len(requests) != 3 {
				t.Fatalf("three Defines made %d model calls, want 3", len(requests))
			}
			if !strings.Contains(requests[2].Text, "- node") {
				t.Errorf("the model lacks the word asked about before in the same project:\n%s", requests[2].Text)
			}
			if got := strings.Contains(requests[2].Text, "- store"); got != row.holds {
				t.Errorf("the model gets the word asked about in another project = %t, want %t:\n%s", got, row.holds, requests[2].Text)
			}
		})
	}
}

func TestModelRecordRecoveredDocumentUsesItsSubjectProject(t *testing.T) {
	t.Parallel()
	rig, _ := modelRecordRig(t, true)
	document := rig.primaryDocument()
	var original, canonical *string
	if err := rig.database.Pool.QueryRow(t.Context(), `select project_key, subject_project from artifacts where id = $1`, document).
		Scan(&original, &canonical); err != nil {
		t.Fatal(err)
	}
	if original == nil || *original != "RWD" || canonical == nil || *canonical != "RWD" {
		t.Fatalf("issue document's raw and canonical projects = %v, %v, want RWD for both", original, canonical)
	}
	seedExec(t, rig.database, "the document reader's project vocabulary", `insert into word_questions
		(source, text_key, person, project, written_at, day, verdict, words, model, state, attempts)
		values ('define', $1, 'alice', 'RWD', now() - interval '1 minute', current_date,
			'asks_word_meaning', '{canonical-document-vocabulary-elm}', 'model', 'done', 1)`, "define:"+uuid.NewString())
	run := definitionRun{id: uuid.NewString(), person: "alice", project: "RWD", attempt: 1,
		started: time.Now(), words: []string{"store"}, input: defineInput{Document: document},
		model: rig.served.deps.RewriteDefine.config.Model}
	seedExec(t, rig.database, "the stopped document definition", `insert into definitions
		(id, person, artifact_id, project, words, started_at, heartbeat_at, attempts)
		values ($1, $2, $3, $4, $5, $6, now(), 1)`, run.id, run.person, document, run.project, run.words, run.started)
	rig.served.runDefinition(run, nil, model.Actor{})
	requests := modelRecordRequests(rig, defineMarker)
	if len(requests) != 1 {
		t.Fatalf("recovered issue document made %d model calls, want one", len(requests))
	}
	if !strings.Contains(requests[0].Text, "canonical-document-vocabulary-elm") ||
		!strings.Contains(requests[0].Text, "The store holds the held texts.") {
		t.Errorf("recovered document input lost its canonical project's document or vocabulary:\n%s", requests[0].Text)
	}
}
