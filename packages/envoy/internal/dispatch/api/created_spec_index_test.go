package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

func createSpecForIndex(t *testing.T, handler http.Handler, title, spec string, blockers ...string) model.Issue {
	t.Helper()
	return requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "DEBT", "title": title, "spec": spec, "blocked_by": blockers, "force": true,
	}))
}

func TestACreatesTransactionWritesNoBlockIndexReferencesOrBlockGraph(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	for _, row := range []struct{ name, markdown string }{
		{"empty", ""}, {"small", "See dispatch://" + target.Key + ".\n"},
		{"large", deferralList(itemsOverTheBlockBound, "dispatch://"+target.Key)},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := createSpecForIndex(t, handler, "A spec "+row.name, row.markdown)
			var blocks, texts, blockRefs, docRefs, nodes, tuples, grammar, forms int
			var owed bool
			err := database.Pool.QueryRow(t.Context(), `
				select (select count(*) from document_blocks where artifact_id = $1::text::uuid),
				       (select count(*) from document_block_texts where artifact_id = $1::text::uuid),
				       (select count(*) from block_refs where artifact_id = $1::text::uuid),
				       (select count(*) from refs where from_kind = 'artifact' and from_id = $1),
				       (select count(*) from graph_nodes where kind = 'block' and starts_with(id, $2 || '/spec#')),
				       (select count(*) from graph_tuples where from_kind = 'block' and starts_with(from_id, $2 || '/spec#')),
				       (select count(*) from refs_grammar_owed where id = $1::text::uuid),
				       (select count(*) from refs_forms_owed where id = $1::text::uuid),
				       exists (select from document_block_versions where artifact_id = $1::text::uuid
				               and version is null and store_owed_at is not null and store_owed_rule = $3
				               and create_owed_at is not null)
			`, issue.PrimaryArtifactID, issue.Key, refs.BlockIndexMarkingRule).Scan(&blocks, &texts, &blockRefs, &docRefs, &nodes, &tuples, &grammar, &forms, &owed)
			if err != nil || blocks+texts+blockRefs+docRefs+nodes+tuples+grammar+forms != 0 || !owed {
				t.Fatalf("committed create: blocks=%d texts=%d block_refs=%d refs=%d nodes=%d tuples=%d grammar=%d forms=%d owed=%t (err=%v); want no index and debt set", blocks, texts, blockRefs, docRefs, nodes, tuples, grammar, forms, owed, err)
			}
		})
	}
}

// specIndexSnapshot compares the contents and provenance of each projection. For generated IDs,
// compare the block's text or its role in this fixture rather than two independent UUIDs.
func specIndexSnapshot(t *testing.T, database *store.Store, issue model.Issue, cause string, provenance bool) string {
	t.Helper()
	var state string
	var stamped bool
	err := database.Pool.QueryRow(t.Context(), `
		with d as (select id, ref_key from artifacts where id = $1::uuid), e as (
			select max(id) filter (where type = $3) as id,
			       max(id) filter (where type = $5 and payload->>'artifact_id' = $1::text) as stamp
			from events where issue_key = $2 and type in ($3, $5)
		), b as (
			select block_id, node_id, type, excerpt, changed_version, parent_block_id
			from document_blocks where artifact_id = $1::uuid
		)
		select jsonb_build_object(
		 'version', (select jsonb_build_array(version, store_version) from document_block_versions where artifact_id = $1::uuid),
		 'indexed_versions', (select jsonb_agg(version order by version) from document_indexed_versions
		                      where artifact_id = $1::uuid and ($4 or version = 2)),
		 'blocks', (select jsonb_agg(jsonb_build_array(b.type, b.excerpt,
		              case when $4 then b.changed_version end, p.excerpt) order by b.excerpt, b.type)
		            from b left join b p on p.block_id = b.parent_block_id),
		 'texts', (select jsonb_agg(jsonb_build_array(bt.version, bt.text) order by bt.version, bt.text)
		           from document_block_texts bt where bt.artifact_id = $1::uuid
		             and ($4 or bt.version = 2)),
		 'references', (select jsonb_agg(jsonb_build_array(r.to_kind, r.to_id, r.kind, x.excerpt,
		                     r.excerpt_text, r.excerpt_version, case when $4 then r.source_seq = e.stamp end)
		                     order by r.to_kind, r.to_id, r.kind)
		                from refs r left join b x on x.block_id = r.excerpt_block_id cross join e
		                where r.from_kind = 'artifact' and r.from_id = $1::text),
		 'block_refs', (select jsonb_agg(jsonb_build_array(b.excerpt, r.to_kind, r.to_id, r.kind,
		                     case when $4 then r.created_version end, case when $4 then r.source_seq = e.stamp end)
		                     order by b.excerpt, r.to_kind, r.to_id, r.kind)
		                from block_refs r join b on b.block_id = r.block_id cross join e
		                where r.artifact_id = $1::text::uuid),
		 'graph', (select jsonb_agg(jsonb_build_array(b.excerpt, g.kind, g.to_kind,
		                case when g.to_id = d.ref_key then '$spec' else coalesce(dst.excerpt, g.to_id) end,
		                g.asserted, g.source_event = e.id) order by b.excerpt, g.kind, g.to_kind,
		                case when g.to_id = d.ref_key then '$spec' else coalesce(dst.excerpt, g.to_id) end)
		           from b join graph_tuples g on g.from_kind = 'block' and g.from_id = b.node_id
		           left join b dst on dst.node_id = g.to_id cross join e cross join d where $4)
		)::text,
		not $4 or (
			(select coalesce(bool_and(r.source_seq is not distinct from e.stamp and e.stamp is not null), true)
			 from refs r cross join e where r.from_kind = 'artifact' and r.from_id = $1::text)
			and (select coalesce(bool_and(r.source_seq is not distinct from e.stamp and e.stamp is not null), true)
			     from block_refs r cross join e where r.artifact_id = $1::uuid)
			and (select coalesce(bool_and(g.source_event is not distinct from e.id and e.id is not null), true)
			     from b join graph_tuples g on g.from_kind = 'block' and g.from_id = b.node_id cross join e)
			and (select coalesce(bool_and(n.source_event is not distinct from e.id and e.id is not null), true)
			     from b join graph_nodes n on n.kind = 'block' and n.id = b.node_id cross join e)
			and (select coalesce(bool_and(g.legacy_source_seq is not distinct from r.source_seq), true)
			     from block_refs r join graph_tuples g on g.from_kind = 'block' and g.from_id = r.from_node
			          and g.kind = r.kind and g.to_kind = r.to_kind and g.to_id = r.to_id
			     where r.artifact_id = $1::uuid and g.asserted)
		)
	`, issue.PrimaryArtifactID, issue.Key, cause, provenance, docs.ReferencesIndexedEvent).Scan(&state, &stamped)
	if err != nil {
		t.Fatalf("read the spec index of %s: %v", issue.Key, err)
	}
	if !stamped {
		t.Fatalf("index missing or wrongly stamped for %s: %s", issue.Key, state)
	}
	return state
}

func runCreatedSpecIndexPass(t testing.TB, service *docs.Service) docs.BlockIndexTick {
	t.Helper()
	tick, err := service.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("run the block-index reconciliation: %v", err)
	}
	return tick
}

// withSettledSpecIndexes lets tests that read a new spec's index run the production
// reconciliation after the create commits and before the handler hands its answer to the test.
func withSettledSpecIndexes(t testing.TB, handler http.Handler, database *store.Store, service *docs.Service) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/issues" && r.URL.Path != "/api/v2/issues" {
			handler.ServeHTTP(w, r)
			return
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		if response.Code == http.StatusCreated {
			issue := decodeBody[model.Issue](t, response)
			settleCreatedSpecIndex(t, database, service, issue.PrimaryArtifactID)
		}
		maps.Copy(w.Header(), response.Header())
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
	})
}

func settleCreatedSpecIndex(t testing.TB, database *store.Store, service *docs.Service, artifactID string) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Eventually(t, "the new spec "+artifactID+" to have a settled index", func() bool {
		runCreatedSpecIndexPass(t, service)
		var indexed bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select from document_block_versions
				where artifact_id = $1 and version is not null and create_owed_at is null)
		`, artifactID).Scan(&indexed); err != nil {
			t.Fatalf("read the new spec's index version: %v", err)
		}
		return indexed
	})
}

func TestCreatedSpecIndexSurvivesAStoppedServer(t *testing.T) {
	t.Parallel()
	normal, normalDB, normalDeps := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, normal, "DEBT")
	normalTarget := createReferenceAPIIssue(t, normal, "DEBT")
	startCreatedSpecIndexWorker(t, normalDB, normalDeps.Docs.(*docs.Service))
	markdown := ":::callout{#review kind=\"note\" title=\"\"}\nRead dispatch://" + normalTarget.Key + ".\n:::\n"
	base := createSpecForIndex(t, normal, "Normally settled create", markdown)
	createdSpecEventTargets(t, normalDB, base)
	want := specIndexSnapshot(t, normalDB, base, "issue.created", true)

	deferred, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, deferred, "DEBT")
	if target := createReferenceAPIIssue(t, deferred, "DEBT"); target.Key != normalTarget.Key {
		t.Fatalf("the stopped server's citation target is %s, want %s", target.Key, normalTarget.Key)
	}
	server := httptest.NewServer(deferred)
	defer server.Close()
	baseURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "DEBT", "title": "Stopped before indexing", "spec": markdown, "force": true,
	}, "alice")
	request.RequestURI = ""
	request.URL.Scheme, request.URL.Host = baseURL.Scheme, baseURL.Host
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var created model.Issue
	if response.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		t.Fatalf("create before stopping: %s: %s", response.Status, body)
	}
	err = json.NewDecoder(response.Body).Decode(&created)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	server.Close()
	_, restarted, deps := newTestServer(t, testServerOptions{store: storetest.SecondProcess(t, database), settle: time.Hour})
	runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
	if got := specIndexSnapshot(t, restarted, created, "issue.created", true); got != want {
		t.Fatalf("restarted index or stamps differ from the normally settled create:\ngot  %s\nwant %s", got, want)
	}
}

func createdSpecEventTargets(t *testing.T, database *store.Store, issue model.Issue) []model.ChangedReference {
	t.Helper()
	var payload []byte
	ctx := testwait.Context(t)
	testwait.Eventually(t, "the settlement event of "+issue.Key, func() bool {
		err := database.Pool.QueryRow(ctx, `
			select payload from events where issue_key = $1 and type = $2 and payload->>'artifact_id' = $3
		`, issue.Key, docs.ReferencesIndexedEvent, issue.PrimaryArtifactID).Scan(&payload)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the settlement event: %v", err)
		}
		return err == nil
	})
	var changes model.ReferenceChangesPayload
	if err := json.Unmarshal(payload, &changes); err != nil {
		t.Fatal(err)
	}
	return changes.ReferencesChanged
}

func TestCreatedSpecSettlementEventSeparatesBlockersAndSpecReferences(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, handler, "DEBT")
	cited := createReferenceAPIIssue(t, handler, "DEBT")
	blocker := createSpecForIndex(t, handler, "The independent blocker", "")
	issue := createSpecForIndex(t, handler, "The referencing spec", "See dispatch://"+cited.Key, blocker.Key)
	if got, want := createdIssueReferences(t, database, issue.Key), []model.ChangedReference{{Kind: "issue", ID: blocker.Key}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("issue.created names %v, want only %v", got, want)
	}
	service := deps.Docs.(*docs.Service)
	runCreatedSpecIndexPass(t, service)
	runCreatedSpecIndexPass(t, service)
	if got, want := createdSpecEventTargets(t, database, issue), []model.ChangedReference{{Kind: "issue", ID: cited.Key}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("settlement names %v, want %v", got, want)
	}
	if n := countRows(t, database, `select count(*) from events where issue_key = $1 and type = $2`, issue.Key, docs.ReferencesIndexedEvent); n != 1 {
		t.Fatalf("settlement appended %d events, want one", n)
	}
}

func TestCreatedSpecSupersededBeforeItsFirstIndex(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	base := createSpecForIndex(t, handler, "Normally settled comparison", "Before the edit.\n")
	runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
	requireIndexedAt(t, database, base.PrimaryArtifactID, 1)
	pending := createSpecForIndex(t, handler, "Before the first pass", "Before the edit.\n")
	for _, issue := range []model.Issue{base, pending} {
		editSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "Before the edit.", "with": "Now see dispatch://" + target.Key + "."}})
	}
	runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
	requireIndexedAt(t, database, pending.PrimaryArtifactID, 2)
	if n := countRows(t, database, `select count(*) from document_indexed_versions where artifact_id = $1 and version = 1`, pending.PrimaryArtifactID); n != 0 {
		t.Fatalf("superseded version 1 was indexed")
	}
	if n := countRows(t, database, `select count(*) from document_block_versions where artifact_id = $1 and (version is null or store_owed_at is not null or create_owed_at is not null)`, pending.PrimaryArtifactID); n != 0 {
		t.Fatalf("superseded create still owes an index")
	}
	if n := countRows(t, database, `select count(*) from events where issue_key = $1 and type = $2`, pending.Key, docs.ReferencesIndexedEvent); n != 0 {
		t.Fatalf("superseded create appended %d settlement events", n)
	}
	if n := countRows(t, database, `
		select count(*) from graph_tuples g join events e on e.id = g.source_event
		where e.issue_key = $1 and e.type = 'issue.created' and g.from_kind = 'block'
		  and starts_with(g.from_id, $1 || '/spec#')
	`, pending.Key); n != 0 {
		t.Fatalf("superseded version 1 stated %d block tuples", n)
	}
	block := blockIDsByText(t, handler, pending.PrimaryArtifactID)["Now see dispatch://"+target.Key+"."]
	if block == "" {
		t.Fatal("the edited spec did not retain its version 2 block")
	}
	requireReferenceNotFound(t, handler, url.Values{"to": {"dispatch://" + pending.Key + "/spec#b-" + block + "@v1"}},
		"version 1 of dispatch://"+pending.Key+"/spec has no record of its blocks; the earliest is version 2")
	if got, want := specIndexSnapshot(t, database, pending, "artifact.version", false), specIndexSnapshot(t, database, base, "artifact.version", false); got != want {
		t.Fatalf("version 2 after a superseded index = %s; want %s", got, want)
	}
	if n := countRows(t, database, `select count(*) from block_refs r join events e on e.id = r.source_seq where r.artifact_id = $1 and e.type = 'artifact.version' and r.created_version = 2`, pending.PrimaryArtifactID); n != 1 {
		t.Fatalf("the surviving link has %d stamps from version 2, want one", n)
	}
}

func startCreatedSpecIndexWorker(t *testing.T, database *store.Store, service *docs.Service) {
	t.Helper()
	hub := &pglisten.Hub{Owner: "created spec index test", Dial: database.Pool.Listener}
	wake := hub.Wake(docs.BlockIndexOwedChannel)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	ctx, cancel := context.WithCancel(t.Context())
	hubDone, loopDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(hubDone); hub.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-hubDone })
	testwait.Receive(t, "LISTEN connection", connected)
	testwait.Receive(t, "initial LISTEN wake", wake)
	// The first pass runs at startup, whether or not the first create sends a wake.
	leases := storetest.Leases(t, database.Pool)
	go func() {
		defer close(loopDone)
		service.RunBlockIndexReconciliation(ctx, leases, wake)
	}()
	t.Cleanup(func() { cancel(); <-loopDone })
}

func TestCreateNotifyPaysSpecIndexWithinTwoSeconds(t *testing.T) {
	// Not parallel: it measures a two-second notification and reconciliation bound.
	registry := metrics.New()
	var lines logtest.Buffer
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, metrics: registry,
		documentLogger: slog.New(slog.NewTextHandler(&lines, nil))})
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	startCreatedSpecIndexWorker(t, database, deps.Docs.(*docs.Service))
	testwait.Eventually(t, "the initial block-index pass", func() bool {
		return strings.Contains(lines.String(), "dispatch duty: leased pass ran") && strings.Contains(lines.String(), "lease=block-index")
	})
	before := countRows(t, database, `select count(*) from events where type = $1`, docs.ReferencesIndexedEvent)
	started := time.Now()
	issue := createSpecForIndex(t, handler, "Wake the index after I commit", "See dispatch://"+target.Key)
	settled := func() bool {
		return countRows(t, database, `select count(*) from events where issue_key = $1 and type = $2`, issue.Key, docs.ReferencesIndexedEvent) == 1
	}
	if !testwait.Holds(2*time.Second, 20*time.Millisecond, settled) {
		// Distinguish a lost wake from a pass that never settles the debt.
		if testwait.Holds(docs.BlockIndexReconcileInterval, 20*time.Millisecond, settled) {
			t.Fatalf("missed the 2-second wake bound; the backstop settled the spec after %s", time.Since(started))
		}
		t.Fatal("the committed create's settlement event did not arrive within 2 seconds")
	}
	testwait.Eventually(t, "the lag observation from the committed index", func() bool {
		body := scrape(t, registry)
		return strings.Contains(body, "envoy_dispatch_created_spec_index_lag_seconds_bucket{le=\"2\"} "+strconv.FormatInt(int64(before+1), 10)+"\n")
	})
}
