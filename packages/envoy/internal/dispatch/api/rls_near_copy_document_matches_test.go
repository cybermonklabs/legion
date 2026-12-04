package api

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The fixture of TestTheNearCopyGatesDocumentMatchesStayNearTheFastPathWhileAProjectIsPrivate.
const (
	// nearCopyRLSSpecs is the public project whose issues hold the identical specs, which the
	// full member files in and which every viewer of the test sees.
	nearCopyRLSSpecs = "SPEC"
	// nearCopyRLSWide is a public project the agent's open viewer does not list.
	nearCopyRLSWide = "WIDE"
	// nearCopyRLSShut is the project that is private in one run of each pair, owned by alice; no
	// other person of the test sees it then.
	nearCopyRLSShut = "SHUT"
	// nearCopyRLSWord is the word every document of the fixture holds and no title does.
	nearCopyRLSWord = "quokka"
	// nearCopyRLSAgent is the agent session whose own file holds the word.
	nearCopyRLSAgent = "agent-spec-writer"
	// nearCopyRLSSpec is the markdown of every identical spec.
	nearCopyRLSSpec = "# Survey\n\nThe " + nearCopyRLSWord + " census counts every burrow on the northern ridge.\n"
)

// nearCopyRLSDocuments are the documents of the fixture that are no spec of SPEC: one of each kind
// and project the document rule decides differently, each holding nearCopyRLSWord.
var nearCopyRLSDocuments = []struct{ name, id, issue, project, session string }{
	{name: "SPEC's own document", id: "00000000-0000-4000-b000-000000000001", project: nearCopyRLSSpecs},
	{name: "WIDE's own document", id: "00000000-0000-4000-b000-000000000002", project: nearCopyRLSWide},
	{name: "WIDE-1's spec", id: "00000000-0000-4000-b000-000000000003", issue: nearCopyRLSWide + "-1", project: nearCopyRLSWide},
	{name: "SHUT's own document", id: "00000000-0000-4000-b000-000000000004", project: nearCopyRLSShut},
	{name: "SHUT-1's spec", id: "00000000-0000-4000-b000-000000000005", issue: nearCopyRLSShut + "-1", project: nearCopyRLSShut},
	{name: "the agent's file", id: "00000000-0000-4000-b000-000000000006", session: nearCopyRLSAgent},
}

// nearCopyRLSPrivateBound is how many times the shared buffers of dispatch_document_matches, in
// the near-copy gate's statement under a full member's viewer while SHUT is private, may be those
// of the same statement with every project public, the fast path, at the same documents.
//
// At 100 and at 400 identical specs the private run reads what the public run reads, 15 shared
// buffers and then 32 in each (1.00x). Where the function has no arm of the viewer's own list and
// calls the document rule for each spec, the private run reads 233 and then 1,576 (15.5x and
// 49.3x). The bound is 4x, about the geometric middle of 1.00x and 15.5x, the smaller ratio of the
// rule's calls, so each side is about four times from it: the public run reads few buffers, and a
// plan that reads a few dozen more in the private run alone does not fail it, while a call of the
// rule for each spec fails it at either size.
const nearCopyRLSPrivateBound = 4.0

// TestTheNearCopyGatesDocumentMatchesStayNearTheFastPathWhileAProjectIsPrivate: the near-copy
// gate's scoring (duplicateScoreQuery), run as dispatch_app under bob's viewer, a full member
// filing in SPEC, reads its document matches (dispatch_document_matches) in about the shared
// buffers of the fast path while SHUT, a project bob does not see, is private.
//
// SPEC holds 100 and then 400 issues whose specs are identical and hold nearCopyRLSWord, beside
// one document of each other kind (nearCopyRLSDocuments). At each size the statement runs twice
// on the same documents under bob's viewer as access.Resolve answers it: once with SHUT private
// and once with every project public. Each run is explained (ANALYZE, BUFFERS) twice in one
// transaction, the first to plan the functions on the connection, and the second is counted: the
// shared buffers, hit and read, of the plan's Function Scan of dispatch_document_matches, which
// answers each spec and SPEC's own document in both runs. The function admits a document of a
// project in the viewer's own list before it calls the document rule, so every spec of SPEC
// passes bob without the rule, and the private run reads what the public run reads. Called for
// each spec, the rule reads the spec's issue by key (dispatch_issue_visible), and the private run
// reads many times the public run's buffers, more the more specs SPEC holds. The private run's
// buffers are held to nearCopyRLSPrivateBound times the public run's at each size.
//
// At each size and in each run, the function answers what the document rule, the policy of
// artifacts, answers of the same matches (dispatch_artifact_row_visible, after
// dispatch_caller_reads_every_row), for each project and for the empty key of every project,
// under: the agent's open viewer, whose list names SPEC alone and which so meets WIDE's documents
// only through the rule's open arm and its own file only through its session; bob; liam, a
// limited member SPEC lists; alice, who owns SHUT; and the table owner, which reads every match.
func TestTheNearCopyGatesDocumentMatchesStayNearTheFastPathWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	requests := storetest.Request(t, database)
	exec := func(t *testing.T, statement string, arguments ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("seed (%.60s): %v", statement, err)
		}
	}
	exec(t, `
		insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full'), ('liam', 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind;
		insert into session_projects_filled default values;
		insert into projects (key, name, default_assignee) values ('SPEC', 'Specs', 'alice'), ('WIDE', 'Wide', 'alice'), ('SHUT', 'Shut', 'alice');
		insert into project_access (project_key, principal_kind, principal, added_by) values ('SPEC', 'person', 'liam', '{"kind":"user","id":"alice"}');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('WIDE-1', 'WIDE', 1, 'Routine survey of the wide project', '{"kind":"user","id":"alice"}', 'W1'),
			('SHUT-1', 'SHUT', 1, 'Routine survey of the shut project', '{"kind":"user","id":"alice"}', 'S1')`)
	for _, document := range nearCopyRLSDocuments {
		exec(t, `insert into artifacts (id, issue_key, project_key, session_id, slug, name, kind, is_primary, created_by)
			values ($1::uuid, nullif($2, ''), nullif($3, ''), nullif($4, ''), 'survey', 'Survey.md', 'doc', $2 <> '',
				case when $4 = '' then '{"kind":"user","id":"alice"}'::jsonb else jsonb_build_object('kind', 'session', 'id', $4) end)`,
			document.id, document.issue, document.project, document.session)
		exec(t, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1::uuid, 1, $2, '[]')`, document.id, nearCopyRLSSpec)
	}

	specs := 0
	for _, size := range []int{100, 400} {
		exec(t, `insert into issues (key, project_key, number, title, created_by, rank)
			select 'SPEC-' || n, 'SPEC', n, 'Routine survey ' || n, '{"kind":"user","id":"alice"}', 'U' || lpad(n::text, 4, '0')
			from generate_series($1::int, $2::int) n`, specs+1, size)
		exec(t, `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			select ('00000000-0000-4000-a000-' || lpad(n::text, 12, '0'))::uuid, 'SPEC-' || n, 'SPEC', 'spec', 'Spec.md', 'doc', true,
				'{"kind":"user","id":"alice"}'
			from generate_series($1::int, $2::int) n`, specs+1, size)
		exec(t, `insert into artifact_versions (artifact_id, number, markdown, authors)
			select ('00000000-0000-4000-a000-' || lpad(n::text, 12, '0'))::uuid, 1, $3, '[]'
			from generate_series($1::int, $2::int) n`, specs+1, size, nearCopyRLSSpec)
		specs = size
		exec(t, `analyze issues, artifacts, artifact_versions, document_search`)
		exec(t, `select gin_clean_pending_list('document_search_vector'::regclass)`)

		buffers := map[string]int64{}
		for _, visibility := range []string{"private", "public"} {
			exec(t, `update projects set visibility = $1 where key = 'SHUT'`, visibility)
			bob := personViewer(t, database, "bob")
			if want := visibility == "private"; bob.AnyPrivate != want || slices.Contains(bob.Sees, nearCopyRLSShut) == want {
				t.Fatalf("with SHUT %s bob resolves to %+v", visibility, bob)
			}
			buffers[visibility] = nearCopyDocumentMatchBuffers(t, database, bob, specs+1)
			nearCopyRequireTheRulesAnswers(t, database, requests, specs, bob)
		}
		ratio := float64(buffers["private"]) / float64(max(buffers["public"], 1))
		t.Logf("%d identical specs: dispatch_document_matches reads %d shared buffers with SHUT private and %d with every project public (%.2fx)",
			specs, buffers["private"], buffers["public"], ratio)
		if ratio > nearCopyRLSPrivateBound {
			t.Errorf("at %d identical specs, dispatch_document_matches in the near-copy gate's statement reads %d shared buffers with SHUT private, %.2fx the %d with every project public, above the %.1fx bound",
				specs, buffers["private"], ratio, buffers["public"], nearCopyRLSPrivateBound)
		}
	}
}

// nearCopyDocumentMatchBuffers runs the near-copy gate's statement for a new SPEC issue holding
// nearCopyRLSWord, as the request role under viewer on a request store of its own over database,
// and answers the shared buffers, hit and read, of its Function Scan of dispatch_document_matches,
// which must answer matches documents. Its own store's connection holds no plan an earlier
// statement of the test left in its session, so each run plans the function's body from the same
// statistics. The statement is explained twice in one transaction and the second is counted, so
// the catalog reads of planning the functions on the connection are not.
func nearCopyDocumentMatchBuffers(t *testing.T, database *store.Store, viewer model.Viewer, matches int) int64 {
	t.Helper()
	ctx := store.WithViewer(context.Background(), viewer)
	tx, err := storetest.Request(t, database).Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the gate's transaction as the request role: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	arguments := []any{nearCopyRLSSpecs, []string{nearCopyRLSWord}, []float64{2.5}, []string{}, 0.5,
		duplicateHeadlineOptions, "The " + nearCopyRLSWord + " survey"}
	var raw []byte
	for range 2 {
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+duplicateScoreQuery, arguments...).Scan(&raw); err != nil {
			t.Fatalf("explain the near-copy gate's statement: %v", err)
		}
	}
	var plans []struct {
		Plan analyzedNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the explain answer (%v): %s", err, raw)
	}
	var scans []analyzedNode
	for _, node := range plans[0].Plan.everyNode() {
		if node.FunctionName == "dispatch_document_matches" {
			scans = append(scans, node)
		}
	}
	if len(scans) != 1 || scans[0].Rows*scans[0].Loops != float64(matches) {
		t.Fatalf("the near-copy gate's statement under %+v does not scan dispatch_document_matches once for %d matches:\n%s", viewer, matches, raw)
	}
	return int64(scans[0].SharedHitBlocks + scans[0].SharedReadBlocks)
}

// nearCopyRequireTheRulesAnswers holds dispatch_document_matches, over SPEC's specs and
// nearCopyRLSDocuments, to the document rule's answers of the same matches, for the empty key of
// every project and for each project, under each viewer of the test and as the table owner. It
// holds the fixture too: each reads every spec of SPEC, and the documents each case includes or
// excludes are those an AND of the viewer's list would lose (the agent's file, WIDE's documents)
// and those SHUT's privacy or a limited member's list hides, so the comparison covers both.
func nearCopyRequireTheRulesAnswers(t *testing.T, database, requests *store.Store, specs int, bob model.Viewer) {
	t.Helper()
	ctx := context.Background()
	private := bob.AnyPrivate
	liam, alice := personViewer(t, database, "liam"), personViewer(t, database, "alice")
	shut := []string{"SHUT's own document", "SHUT-1's spec"}
	wide := []string{"WIDE's own document", "WIDE-1's spec"}
	cases := []struct {
		name               string
		viewer             *model.Viewer
		includes, excludes []string
	}{
		{name: "the agent's open viewer", viewer: &model.Viewer{Person: "bob", Session: nearCopyRLSAgent, Open: true,
			Sees: []string{nearCopyRLSSpecs}, AnyPrivate: private}, includes: append([]string{"the agent's file"}, wide...)},
		{name: "bob, a full member", viewer: &bob, includes: wide},
		{name: "liam, a limited member", viewer: &liam, excludes: slices.Concat(wide, shut)},
		{name: "alice, SHUT's owner", viewer: &alice, includes: shut},
		{name: "the table owner", includes: slices.Concat([]string{"the agent's file"}, wide, shut)},
	}
	if private {
		cases[0].excludes, cases[1].excludes = shut, shut
	}
	named := map[string]string{}
	for _, document := range nearCopyRLSDocuments {
		named[document.id] = document.name
	}
	passes := func(ids []string, document string) bool {
		return slices.ContainsFunc(ids, func(id string) bool { return named[id] == document })
	}
	for _, project := range []string{"", nearCopyRLSSpecs, nearCopyRLSWide, nearCopyRLSShut} {
		rows, err := database.Pool.Query(ctx, `
			select a.id::text, coalesce(a.issue_key, ''), coalesce(a.project_key, ''), coalesce(a.session_id, '')
			from document_search v join artifacts a on a.id = v.artifact_id
			where v.search @@ $1::tsquery and ($2 = '' or a.project_key = $2)`, nearCopyRLSWord, project)
		if err != nil {
			t.Fatalf("read the matches of %q as the owner: %v", project, err)
		}
		var matches [4][]string
		for rows.Next() {
			var match [4]string
			if err := rows.Scan(&match[0], &match[1], &match[2], &match[3]); err != nil {
				t.Fatalf("read a match of %q as the owner: %v", project, err)
			}
			for i := range match {
				matches[i] = append(matches[i], match[i])
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the matches of %q as the owner: %v", project, err)
		}
		for _, tc := range cases {
			answered, ruled := nearCopyRLSAnswers(t, database, requests, tc.viewer, project, matches)
			if !slices.Equal(answered, ruled) {
				t.Errorf("at %d specs, SHUT private %t, dispatch_document_matches(%q) answers %s %d documents, and the document rule passes %d of the same matches: only the function's %v, only the rule's %v",
					specs, private, project, tc.name, len(answered), len(ruled), nearCopyRLSMissing(ruled, answered), nearCopyRLSMissing(answered, ruled))
				continue
			}
			if project != "" {
				continue
			}
			if read := len(slices.DeleteFunc(slices.Clone(ruled), func(id string) bool { return named[id] != "" })); read != specs {
				t.Errorf("at %d specs, SHUT private %t, the document rule passes %s %d of SPEC's specs", specs, private, tc.name, read)
			}
			for _, document := range tc.includes {
				if !passes(ruled, document) {
					t.Errorf("at %d specs, SHUT private %t, the document rule does not pass %s %s, so the comparison does not cover it", specs, private, tc.name, document)
				}
			}
			for _, document := range tc.excludes {
				if passes(ruled, document) {
					t.Errorf("at %d specs, SHUT private %t, the document rule passes %s %s", specs, private, tc.name, document)
				}
			}
		}
	}
}

// nearCopyRLSAnswers answers, in one transaction under viewer as the request role, or as the table
// owner where viewer is nil, the documents dispatch_document_matches answers for project and the
// documents of matches (their ids, issues, projects and sessions, empty for none) that the document
// rule passes after dispatch_caller_reads_every_row, as the function applied it before it read
// the viewer's own list. Each is sorted.
func nearCopyRLSAnswers(t *testing.T, database, requests *store.Store, viewer *model.Viewer, project string, matches [4][]string) (answered, ruled []string) {
	t.Helper()
	ctx, pool := context.Background(), database.Pool
	if viewer != nil {
		ctx, pool = store.WithViewer(ctx, *viewer), requests.Pool
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction of %+v: %v", viewer, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	read := func(statement string, arguments ...any) []string {
		rows, err := tx.Query(ctx, statement, arguments...)
		if err != nil {
			t.Fatalf("read under %+v (%.60s): %v", viewer, statement, err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read under %+v (%.60s): %v", viewer, statement, err)
		}
		slices.Sort(ids)
		return ids
	}
	answered = read(`select artifact_id::text from dispatch_document_matches($1::tsquery, $2)`, nearCopyRLSWord, project)
	ruled = read(`
		select m.id from unnest($1::text[], $2::text[], $3::text[], $4::text[]) m(id, issue_key, project_key, session_id)
		where (select dispatch_caller_reads_every_row())
			or dispatch_artifact_row_visible(nullif(m.issue_key, ''), nullif(m.project_key, ''), nullif(m.session_id, ''))`,
		matches[0], matches[1], matches[2], matches[3])
	return answered, ruled
}

// nearCopyRLSMissing is the ids of want that got does not hold.
func nearCopyRLSMissing(got, want []string) []string {
	return slices.DeleteFunc(slices.Clone(want), func(id string) bool { return slices.Contains(got, id) })
}
