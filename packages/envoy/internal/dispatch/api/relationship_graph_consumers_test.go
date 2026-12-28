package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type relationshipConsumer struct {
	route      apiRoute
	family     string
	member     *apiRoute
	ownerReads relationshipOwnerReads
}

func relationshipShapeContains(shape, wanted reflect.Type, visited map[reflect.Type]bool) bool {
	if shape == nil || visited[shape] {
		return false
	}
	if shape == wanted {
		return true
	}
	visited[shape] = true
	switch shape.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return relationshipShapeContains(shape.Elem(), wanted, visited)
	case reflect.Struct:
		for index := range shape.NumField() {
			field := shape.Field(index)
			if field.Tag.Get("json") == "-" {
				continue
			}
			if relationshipShapeContains(field.Type, wanted, visited) {
				return true
			}
		}
	}
	return false
}

func relationshipReaderFamilies(route apiRoute) []string {
	declared := route.shape()
	shapes := []reflect.Type{reflect.TypeOf(declared.Response)}
	for _, answer := range declared.Also {
		shapes = append(shapes, reflect.TypeOf(answer.Body))
	}
	contains := func(value any) bool {
		return slices.ContainsFunc(shapes, func(shape reflect.Type) bool {
			return relationshipShapeContains(shape, reflect.TypeOf(value), map[reflect.Type]bool{})
		})
	}
	var families []string
	for _, candidate := range []struct {
		name  string
		shape any
	}{
		{"graph", graphEdgeRead{}},
		{"targets", displaymodel.ReferenceTargets{}},
		{"targets", page[displaymodel.ReferenceTarget]{}},
		{"issue-references", model.ReferenceLink{}},
		{"issue-references", referenceLinkRead{}},
		{"artifact-references", model.OutgoingReference{}},
		{"artifact-references", artifactReferenceV2{}},
		{"block-links", model.BlockLink{}},
		{"architecture", model.ArchitectureTreeComponent{}},
		{"ask-count", model.Ask{}},
		{"ask-count", model.Event{}},
		{"open-asks", openAsksResponse{}},
		{"event-heads", eventPagesV2{}},
	} {
		if contains(candidate.shape) && !slices.Contains(families, candidate.name) {
			families = append(families, candidate.name)
		}
	}
	if contains(issueDetail{}) || contains(issueReadV2{}) {
		families = append(families, "issue-count")
	}
	return families
}

func relationshipConsumers(t *testing.T, tour *routeTour) []relationshipConsumer {
	t.Helper()
	routes := tour.served.routes()
	ownerReads := relationshipDeclaredOwnerReads(t, tour.database)
	var consumers []relationshipConsumer
	for _, route := range routes {
		if route.Method != http.MethodGet || strings.Contains(route.Pattern, "/_test") || strings.Contains(route.Pattern, "~test") {
			continue
		}
		for _, family := range relationshipReaderFamilies(route) {
			consumers = append(consumers, relationshipConsumer{route: route, family: family, ownerReads: ownerReads})
		}
		if !relationshipShapeContains(reflect.TypeOf(route.shape().Response), reflect.TypeOf(referenceRead{}), map[reflect.Type]bool{}) {
			continue
		}
		for _, memberName := range referenceReadRoutes {
			found := false
			for _, member := range routes {
				if relationshipRouteName(member) != memberName {
					continue
				}
				found = true
				for _, family := range relationshipReaderFamilies(member) {
					consumers = append(consumers, relationshipConsumer{route: route, family: family, member: new(member), ownerReads: ownerReads})
				}
			}
			if !found {
				t.Fatalf("mounted reference-read registry names absent member %s", memberName)
			}
		}
	}
	for _, family := range []string{"graph", "targets", "architecture", "issue-references", "artifact-references", "block-links", "ask-count", "issue-count", "open-asks", "event-heads"} {
		if !slices.ContainsFunc(consumers, func(consumer relationshipConsumer) bool { return consumer.family == family }) {
			t.Fatalf("the mounted response census lost the %s reader family", family)
		}
	}
	if len(consumers) == 0 {
		t.Fatal("the mounted response shapes declare no relationship consumers")
	}
	return consumers
}

func (consumer relationshipConsumer) reader() apiRoute {
	if consumer.member != nil {
		return *consumer.member
	}
	return consumer.route
}

func (consumer relationshipConsumer) name() string {
	name := relationshipRouteName(consumer.route)
	if consumer.member != nil {
		name += "/" + relationshipRouteName(*consumer.member)
	}
	return name + "/" + consumer.family
}

func relationshipConsumerGet(t *testing.T, tour *routeTour, consumer relationshipConsumer, path, login string) *httptest.ResponseRecorder {
	t.Helper()
	response, _ := relationshipConsumerRead(t, tour, consumer, path, login)
	return response
}

func relationshipConsumerRead(t *testing.T, tour *routeTour, consumer relationshipConsumer, path, login string) (*httptest.ResponseRecorder, json.RawMessage) {
	t.Helper()
	if consumer.member != nil {
		path = consumer.route.Pattern + "?" + url.Values{"read": {path}}.Encode()
	}
	observation := &relationshipSQLObservation{}
	response := tour.serve(relationshipObservedRequest(newDispatchRequest(t, http.MethodGet, path, nil, login), observation))
	if response.Code < http.StatusBadRequest || response.Code == http.StatusNotFound {
		observation.requireDeclared(t, consumer.reader(), consumer.ownerReads, login, false)
	}
	observation.mu.Lock()
	for _, state := range observation.states {
		if strings.Contains(login, "-limited@") && state.Viewer.Open {
			t.Errorf("%s installed an open viewer for %s", consumer.name(), login)
		}
		if strings.HasPrefix(login, "arm-outside") && slices.Contains(state.Viewer.Sees, "ARMHIDDEN") {
			t.Errorf("%s installed ARMHIDDEN for %s", consumer.name(), login)
		}
	}
	observation.mu.Unlock()
	if consumer.member == nil {
		return response, response.Body.Bytes()
	}
	if response.Code != http.StatusOK {
		t.Fatalf("%s as %s: %d %s", path, login, response.Code, response.Body.String())
	}
	var rows struct {
		Items []referenceRead `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil || len(rows.Items) != 1 {
		t.Fatalf("%s did not answer its one real member: %v %s", path, err, response.Body.String())
	}
	member := httptest.NewRecorder()
	member.Code = rows.Items[0].Status
	member.Body.Write(rows.Items[0].Body)
	if rows.Items[0].RetryAfter != "" {
		member.Header().Set("Retry-After", rows.Items[0].RetryAfter)
	}
	return member, response.Body.Bytes()
}

func relationshipArmReader(t *testing.T, tour *routeTour, authorized, open bool) string {
	t.Helper()
	login, kind := "arm-outside", "full"
	if authorized {
		login = "arm-authorized"
	}
	if !open {
		login += "-limited"
		kind = "restricted"
	}
	login += "@example.com"
	for _, project := range []string{"CORE", "ARMREAD"} {
		seedMember(t, tour.database, tour.served.deps, login, kind, project)
	}
	if authorized {
		seedMember(t, tour.database, tour.served.deps, login, kind, "ARMHIDDEN")
	}
	return login
}

type relationshipConsumerProbe struct {
	arm                  refstest.GraphArmFixture
	source, target       model.GraphNode
	issue, document, ask string
	sourceIssue          string
	parent               model.GraphNode
	family               string
	before               int
	// hiddenSource is true of a count's target that an item of ARMHIDDEN points at too.
	hiddenSource bool
}

// counted is how many sources of the probe a reader counts, with that end of it hidden.
func (probe relationshipConsumerProbe) counted(hiddenEnd string, visible bool) int {
	switch {
	case visible && probe.hiddenSource:
		return 2
	case visible, hiddenEnd == "source" && probe.hiddenSource:
		return 1
	}
	return 0
}

// relationshipHiddenSources writes the items of one issue of ARMHIDDEN and answers, by the table of a citation, the one
// that can hold it. A count reads the projects of the link's own row, which hiding the node of its source leaves as they are.
func relationshipHiddenSources(t *testing.T, tour *routeTour) map[string]refstest.GraphArmFixture {
	t.Helper()
	issue := createdIssue(t, "file the issue of the hidden sources", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "ARMHIDDEN", "title": "Hidden sources", "spec": "A hidden passage.\n", "force": true,
	}, "alice"))
	awaitSettledDocuments(t, tour.database)
	comment := createReferenceAPIComment(t, tour.handler, issue.Key, "A hidden comment.").ID
	ask := createReferenceAPIAsk(t, tour.handler, issue.Key, "Which hidden question is this?").ID
	read := func(what, statement, argument string) string {
		t.Helper()
		var id string
		if err := tour.database.Pool.QueryRow(t.Context(), statement, argument).Scan(&id); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return id
	}
	message := read("post the hidden message", `insert into messages (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', 'A hidden message.') returning id::text`, issue.Key)
	sources := map[string]refstest.GraphArmFixture{}
	for _, source := range []struct{ table, kind, id string }{
		{"refs", "comment", comment},
		{"block_refs", "block", read("read the block of the hidden document", `select b.node_id from document_blocks b
			join artifacts a on a.id = b.artifact_id where a.issue_key = $1 and a.is_primary order by b.node_id limit 1`, issue.Key)},
		{"comment_block_refs", "comment_block", read("read the block of the hidden comment",
			`select node_id from comment_blocks where comment_id = $1::uuid order by position limit 1`, comment)},
		{"message_block_refs", "message_block", read("write the block of the hidden message", `insert into message_blocks
			(message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			values ($1::uuid, 'b1', 'message/' || $1 || '#b1', 0, 'paragraph', 'sha', 'excerpt', now(), now()) returning node_id`, message)},
		{"ask_block_refs", "ask_block", read("read the part of the hidden question",
			`select node_id from ask_blocks where ask_id = $1::uuid order by position limit 1`, ask)},
	} {
		sources[source.table] = refstest.GraphArmFixture{Table: source.table, FromKind: source.kind, FromID: source.id, Kind: "mentions"}
	}
	return sources
}

func relationshipCompleteSeed(t *testing.T, tour *routeTour) {
	t.Helper()
	ctx := t.Context()
	tx, err := tour.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	rows, err := tx.Query(ctx, `select `+docs.AskColumns+`, coalesce(spec.id::text, '')
		from asks a left join artifacts spec on spec.issue_key = a.issue_key and spec.is_primary
		where not `+events.AskOpenedEventExistsSQL+` order by a.created_at, a.id`)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
		var spec string
		ask, err := docs.ScanAsk(row, &spec)
		return ownerOf(ask.IssueKey, ask.ArtifactID).event("ask.opened", ask.Author,
			model.NewAskEventPayload(ask, model.ReferenceChanges{}, refs.AskScopeOf(ask, spec))), err
	})
	if err != nil {
		t.Fatalf("read the seeded asks that no event opened: %v", err)
	}
	broker := tour.served.deps.Events
	if err := broker.LockOwners(ctx, tx, opened...); err != nil {
		t.Fatal(err)
	}
	for _, event := range opened {
		if _, err := broker.Append(ctx, tx, event); err != nil {
			t.Fatalf("open a seeded ask: %v", err)
		}
	}
	rows, err = tx.Query(ctx, `select a.id::text from artifacts a
		where a.kind = 'doc' and not exists (select from artifact_versions v where v.artifact_id = a.id)`)
	if err != nil {
		t.Fatal(err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, document := range documents {
		rows, err := tx.Query(ctx, `select block_id, type, excerpt from document_blocks
			where artifact_id = $1::uuid order by block_id`, document)
		if err != nil {
			t.Fatal(err)
		}
		tree := &pmdoc.Node{Type: "doc"}
		var id, kind, words string
		_, err = pgx.ForEachRow(rows, []any{&id, &kind, &words}, func() error {
			tree.Children = append(tree.Children, &pmdoc.Node{Type: kind, Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(id)},
				Children: []*pmdoc.Node{{Type: "text", Text: words}}})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		markdown, blocks, err := pmdoc.RenderWithBlockOffsets(tree)
		if err != nil {
			t.Fatal(err)
		}
		statement, args, err := versions.Insert(versions.InsertParams{
			Columns: "artifact_id, number, authors", Values: `$1::uuid, 1, '[{"kind":"user","id":"alice"}]'`,
			Args: []any{document}, Markdown: markdown, SchemaVersion: pmdoc.SchemaVersion(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write the first version of a seeded document: %v", err)
		}
		for _, block := range blocks {
			body := markdown[block.From:block.To]
			if _, err := tx.Exec(ctx, `insert into document_block_texts (artifact_id, block_id, version, text)
				values ($1::uuid, $2, 1, $3)`, document, block.ID, body); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `update document_blocks set text_sha256 = $3
				where artifact_id = $1::uuid and block_id = $2`, document, block.ID, refs.BlockTextSum(body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := tx.Exec(ctx, `with indexed as (
		insert into document_indexed_versions (artifact_id, version)
		select id, 1 from artifacts where id = any($1::uuid[]) returning artifact_id
	) update document_block_versions set version = 1, store_version = 1, windows_owed_at = null
		where artifact_id in (select artifact_id from indexed)`, documents); err != nil {
		t.Fatalf("stand the seeded blocks at the first version: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func relationshipGraphConsumerProofs(t *testing.T) {
	t.Helper()
	tour := newRouteTour(t)
	arms := refstest.SeedGraphArms(t, tour.database)
	relationshipCompleteSeed(t, tour)
	createTestProject(t, tour.handler, "ARMHIDDEN", "ARMREAD")
	seedExec(t, tour.database, "hide the independent consumer endpoint project", `update projects set owner = 'alice', visibility = 'private' where key = 'ARMHIDDEN'`)
	consumers := relationshipConsumers(t, tour)
	for _, authorized := range []bool{false, true} {
		for _, open := range []bool{false, true} {
			relationshipArmReader(t, tour, authorized, open)
		}
	}
	t.Run("projected-totals-and-event-headers", func(t *testing.T) {
		relationshipProjectionProofs(t, tour, consumers)
	})
	hiddenSources := relationshipHiddenSources(t, tour)
	for index, arm := range arms {
		t.Run(fmt.Sprintf("arm-%02d-%s-%s", index+1, arm.Table, arm.Kind), func(t *testing.T) {
			probes := relationshipConsumerProbes(t, tour, arm, index, hiddenSources)
			for _, consumer := range consumers {
				needed := relationshipConsumerApplies(consumer.family, arm)
				found := consumer.family == "architecture" && needed
				for _, probe := range probes {
					found = found || probe.family == consumer.family
				}
				if consumer.family != "graph" && consumer.family != "targets" && needed && !found {
					t.Fatalf("missing applicable graph arm/consumer pair: %+v / %s", arm, consumer.name())
				}
			}
			for _, consumer := range consumers {
				if consumer.family == "graph" || consumer.family == "targets" {
					continue
				}
				t.Run(consumer.name(), func(t *testing.T) {
					if consumer.family == "open-asks" || consumer.family == "event-heads" {
						t.Log("not applicable: this projection carries ask totals or event headers, never reference edges or backlink counts")
						return
					}
					if consumer.family == "architecture" {
						if arm.Table == "components" || arm.Table == "component_depends" || arm.Table == "issue_component_members" {
							relationshipArchitectureArm(t, tour, consumer, arm)
						} else {
							t.Logf("not applicable: architecture returns component containment, dependencies and issue membership, not %s %s -> %s", arm.Kind, arm.FromKind, arm.ToKind)
						}
						return
					}
					applicable := 0
					for _, probe := range probes {
						if probe.family != consumer.family {
							continue
						}
						if reason := relationshipProbeInapplicable(consumer, probe); reason != "" {
							t.Log("not applicable: " + reason)
							continue
						}
						applicable++
						relationshipRunConsumerProbe(t, tour, consumer, probe)
					}
					if applicable == 0 {
						if relationshipConsumerApplies(consumer.family, arm) {
							t.Fatalf("applicable pair executed no mounted proof: %+v / %s", arm, consumer.name())
						}
						t.Logf("not applicable: %s", relationshipArmInapplicable(consumer.family, arm))
					}
				})
			}
		})
	}
}

func relationshipArmInapplicable(family string, arm refstest.GraphArmFixture) string {
	switch family {
	case "ask-count", "open-asks", "event-heads":
		return fmt.Sprintf("%s/%s is a structural %s -> %s relation; ask backlinks exclude replies_to and part_of, and other fixed target kinds cannot name an ask or a current ask part", arm.Table, arm.Kind, arm.FromKind, arm.ToKind)
	case "issue-count":
		return fmt.Sprintf("%s/%s has fixed target kind %s, not issue", arm.Table, arm.Kind, arm.ToKind)
	case "issue-references":
		return fmt.Sprintf("issue closures read citation rows of refs and the four block-reference tables; %s/%s is a structural relation, not a citation", arm.Table, arm.Kind)
	case "artifact-references":
		return fmt.Sprintf("document references expose artifact-source mentions and whole-item incoming mentions, not %s/%s from %s to %s; block sources are not whole-item rows", arm.Table, arm.Kind, arm.FromKind, arm.ToKind)
	case "block-links":
		return fmt.Sprintf("block-links reads block_refs from a document block to another document block, including its tuple-backed projection; %s/%s has no such document-block pair", arm.Table, arm.Kind)
	default:
		panic("mounted relationship consumer has no applicability rule: " + family)
	}
}

func relationshipConsumerApplies(family string, arm refstest.GraphArmFixture) bool {
	switch family {
	case "graph", "targets":
		return true
	case "architecture":
		return slices.Contains([]string{"components", "component_depends", "issue_component_members"}, arm.Table)
	case "ask-count":
		return relationshipMentionArm(arm)
	case "open-asks", "event-heads":
		return false
	case "issue-count":
		return relationshipMentionArm(arm) || arm.ToKind == "issue"
	case "issue-references":
		return relationshipMentionArm(arm)
	case "artifact-references":
		return arm.Table == "refs" || arm.Table == "ask_block_refs"
	case "block-links":
		return arm.Table == "block_refs" || arm.Table == "graph_tuples" && arm.FromKind != "lens_block"
	default:
		panic("mounted relationship consumer has no applicability rule: " + family)
	}
}

func relationshipProbeInapplicable(consumer relationshipConsumer, probe relationshipConsumerProbe) string {
	pattern := relationshipRouteSuffix(consumer.reader())
	if consumer.family == "ask-count" {
		switch pattern {
		case "/artifacts/{id}/asks", "/artifacts/{id}/events":
			if probe.document == "" {
				return "this route reads only a project document's asks or events, not an issue's ask"
			}
		case "/issues/{key}", "/issues/{key}/asks", "/issues/{key}/events", "/issues/{key}/decisions":
			if probe.issue == "" {
				return "this route reads only asks of its path issue, not a project document's ask"
			}
		}
	}
	if consumer.family == "event-heads" && probe.issue == "" {
		return "event pages have issue owners only and project only seq, type, created_at and actor; they have no payload or backlink count"
	}
	return ""
}

func relationshipRouteSuffix(route apiRoute) string {
	return strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
}

func relationshipNode(t *testing.T, tour *routeTour, kind, id string, target bool) model.GraphNode {
	t.Helper()
	node, found, err := refs.Node(t.Context(), tour.database.Pool, recordedReader(t, tour.database.Pool, model.Actor{Kind: "user", ID: "alice"}), kind, id, target)
	if err != nil || !found {
		t.Fatalf("consumer fixture endpoint %s/%s is not resolvable: %v", kind, id, err)
	}
	storedKind, storedID := refs.StoredKindOf(kind), node.ID
	if storedKind == "artifact" {
		if err := tour.database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1::uuid`, node.ID).Scan(&storedID); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := tour.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `insert into graph_nodes (kind, id, supertag, visibility, state, project_key, made_at, made_by, source_event)
		values ($1, $2, $1, 'project', 'live', nullif($3, ''), now(), '{"kind":"user","id":"alice"}', 0)
		on conflict (kind, id) do nothing`, storedKind, storedID, node.Project); err != nil {
		t.Fatal(err)
	}
	if err := store.CopyKeys(t.Context(), tx, "graph_nodes", map[string]any{"kind": storedKind, "id": storedID}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return node
}

func relationshipMentionArm(arm refstest.GraphArmFixture) bool {
	return arm.Kind == "mentions" || arm.Table == "graph_tuples" && arm.FromKind != "lens_block"
}

func relationshipConsumerProbes(t *testing.T, tour *routeTour, arm refstest.GraphArmFixture, index int, hiddenSources map[string]refstest.GraphArmFixture) []relationshipConsumerProbe {
	t.Helper()
	var probes []relationshipConsumerProbe
	if relationshipMentionArm(arm) {
		source := arm
		if arm.Table == "graph_tuples" {
			source.FromKind, source.FromID, source.Kind = "block", relationshipTupleBlock(t, tour), "mentions"
		}
		hidden, hiddenSource := hiddenSources[arm.Table]
		issue := createdIssue(t, "create the independent consumer ask owner", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "ARMREAD", "title": "Block index", "spec": ":::ask{#consumer}\nWhich reader sees this edge?\n:::\n", "force": true,
		}, "alice"))
		waitForOpenQuestions(t, tour.handler, issue.Key, 1)
		awaitSettledDocuments(t, tour.database)
		ask := blockAskID(t, tour.handler, issue.Key, "consumer")
		document := createProjectDocument(t, tour.handler, "ARMREAD", fmt.Sprintf("Consumer %d", index), "Consumer target words.")
		opened := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{"question": "Which document reader sees this edge?"}, "alice")
		if opened.Code != http.StatusCreated {
			t.Fatalf("open consumer document ask: %d %s", opened.Code, opened.Body.String())
		}
		documentAsk := decodeBody[writtenRecord](t, opened).ID
		for _, target := range []struct{ ask, issue, document string }{{ask, issue.Key, ""}, {documentAsk, "", document.ID}} {
			relationshipInsertMention(t, tour, source, "ask", target.ask, false)
			if hiddenSource {
				relationshipInsertMention(t, tour, hidden, "ask", target.ask, false)
			}
			probes = append(probes, relationshipConsumerProbe{arm: source, source: relationshipNode(t, tour, source.FromKind, source.FromID, false), target: relationshipNode(t, tour, "ask", target.ask, true), issue: target.issue, document: target.document, ask: target.ask, family: "ask-count", hiddenSource: hiddenSource})
		}
		countIssue := createReferenceAPIIssue(t, tour.handler, "ARMREAD")
		before := relationshipViewCount(t, tour, "issue", countIssue.Key)
		relationshipInsertMention(t, tour, source, "issue", countIssue.Key, false)
		if hiddenSource {
			relationshipInsertMention(t, tour, hidden, "issue", countIssue.Key, false)
		}
		probes = append(probes, relationshipConsumerProbe{arm: source, source: relationshipNode(t, tour, source.FromKind, source.FromID, false), target: relationshipNode(t, tour, "issue", countIssue.Key, true), issue: countIssue.Key, family: "issue-count", before: before, hiddenSource: hiddenSource})
		{
			closureIssue := createReferenceAPIIssue(t, tour.handler, "ARMREAD")
			far := uploadDocument(t, tour.handler, "/api/v1/issues/"+closureIssue.Key, fmt.Sprintf("closure-%d.md", index), "The far citation target.")
			var farRef string
			if err := tour.database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1::uuid`, far.Artifact.ID).Scan(&farRef); err != nil {
				t.Fatal(err)
			}
			relationshipInsertMention(t, tour, source, "artifact", farRef, true)
			parent := relationshipCitationParent(t, tour, source)
			probes = append(probes, relationshipConsumerProbe{arm: source, source: relationshipNode(t, tour, source.FromKind, source.FromID, false), target: relationshipNode(t, tour, "artifact", farRef, true), issue: closureIssue.Key, document: far.Artifact.ID, sourceIssue: "CORE-1", parent: parent, family: "issue-references"})
			if arm.Table == "refs" {
				var spec string
				if err := tour.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = 'CORE-1' and is_primary`).Scan(&spec); err != nil {
					t.Fatal(err)
				}
				artifactSource := source
				artifactSource.FromKind, artifactSource.FromID = "artifact", spec
				artifactTarget := createProjectDocument(t, tour.handler, "ARMREAD", fmt.Sprintf("Artifact consumer %d", index), "An independent artifact-reference target.")
				var artifactRef string
				if err := tour.database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1::uuid`, artifactTarget.ID).Scan(&artifactRef); err != nil {
					t.Fatal(err)
				}
				relationshipInsertMention(t, tour, artifactSource, "artifact", artifactRef, false)
				probes = append(probes, relationshipConsumerProbe{arm: artifactSource, source: relationshipNode(t, tour, "artifact", spec, false), target: relationshipNode(t, tour, "artifact", artifactRef, true), document: artifactTarget.ID, family: "artifact-references"})
			}
			if arm.Table == "refs" || arm.Table == "ask_block_refs" {
				probes = append(probes, relationshipConsumerProbe{arm: source, source: relationshipNode(t, tour, source.FromKind, source.FromID, false), target: relationshipNode(t, tour, "artifact", farRef, true), document: far.Artifact.ID, parent: parent, family: "artifact-references"})
			}
		}
	}
	if arm.ToKind == "issue" && arm.Kind != "mentions" {
		issue := createReferenceAPIIssue(t, tour.handler, "ARMREAD")
		before := relationshipViewCount(t, tour, "issue", issue.Key)
		source, hiddenSource := arm, arm.Table == "issues" || arm.Table == "issue_links"
		file := func(what, title, member string, value any) string {
			t.Helper()
			var visible string
			for _, project := range []string{"ARMHIDDEN", "ARMREAD"} {
				visible = createdIssue(t, what+" in "+project, dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": title, member: value, "force": true}, "alice")).Key
			}
			return visible
		}
		switch arm.Table {
		case "issues":
			source.FromID = file("create the independently counted child", "Counted child", "parent", issue.Key)
		case "issue_links":
			source.FromID = file("create the independently counted blocker", "Counted blocker", "blocked_by", []string{issue.Key})
		case "artifacts":
			document := uploadDocument(t, tour.handler, "/api/v1/issues/"+issue.Key, fmt.Sprintf("attachment-%d.md", index), "An independently counted attachment.")
			source.FromID = document.Artifact.ID
		case "graph_tuples":
			seedExec(t, tour.database, "place the counted lens", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ($1, $2, $3, 'issue', $4, now(), '{"kind":"user","id":"alice"}', 0, true)`, arm.FromKind, arm.FromID, arm.Kind, issue.Key)
		default:
			t.Fatalf("issue-targeting arm has no real source writer: %+v", arm)
		}
		probes = append(probes, relationshipConsumerProbe{arm: source, source: relationshipNode(t, tour, source.FromKind, source.FromID, false), target: relationshipNode(t, tour, "issue", issue.Key, true), issue: issue.Key, family: "issue-count", before: before, hiddenSource: hiddenSource})
	}
	if arm.Table == "block_refs" || arm.Table == "graph_tuples" && arm.FromKind != "lens_block" {
		source := arm
		if arm.Table == "graph_tuples" {
			source.FromKind, source.FromID, source.Kind = "block", relationshipTupleBlock(t, tour), "mentions"
			target := relationshipNotesBlock(t, tour)
			seedExec(t, tour.database, "carry the tuple-backed document pair", `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
				select artifact_id, block_id, node_id, 'block', $2, 'mentions', 1, 'block', node_id from document_blocks where node_id = $1`, source.FromID, target)
			seedExec(t, tour.database, "state the tuple-backed document pair", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ('block', $1, 'mentions', 'block', $2, now(), '{"kind":"user","id":"alice"}', 0, true)`, source.FromID, target)
		}
		probes = append(probes, relationshipConsumerProbe{arm: source, source: relationshipNode(t, tour, "block", source.FromID, false), target: relationshipNode(t, tour, "block", relationshipNotesBlock(t, tour), true), family: "block-links"})
	}
	return probes
}

func relationshipViewCount(t *testing.T, tour *routeTour, kind, id string) int {
	t.Helper()
	var count int
	if err := tour.database.Pool.QueryRow(t.Context(), refstest.ViewBacklinkCountSQL("graph_edges", kind, false), kind, []string{id}, refs.ResolvableKinds()).Scan(new(string), &count); err != nil && err != pgx.ErrNoRows {
		t.Fatal(err)
	}
	return count
}

func relationshipInsertMention(t *testing.T, tour *routeTour, arm refstest.GraphArmFixture, kind, id string, mirror bool) {
	t.Helper()
	var statement string
	switch arm.Table {
	case "refs":
		statement = `insert into refs (from_kind, from_id, kind, to_kind, to_id) values ($1, $2, 'mentions', $3, $4)`
	case "block_refs", "graph_tuples":
		statement = `insert into block_refs (artifact_id, block_id, from_node, kind, to_kind, to_id, created_version, node_kind, node_address)
			select b.artifact_id, b.block_id, b.node_id, 'mentions', $3, $4, 1, b.node_kind, b.node_address from document_blocks b where b.node_id = $2 and $1 = 'block'`
	case "comment_block_refs":
		statement = `insert into comment_block_refs (comment_id, block_id, from_node, kind, to_kind, to_id) select comment_id, block_id, node_id, 'mentions', $3, $4 from comment_blocks where node_id = $2 and $1 = 'comment_block'`
	case "message_block_refs":
		statement = `insert into message_block_refs (message_id, block_id, from_node, kind, to_kind, to_id) select message_id, block_id, node_id, 'mentions', $3, $4 from message_blocks where node_id = $2 and $1 = 'message_block'`
	case "ask_block_refs":
		statement = `insert into ask_block_refs (ask_id, block_id, from_node, kind, to_kind, to_id) select ask_id, block_id, node_id, 'mentions', $3, $4 from ask_blocks where node_id = $2 and $1 = 'ask_block'`
	default:
		t.Fatalf("no citation writer for %+v", arm)
	}
	written, err := tour.database.Pool.Exec(t.Context(), statement, arm.FromKind, arm.FromID, kind, id)
	if err != nil || written.RowsAffected() != 1 {
		t.Fatalf("seed %s citation %s/%s -> %s/%s: rows=%d err=%v", arm.Table, arm.FromKind, arm.FromID, kind, id, written.RowsAffected(), err)
	}
	if arm.FromKind == "block" {
		// A count takes the row of a block that has a node only beside the tuple that states the same citation.
		seedExec(t, tour.database, "state the counted block citation", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select b.node_kind, b.node_address, 'mentions', $2, $3, now(), '{"kind":"user","id":"alice"}', 0, true from document_blocks b where b.node_id = $1 and b.node_kind is not null`, arm.FromID, kind, id)
	}
	if mirror && arm.Table != "refs" && arm.Table != "ask_block_refs" {
		parent := relationshipCitationParent(t, tour, arm)
		seedExec(t, tour.database, "retain the canonical whole-item citation", `insert into refs (from_kind, from_id, kind, to_kind, to_id) values ($1, $2, 'mentions', $3, $4)`, parent.Kind, parent.ID, kind, id)
	}
}

func relationshipCitationParent(t *testing.T, tour *routeTour, arm refstest.GraphArmFixture) model.GraphNode {
	t.Helper()
	kind, id := arm.FromKind, arm.FromID
	if kind == "block" {
		kind = "artifact"
		if err := tour.database.Pool.QueryRow(t.Context(), `select artifact_id::text from document_blocks where node_id = $1`, id).Scan(&id); err != nil {
			t.Fatal(err)
		}
	} else if strings.HasSuffix(kind, "_block") {
		kind = strings.TrimSuffix(kind, "_block")
		id = strings.Split(strings.TrimPrefix(id, kind+"/"), "#")[0]
	}
	return relationshipNode(t, tour, kind, id, false)
}

func relationshipRunConsumerProbe(t *testing.T, tour *routeTour, consumer relationshipConsumer, probe relationshipConsumerProbe) {
	t.Helper()
	// A project hides an attached document together with its issue, so no reader misses the one and sees the other.
	attached := probe.arm.Table == "artifacts"
	ends := []string{"source", "target"}
	if attached {
		ends = []string{"target"}
	}
	hide := func(t *testing.T, node model.GraphNode) func() {
		t.Helper()
		return relationshipHideEndpoint(t, tour.database, relationshipStorageKind(node), node.ID)
	}
	for _, end := range ends {
		t.Run(end+"/"+probe.target.ID, func(t *testing.T) {
			if end == "source" && !probe.hiddenSource || attached {
				defer hide(t, probe.source)()
			}
			if end == "target" {
				defer hide(t, probe.target)()
			}
			for _, reader := range []struct {
				name             string
				authorized, open bool
			}{{"authorized-full", true, true}, {"authorized-limited", true, false}, {"outside-full", false, true}, {"outside-limited", false, false}} {
				t.Run(reader.name, func(t *testing.T) {
					login := "arm-outside"
					if reader.authorized {
						login = "arm-authorized"
					}
					if !reader.open {
						login += "-limited"
					}
					relationshipReadConsumerProbe(t, tour, consumer, probe, login+"@example.com", end, reader.authorized)
				})
			}
		})
	}
}

func relationshipStorageKind(node model.GraphNode) string {
	if node.Kind == "block" && node.Parent != nil && slices.Contains([]string{"ask", "comment", "message"}, node.Parent.Kind) {
		return node.Parent.Kind + "_block"
	}
	return node.Kind
}

func relationshipReadConsumerProbe(t *testing.T, tour *routeTour, consumer relationshipConsumer, probe relationshipConsumerProbe, login, hiddenEnd string, visible bool) {
	t.Helper()
	route := consumer.reader()
	path := strings.NewReplacer("{key}", probe.issue, "{id}", probe.ask).Replace(route.Pattern)
	query := url.Values{}
	switch consumer.family {
	case "issue-count":
		if route.Version == apiV2 {
			query.Set("include", "referenced_by_count")
		}
	case "ask-count", "open-asks", "event-heads":
		pattern := relationshipRouteSuffix(route)
		if strings.HasPrefix(pattern, "/artifacts/") {
			path = strings.ReplaceAll(route.Pattern, "{id}", probe.document)
		}
		switch pattern {
		case "/asks":
			query.Set("project", "ARMREAD")
			query.Set("limit", "200")
		case "/me/inbox":
			query.Set("waiting_on", "anyone")
		case "/issues/{key}":
			if route.Version == apiV2 {
				query.Set("include", "open_asks")
			}
		case "/issues/{key}/decisions":
			if route.Version == apiV2 {
				query.Set("include", "open_questions")
			}
		case "/events/log", "/events":
			query.Set("limit", "1000")
		case "/events/pages":
			query.Set("issue", probe.issue)
		case "/issues/{key}/events":
			query.Set("limit", "199")
			if hiddenEnd == "target" {
				query.Set("limit", "200")
			}
		case "/issues/{key}/asks":
			if route.Version == apiV1 {
				query.Set("order", "activity")
				query.Set("limit", "100")
			} else {
				query.Set("limit", "200")
			}
		case "/asks/{id}", "/artifacts/{id}/asks", "/inbox", "/artifacts/{id}/events":
		default:
			t.Fatalf("mounted ask/count response has no consumer request: %s", consumer.name())
		}
	case "issue-references":
		directions := []string{"links", "linked_from", "members"}
		if probe.arm.Table == "comment_block_refs" || probe.arm.Table == "message_block_refs" {
			directions = []string{"linked_from"}
			t.Log("the outgoing closure reads this item's refs row, not its block-reference row; the inbound closure reads the block-reference arm")
		}
		for _, direction := range directions {
			key, expected := probe.sourceIssue, probe.target
			if direction == "linked_from" {
				key, expected = probe.issue, probe.parent
			}
			path := strings.ReplaceAll(route.Pattern, "{key}", key)
			kind := probe.arm.Kind
			if route.Version == apiV2 {
				path += "?" + url.Values{"relation": {direction}, "limit": {"200"}}.Encode()
			} else if direction == "members" {
				kind = ""
			}
			answer := relationshipConsumerGet(t, tour, consumer, path, login)
			relationshipRequireReferenceIdentity(t, consumer, answer, direction, expected, kind, visible)
			if route.Version == apiV1 && direction == "linked_from" {
				counted := relationshipConsumerGet(t, tour, consumer, path+"?counts=only", login)
				var counts struct {
					Incoming *int `json:"referenced_by_count"`
				}
				if counted.Code != http.StatusOK || json.Unmarshal(counted.Body.Bytes(), &counts) != nil || counts.Incoming == nil {
					t.Fatalf("%s has no reference disclosure count: %d %s", path, counted.Code, counted.Body.String())
				}
				want := 0
				if visible {
					want = 1
				}
				if *counts.Incoming != want {
					t.Errorf("%s incoming count=%d want=%d for the seeded citation: %s", path, *counts.Incoming, want, counted.Body.String())
				}
				paged := relationshipConsumerGet(t, tour, consumer, path+"?direction=in&limit=200", login)
				var rows struct {
					Items []struct {
						Row model.ReferenceLink `json:"row"`
					} `json:"items"`
					Total int `json:"total"`
				}
				if paged.Code != http.StatusOK || json.Unmarshal(paged.Body.Bytes(), &rows) != nil || rows.Total != want || len(rows.Items) != want {
					t.Fatalf("%s incoming disclosure lost the citation/count identity: %d %s", path, paged.Code, paged.Body.String())
				}
				if visible && rows.Items[0].Row.Node.ID != expected.ID {
					t.Errorf("%s incoming disclosure names %s, want %s", path, rows.Items[0].Row.Node.ID, expected.ID)
				}
			}
		}
		return
	case "artifact-references":
		directions := []string{"in"}
		if probe.arm.FromKind == "artifact" {
			directions = append(directions, "out")
		}
		for _, direction := range directions {
			id, expected := probe.document, probe.source
			if probe.parent.ID != "" {
				expected = probe.parent
			}
			if direction == "out" {
				id, expected = probe.source.ID, probe.target
			}
			path := strings.ReplaceAll(route.Pattern, "{id}", id)
			if route.Version == apiV2 {
				path += "?" + url.Values{"direction": {direction}, "limit": {"200"}}.Encode()
			}
			answer := relationshipConsumerGet(t, tour, consumer, path, login)
			member := "referenced_by"
			if direction == "out" {
				member = "outgoing"
			}
			relationshipRequireReferenceIdentity(t, consumer, answer, member, expected, "", visible)
		}
		return
	case "block-links":
		query.Set("from", probe.source.Document)
		query.Set("to", probe.target.Document)
	default:
		t.Fatalf("mounted family %s has no reader", consumer.family)
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	answer := relationshipConsumerGet(t, tour, consumer, path, login)
	if !visible && hiddenEnd == "target" && answer.Code == http.StatusNotFound {
		return
	}
	if answer.Code != http.StatusOK {
		t.Fatalf("%s as %s: %d %s", path, login, answer.Code, answer.Body.String())
	}
	switch consumer.family {
	case "issue-count":
		var row struct {
			Key   string `json:"key"`
			Count *int   `json:"referenced_by_count"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		want := probe.before + probe.counted(hiddenEnd, visible)
		if !visible && hiddenEnd == "target" {
			want = 0
		}
		if row.Key != probe.issue || row.Count == nil || *row.Count != want {
			t.Errorf("%s as %s: issue %s count=%v, want %s/%d: %s", path, login, row.Key, row.Count, probe.issue, want, answer.Body.String())
		}
	case "ask-count":
		counts := listedCounts(t, answer.Body.Bytes(), []string{probe.ask})[probe.ask]
		if !visible && hiddenEnd == "target" && len(counts) == 0 {
			return
		}
		want := probe.counted(hiddenEnd, visible)
		if len(counts) == 0 || slices.ContainsFunc(counts, func(count int) bool { return count != want }) {
			t.Errorf("%s as %s: ask %s counts=%v want=%d: %s", path, login, probe.ask, counts, want, answer.Body.String())
		}
		if route.Version == apiV1 && relationshipRouteSuffix(route) == "/issues/{key}/asks" {
			unpaged := relationshipConsumerGet(t, tour, consumer, strings.ReplaceAll(route.Pattern, "{key}", probe.issue), login)
			if !visible && hiddenEnd == "target" && unpaged.Code == http.StatusNotFound {
				return
			}
			if unpaged.Code != http.StatusOK {
				t.Fatalf("%s unpaged as %s: %d %s", route.Pattern, login, unpaged.Code, unpaged.Body.String())
			}
			plain := listedCounts(t, unpaged.Body.Bytes(), []string{probe.ask})[probe.ask]
			if !visible && hiddenEnd == "target" && len(plain) == 0 {
				return
			}
			if len(plain) == 0 || slices.ContainsFunc(plain, func(count int) bool { return count != want }) {
				t.Errorf("%s unpaged as %s: ask %s counts=%v want=%d: %s", route.Pattern, login, probe.ask, plain, want, unpaged.Body.String())
			}
		}
	case "block-links":
		var row struct {
			Links []model.BlockLink `json:"links"`
			Items []model.BlockLink `json:"items"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		links := append(row.Links, row.Items...)
		found := slices.ContainsFunc(links, func(link model.BlockLink) bool {
			return link.Kind == probe.arm.Kind && link.From.ID == probe.source.ID && link.To.ID == probe.target.ID
		})
		if found != visible {
			t.Errorf("%s as %s: exact block pair present=%t want=%t: %s", path, login, found, visible, answer.Body.String())
		}
	}
}

func relationshipRequireReferenceIdentity(t *testing.T, consumer relationshipConsumer, answer *httptest.ResponseRecorder, member string, node model.GraphNode, kind string, visible bool) {
	t.Helper()
	if !visible && answer.Code == http.StatusNotFound {
		return
	}
	if answer.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", consumer.name(), answer.Code, answer.Body.String())
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(answer.Body.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if consumer.reader().Version == apiV2 {
		member = "items"
	}
	var rows []struct {
		Node     model.GraphNode `json:"node"`
		Kind     string          `json:"kind"`
		ID       string          `json:"id"`
		ToID     string          `json:"to_id"`
		Kinds    []string        `json:"kinds"`
		Artifact *struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(decoded[member], &rows); err != nil {
		t.Fatalf("%s has no %s collection: %v %s", consumer.name(), member, err, answer.Body.String())
	}
	found := slices.ContainsFunc(rows, func(row struct {
		Node     model.GraphNode `json:"node"`
		Kind     string          `json:"kind"`
		ID       string          `json:"id"`
		ToID     string          `json:"to_id"`
		Kinds    []string        `json:"kinds"`
		Artifact *struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}) bool {
		identity := row.Node.ID == node.ID || row.ID == node.ID || row.ToID == strings.TrimPrefix(node.Ref, "dispatch://") || row.ToID == node.ID || row.Artifact != nil && row.Artifact.ID == node.ID
		return identity && (kind == "" || slices.Contains(row.Kinds, kind))
	})
	if found != visible {
		t.Errorf("%s %s: exact %s/%s present=%t want=%t: %s", consumer.name(), member, node.Kind, node.ID, found, visible, answer.Body.String())
	}
}

func relationshipArchitectureArm(t *testing.T, tour *routeTour, consumer relationshipConsumer, arm refstest.GraphArmFixture) {
	t.Helper()
	seedExec(t, tour.database, "make the architecture's two endpoints private", `update projects set owner = 'alice', visibility = 'private' where key = 'CORE'`)
	defer seedExec(t, tour.database, "restore the shared architecture project", `update projects set visibility = 'public' where key = 'CORE'`)
	t.Log("component containment, dependency and membership endpoints are in the one path project; one project grant protects both ends")
	for _, open := range []bool{true, false} {
		for _, authorized := range []bool{true, false} {
			login, kind := "architecture-outside", "full"
			if authorized {
				login = "architecture-authorized"
			}
			if !open {
				login += "-limited"
				kind = "restricted"
			}
			login += "@example.com"
			project := ""
			if authorized {
				project = "CORE"
			}
			seedMember(t, tour.database, tour.served.deps, login, kind, project)
			path := strings.ReplaceAll(consumer.reader().Pattern, "{key}", "CORE")
			answer := relationshipConsumerGet(t, tour, consumer, path, login)
			if !authorized {
				missing := relationshipConsumerGet(t, tour, consumer, strings.ReplaceAll(consumer.reader().Pattern, "{key}", "ARMABSENT"), login)
				if answer.Code != http.StatusNotFound || answer.Code != missing.Code || strings.ReplaceAll(answer.Body.String(), "CORE", "ARMABSENT") != missing.Body.String() {
					t.Errorf("%s hidden shared project: %d %s; missing: %d %s", path, answer.Code, answer.Body.String(), missing.Code, missing.Body.String())
				}
				continue
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("%s as %s: %d %s", path, login, answer.Code, answer.Body.String())
			}
			var tree struct {
				Components []model.ArchitectureTreeComponent `json:"components"`
			}
			if err := json.Unmarshal(answer.Body.Bytes(), &tree); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, component := range tree.Components {
				switch arm.Table {
				case "components":
					found = found || component.ID == "api" && component.Parent != nil && *component.Parent == "core"
				case "component_depends":
					found = found || component.ID == "api" && slices.Contains(component.DependsOn, "core")
				case "issue_component_members":
					found = found || component.ID == "core" && slices.ContainsFunc(component.Issues, func(issue model.ArchitectureTreeIssue) bool {
						return issue.Key == "CORE-1" && issue.Attached == "direct"
					})
				}
			}
			if !found {
				t.Errorf("%s as %s lost the exact seeded %s relation: %s", path, login, arm.Table, answer.Body.String())
			}
		}
	}
}

func relationshipTupleBlock(t *testing.T, tour *routeTour) string {
	t.Helper()
	var id string
	if err := tour.database.Pool.QueryRow(t.Context(), `select d.node_id from document_blocks d join artifacts a on a.id = d.artifact_id
		where a.issue_key = 'CORE-1' and a.is_primary and d.block_id = 'b2'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func relationshipNotesBlock(t *testing.T, tour *routeTour) string {
	t.Helper()
	var id string
	if err := tour.database.Pool.QueryRow(t.Context(), `select d.node_id from document_blocks d join artifacts a on a.id = d.artifact_id
		where a.project_key = 'CORE' and a.issue_key is null and a.slug = 'notes' and d.block_id = 'b1'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func relationshipProjectionProofs(t *testing.T, tour *routeTour, consumers []relationshipConsumer) {
	t.Helper()
	issue := createReferenceAPIIssue(t, tour.handler, "ARMHIDDEN")
	public := createReferenceAPIIssue(t, tour.handler, "ARMREAD")
	opened := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "A private projected question"}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the private projected ask: %d %s", opened.Code, opened.Body.String())
	}
	ask := decodeBody[writtenRecord](t, opened).ID
	for _, consumer := range consumers {
		if consumer.family != "open-asks" && consumer.family != "event-heads" {
			continue
		}
		t.Run(consumer.name(), func(t *testing.T) {
			for _, reader := range []struct{ authorized, open bool }{{true, true}, {true, false}, {false, true}, {false, false}} {
				login := "arm-outside"
				if reader.authorized {
					login = "arm-authorized"
				}
				if !reader.open {
					login += "-limited"
				}
				login += "@example.com"
				query := url.Values{"project": {"ARMHIDDEN"}}
				if consumer.family == "event-heads" {
					query = url.Values{"issue": {public.Key, issue.Key}, "events_limit": {"200"}}
				}
				answer := relationshipConsumerGet(t, tour, consumer, consumer.reader().Pattern+"?"+query.Encode(), login)
				if answer.Code != http.StatusOK {
					t.Fatalf("%s as %s: %d %s", consumer.name(), login, answer.Code, answer.Body.String())
				}
				if consumer.family == "open-asks" {
					var listed openAsksResponse
					if err := json.Unmarshal(answer.Body.Bytes(), &listed); err != nil {
						t.Fatal(err)
					}
					want := 0
					if reader.authorized {
						want = 1
					}
					if listed.Count != want || len(listed.Asks) != want || listed.WaitingOnHuman+listed.WaitingOnAgent != want {
						t.Errorf("%s as %s projected ask total=%d rows=%d want=%d: %s", consumer.name(), login, listed.Count, len(listed.Asks), want, answer.Body.String())
					}
					if reader.authorized && listed.Count == 1 && len(listed.Asks) == 1 && listed.Asks[0].ID != ask {
						t.Errorf("%s as %s names %s, want exact ask %s", consumer.name(), login, listed.Asks[0].ID, ask)
					}
					if !reader.authorized && strings.Contains(answer.Body.String(), ask) {
						t.Errorf("%s as %s names the private projected ask: %s", consumer.name(), login, answer.Body.String())
					}
					continue
				}
				var pages struct {
					Pages []struct {
						IssueKey string                       `json:"issue_key"`
						Events   []map[string]json.RawMessage `json:"events"`
						Error    *struct {
							Code string `json:"code"`
						} `json:"error"`
					} `json:"pages"`
				}
				if err := json.Unmarshal(answer.Body.Bytes(), &pages); err != nil {
					t.Fatal(err)
				}
				if len(pages.Pages) != 2 || pages.Pages[0].IssueKey != public.Key || pages.Pages[1].IssueKey != issue.Key {
					t.Fatalf("%s lost independent issue-page identities: %s", consumer.name(), answer.Body.String())
				}
				for index, page := range pages.Pages {
					visible := index == 0 || reader.authorized
					if !visible {
						if page.Error == nil || page.Error.Code != "ISSUE_NOT_FOUND" || len(page.Events) != 0 {
							t.Errorf("%s as %s disclosed the hidden issue page: %s", consumer.name(), login, answer.Body.String())
						}
						continue
					}
					if page.Error != nil || len(page.Events) == 0 {
						t.Errorf("%s as %s returned no seeded events for %s: %s", consumer.name(), login, page.IssueKey, answer.Body.String())
					}
					for _, event := range page.Events {
						if len(event) != 4 || event["seq"] == nil || event["type"] == nil || event["created_at"] == nil || event["actor"] == nil {
							t.Errorf("%s is not the declared event-header projection: %s", consumer.name(), answer.Body.String())
						}
					}
				}
			}
		})
	}
}
