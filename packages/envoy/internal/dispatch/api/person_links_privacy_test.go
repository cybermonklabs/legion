package api

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestThePersonLinksOfTheRowRuleAreTheGraphsRelations(t *testing.T) {
	t.Parallel()
	want := []string{graphstore.TupleAliasOf, graphstore.TupleAnsweredBy, graphstore.TupleAuthoredBy,
		graphstore.TupleDecidedBy, refs.TupleKeptBy, graphstore.TupleRemovedBy}
	slices.Sort(want)
	if !slices.Equal(store.PersonLinkKinds, want) {
		t.Errorf("the rule names %q, want %q", store.PersonLinkKinds, want)
	}
}

// TestALimitedMemberReadsAndReplacesWhoKeptAndAnswered: a write takes back the earlier person only where its writer reads
// that person's link, so a hidden one would leave two people standing.
func TestALimitedMemberReadsAndReplacesWhoKeptAndAnswered(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	issue := f.project(t, "KEEPS")
	seedMember(t, f.database, f.deps, accessRestricted, "restricted", "KEEPS")
	requireAgentWrite(t, "the agent's decisions", sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": "choices.md", "content": keptDocument, "actor": sessionActor(),
	}), http.StatusCreated)
	document := readDecisionDocument(t, f.database, issue, "choices-md")
	decisionsOf := func(login string) issueDecisions {
		t.Helper()
		response := f.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/decisions", nil, login)
		requireTaken(t, "read the decisions as "+login, response, http.StatusOK)
		return decodeBody[issueDecisions](t, response)
	}
	decision := func(login string) displaymodel.Decision {
		t.Helper()
		decisions := decisionsOf(login).Decisions
		index := slices.IndexFunc(decisions, func(decision displaymodel.Decision) bool { return decision.BlockID == "d1" })
		if index < 0 {
			t.Fatalf("%s reads the decisions %+v, want d1 among them", login, decisions)
		}
		return decisions[index]
	}
	standing := func(kind, id, relation string) []string {
		t.Helper()
		links, err := graphstore.CurrentOut(t.Context(), f.database.Pool, kind, id, []string{relation})
		if err != nil {
			t.Fatalf("read %s of %s/%s: %v", relation, kind, id, err)
		}
		people := make([]string, len(links))
		for index, link := range links {
			people[index] = link.ToKind + "/" + link.ToID
		}
		return people
	}

	before := decision(accessRestricted)
	if before.Kept != nil || !before.WaitingReview {
		t.Fatalf("before any Keep the limited member reads kept=%+v waiting=%t, want nobody and waiting", before.Kept, before.WaitingReview)
	}
	for _, login := range []string{accessFull, accessRestricted} {
		requireTaken(t, "keep d1 as "+login, f.send(t, http.MethodPost, "/api/v1/artifacts/"+document.id+"/blocks/d1/keep",
			map[string]any{"text_sha256": before.TextSHA256}, login), http.StatusOK)
		for _, reader := range []string{accessRestricted, accessOwner} {
			if read := decision(reader); read.Kept == nil || read.Kept.KeptBy != login || read.WaitingReview {
				t.Errorf("after the Keep of %s, %s reads kept=%+v waiting=%t, want kept by %s and not waiting", login, reader, read.Kept, read.WaitingReview, login)
			}
		}
		if got, want := standing(refs.BlockNodeKind, document.address("d1"), refs.TupleKeptBy), []string{"person/" + login}; !slices.Equal(got, want) {
			t.Errorf("after the Keep of %s, %q stand as its keepers, want %q", login, got, want)
		}
	}

	// Only the person who gave an answer may change it, so each of the two changes an answer of their own.
	for _, login := range []string{accessFull, accessRestricted} {
		ask := createChangeableAsk(t, f.handler, issue)
		var answeredAt *string
		for _, selected := range []string{"Ship", "Hold"} {
			answered := answerAskForChange(t, f.handler, ask.ID, login, selected, answeredAt)
			if answered.Answer == nil {
				t.Fatalf("the answer of %s left the ask without one", login)
			}
			at := timestampValue(answered.Answer.At)
			answeredAt = &at
			for _, reader := range []string{accessRestricted, accessOwner} {
				response := f.send(t, http.MethodGet, "/api/v1/asks/"+ask.ID, nil, reader)
				requireTaken(t, "read the ask as "+reader, response, http.StatusOK)
				if read := decodeBody[answerHistoryRead](t, response).Ask; read.Answer == nil || read.Answer.User != login {
					t.Errorf("after the answer %s of %s, %s reads the answer %+v, want it from %[2]s", selected, login, reader, read.Answer)
				}
				entries := decisionsOf(reader).Entries
				index := slices.IndexFunc(entries, func(entry decisionEntry) bool {
					return entry.Node == decisionEntryNode{Kind: graphstore.KindAsk, ID: ask.ID}
				})
				if index < 0 {
					t.Fatalf("after the answer %s of %s, %s reads the entries %+v, want the ask among them", selected, login, reader, entries)
				}
				if entry := entries[index]; entry.AnsweredBy == nil || *entry.AnsweredBy != login ||
					entry.DecidedBy == nil || *entry.DecidedBy != (decisionDecider{Kind: graphstore.KindPerson, ID: login}) {
					t.Errorf("after the answer %s of %s, %s reads the entry answered by %v and decided by %+v, want both %[2]s", selected, login, reader, entry.AnsweredBy, entry.DecidedBy)
				}
			}
			for _, relation := range []string{graphstore.TupleAnsweredBy, graphstore.TupleDecidedBy} {
				if got, want := standing(graphstore.KindAsk, ask.ID, relation), []string{"person/" + login}; !slices.Equal(got, want) {
					t.Errorf("after the answer %s of %s, %s names %q, want %q", selected, login, relation, got, want)
				}
			}
		}
	}
}

func TestAPersonsPageNeitherShowsNorCountsWhatItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	stays, leaves := f.project(t, "STAYS"), f.project(t, "LEAVES")
	for _, project := range []string{"STAYS", "LEAVES"} {
		seedMember(t, f.database, f.deps, accessRestricted, "restricted", project)
	}
	for _, issue := range []string{stays, leaves} {
		for _, login := range []string{accessRestricted, accessFull} {
			requireTaken(t, "comment on "+issue+" as "+login, f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
				map[string]any{"body": "Written by " + login + "."}, login), http.StatusCreated)
		}
	}
	accessWrite(t, f.database, "take LEAVES from the limited member", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, f.deps.Events, "LEAVES", access.PrincipalPerson, accessRestricted,
			model.Actor{Kind: "user", ID: accessOwner})
		return err
	})
	page := func(person string) string { return "/api/v1/people/" + url.PathEscape(person) + "/nodes" }
	for _, reader := range []struct {
		login string
		want  []string
	}{
		{accessOwner, []string{leaves, stays}},
		{accessRestricted, []string{stays}},
	} {
		response := f.send(t, http.MethodGet, page(accessRestricted), nil, reader.login)
		requireTaken(t, "read the limited member's page as "+reader.login, response, http.StatusOK)
		read := decodeBody[personNodes](t, response)
		var issues []string
		for _, row := range read.Rows {
			if row.Kind != graphstore.KindComment {
				continue
			}
			key, _, _ := strings.Cut(strings.TrimPrefix(row.Href, "/issues/"), "/")
			issues = append(issues, key)
		}
		slices.Sort(issues)
		if !slices.Equal(issues, reader.want) || read.Total != len(read.Rows) {
			t.Errorf("%s reads %d nodes, %d of them counted, with comments on %q, want comments on %q and each node counted",
				reader.login, len(read.Rows), read.Total, issues, reader.want)
		}
	}
	other := f.send(t, http.MethodGet, page(accessFull), nil, accessRestricted)
	nobody := f.send(t, http.MethodGet, page("nobody@example.com"), nil, accessRestricted)
	if nobody.Code != http.StatusNotFound || other.Code != nobody.Code || other.Body.String() != nobody.Body.String() {
		t.Errorf("another person's page answers the limited member %d %s, want the %d %s of a person that Dispatch does not have",
			other.Code, other.Body, nobody.Code, nobody.Body)
	}
}

// TestALinkListNamesEachPersonToALimitedMemberOfItsItem: the list and its total agree on whom a link names, and a person whom
// the reader does not see is their login alone.
func TestALinkListNamesEachPersonToALimitedMemberOfItsItem(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	seen, away := f.project(t, "SEEN"), f.project(t, "AWAY")
	seedMember(t, f.database, f.deps, accessRestricted, "restricted", "SEEN")
	const unlisted = "praised_by"
	every := append(slices.Clone(store.PersonLinkKinds), unlisted)
	slices.Sort(every)
	seedExec(t, f.database, "the person's node", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('person', $1::text, 'person', 'project', 'live', now(), jsonb_build_object('kind', 'user', 'id', $1::text), 0) on conflict do nothing`, accessFull)
	for _, issue := range []string{seen, away} {
		requireAgentWrite(t, "the agent's decisions", sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
			"name": "choices.md", "content": keptDocument, "actor": sessionActor(),
		}), http.StatusCreated)
		document := readDecisionDocument(t, f.database, issue, "choices-md")
		seedExec(t, f.database, "a tuple of each relation", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'block', $1, relation, 'person', $2, now(), '{"kind":"user","id":"owner@example.com"}', 0 from unnest($3::text[]) relation`,
			document.address("d1"), accessFull, every)
		seedExec(t, f.database, "a block link of each relation", `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			select $1::uuid, 'd1', $2, 'person', $3, relation, 1, 'block', $2 from unnest($4::text[]) relation`,
			document.id, document.address("d1"), accessFull, every)
	}
	type edge struct {
		Kind string         `json:"kind"`
		Node map[string]any `json:"node"`
	}
	type answer struct {
		Edges []edge `json:"edges"`
		Items []edge `json:"items"`
		Total *int   `json:"total"`
	}
	for _, reader := range []struct {
		login string
		want  []string
		bare  bool
	}{
		{accessRestricted, store.PersonLinkKinds, true},
		{accessOwner, every, false},
	} {
		for _, end := range []string{"", "#b-" + text.EncodeBlockID("d1")} {
			for _, version := range []string{"v1", "v2"} {
				path := func(issue string) string {
					return "/api/" + version + "/references?from=" + url.QueryEscape("dispatch://"+issue+"/artifact/choices-md"+end)
				}
				response := f.send(t, http.MethodGet, path(seen), nil, reader.login)
				requireTaken(t, reader.login+" reads "+path(seen), response, http.StatusOK)
				read := decodeBody[answer](t, response)
				listed := append(read.Edges, read.Items...)
				if read.Total != nil && *read.Total != len(listed) {
					t.Errorf("%s reads %s with the total %d of %d links", reader.login, path(seen), *read.Total, len(listed))
				}
				var relations []string
				for _, link := range listed {
					if link.Node["kind"] != graphstore.KindPerson || link.Node["id"] != accessFull {
						continue
					}
					relations = append(relations, link.Kind)
					_, state := link.Node["state"]
					_, visibility := link.Node["visibility"]
					if bare := !state && !visibility && link.Node["made_at"] == nil; bare != reader.bare {
						t.Errorf("%s reads %s, whose %s link says of the person %v, want the login alone: %t", reader.login, path(seen), link.Kind, link.Node, reader.bare)
					}
				}
				slices.Sort(relations)
				if !slices.Equal(relations, reader.want) {
					t.Errorf("%s reads %s with the person's links %q, want %q", reader.login, path(seen), relations, reader.want)
				}
				if reader.login == accessRestricted {
					requireTaken(t, reader.login+" reads "+path(away), f.send(t, http.MethodGet, path(away), nil, reader.login), http.StatusNotFound)
				}
			}
		}
	}
}
