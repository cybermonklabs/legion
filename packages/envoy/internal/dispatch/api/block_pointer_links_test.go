package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

func seedPointerAttribute(t *testing.T, database *store.Store, typeName, attrName string, targets []string) {
	t.Helper()
	ctx := context.Background()
	attributes := map[string]any{"kind": "block[]", "name": attrName, "store_name": attrName, "position": 0}
	if targets != nil {
		attributes["targets"] = targets
	}
	encoded, err := json.Marshal(attributes)
	if err != nil {
		t.Fatalf("encode the %s/%s attribute: %v", typeName, attrName, err)
	}
	for _, seed := range []struct {
		what, statement string
		args            []any
	}{
		{"the " + typeName + " supertag node", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('supertag', $1, 'supertag', 'project', 'live', '{}'::jsonb, now(), '{"kind":"system","id":"block-schema-seed"}', 0)
			on conflict (kind, id) do nothing`, []any{typeName}},
		{"the " + typeName + "/" + attrName + " attribute node", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('attribute', $1, 'attribute', 'project', 'live', $2, now(), '{"kind":"system","id":"block-schema-seed"}', 0)
			on conflict (kind, id) do update set attributes = excluded.attributes`, []any{typeName + "/" + attrName, encoded}},
		{"the attribute_of tying " + typeName + "/" + attrName + " to its supertag", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
			select 'attribute', $1, 'attribute_of', 'supertag', $2, now(), '{"kind":"system","id":"block-schema-seed"}', 0, null, true
			where not exists (
				select 1 from graph_tuples held
				where held.from_kind = 'attribute' and held.from_id = $1 and held.kind = 'attribute_of'
				  and held.to_kind = 'supertag' and held.to_id = $2 and held.source_event = 0 and held.asserted)`,
			[]any{typeName + "/" + attrName, typeName}},
	} {
		if _, err := database.Pool.Exec(ctx, seed.statement, seed.args...); err != nil {
			t.Fatalf("seed %s: %v", seed.what, err)
		}
	}
}

func edgeSources(edges []model.GraphEdge) []string {
	sources := make([]string, len(edges))
	for index, edge := range edges {
		sources[index] = edge.Kind + " " + edge.Node.Kind + " " + edge.Node.ID
	}
	sort.Strings(sources)
	return sources
}

func requireEdgeSources(t *testing.T, stage string, edges []model.GraphEdge, want ...string) {
	t.Helper()
	sort.Strings(want)
	if got := edgeSources(edges); !reflect.DeepEqual(got, want) && (len(got) != 0 || len(want) != 0) {
		t.Fatalf("%s: edges = %q, want %q", stage, got, want)
	}
}

func testASavedBlockPointerIsALinkNamedByItsAttribute(t *testing.T) {
	handler, database := blockIndexHandler(t)
	issue, _ := pointerSpec(t, handler)
	specRef := "dispatch://" + issue.Key + "/spec"
	r1 := specRef + "#b-r1"
	checksRef := "dispatch://" + issue.Key + "/artifact/checks-md"
	c1 := issue.Key + "/checks-md#c1"
	if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", r1)); response.Code != http.StatusCreated {
		t.Fatalf("upload the claim: status=%d body=%s", response.Code, response.Body.String())
	}
	checks := readChecks(t, database, issue.Key).ID

	requireEdgeSources(t, "links to r1", graphEdges(t, handler, url.Values{"to": {r1}}).Edges, "serves block "+c1)
	requireEdgeSources(t, "serves links to r1", graphEdges(t, handler, url.Values{"to": {r1}, "kind": {"serves"}}).Edges, "serves block "+c1)
	requireEdgeSources(t, "mentions of r1", graphEdges(t, handler, url.Values{"to": {r1}, "kind": {"mentions"}}).Edges)
	unknown := graphEdges(t, handler, url.Values{"to": {r1}, "kind": {"nope"}})
	requireEdgeSources(t, "an unknown kind", unknown.Edges)
	if !reflect.DeepEqual(unknown.UnknownKinds, []string{"nope"}) {
		t.Fatalf("an unknown kind: unknown_kinds = %q, want [nope]", unknown.UnknownKinds)
	}

	atR1 := 0
	for _, edge := range graphEdges(t, handler, url.Values{"to": {specRef}}).Edges {
		if edge.Node.Kind == "artifact" && edge.Node.ID == checks {
			t.Fatalf("the spec's links list checks.md's own %s edge beside its claim's: %#v", edge.Kind, edge)
		}
		if edge.Block != nil && edge.Block.ID == issue.Key+"/spec#r1" && edge.Node.ID == c1 && edge.Kind == "serves" {
			atR1++
		}
	}
	if atR1 != 1 {
		t.Fatalf("the spec's links at r1 from the claim = %d, want 1 serves edge", atR1)
	}
	links := readBlockLinks(t, handler, checksRef, specRef).Links
	if len(links) != 1 || links[0].Kind != "serves" || links[0].From.BlockID != "c1" || links[0].To.BlockID != "r1" {
		t.Fatalf("block links from checks.md to the spec = %#v, want c1 serves r1", links)
	}

	if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", "")); response.Code != http.StatusCreated {
		t.Fatalf("upload the claim with no pointer: status=%d body=%s", response.Code, response.Body.String())
	}
	requireEdgeSources(t, "links to r1 once the claim points at nothing", graphEdges(t, handler, url.Values{"to": {r1}}).Edges)
	if links := readBlockLinks(t, handler, checksRef, specRef).Links; len(links) != 0 {
		t.Fatalf("block links once the claim points at nothing = %#v, want none", links)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process (pmdoctest.UseBlockSchema).
func TestAPointerAndAProseCitationOfOneTargetAreTwoEdges(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(pmdoc.BlockAttributes{
		{Name: "serves", BlockAttributeSchema: pmdoc.BlockAttributeSchema{Kind: pmdoc.BlockAttributeBlockList, Targets: []string{"requirement"}}},
		{Name: "supports", BlockAttributeSchema: pmdoc.BlockAttributeSchema{Kind: pmdoc.BlockAttributeBlockList}},
	}))
	handler, database := blockIndexHandler(t)
	issue, _ := pointerSpec(t, handler)
	r1 := "dispatch://" + issue.Key + "/spec#b-r1"
	c1 := issue.Key + "/checks-md#c1"
	claim := func(body string) string {
		return ":::claim{#c1 supports=\"" + r1 + "\" serves=\"" + r1 + "\"}\n" + body + "\n:::\n"
	}
	prose := "It holds, per " + r1 + "."
	if response := uploadChecks(t, handler, issue.Key, claim(prose)); response.Code != http.StatusCreated {
		t.Fatalf("upload the claim: status=%d body=%s", response.Code, response.Body.String())
	}
	checks := readChecks(t, database, issue.Key).ID
	paragraph := blockIDsByText(t, handler, checks)[prose]
	if paragraph == "" {
		t.Fatalf("GET …/blocks of checks.md lists no block for %q", prose)
	}
	requireEdgeSources(t, "links to r1", graphEdges(t, handler, url.Values{"to": {r1}}).Edges,
		"serves block "+c1, "supports block "+c1, "mentions block "+issue.Key+"/checks-md#"+paragraph)
	servesVersion := func() int {
		t.Helper()
		for _, row := range readBlockRefs(t, database, checks) {
			if row.BlockID == "c1" && row.Kind == "serves" {
				return row.CreatedVersion
			}
		}
		t.Fatal("checks.md holds no serves row from c1")
		return 0
	}
	if version := servesVersion(); version != 1 {
		t.Fatalf("the serves edge was created at version %d, want 1", version)
	}

	if response := uploadChecks(t, handler, issue.Key, claim("It holds.")); response.Code != http.StatusCreated {
		t.Fatalf("upload the claim without its prose citation: status=%d body=%s", response.Code, response.Body.String())
	}
	requireEdgeSources(t, "links to r1 without the prose citation", graphEdges(t, handler, url.Values{"to": {r1}}).Edges,
		"serves block "+c1, "supports block "+c1)
	if version := servesVersion(); version != 1 {
		t.Fatalf("the serves edge was created at version %d after the prose went, want still 1", version)
	}
}

func testABlockPointerAttributeLinksEachDistinctTargetOnce(t *testing.T) {
	handler, database := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "ACME")
	issue := createSpecIssue(t, handler, "ACME", ":::requirement{#r1}\nA requirement.\n:::\n\n:::requirement{#r2}\nAnother requirement.\n:::\n")
	specRef := "dispatch://" + issue.Key + "/spec"
	r1, r2 := specRef+"#b-r1", specRef+"#b-r2"
	r1Node, r2Node := issue.Key+"/spec#r1", issue.Key+"/spec#r2"
	c1 := issue.Key + "/checks-md#c1"

	requireRows := func(stage string, want ...string) {
		t.Helper()
		var got []string
		for _, row := range readBlockRefs(t, database, readChecks(t, database, issue.Key).ID) {
			if row.BlockID == "c1" {
				got = append(got, row.Kind+" "+row.ToID)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: c1's block_refs rows = %q, want %q", stage, got, want)
		}
	}

	if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", r1+" "+r1+"@v1")); response.Code != http.StatusCreated {
		t.Fatalf("upload the claim that names r1 unpinned and pinned: status=%d body=%s", response.Code, response.Body.String())
	}
	requireRows("one target named twice", "serves "+r1Node)
	requireEdgeSources(t, "one target named twice: links to r1", graphEdges(t, handler, url.Values{"to": {r1}}).Edges, "serves block "+c1)

	if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", r1+" "+r2)); response.Code != http.StatusCreated {
		t.Fatalf("upload the claim that names two targets: status=%d body=%s", response.Code, response.Body.String())
	}
	requireRows("two targets", "serves "+r1Node, "serves "+r2Node)
	for _, target := range []string{r1, r2} {
		requireEdgeSources(t, "two targets: links to "+target, graphEdges(t, handler, url.Values{"to": {target}}).Edges, "serves block "+c1)
	}
}

func testABlockPointerIsListedOnlyWhileItsTargetHasAnAllowedType(t *testing.T) {
	handler, database := blockIndexHandler(t)
	seedPointerAttribute(t, database, "claim", "serves", []string{"requirement"})
	issue, _ := pointerSpec(t, handler)
	specRef := "dispatch://" + issue.Key + "/spec"
	r1 := specRef + "#b-r1"
	r1Node := issue.Key + "/spec#r1"
	checksRef := "dispatch://" + issue.Key + "/artifact/checks-md"
	c1 := issue.Key + "/checks-md#c1"
	if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", r1)); response.Code != http.StatusCreated {
		t.Fatalf("upload the claim: status=%d body=%s", response.Code, response.Body.String())
	}
	checks := readChecks(t, database, issue.Key).ID

	requireListed := func(stage, target string) {
		t.Helper()
		listed := target == "requirement"
		want := 0
		if listed {
			want = 1
		}
		switch target {
		case "requirement":
			requireEdgeSources(t, stage+": links to r1", graphEdges(t, handler, url.Values{"to": {r1}}).Edges, "serves block "+c1)
		case "callout":
			requireEdgeSources(t, stage+": links to r1", graphEdges(t, handler, url.Values{"to": {r1}}).Edges)
		default:
			requireReferenceNotFound(t, handler, url.Values{"to": {r1}}, `no block "r1" in `+specRef)
		}
		if links := readBlockLinks(t, handler, checksRef, specRef).Links; len(links) != want || listed && links[0].Kind != "serves" {
			t.Fatalf("%s: block links from checks.md to the spec = %#v, want %d serves link", stage, links, want)
		}
		toR1 := 0
		for _, edge := range graphEdges(t, handler, url.Values{"from": {checksRef}}).Edges {
			if edge.Node.ID == r1Node {
				if edge.Kind != "serves" || edge.Block == nil || edge.Block.ID != c1 {
					t.Fatalf("%s: checks.md's links to r1 hold %#v, want only c1's serves edge", stage, edge)
				}
				toR1++
			}
		}
		if toR1 != want {
			t.Fatalf("%s: checks.md's links to r1 = %d, want %d", stage, toR1, want)
		}
		atR1 := 0
		for _, edge := range graphEdges(t, handler, url.Values{"to": {specRef}}).Edges {
			if edge.Node.Kind == "artifact" && edge.Node.ID == checks {
				t.Fatalf("%s: the spec's links list checks.md's own %s edge: %#v", stage, edge.Kind, edge)
			}
			if edge.Block != nil && edge.Block.ID == r1Node {
				if edge.Kind != "serves" || edge.Node.ID != c1 {
					t.Fatalf("%s: the spec's links at r1 hold %#v, want only c1's serves edge", stage, edge)
				}
				atR1++
			}
		}
		if atR1 != want {
			t.Fatalf("%s: the spec's links at r1 = %d, want %d", stage, atR1, want)
		}
		if target != "" {
			outgoing := decodeBody[model.ArtifactReferences](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+checks+"/references", nil, "alice")).Outgoing
			if len(outgoing) != 1 || outgoing[0].Kind != "block" || outgoing[0].ToID != r1Node {
				t.Fatalf("%s: checks.md's outgoing references = %#v, want r1", stage, outgoing)
			}
		}
	}
	requireListed("pointing at a requirement", "requirement")

	editSpec(t, handler, issue.Key, []map[string]any{{"op": "retype", "block": "r1", "type": "callout"}})
	requireListed("r1 retyped to a callout", "callout")

	editSpec(t, handler, issue.Key, []map[string]any{{"op": "retype", "block": "r1", "type": "requirement"}})
	requireListed("r1 retyped back to a requirement", "requirement")

	editSpec(t, handler, issue.Key, []map[string]any{{"op": "delete", "block": "r1"}})
	requireListed("r1 deleted", "")

	editSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "after": "end", "markdown": ":::requirement{#r1}\nA requirement.\n:::\n"}})
	requireListed("r1 restored", "requirement")
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process (pmdoctest.UseBlockSchema).
func TestALimitedMemberReadsAPointerOnlyWhileItsTargetHasAnAllowedType(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(nil))
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	seedPointerAttribute(t, database, "claim", "serves", []string{"requirement"})
	pointing := func(project string) model.Issue {
		t.Helper()
		createReferenceAPIProject(t, handler, project)
		issue := createSpecIssue(t, handler, project, ":::requirement{#r1}\nA requirement.\n:::\n\n:::requirement{#r2}\nAnother requirement.\n:::\n")
		spec := "dispatch://" + issue.Key + "/spec"
		if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", spec+"#b-r1 "+spec+"#b-r2")); response.Code != http.StatusCreated {
			t.Fatalf("upload the claim of %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
		}
		editSpec(t, handler, issue.Key, []map[string]any{{"op": "retype", "block": "r2", "type": "callout"}})
		return issue
	}
	const seen, hidden = "CORE", "SECRET"
	issue, secret := pointing(seen), pointing(hidden)
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "make "+hidden+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, hidden, "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, hidden, model.ProjectPrivate, by, noWaitRestriction)
		return err
	})
	seedMember(t, database, deps, sightRestricted, "restricted", seen)

	specRef := "dispatch://" + issue.Key + "/spec"
	checksRef := "dispatch://" + issue.Key + "/artifact/checks-md"
	c1, secretC1 := issue.Key+"/checks-md#c1", secret.Key+"/checks-md#c1"
	for _, login := range []string{"alice", sightRestricted} {
		edgesFor := func(path string, query url.Values) []model.GraphEdge {
			t.Helper()
			response := dispatchRequest(t, handler, http.MethodGet, path+"?"+query.Encode(), nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s reads %s?%s: status=%d body=%s", login, path, query.Encode(), response.Code, response.Body.String())
			}
			if strings.HasPrefix(path, "/api/v2/") {
				return decodeBody[page[model.GraphEdge]](t, response).Items
			}
			return decodeBody[model.GraphReferences](t, response).Edges
		}
		requireEdgeSources(t, login+": v1 links to the requirement", edgesFor("/api/v1/references", url.Values{"to": {specRef + "#b-r1"}}), "serves block "+c1)
		requireEdgeSources(t, login+": v1 links to the callout", edgesFor("/api/v1/references", url.Values{"to": {specRef + "#b-r2"}}))
		requireEdgeSources(t, login+": v2 links to the requirement", edgesFor("/api/v2/references", url.Values{"to": {specRef + "#b-r1"}}), "serves block "+c1)
		requireEdgeSources(t, login+": v2 links to the callout", edgesFor("/api/v2/references", url.Values{"to": {specRef + "#b-r2"}}))
		r1Node, r2Node := issue.Key+"/spec#r1", issue.Key+"/spec#r2"
		toR1, toR2 := 0, 0
		for _, edge := range edgesFor("/api/v1/references", url.Values{"from": {checksRef}}) {
			if edge.Node.ID == r1Node && edge.Kind == "serves" && edge.Block != nil && edge.Block.ID == c1 {
				toR1++
			}
			if edge.Node.ID == r2Node {
				toR2++
			}
		}
		if toR1 != 1 || toR2 != 0 {
			t.Fatalf("%s: checks.md outgoing links to r1=%d r2=%d, want 1 and 0", login, toR1, toR2)
		}
		atR1, atR2 := 0, 0
		for _, edge := range edgesFor("/api/v1/references", url.Values{"to": {specRef}}) {
			if edge.Block != nil && edge.Block.ID == r1Node && edge.Node.ID == c1 && edge.Kind == "serves" {
				atR1++
			}
			if edge.Block != nil && edge.Block.ID == r2Node {
				atR2++
			}
		}
		if atR1 != 1 || atR2 != 0 {
			t.Fatalf("%s: spec links at r1=%d r2=%d, want 1 and 0", login, atR1, atR2)
		}

		query := url.Values{"from": {checksRef}, "to": {specRef}}
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/block-links?"+query.Encode(), nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s reads the block links: status=%d body=%s", login, response.Code, response.Body.String())
		}
		if links := decodeBody[model.BlockLinks](t, response).Links; len(links) != 1 || links[0].Kind != "serves" || links[0].To.BlockID != "r1" {
			t.Fatalf("%s: block links from checks.md to the spec = %#v, want c1 serves r1 alone", login, links)
		}
	}

	for _, reader := range []struct {
		name        string
		viewer      store.Viewer
		schema      bool
		blocks      []string
		secretTypes []string
	}{
		{"a full member", store.Viewer{Person: "alice", Sees: []string{seen, hidden}, Open: true}, true, []string{c1, secretC1}, []string{"requirement"}},
		{"a limited member", store.Viewer{Person: sightRestricted, Sees: []string{seen}}, false, []string{c1}, nil},
	} {
		t.Run(reader.name, func(t *testing.T) {
			tx := pointerProbe(t, database, `set local role dispatch_app`)
			if err := store.SetViewer(t.Context(), tx, reader.viewer); err != nil {
				t.Fatal(err)
			}
			var nodes, ties bool
			var blocks, types, secretTypes []string
			if err := tx.QueryRow(t.Context(), `select
				exists (select from graph_nodes where kind in ('attribute', 'supertag')),
				exists (select from graph_tuples where kind = 'attribute_of'),
				array(select node_id from document_blocks where node_id = any($3) order by node_id),
				block_pointer_targets($1, 'serves'), block_pointer_targets($2, 'serves')`,
				c1, secretC1, []string{c1, secretC1}).Scan(&nodes, &ties, &blocks, &types, &secretTypes); err != nil {
				t.Fatal(err)
			}
			if nodes != reader.schema || ties != reader.schema {
				t.Errorf("reads the schema's nodes %t and its ties %t, want %t", nodes, ties, reader.schema)
			}
			if !slices.Equal(blocks, reader.blocks) {
				t.Errorf("reads the claims %q, want %q", blocks, reader.blocks)
			}
			if !slices.Equal(types, []string{"requirement"}) || !reflect.DeepEqual(secretTypes, reader.secretTypes) {
				t.Errorf("the targets of the seen claim are %q and of the private one %q, want [requirement] and %q", types, secretTypes, reader.secretTypes)
			}
		})
	}

	t.Run("a read login", func(t *testing.T) {
		login := pgx.Identifier{"pointer_reader_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
		tx := pointerProbe(t, database,
			`create role `+login+` nologin nosuperuser nobypassrls`,
			`grant dispatch_row_limited to `+login,
			`grant `+login+` to current_user with set true, inherit false`,
			`grant usage on schema public to `+login,
			`grant select on all tables in schema public to `+login)
		var grantees []string
		if err := tx.QueryRow(t.Context(), `select array_agg(case a.grantee when 0 then 'PUBLIC' else a.grantee::regrole::text end order by 1)
			from pg_proc p cross join lateral aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a
			where p.oid = 'public.dispatch_block_type_pointer_targets(text, text)'::regprocedure and a.grantee <> p.proowner`).Scan(&grantees); err != nil {
			t.Fatal(err)
		}
		if want := []string{store.RequestRole, store.OpenRole}; !slices.Equal(grantees, want) {
			t.Errorf("the owner-run lookup is granted to %q, want the roles of a request alone, %q", grantees, want)
		}
		var definer, pinned, readerAllowed bool
		if err := tx.QueryRow(t.Context(), `select p.prosecdef,
			coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false),
			case when to_regrole('dispatch_reader') is not null
				then has_function_privilege('dispatch_reader', p.oid, 'EXECUTE')
				else false end
			from pg_proc p where p.oid = 'public.dispatch_block_type_pointer_targets(text, text)'::regprocedure`).Scan(&definer, &pinned, &readerAllowed); err != nil {
			t.Fatal(err)
		}
		if !definer || !pinned || readerAllowed {
			t.Errorf("owner-run lookup definer=%t pinned=%t dispatch_reader=%t, want true, true, false", definer, pinned, readerAllowed)
		}
		if _, err := tx.Exec(t.Context(), `set local role `+login); err != nil {
			t.Fatal(err)
		}
		var served []string
		if err := tx.QueryRow(t.Context(), `select array_agg(to_id order by to_id) from graph_edges
			where from_kind = 'block' and from_id = $1 and kind = 'serves'`, c1).Scan(&served); err != nil {
			t.Fatalf("read graph_edges as a login that may not run the owner-run lookup: %v", err)
		}
		if want := []string{issue.Key + "/spec#r1"}; !slices.Equal(served, want) {
			t.Errorf("the login reads the claim's pointers at %q, want %q", served, want)
		}
		for _, helper := range []string{
			`select public.dispatch_block_type_pointer_targets('claim', 'serves')`,
			`select public.dispatch_viewer_block_type_pointer_targets('claim', 'serves')`,
		} {
			if _, err := tx.Exec(t.Context(), `savepoint denied_helper`); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), helper); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("%s as read login: %v, want SQLSTATE 42501", helper, err)
			}
			if _, err := tx.Exec(t.Context(), `rollback to savepoint denied_helper`); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("non-deployment same-name and same-type shadows stay hidden", func(t *testing.T) {
		for _, step := range []struct {
			what, statement string
		}{
			{"project-scoped shadow attributes and supertag", `
				insert into graph_nodes (kind, id, supertag, visibility, state, attributes, project_key, made_at, made_by, source_event)
				values
					('supertag', 'secret_type', 'supertag', 'project', 'live', '{}'::jsonb, 'SECRET', now(), '{"kind":"user","id":"alice"}', 0),
					('attribute', 'claim/serves-project-shadow', 'attribute', 'project', 'live', '{"kind":"block[]","name":"serves","store_name":"serves","position":0,"targets":["callout","project_only"]}'::jsonb, 'SECRET', now(), '{"kind":"user","id":"alice"}', 0),
					('attribute', 'claim/secret_attr', 'attribute', 'project', 'live', '{"kind":"block[]","name":"secret_attr","store_name":"secret_attr","position":0,"targets":["secret_target"]}'::jsonb, 'SECRET', now(), '{"kind":"user","id":"alice"}', 0),
					('attribute', 'secret_type/only', 'attribute', 'project', 'live', '{"kind":"block[]","name":"only","store_name":"only","position":0,"targets":["secret_only"]}'::jsonb, 'SECRET', now(), '{"kind":"user","id":"alice"}', 0)`},
			{"project-scoped shadow attribute_of tuples", `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
				values
					('attribute', 'claim/serves-project-shadow', 'attribute_of', 'supertag', 'claim', now(), '{"kind":"user","id":"alice"}', 0, null, true),
					('attribute', 'claim/secret_attr', 'attribute_of', 'supertag', 'claim', now(), '{"kind":"user","id":"alice"}', 0, null, true),
					('attribute', 'secret_type/only', 'attribute_of', 'supertag', 'secret_type', now(), '{"kind":"user","id":"alice"}', 0, null, true)`},
			{"an author-visibility shadow attribute on claim", `
				insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('attribute', 'claim/author_attr', 'attribute', 'author', 'live', '{"kind":"block[]","name":"author_attr","store_name":"author_attr","position":0,"targets":["author_only"]}'::jsonb, now(), '{"kind":"user","id":"alice"}', 0);
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
				values ('attribute', 'claim/author_attr', 'attribute_of', 'supertag', 'claim', now(), '{"kind":"user","id":"alice"}', 0, null, true)`},
		} {
			if _, err := database.Pool.Exec(t.Context(), step.statement); err != nil {
				t.Fatalf("seed %s: %v", step.what, err)
			}
		}
		keylesstest.DropConstraints(t, database.Pool)
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `
				insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event,
					owner, subject_parties, target_project_keys, target_owner_required, copied_project_keys, copied_owner_required)
				values ('attribute', 'claim/person_attr', 'attribute', 'author', 'live',
					'{"kind":"block[]","name":"person_attr","store_name":"person_attr","position":0,"targets":["callout","person_only"]}'::jsonb,
					now(), '{"kind":"user","id":"alice"}', 0,
					'person:alice', '{person:alice}', '{}', false, '{}', false);
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted,
					owner, parties, target_project_keys, target_owner_required, copied_project_keys, copied_owner_required)
				values ('attribute', 'claim/person_attr', 'attribute_of', 'supertag', 'claim',
					now(), '{"kind":"user","id":"alice"}', 0, null, true,
					'person:alice', '{person:alice}', '{}', false, '{}', false);
				insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('attribute', 'claim/unfilled_attr', 'attribute', 'project', 'live', '{"kind":"block[]","name":"unfilled_attr","store_name":"unfilled_attr","position":0,"targets":["unfilled_only"]}'::jsonb, now(), '{"kind":"system","id":"block-schema-seed"}', 0);
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
				values ('attribute', 'claim/unfilled_attr', 'attribute_of', 'supertag', 'claim', now(), '{"kind":"system","id":"block-schema-seed"}', 0, null, true)`)
			return err
		}); err != nil {
			t.Fatalf("seed person-owned and unfilled attribute shadows: %v", err)
		}

		for _, viewer := range []struct {
			name   string
			viewer store.Viewer
		}{
			{"limited member", store.Viewer{Person: sightRestricted, Sees: []string{seen}}},
			{"full outsider", store.Viewer{Person: sightOutsider, Sees: []string{seen}, Open: true}},
		} {
			tx := pointerProbe(t, database, `set local role dispatch_app`)
			if err := store.SetViewer(t.Context(), tx, viewer.viewer); err != nil {
				t.Fatal(err)
			}
			var serves, secretAttr, secretType, authorAttr, personAttr, unfilledAttr, viaBlock []string
			if err := tx.QueryRow(t.Context(), `select
				public.dispatch_block_type_pointer_targets('claim', 'serves'),
				public.dispatch_block_type_pointer_targets('claim', 'secret_attr'),
				public.dispatch_block_type_pointer_targets('secret_type', 'only'),
				public.dispatch_block_type_pointer_targets('claim', 'author_attr'),
				public.dispatch_block_type_pointer_targets('claim', 'person_attr'),
				public.dispatch_block_type_pointer_targets('claim', 'unfilled_attr'),
				block_pointer_targets($1, 'serves')`, c1).Scan(&serves, &secretAttr, &secretType, &authorAttr, &personAttr, &unfilledAttr, &viaBlock); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(serves, []string{"requirement"}) {
				t.Errorf("%s: dispatch_block_type_pointer_targets('claim', 'serves') = %q, want [requirement]", viewer.name, serves)
			}
			if secretAttr != nil || secretType != nil || authorAttr != nil || personAttr != nil || unfilledAttr != nil {
				t.Errorf("%s: protected/unfilled shadow targets leaked: secret_attr=%#v secret_type=%#v author_attr=%#v person_attr=%#v unfilled=%#v",
					viewer.name, secretAttr, secretType, authorAttr, personAttr, unfilledAttr)
			}
			if !slices.Equal(viaBlock, []string{"requirement"}) {
				t.Errorf("%s: block_pointer_targets(%s, 'serves') = %q, want [requirement]", viewer.name, c1, viaBlock)
			}
		}

		for _, path := range []string{"/api/v1/references", "/api/v2/references"} {
			response := dispatchRequest(t, handler, http.MethodGet, path+"?"+url.Values{"to": {specRef + "#b-r2"}}.Encode(), nil, sightRestricted)
			if response.Code != http.StatusOK {
				t.Fatalf("limited member reads %s after shadow seed: status=%d body=%s", path, response.Code, response.Body.String())
			}
			var edges []model.GraphEdge
			if strings.HasPrefix(path, "/api/v2/") {
				edges = decodeBody[page[model.GraphEdge]](t, response).Items
			} else {
				edges = decodeBody[model.GraphReferences](t, response).Edges
			}
			requireEdgeSources(t, "limited member "+path+" callout with shadow present", edges)
		}
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/block-links?"+url.Values{"from": {checksRef}, "to": {specRef}}.Encode(), nil, sightRestricted)
		if response.Code != http.StatusOK {
			t.Fatalf("limited member reads block links after shadow seed: status=%d body=%s", response.Code, response.Body.String())
		}
		if links := decodeBody[model.BlockLinks](t, response).Links; len(links) != 1 || links[0].Kind != "serves" || links[0].To.BlockID != "r1" {
			t.Fatalf("limited member block links after shadow seed = %#v, want c1 serves r1 alone", links)
		}
	})
}

func pointerProbe(t *testing.T, database *store.Store, statements ...string) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	for _, statement := range statements {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return tx
}
