package api

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type blockWithReferences struct {
	ID         string `json:"id"`
	References struct {
		Asks     int `json:"asks"`
		Comments int `json:"comments"`
	} `json:"references"`
}

type anchoredRecord struct {
	Anchor struct {
		BlockID string `json:"block_id"`
	} `json:"anchor"`
}

func TestQuoteAnchorsRecordBlockAndBlocksCountReferences(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Block anchor", "Introduction.\n\nTarget passage.\n")

	blocks := decodeBody[[]blockWithReferences](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	if len(blocks) != 2 {
		t.Fatalf("blocks = %#v, want introduction and target", blocks)
	}
	target := blocks[1]

	comment := decodeBody[anchoredRecord](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor": map[string]string{"artifact": "spec", "quote": "Target passage"},
		"body":   "Please clarify this.",
	}, "alice"))
	if comment.Anchor.BlockID != target.ID {
		t.Fatalf("comment anchor block_id = %q, want %q", comment.Anchor.BlockID, target.ID)
	}

	ask := decodeBody[anchoredRecord](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"anchor":   map[string]string{"artifact": "spec", "quote": "Target passage"},
		"question": "Is this complete?",
	}, "alice"))
	if ask.Anchor.BlockID != target.ID {
		t.Fatalf("ask anchor block_id = %q, want %q", ask.Anchor.BlockID, target.ID)
	}

	blocks = decodeBody[[]blockWithReferences](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	if got := blocks[1].References; got.Comments != 1 || got.Asks != 1 {
		t.Fatalf("target block references = %#v, want one comment and one ask", got)
	}
}

const mainBlockReferencesStatement = `
		select anchor_block_id,
		       count(*) filter (where kind = 'comment'),
		       count(*) filter (where kind = 'ask')
		from (
			select anchor->>'block_id' as anchor_block_id, 'comment' as kind
			from comments
			where anchor->>'artifact_id' = $1 and anchor->>'block_id' is not null and anchor->>'block_id' <> ''
			union all
			select anchor->>'block_id' as anchor_block_id, 'ask' as kind
			from asks
			where anchor->>'artifact_id' = $1 and anchor->>'block_id' is not null and anchor->>'block_id' <> ''
		) anchored
		group by anchor_block_id
	`

type anchoredPosts struct {
	table, author, anchor, copied string
	count                         int
}

func (posts anchoredPosts) write(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	text, column, value := "body", "", ""
	arguments := []any{issue, posts.author, posts.anchor, posts.count}
	if posts.table == "asks" {
		text, column, value = "question", ", block_artifact_id", ", nullif($5, '')::uuid"
		arguments = append(arguments, posts.copied)
	}
	seedExec(t, database, fmt.Sprintf("%+v", posts), `insert into `+posts.table+` (issue_key, author, `+text+`, anchor`+column+`)
		select $1, jsonb_build_object('kind', 'user', 'id', $2::text), 'An anchored post.', $3::jsonb`+value+`
		from generate_series(1, $4::int)`, arguments...)
}

// TestBlockCountsAreMainsForEveryFormOfAnchor holds the counts, which find an anchor by its document in an index, for an
// anchor that spells its document another way and for one that names no block or an empty one. Each reader of the
// document gets the counts of main's statement.
func TestBlockCountsAreMainsForEveryFormOfAnchor(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	seedMember(t, rig.database, rig.deps, "carol", "restricted", brokerTestProject)
	issue := rig.issue(t, brokerTestProject, "Counted blocks", map[string]any{"spec": "Introduction.\n\nTarget passage.\n"})
	var spec string
	if err := rig.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, issue).Scan(&spec); err != nil {
		t.Fatal(err)
	}
	other := createIssueDocument(t, rig.handler, issue, "notes.md", "# Notes\n").ID
	blocks := decodeBody[[]blockWithReferences](t, rig.asPerson(t, http.MethodGet, "/api/v1/artifacts/"+spec+"/blocks", nil))
	if len(blocks) != 2 {
		t.Fatalf("blocks = %#v, want introduction and target", blocks)
	}
	target := blocks[1].ID

	at := func(document, block string) string {
		return fmt.Sprintf(`{"artifact_id":%q,"block_id":%s}`, document, block)
	}
	passage := at(spec, fmt.Sprintf("%q", target))
	for _, posts := range []anchoredPosts{
		{table: "comments", author: "alice", anchor: passage, count: 3},
		{table: "asks", author: "alice", anchor: passage, count: 1},
		{table: "asks", author: "alice", anchor: passage, copied: other, count: 1},

		{table: "comments", author: "alice", anchor: at(spec, `""`), count: 1},
		{table: "comments", author: "alice", anchor: at(spec, "null"), count: 1},
		{table: "comments", author: "alice", anchor: fmt.Sprintf(`{"artifact_id":%q}`, spec), count: 1},
		{table: "comments", author: "alice", anchor: "null", count: 1},
		{table: "comments", author: "alice", anchor: at(strings.ToUpper(spec), fmt.Sprintf("%q", target)), count: 1},
		{table: "comments", author: "alice", anchor: at(other, fmt.Sprintf("%q", target)), count: 1},
		{table: "asks", author: "alice", anchor: at("not-a-document", fmt.Sprintf("%q", target)), copied: spec, count: 1},
		{table: "asks", author: "alice", anchor: at(other, fmt.Sprintf("%q", target)), copied: spec, count: 1},
		{table: "asks", author: "alice", anchor: at(strings.ToUpper(spec), fmt.Sprintf("%q", target)), copied: spec, count: 1},
		{table: "asks", author: "alice", anchor: at(spec, `""`), count: 1},
		{table: "asks", author: "alice", anchor: at(spec, "null"), count: 1},
		{table: "asks", author: "alice", anchor: fmt.Sprintf(`{"artifact_id":%q}`, spec), count: 1},
		{table: "asks", author: "alice", anchor: "null", count: 1},
	} {
		posts.write(t, rig.database, issue)
	}
	rig.makePrivate(t)

	type document struct {
		ID     string                `json:"id"`
		Blocks []blockWithReferences `json:"blocks"`
	}
	one := func(response *httptest.ResponseRecorder) []blockWithReferences {
		return decodeBody[document](t, response).Blocks
	}
	surfaces := []struct {
		path   string
		blocks func(*httptest.ResponseRecorder) []blockWithReferences
	}{
		{"/api/v1/artifacts/" + spec + "/blocks", func(response *httptest.ResponseRecorder) []blockWithReferences {
			return decodeBody[[]blockWithReferences](t, response)
		}},
		{"/api/v1/artifacts/" + spec + "/text?blocks=true", one},
		{"/api/v2/artifacts/" + spec + "?include=blocks", one},
		{"/api/v2/issues/" + issue + "/artifacts?include=text,blocks", func(response *httptest.ResponseRecorder) []blockWithReferences {
			rows := decodeBody[page[document]](t, response).Items
			if len(rows) < 2 {
				t.Fatalf("the list holds %d documents, want at least two, whose texts it reads in one batch", len(rows))
			}
			for _, row := range rows {
				if row.ID == spec {
					return row.Blocks
				}
			}
			t.Fatalf("the list names no spec %s", spec)
			return nil
		}},
	}
	want := model.BlockReferences{Comments: 3, Asks: 2}
	rows, err := rig.database.Pool.Query(t.Context(), mainBlockReferencesStatement, spec)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := scanBlockReferences(rows); err != nil || !maps.Equal(got, map[string]model.BlockReferences{target: want}) {
		t.Fatalf("main's statement counts %v (%v), want %v on the target alone", got, err, want)
	}
	for _, reader := range []struct {
		name   string
		viewer store.Viewer
	}{
		{"a full member outside the private project", store.Viewer{Sees: []string{brokerTestProject}, Person: "bob", Open: true}},
		{"a limited member", store.Viewer{Sees: []string{brokerTestProject}, Person: "carol"}},
	} {
		ctx := store.WithViewer(t.Context(), reader.viewer)
		if got, err := rig.served.blockReferences(ctx, spec); err != nil || !maps.Equal(got, map[string]model.BlockReferences{target: want}) {
			t.Errorf("%s counts %v (%v), want %v on the target alone", reader.name, got, err, want)
		}
		for _, surface := range surfaces {
			response := dispatchRequest(t, rig.handler, http.MethodGet, surface.path, nil, reader.viewer.Person)
			requireTaken(t, reader.name+" reads "+surface.path, response, http.StatusOK)
			var got model.BlockReferences
			for _, block := range surface.blocks(response) {
				if block.ID == target {
					got = model.BlockReferences{Comments: block.References.Comments, Asks: block.References.Asks}
				}
			}
			if got != want {
				t.Errorf("%s reads %+v on the target at %s, want %+v", reader.name, got, surface.path, want)
			}
		}
	}
}

type anchoredReads struct{ whole, entries int64 }

func readBlockCounts(t *testing.T, database *store.Store, asRequest bool, statement, document string) (map[string]model.BlockReferences, map[string]anchoredReads) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(statement string) {
		t.Helper()
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	reads := func() map[string]anchoredReads {
		t.Helper()
		now := map[string]anchoredReads{}
		for _, table := range []string{"asks", "comments"} {
			var read anchoredReads
			if err := tx.QueryRow(ctx, `select pg_stat_get_xact_numscans(('public.' || $1)::regclass),
				(select sum(pg_stat_get_xact_tuples_returned(i.indexrelid))::bigint from pg_index i where i.indrelid = ('public.' || $1)::regclass)`, table).
				Scan(&read.whole, &read.entries); err != nil {
				t.Fatalf("read what the transaction read of %s: %v", table, err)
			}
			now[table] = read
		}
		return now
	}
	exec(everyProjectSettings)
	exec("set local enable_seqscan = off")
	exec("set local max_parallel_workers_per_gather = 0")
	before := reads()
	if asRequest {
		exec("set local role " + store.RequestRole)
	}
	rows, err := tx.Query(ctx, statement, document)
	if err != nil {
		t.Fatal(err)
	}
	counts, err := scanBlockReferences(rows)
	if err != nil {
		t.Fatal(err)
	}
	exec("reset role")
	after := reads()
	for table, read := range after {
		after[table] = anchoredReads{read.whole - before[table].whole, read.entries - before[table].entries}
	}
	return counts, after
}

func TestTheBlockCountsReadTheAnchorsOfTheirDocumentAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const document = "a7200000-0000-4000-8000-000000000001"
	const otherDocument = "a7200000-0000-4000-8000-000000000002"
	const anchored, others = 3, 400
	seedExec(t, database, "a project", `insert into projects (key, name, default_assignee) values ('HOME', 'Home', 'alice')`)
	seedExec(t, database, "its issue", `insert into issues (key, project_key, number, title, created_by, rank) values ('HOME-1', 'HOME', 1, 'Anchored posts', $1, 'U')`, wordsAuthor)
	seedExec(t, database, "the documents", `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'HOME-1', 'HOME', 'target-doc', 'Target doc', 'doc', $3),
		       ($2::uuid, 'HOME-1', 'HOME', 'other-doc', 'Other doc', 'doc', $3)`, document, otherDocument, wordsAuthor)
	for table, text := range map[string]string{"asks": "question", "comments": "body"} {
		seedExec(t, database, "the anchored "+table, `insert into `+table+` (issue_key, author, `+text+`, anchor)
			select 'HOME-1', $1::jsonb, 'An anchored post.', jsonb_build_object('block_id', 'passage',
				'artifact_id', case when n <= $4::int then $2::text else $3::text end)
			from generate_series(1, $4::int + $5::int) n`, wordsAuthor, document, otherDocument, anchored, others)
		seedExec(t, database, "the planner's statistics of "+table, "analyze "+table)
	}
	want := map[string]model.BlockReferences{"passage": {Comments: anchored, Asks: anchored}}
	for _, read := range []struct {
		name, statement string
		asRequest, few  bool
	}{
		{"main's statement as the owner", mainBlockReferencesStatement, false, true},
		{"main's statement as a request", mainBlockReferencesStatement, true, false},
		{"the counts as the owner", blockReferencesStatement, false, true},
		{"the counts as a request", blockReferencesStatement, true, true},
	} {
		counts, tables := readBlockCounts(t, database, read.asRequest, read.statement, document)
		if !maps.Equal(counts, want) {
			t.Errorf("%s: %v, want %v", read.name, counts, want)
		}
		for table, reads := range tables {
			if few := reads.whole == 0 && reads.entries <= 4*anchored; few != read.few {
				t.Errorf("%s: read %s whole %d times and took %d entries of its indexes, where %d of its %d rows are anchored on the document; want few entries and no whole read: %t",
					read.name, table, reads.whole, reads.entries, anchored, anchored+others, read.few)
			}
		}
	}
}

func TestQuoteAnchorAcrossTopLevelBlocksKeepsBlockIDNull(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Cross-block anchor", "One.\n\nTwo.\n")

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor": map[string]string{"artifact": "spec", "quote": "One. Two."},
		"body":   "This crosses paragraphs.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create cross-block comment: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := decodeBody[struct {
		Anchor struct {
			BlockID *string `json:"block_id"`
		} `json:"anchor"`
	}](t, created)
	if comment.Anchor.BlockID != nil {
		t.Fatalf("cross-block anchor block_id = %q, want null", *comment.Anchor.BlockID)
	}
}
