// private_project_document_removal_test.go holds the removal of a document, its restore and the
// read of its text by its id to the rule the document check holds every route whose path names a
// document to (withinSeenDocument): a caller who does not read a private project is answered for
// each of its documents exactly as for a document that does not exist, every refusal the handler
// makes before it reads the document among them. Each state a document of that project could
// otherwise be told apart by is a case: the removal of an untouched document of an open issue,
// which takes it (204), of a document written in (409 ARTIFACT_NOT_UNTOUCHED), of a closed issue's
// document (409 ISSUE_CLOSED), of a project's document (400 ARTIFACT_PROJECT_DOCUMENT) and of a
// document an earlier build marked deleted (204, nothing changed); the restore of each, 409
// RESTORE_NOT_AVAILABLE; and the read of each one's text by its id. The rig and the callers are
// private_project_documents_test.go's.
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// hiddenDocumentCase is one request of a route to one document of the private project: the route
// as the table names it, what the document is, its id, whether the path writes the id short, and
// what the project's owner is answered for that request, its status and, for a refusal, its code.
type hiddenDocumentCase struct {
	route, state, document string
	short                  bool
	status                 int
	code                   apicode.Code
}

// spelled is the id as the case writes it in the path: whole, or short (shortDocumentID).
func (c hiddenDocumentCase) spelled(id string) string {
	if c.short {
		return shortDocumentID(id)
	}
	return id
}

// path is the case's route with id, spelled as the case spells it, in its {id}.
func (c hiddenDocumentCase) path(id string) string {
	_, pattern, _ := strings.Cut(c.route, " ")
	return strings.Replace(pattern, "{id}", c.spelled(id), 1)
}

// name names the case in a failure.
func (c hiddenDocumentCase) name() string {
	spelling := "whole"
	if c.short {
		spelling = "short"
	}
	return c.route + " of " + c.state + ", the id written " + spelling
}

// shortDocumentID is id written short: all of it but its last four digits, a prefix the prefix
// layer resolves (resolveIDPrefixes) and that no other id the test's database holds starts with.
func shortDocumentID(id string) string {
	return id[:32]
}

// tableRoute is the row of the table that name ("<method> <pattern>") names.
func tableRoute(t *testing.T, name string) apiRoute {
	t.Helper()
	for _, route := range (&server{}).routes() {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("the table holds no route %s", name)
	return apiRoute{}
}

// TestARemovalRestoreOrTextReadOfAPrivateProjectsDocumentAnswersAsAMissingOne: the removal of a
// document at both versions, its restore at both versions and the read of its text by its id answer
// each credential that does not read the private project - the unlisted person at a browser and by
// a personal token, a request with no credential (deniedCallers), an agent's broker token that
// names another project, the unlisted person's broker token that names the private project, the
// deployment's shared session token naming a session and naming no writer, and the unlisted
// person's person-scoped broker token with its session parameter or its body's actor naming a
// session it did not prove (credentialCallers) - for each of the project's
// documents exactly as for an id no document has: the status, every byte of the body and every
// header, Content-Type and Vary among them, once the missing id, its short spelling and the
// Idempotency-Key are read as the hidden ones (answerDifferences). Each request names the document
// by its whole id and by a short one. A refusal the handler makes before it reads any document is
// that same answer for the hidden document and the missing one, and is the refusal the caller
// names (documentCaller.refuses): 403 OAUTH_SCOPE_REQUIRED for every removal by a credential
// without the person scope, 400 ACTOR_KIND for a restore by the shared token naming no writer,
// and 403 ACTOR_SESSION_MISMATCH for a removal whose session parameter, and a restore whose body's
// actor, names a session other than the one the person-scoped token proved; the scope gate's
// refusal for a short id too, where the others come after the prefix layer's 404 of a short id no
// document the caller reads starts with. A short id the private
// handbook shares with a public twin names the twin alone: each of the routes and the read of the
// document by that short id answer every credential exactly as the same request by the twin's
// whole id, naming nothing of the private project's, while the owner's read by it is 409
// ID_AMBIGUOUS listing both. None of the requests changes a document: its row, its mark, the
// versions, the stored updates and the events stay as they were. The control is the project's
// owner, who sends each request as the unlisted person's browser sends it and is answered what
// the case says - the removal, a refusal of its own or the text - never the answer of a missing
// document.
func TestARemovalRestoreOrTextReadOfAPrivateProjectsDocumentAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	open := rig.issue(t, privateTestProject, "The documents a removal names", nil)
	closing := rig.issue(t, privateTestProject, "A closed issue's documents", nil)
	written := uploadDocument(t, rig.handler, "/api/v1/issues/"+open, "Written notes", "# Written\n\nWritten in.\n").Artifact
	untouched := emptyDocument(t, rig.handler, open, "Untouched notes")
	closed := emptyDocument(t, rig.handler, closing, "Closed notes")
	closeIssue(t, rig.handler, closing)
	marked := emptyDocument(t, rig.handler, open, "Marked notes")
	markDeleted(t, rig.database, marked.ID, 1)
	documents := []string{written.ID, untouched.ID, closed.ID, marked.ID, rig.private.document}

	var cases []hiddenDocumentCase
	for _, route := range []string{"DELETE /api/v1/artifacts/{id}", "DELETE /api/v2/artifacts/{id}"} {
		for _, short := range []bool{false, true} {
			// The owner's removal takes an untouched document, so each removal of one has its own.
			removed := emptyDocument(t, rig.handler, open, "Untouched notes "+strconv.Itoa(len(cases)))
			documents = append(documents, removed.ID)
			cases = append(cases,
				hiddenDocumentCase{route, "an untouched document of an open issue", removed.ID, short, http.StatusNoContent, apicode.Code{}},
				hiddenDocumentCase{route, "a document written in", written.ID, short, http.StatusConflict, apicode.ArtifactNotUntouched},
				hiddenDocumentCase{route, "a closed issue's document", closed.ID, short, http.StatusConflict, apicode.IssueClosed},
				hiddenDocumentCase{route, "a project's document", rig.private.document, short, http.StatusBadRequest, apicode.ArtifactProjectDocument},
				hiddenDocumentCase{route, "a document an earlier build marked deleted", marked.ID, short, http.StatusNoContent, apicode.Code{}})
		}
	}
	for _, route := range []string{"POST /api/v1/artifacts/{id}/restores", "POST /api/v2/artifacts/{id}/restores"} {
		for _, short := range []bool{false, true} {
			cases = append(cases,
				hiddenDocumentCase{route, "a document written in", written.ID, short, http.StatusConflict, apicode.RestoreNotAvailable},
				hiddenDocumentCase{route, "an untouched document of an open issue", untouched.ID, short, http.StatusConflict, apicode.RestoreNotAvailable},
				hiddenDocumentCase{route, "a closed issue's document", closed.ID, short, http.StatusConflict, apicode.RestoreNotAvailable},
				hiddenDocumentCase{route, "a project's document", rig.private.document, short, http.StatusConflict, apicode.RestoreNotAvailable},
				hiddenDocumentCase{route, "a document an earlier build marked deleted", marked.ID, short, http.StatusConflict, apicode.RestoreNotAvailable})
		}
	}
	for _, short := range []bool{false, true} {
		const route = "GET /api/v1/artifacts/{id}/text"
		cases = append(cases,
			hiddenDocumentCase{route, "a document written in", written.ID, short, http.StatusOK, apicode.Code{}},
			hiddenDocumentCase{route, "an untouched document of an open issue", untouched.ID, short, http.StatusOK, apicode.Code{}},
			hiddenDocumentCase{route, "a closed issue's document", closed.ID, short, http.StatusOK, apicode.Code{}},
			hiddenDocumentCase{route, "a project's document", rig.private.document, short, http.StatusOK, apicode.Code{}},
			hiddenDocumentCase{route, "a document an earlier build marked deleted", marked.ID, short, http.StatusGone, apicode.ArtifactDeleted})
	}

	callers := append(rig.deniedCallers(t), rig.credentialCallers(t)...)
	owner := documentCaller{name: "the project's owner", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", brokerTestPerson) }}
	// keyOf is key where the caller's request of route carries an Idempotency-Key: a keyed write by
	// a credential, and not a request with no credential, which the keyed layer would refuse for
	// want of a caller before anything else.
	keyOf := func(caller documentCaller, route apiRoute, key string) string {
		if caller.anonymous || !keyedMethod(route) {
			return ""
		}
		return key
	}
	// beforeShortIDs is whether a refusal the caller names stands before the prefix layer, which
	// resolves a short id (resolveIDPrefixes): the scope gate does (routeLayers), so it refuses a
	// short id before it is resolved, and a short id no document the caller reads starts with is
	// its 404 first for every refusal the handler makes.
	beforeShortIDs := func(code apicode.Code) bool { return code == apicode.OAuthScopeRequired }
	// beforeTheGate is whether that refusal stands before the sight gate too, which holds each of
	// these routes on the document's row (sightPath) and answers a document its caller does not
	// read as it answers a missing one before any handler (holdToSight): the scope gate does, and
	// every refusal the handler or its decoder makes, of the actor or the session, stands behind it.
	beforeTheGate := beforeShortIDs
	for _, caller := range callers {
		if caller.anonymous {
			continue
		}
		// Each credential reads the public project's document and not the private one's, so
		// what follows is a caller that does not read the private project.
		if shown := rig.answer(caller, http.MethodGet, "/api/v1/artifacts/"+rig.public.document, "", ""); shown.Code != http.StatusOK {
			t.Fatalf("%s's read of the public project's document: status=%d body=%s, want 200", caller.name, shown.Code, shown.Body.String())
		}
		if hidden := rig.answer(caller, http.MethodGet, "/api/v1/artifacts/"+rig.private.document, "", ""); hidden.Code != http.StatusNotFound {
			t.Fatalf("%s's read of the private project's document: status=%d body=%s, want 404", caller.name, hidden.Code, hidden.Body.String())
		}
	}

	// A short id the private project's handbook shares with a document every caller here reads -
	// a copy of the public project's handbook whose id starts with the same eight digits - names
	// that twin alone for each of them: each request written with the short id answers exactly
	// as the same request written with the twin's whole id, and nothing of the private project's.
	prefix := rig.private.document[:8]
	twin := prefix + "-0000-4000-8000-000000000001"
	seedExec(t, rig.database, "a public document whose id starts as the private handbook's does", `
		insert into artifacts
		select (jsonb_populate_record(null::artifacts, to_jsonb(a) || jsonb_build_object(
			'id', $2::text, 'slug', 'twin-md', 'name', 'twin.md', 'ref_key', a.project_key || '/twin-md'))).*
		from artifacts a where a.id = $1::uuid`, rig.public.document, twin)
	seedExec(t, rig.database, "the twin's versions", `
		insert into artifact_versions
		select (jsonb_populate_record(null::artifact_versions, to_jsonb(v) || jsonb_build_object(
			'id', gen_random_uuid(), 'artifact_id', $2::text))).*
		from artifact_versions v where v.artifact_id = $1::uuid`, rig.public.document, twin)

	// Everything a request could change of the documents, read whole: their rows, their nodes'
	// state, their marks, and the database's versions, stored updates and events, counted.
	state := func() string {
		var read string
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select concat_ws(E'\n',
				(select string_agg(to_jsonb(a)::text, ',' order by a.id) from artifacts a where a.id = any($1::uuid[])),
				(select string_agg(n.id || ':' || n.state, ',' order by n.id) from graph_nodes n
				 where n.kind = 'artifact' and n.id in (select ref_key from artifacts where id = any($1::uuid[]))),
				(select string_agg(to_jsonb(d)::text, ',' order by d.artifact_id) from artifact_deletions d where d.artifact_id = any($1::uuid[])),
				(select string_agg(i.key || ' ' || i.status || ' ' || i.last_seq, ',' order by i.key) from issues i where i.key = any($2)),
				(select count(*)::text from artifact_versions),
				(select count(*)::text from doc_updates),
				(select count(*)::text from events))
		`, documents, []string{open, closing}).Scan(&read); err != nil {
			t.Fatalf("read what a request could change of the documents: %v", err)
		}
		return read
	}
	before := state()

	compared := 0
	for _, c := range cases {
		route := tableRoute(t, c.route)
		for index, caller := range callers {
			hiddenKey := keyOf(caller, route, "hidden-"+strconv.Itoa(compared)+"-"+strconv.Itoa(index))
			missingKey := keyOf(caller, route, "absent-"+strconv.Itoa(compared)+"-"+strconv.Itoa(index))
			hidden := rig.answer(caller, route.Method, c.path(c.document), "", hiddenKey)
			missing := rig.answer(caller, route.Method, c.path(missingDocument), "", missingKey)
			compared++
			as := strings.NewReplacer(missingDocument, c.document, shortDocumentID(missingDocument), shortDocumentID(c.document), missingKey, hiddenKey)
			if missingKey == "" {
				as = strings.NewReplacer(missingDocument, c.document, shortDocumentID(missingDocument), shortDocumentID(c.document))
			}
			if differences := answerDifferences(hidden, missing, as); len(differences) > 0 {
				t.Errorf("%s, %s: the private project's document %s", c.name(), caller.name, strings.Join(differences, "; "))
			}
			if code, refused := caller.refuses[c.route]; refused && (!c.short || beforeShortIDs(code)) && (route.Sight != sightPath || beforeTheGate(code)) {
				if fault := refusalFault(t, route, hidden, code); fault != "" {
					t.Errorf("%s, %s: %s", c.name(), caller.name, fault)
				}
			}
		}
	}

	for _, name := range []string{
		"GET /api/v1/artifacts/{id}", "GET /api/v1/artifacts/{id}/text", "DELETE /api/v1/artifacts/{id}", "DELETE /api/v2/artifacts/{id}",
		"POST /api/v1/artifacts/{id}/restores", "POST /api/v2/artifacts/{id}/restores",
	} {
		route := tableRoute(t, name)
		for index, caller := range callers {
			// A request with no credential is refused before any id is read, the short one or the
			// twin's (TestAPrivateProjectsDocumentAnswersAsAMissingOne holds it to that).
			if caller.anonymous {
				continue
			}
			shortKey := keyOf(caller, route, "twin-short-"+strconv.Itoa(compared)+"-"+strconv.Itoa(index))
			otherKey := keyOf(caller, route, "twin-other-"+strconv.Itoa(compared)+"-"+strconv.Itoa(index))
			short := rig.answer(caller, route.Method, strings.Replace(route.Pattern, "{id}", prefix, 1), "", shortKey)
			// The twin's own answer is the one its whole id gets, but for a request the route
			// refuses the caller before the prefix layer resolves a short id (beforeShortIDs): its
			// /api/v1 Link echoes the path as written, so that answer is the one a short id nothing
			// carries gets, read with that short id as the twin's.
			other, as := twin, strings.NewReplacer(otherKey, shortKey)
			code, refused := caller.refuses[name]
			if refused && beforeShortIDs(code) {
				other, as = missingDocument[:8], strings.NewReplacer(missingDocument[:8], prefix, otherKey, shortKey)
			}
			answer := rig.answer(caller, route.Method, strings.Replace(route.Pattern, "{id}", other, 1), "", otherKey)
			compared++
			// The twin is a document each caller reads: its text and its read are answered, its
			// removal is a project document's refusal and its restore withheld, and a request the
			// route refuses the caller before it reads any id is that refusal.
			want := map[string]int{http.MethodGet: http.StatusOK, http.MethodDelete: http.StatusBadRequest, http.MethodPost: http.StatusConflict}[route.Method]
			switch {
			case refused:
				if fault := refusalFault(t, route, answer, code); fault != "" {
					t.Errorf("%s, %s: the twin's own answer: %s", name, caller.name, fault)
				}
			case answer.Code != want:
				t.Errorf("%s, %s: the twin's own answer is %d %s, want %d", name, caller.name, answer.Code, answer.Body.String(), want)
			}
			named := name + " by the short id " + prefix + ", which the private handbook shares with a public twin, " + caller.name
			if differences := answerDifferences(short, answer, as); len(differences) > 0 {
				t.Errorf("%s: %s; want the twin's own answer", named, strings.Join(differences, "; "))
			}
			if trace := privateTrace(short, rig.private.document, rig.callerOf(t, caller)); trace != "" {
				t.Errorf("%s: the answer names the private project's document: %s", named, trace)
			}
		}
	}
	if read := rig.answer(owner, http.MethodGet, "/api/v1/artifacts/"+prefix, "", ""); read.Code != http.StatusConflict ||
		!strings.Contains(read.Body.String(), rig.private.document) || !strings.Contains(read.Body.String(), twin) {
		t.Errorf("the owner's read by the short id %s: status=%d body=%s, want 409 ID_AMBIGUOUS listing the private handbook and its twin",
			prefix, read.Code, read.Body.String())
	}
	if after := state(); after != before {
		t.Errorf("the requests of the callers who do not read the project changed the documents from\n%s\nto\n%s\nwant nothing changed", before, after)
	}

	for index, c := range cases {
		route := tableRoute(t, c.route)
		answer := rig.answer(owner, route.Method, c.path(c.document), "", keyOf(owner, route, "owner-"+strconv.Itoa(index)))
		if c.code.IsZero() {
			if answer.Code != c.status {
				t.Errorf("%s, the owner: status=%d body=%s, want %d", c.name(), answer.Code, answer.Body.String(), c.status)
			}
			continue
		}
		if code, _ := refusalOf(t, answer); answer.Code != c.status || code != c.code.V1Name() {
			t.Errorf("%s, the owner: status=%d body=%s, want %d %s", c.name(), answer.Code, answer.Body.String(), c.status, c.code.V1Name())
		}
	}
	t.Logf("compared %d requests of %d cases, each with an id no document has", compared, len(cases))
}

// refusalFault names how answer, route's answer, differs from the refusal code as route's version
// writes it, its status and its code, and is empty where it is that refusal.
func refusalFault(t *testing.T, route apiRoute, answer *httptest.ResponseRecorder, code apicode.Code) string {
	t.Helper()
	name, status := code.V1Name(), code.V1Status()
	if route.Version == apiV2 {
		name, status = code.Name(), code.Status()
	}
	if got, _ := refusalOf(t, answer); answer.Code != status || got != name {
		return fmt.Sprintf("status=%d body=%s, want %d %s", answer.Code, strings.TrimSpace(answer.Body.String()), status, name)
	}
	return ""
}

// privateTrace names what of the private project an answer carries - the project's key, or the id
// of its item hidden - in its body or in any header, and is empty where it carries nothing. own is
// the Dispatch-Caller value GET /api/v2/me's answer to the same credential gives (callerOf): a
// broker token that names the private project carries that key in its own Dispatch-Caller whether
// or not the item exists, the caller's own word rather than the server's, so the key is no trace
// in a Dispatch-Caller equal to own, member by member. A Dispatch-Caller that differs from own is
// read as every other header is, and the item's id is a trace in any header.
func privateTrace(answer *httptest.ResponseRecorder, hidden, own string) string {
	var traces []string
	for _, mark := range []string{hidden, privateTestProject} {
		if strings.Contains(answer.Body.String(), mark) {
			traces = append(traces, "the body holds "+mark)
		}
		for key, values := range answer.Header() {
			if key == callerHeader && mark == privateTestProject && own != "" && slices.Equal(values, []string{own}) {
				continue
			}
			if strings.Contains(strings.Join(values, ", "), mark) {
				traces = append(traces, "the header "+key+" holds "+mark)
			}
		}
	}
	return strings.Join(traces, "; ")
}

// callerOf is the Dispatch-Caller value of caller's credential as GET /api/v2/me answers it
// (callerHeaderValue of its body), or "" where GET /api/v2/me does not answer 200.
func (rig *privateDocumentRig) callerOf(t *testing.T, caller documentCaller) string {
	t.Helper()
	answer := rig.answer(caller, http.MethodGet, "/api/v2/me", "", "")
	if answer.Code != http.StatusOK {
		return ""
	}
	return callerHeaderValue(decodeBody[meV2](t, answer))
}

// TestAShortIDOfAPrivateProjectsItemNamesNothingToACallerWhoDoesNotReadIt: for an ask, a comment
// and a message of the private project's issue, the route that takes that kind's id in its path
// answers the unlisted person - at a browser and by a personal token - and a request with no
// credential (deniedCallers) a short id only the private item carries exactly as a short id
// nothing carries, and a short id it shares with an item of the public project's issue exactly as
// that item's whole id, and neither answer names anything of the private project's: the prefix
// lookup leaves out an item of a project its caller does not read before it counts the matches
// (refs.Viewer.Projects). A document is
// TestARemovalRestoreOrTextReadOfAPrivateProjectsDocumentAnswersAsAMissingOne's case. The owner is
// the control: the short id only the private item carries names it, and the shared one is 409
// ID_AMBIGUOUS listing both. The whole id of a private project's ask, comment or message is no
// case here: the routes of those items answer it to a caller who cannot see the project, which
// the document check does not cover and row security is to close.
func TestAShortIDOfAPrivateProjectsItemNamesNothingToACallerWhoDoesNotReadIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	callers := rig.deniedCallers(t)
	owner := documentCaller{name: "the project's owner", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", brokerTestPerson) }}
	read := func(caller documentCaller, path string) *httptest.ResponseRecorder {
		return rig.answer(caller, http.MethodGet, path, "", "")
	}
	for _, kind := range []struct{ name, table, column, route, one, two, none string }{
		{"ask", "asks", "question", "/api/v1/asks/", "a1000001", "a1000002", "a1000009"},
		{"comment", "comments", "body", "/api/v1/comments/", "c1000001", "c1000002", "c1000009"},
		{"message", "messages", "body", "/api/v1/messages/", "d1000001", "d1000002", "d1000009"},
	} {
		alone, shared, twin := chosenID(kind.one, 1), chosenID(kind.two, 1), chosenID(kind.two, 2)
		for _, row := range []struct{ id, issue, text string }{
			{alone, rig.private.issue, "The private " + kind.name + " no other carries the prefix of."},
			{shared, rig.private.issue, "The private " + kind.name + " that shares its prefix."},
			{twin, rig.public.issue, "The public " + kind.name + " that shares its prefix."},
		} {
			seedExec(t, rig.database, "a "+kind.name, `insert into `+kind.table+` (id, issue_key, author, `+kind.column+`) values ($1::uuid, $2, $3::jsonb, $4)`,
				row.id, row.issue, idPrefixAuthor, row.text)
			if kind.name == "ask" {
				seedAskOpenedEvent(t, rig.database, row.issue, row.id)
			}
		}
		for _, caller := range callers {
			// A request with no credential is refused before any id is read, so it names no item
			// whatever its short id (TestAPrivateProjectsDocumentAnswersAsAMissingOne).
			if caller.anonymous {
				continue
			}
			named := kind.name + ", " + caller.name
			short := read(caller, kind.route+kind.one)
			if differences := answerDifferences(short, read(caller, kind.route+kind.none), strings.NewReplacer(kind.none, kind.one)); len(differences) > 0 {
				t.Errorf("%s: the short id %s only a private %s carries %s; want the answer of a short id nothing carries",
					named, kind.one, kind.name, strings.Join(differences, "; "))
			}
			own := rig.callerOf(t, caller)
			if trace := privateTrace(short, alone, own); trace != "" {
				t.Errorf("%s: the answer to the short id %s names the private project's %s: %s", named, kind.one, kind.name, trace)
			}
			short = read(caller, kind.route+kind.two)
			if differences := answerDifferences(short, read(caller, kind.route+twin), strings.NewReplacer()); len(differences) > 0 {
				t.Errorf("%s: the short id %s a private %s shares with a public one %s; want the public one's own answer",
					named, kind.two, kind.name, strings.Join(differences, "; "))
			}
			if trace := privateTrace(short, shared, own); trace != "" {
				t.Errorf("%s: the answer to the short id %s names the private project's %s: %s", named, kind.two, kind.name, trace)
			}
		}
		if named := read(owner, kind.route+kind.one); named.Code != http.StatusOK || !strings.Contains(named.Body.String(), alone) {
			t.Errorf("%s, the owner: the short id %s: status=%d body=%s, want 200 naming %s", kind.name, kind.one, named.Code, named.Body.String(), alone)
		}
		if listed := read(owner, kind.route+kind.two); listed.Code != http.StatusConflict || !strings.Contains(listed.Body.String(), shared) ||
			!strings.Contains(listed.Body.String(), twin) {
			t.Errorf("%s, the owner: the short id %s: status=%d body=%s, want 409 ID_AMBIGUOUS listing %s and %s",
				kind.name, kind.two, listed.Code, listed.Body.String(), shared, twin)
		}
	}
}
