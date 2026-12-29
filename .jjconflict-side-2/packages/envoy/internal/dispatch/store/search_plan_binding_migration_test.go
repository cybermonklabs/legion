package store

import (
	"strings"
	"testing"
)

func TestSearchPlanBindingsAreRemovedFromStoredLexicalInputs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const previous = 20261225133430
	db := openMigratedTestStore(t, previous)
	seedSearchItemsProject(t, db)
	issue := seedSearchItemsIssue(t, db, 1, "Existing task plan")
	document := seedSearchItemsRow(t, db, "primary plan", `insert into artifacts
		(issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'SRCH', 'plan', 'plan.md', 'doc', true, $2) returning id::text`, issue, searchItemsAlice)
	const dependencyWord = "umbraflint"
	const childStem = "zkadjac"
	const prose = "Search the cinnabar compass."
	const markdown = ":::plan_task{#build needs=\"dispatch://PRIV-1/artifact/plan-md#b-umbraflint\" owner=\"literal issue=\" issue=\"dispatch://ZKADJACENT-2\" role=\"implementer\"}\n" + prose + "\n:::\n"
	seedSearchItemsVersion(t, db, document, 1, markdown)
	seedSearchItemsVersion(t, db, document, 2, "A later revision.\n\n"+markdown)
	stale := seedSearchItemsRow(t, db, "plan awaiting an index refresh", `insert into artifacts
		(issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'SRCH', 'stale', 'stale.md', 'doc', $2) returning id::text`, issue, searchItemsAlice)
	seedSearchItemsVersion(t, db, stale, 1, markdown)
	drainSearchItems(t, db)
	seedSearchItemsVersion(t, db, stale, 2, "The newest revision has no binding. Search larch needles.")
	checkStale := func(before bool) {
		t.Helper()
		var version int
		var indexed, vector string
		if err := db.Pool.QueryRow(ctx, `select d.number, s.text, s.search::text
			from document_search d join search_items s on s.kind = 'document' and s.id = d.artifact_id::text
			where d.artifact_id = $1::uuid`, stale).Scan(&version, &indexed, &vector); err != nil {
			t.Fatal(err)
		}
		if version != 2 || strings.Contains(indexed, dependencyWord) != before ||
			strings.Contains(vector, dependencyWord) != before || strings.Contains(indexed, "larch") == before ||
			strings.Contains(vector, "larch") == before {
			t.Errorf("queued new revision (before rebuild=%t) left the old shared search text or vector: version=%d text=%q search=%q",
				before, version, indexed, vector)
		}
	}
	checkStale(true)
	seedSearchItemsExec(t, db, "whole and compact historical issue rows", `
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, spec_artifact_id, spec_version, search)
		select 'issue', i.key, i.key, i.project_key, v.number, v.number, v.created_at, i.title, 'event', v.artifact_id, v.number,
		       ts_filter(i.search, '{a}') || case when v.number = 1 then strip(v.search) else setweight(v.search, 'C') end
		from issues i, artifact_versions v where i.key = $1 and v.artifact_id = $2::uuid`, issue, document)
	seedSearchItemsExec(t, db, "compact historical issue mark", `
		insert into search_text_versions_spec (id, event_seq, spec_vector, fill_token)
		values ($1, 1, 'version', gen_random_uuid())`, issue)

	assertInputs := func(phase string, bindings bool, versions int) {
		t.Helper()
		rows, err := db.Pool.Query(ctx, `
			select 'artifact_versions/' || number, search::text from artifact_versions where artifact_id = $1::uuid
			union all select 'document_search', search::text from document_search where artifact_id = $1::uuid
			union all select 'issues', search::text from issues where key = $2
			union all select 'search_items/' || kind || '/text', text from search_items
				where (kind, id) in (('document', $1::text), ('issue', $2))
			union all select 'search_items/' || kind || '/vector', search::text from search_items
				where (kind, id) in (('document', $1::text), ('issue', $2))
			union all select 'search_text_versions/' || event_seq, search::text from search_text_versions
				where kind = 'issue' and id = $2`, document, issue)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		seen := make(map[string]bool)
		for rows.Next() {
			var location, value string
			if err := rows.Scan(&location, &value); err != nil {
				t.Fatal(err)
			}
			if seen[location] {
				t.Fatalf("%s: duplicate %s", phase, location)
			}
			seen[location] = true
			lower := strings.ToLower(value)
			if !strings.Contains(lower, "cinnabar") || strings.Contains(lower, dependencyWord) != bindings ||
				strings.Contains(lower, childStem) != bindings {
				t.Errorf("%s: %s has wrong plan binding or prose lexemes: %s", phase, location, value)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(seen) != versions+8 {
			t.Fatalf("%s: checked %d representations, want %d: %v", phase, len(seen), versions+8, seen)
		}
	}
	assertInputs("old corpus", true, 2)
	if t.Failed() {
		t.FailNow()
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	assertInputs("after migration before queue drain", false, 2)
	checkStale(false)
	drainSearchItems(t, db)
	assertInputs("after queue drain", false, 2)

	var stored string
	if err := db.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1::uuid and number = 1`, document).Scan(&stored); err != nil || stored != markdown {
		t.Fatalf("upgrade changed the stored document: %v", err)
	}
	seedSearchItemsVersion(t, db, document, 3, "Future revision.\n\n"+markdown)
	drainSearchItems(t, db)
	assertInputs("after a future write", false, 3)
}
