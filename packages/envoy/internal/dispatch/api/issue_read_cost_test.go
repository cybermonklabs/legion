package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// issueReadCostShape describes one seeded issue for TestIssueReadCostDoesNotGrowWithTheIssue.
type issueReadCostShape struct {
	name            string
	project         string
	docs            int
	deepestVersions int
	comments        int
	openAsks        int
	children        int
	backlinks       int
	// raceVersion995BeforeCut moves version 995's created_at before version 990's cut while
	// leaving 991-994 and 996-1000 after it, modelling an out-of-order transaction timestamp.
	raceVersion995BeforeCut bool
}

// seededCostIssue holds the identifiers and cut time of one seeded shape.
type seededCostIssue struct {
	shape      issueReadCostShape
	key        string
	deepestID  string
	citerID    string
	cutAtV990  time.Time
	cutRFC3339 string
}

// artifactVersionStats holds the two counters of P6 for artifact_versions: index entries returned
// across all indexes on artifact_versions (idx_tup_read) and table rows returned
// (seq_tup_read + idx_tup_fetch).
type artifactVersionStats struct {
	indexEntries int64
	tableRows    int64
}

func readArtifactVersionStats(t *testing.T, pool *store.Pool) artifactVersionStats {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
		t.Fatalf("flush connection statistics: %v", err)
	}
	var got artifactVersionStats
	if err := pool.QueryRow(ctx, `
		select coalesce((select sum(idx_tup_read) from pg_stat_user_indexes where relname = 'artifact_versions'), 0),
		       coalesce((select seq_tup_read + idx_tup_fetch from pg_stat_user_tables where relname = 'artifact_versions'), 0)
	`).Scan(&got.indexEntries, &got.tableRows); err != nil {
		t.Fatalf("read artifact_versions statistics: %v", err)
	}
	return got
}

func (after artifactVersionStats) sub(before artifactVersionStats) artifactVersionStats {
	return artifactVersionStats{
		indexEntries: after.indexEntries - before.indexEntries,
		tableRows:    after.tableRows - before.tableRows,
	}
}

// encodeRequirementDocUpdate encodes a Yjs initial state for a spec document containing one
// requirement block (#r1) so GET /api/v1/issues/{key}/coverage exercises its full path
// (requirement parsing, refs.IssueDescendants, and servingBlockCounts).
func encodeRequirementDocUpdate(t *testing.T, markdown string) []byte {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse spec markdown: %v", err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(tr *crdt.Transaction) error {
		return pmdoc.UpdateHolding(tr, fragment, tree, nil)
	}); err != nil {
		t.Fatalf("encode spec Yjs tree: %v", err)
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

// seedCostShape seeds one shape in a single SQL transaction, mirroring seed-issue-shape.
func seedCostShape(t *testing.T, pool *store.Pool, shape issueReadCostShape, specMarkdown string, specUpdate []byte) seededCostIssue {
	t.Helper()
	ctx := context.Background()
	const actor = `{"kind":"user","id":"alice"}`
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	issueKey := shape.project + "-1"
	hostKey := shape.project + "-2"

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed %s: %v", shape.name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed %s (%s): %v", shape.name, what, err)
		}
	}

	exec("project", `
		insert into projects (key, name, default_assignee, created_at)
		values ($1, $2, 'alice', $3)
	`, shape.project, "Cost "+shape.name, base.Add(-2*time.Minute))

	exec("issues and children", `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank, created_at, updated_at)
		select $1 || '-' || n, $1, n, 'Cost ' || $2 || ' issue ' || n,
		       case when n between 3 and 2 + $3 then $4 end,
		       $5::jsonb, 'U', $6, $6
		from generate_series(1, 2 + $3) n
	`, shape.project, shape.name, shape.children, issueKey, actor, base.Add(-time.Minute))

	exec("documents", `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		select $1, $2,
		       case when n = 1 then 'spec' else 'doc-' || n end,
		       case when n = 1 then 'spec.md' else 'doc-' || n || '.md' end,
		       'doc', n = 1, $3::jsonb, $4
		from generate_series(1, $5) n
	`, issueKey, shape.project, actor, base, shape.docs)

	var deepestID string
	if err := tx.QueryRow(ctx, `
		select id::text from artifacts where issue_key = $1 and is_primary
	`, issueKey).Scan(&deepestID); err != nil {
		t.Fatalf("seed %s: read deepest doc id: %v", shape.name, err)
	}

	// Versions: doc-1 gets deepestVersions (1 second apart starting at base), every other doc gets 1.
	exec("versions", `
		insert into artifact_versions (artifact_id, number, markdown, mime, authors, summary, named, created_at)
		select a.id, v,
		       case when a.is_primary then $2 else '# Doc ' || a.slug || ' v' || v || E'\n' end,
		       'text/markdown',
		       jsonb_build_array($3::jsonb),
		       'Version ' || v,
		       v = 1,
		       $4::timestamptz + make_interval(secs => v - 1)
		from artifacts a
		cross join lateral generate_series(1, case when a.is_primary then $5 else 1 end) v
		where a.issue_key = $1
	`, issueKey, specMarkdown, actor, base, shape.deepestVersions)

	if shape.raceVersion995BeforeCut {
		// Cut is base + 989.5s (half a second after version 990 at base + 989s).
		// Version 995 holds base + 989.25s (before the cut) while 991-994 and 996-1000 hold
		// base + 990s..999s (all after the cut).
		exec("race version 995 timestamp", `
			update artifact_versions
			set created_at = $2
			where artifact_id = $1::uuid and number = 995
		`, deepestID, base.Add(989*time.Second+250*time.Millisecond))
	}

	// Seed live spec update and requirement block index so GET /api/v1/issues/{key}/coverage runs
	// requirement parsing, refs.IssueDescendants, and servingBlockCounts.
	exec("spec doc_updates", `
		insert into doc_updates (artifact_id, version, update, content_changed)
		values ($1::uuid, 1, $2, true)
	`, deepestID, specUpdate)
	specNodeID := issueKey + "/spec#b-r1"
	exec("spec requirement block", `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 'r1', $2, 'requirement', 'sha-r1', 'The issue read stays flat.', $3, $4)
	`, deepestID, specNodeID, shape.deepestVersions, base)

	// Own comments on the issue.
	exec("own comments", `
		insert into comments (issue_key, author, body, created_at)
		select $1, $2::jsonb, 'Own comment ' || n, $3
		from generate_series(1, $4) n
	`, issueKey, actor, base, shape.comments)

	// Own open asks and their opening events (required by applyOpenedEventIDs).
	exec("open asks", `
		with inserted as (
			insert into asks (issue_key, author, question, created_at)
			select $1, $2::jsonb, 'Open question ' || n || '?', $3
			from generate_series(1, $4) n
			returning id, question
		), numbered as (
			select id, question, row_number() over (order by id) as seq from inserted
		)
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, seq, 'ask.opened', $2::jsonb,
		       jsonb_build_object('id', id::text, 'issue_key', $1, 'question', question, 'state', 'open', 'author', $2::jsonb),
		       false, $3
		from numbered
	`, issueKey, actor, base, shape.openAsks)
	exec("issue last_seq", `
		update issues set last_seq = $2 where key = $1
	`, issueKey, shape.openAsks)

	// Backlinks: comments on hostKey mentioning issueKey.
	exec("backlinks", `
		with citing as (
			insert into comments (issue_key, author, body, created_at)
			select $1, $2::jsonb, 'See ' || $3 || ' #' || n, $4
			from generate_series(1, $5) n
			returning id
		)
		insert into refs (from_kind, from_id, to_kind, to_id)
		select 'comment', id::text, 'issue', $3 from citing
	`, hostKey, actor, issueKey, base, shape.backlinks)
	// One citing document on hostKey mentioning issueKey/spec so GET
	// /api/v2/artifacts/{id}/references?direction=out exercises a cited document whose version
	// history grows across shapes without altering issueKey's own document count.
	var citerID string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ($1, $2, 'citer', 'citer.md', 'doc', false, $3::jsonb, $4)
		returning id::text
	`, hostKey, shape.project, actor, base).Scan(&citerID); err != nil {
		t.Fatalf("seed %s (citer document): %v", shape.name, err)
	}
	exec("citer version", `
		insert into artifact_versions (artifact_id, number, markdown, mime, authors, summary, named, created_at)
		values ($1::uuid, 1, $2, 'text/markdown', jsonb_build_array($3::jsonb), 'Version 1', true, $4)
	`, citerID, "See dispatch://"+issueKey+"/artifact/spec.\n", actor, base)
	exec("citer outgoing ref", `
		insert into refs (from_kind, from_id, to_kind, to_id)
		values ('artifact', $1, 'artifact', $2)
	`, citerID, issueKey+"/spec")

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit seed %s: %v", shape.name, err)
	}

	cut := base.Add(989*time.Second + 500*time.Millisecond)
	return seededCostIssue{
		shape:      shape,
		key:        issueKey,
		deepestID:  deepestID,
		citerID:    citerID,
		cutAtV990:  cut,
		cutRFC3339: cut.UTC().Format(time.RFC3339Nano),
	}
}

func sentStatementsSince(t *testing.T, sent *storetest.SentStatements, mark int) []storetest.SentStatement {
	t.Helper()
	if blind := sent.Blind(); len(blind) > 0 {
		t.Fatalf("SentStore was blind to %d event(s): %v", len(blind), blind)
	}
	all := sent.Statements()
	out := make([]storetest.SentStatement, 0, len(all)-mark)
	for _, stmt := range all[mark:] {
		if strings.TrimSpace(stmt.SQL) == storetest.PoolPing {
			continue
		}
		out = append(out, stmt)
	}
	return out
}

func containsArtifactVersionsStatement(stmts []storetest.SentStatement) bool {
	target := strings.TrimSpace(artifactVersionsStatement)
	for _, stmt := range stmts {
		if strings.TrimSpace(stmt.SQL) == target {
			return true
		}
	}
	return false
}

// TestIssueReadCostDoesNotGrowWithTheIssue (check c-db-calls, R2): over five seeded issue sizes
// (small, medium, large, deep, wide), every issue read, document read, version read and coverage
// read sends the same number of database statements across every size, no /api/v2 read sends
// artifactVersionsStatement, and artifact_versions index entries and table rows stay bounded per
// P6 and P9 (at the present and at a cut, plus the out-of-order race case and count(*) control).
// It holds each in both states of the count kept in the background, for a process that holds its
// definition: counted, every seeded issue with its stored count, and uncounted, none, whose
// issue reads send the live count statement in their second batch; each state's control subtest
// holds the v1 read to the count statements of its state, beside the v1 read in the form none.
func TestIssueReadCostDoesNotGrowWithTheIssue(t *testing.T) {
	t.Parallel()

	database := storetest.Open(t)
	// SingleConnection runs the seeding and all pg_stat_user_* counter reads on one backend so
	// no other connection can flush statistics into artifact_versions between readings.
	single := storetest.SingleConnection(t, database)
	ctx := context.Background()
	if _, err := single.Pool.Exec(ctx, `alter table artifact_versions set (autovacuum_enabled = false)`); err != nil {
		t.Fatalf("disable autovacuum on artifact_versions: %v", err)
	}

	const specMarkdown = "# Spec\n\n:::requirement{#r1}\nThe issue read stays flat.\n:::\n"
	specUpdate := encodeRequirementDocUpdate(t, specMarkdown)

	shapes := []issueReadCostShape{
		{name: "small", project: "CSML", docs: 1, deepestVersions: 1, comments: 1, openAsks: 1, children: 1, backlinks: 1},
		{name: "medium", project: "CMED", docs: 100, deepestVersions: 100, comments: 100, openAsks: 100, children: 100, backlinks: 100},
		{name: "large", project: "CLRG", docs: 1000, deepestVersions: 1000, comments: 1000, openAsks: 1000, children: 1000, backlinks: 1000},
		{name: "deep", project: "CDEP", docs: 1, deepestVersions: 1000, comments: 1, openAsks: 1, children: 1, backlinks: 1},
		{name: "wide", project: "CWID", docs: 1000, deepestVersions: 1, comments: 1, openAsks: 1, children: 1, backlinks: 1},
	}
	raceShape := issueReadCostShape{
		name: "race", project: "CRAC", docs: 1, deepestVersions: 1000, comments: 1, openAsks: 1, children: 1, backlinks: 1,
		raceVersion995BeforeCut: true,
	}

	seeded := make([]seededCostIssue, len(shapes))
	byName := map[string]seededCostIssue{}
	for index, shape := range shapes {
		seeded[index] = seedCostShape(t, single.Pool, shape, specMarkdown, specUpdate)
		byName[shape.name] = seeded[index]
	}
	raceIssue := seedCostShape(t, single.Pool, raceShape, specMarkdown, specUpdate)

	if _, err := single.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze seeded shapes: %v", err)
	}

	// The process holds this build's count definition, so each issue read takes the count kept in
	// the background, and the test runs it with none of the seeded issues counted and with every
	// one counted (countEveryIssue). Its worker counts on the test's own pool, whose statements
	// never read artifact_versions, so the counters the reads are bounded by stay their own.
	identity := refs.NewBacklinkIdentity(database.Pool, "issue-read-cost", slog.New(slog.DiscardHandler))
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the count definition: %v", err)
	}
	definition, registered := identity.Current()
	if !registered {
		t.Fatal("the process registered no count definition over a database its own build migrated")
	}
	worker := &refs.BacklinkWorker{Pool: database.Pool, Definition: definition.ID, Process: "issue-read-cost", Logger: slog.New(slog.DiscardHandler)}
	everyIssue := append([]seededCostIssue{raceIssue}, seeded...)
	// requireCounted holds every seeded issue to have a stored count under the definition where
	// counted is true, and none where it is false.
	requireCounted := func(counted bool) {
		t.Helper()
		for _, issue := range everyIssue {
			stored, err := refs.ReadStoredBacklinkCount(ctx, database.Pool, issue.key, definition.ID, model.Actor{})
			if err != nil {
				t.Fatalf("the stored read of %s: %v", issue.key, err)
			}
			if stored.Stored != counted {
				t.Fatalf("%s (%s) has a stored count %v, want %v", issue.key, issue.shape.name, stored.Stored, counted)
			}
		}
	}
	countEveryIssue := func() {
		t.Helper()
		if err := refs.MarkEveryIssue(ctx, database.Pool, "issue read cost"); err != nil {
			t.Fatal(err)
		}
		// The test's worker is the only one that counts, so a pass that leaves a debt has taken or
		// counted something. The loop ends on that progress and has no clock: the package's parallel
		// tests can slow the count of more than a thousand seeded issues past any wait.
		for {
			pass, err := worker.Pass(ctx)
			if err != nil {
				t.Fatalf("a backlink pass failed: %v", err)
			}
			untaken, issueMarks := refstest.BacklinkOwed(t, database.Pool, definition.ID)
			if untaken+issueMarks == 0 {
				break
			}
			if pass.Taken == 0 && pass.Counted == 0 {
				t.Fatalf("a backlink pass took and counted nothing (%+v) while definition %s owes %d raw marks and %d issue marks", pass, definition.ID, untaken, issueMarks)
			}
		}
		requireCounted(true)
	}
	uncountEveryIssue := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `delete from issue_backlink_counts where definition_id = $1`, definition.ID); err != nil {
			t.Fatalf("take the stored counts out: %v", err)
		}
		requireCounted(false)
	}
	requireCounted(false)

	singleHandler, _, _ := newTestServer(t, testServerOptions{
		store:          single,
		documentClock:  clocktest.Held(),
		backlinkCounts: identity,
	})
	// Flush seeding and server-setup stats before any measured request.
	_ = readArtifactVersionStats(t, single.Pool)

	// Control row: count(*) over deep's 1,000 versions must exceed the per-document probe bound,
	// proving pg_stat_user_indexes / pg_stat_user_tables distinguishes a scan from a probe.
	t.Run("control count(*) exceeds bound", func(t *testing.T) {
		deep := byName["deep"]
		before := readArtifactVersionStats(t, single.Pool)
		var count int
		if err := single.Pool.QueryRow(ctx, `select count(*) from artifact_versions where artifact_id = $1::uuid`, deep.deepestID).Scan(&count); err != nil {
			t.Fatalf("control count(*): %v", err)
		}
		delta := readArtifactVersionStats(t, single.Pool).sub(before)
		t.Logf("control count(*) on deep (%d versions): idx_tup_read=%d table_rows=%d", count, delta.indexEntries, delta.tableRows)
		if count != 1000 {
			t.Fatalf("control count(*) = %d, want 1000", count)
		}
		if delta.indexEntries <= 2 && delta.tableRows <= 2 {
			t.Fatalf("control count(*) read idx_tup_read=%d table_rows=%d, want > 2 so counters distinguish a scan from a probe",
				delta.indexEntries, delta.tableRows)
		}
	})

	type costRow struct {
		name string
		// sizes names which seeded shapes this row runs over (nil => all five sizes).
		sizes []string
		// path builds the request URL for an issue.
		path func(seededCostIssue) string
		// v2 marks /api/v2 reads, which must never send artifactVersionsStatement.
		v2 bool
		// maxVersionStats returns the upper bound on (idx_tup_read, table_rows) for artifact_versions;
		// nil leaves version-row counters unchecked (e.g. v1 issue read, coverage).
		maxVersionStats func(issue seededCostIssue, body []byte) (maxIdx, maxRows int64)
		// checkResponse checks route-specific answer properties (e.g. version number / download filename).
		checkResponse func(t *testing.T, issue seededCostIssue, respHeader http.Header, body []byte)
	}

	expectedDownloadName := func(issue seededCostIssue, version int) string {
		if version >= issue.shape.deepestVersions {
			return "spec.md"
		}
		return fmt.Sprintf("spec-v%d.md", version)
	}
	checkVersionJSON := func(wantNumber int) func(*testing.T, seededCostIssue, http.Header, []byte) {
		return func(t *testing.T, issue seededCostIssue, _ http.Header, body []byte) {
			t.Helper()
			var decoded artifactVersionText
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatalf("%s: decode version JSON: %v", issue.shape.name, err)
			}
			if decoded.Number != wantNumber {
				t.Errorf("%s: answered version %d, want %d", issue.shape.name, decoded.Number, wantNumber)
			}
		}
	}
	checkVersionDownload := func(wantFilename func(seededCostIssue) string) func(*testing.T, seededCostIssue, http.Header, []byte) {
		return func(t *testing.T, issue seededCostIssue, header http.Header, _ []byte) {
			t.Helper()
			want := attachmentDisposition(wantFilename(issue))
			if got := header.Get("Content-Disposition"); got != want {
				t.Errorf("%s: Content-Disposition = %q, want %q", issue.shape.name, got, want)
			}
		}
	}

	perDocBound := func(issue seededCostIssue, _ []byte) (int64, int64) {
		return int64(issue.shape.docs), int64(issue.shape.docs)
	}
	zeroVersionBound := func(seededCostIssue, []byte) (int64, int64) {
		return 0, 0
	}
	oneDocBound := func(seededCostIssue, []byte) (int64, int64) {
		return 1, 1
	}
	listedDocsBound := func(_ seededCostIssue, body []byte) (int64, int64) {
		var listed struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(body, &listed)
		n := int64(len(listed.Items))
		return n, n
	}
	presentVersionBound := func(seededCostIssue, []byte) (int64, int64) {
		return 2, 2
	}

	rows := []costRow{
		{
			name: "v1 issue read",
			path: func(in seededCostIssue) string { return "/api/v1/issues/" + in.key },
		},
		{
			name:            "v2 issue read",
			path:            func(in seededCostIssue) string { return "/api/v2/issues/" + in.key },
			v2:              true,
			maxVersionStats: perDocBound,
		},
		{
			name:            "v2 issue read exclude=artifacts",
			path:            func(in seededCostIssue) string { return "/api/v2/issues/" + in.key + "?exclude=artifacts" },
			v2:              true,
			maxVersionStats: zeroVersionBound,
		},
		{
			name: "v1 coverage",
			path: func(in seededCostIssue) string { return "/api/v1/issues/" + in.key + "/coverage" },
			checkResponse: func(t *testing.T, issue seededCostIssue, _ http.Header, body []byte) {
				t.Helper()
				var cov displaymodel.IssueCoverage
				if err := json.Unmarshal(body, &cov); err != nil {
					t.Fatalf("%s: decode coverage: %v", issue.shape.name, err)
				}
				if len(cov.Requirements) != 1 || cov.Requirements[0].BlockID != "r1" {
					t.Errorf("%s: coverage requirements = %+v, want [r1]", issue.shape.name, cov.Requirements)
				}
			},
		},
		{
			name:            "v2 artifact row",
			path:            func(in seededCostIssue) string { return "/api/v2/artifacts/" + in.deepestID },
			v2:              true,
			maxVersionStats: oneDocBound,
		},
		{
			name:            "v2 issue artifact list",
			path:            func(in seededCostIssue) string { return "/api/v2/issues/" + in.key + "/artifacts" },
			v2:              true,
			maxVersionStats: listedDocsBound,
		},
		{
			// A page of twenty documents with their text and blocks, over the sizes whose project
			// holds more than a page: the page sends the same statements however many documents its
			// project holds.
			name:  "v2 project artifact list include=text,blocks",
			sizes: []string{"medium", "large", "wide"},
			path: func(in seededCostIssue) string {
				return "/api/v2/projects/" + in.shape.project + "/artifacts?include=text,blocks&limit=20"
			},
			v2: true,
			checkResponse: func(t *testing.T, issue seededCostIssue, _ http.Header, body []byte) {
				t.Helper()
				var listed struct {
					Items []map[string]json.RawMessage `json:"items"`
				}
				if err := json.Unmarshal(body, &listed); err != nil {
					t.Fatalf("%s: decode the project's documents: %v", issue.shape.name, err)
				}
				if len(listed.Items) != 20 {
					t.Fatalf("%s: the page lists %d documents, want 20", issue.shape.name, len(listed.Items))
				}
				for index, item := range listed.Items {
					if item["markdown"] == nil || item["blocks"] == nil {
						t.Fatalf("%s: listed document %d carries no markdown or no blocks", issue.shape.name, index)
					}
				}
			},
		},
		{
			name: "v2 outgoing references",
			path: func(in seededCostIssue) string {
				return "/api/v2/artifacts/" + in.citerID + "/references?direction=out"
			},
			v2:              true,
			maxVersionStats: oneDocBound,
			checkResponse: func(t *testing.T, issue seededCostIssue, _ http.Header, body []byte) {
				t.Helper()
				var listed struct {
					Items []struct {
						Kind     string          `json:"kind"`
						ToID     string          `json:"to_id"`
						Artifact json.RawMessage `json:"artifact"`
					} `json:"items"`
				}
				if err := json.Unmarshal(body, &listed); err != nil {
					t.Fatalf("%s: decode outgoing references: %v", issue.shape.name, err)
				}
				if len(listed.Items) != 1 || listed.Items[0].Kind != "artifact" || listed.Items[0].ToID != issue.key+"/spec" {
					t.Fatalf("%s: outgoing references = %+v, want one edge to %s/spec", issue.shape.name, listed.Items, issue.key)
				}
				var row map[string]json.RawMessage
				if err := json.Unmarshal(listed.Items[0].Artifact, &row); err != nil {
					t.Fatalf("%s: decode cited artifact row: %v", issue.shape.name, err)
				}
				facts := newestVersionFactsOf(t, row)
				if facts.Count == nil || *facts.Count != issue.shape.deepestVersions {
					t.Errorf("%s: cited artifact version_count = %v, want %d", issue.shape.name, facts.Count, issue.shape.deepestVersions)
				}
				if facts.Number == nil || *facts.Number != issue.shape.deepestVersions {
					t.Errorf("%s: cited artifact latest_version = %v, want %d", issue.shape.name, facts.Number, issue.shape.deepestVersions)
				}
			},
		},
		{
			name:            "v1 version 1 JSON",
			path:            func(in seededCostIssue) string { return "/api/v1/artifacts/" + in.deepestID + "/versions/1" },
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionJSON(1),
		},
		{
			name: "v1 version 1 download",
			path: func(in seededCostIssue) string {
				return "/api/v1/artifacts/" + in.deepestID + "/versions/1?download=true"
			},
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionDownload(func(in seededCostIssue) string { return expectedDownloadName(in, 1) }),
		},
		{
			name:            "v2 version 1 JSON",
			path:            func(in seededCostIssue) string { return "/api/v2/artifacts/" + in.deepestID + "/versions/1" },
			v2:              true,
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionJSON(1),
		},
		{
			name: "v2 version 1 download",
			path: func(in seededCostIssue) string {
				return "/api/v2/artifacts/" + in.deepestID + "/versions/1?download=true"
			},
			v2:              true,
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionDownload(func(in seededCostIssue) string { return expectedDownloadName(in, 1) }),
		},
		{
			name:            "v1 version 990 JSON",
			sizes:           []string{"large", "deep"},
			path:            func(in seededCostIssue) string { return "/api/v1/artifacts/" + in.deepestID + "/versions/990" },
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionJSON(990),
		},
		{
			name:  "v1 version 990 download",
			sizes: []string{"large", "deep"},
			path: func(in seededCostIssue) string {
				return "/api/v1/artifacts/" + in.deepestID + "/versions/990?download=true"
			},
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionDownload(func(in seededCostIssue) string { return expectedDownloadName(in, 990) }),
		},
		{
			name:            "v2 version 990 JSON",
			sizes:           []string{"large", "deep"},
			path:            func(in seededCostIssue) string { return "/api/v2/artifacts/" + in.deepestID + "/versions/990" },
			v2:              true,
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionJSON(990),
		},
		{
			name:  "v2 version 990 download",
			sizes: []string{"large", "deep"},
			path: func(in seededCostIssue) string {
				return "/api/v2/artifacts/" + in.deepestID + "/versions/990?download=true"
			},
			v2:              true,
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionDownload(func(in seededCostIssue) string { return expectedDownloadName(in, 990) }),
		},
	}

	// Add one row for every declared include= member of GET /api/v2/issues/{key}.
	for _, member := range []string{
		"blocks", "comment_count", "open_asks", "children", "progress",
		"design_gates", "reach", "referenced_by_count", "legion",
	} {
		member := member
		rows = append(rows, costRow{
			name:            "v2 issue read include=" + member,
			path:            func(in seededCostIssue) string { return "/api/v2/issues/" + in.key + "?include=" + member },
			v2:              true,
			maxVersionStats: perDocBound,
		})
	}

	// Phase 1: measure artifact_versions index/table counters on SingleConnection before opening
	// any second pool on the database, in each state of the count (measureRows, measureCuts).
	type singleMeasure struct {
		stats  artifactVersionStats
		header http.Header
		body   []byte
	}
	resolveIssues := func(names []string) []seededCostIssue {
		if len(names) == 0 {
			return seeded
		}
		out := make([]seededCostIssue, 0, len(names))
		for _, name := range names {
			out = append(out, byName[name])
		}
		return out
	}

	measureRows := func() map[string]map[string]singleMeasure {
		measuredStats := map[string]map[string]singleMeasure{}
		for _, row := range rows {
			measuredStats[row.name] = map[string]singleMeasure{}
			for _, issue := range resolveIssues(row.sizes) {
				before := readArtifactVersionStats(t, single.Pool)
				resp := dispatchRequest(t, singleHandler, http.MethodGet, row.path(issue), nil, "alice")
				delta := readArtifactVersionStats(t, single.Pool).sub(before)
				if resp.Code != http.StatusOK {
					t.Fatalf("%s on %s (SingleConnection): status=%d body=%s", row.name, issue.shape.name, resp.Code, resp.Body.String())
				}
				measuredStats[row.name][issue.shape.name] = singleMeasure{
					stats:  delta,
					header: resp.Header().Clone(),
					body:   append([]byte(nil), resp.Body.Bytes()...),
				}
			}
		}
		return measuredStats
	}

	// Cut rows on deep and the race row, measured on SingleConnection first.
	type cutCase struct {
		name         string
		issue        seededCostIssue
		version      int
		download     bool
		maxIdx       int64
		maxRows      int64
		wantFilename string
	}
	deep := byName["deep"]
	cutCases := []cutCase{
		{
			name:     "v1 version 990 JSON at cut",
			issue:    deep,
			version:  990,
			download: false,
			maxIdx:   2 + 11,
			maxRows:  2 + 11,
		},
		{
			name:         "v1 version 990 download at cut",
			issue:        deep,
			version:      990,
			download:     true,
			maxIdx:       2 + 11,
			maxRows:      2 + 11,
			wantFilename: "spec.md",
		},
		{
			name:     "v1 version 1 JSON at cut",
			issue:    deep,
			version:  1,
			download: false,
			maxIdx:   2 + 1,
			maxRows:  2 + 1,
		},
		{
			name:         "v1 version 1 download at cut",
			issue:        deep,
			version:      1,
			download:     true,
			maxIdx:       2 + 1,
			maxRows:      2 + 1,
			wantFilename: "spec-v1.md",
		},
		{
			name:         "v1 version 990 download at cut (race: version 995 before cut)",
			issue:        raceIssue,
			version:      990,
			download:     true,
			maxIdx:       2 + 11,
			maxRows:      2 + 11,
			wantFilename: "spec-v990.md",
		},
	}
	cutPath := func(c cutCase) string {
		q := url.Values{}
		q.Set("as_of", c.issue.cutRFC3339)
		if c.download {
			q.Set("download", "true")
		}
		return fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?%s", c.issue.deepestID, c.version, q.Encode())
	}
	measureCuts := func() []singleMeasure {
		cutMeasures := make([]singleMeasure, len(cutCases))
		for index, tc := range cutCases {
			before := readArtifactVersionStats(t, single.Pool)
			resp := dispatchRequest(t, singleHandler, http.MethodGet, cutPath(tc), nil, "alice")
			delta := readArtifactVersionStats(t, single.Pool).sub(before)
			if resp.Code != http.StatusOK {
				t.Fatalf("%s (SingleConnection): status=%d body=%s", tc.name, resp.Code, resp.Body.String())
			}
			cutMeasures[index] = singleMeasure{
				stats:  delta,
				header: resp.Header().Clone(),
				body:   append([]byte(nil), resp.Body.Bytes()...),
			}
		}
		return cutMeasures
	}

	// costState is one state of the count the reads run in, uncounted (no seeded issue has a
	// stored count) or counted (every one has), with what phase 1 measured in it.
	type costState struct {
		name     string
		measured map[string]map[string]singleMeasure
		cuts     []singleMeasure
	}
	uncounted := &costState{name: "uncounted", measured: measureRows(), cuts: measureCuts()}
	countEveryIssue()
	counted := &costState{name: "counted", measured: measureRows(), cuts: measureCuts()}

	// Phase 2: measure sent statements on a fresh server backed by storetest.SentStore, counted
	// first, then with the stored counts taken out (uncountEveryIssue). In each state, warm-up
	// reads come first so pgx's one-time type-OID lookups on a fresh pool do not inflate the first
	// measured row's statement count.
	sent := &storetest.SentStatements{}
	sentStore := storetest.SentStore(t, database, sent)
	sentHandler, _, _ := newTestServer(t, testServerOptions{
		store:          sentStore,
		documentClock:  clocktest.Held(),
		backlinkCounts: identity,
	})
	liveCount := strings.TrimSpace(backlinkCountText(t, "issue", nil))
	for _, state := range []*costState{counted, uncounted} {
		if state == uncounted {
			uncountEveryIssue()
		}
		for _, warm := range []string{"/api/v1/issues/" + byName["small"].key, "/api/v2/issues/" + byName["small"].key + "?include=referenced_by_count"} {
			if read := dispatchRequest(t, sentHandler, http.MethodGet, warm, nil, "alice"); read.Code != http.StatusOK {
				t.Fatalf("warm-up read %s on SentStore: status=%d body=%s", warm, read.Code, read.Body.String())
			}
		}
		t.Run(state.name, func(t *testing.T) {
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					issues := resolveIssues(row.sizes)
					var baselineCount int
					var baselineSize string
					for index, issue := range issues {
						mark := len(sent.Statements())
						resp := dispatchRequest(t, sentHandler, http.MethodGet, row.path(issue), nil, "alice")
						stmts := sentStatementsSince(t, sent, mark)
						if resp.Code != http.StatusOK {
							t.Fatalf("%s on %s: status=%d body=%s", row.name, issue.shape.name, resp.Code, resp.Body.String())
						}
						m := state.measured[row.name][issue.shape.name]
						t.Logf("%-36s size=%-6s stmts=%-2d idx_tup_read=%-5d table_rows=%-5d",
							row.name, issue.shape.name, len(stmts), m.stats.indexEntries, m.stats.tableRows)

						if index == 0 {
							baselineCount = len(stmts)
							baselineSize = issue.shape.name
						} else if len(stmts) != baselineCount {
							t.Errorf("%s: statement count grew across sizes: %s=%d, %s=%d",
								row.name, baselineSize, baselineCount, issue.shape.name, len(stmts))
						}

						if row.v2 && containsArtifactVersionsStatement(stmts) {
							t.Errorf("%s on %s: sent artifactVersionsStatement on a /api/v2 read", row.name, issue.shape.name)
						}

						if row.maxVersionStats != nil {
							maxIdx, maxRows := row.maxVersionStats(issue, m.body)
							if m.stats.indexEntries > maxIdx || m.stats.tableRows > maxRows {
								t.Errorf("%s on %s: artifact_versions idx_tup_read=%d (max %d), table_rows=%d (max %d)",
									row.name, issue.shape.name, m.stats.indexEntries, maxIdx, m.stats.tableRows, maxRows)
							}
						}

						if row.checkResponse != nil {
							row.checkResponse(t, issue, m.header, m.body)
						}
					}
				})
			}

			for index, tc := range cutCases {
				t.Run(tc.name, func(t *testing.T) {
					mark := len(sent.Statements())
					resp := dispatchRequest(t, sentHandler, http.MethodGet, cutPath(tc), nil, "alice")
					stmts := sentStatementsSince(t, sent, mark)
					if resp.Code != http.StatusOK {
						t.Fatalf("%s: status=%d body=%s", tc.name, resp.Code, resp.Body.String())
					}
					m := state.cuts[index]
					t.Logf("%-62s stmts=%-2d idx_tup_read=%-5d table_rows=%-5d",
						tc.name, len(stmts), m.stats.indexEntries, m.stats.tableRows)
					if m.stats.indexEntries > tc.maxIdx || m.stats.tableRows > tc.maxRows {
						t.Errorf("%s: artifact_versions idx_tup_read=%d (max %d), table_rows=%d (max %d)",
							tc.name, m.stats.indexEntries, tc.maxIdx, m.stats.tableRows, tc.maxRows)
					}
					if tc.download {
						want := attachmentDisposition(tc.wantFilename)
						if got := m.header.Get("Content-Disposition"); got != want {
							t.Errorf("%s: Content-Disposition = %q, want %q", tc.name, got, want)
						}
					} else {
						checkVersionJSON(tc.version)(t, tc.issue, m.header, m.body)
					}
				})
			}

			// The state is the one it names: every size's v1 read sends the stored read, and the
			// issue's own live count statement only where no count is stored. The stored read is a
			// column of a statement the read sends anyway, so the v1 read sends as many statements as
			// its read in the form none, and, uncounted, three more: the live count and its two plan
			// settings (queueLocalSetting).
			t.Run("control the v1 read's count statements", func(t *testing.T) {
				sentBy := func(path string) []storetest.SentStatement {
					t.Helper()
					mark := len(sent.Statements())
					if resp := dispatchRequest(t, sentHandler, http.MethodGet, path, nil, "alice"); resp.Code != http.StatusOK {
						t.Fatalf("GET %s: status=%d body=%s", path, resp.Code, resp.Body.String())
					}
					return sentStatementsSince(t, sent, mark)
				}
				for _, issue := range seeded {
					none := sentBy("/api/v1/issues/" + issue.key + "?referenced_by_count=none")
					read := sentBy("/api/v1/issues/" + issue.key)
					var stored, live int
					for _, stmt := range read {
						switch {
						case storedReadStatement.MatchString(stmt.SQL):
							stored++
						case strings.TrimSpace(stmt.SQL) == liveCount:
							live++
						}
					}
					if wantLive := map[bool]int{true: 1}[state == uncounted]; stored != 1 || live != wantLive {
						t.Errorf("the v1 read of %s (%s) sent the stored read %d times and the issue's live count %d times, want once and %d times",
							issue.key, issue.shape.name, stored, live, wantLive)
					}
					if more := map[bool]int{true: 3}[state == uncounted]; len(read) != len(none)+more {
						t.Errorf("the v1 read of %s (%s) sent %d statements and its read in the form none %d, want %d more",
							issue.key, issue.shape.name, len(read), len(none), more)
					}
				}
			})
		})
	}
}
