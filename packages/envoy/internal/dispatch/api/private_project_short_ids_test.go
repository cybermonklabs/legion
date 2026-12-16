// private_project_short_ids_test.go holds the reads that resolve an id a reference or a source
// writes short - the question map, ?to= and reference-targets - to the rule the prefix lookup holds
// each candidate to (refs.Viewer.Projects): an item of a project the caller does not read is no
// candidate, so it never makes a short id ambiguous, and no answer lists or names it. The path
// layer's case is TestAShortIDOfAPrivateProjectsItemNamesNothingToACallerWhoDoesNotReadIt. The rig
// is private_project_documents_test.go's.
package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestAShortIDAPrivateItemSharesNamesTheItemTheCallerReads: the question map - GET
// /api/v1/references/questions and the source filter of GET /api/v2/asks - resolves a source's
// short id among every item of its kind, and one that an item of the private project shares with an
// item of the public project names the public item for a caller who does not read the private
// project: the unlisted person, at a browser and by a personal token, is answered the short id with
// the status and the body of the public item's whole id. The owner is the control: for them the
// short id is 409 ID_AMBIGUOUS listing both items. An ask and a comment are written on each
// project's handbook, whose question map the read answers, and a message on each project's issue,
// whose text belongs to no document.
func TestAShortIDAPrivateItemSharesNamesTheItemTheCallerReads(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	// Each handbook's question block becomes its ask by settlement, which runs beside the write;
	// the map of a handbook names that ask, so every read waits it out first.
	awaitNoSettlementOwed(t, rig.database)
	unlisted := rig.deniedCallers(t)[:2]
	owner := documentCaller{name: "the owner", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", brokerTestPerson) }}
	for _, item := range []struct {
		kind, insert, private, public, prefix string
		issue                                 bool
	}{
		{"ask", `insert into asks (id, artifact_id, author, question) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			rig.private.document, rig.public.document, "a5000002", false},
		{"comment", `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			rig.private.document, rig.public.document, "c5000002", false},
		{"message", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			rig.private.issue, rig.public.issue, "d5000002", true},
	} {
		hidden, twin := chosenID(item.prefix, 1), chosenID(item.prefix, 2)
		seedExec(t, rig.database, "the private "+item.kind, item.insert, hidden, item.private, idPrefixAuthor, "The private "+item.kind+" that shares its prefix.")
		seedExec(t, rig.database, "the public "+item.kind, item.insert, twin, item.public, idPrefixAuthor, "The public "+item.kind+" that shares its prefix.")
		for _, read := range []struct {
			route string
			path  func(id string) string
		}{
			{"GET /api/v1/references/questions", func(id string) string { return "/api/v1/references/questions?kind=" + item.kind + "&id=" + id }},
			{"GET /api/v2/asks?source=", func(id string) string { return "/api/v2/asks?source=" + item.kind + ":" + id }},
		} {
			for _, caller := range unlisted {
				named := read.route + ", the " + item.kind + ", " + caller.name
				short, whole := rig.answer(caller, http.MethodGet, read.path(item.prefix), "", ""), rig.answer(caller, http.MethodGet, read.path(twin), "", "")
				shortBody, wholeBody := readTimeField.ReplaceAllString(short.Body.String(), ""), readTimeField.ReplaceAllString(whole.Body.String(), "")
				if short.Code != whole.Code || shortBody != wholeBody {
					t.Errorf("%s: the short id %s a private %s shares with a public one answers %d %s, and the public one's whole id %d %s; want the public one's answer",
						named, item.prefix, item.kind, short.Code, strings.TrimSpace(short.Body.String()), whole.Code, strings.TrimSpace(whole.Body.String()))
				}
			}
			listed := rig.answer(owner, http.MethodGet, read.path(item.prefix), "", "")
			if body := listed.Body.String(); listed.Code != http.StatusConflict || !strings.Contains(body, hidden) || !strings.Contains(body, twin) {
				t.Errorf("%s, the %s, the owner: the short id %s answers %d %s, want 409 ID_AMBIGUOUS listing %s and %s",
					read.route, item.kind, item.prefix, listed.Code, strings.TrimSpace(body), hidden, twin)
			}
		}
	}
}

// TestAShortIDOnlyPrivateItemsCarryIsNotAmbiguousToACallerWhoDoesNotReadThem: a reference whose
// short id two items of the private project carry in the owner the reference names - an ask, a
// comment and a message of its issue, and an ask and a comment on its handbook - is answered by GET
// /api/v1/references?to=, GET /api/v2/references?to= and both reference-targets reads, to the
// unlisted person at a browser and by a personal token, exactly as a short id nothing carries
// (answerDifferences), so no answer lists either item or says the id is ambiguous. The owner is the
// control: ?to= is 409 ID_AMBIGUOUS listing both items, and reference-targets answers the reference
// ambiguous.
func TestAShortIDOnlyPrivateItemsCarryIsNotAmbiguousToACallerWhoDoesNotReadThem(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	unlisted := rig.deniedCallers(t)[:2]
	owner := documentCaller{name: "the owner", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", brokerTestPerson) }}
	issue, handbook := "dispatch://"+rig.private.issue, rig.private.address()
	for _, item := range []struct {
		name, kind, insert, owner, reference, two, none string
	}{
		{"an ask of the private project's issue", "ask", `insert into asks (id, issue_key, author, question) values ($1::uuid, $2, $3::jsonb, $4)`,
			rig.private.issue, issue + "/ask/", "a6000002", "a6000009"},
		{"a comment of the private project's issue", "comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			rig.private.issue, issue + "/comment/", "c6000002", "c6000009"},
		{"a message of the private project's issue", "message", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			rig.private.issue, issue + "/message/", "d6000002", "d6000009"},
		{"an ask on the private project's handbook", "ask", `insert into asks (id, artifact_id, author, question) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			rig.private.document, handbook + "/ask/", "a7000002", "a7000009"},
		{"a comment on the private project's handbook", "comment", `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			rig.private.document, handbook + "/comment/", "c7000002", "c7000009"},
	} {
		first, second := chosenID(item.two, 1), chosenID(item.two, 2)
		for _, id := range []string{first, second} {
			seedExec(t, rig.database, item.name, item.insert, id, item.owner, idPrefixAuthor, "The private "+item.kind+" that shares its prefix.")
			if item.kind == "ask" && item.owner == rig.private.issue {
				seedAskOpenedEvent(t, rig.database, item.owner, id)
			}
		}
		to := func(route string) func(string) string {
			return func(id string) string { return route + "?to=" + url.QueryEscape(item.reference+id) }
		}
		targets := func(route string) func(string) string {
			return func(id string) string { return route + "?ref=" + url.QueryEscape(item.reference+id) }
		}
		ambiguous := func(answer string) bool { return strings.Contains(answer, `"ambiguous":true`) }
		listsBoth := func(answer string) bool { return strings.Contains(answer, first) && strings.Contains(answer, second) }
		for _, read := range []struct {
			route  string
			path   func(id string) string
			status int
			names  func(string) bool
		}{
			{"GET /api/v1/references?to=", to("/api/v1/references"), http.StatusConflict, listsBoth},
			{"GET /api/v2/references?to=", to("/api/v2/references"), http.StatusConflict, listsBoth},
			{"GET /api/v1/reference-targets", targets("/api/v1/reference-targets"), http.StatusOK, ambiguous},
			{"GET /api/v2/reference-targets", targets("/api/v2/reference-targets"), http.StatusOK, ambiguous},
		} {
			for _, caller := range unlisted {
				shared, nothing := rig.answer(caller, http.MethodGet, read.path(item.two), "", ""), rig.answer(caller, http.MethodGet, read.path(item.none), "", "")
				if differences := answerDifferences(shared, nothing, strings.NewReplacer(item.none, item.two)); len(differences) > 0 {
					t.Errorf("%s, %s, %s: the short id %s two private items carry %s; want the answer of the short id %s, which nothing carries",
						read.route, item.name, caller.name, item.two, strings.Join(differences, "; "), item.none)
				}
			}
			listed := rig.answer(owner, http.MethodGet, read.path(item.two), "", "")
			if listed.Code != read.status || !read.names(listed.Body.String()) {
				t.Errorf("%s, %s, the owner: the short id %s answers %d %s, want %d naming the id ambiguous",
					read.route, item.name, item.two, listed.Code, strings.TrimSpace(listed.Body.String()), read.status)
			}
		}
	}
}
