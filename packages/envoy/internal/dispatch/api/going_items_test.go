package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var goingTestViewer = *model.ServerViewer

func mustExecItemText(t *testing.T, pool *store.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", strings.TrimSpace(sql), err)
	}
}

func addItemTextVersion(t *testing.T, pool *store.Pool, artifactID string, number int, markdown string) {
	t.Helper()
	mustExecItemText(t, pool, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')`,
		artifactID, number, markdown)
}

type seededPassage struct {
	document, markdown, block, blockText string
	start                                int
}

func seedBlockDocument(t *testing.T, pool *store.Pool, markdown string, start, length int) seededPassage {
	t.Helper()
	mustExecItemText(t, pool, `insert into projects (key, name, default_assignee) values ('ITEM', 'Items', 'alice') on conflict do nothing`)
	mustExecItemText(t, pool, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('ITEM-1', 'ITEM', 1, 'Items', '{"kind":"user","id":"alice"}', 'A') on conflict do nothing`)
	seeded := seededPassage{markdown: markdown, block: "9d3c1f2e-77a0-4b8e-9c55-2f1e0a6b4c3d", start: start}
	if err := pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('ITEM-1', 'ITEM', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&seeded.document); err != nil {
		t.Fatalf("seed the document: %v", err)
	}
	addItemTextVersion(t, pool, seeded.document, 1, "# An earlier draft")
	addItemTextVersion(t, pool, seeded.document, 2, markdown)
	seeded.blockText = string([]rune(markdown)[start : start+length])
	mustExecItemText(t, pool, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, $2::text, $1::text || '#' || $2::text, 'paragraph', md5($3::text), left($3::text, 200), 2, now())`, seeded.document, seeded.block, seeded.blockText)
	mustExecItemText(t, pool, `insert into document_block_texts (artifact_id, block_id, version, text) values ($1, $2, 2, $3)`,
		seeded.document, seeded.block, seeded.blockText)
	return seeded
}

func (seeded seededPassage) blockHit(snippet string) going.Hit {
	return going.Hit{Kind: "document", ID: seeded.document, Title: "notes.md", Snippet: snippet, Block: seeded.block,
		Href: "/issues/ITEM-1/artifacts/notes?q=marker#b-" + text.EncodeBlockID(seeded.block)}
}

func TestAHitsBodyIsThePassageSearchMatched(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	markdown := strings.Repeat("Filler words of the long notes. ", 219)[:7000] + "The pelican marker sits in this block." + strings.Repeat(" More filler.", 230)
	markdown = markdown[:10000]
	seeded := seedBlockDocument(t, database.Pool, markdown, 7000, 38)
	hit := seeded.blockHit("The <mark>marker</mark> word")
	texts, _, err := goingItemText(context.Background(), database.Pool, goingTestViewer, []going.Hit{hit}, 600)
	if err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	body := texts[hit.Key()].Passage
	if !strings.Contains(body, "pelican marker") || len([]rune(body)) > 600 {
		t.Fatalf("the block hit's body is %q (%d characters), want the passage holding the block's marker, at most 600 characters", body, len([]rune(body)))
	}
	if want := string([]rune(markdown)[7000-150:]); !strings.HasPrefix(want, body) {
		t.Errorf("the block hit's body does not start 150 characters before the block: %q", body)
	}
}

func TestAHitWithNoBlockIsGivenItsSnippet(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seeded := seedBlockDocument(t, database.Pool, strings.Repeat("Ünïcödé text — 日本語. ", 40), 100, 20)
	comment := going.Hit{Kind: "comment", ID: "00000000-0000-4000-8000-00000000000c", Href: "/issues/ITEM-1#comment-c", Snippet: "A comment's matched words — ü and more"}
	gone := seeded.blockHit("the snippet of a block that is gone")
	gone.Block = "0f0e0d0c-0000-4000-8000-000000000000"
	gone.Href = "/issues/ITEM-1/artifacts/notes#b-" + text.EncodeBlockID(gone.Block)
	texts, _, err := goingItemText(context.Background(), database.Pool, goingTestViewer, []going.Hit{comment, gone}, 12)
	if err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	for _, hit := range []going.Hit{comment, gone} {
		if got, want := texts[hit.Key()].Passage, text.HeadRunes(hit.Snippet, 12); got != want {
			t.Errorf("%s reads %q, want its snippet cut to 12 runes, %q", hit.Key(), got, want)
		}
	}
}

func TestThePassageIsCutToRunes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var sentences []string
	for i := range 30 {
		sentences = append(sentences, fmt.Sprintf("Déjà vu %02d — 🛰🛰 two satellites. ", i))
	}
	markdown := strings.Join(sentences, "")
	start := len([]rune(strings.Join(sentences[:12], "")))
	seeded := seedBlockDocument(t, database.Pool, markdown, start, len([]rune(sentences[12])))
	hit := seeded.blockHit("")
	for _, runes := range []int{3, 9, 13, 600} {
		texts, _, err := goingItemText(context.Background(), database.Pool, goingTestViewer, []going.Hit{hit}, runes)
		if err != nil {
			t.Fatalf("goingItemText cut to %d runes: %v", runes, err)
		}
		if got, want := texts[hit.Key()].Passage, text.HeadRunes(string([]rune(markdown)[start-150:]), runes); got != want {
			t.Errorf("cut to %d runes the passage reads %q, want %q", runes, got, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestGoingItemTextReadsOnePageInOneStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seeded := seedBlockDocument(t, database.Pool, strings.Repeat("Plain words. ", 200), 500, 26)
	recorder := &storetest.StatementRecorder{}
	pool := storetest.Traced(t, database.Pool, recorder, nil)
	hits := []going.Hit{seeded.blockHit("a"), {Kind: "comment", ID: "00000000-0000-4000-8000-00000000000d", Snippet: "b"}}
	if _, _, err := goingItemText(context.Background(), pool, goingTestViewer, hits, 100); err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	if statements := recorder.Statements(); len(statements) != 1 {
		t.Fatalf("one page of %d hits made %d statements (%v), want one", len(hits), len(statements), statements)
	}
}

func TestASearchHitCarriesItsSnippetAsPlainText(t *testing.T) {
	t.Parallel()
	hit := goingHitOf(displaymodel.SearchResult{
		Kind: "comment", ID: "c", Href: "/issues/ITEM-1#comment-c", Snippet: "The <mark>pelican</mark> &amp; the &lt;heron&gt;",
	})
	if hit.Snippet != "The pelican & the <heron>" {
		t.Fatalf("the hit is %+v, want its snippet as plain text", hit)
	}
}

func TestANamedIssueJoinsOnlyWhereTheAskerMaySeeIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mustExecItemText(t, database.Pool, `insert into projects (key, name, default_assignee) values ('ITEM', 'Items', 'alice'), ('SECRET', 'Secrets', 'alice')`)
	mustExecItemText(t, database.Pool, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('ITEM-7', 'ITEM', 7, 'The heron count', 'todo', '{"kind":"user","id":"alice"}', 'A'),
		       ('SECRET-1', 'SECRET', 1, 'The hidden count', 'todo', '{"kind":"user","id":"alice"}', 'B')`)
	viewer := model.Viewer{Person: "ada", Open: true, Sees: []string{"ITEM"}}
	keys := []string{"SECRET-1", "ITEM-7", "ITEM-99"}
	hits, err := goingNamedIssues(context.Background(), database.Pool, keys, "", viewer)
	if err != nil {
		t.Fatalf("goingNamedIssues: %v", err)
	}
	want := []going.Hit{{Kind: "issue", ID: "ITEM-7", Title: "The heron count", Href: "/issues/ITEM-7"}}
	if !slices.Equal(hits, want) {
		t.Errorf("the viewer was answered %+v, want %+v", hits, want)
	}
	if hits, err := goingNamedIssues(context.Background(), database.Pool, keys, "OTHER", viewer); err != nil || len(hits) != 0 {
		t.Errorf("scoped to project OTHER, the viewer was answered %+v, %v, want none", hits, err)
	}
}

func TestAnIssueHitCarriesItsFields(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mustExecItemText(t, database.Pool, `insert into projects (key, name, default_assignee) values ('ITEM', 'Items', 'alice')`)
	mustExecItemText(t, database.Pool, `
		insert into issues (key, project_key, number, title, status, assignee, claimed_by, claimed_at, created_by, rank)
		values ('ITEM-7', 'ITEM', 7, 'The heron count', 'in_progress', 'ada@example.test', '{"kind":"session","id":"s-ada"}', now(), '{"kind":"user","id":"alice"}', 'A'),
		       ('ITEM-8', 'ITEM', 8, 'A quiet issue', 'triage', null, null, null, '{"kind":"user","id":"alice"}', 'B')`)
	for number, status := range map[int]string{11: "todo", 12: "in_progress", 13: "review", 14: "done"} {
		mustExecItemText(t, database.Pool, `
			insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
			values ($1, 'ITEM', $2, 'A child', $3, 'ITEM-7', '{"kind":"user","id":"alice"}', $4)`,
			fmt.Sprintf("ITEM-%d", number), number, status, fmt.Sprintf("C%d", number))
	}
	hits := []going.Hit{
		{Kind: "issue", ID: "ITEM-7", Href: "/issues/ITEM-7", Snippet: "The heron count"},
		{Kind: "issue", ID: "ITEM-8", Href: "/issues/ITEM-8", Snippet: "A quiet issue"},
	}
	texts, _, err := goingItemText(context.Background(), database.Pool, goingTestViewer, hits, 600)
	if err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	for key, want := range map[string]going.Body{
		"issue:ITEM-7": {Passage: "The heron count", Fields: "status: in_progress; assignee: ada@example.test; open children: 3; claimed by: session s-ada; pull requests: none"},
		"issue:ITEM-8": {Passage: "A quiet issue", Fields: "status: triage; assignee: none; open children: 0; claimed by: nobody; pull requests: none"},
	} {
		if got := texts[key]; got != want {
			t.Errorf("%s reads %+v, want %+v", key, got, want)
		}
	}
}

func TestAnIssueHitsPassageStaysWithinItsCapBesideItsFields(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mustExecItemText(t, database.Pool, `insert into projects (key, name, default_assignee) values ('ITEM', 'Items', 'alice')`)
	mustExecItemText(t, database.Pool, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('ITEM-7', 'ITEM', 7, 'The heron count', 'done', '{"kind":"user","id":"alice"}', 'A')`)
	mustExecItemText(t, database.Pool, `
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, url)
		values ('acme/heron', 12, 'aaaaaaaa', 'merged', 'ITEM-7', 'https://github.com/acme/heron/pull/12')`)
	hit := going.Hit{Kind: "issue", ID: "ITEM-7", Href: "/issues/ITEM-7", Snippet: strings.Repeat("heron ", contracts.GoingHitRuneMax)}
	texts, _, err := goingItemText(context.Background(), database.Pool, goingTestViewer, []going.Hit{hit}, contracts.GoingHitRuneMax)
	if err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	body := texts[hit.Key()]
	if got := len([]rune(body.Passage)); got != contracts.GoingHitRuneMax {
		t.Errorf("the issue's passage is %d characters, want the cap of %d", got, contracts.GoingHitRuneMax)
	}
	if strings.Contains(body.Passage, "status:") || body.Fields != "status: done; assignee: none; open children: 0; claimed by: nobody; pull requests: #12 (merged)" {
		t.Errorf("the issue's body is %+v, want its fields apart from its passage", body)
	}
}

func TestAnIssueHitCarriesItsPullRequests(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mustExecItemText(t, database.Pool, `insert into projects (key, name, default_assignee) values ('ITEM', 'Items', 'alice')`)
	mustExecItemText(t, database.Pool, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('ITEM-7', 'ITEM', 7, 'The heron count', 'done', '{"kind":"user","id":"alice"}', 'A')`)
	mustExecItemText(t, database.Pool, `
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, url)
		values ('acme/heron', 12, 'aaaaaaaa', 'merged', 'ITEM-7', 'https://github.com/acme/heron/pull/12'),
		       ('acme/heron', 9, 'bbbbbbbb', 'closed', null, 'https://github.com/acme/heron/pull/9')`)
	mustExecItemText(t, database.Pool, `
		insert into issue_external_links (issue_key, url, kind)
		values ('ITEM-7', 'https://github.com/acme/heron/pull/12', 'url'),
		       ('ITEM-7', 'https://github.com/acme/heron/pull/9', 'url'),
		       ('ITEM-7', 'https://github.com/acme/other/pull/20', 'url'),
		       ('ITEM-7', 'https://example.test/the-heron-notes', 'url')`)
	texts, _, err := goingItemText(context.Background(), database.Pool, goingTestViewer,
		[]going.Hit{{Kind: "issue", ID: "ITEM-7", Href: "/issues/ITEM-7", Snippet: "The heron count"}}, 600)
	if err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	want := "status: done; assignee: none; open children: 0; claimed by: nobody; pull requests: #20, #12 (merged), #9 (closed)"
	if got := texts["issue:ITEM-7"].Fields; got != want {
		t.Errorf("the issue hit's fields read %q, want %q", got, want)
	}
}

func TestAPullRequestStoredUnderTwoSpellingsIsNamedOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mustExecItemText(t, database.Pool, `insert into projects (key, name, default_assignee) values ('ITEM', 'Items', 'alice')`)
	mustExecItemText(t, database.Pool, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('ITEM-7', 'ITEM', 7, 'The heron count', 'done', '{"kind":"user","id":"alice"}', 'A')`)
	mustExecItemText(t, database.Pool, `
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, url)
		values ('Acme/Widgets', 12, 'aaaaaaaa', 'merged', 'ITEM-7', 'https://github.com/Acme/Widgets/pull/12'),
		       ('acme/widgets', 12, 'bbbbbbbb', 'open', 'ITEM-7', 'https://github.com/acme/widgets/pull/12')`)
	mustExecItemText(t, database.Pool, `
		insert into issue_external_links (issue_key, url, kind) values ('ITEM-7', 'https://github.com/acme/widgets/pull/12', 'url')`)
	texts, _, err := goingItemText(context.Background(), database.Pool, goingTestViewer,
		[]going.Hit{{Kind: "issue", ID: "ITEM-7", Href: "/issues/ITEM-7", Snippet: "The heron count"}}, 600)
	if err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	fields := texts["issue:ITEM-7"].Fields
	if !strings.HasPrefix(fields, "status: done; assignee: none; open children: 0; claimed by: nobody; pull requests: #12 (") ||
		strings.Count(fields, "#12 (") != 1 {
		t.Errorf("the issue hit's fields read %q, want #12 named once, with one of its states", fields)
	}
}

func TestAnIssueHitNamesItsNewestTenPullRequests(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mustExecItemText(t, database.Pool, `insert into projects (key, name, default_assignee) values ('ITEM', 'Items', 'alice')`)
	mustExecItemText(t, database.Pool, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('ITEM-7', 'ITEM', 7, 'The heron count', 'done', '{"kind":"user","id":"alice"}', 'A')`)
	mustExecItemText(t, database.Pool, `
		insert into issue_external_links (issue_key, url, kind)
		select 'ITEM-7', 'https://github.com/acme/heron/pull/' || n, 'url' from generate_series(1, 50) n`)
	texts, _, err := goingItemText(context.Background(), database.Pool, goingTestViewer,
		[]going.Hit{{Kind: "issue", ID: "ITEM-7", Href: "/issues/ITEM-7", Snippet: "The heron count"}}, 600)
	if err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	want := "status: done; assignee: none; open children: 0; claimed by: nobody; pull requests: #50, #49, #48, #47, #46, #45, #44, #43, #42, #41, and 40 more"
	if got := texts["issue:ITEM-7"].Fields; got != want {
		t.Errorf("the issue hit's fields read %q, want %q", got, want)
	}
}

func TestAPassageOmitsThePlanBindingValuesAroundIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const block = "The pelican marker sits in this block."
	const task = ":::plan_task{#assemble role=\"implementer\" needs=\"dispatch://OTHER-1/artifact/plan-md#b-build\"" +
		" issue=\"dispatch://OTHER-2\"}\nAssemble the parts.\n:::"
	markdown := "# Plan\n\n" + task + "\n\n" + block
	seeded := seedBlockDocument(t, database.Pool, markdown, len([]rune(markdown))-len([]rune(block)), len([]rune(block)))
	hit := seeded.blockHit("The <mark>marker</mark> word")
	texts, _, err := goingItemText(context.Background(), database.Pool, goingTestViewer, []going.Hit{hit}, 600)
	if err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	passage := texts[hit.Key()].Passage
	if !strings.Contains(passage, "pelican marker") || !strings.Contains(passage, "Assemble the parts.") {
		t.Fatalf("the passage is %q, want the block and the task above it: this test would prove nothing", passage)
	}
	for _, named := range []string{"OTHER-1", "OTHER-2"} {
		if strings.Contains(passage, named) {
			t.Errorf("the passage names %s, an issue its reader may not see, and it goes to the answering model:\n%s", named, passage)
		}
	}
}
