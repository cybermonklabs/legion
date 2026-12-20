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

// seededPassage is a document seedBlockDocument wrote: its id, its latest markdown, and the block of
// it a search matched, with the block's text and where it starts in the markdown, in characters.
type seededPassage struct {
	document, markdown, block, blockText string
	start                                int
}

// seedBlockDocument writes, in project ITEM with issue ITEM-1, a document whose latest version is
// markdown, and a block of it, block, whose text starts at the character start of that markdown and
// runs length characters, as the block index stores a block (document_blocks, document_block_texts).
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

// blockHit is a search's hit on seeded's block: its href names the block, as search writes it.
func (seeded seededPassage) blockHit(snippet string) going.Hit {
	return going.Hit{Kind: "document", ID: seeded.document, Title: "notes.md", Snippet: snippet, Block: seeded.block,
		Href: "/issues/ITEM-1/artifacts/notes?q=marker#b-" + text.EncodeBlockID(seeded.block)}
}

// TestAHitsBodyIsThePassageSearchMatched: a hit whose href names a block is given the passage that
// block stands in - the characters of its document's latest version that start at most 150 before
// the block's start - and no more than its runes, so a document of 10,000 characters whose matched
// block starts at character 7,000 gives a body that holds the block's marker word, at most 600
// characters long, where the document's first characters would hold none of it.
func TestAHitsBodyIsThePassageSearchMatched(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	markdown := strings.Repeat("Filler words of the long notes. ", 219)[:7000] + "The pelican marker sits in this block." + strings.Repeat(" More filler.", 230)
	markdown = markdown[:10000]
	seeded := seedBlockDocument(t, database.Pool, markdown, 7000, 38)
	hit := seeded.blockHit("The <mark>marker</mark> word")
	texts, err := goingItemText(context.Background(), database.Pool, []going.Hit{hit}, 600)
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

// A hit whose href names no block is given search's own snippet for it, cut to its runes, and so is
// a block hit whose block's text the document's latest version no longer holds; a page none of
// whose hits names a block makes no statement.
func TestAHitWithNoBlockIsGivenItsSnippet(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seeded := seedBlockDocument(t, database.Pool, strings.Repeat("Ünïcödé text — 日本語. ", 40), 100, 20)
	comment := going.Hit{Kind: "comment", ID: "00000000-0000-4000-8000-00000000000c", Href: "/issues/ITEM-1#comment-c", Snippet: "A comment's matched words — ü and more"}
	gone := seeded.blockHit("the snippet of a block that is gone")
	gone.Block = "0f0e0d0c-0000-4000-8000-000000000000"
	gone.Href = "/issues/ITEM-1/artifacts/notes#b-" + text.EncodeBlockID(gone.Block)
	texts, err := goingItemText(context.Background(), database.Pool, []going.Hit{comment, gone}, 12)
	if err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	for _, hit := range []going.Hit{comment, gone} {
		if got, want := texts[hit.Key()].Passage, text.HeadRunes(hit.Snippet, 12); got != want {
			t.Errorf("%s reads %q, want its snippet cut to 12 runes, %q", hit.Key(), got, want)
		}
	}
	recorder := &storetest.StatementRecorder{}
	pool := storetest.Traced(t, database.Pool, recorder, nil)
	if _, err := goingItemText(context.Background(), pool, []going.Hit{comment}, 100); err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	if statements := recorder.Statements(); len(statements) != 0 {
		t.Fatalf("a page of no block hit made %d statements (%v), want none", len(statements), statements)
	}
}

// The passage is cut by runes and not by bytes: a document of two-, three- and four-byte
// characters gives the characters asked for, where text.HeadRunes cuts them.
func TestThePassageIsCutToRunes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	// Numbered sentences, so the matched block's text stands once in the document.
	var sentences []string
	for i := range 30 {
		sentences = append(sentences, fmt.Sprintf("Déjà vu %02d — 🛰🛰 two satellites. ", i))
	}
	markdown := strings.Join(sentences, "")
	start := len([]rune(strings.Join(sentences[:12], "")))
	seeded := seedBlockDocument(t, database.Pool, markdown, start, len([]rune(sentences[12])))
	hit := seeded.blockHit("")
	for _, runes := range []int{3, 9, 13, 600} {
		texts, err := goingItemText(context.Background(), database.Pool, []going.Hit{hit}, runes)
		if err != nil {
			t.Fatalf("goingItemText cut to %d runes: %v", runes, err)
		}
		if got, want := texts[hit.Key()].Passage, text.HeadRunes(string([]rune(markdown)[start-150:]), runes); got != want {
			t.Errorf("cut to %d runes the passage reads %q, want %q", runes, got, want)
		}
	}
}

// A page of hits costs one statement however many of them name a block.
func TestGoingItemTextReadsOnePageInOneStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seeded := seedBlockDocument(t, database.Pool, strings.Repeat("Plain words. ", 200), 500, 26)
	recorder := &storetest.StatementRecorder{}
	pool := storetest.Traced(t, database.Pool, recorder, nil)
	hits := []going.Hit{seeded.blockHit("a"), {Kind: "comment", ID: "00000000-0000-4000-8000-00000000000d", Snippet: "b"}}
	if _, err := goingItemText(context.Background(), pool, hits, 100); err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	if statements := recorder.Statements(); len(statements) != 1 {
		t.Fatalf("one page of %d hits made %d statements (%v), want one", len(hits), len(statements), statements)
	}
}

// A search result reaches the answerer with its snippet as plain text: the marks search draws the
// matched words with are dropped and the HTML search escapes is read back, so the model is given
// the words a reader reads.
func TestASearchHitCarriesItsSnippetAsPlainText(t *testing.T) {
	t.Parallel()
	hit := goingHitOf(displaymodel.SearchResult{
		Kind: "comment", ID: "c", Href: "/issues/ITEM-1#comment-c", Snippet: "The <mark>pelican</mark> &amp; the &lt;heron&gt;",
	})
	if hit.Snippet != "The pelican & the <heron>" {
		t.Fatalf("the hit is %+v, want its snippet as plain text", hit)
	}
}

// TestANamedIssueJoinsOnlyWhereTheAskerMaySeeIt: the issues a question names are read as issue hits
// only where the run's project holds them and the viewer sees their project: of ITEM-7 (seen),
// SECRET-1 (a project the viewer does not see) and ITEM-99 (no issue), a viewer that sees ITEM is
// answered ITEM-7 alone, with its title and href; scoped to another project, it is answered none.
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

// TestAnIssueHitCarriesItsFields: an issue hit's body is its snippet as its passage and its fields
// apart, read in the same statement as the page's passages: its status, its assignee, how many of
// its children are open (any status but done), who holds its claim and its pull requests. An issue
// with three open children and one done child names 3; one with no assignee, no claim and no pull
// request says so.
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
	texts, err := goingItemText(context.Background(), database.Pool, hits, 600)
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

// TestAnIssueHitsPassageStaysWithinItsCapBesideItsFields: an issue hit's passage is cut to the cap
// and its fields line stands apart, so a field cannot push the passage past it: an issue whose
// snippet runs past contracts.GoingHitRuneMax and which has a pull request is given a passage of
// exactly the cap and its fields, pull request included, apart. A body counted whole, snippet and
// fields, was 638 characters at a cap of 600 (INFRA-1588 S3).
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
	texts, err := goingItemText(context.Background(), database.Pool, []going.Hit{hit}, contracts.GoingHitRuneMax)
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

// TestAnIssueHitCarriesItsPullRequests: an issue hit's fields end with its pull requests, newest
// number first, each with its state where Dispatch holds its row: the pull request attributed to
// the issue (pull_request_heads.issue_key) and each pull request its external links name, read in
// the same statement as its other fields. A link that names no pull request is none, and a pull
// request named both ways is named once. So a question that asks which pull request did an
// issue's work is answered from the hit (INFRA-1588 S3: #5283 on INFRA-5534).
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
	texts, err := goingItemText(context.Background(), database.Pool,
		[]going.Hit{{Kind: "issue", ID: "ITEM-7", Href: "/issues/ITEM-7", Snippet: "The heron count"}}, 600)
	if err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	want := "status: done; assignee: none; open children: 0; claimed by: nobody; pull requests: #20, #12 (merged), #9 (closed)"
	if got := texts["issue:ITEM-7"].Fields; got != want {
		t.Errorf("the issue hit's fields read %q, want %q", got, want)
	}
}

// TestAPullRequestStoredUnderTwoSpellingsIsNamedOnce: pull_request_heads keys a row by repository
// and number as spelled, so one pull request can hold two rows whose repository differs in case,
// in different states. Attributed to the issue under both spellings and linked from it, it is
// named once, read from the row that wins its spellings (delivery.HeadWinsItsSpellings), and the
// read answers no SQLSTATE 21000, which would fail the card of every seed holding the issue. Which
// state it names is the database's collation's, so the test does not say.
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
	texts, err := goingItemText(context.Background(), database.Pool,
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

// TestAnIssueHitNamesItsNewestTenPullRequests: an issue's links are not bounded in number, so its
// fields name its newest 10 pull requests and say how many more it has: an issue that links 50
// names #50 to #41 and "and 40 more", where each would otherwise have stood outside the passage's
// cap and the seed's budget.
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
	texts, err := goingItemText(context.Background(), database.Pool,
		[]going.Hit{{Kind: "issue", ID: "ITEM-7", Href: "/issues/ITEM-7", Snippet: "The heron count"}}, 600)
	if err != nil {
		t.Fatalf("goingItemText: %v", err)
	}
	want := "status: done; assignee: none; open children: 0; claimed by: nobody; pull requests: #50, #49, #48, #47, #46, #45, #44, #43, #42, #41, and 40 more"
	if got := texts["issue:ITEM-7"].Fields; got != want {
		t.Errorf("the issue hit's fields read %q, want %q", got, want)
	}
}

// TestTheLinkArmMatchesEachLinksPatternOnce: an issue's links are matched against
// refs.PullRequestURLPattern once each. Postgres inlines a lateral subquery that has no fence, and
// then writes regexp_match(l.url, ...) into each expression that reads its result, so the pattern
// runs several times per link (an issue of 16,000 links read in 4-6 s); `offset 0` keeps the
// lateral a node of its own. The verbose plan of goingItemTextQuery for one issue of 200 links
// names regexp_match once; with `offset 0` removed it names it in every expression that reads the
// match, more than once.
func TestTheLinkArmMatchesEachLinksPatternOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mustExecItemText(t, database.Pool, `insert into projects (key, name, default_assignee) values ('ITEM', 'Items', 'alice')`)
	mustExecItemText(t, database.Pool, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('ITEM-7', 'ITEM', 7, 'The heron count', 'done', '{"kind":"user","id":"alice"}', 'A')`)
	mustExecItemText(t, database.Pool, `
		insert into issue_external_links (issue_key, url, kind)
		select 'ITEM-7', 'https://github.com/acme/heron/pull/' || n, 'url' from generate_series(1, 200) n`)
	mustExecItemText(t, database.Pool, `analyze issue_external_links`)
	var plan string
	if err := database.Pool.QueryRow(context.Background(), `explain (verbose, format json) `+goingItemTextQuery,
		[]string{"issue"}, []string{"ITEM-7"}, []string{""}, 600).Scan(&plan); err != nil {
		t.Fatalf("explain goingItemTextQuery: %v", err)
	}
	if got := strings.Count(plan, "regexp_match("); got != 1 {
		t.Errorf("the plan names regexp_match %d times, want once: the link arm's lateral was inlined, so the pattern runs once for each expression that reads it\n%s", got, plan)
	}
}
