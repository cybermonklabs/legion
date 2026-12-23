package api

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// tieIndexReader is one person whose page bob reads: the comments they write, and whether the tie
// of their newest one is then retracted.
type tieIndexReader struct {
	login     string
	comments  int
	retracted bool
}

// The boot builds graph_tuples_ties_in concurrently once it serves (store.BuildSearchIndexes), and
// the person page answers the same before and after. Three people write comments: alice the most
// (the page's top person), chen two, and dana three, the tie of dana's newest then retracted by a
// later tuple, so her page leaves that comment out. With the index dropped, as a database stands
// before the boot's build, bob reads each page: what main's statement answers through
// graph_tuples_as_of_in. The build then builds the index alone, readiness reads it, the catalog
// holds it as searchIndexes states it, both plans of whether alice's page shows read
// graph_tuples through it, and each page answers byte for byte what it answered before.
func TestThePersonPageReadsItsTiesThroughTheTieIndexOnceTheBootBuildsIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	createReferenceAPIProject(t, handler, "TIES")
	issue := createReferenceAPIIssue(t, handler, "TIES")
	readers := []tieIndexReader{{login: "alice", comments: 60}, {login: "chen", comments: 2}, {login: "dana", comments: 3, retracted: true}}
	retractedComment := ""
	for _, reader := range readers {
		for n := range reader.comments {
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
				map[string]any{"body": fmt.Sprintf("%s's comment %d", reader.login, n)}, reader.login)
			if created.Code != http.StatusCreated {
				t.Fatalf("write %s's comment %d: status=%d body=%s", reader.login, n, created.Code, created.Body.String())
			}
			if reader.retracted {
				retractedComment = decodeBody[model.Comment](t, created).ID
			}
		}
	}
	retraction, err := database.Pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select from_kind, from_id, kind, to_kind, to_id, now(), who, 0, false
		from graph_tuples
		where to_kind = 'person' and to_id = 'dana' and kind = 'authored_by' and from_id = $1
		order by seq desc limit 1`, retractedComment)
	if err != nil || retraction.RowsAffected() != 1 {
		t.Fatalf("retract the tie of dana's newest comment %s: %d rows, %v", retractedComment, retraction.RowsAffected(), err)
	}
	if _, err := database.Pool.Exec(ctx, `vacuum analyze graph_tuples`); err != nil {
		t.Fatalf("vacuum and analyze graph_tuples: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "drop index if exists "+store.GraphTuplesTiesInIndex); err != nil {
		t.Fatalf("drop %s, as a database stands before the boot builds it: %v", store.GraphTuplesTiesInIndex, err)
	}
	if ready, err := database.SearchIndexesReady(ctx); err != nil || ready {
		t.Errorf("with %s dropped, readiness reads %v, %v; want false", store.GraphTuplesTiesInIndex, ready, err)
	}

	before := readTieIndexPages(t, handler, readers, retractedComment)
	built, err := database.BuildSearchIndexes(ctx)
	if err != nil || !slices.Equal(built, []string{store.GraphTuplesTiesInIndex}) {
		t.Errorf("the boot's build with %s dropped built %q, %v; want it alone", store.GraphTuplesTiesInIndex, built, err)
	}
	if ready, err := database.SearchIndexesReady(ctx); err != nil || !ready {
		t.Errorf("after the boot's build, readiness reads %v, %v; want true", ready, err)
	}
	var definition string
	if err := database.Pool.QueryRow(ctx, `select coalesce((select indexdef from pg_indexes
		where schemaname = current_schema() and tablename = 'graph_tuples' and indexname = $1), '')`,
		store.GraphTuplesTiesInIndex).Scan(&definition); err != nil {
		t.Fatalf("read %s's definition: %v", store.GraphTuplesTiesInIndex, err)
	}
	const wantDefinition = `btree (to_kind, to_id, kind, from_kind, from_id, seq DESC) INCLUDE (asserted) WHERE ((to_kind = ANY (ARRAY['person'::text, 'session'::text])) AND (kind = ANY (ARRAY['authored_by'::text, 'alias_of'::text, 'delivered_to'::text])))`
	if _, method, _ := strings.Cut(definition, " USING "); method != wantDefinition {
		t.Errorf("the catalog holds %s as %q; want it USING %s", store.GraphTuplesTiesInIndex, definition, wantDefinition)
	}
	requireTieIndexPlans(t, ctx, database)

	after := readTieIndexPages(t, handler, readers, retractedComment)
	for at, reader := range readers {
		if after[at] != before[at] {
			t.Errorf("bob reads %s's page through %s as\n%s\nand before it was built as\n%s",
				reader.login, store.GraphTuplesTiesInIndex, after[at], before[at])
		}
	}
}

// readTieIndexPages reads each reader's page as bob, holds each to what its reader wrote (every
// comment but one whose tie was retracted), logs the answer's md5, and answers each body.
func readTieIndexPages(t *testing.T, handler http.Handler, readers []tieIndexReader, retractedComment string) []string {
	t.Helper()
	bodies := make([]string, len(readers))
	for at, reader := range readers {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/people/"+reader.login+"/nodes", nil, "bob")
		if response.Code != http.StatusOK {
			t.Fatalf("bob reads %s's page: status=%d body=%s", reader.login, response.Code, response.Body.String())
		}
		bodies[at] = response.Body.String()
		page := decodeBody[personNodes](t, response)
		want := reader.comments
		if reader.retracted {
			want--
		}
		if page.Total != want {
			t.Errorf("bob reads %s's page with total %d; want %d, every comment of theirs whose tie stands", reader.login, page.Total, want)
		}
		for _, row := range page.Rows {
			if row.ID == retractedComment {
				t.Errorf("bob reads %s's page with comment %s, whose newest tie to them retracts it: %s", reader.login, row.ID, bodies[at])
			}
		}
		sum := md5.Sum(response.Body.Bytes())
		t.Logf("bob reads %s's page: total %d, %d rows, md5 %s", reader.login, page.Total, len(page.Rows), hex.EncodeToString(sum[:]))
	}
	return bodies
}

// requireTieIndexPlans holds both plans of whether alice's page shows (personPageShownQuery), for
// bob, to reading graph_tuples through store.GraphTuplesTiesInIndex. Sequential scans are off: on
// a test's few hundred tuples the planner would otherwise read graph_tuples whole whatever its
// indexes.
func requireTieIndexPlans(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	arguments := []any{"alice", refs.VisibilityArg(model.Actor{Kind: "user", ID: "bob"})}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection for the generic plan: %v", err)
	}
	defer connection.Release()
	types, literals := statementLiterals(t, connection, personPageShownQuery, arguments)
	const seqScanOff = "set local enable_seqscan = off"
	for _, read := range []struct {
		name string
		plan json.RawMessage
	}{
		{"with its values", planWithoutSeqScans(t, database, personPageShownQuery, arguments...)},
		{"under the generic plan", explaintest.GenericPlan(t, ctx, connection, "person_page_shown", personPageShownQuery, types, literals, seqScanOff)},
	} {
		if !slices.ContainsFunc(explaintest.IndexScans(t, read.plan), func(scan explaintest.IndexScan) bool {
			return scan.Index == store.GraphTuplesTiesInIndex
		}) {
			t.Errorf("whether alice's page shows, %s, reads graph_tuples through no %s:\n%s",
				read.name, store.GraphTuplesTiesInIndex, explaintest.Outline(t, read.plan))
		}
	}
}
