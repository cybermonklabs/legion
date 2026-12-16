// private_project_items_test.go holds an issue, and an ask, a comment and a message by its id, to
// the one rule of who reads a project (access.Resolve), as private_project_documents_test.go holds
// a document: every route whose path names an issue, an ask, a comment or a message answers one of
// a project its caller does not read as one that does not exist, and so does an id written short,
// whose candidates are the items its caller reads. The project's owner and a person its access list
// names read the private project's items, a public project's items answer as before, and an agent
// credential reads what its person sees and its list covers.
package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const (
	// missingAsk and missingMessage are ids that no ask or message holds; missingComment is
	// private_project_documents_test.go's.
	missingAsk     = "4b2d6a11-7c3e-4f5a-9b8c-0d1e2f3a4b5c"
	missingMessage = "6d4f8c33-9e5a-4b7c-9dae-2f3a4b5c6d7e"
)

// itemPlace is one project's documents and the ask, the comment and the message on its issue.
type itemPlace struct {
	documentPlace
	ask, comment, message string
}

// missingItems names an issue, an ask, a comment and a message that no row holds.
var missingItems = itemPlace{documentPlace: missingPlace, ask: missingAsk, comment: missingComment, message: missingMessage}

// path is pattern with each wildcard filled from place: an {id} under /asks, /comments or
// /messages is the place's ask, comment or message, a {phase} a handoff's phase, and every other
// wildcard as documentPlace fills it.
func (place itemPlace) path(pattern string) string {
	id := place.document
	switch {
	case holdsSegments(pattern, "/asks/{id}"):
		id = place.ask
	case holdsSegments(pattern, "/comments/{id}"):
		id = place.comment
	case holdsSegments(pattern, "/messages/{id}"):
		id = place.message
	}
	return place.documentPlace.path(strings.NewReplacer("{id}", id, "{phase}", "plan").Replace(pattern))
}

// privateItemRig is the private-document rig with an ask, a comment and a message on the issue of
// each of its projects.
type privateItemRig struct {
	*privateDocumentRig
	private, public itemPlace
}

func newPrivateItemRig(t *testing.T, serving testServerOptions) *privateItemRig {
	t.Helper()
	rig := &privateItemRig{privateDocumentRig: newPrivateDocumentRig(t, serving)}
	rig.private = rig.items(t, rig.privateDocumentRig.private)
	rig.public = rig.items(t, rig.privateDocumentRig.public)
	return rig
}

// items opens an ask, writes a comment and sends a message on place's issue, as the private
// project's owner.
func (rig *privateItemRig) items(t *testing.T, place documentPlace) itemPlace {
	t.Helper()
	return itemPlace{
		documentPlace: place,
		ask:           createReferenceAPIAsk(t, rig.handler, place.issue, "Which way for "+place.project+"?").ID,
		comment:       createThreadComment(t, rig.handler, place.issue, map[string]any{"body": "A remark on " + place.project + "."}, brokerTestPerson).ID,
		message:       createIssueMessage(t, rig.handler, place.issue, map[string]any{"body": "A note on " + place.project + "."}, brokerTestPerson).ID,
	}
}

// namesAnItem reports whether route's path names an issue, an ask, a comment or a message, and no
// document: the documents of an issue are namesADocument's. The route that answers no 404 for an id
// it does not hold (idRoute.NoNotFound) answers every id alike and is no route that names one.
func namesAnItem(route apiRoute) bool {
	if namesADocument(route) || route.IDs != nil && route.IDs.NoNotFound {
		return false
	}
	for _, part := range []string{"/issues/{key}", "/asks/{id}", "/comments/{id}", "/messages/{id}"} {
		if holdsSegments(route.Pattern, part) {
			return true
		}
	}
	return false
}

// wellFormedQueries is the query a read takes to look its issue up at all: the handoff bodies are
// read by their ids, and a read that names none is refused for its query, whatever issue it names.
var wellFormedQueries = map[string]string{
	"GET /api/v1/issues/{key}/handoffs/bodies": "?ids=" + missingDocument,
}

// validatedEmptyLists are the /api/v1 lists that answer an issue no row holds with an empty list
// under a validator their handler hashes over the issue's own counters, which an issue its caller
// may not read is not answered from: such an issue's empty list carries no validator.
var validatedEmptyLists = []string{"GET /api/v1/issues/{key}/comments", "GET /api/v1/issues/{key}/events"}

// TestAPrivateProjectsItemAnswersAsAMissingOne: each route of the table whose path names an issue,
// an ask, a comment or a message, test hooks out, answers the unlisted person's request for the
// private project's item exactly as it answers one for an item that does not exist, status,
// headers and body, once the missing item is read as the private one in the body and the headers:
// every GET, and every write whose probe body (routeProbeBody) reaches the answer of a missing
// item, which the keyed layer keeps and echoes for both alike. That the owner, the person the list
// names and the unlisted person on the public project's item reach the handler is
// TestEveryRouteThatNamesAnItemHoldsItToItsProject's.
func TestAPrivateProjectsItemAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{})
	reads, writes := 0, 0
	for index, route := range (&server{}).routes() {
		if !namesAnItem(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		send := func(place itemPlace, nth string) *httptest.ResponseRecorder {
			request := probeAs(t, route, place.path(route.Pattern)+wellFormedQueries[name], unlistedPerson)
			request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("hidden-item-%d-%s", index, nth))
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			return response
		}
		missing := send(missingItems, "missing")
		if route.Method != http.MethodGet && missing.Code != http.StatusNotFound {
			continue
		}
		hidden := send(rig.private, "hidden")
		if route.Method == http.MethodGet {
			reads++
		} else {
			writes++
		}
		replacer := strings.NewReplacer(missingIssue, rig.private.issue, missingAsk, rig.private.ask, missingComment, rig.private.comment,
			missingMessage, rig.private.message, missingDocument, rig.private.document, fmt.Sprintf("hidden-item-%d-missing", index), fmt.Sprintf("hidden-item-%d-hidden", index))
		if hidden.Code != missing.Code || hidden.Body.String() != replacer.Replace(missing.Body.String()) {
			t.Errorf("%s: the private project's item answers %d %s, and a missing one %d %s, want one answer",
				name, hidden.Code, strings.TrimSpace(hidden.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String()))
			continue
		}
		if slices.Contains(validatedEmptyLists, name) {
			missing.Header().Del("ETag")
		}
		if diff := headerDifference(hidden.Header(), missing.Header(), replacer); diff != "" {
			t.Errorf("%s: the private project's item and a missing one answer different headers: %s", name, diff)
		}
	}
	if reads == 0 || writes == 0 {
		t.Fatalf("compared %d reads and %d writes that name an issue, an ask, a comment or a message, want some of each", reads, writes)
	}
	t.Logf("compared %d reads and %d writes that name an issue, an ask, a comment or a message", reads, writes)
}

// headerDifference names the headers whose values differ between got and want, once want's are
// read through replacer, leaving out Date, which the clock writes.
func headerDifference(got, want http.Header, replacer *strings.Replacer) string {
	var differ []string
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range got {
			if !yield(name) {
				return
			}
		}
		for name := range want {
			if _, both := got[name]; !both && !yield(name) {
				return
			}
		}
	}) {
		if name == "Date" {
			continue
		}
		wanted := make([]string, len(want.Values(name)))
		for index, value := range want.Values(name) {
			wanted[index] = replacer.Replace(value)
		}
		if !slices.Equal(got.Values(name), wanted) {
			differ = append(differ, fmt.Sprintf("%s %q, want %q", name, got.Values(name), wanted))
		}
	}
	return strings.Join(differ, "; ")
}

// itemCheckFaults walks every route of routes whose path names an item (namesAnItem) through the
// chain serve builds for it, the route's handler replaced by a counter, and names each way the
// chain lets an item of a project its caller does not read through: the unlisted person's request
// for the private project's item runs the handler, or a request of the owner, of the listed
// person, or of the unlisted person for the public project's item runs none and is answered a 404
// or the 200 of a list that holds nothing, which is the check's answer. A GET those three make runs
// its handler once. Each request carries a key of its own, so the keyed layer judges each alone. It
// answers the routes it walked, each as "<method> <pattern>".
func (rig *privateItemRig) itemCheckFaults(t *testing.T, routes []apiRoute, serve func(apiRoute) http.Handler) (faults, walked []string) {
	t.Helper()
	for _, route := range routes {
		if !namesAnItem(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		walked = append(walked, name)
		ran := 0
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusNoContent)
		}
		mux := http.NewServeMux()
		mux.Handle(name, serve(route))
		routeNumber, sent := len(walked), 0
		send := func(place itemPlace, login string) *httptest.ResponseRecorder {
			ran, sent = 0, sent+1
			request := probeAs(t, route, place.path(route.Pattern), login)
			request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("item-walk-%d-%d", routeNumber, sent))
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, request)
			return response
		}
		if hidden := send(rig.private, unlistedPerson); ran != 0 {
			faults = append(faults, fmt.Sprintf("%s: the unlisted person's request for the private project's item ran the handler %d times and answered %d %s, want no handler",
				name, ran, hidden.Code, strings.TrimSpace(hidden.Body.String())))
		}
		for _, reader := range []struct {
			who   string
			place itemPlace
			login string
		}{
			{"the private project's owner", rig.private, brokerTestPerson},
			{"the person its access list names", rig.private, listedPerson},
			{"the unlisted person, for the public project's item,", rig.public, unlistedPerson},
		} {
			response := send(reader.place, reader.login)
			switch {
			case ran == 0 && (response.Code == http.StatusNotFound || response.Code == http.StatusOK):
				faults = append(faults, name+": "+reader.who+" is refused "+strings.TrimSpace(response.Body.String()))
			case route.Method == http.MethodGet && ran != 1:
				faults = append(faults, fmt.Sprintf("%s: %s's read ran the handler %d times and answered %d %s, want once",
					name, reader.who, ran, response.Code, strings.TrimSpace(response.Body.String())))
			}
		}
	}
	return faults, walked
}

// TestEveryRouteThatNamesAnItemHoldsItToItsProject walks every route of the table, test hooks in,
// whose path names an issue, an ask, a comment or a message (namesAnItem), through the chain
// register builds for it (routeHandler) with its handler replaced by a counter (itemCheckFaults). A
// route added under one of those paths is in the walk without any list naming it. The control
// walks the same routes with the handler mounted bare, which lets every request through, and must
// fault on each route.
func TestEveryRouteThatNamesAnItemHoldsItToItsProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{testHooks: true})
	table := readOnlyTable()
	faults, walked := rig.itemCheckFaults(t, table, func(route apiRoute) http.Handler { return rig.served.routeHandler(route) })
	for _, fault := range faults {
		t.Error(fault)
	}
	for _, named := range []string{
		"GET /api/v1/issues/{key}", "GET /api/v2/issues/{key}", "PATCH /api/v1/issues/{key}", "GET /api/v1/issues/{key}/comments",
		"POST /api/v1/issues/{key}/comments", "GET /api/v2/issues/{key}/asks", "GET /api/v1/issues/{key}/messages/{id}",
		"PUT /api/v1/me/issues/{key}/state", "GET /api/v1/asks/{id}", "GET /api/v2/asks/{id}", "POST /api/v1/asks/{id}/answer",
		"PUT /api/v1/me/asks/{id}/snooze", "GET /api/v1/comments/{id}", "GET /api/v2/comments/{id}", "POST /api/v2/comments/{id}/replies",
		"GET /api/v1/messages/{id}", "GET /api/v2/messages/{id}", "DELETE /api/v2/messages/{id}",
	} {
		if !slices.Contains(walked, named) {
			t.Errorf("the walk did not take %s, which names an item", named)
		}
	}
	t.Logf("walked %d routes that name an item", len(walked))

	t.Run("control: a chain without the check lets the unlisted person through on every route", func(t *testing.T) {
		bare, bareWalked := rig.itemCheckFaults(t, table, func(route apiRoute) http.Handler { return route.Handler })
		hidden := 0
		for _, fault := range bare {
			if strings.Contains(fault, "the unlisted person's request for the private project's item ran the handler 1 times") {
				hidden++
			}
		}
		if len(bareWalked) != len(walked) || hidden != len(walked) {
			t.Fatalf("the bare walk took %d routes and faulted the unlisted person's request on %d, want all %d", len(bareWalked), hidden, len(walked))
		}
	})
}

// TestAnAgentCredentialReadsAPrivateProjectsItemWhereItsListCoversIt: the read of an issue, of an
// ask, of a comment and of a message, at each version, answers each credential as access.Resolve
// decides for its project. A broker token of the owner that lists the private project reads it,
// one that lists only another project is answered as for an item that does not exist, and a
// personal token, of the owner or of the listed person, lists no project and so reads no private
// project's item. Every one of them reads the public project's item, as the person it acts for
// does.
func TestAnAgentCredentialReadsAPrivateProjectsItemWhereItsListCoversIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{})
	ownerToken := mintPersonalToken(t, rig.handler, brokerTestPerson, "owner", nil).Token
	listedToken := mintPersonalToken(t, rig.handler, listedPerson, "listed", nil).Token
	credentials := []struct {
		name         string
		send         func(path string) *httptest.ResponseRecorder
		readsPrivate bool
	}{
		{"a broker token listing the private project", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, namingToken, http.MethodGet, path, nil)
		}, true},
		{"a broker token listing another project", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, scopedToken, http.MethodGet, path, nil)
		}, false},
		{"the owner's personal token", func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, ownerToken)
		}, false},
		{"the listed person's personal token", func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, listedToken)
		}, false},
	}
	replacer := strings.NewReplacer(missingIssue, rig.private.issue, missingAsk, rig.private.ask,
		missingComment, rig.private.comment, missingMessage, rig.private.message)
	for _, pattern := range []string{
		"/api/v1/issues/{key}", "/api/v2/issues/{key}", "/api/v1/asks/{id}", "/api/v2/asks/{id}",
		"/api/v1/comments/{id}", "/api/v2/comments/{id}", "/api/v1/messages/{id}", "/api/v2/messages/{id}",
	} {
		for _, credential := range credentials {
			if public := credential.send(rig.public.path(pattern)); public.Code != http.StatusOK {
				t.Errorf("%s: %s reads the public project's item %d %s, want 200", pattern, credential.name, public.Code, public.Body.String())
			}
			private := credential.send(rig.private.path(pattern))
			switch {
			case credential.readsPrivate && private.Code != http.StatusOK:
				t.Errorf("%s: %s reads the private project's item %d %s, want 200", pattern, credential.name, private.Code, private.Body.String())
			case !credential.readsPrivate:
				missing := credential.send(missingItems.path(pattern))
				if private.Code != http.StatusNotFound || private.Code != missing.Code || private.Body.String() != replacer.Replace(missing.Body.String()) {
					t.Errorf("%s: %s reads the private project's item %d %s, and a missing one %d %s, want one 404",
						pattern, credential.name, private.Code, private.Body.String(), missing.Code, missing.Body.String())
				}
			}
		}
	}
}

// shortItems seeds, by raw SQL as id_prefix_test.go does, one ask, one comment, one message and one
// document on the issue of each of the rig's two projects, so that the eight-character prefix of
// each kind's shared id names one item in each project, and the prefix of each kind's hidden id
// names one item in the private project alone. It answers each kind's two prefixes.
func (rig *privateItemRig) shortItems(t *testing.T) map[string]struct{ shared, hidden string } {
	t.Helper()
	prefixes := map[string]struct{ shared, hidden string }{
		"ask": {"a1000001", "a1000002"}, "comment": {"c1000001", "c1000002"},
		"message": {"d1000001", "d1000002"}, "artifact": {"f1000001", "f1000002"},
	}
	for nth, place := range []itemPlace{rig.public, rig.private} {
		ids := map[string]string{}
		for kind, prefix := range prefixes {
			ids[kind] = chosenID(prefix.shared, nth+1)
		}
		if place.project == privateTestProject {
			for kind, prefix := range prefixes {
				ids[kind+" alone"] = chosenID(prefix.hidden, 1)
			}
		}
		for name, id := range ids {
			kind := strings.TrimSuffix(name, " alone")
			switch kind {
			case "ask":
				seedAsk(t, rig.database, place.issue, id, "Which way, "+name+"?")
			case "comment":
				seedExec(t, rig.database, "a comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
					id, place.issue, idPrefixAuthor, "A remark, "+name+".")
			case "message":
				seedExec(t, rig.database, "a message", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
					id, place.issue, idPrefixAuthor, "A note, "+name+".")
			case "artifact":
				slug := strings.ReplaceAll(name, " ", "-") + "-md"
				seedExec(t, rig.database, "a document", `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, $2, $3, $4, $5, 'doc', $6::jsonb)`, id, place.issue, place.project, slug, slug+".md", idPrefixAuthor)
				seedExec(t, rig.database, "a document version", `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, $2)`,
					id, "# "+name+"\n\nA document.")
			}
		}
	}
	return prefixes
}

// TestAShortIDNamesOnlyItemsOfProjectsItsCallerReads: for an ask, a comment, a message and a
// document, an id written short that one item of the private project and one of the public project
// carry is no ambiguity to the unlisted person: the route that takes that kind's id reads the public
// project's item, as it would for an id only that item carries, and the read of the questions an
// item's text holds resolves the prefix to it too. A prefix the private project's item alone carries
// answers that person exactly as a prefix nothing carries does. The owner, who reads both projects,
// is refused the shared prefix 409 ID_AMBIGUOUS listing both items, and reads the private item by
// the prefix it alone carries. The batched read of a set of references resolves the shared prefix
// to the public item for the unlisted person, and leaves it ambiguous for the owner.
func TestAShortIDNamesOnlyItemsOfProjectsItsCallerReads(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{})
	prefixes := rig.shortItems(t)
	for _, route := range idPrefixRoutes() {
		prefix := prefixes[route.kind]
		t.Run(route.kind, func(t *testing.T) {
			public, private := chosenID(prefix.shared, 1), chosenID(prefix.shared, 2)
			read := dispatchRequest(t, rig.handler, http.MethodGet, route.path(prefix.shared), nil, unlistedPerson)
			if read.Code != http.StatusOK || route.wholeID(t, read) != public {
				t.Errorf("the unlisted person's read by the shared prefix %s: status=%d body=%s, want 200 for %s",
					prefix.shared, read.Code, strings.TrimSpace(read.Body.String()), public)
			}
			hidden := dispatchRequest(t, rig.handler, http.MethodGet, route.path(prefix.hidden), nil, unlistedPerson)
			const unheld = "e9999999"
			missing := dispatchRequest(t, rig.handler, http.MethodGet, route.path(unheld), nil, unlistedPerson)
			if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != strings.ReplaceAll(missing.Body.String(), unheld, prefix.hidden) {
				t.Errorf("the unlisted person's read by the prefix %s the private item alone carries: %d %s, and by a prefix nothing carries %d %s, want one 404",
					prefix.hidden, hidden.Code, strings.TrimSpace(hidden.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String()))
			}

			shared := dispatchRequest(t, rig.handler, http.MethodGet, route.path(prefix.shared), nil, brokerTestPerson)
			ambiguous := decodeBody[ambiguousIDAnswer](t, shared)
			var listed []string
			for _, candidate := range ambiguous.Candidates {
				listed = append(listed, candidate.ID)
			}
			if shared.Code != http.StatusConflict || ambiguous.Code != contracts.IDAmbiguous || !slices.Equal(listed, []string{public, private}) {
				t.Errorf("the owner's read by the shared prefix %s: status=%d body=%s, want 409 ID_AMBIGUOUS listing %s and %s",
					prefix.shared, shared.Code, strings.TrimSpace(shared.Body.String()), public, private)
			}
			if own := dispatchRequest(t, rig.handler, http.MethodGet, route.path(prefix.hidden), nil, brokerTestPerson); own.Code != http.StatusOK ||
				route.wholeID(t, own) != chosenID(prefix.hidden, 1) {
				t.Errorf("the owner's read by the prefix %s: status=%d body=%s, want 200", prefix.hidden, own.Code, strings.TrimSpace(own.Body.String()))
			}
		})
	}

	t.Run("the question map", func(t *testing.T) {
		questions := func(id, login string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/references/questions?kind=ask&id="+id, nil, login)
		}
		prefix := prefixes["ask"]
		if shared, unheld := questions(prefix.shared, unlistedPerson), questions(chosenID(prefix.shared, 1), unlistedPerson); shared.Code != unheld.Code || shared.Body.String() != unheld.Body.String() {
			t.Errorf("the unlisted person's question map by the shared prefix %s answers %d %s, and by the public ask's whole id %d %s, want one answer",
				prefix.shared, shared.Code, strings.TrimSpace(shared.Body.String()), unheld.Code, strings.TrimSpace(unheld.Body.String()))
		}
		if owner := questions(prefix.shared, brokerTestPerson); owner.Code != http.StatusConflict || decodeBody[refusedAnswer](t, owner).Code != contracts.IDAmbiguous {
			t.Errorf("the owner's question map by the shared prefix %s: status=%d body=%s, want 409 ID_AMBIGUOUS", prefix.shared, owner.Code, strings.TrimSpace(owner.Body.String()))
		}
	})

	t.Run("the targets of a set of references", func(t *testing.T) {
		target := func(prefix, login string) *httptest.ResponseRecorder {
			ref := "dispatch://" + rig.private.issue + "/ask/" + prefix
			return dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/reference-targets?ref="+url.QueryEscape(ref), nil, login)
		}
		const unheld = "e9999999"
		hidden, missing := target(prefixes["ask"].hidden, unlistedPerson), target(unheld, unlistedPerson)
		if hidden.Code != missing.Code || hidden.Body.String() != strings.ReplaceAll(missing.Body.String(), unheld, prefixes["ask"].hidden) {
			t.Errorf("the unlisted person's target of the prefix %s the private ask alone carries answers %d %s, and of a prefix nothing carries %d %s, want one answer",
				prefixes["ask"].hidden, hidden.Code, strings.TrimSpace(hidden.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String()))
		}
		owner := decodeBody[displaymodel.ReferenceTargets](t, target(prefixes["ask"].hidden, brokerTestPerson)).Targets
		if len(owner) != 1 || owner[0].Gone {
			t.Errorf("the owner's target of the prefix %s: %+v, want the private ask", prefixes["ask"].hidden, owner)
		}
	})
}

// TestAGraphReadByAnItemsAddressAnswersAsAMissingItem: the graph reads that take an address in
// their query - the references read at either version, by ?to= and by ?from=, the targets of a set
// of references and the question map of a source - answer the unlisted person's read of the private
// project's issue, ask, comment or message, or of a block of one, exactly as they answer a read of
// one that does not exist, once the missing item is read as the private one in the body. The owner
// reads each of them.
func TestAGraphReadByAnItemsAddressAnswersAsAMissingItem(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{})
	private, issue := rig.private, rig.private.issue
	addresses := []struct{ name, hidden, missing, hiddenID, missingID string }{
		{"the issue", "dispatch://" + issue, "dispatch://" + missingIssue, issue, missingIssue},
		{"the ask", "dispatch://" + issue + "/ask/" + private.ask, "dispatch://" + issue + "/ask/" + missingAsk, private.ask, missingAsk},
		{"the comment", "dispatch://" + issue + "/comment/" + private.comment, "dispatch://" + issue + "/comment/" + missingComment, private.comment, missingComment},
		{"the message", "dispatch://" + issue + "/message/" + private.message, "dispatch://" + issue + "/message/" + missingMessage, private.message, missingMessage},
		{"a block of the comment", "dispatch://" + issue + "/comment/" + private.comment + "#b-b1", "dispatch://" + issue + "/comment/" + missingComment + "#b-b1", private.comment, missingComment},
	}
	reads := []struct {
		name string
		path func(address string) string
	}{
		{"GET /api/v1/references?to=", func(address string) string { return "/api/v1/references?to=" + url.QueryEscape(address) }},
		{"GET /api/v2/references?to=", func(address string) string { return "/api/v2/references?to=" + url.QueryEscape(address) }},
		{"GET /api/v1/references?from=", func(address string) string { return "/api/v1/references?from=" + url.QueryEscape(address) }},
		{"GET /api/v1/reference-targets", func(address string) string { return "/api/v1/reference-targets?ref=" + url.QueryEscape(address) }},
	}
	for _, address := range addresses {
		for _, read := range reads {
			hidden := dispatchRequest(t, rig.handler, http.MethodGet, read.path(address.hidden), nil, unlistedPerson)
			missing := dispatchRequest(t, rig.handler, http.MethodGet, read.path(address.missing), nil, unlistedPerson)
			if want := strings.ReplaceAll(missing.Body.String(), address.missingID, address.hiddenID); hidden.Code != missing.Code || hidden.Body.String() != want {
				t.Errorf("%s of %s: the unlisted person is answered %d %s, and for a missing one %d %s, want one answer",
					read.name, address.name, hidden.Code, strings.TrimSpace(hidden.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String()))
			}
			if owner := dispatchRequest(t, rig.handler, http.MethodGet, read.path(address.hidden), nil, brokerTestPerson); owner.Code == missing.Code &&
				owner.Body.String() == strings.ReplaceAll(missing.Body.String(), address.missingID, address.hiddenID) {
				t.Errorf("%s of %s: the owner is answered as for a missing one: %d %s", read.name, address.name, owner.Code, strings.TrimSpace(owner.Body.String()))
			}
		}
	}
	for kind, id := range map[string]string{"ask": private.ask, "comment": private.comment, "message": private.message} {
		missingID := map[string]string{"ask": missingAsk, "comment": missingComment, "message": missingMessage}[kind]
		questions := func(id, login string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/references/questions?kind="+kind+"&id="+id, nil, login)
		}
		hidden, missing := questions(id, unlistedPerson), questions(missingID, unlistedPerson)
		if want := strings.ReplaceAll(missing.Body.String(), missingID, id); hidden.Code != missing.Code || hidden.Body.String() != want {
			t.Errorf("the question map of the private %s: the unlisted person is answered %d %s, and for a missing one %d %s, want one answer",
				kind, hidden.Code, strings.TrimSpace(hidden.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String()))
		}
	}
}
