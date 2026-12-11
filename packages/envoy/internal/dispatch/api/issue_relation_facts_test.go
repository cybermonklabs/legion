package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func issueRelationTargets(t *testing.T, database *store.Store, issue, kind string) []string {
	t.Helper()
	tuples, err := graphstore.CurrentOut(t.Context(), database.Pool, graphstore.KindIssue, issue, []string{kind})
	if err != nil {
		t.Fatal(err)
	}
	ends := make([]string, len(tuples))
	for index, tuple := range tuples {
		ends[index] = tuple.ToKind + ":" + tuple.ToID
	}
	slices.Sort(ends)
	return ends
}

func TestIssueRelationsWriteTheirRealFactsInOneTransaction(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "RELF", 4)
	issue, first, second := keys[0], keys[1], keys[2]
	patch := func(body map[string]any) int {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, body, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("write the issue's relations: %d %s", response.Code, response.Body.String())
		}
		return response.Code
	}
	patch(map[string]any{"needs": []string{second, first}, "duplicate_of": first})
	if got := issueRelationTargets(t, database, issue, graphstore.TupleNeeds); !slices.Equal(got, []string{"issue:" + first, "issue:" + second}) {
		t.Fatalf("needs = %v", got)
	}
	var marked int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from issue_links where issue_key = $1 and node_kind = 'issue' and node_address = $1`, issue).Scan(&marked); err != nil || marked != 2 {
		t.Fatalf("dependency markers = %d, err %v", marked, err)
	}
	read := readTestIssue(t, handler, issue)
	if !slices.Equal(read.Needs, []string{first, second}) || read.DuplicateOf == nil || *read.DuplicateOf != first {
		t.Fatalf("issue read = %+v", read)
	}
	var caused, event int64
	if err := database.Pool.QueryRow(t.Context(), `select id from events where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, issue).Scan(&event); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples
		where from_kind = 'issue' and from_id = $1 and kind in ('needs', 'duplicate_of')
		and asserted and source_event = $2 and who->>'kind' = 'user' and who->>'id' = 'alice'`, issue, event).Scan(&caused); err != nil || caused != 3 {
		t.Fatalf("real relation facts under event %d = %d, err %v", event, caused, err)
	}
	var dated bool
	if err := database.Pool.QueryRow(t.Context(), `select bool_and(t.at = l.created_at)
		from issue_links l join graph_tuples t on t.from_kind = 'issue' and t.from_id = l.issue_key
		and t.kind = 'needs' and t.to_kind = 'issue' and t.to_id = l.target_key
		where l.issue_key = $1 and t.asserted and t.source_event = $2`, issue, event).Scan(&dated); err != nil || !dated {
		t.Fatalf("needs facts keep the projection's creation time = %t, err %v", dated, err)
	}
	patch(map[string]any{"needs": []string{second}, "duplicate_of": nil})
	if got := issueRelationTargets(t, database, issue, graphstore.TupleNeeds); !slices.Equal(got, []string{"issue:" + second}) {
		t.Fatalf("replacement needs = %v", got)
	}
	if got := issueRelationTargets(t, database, issue, graphstore.TupleDuplicateOf); len(got) != 0 {
		t.Fatalf("cleared duplicate_of = %v", got)
	}
	var retracted bool
	if err := database.Pool.QueryRow(t.Context(), `select exists(select 1 from graph_tuples where from_kind = 'issue' and from_id = $1 and kind = 'needs' and to_id = $2 and not asserted)`, issue, first).Scan(&retracted); err != nil || !retracted {
		t.Fatalf("old dependency retracted = %t, err %v", retracted, err)
	}

	before := newestEventPayload[map[string]json.RawMessage](t, database, "issue.updated", issue)
	if _, old := before["blocked_by"]; old {
		t.Fatal("the issue event still answers blocked_by")
	}
	if _, held := before["needs"]; !held {
		t.Fatal("the issue event answers no needs")
	}
	// Fail the actual needs append, after the inline projection writes. Neither those rows,
	// the issue's changed title nor its event may survive that transaction.
	if _, err := database.Pool.Exec(t.Context(), `
		create function refuse_test_need() returns trigger language plpgsql as $$
		begin if new.from_kind = 'issue' and new.kind = 'needs' then
			raise exception 'injected issue relation failure'; end if; return new; end $$;
		create trigger refuse_test_need before insert on graph_tuples for each row execute function refuse_test_need()
	`); err != nil {
		t.Fatal(err)
	}
	old := readTestIssue(t, handler, issue)
	failed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"needs": []string{first}, "title": "A title that must roll back"}, "alice")
	if failed.Code < 500 {
		t.Fatalf("the injected failure answered %d %s", failed.Code, failed.Body.String())
	}
	after := readTestIssue(t, handler, issue)
	if after.Title != old.Title || after.LastSeq != old.LastSeq || !slices.Equal(after.Needs, old.Needs) {
		t.Fatalf("the failed write escaped its transaction: before %+v, after %+v", old, after)
	}
	if got := issueRelationTargets(t, database, issue, graphstore.TupleNeeds); !slices.Equal(got, []string{"issue:" + second}) {
		t.Fatalf("failed replacement changed the graph to %v", got)
	}
}

func TestIssueRelationSpellingRefusalsStoreNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "SPELL", 3)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues"
		before := readTestIssue(t, handler, keys[0])
		for _, call := range []struct {
			method, path string
			body         map[string]any
		}{
			{http.MethodPost, path, map[string]any{"project": "SPELL", "title": "Refused create", "force": true, "blocked_by": []string{keys[1]}}},
			{http.MethodPatch, path + "/" + keys[0], map[string]any{"title": "Refused rename", "blocked_by": []string{keys[1]}}},
		} {
			response := dispatchRequest(t, handler, call.method, call.path, call.body, "alice")
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "BLOCKED_BY_INPUT") || !strings.Contains(response.Body.String(), "needs") {
				t.Fatalf("%s old spelling: %d %s", version, response.Code, response.Body.String())
			}
		}
		after := readTestIssue(t, handler, keys[0])
		if after.Title != before.Title || after.LastSeq != before.LastSeq {
			t.Fatalf("%s refused patch changed the issue: before %+v, after %+v", version, before, after)
		}
		var refused int
		if err := database.Pool.QueryRow(t.Context(), `select
			(select count(*) from issues where title in ('Refused create', 'Refused rename')) +
			(select count(*) from issue_links where target_key = $1) +
			(select count(*) from graph_tuples where kind = 'needs' and to_kind = 'issue' and to_id = $1)`, keys[1]).Scan(&refused); err != nil || refused != 0 {
			t.Fatalf("%s refused writes stored %d rows or facts, err %v", version, refused, err)
		}
		for _, both := range []bool{false, true} {
			body := map[string]any{"project": "SPELL", "title": "A waiting issue", "force": true, "needs": []string{keys[1]}}
			if both {
				body["blocked_by"] = []string{keys[2]}
			}
			created := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("%s create, both=%t: %d %s", version, both, created.Code, created.Body.String())
			}
			key := decodeBody[model.Issue](t, created).Key
			delete(body, "project")
			delete(body, "title")
			delete(body, "force")
			response := dispatchRequest(t, handler, http.MethodPatch, path+"/"+key, body, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s patch, both=%t: %d %s", version, both, response.Code, response.Body.String())
			}
			if got := issueRelationTargets(t, database, key, graphstore.TupleNeeds); !slices.Equal(got, []string{"issue:" + keys[1]}) {
				t.Fatalf("%s both=%t stored facts %v", version, both, got)
			}
			var projected []string
			rows, err := database.Pool.Query(t.Context(), `select target_key from issue_links where issue_key = $1 order by target_key`, key)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var target string
				if err := rows.Scan(&target); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				projected = append(projected, target)
			}
			rows.Close()
			if err := rows.Err(); err != nil || !slices.Equal(projected, []string{keys[1]}) {
				t.Fatalf("%s both=%t projected %v, err %v", version, both, projected, err)
			}
		}
		// The next version's refusal must have a target no successful request named.
		keys[1], keys[2] = keys[2], keys[1]
	}
}

func TestFiledFromStatesTheLegacyItemsRealFacts(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "FILEF", 2)
	var id string
	if err := database.Pool.QueryRow(context.Background(), `insert into comments (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', 'An older conversation item.') returning id::text`, keys[0]).Scan(&id); err != nil {
		t.Fatal(err)
	}
	ref := "dispatch://" + keys[0] + "/comment/" + id
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[1], map[string]any{"filed_from": ref}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("file from the legacy comment: %d %s", response.Code, response.Body.String())
	}
	written := decodeBody[model.Issue](t, response)
	if written.FiledFrom == nil || *written.FiledFrom != ref {
		t.Fatalf("filed_from = %v, want %s", written.FiledFrom, ref)
	}
	if got := issueRelationTargets(t, database, keys[1], graphstore.TupleFiledFrom); !slices.Equal(got, []string{"comment:" + id}) {
		t.Fatalf("filed_from facts = %v", got)
	}
	var kind *string
	if err := database.Pool.QueryRow(t.Context(), `select node_kind from comments where id = $1::uuid`, id).Scan(&kind); err != nil || kind == nil || *kind != graphstore.KindComment {
		t.Fatalf("legacy source marker = %v, err %v", kind, err)
	}
	for _, value := range []string{ref + "#b-1", "dispatch://" + keys[1] + "/comment/" + id} {
		refused := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[1], map[string]any{"filed_from": value}, "alice")
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "FILED_FROM_INPUT") {
			t.Fatalf("noncanonical source %q: %d %s", value, refused.Code, refused.Body.String())
		}
	}
	cleared := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[1], map[string]any{"filed_from": nil}, "alice")
	if cleared.Code != http.StatusOK || len(issueRelationTargets(t, database, keys[1], graphstore.TupleFiledFrom)) != 0 {
		t.Fatalf("clear filed_from: %d %s", cleared.Code, cleared.Body.String())
	}
}

func TestIssueRelationReadsKeepNeedsAndDeployedArtifactFields(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "READREL", 2)
	patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"needs": []string{keys[1]}}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("set needs: %d %s", patched.Code, patched.Body.String())
	}
	requireNeeds := func(what string, fields map[string]json.RawMessage) {
		t.Helper()
		if old, present := fields["blocked_by"]; present {
			t.Errorf("%s answers blocked_by %s", what, old)
		}
		var needs []string
		if err := json.Unmarshal(fields["needs"], &needs); err != nil || !slices.Equal(needs, []string{keys[1]}) {
			t.Fatalf("%s answers needs %s, err %v", what, fields["needs"], err)
		}
	}
	for _, path := range []string{"/api/v1/issues/" + keys[0], "/api/v2/issues/" + keys[0] + "?exclude=artifacts"} {
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: %d %s", path, response.Code, response.Body.String())
		}
		fields := decodeBody[map[string]json.RawMessage](t, response)
		requireNeeds(path, fields)
		for _, member := range []string{"verification_artifact_id", "plan_artifact_id"} {
			var value string
			if err := json.Unmarshal(fields[member], &value); err != nil || string(fields[member]) == "null" {
				t.Errorf("%s no longer serves %s as a string: %s, err %v", path, member, fields[member], err)
			}
		}
	}
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=READREL", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list: %d %s", listed.Code, listed.Body.String())
	}
	found := false
	for _, fields := range decodeBody[[]map[string]json.RawMessage](t, listed) {
		var key string
		if err := json.Unmarshal(fields["key"], &key); err != nil {
			t.Fatal(err)
		}
		if key == keys[0] {
			found = true
			requireNeeds("the summary", fields)
		}
	}
	if !found {
		t.Fatal("the listing contains no waiting issue")
	}
	requireNeeds("the event", newestEventPayload[map[string]json.RawMessage](t, database, "issue.updated", keys[0]))
	if slices.Contains(model.GraphEdgeKinds, "blocked_by") || !slices.Contains(model.GraphEdgeKinds, "needs") {
		t.Fatalf("graph edge kinds = %v", model.GraphEdgeKinds)
	}
}

func TestDuplicateOfIsOneOtherIssueOfTheSameProject(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "DUPREL", 3)
	foreign := createListedIssues(t, handler, "DUPFOREIGN", 1)[0]
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "DUPREL", "title": "A duplicate", "force": true, "duplicate_of": keys[0],
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create duplicate: %d %s", created.Code, created.Body.String())
	}
	issue := decodeBody[model.Issue](t, created)
	for _, refused := range []any{issue.Key, foreign, "DUPREL-999", "", []string{keys[1]}} {
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"duplicate_of": refused}, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "DUPLICATE_OF_INPUT") {
			t.Fatalf("duplicate_of %v: %d %s", refused, response.Code, response.Body.String())
		}
		if got := issueRelationTargets(t, database, issue.Key, graphstore.TupleDuplicateOf); !slices.Equal(got, []string{"issue:" + keys[0]}) {
			t.Fatalf("refused duplicate_of changed facts to %v", got)
		}
	}
	for _, target := range []*string{&keys[1], nil} {
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"duplicate_of": target}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("replace duplicate: %d %s", response.Code, response.Body.String())
		}
		read := readTestIssue(t, handler, issue.Key)
		if !stringPointersEqual(read.DuplicateOf, target) {
			t.Fatalf("duplicate_of read = %v, want %v", read.DuplicateOf, target)
		}
		var want []string
		if target != nil {
			want = []string{"issue:" + *target}
		}
		if got := issueRelationTargets(t, database, issue.Key, graphstore.TupleDuplicateOf); !slices.Equal(got, want) {
			t.Fatalf("duplicate_of facts = %v, want %v", got, want)
		}
	}
}

func TestFiledFromTakesOnlyPublicConversationItemsOfTheProject(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "PUBLICF", 2)
	foreign := createListedIssues(t, handler, "FOREIGNF", 1)[0]
	comment := decodeBody[model.Comment](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+keys[0]+"/comments",
		map[string]any{"body": "File this work."}, "alice"))
	ask := createIssueAsk(t, handler, keys[0], "File this work?")
	message := createIssueMessage(t, handler, keys[0], map[string]any{"body": "This work needs its own issue."}, "alice")
	document := createProjectDocument(t, handler, "PUBLICF", "Notes", "# Notes\n")
	documentAsk := decodeBody[model.Ask](t, sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "File this note?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}, "actor": sessionActor(),
	}))
	for _, source := range []struct{ kind, id, ref string }{
		{"comment", comment.ID, "dispatch://" + keys[0] + "/comment/" + comment.ID},
		{"ask", ask, "dispatch://" + keys[0] + "/ask/" + ask},
		{"message", message.ID, "dispatch://" + keys[0] + "/message/" + message.ID},
		{"ask", documentAsk.ID, "dispatch://PUBLICF/artifact/" + document.Slug + "/ask/" + documentAsk.ID},
	} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "PUBLICF", "title": "Filed from " + source.kind, "force": true, "filed_from": source.ref,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create from %s: %d %s", source.ref, response.Code, response.Body.String())
		}
		created := decodeBody[model.Issue](t, response)
		read := readTestIssue(t, handler, created.Key)
		if read.FiledFrom == nil || *read.FiledFrom != source.ref {
			t.Fatalf("filed_from read = %v, want %s", read.FiledFrom, source.ref)
		}
		patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[1], map[string]any{"filed_from": source.ref}, "alice")
		if patched.Code != http.StatusOK {
			t.Fatalf("patch from %s: %d %s", source.ref, patched.Code, patched.Body.String())
		}
		for _, issue := range []string{created.Key, keys[1]} {
			if got := issueRelationTargets(t, database, issue, graphstore.TupleFiledFrom); !slices.Equal(got, []string{source.kind + ":" + source.id}) {
				t.Fatalf("%s filed_from facts = %v", issue, got)
			}
			var edges int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_edges
				where from_kind = 'issue' and from_id = $1 and kind = 'filed_from' and to_kind = $2 and to_id = $3`,
				issue, source.kind, source.id).Scan(&edges); err != nil || edges != 1 {
				t.Fatalf("%s filed_from graph edges = %d, err %v", issue, edges, err)
			}
		}
	}
	held := readTestIssue(t, handler, keys[1]).FiledFrom
	private := decodeBody[model.Comment](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+keys[0]+"/comments",
		map[string]any{"body": "Private words."}, "alice"))
	if _, err := database.Pool.Exec(t.Context(), `update graph_nodes set visibility = $3 where kind = $1 and id = $2`,
		graphstore.KindComment, private.ID, graphstore.VisibilityAuthor); err != nil {
		t.Fatal(err)
	}
	foreignComment := decodeBody[model.Comment](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+foreign+"/comments",
		map[string]any{"body": "Words from another project."}, "alice"))
	for _, ref := range []string{
		keys[0],
		"dispatch://" + keys[0] + "/comment/" + comment.ID + "#b-1",
		"dispatch://" + keys[1] + "/comment/" + comment.ID,
		"dispatch://" + keys[0] + "/comment/11111111-2222-4333-8444-555555555555",
		"dispatch://" + keys[0] + "/comment/" + private.ID,
		"dispatch://" + foreign + "/comment/" + foreignComment.ID,
		"dispatch://" + keys[0] + "/spec#b-1",
	} {
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[1], map[string]any{"filed_from": ref}, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "FILED_FROM_INPUT") {
			t.Fatalf("filed_from %s: %d %s", ref, response.Code, response.Body.String())
		}
		if read := readTestIssue(t, handler, keys[1]); !stringPointersEqual(read.FiledFrom, held) {
			t.Fatalf("refused source changed filed_from to %v, want %v", read.FiledFrom, held)
		}
	}
}

func TestFiledFromFailureRollsBackItsLegacySource(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "ROLLFILE", 2)
	var source string
	if err := database.Pool.QueryRow(t.Context(), `insert into comments (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', 'An older source.') returning id::text`, keys[0]).Scan(&source); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		create function refuse_test_filing() returns trigger language plpgsql as $$
		begin if new.from_kind = 'issue' and new.kind = 'filed_from' then
			raise exception 'injected filing relation failure'; end if; return new; end $$;
		create trigger refuse_test_filing before insert on graph_tuples for each row execute function refuse_test_filing()
	`); err != nil {
		t.Fatal(err)
	}
	before := readTestIssue(t, handler, keys[1])
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[1],
		map[string]any{"filed_from": "dispatch://" + keys[0] + "/comment/" + source}, "alice")
	if response.Code < 500 {
		t.Fatalf("the injected filing failure answered %d %s", response.Code, response.Body.String())
	}
	after := readTestIssue(t, handler, keys[1])
	if after.LastSeq != before.LastSeq || after.FiledFrom != nil {
		t.Fatalf("failed filing changed the issue: before %+v, after %+v", before, after)
	}
	var marker *string
	if err := database.Pool.QueryRow(t.Context(), `select node_kind from comments where id = $1::uuid`, source).Scan(&marker); err != nil || marker != nil {
		t.Fatalf("failed filing left source marker %v, err %v", marker, err)
	}
	var escaped int
	if err := database.Pool.QueryRow(t.Context(), `select
		(select count(*) from graph_nodes where kind = 'comment' and id = $1) +
		(select count(*) from graph_tuples where from_kind = 'comment' and from_id = $1) +
		(select count(*) from graph_tuples where from_kind = 'issue' and from_id = $2 and kind = 'filed_from')`,
		source, keys[1]).Scan(&escaped); err != nil || escaped != 0 {
		t.Fatalf("failed filing left %d graph rows, err %v", escaped, err)
	}
}

func TestNeedsGraphReadsFollowEachProjectionRow(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "PROJECTED", 3)
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"needs": keys[1:]}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("set needs: %d %s", response.Code, response.Body.String())
	}
	count := func(key string) int {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read count of %s: %d %s", key, response.Code, response.Body.String())
		}
		read := decodeBody[struct {
			Count *int `json:"referenced_by_count"`
		}](t, response)
		if read.Count == nil {
			t.Fatalf("%s answers no backlink count", key)
		}
		return *read.Count
	}
	first, second := count(keys[1]), count(keys[2])
	// A release before this writer can delete one projection without retracting its tuple.
	// The other projection must not keep that deleted pair in either the graph or its count.
	if _, err := database.Pool.Exec(t.Context(), `delete from issue_links where issue_key = $1 and target_key = $2`, keys[0], keys[1]); err != nil {
		t.Fatal(err)
	}
	if got := issueRelationTargets(t, database, keys[0], graphstore.TupleNeeds); len(got) != 2 {
		t.Fatalf("the historical tuple must still stand for this control, got %v", got)
	}
	for index, want := range []int{0, 1} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to=dispatch://"+keys[index+1]+"&kind=needs", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read needs graph: %d %s", response.Code, response.Body.String())
		}
		edges := decodeBody[struct {
			Edges []json.RawMessage `json:"edges"`
		}](t, response).Edges
		if len(edges) != want {
			t.Fatalf("%s has %d needs edges, want %d", keys[index+1], len(edges), want)
		}
	}
	if got := count(keys[1]); got != first-1 {
		t.Fatalf("the deleted pair still counts: got %d, want %d", got, first-1)
	}
	if got := count(keys[2]); got != second {
		t.Fatalf("the retained pair's count = %d, want %d", got, second)
	}
}
