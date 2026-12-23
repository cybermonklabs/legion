package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
)

// doubleCounts supplies a deliberately wrong count without depending on the current statement's
// shape. A count with no rows remains zero; a nonzero count is doubled.
func doubleCounts(baseline refs.CountStatement) refs.CountStatement {
	return func(statement, toKind string, excludeKinds []string, one bool) string {
		return `select to_id, (n * 2)::int from (` +
			baseline(statement, toKind, excludeKinds, one) + `) doubled(to_id, n)`
	}
}

// The issue read answers what it answers with main's count statement at 16d6d3e2. Over the link
// seed (writeLinkSeed) - every arm of the count filled, the store's tuples among them, and sources
// only their author sees - the issue's whole answer under refs's statement equals its answer under
// main's at 16d6d3e2 (refstest.Main16d6d3e2BacklinkCountSQL), byte for byte: for its author and
// for another reader, in a plain read and in a read at a past time, each with and without
// Dispatch-Trees: 1. The issue's own count and each open ask's count are the parts that differ
// where the statements count differently.
//
// The control doubles every nonzero count from the frozen statement: its answer differs from
// main's in both live forms and equals it in both forms at a past time, since a read at a past
// time sends no count at all
// (readIssueParts and queueAskDetails leave the counts out at a cut).
// If this test fails because it is brittle, delete it.
func TestIssueReadAnswerUnchangedInEveryForm(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()

	// The issues and the asks are made through the API, which writes the events a read at a past
	// time and an ask's read find them by; the links are the seed's rows. Each issue has a title
	// of its own, which the near-copy gate needs.
	createReferenceAPIProject(t, handler, "SEED")
	create := func(fields map[string]any) string {
		t.Helper()
		fields["project"] = "SEED"
		return createAdvancingIssue(t, handler, fields, "alice").Key
	}
	issue := create(map[string]any{"title": "Counted by every arm of its backlinks"})
	create(map[string]any{"title": "Child of the counted issue", "parent": issue})
	blocked := create(map[string]any{"title": "Waits on the counted issue"})
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+blocked, map[string]any{
		"blocked_by": []string{issue},
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("block an issue on the counted one: status=%d body=%s", patched.Code, patched.Body.String())
	}
	issues := linkSeedIssues{
		Project: "SEED", Issue: issue,
		Host:      create(map[string]any{"title": "Holds what cites the counted issue"}),
		CitedAsk:  createIssueAsk(t, handler, issue, "Is this ask cited?"),
		CitingAsk: createIssueAsk(t, handler, issue, "Does this ask cite the issue?"),
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	seed := writeLinkSeed(t, tx, issues)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's time: %v", err)
	}
	cut := asof.CutAt(now)

	atMain := refstest.Main16d6d3e2Statement(t)
	twice := doubleCounts(atMain)
	// read is the issue's read in one form, as reader, with the count's statement rewritten by
	// rewrite where it is not nil.
	read := func(reader model.Actor, target string, trees bool, rewrite refs.CountStatement) string {
		t.Helper()
		request := newDispatchRequest(t, http.MethodGet, target, nil, reader.ID)
		if trees {
			request.Header.Set(displayTreesHeader, "1")
		}
		if rewrite != nil {
			request = request.WithContext(refs.WithCountStatement(request.Context(), rewrite))
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s (trees %v): status=%d body=%s", target, reader.ID, trees, response.Code, response.Body.String())
		}
		return response.Body.String()
	}

	for _, reader := range []model.Actor{seed.Author, seed.Reader} {
		for _, form := range []struct {
			name   string
			target string
			trees  bool
			live   bool
		}{
			{name: "a plain read", target: "/api/v1/issues/" + issue, live: true},
			{name: "a plain read with trees", target: "/api/v1/issues/" + issue, trees: true, live: true},
			{name: "a read at a past time", target: withAsOf(t, "/api/v1/issues/"+issue, cut)},
			{name: "a read at a past time with trees", target: withAsOf(t, "/api/v1/issues/"+issue, cut), trees: true},
		} {
			oracle := read(reader, form.target, form.trees, atMain)
			if got := read(reader, form.target, form.trees, nil); got != oracle {
				t.Errorf("%s as %s answered\n%s\nwhere main's statement at 16d6d3e2 answered\n%s", form.name, reader.ID, got, oracle)
			}
			control := read(reader, form.target, form.trees, twice)
			switch {
			case form.live && control == oracle:
				t.Errorf("%s as %s answered main's answer at 16d6d3e2 with counts doubled, so the comparison cannot tell a wrong count:\n%s",
					form.name, reader.ID, control)
			case !form.live && control != oracle:
				t.Errorf("%s as %s answered otherwise with counts doubled, though a read at a past time sends no count:\n%s\nwhere main's statement at 16d6d3e2 answered\n%s",
					form.name, reader.ID, control, oracle)
			}
		}
	}
}

// The old-client count must keep the exact answer from immediately before the issue-only
// changes, including for comment blocks visible to different credentials. Doubled counts are a
// negative control for each seeded issue, including the no-count form where the issue's open
// asks still carry counts.
// If this test fails because it is brittle, delete it.
func TestIssueReadMatchesPreChangeCountForSeveralIssuesAndViewers(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	createReferenceAPIProject(t, handler, "PARITY")
	seedPeople(t, database, "carol")
	create := func(title string) string {
		t.Helper()
		return createAdvancingIssue(t, handler, map[string]any{"project": "PARITY", "title": title}, "alice").Key
	}
	type viewer struct {
		name, login string
		shared      bool
	}
	viewers := []viewer{
		{name: "shared token", shared: true},
		{name: "person", login: "bob"},
		{name: "author", login: "alice"},
		{name: "unrelated person", login: "carol"},
	}
	read := func(who viewer, target string, trees bool, rewrite refs.CountStatement) string {
		t.Helper()
		request := newDispatchRequest(t, http.MethodGet, target, nil, who.login)
		if who.shared {
			request.Header.Set("Authorization", "Bearer agent-token")
		}
		if trees {
			request.Header.Set(displayTreesHeader, "1")
		}
		if rewrite != nil {
			request = request.WithContext(refs.WithCountStatement(request.Context(), rewrite))
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s (trees %v): status=%d body=%s", target, who.name, trees, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	count := func(body string) *int {
		t.Helper()
		var answer struct {
			Count *int `json:"referenced_by_count"`
		}
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatalf("decode issue count: %v: %s", err, body)
		}
		return answer.Count
	}
	type issueFixture struct {
		key    string
		seeded bool
	}
	var issues []issueFixture
	for _, name := range []string{"first", "second"} {
		key := create("Count parity for " + name + " issue")
		host := create("Sources for " + name + " issue")
		seedIssues := linkSeedIssues{
			Project: "PARITY", Issue: key, Host: host,
			CitedAsk:  createIssueAsk(t, handler, key, "Cited ask for "+name+" issue?"),
			CitingAsk: createIssueAsk(t, handler, key, "Citing ask for "+name+" issue?"),
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s seed: %v", name, err)
		}
		writeLinkSeed(t, tx, seedIssues)
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s seed: %v", name, err)
		}

		// Measure before adding the three comment-block links, so the assertion below proves
		// that the project, absent and author-only nodes affect this handler's count.
		before := make(map[string]int, len(viewers))
		for _, who := range viewers {
			n := count(read(who, "/api/v1/issues/"+key, false, nil))
			if n == nil {
				t.Fatalf("%s issue's default count is null for %s", name, who.name)
			}
			before[who.name] = *n
		}
		var comment string
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body)
			values ($1, $2::jsonb, 'visibility count fixture') returning id::text
		`, host, linkSeedAuthor).Scan(&comment); err != nil {
			t.Fatalf("create %s visibility comment: %v", name, err)
		}
		for position, block := range []struct{ id, visibility string }{
			{"project", "project"}, {"private", "author"}, {"absent", ""},
		} {
			node := "comment/" + comment + "#" + block.id
			if _, err := database.Pool.Exec(ctx, `
				insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
				values ($1::uuid, $2, $3, $4, 'paragraph', 'sha', 'excerpt', now(), 1, now())
			`, comment, block.id, node, position); err != nil {
				t.Fatalf("create %s block of %s issue: %v", block.id, name, err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
				values ($1::uuid, $2, $3, 'issue', $4, 'mentions')
			`, comment, block.id, node, key); err != nil {
				t.Fatalf("link %s block of %s issue: %v", block.id, name, err)
			}
			if block.visibility != "" {
				if _, err := database.Pool.Exec(ctx, `
					insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
					values ('comment_block', $1, 'paragraph', $2, 'live', now(), $3::jsonb, 0)
				`, node, block.visibility, linkSeedAuthor); err != nil {
					t.Fatalf("create %s block's node: %v", block.id, err)
				}
			}
		}
		for _, who := range viewers {
			n := count(read(who, "/api/v1/issues/"+key, false, nil))
			added := 2
			if who.login == "alice" {
				added = 3
			}
			if n == nil || *n != before[who.name]+added {
				t.Errorf("%s issue as %s: count after three links = %v, before = %d; want increase %d",
					name, who.name, n, before[who.name], added)
			}
		}
		issues = append(issues, issueFixture{key: key, seeded: true})
	}
	issues = append(issues, issueFixture{key: create("An issue without incoming links")})
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's time: %v", err)
	}
	cut := asof.CutAt(now)
	before := refstest.Main1c54deaeStatement(t)
	twice := doubleCounts(before)
	for _, issue := range issues {
		for _, who := range viewers {
			for _, noCount := range []bool{false, true} {
				for _, past := range []bool{false, true} {
					for _, trees := range []bool{false, true} {
						target := "/api/v1/issues/" + issue.key
						if noCount {
							target += "?referenced_by_count=none"
						}
						if past {
							target = withAsOf(t, target, cut)
						}
						oracle := read(who, target, trees, before)
						got := read(who, target, trees, nil)
						if got != oracle {
							t.Errorf("GET %s as %s (trees %v): current answer\n%s\npre-change answer\n%s", target, who.name, trees, got, oracle)
						}
						if noCount && count(got) != nil {
							t.Errorf("GET %s as %s: no-count answer has a count: %s", target, who.name, got)
						}
						control := read(who, target, trees, twice)
						if issue.seeded && !past && control == oracle {
							t.Errorf("GET %s as %s (trees %v): doubled counts did not change the answer: %s", target, who.name, trees, control)
						}
						if past && control != oracle {
							t.Errorf("GET %s as %s (trees %v): past read changed under doubled counts", target, who.name, trees)
						}
					}
				}
			}
		}
	}
}
