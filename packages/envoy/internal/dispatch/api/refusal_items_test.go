package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	quotedSession      = "session-that-refusals-quote"
	quotedSessionTitle = "Title that a refusal quotes"
)

func withheldAnswer(code string) string {
	return `{"code":"` + code + `","error":"this saved refusal cannot be shown because something that it names is not readable now; ` +
		`send the request under a new Idempotency-Key"}`
}

func quotedSessionToken(rig *privateProjectRig) string {
	const token = "a-token-of-the-quoted-session"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = quotedSession, []string{privateTestProject}
	rig.broker.Says(token, answer)
	return token
}

func writeAsQuotedSession(t *testing.T, rig *privateProjectRig, token, path string) string {
	t.Helper()
	return createdID(t, rig.send(t, token, http.MethodPost, path, map[string]any{
		"body": "Words of the quoted session.", "actor": model.Actor{Kind: "session", ID: quotedSession},
	}))
}

func proposeClaim(t *testing.T, rig *privateProjectRig, person, issue string) (string, *goingplan.Plan) {
	t.Helper()
	created := rig.serve(withPerson(brokerRequest(t, http.MethodPost, commandBarRuns, goingRunInput{Words: "Claim the quoted issue"}, "", ""), person))
	requireTaken(t, "create the run", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	ctx := store.WithSystemWork(t.Context())
	claim, err := goingrun.Claim(ctx, rig.database.Pool, "refusal-items", 1)
	if err != nil || claim == nil || claim.ID != id {
		t.Fatalf("claim = %+v, %v; want %s", claim, err, id)
	}
	arguments, err := json.Marshal(map[string]string{"issue": issue})
	if err != nil {
		t.Fatal(err)
	}
	server := directServer(rig.deps)
	proposal := agentwire.PlanProposal{Summary: "Claim the quoted issue", Changes: []agentwire.PlanChange{{Tool: "dispatch_claim", Arguments: arguments}}}
	var plan *goingplan.Plan
	err = goingrun.WithLeasedPlan(ctx, rig.database.Pool, id, claim.LeaseToken, func(tx pgx.Tx) (int, error) {
		backend, err := server.goingPlanBackend(ctx, tx, model.BrowserActor(person))
		if err != nil {
			return 0, err
		}
		plan, _, err = goingplan.KeepPlan(ctx, tx, id, person, 1, proposal, func() (goingplan.Plan, error) {
			return goingplan.Build(ctx, claim.Run, proposal, backend)
		})
		if err != nil {
			return 0, err
		}
		return plan.Number, keepGoingPlanProtection(ctx, tx, id, plan.Number, backend.protection)
	}, func(pgx.Tx) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	return commandBarRuns + "/" + id, plan
}

type contendedDocs struct {
	docs.API
	artifact string
	contend  func()
}

func (d contendedDocs) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (docs.EditOutcome, error) {
	outcome, err := d.API.ApplyOps(ctx, artifactID, ops, actor, precondition)
	if err == nil && artifactID == d.artifact {
		d.contend()
	}
	return outcome, err
}

func contendedDocument(t *testing.T, rig *privateProjectRig, issue, token, paragraph string) string {
	t.Helper()
	document := uploadDocument(t, rig.handler, issue, "contended.md", "Stays.\n\n"+paragraph+"\n").Artifact.ID
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	openRigRoom(t, server, document, presentingAt(t, rig.caller, document, token), "the quoted session")
	browser := openRigRoom(t, server, document, http.Header{"X-Dispatch-User": {brokerTestPerson}}, "the person in the browser")
	person := &syncedPeer{conn: browser, doc: browser.Doc}
	person.barrier(t)
	documents := rig.served.deps.Docs
	rig.served.deps.Docs = contendedDocs{API: documents, artifact: document, contend: func() {
		person.edit(t, func(tree *pmdoc.Node) error {
			tree.Children = tree.Children[:len(tree.Children)-1]
			return nil
		})
		testwait.Until(t, "the room to hold the person's deletion (its text)", func() (string, bool) {
			text, err := documents.Text(store.WithSystemWork(t.Context()), document)
			if err != nil {
				t.Fatalf("read the room of the contended document: %v", err)
			}
			return text, text == "Stays.\n"
		})
	}}
	return document
}

func TestAKeptRefusalIsWithheldOnceAnItemItQuotesIsHidden(t *testing.T) {
	t.Parallel()
	const caller, otherProject = "bob", "OTHER"
	listener, _ := newBroadcastListener(t, fmt.Sprintf(`[{"session_id":%q,"title":%q,"capabilities":["aside"]}]`, quotedSession, quotedSessionTitle))
	stand := modeltest.New(t, modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t)}})
	root := privateTestProject + "-1"
	rig := newPrivateProjectRig(t, testServerOptions{
		envoyURL: listener.URL, files: filestest.NewMemory(), testHooks: true, specRoots: root, documentSocket: true,
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	seedMember(t, rig.database, rig.deps, caller, "full", "")
	requireTaken(t, "create the other project", rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": otherProject, "name": otherProject}), http.StatusCreated)
	if first := rig.issue(t, privateTestProject, "Root of the specs", nil); first != root {
		t.Fatalf("the first issue is %s, and the server's spec root is %s", first, root)
	}
	open := rig.issue(t, brokerTestProject, "Stays readable", nil)
	at := "/api/v1/issues/" + open
	seedBroadcastSession(t, rig, quotedSession, privateTestProject)

	checked := rig.issue(t, privateTestProject, "Holds the check", nil)
	uploadDocument(t, rig.handler, "/api/v1/issues/"+checked, "verification.md", ":::check{#k7 "+ciCheckKept+"}\nThe suite passes.\n:::\n")
	below := rig.issue(t, brokerTestProject, "Records on the check above it", map[string]any{"parent": checked})

	terms := uploadFormDocument(t, rig.handler, root, "terms.md", termsMd(termLine("gale", "A strong wind.")))
	approveFormDocument(t, rig.handler, terms.ID)
	again := createdIssue(t, "file an issue that defines gale again", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": brokerTestProject, "title": "Defines gale again", "parent": root, "force": true,
		"spec": specWithTerms(termLine("gale", "A light wind.")),
	})).PrimaryArtifactID
	awaitSettled(t, rig.database, again)

	handbook := createProjectDocument(t, rig.handler, privateTestProject, "handbook.md", ":::callout{#n1 kind=\"note\" title=\"\"}\nA note.\n:::\n")
	ask := rig.openAsk(t, checked)

	claimed := rig.issue(t, privateTestProject, "Closes before its claim is approved", nil)
	run, plan := proposeClaim(t, rig, caller, claimed)
	closeIssue(t, rig.handler, claimed)

	token := quotedSessionToken(rig)
	comment := writeAsQuotedSession(t, rig, token, at+"/comments")
	deleted := uploadDocument(t, rig.handler, at, "gone.md", "# Gone\n").Artifact.ID
	writeDeleteMark(t, rig.handler, deleted, "mark")
	seedExec(t, rig.database, "a session of the private project as the deleter", `
		update artifact_deletions set deleted_by = jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text)
		where artifact_id = $1::uuid`, deleted, quotedSession, privateTestProject)
	seedExec(t, rig.database, "the session's standing file", `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'standing-png', 'standing.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))`, quotedSession)

	const lostParagraph = "Alpha paragraph."
	contended := contendedDocument(t, rig, at, token, lostParagraph)

	to := func(handler http.Handler, method, path string, body any) func(string) *httptest.ResponseRecorder {
		return func(key string) *httptest.ResponseRecorder {
			return keyedRequest(t, handler, method, path, body, caller, key)
		}
	}
	upload := func(key string) *httptest.ResponseRecorder {
		body, contentType, err := apitest.MultipartUpload(map[string]string{"name": "standing.png"}, "standing.png", "text/plain", []byte("Words, not pixels."))
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v2/agents/"+quotedSession+"/artifacts", body)
		request.Header.Set("Content-Type", contentType)
		request.Header.Set("X-Dispatch-User", caller)
		request.Header.Set("Idempotency-Key", key)
		return rig.serve(request)
	}
	rows := []struct {
		name, code, quotes string
		send               func(key string) *httptest.ResponseRecorder
	}{
		{"broadcast", "BROADCAST_EMPTY", quotedSessionTitle, to(rig.handler, http.MethodPost, "/api/v2/broadcasts",
			map[string]any{"body": "Report status.", "delivery": "steer", "session_ids": []string{quotedSession}})},
		{"result", "CHECK_PROVED_BY_CI", fmt.Sprintf("uses CI job %q", ciCheckRun), to(rig.handler, http.MethodPost, "/api/v1/issues/"+below+"/results",
			resultBody("k7", "pass", newHeadCommit, nil))},
		{"result_carry", "CHECK_PROVED_BY_CI", fmt.Sprintf("names CI job %q", ciCheckRun), to(rig.handler, http.MethodPost, "/api/v2/issues/"+below+"/result-carries",
			map[string]any{"check": "k7", "commit": formerB, "carried_from": formerA, "reason": "merge of main only"})},
		{"spec_term", "SPEC_FORM", "terms.md version 1 of " + root, to(rig.handler, http.MethodPost, "/api/v1/artifacts/"+again+"/approval-requests",
			map[string]any{})},
		{"definition_of_a_document", "VERSION_NOT_FOUND", "the document has no version 99", to(rig.handler, http.MethodPost, "/api/v2/definitions",
			map[string]any{"document": handbook.ID, "version": 99, "words": []string{"note"}})},
		{"definition_of_an_ask", "DEFINITION_INPUT", "is no decision block", to(rig.handler, http.MethodPost, "/api/v2/definitions",
			map[string]any{"ask_id": ask, "version": 1, "words": []string{"note"}})},
		{"plan_review", "GOING_PLAN_REVIEW_INPUT", "a closed issue cannot be claimed", to(rig.handler, http.MethodPut, run+"/plan-review",
			map[string]any{"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []map[string]any{{"row": 0, "tick": true}}})},
		{"block_pointer", "INVALID_MARKDOWN", `a "callout" block`, to(rig.handler, http.MethodPost, at+"/artifacts",
			map[string]any{"name": "pointers.md", "content": ":::check{#k1 serves=\"dispatch://" + privateTestProject + "/artifact/" + handbook.Slug + "#b-n1\"}\nIt holds.\n:::\n"})},
		{"comment_author", "NOT_AUTHOR", quotedSession, to(rig.handler, http.MethodPatch, "/api/v1/comments/"+comment,
			map[string]any{"body": "Other words."})},
		{"document_deleter", "ARTIFACT_DELETED", quotedSession, to(rig.handler, http.MethodPost, "/api/v1/artifacts/"+deleted+"/edits",
			map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "More."}}})},
		{"edit_participant", "EDIT_LOST_TO_CONCURRENT_CHANGE", quotedSession, to(rig.handler, http.MethodPost, "/api/v1/artifacts/"+contended+"/edits",
			map[string]any{"ops": []map[string]any{{"op": "replace", "find": lostParagraph, "with": "Alpha paragraph edited."}}})},
		{"conversation_upload", "ARTIFACT_KIND_MISMATCH", "whose kind is image", upload},
	}
	first := make([]*httptest.ResponseRecorder, len(rows))
	for index, row := range rows {
		first[index] = row.send("quoting-" + row.name)
		if code, message := refusalOf(t, first[index]); code != row.code || replayed(first[index]) || !strings.Contains(message, row.quotes) {
			t.Fatalf("%s: the first write answered %d %s, want %s that quotes %q", row.name, first[index].Code, first[index].Body, row.code, row.quotes)
		}
	}
	requireFirstAnswers := func(when string) {
		t.Helper()
		for index, row := range rows {
			t.Run(when+"/"+row.name, func(t *testing.T) {
				repeat := row.send("quoting-" + row.name)
				if repeat.Code != first[index].Code || !replayed(repeat) || repeat.Body.String() != first[index].Body.String() {
					t.Errorf("the repeat answered %d, replayed=%t, %s; want the first answer %d %s",
						repeat.Code, replayed(repeat), repeat.Body, first[index].Code, first[index].Body)
				}
			})
		}
	}
	requireFirstAnswers("nothing_private")
	accessWrite(t, rig.database, "make a project that no refusal quotes private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: brokerTestPerson}
		if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, otherProject, brokerTestPerson, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, otherProject, model.ProjectPrivate, by, noWaitRestriction)
		return err
	})
	requireFirstAnswers("readable")
	rig.makePrivate(t)
	for index, row := range rows {
		t.Run("hidden/"+row.name, func(t *testing.T) {
			repeat := row.send("quoting-" + row.name)
			if want := withheldAnswer(row.code); repeat.Code != first[index].Code || !replayed(repeat) || repeat.Body.String() != want {
				t.Errorf("the repeat answered %d, replayed=%t, %s; want %d %s", repeat.Code, replayed(repeat), repeat.Body, first[index].Code, want)
			}
		})
	}
}

// An approved version has a row for as long as its document has one, so the test deletes the row.
func TestTheRefusalOfAGoneApprovedVersionTellsNothingOfAHiddenDocument(t *testing.T) {
	t.Parallel()
	const caller = "bob"
	const spec = "# The Spec\n\nThe design of the written account.\n"
	documents := []struct {
		root, name, refusal, judged string
		first                       *httptest.ResponseRecorder
	}{
		{root: privateTestProject + "-1", name: "terms.md", refusal: "terms.md has no version 2"},
		{root: privateTestProject + "-2", name: "spec.md", refusal: "spec.md has no version 1"},
	}
	rig := newPrivateProjectRig(t, testServerOptions{testHooks: true, specRoots: documents[0].root + "," + documents[1].root})
	seedMember(t, rig.database, rig.deps, caller, "full", "")
	file := func(project string, fields map[string]any) model.Issue {
		t.Helper()
		body := map[string]any{"project": project, "title": "An issue of " + project, "force": true, "spec": spec}
		for name, value := range fields {
			body[name] = value
		}
		issue := createdIssue(t, "file an issue of "+project, rig.asPerson(t, http.MethodPost, "/api/v1/issues", body))
		awaitSettled(t, rig.database, issue.PrimaryArtifactID)
		return issue
	}
	request := func(judged, login, key string) *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+judged+"/approval-requests", map[string]any{}, login, key)
	}
	requireNamed := func(answer *httptest.ResponseRecorder, login, refusal string) {
		t.Helper()
		if code, message := refusalOf(t, answer); answer.Code != http.StatusNotFound || code != "VERSION_NOT_FOUND" || message != refusal || replayed(answer) {
			t.Fatalf("%s's request answered %d %s, want 404 VERSION_NOT_FOUND %q", login, answer.Code, answer.Body, refusal)
		}
	}
	for index := range documents {
		document := &documents[index]
		root := file(privateTestProject, nil)
		if root.Key != document.root {
			t.Fatalf("issue %d of %s is %s, and the server's spec root is %s", index+1, privateTestProject, root.Key, document.root)
		}
		var approved string
		if document.name == "terms.md" {
			uploadFormDocument(t, rig.handler, root.Key, document.name, termsMd(termLine("gale", "A strong wind.")))
			approved = uploadFormDocument(t, rig.handler, root.Key, document.name, termsMd(termLine("gale", "A very strong wind."))).ID
		} else {
			approved = file(privateTestProject, map[string]any{"parent": root.Key}).PrimaryArtifactID
		}
		approveFormDocument(t, rig.handler, approved)
		document.judged = file(brokerTestProject, map[string]any{"parent": root.Key}).PrimaryArtifactID
		seedExec(t, rig.database, "the approved version is gone", `
			delete from artifact_versions where artifact_id = $1::uuid and number = (select max(number) from artifact_versions where artifact_id = $1::uuid)`, approved)
		document.first = request(document.judged, caller, "named-"+document.name)
		requireNamed(document.first, caller, document.refusal)
	}
	rig.makePrivate(t)
	var withheld string
	for _, document := range documents {
		requireNamed(request(document.judged, brokerTestPerson, "seen-"+document.name), brokerTestPerson, document.refusal)

		answer := request(document.judged, caller, "hidden-"+document.name)
		if code, _ := refusalOf(t, answer); answer.Code != document.first.Code || code != "VERSION_NOT_FOUND" || replayed(answer) {
			t.Fatalf("the request beside a hidden %s answered %d %s, want 404 VERSION_NOT_FOUND", document.name, answer.Code, answer.Body)
		}
		body := answer.Body.String()
		for _, told := range []string{document.name, document.root, document.refusal} {
			if strings.Contains(body, told) {
				t.Errorf("the refusal tells %q of a document that %s may not read: %s", told, caller, body)
			}
		}
		if withheld == "" {
			withheld = body
		}
		if body != withheld {
			t.Errorf("the refusal beside a hidden %s is %s, want the bytes of the other hidden document's, %s", document.name, body, withheld)
		}
		if repeat := request(document.judged, caller, "hidden-"+document.name); repeat.Code != answer.Code || !replayed(repeat) || repeat.Body.String() != body {
			t.Errorf("the repeat beside a hidden %s answered %d, replayed=%t, %s; want the first answer %s", document.name, repeat.Code, replayed(repeat), repeat.Body, body)
		}
		if repeat := request(document.judged, caller, "named-"+document.name); repeat.Code != document.first.Code || !replayed(repeat) ||
			repeat.Body.String() != withheldAnswer("VERSION_NOT_FOUND") {
			t.Errorf("the repeat of the refusal that named %s answered %d, replayed=%t, %s; want it withheld", document.name, repeat.Code, replayed(repeat), repeat.Body)
		}
	}
}

func TestARefusalsTextNamesAnActorAsItsAnswerShowsIt(t *testing.T) {
	t.Parallel()
	listener, _ := newBroadcastListener(t, fmt.Sprintf(`[{"session_id":%q,"title":%q}]`, quotedSession, quotedSessionTitle))
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL})
	at := "/api/v1/issues/" + rig.issue(t, brokerTestProject, "Stays readable", nil)
	token := quotedSessionToken(rig)
	requireTaken(t, "claim the issue", rig.send(t, token, http.MethodPost, at+"/claim", map[string]any{
		"actor": model.Actor{Kind: "session", ID: quotedSession},
	}), http.StatusOK)
	posts := map[string]string{
		"comment": "/api/v1/comments/" + writeAsQuotedSession(t, rig, token, at+"/comments"),
		"message": "/api/v1/messages/" + writeAsQuotedSession(t, rig, token, at+"/messages"),
	}
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	project := privateTestProject
	for _, reader := range []struct {
		login string
		sees  []string
		named string
	}{
		{brokerTestPerson, []string{brokerTestProject, privateTestProject}, quotedSession},
		{"bob", []string{brokerTestProject}, "dispatch"},
	} {
		inside := reader.named == quotedSession
		for kind, path := range posts {
			t.Run(reader.login+"/"+kind, func(t *testing.T) {
				refused := dispatchRequest(t, rig.handler, http.MethodPatch, path, map[string]any{"body": "Other words."}, reader.login)
				code, message := refusalOf(t, refused)
				if refused.Code != http.StatusForbidden || code != "NOT_AUTHOR" || !strings.Contains(message, " "+reader.named+" as its author") ||
					strings.Contains(refused.Body.String(), quotedSession) != inside {
					t.Errorf("the correction answered %d %s, want 403 NOT_AUTHOR that names %s", refused.Code, refused.Body, reader.named)
				}
			})
		}
		t.Run(reader.login+"/claim", func(t *testing.T) {
			refused := dispatchRequest(t, rig.handler, http.MethodPost, at+"/claim", map[string]any{}, reader.login)
			code, message := refusalOf(t, refused)
			if refused.Code != http.StatusConflict || code != "ISSUE_CLAIMED" || !strings.Contains(message, " "+reader.named) ||
				strings.Contains(refused.Body.String(), quotedSession) != inside || !inside && strings.Contains(refused.Body.String(), quotedSessionTitle) {
				t.Errorf("the contested claim answered %d %s, want 409 ISSUE_CLAIMED that names %s", refused.Code, refused.Body, reader.named)
			}
		})
		t.Run(reader.login+"/edit_participant", func(t *testing.T) {
			lost := &docs.ErrEditLost{Ops: []int{0}, Participants: []model.Actor{{Kind: "session", ID: quotedSession, Project: &project}}}
			request := httptest.NewRequest(http.MethodPost, at+"/edits", nil)
			request = request.WithContext(withHeldViewer(t.Context(), model.Viewer{Person: reader.login, Open: true, AnyPrivate: true, Sees: reader.sees}))
			response := httptest.NewRecorder()
			rig.served.writeHandlerError(response, request, lost)
			body := decodeBody[editLostError](t, response)
			if len(body.Participants) != 1 || body.Participants[0].ID != reader.named ||
				!strings.Contains(body.Error, body.Participants[0].Kind+":"+reader.named) || strings.Contains(response.Body.String(), quotedSession) != inside {
				t.Errorf("the lost edit answered %d %s, want the participant %s in its text and its list", response.Code, response.Body, reader.named)
			}
			if lost.Participants[0].ID != quotedSession {
				t.Error("the answer changed the error that other readers share")
			}
		})
	}
}

func TestASessionOutsideProjectRefusalIsWithheldOnceTheSessionIsHidden(t *testing.T) {
	t.Parallel()
	const (
		caller        = "bob@d.example"
		outsider      = "outsider-refusal@example.com"
		targetProject = "TARGET"
	)
	listener, _ := newBroadcastListener(t, fmt.Sprintf(`[{"session_id":%q,"title":%q,"capabilities":["steer","btw"],"last_seen":200}]`, quotedSession, quotedSessionTitle), func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("view") != listenerwire.SessionAccessView {
			return false
		}
		if strings.TrimPrefix(r.URL.Path, "/v1/registry/") != quotedSession {
			w.WriteHeader(http.StatusNotFound)
			return true
		}
		WriteJSON(w, http.StatusOK, envoybus.SessionAccessRegistration{
			SessionID:    quotedSession,
			Registration: "current-" + quotedSession,
			Credential:   &envoybus.SessionCredential{Person: outsider, Projects: []string{}, Broker: true},
		})
		return true
	})
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL})
	requireTaken(t, "create the target project", rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": targetProject, "name": targetProject}), http.StatusCreated)
	targetIssue := rig.issue(t, targetProject, "Private target issue", nil)
	accessWrite(t, rig.database, "make the target project private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: brokerTestPerson}
		if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, targetProject, brokerTestPerson, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, targetProject, model.ProjectPrivate, by, noWaitRestriction)
		return err
	})
	seedMember(t, rig.database, rig.deps, caller, "full", targetProject)
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	seedBroadcastSession(t, rig, quotedSession, privateTestProject)

	send := func(key string) *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+targetIssue,
			map[string]any{"route": "session:" + quotedSession}, caller, key)
	}
	const key = "outside-project-refusal"
	first := send(key)
	if code, message := refusalOf(t, first); first.Code != http.StatusForbidden || code != "SESSION_OUTSIDE_PROJECT" ||
		replayed(first) || !strings.Contains(message, quotedSession) {
		t.Fatalf("first refusal: status=%d replayed=%t body=%s; want 403 SESSION_OUTSIDE_PROJECT naming %q",
			first.Code, replayed(first), first.Body, quotedSession)
	}

	visibleRepeat := send(key)
	if visibleRepeat.Code != first.Code || !replayed(visibleRepeat) || visibleRepeat.Body.String() != first.Body.String() {
		t.Fatalf("repeat while session visible: status=%d replayed=%t body=%s; want %d %s",
			visibleRepeat.Code, replayed(visibleRepeat), visibleRepeat.Body, first.Code, first.Body)
	}

	rig.makePrivate(t)
	hiddenRepeat := send(key)
	want := withheldAnswer("SESSION_OUTSIDE_PROJECT")
	if hiddenRepeat.Code != http.StatusForbidden || !replayed(hiddenRepeat) || hiddenRepeat.Body.String() != want {
		t.Errorf("repeat once session hidden: status=%d replayed=%t body=%s; want 403 %s",
			hiddenRepeat.Code, replayed(hiddenRepeat), hiddenRepeat.Body, want)
	}
	if strings.Contains(hiddenRepeat.Body.String(), quotedSession) {
		t.Errorf("withheld repeat still named hidden session %q: %s", quotedSession, hiddenRepeat.Body)
	}
	var route *string
	if err := rig.database.Pool.QueryRow(t.Context(), `select route from issues where key = $1`, targetIssue).Scan(&route); err != nil {
		t.Fatal(err)
	}
	if route != nil {
		t.Errorf("refused route write persisted %q", *route)
	}
}

func TestAClaimRefusalIsWithheldOnceItsHolderSessionIsHidden(t *testing.T) {
	t.Parallel()
	rig := newHiddenClaimRig(t)
	lastSeen := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Millisecond)
	rig.listener.set(plannerSessionID, envoy.StateUnresponsive, lastSeen)
	rig.listener.set(interruptTestSession, envoy.StateLive, lastSeen)
	target := "/api/v2/issues/" + rig.key + "/claim"
	claim := func(login, key string) *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPut, target, map[string]any{}, login, key)
	}
	contend := func(login, key string) *httptest.ResponseRecorder {
		rig.listener.atLookup(func(sessionID string) {
			next := plannerSessionID
			if sessionID == plannerSessionID {
				next = interruptTestSession
			}
			if err := rig.storeClaim(t.Context(), next); err != nil {
				t.Errorf("move the claim to %s: %v", next, err)
			}
		})
		defer rig.listener.atLookup(nil)
		return claim(login, key)
	}

	rows := []struct {
		name, code, key string
		send            func(string) *httptest.ResponseRecorder
	}{
		{"issue_claimed", "ISSUE_CLAIMED", "claim-refusal-held", func(key string) *httptest.ResponseRecorder { return claim("carol@example.com", key) }},
		{"claim_contended", "CLAIM_CONTENDED", "claim-refusal-contended", func(key string) *httptest.ResponseRecorder { return contend("carol@example.com", key) }},
	}
	first := make([]*httptest.ResponseRecorder, len(rows))
	for i, row := range rows {
		first[i] = row.send(row.key)
		if code, message := refusalOf(t, first[i]); first[i].Code != http.StatusConflict || code != row.code || replayed(first[i]) ||
			(!strings.Contains(message, plannerSessionID) && !strings.Contains(message, interruptTestSession)) {
			t.Fatalf("%s first refusal: %d %s, want 409 %s naming holder", row.name, first[i].Code, first[i].Body, row.code)
		}
	}
	aliceClaim := claim("alice", "claim-refusal-alice")
	if code, _ := refusalOf(t, aliceClaim); aliceClaim.Code != http.StatusConflict || code != "ISSUE_CLAIMED" || replayed(aliceClaim) {
		t.Fatalf("alice first refusal: %d %s", aliceClaim.Code, aliceClaim.Body)
	}

	for i, row := range rows {
		t.Run("nothing_private/"+row.name, func(t *testing.T) {
			repeat := row.send(row.key)
			if repeat.Code != http.StatusConflict || !replayed(repeat) || repeat.Body.String() != first[i].Body.String() {
				t.Errorf("repeat answered %d replayed=%t %s; want %s", repeat.Code, replayed(repeat), repeat.Body, first[i].Body)
			}
		})
	}

	makeMessageProjectPrivate(t, rig.deps)
	aliceRepeat := claim("alice", "claim-refusal-alice")
	if aliceRepeat.Code != http.StatusConflict || !replayed(aliceRepeat) || aliceRepeat.Body.String() != aliceClaim.Body.String() {
		t.Errorf("visible holder repeat answered %d replayed=%t %s; want %s", aliceRepeat.Code, replayed(aliceRepeat), aliceRepeat.Body, aliceClaim.Body)
	}
	for _, row := range rows {
		t.Run("hidden/"+row.name, func(t *testing.T) {
			repeat := row.send(row.key)
			want := withheldAnswer(row.code)
			if repeat.Code != http.StatusConflict || !replayed(repeat) || repeat.Body.String() != want {
				t.Errorf("hidden holder repeat answered %d replayed=%t %s; want 409 %s", repeat.Code, replayed(repeat), repeat.Body, want)
			}
			for _, leaked := range []string{plannerSessionID, interruptTestSession, liveClaimTitle, storedClaimTitle, lastSeen.Format("2006-01-02T15:04:05")} {
				if strings.Contains(repeat.Body.String(), leaked) {
					t.Errorf("withheld claim refusal leaked %q: %s", leaked, repeat.Body)
				}
			}
		})
	}
}
