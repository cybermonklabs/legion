package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestTreeScopesHoldEveryRequiredMember(t *testing.T) {
	// Not parallel: the fixture uses the process-wide staged-element hook to seed a plan_role.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	send := treeTestSender(t, handler)
	restore := pmdoc.CreateStagedForTest()
	testcleanup.Add(t, restore)
	f := apitest.SeedTreeScopeFixture(t, database.Pool, send, "SCOPES")
	restore() // All scope reads use the ordinary reader-first schema.
	for _, view := range []string{"conversation", "graph"} {
		t.Run(view+"-scope", func(t *testing.T) {
			apitest.CheckTreeScopeMembers(t, f, send, "/api/v1", view)
		})
	}
	t.Run("graph-scope-holds-every-member", func(t *testing.T) {
		apitest.CheckTreeScopeMembers(t, f, send, "/api/v1", "graph")
	})
	t.Run("v2-answers-as-v1", func(t *testing.T) {
		for _, view := range []string{"conversation", "graph", "spec", "verification", "decisions"} {
			query := "?view=" + view
			if view != "conversation" && view != "graph" {
				query += "&frame=1"
			}
			v1 := apitest.TreeRequire(t, send, http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree"+query, nil, "", http.StatusOK)
			v2 := apitest.TreeRequire(t, send, http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree"+query, nil, "", http.StatusOK)
			if !bytes.Equal(v1.Body, v2.Body) {
				t.Errorf("version bodies differ for %s: %s / %s", view, v1.Body, v2.Body)
			}
		}
		unknown := send(http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?view=graph&undeclared=1", nil, "")
		if unknown.Status != http.StatusBadRequest || !bytes.Contains(unknown.Body, []byte(`"QUERY_KEY_UNKNOWN"`)) {
			t.Errorf("undeclared key: %d %s", unknown.Status, unknown.Body)
		}
	})
	t.Run("filter-counts-on-a-cold-filter", func(t *testing.T) {
		setTreePageNodes(t, served, 3)
		for _, version := range []string{"/api/v1", "/api/v2"} {
			for _, view := range []string{"spec", "verification", "decisions"} {
				apitest.CheckTreeColdFilter(t, f, send, version, view, 3)
			}
		}
	})
	t.Run("memo-marked-by-place", func(t *testing.T) {
		setTreePageNodes(t, served, 3)
		apitest.CheckTreeMemoMarkedByPlace(t, database.Pool, send, f.Project, 3)
	})
	t.Run("descendant-result-states", func(t *testing.T) {
		setTreePageNodes(t, served, 0)
		apitest.CheckTreeDescendantResultStates(t, database.Pool, send, f.Project)
	})
	t.Run("filter-counts-across-pages", func(t *testing.T) {
		setTreePageNodes(t, served, 3)
		apitest.CheckTreeFilterCountsSeed(t, database.Pool, send, f.Project, 3)
	})
	t.Run("child-issue-rows", func(t *testing.T) {
		setTreePageNodes(t, served, 0)
		for _, status := range model.IssueStatuses {
			if _, err := database.Pool.Exec(context.Background(), `update issues set status = $2 where key = $1`, f.Child, status); err != nil {
				t.Fatal(err)
			}
			answer := apitest.TreeRequire(t, send, http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?view=graph", nil, "", http.StatusOK)
			read := apitest.TreeJSON(t, answer)
			found := false
			for _, node := range read.Nodes {
				if node.ID == f.Child {
					found = true
					if node.Status != status || node.Author == nil || len(node.Author) != 0 || node.State != "live" {
						t.Errorf("lifecycle %s: %+v", status, node)
					}
				}
			}
			if !found {
				t.Fatalf("child row missing at status %s", status)
			}
		}
	})
	t.Run("hidden-intermediate", func(t *testing.T) {
		setTreePageNodes(t, served, 0)
		if _, err := database.Pool.Exec(context.Background(), `update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"bob"}' where kind = 'issue' and id = $1`, f.Child); err != nil {
			t.Fatal(err)
		}
		answer := apitest.TreeRequire(t, send, http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?view=graph", nil, "", http.StatusOK)
		read := apitest.TreeJSON(t, answer)
		found := false
		for _, node := range read.Nodes {
			if node.ID == f.Child {
				t.Error("hidden issue row leaked")
			}
			if node.ID == f.Grandchild {
				found = true
				if node.Parent == nil || node.Parent.ID != f.Issue {
					t.Errorf("nearest visible ancestor: %+v", node.Parent)
				}
			}
			if node.ID == f.GrandchildCheck && (node.Parent == nil || node.Parent.ID != f.Grandchild) {
				t.Errorf("served check canonical parent: %+v", node.Parent)
			}
		}
		if !found {
			t.Error("visible grandchild below hidden issue was pruned")
		}
	})
	t.Run("deeper-than-32", func(t *testing.T) {
		setTreePageNodes(t, served, 0)
		root := apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{"project": f.Project, "title": "Deep root", "force": true}, "", http.StatusCreated)
		key, _ := apitest.TreeCreatedIssue(t, root)
		if _, err := database.Pool.Exec(context.Background(), `insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			select $1 || '-' || n, $1, n, 'Deep row ' || n, case when n = 100 then $2 else $1 || '-' || (n - 1) end,
			'{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
			from generate_series(100, 139) n order by n`, f.Project, key); err != nil {
			t.Fatal(err)
		}
		read := apitest.TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+key+"/tree?view=graph", nil, ""))
		found := map[string]bool{}
		for _, node := range read.Nodes {
			if node.Kind == "issue" {
				found[node.ID] = true
			}
		}
		for n := 100; n < 140; n++ {
			if !found[fmt.Sprintf("%s-%d", f.Project, n)] {
				t.Errorf("deeper-than-32: missing issue %d", n)
			}
		}
		if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $2 where key = $1`, key, f.Project+"-139"); err != nil {
			t.Fatal(err)
		}
		t.Run("cycle-through-root", func(t *testing.T) {
			read := apitest.TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+key+"/tree?view=graph", nil, ""))
			seen := map[string]bool{}
			for _, node := range read.Nodes {
				id := node.Kind + ":" + node.ID
				if seen[id] {
					t.Errorf("cycle repeats %s", id)
				}
				seen[id] = true
				if node.ID == key && node.Parent != nil {
					t.Errorf("cycle overwrites requested root: %+v", node)
				}
			}
			if len(seen) != 41 {
				t.Errorf("cycle distinct membership: %d, want 41", len(seen))
			}
		})
	})
}

func TestTreeScopesUseOneWalk(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, database := tracedIssueReadOptions(t, counter)
	handler, _, _, _ := newRegisteredTestServer(t, options)
	send := treeTestSender(t, handler)
	f := apitest.SeedTreeViewFixture(t, database.Pool, send, "SCOPEWALK")
	measure := func(path string) int {
		t.Helper()
		warm := countedGet(t, handler, path)
		if warm.Code != http.StatusOK {
			t.Fatalf("warm %s: %d %s", path, warm.Code, warm.Body.String())
		}
		counter.take()
		answer := countedGet(t, handler, path)
		if answer.Code != http.StatusOK {
			t.Fatalf("measured %s: %d %s", path, answer.Code, answer.Body.String())
		}
		return len(counter.take())
	}
	t.Run("no-per-node-walk-across-scopes-and-framed-filters", func(t *testing.T) {
		before := map[string]int{}
		for _, query := range []string{"view=conversation", "view=graph", "view=spec&frame=1", "view=verification&frame=1", "view=decisions&frame=1"} {
			before[query] = measure("/api/v2/issues/" + f.Zero + "/tree?" + query)
		}
		var more strings.Builder
		for n := range 64 {
			fmt.Fprintf(&more, "\n:::requirement{#more%02d}\nAdditional statement %02d.\n:::\n", n, n)
		}
		apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/artifacts/"+f.ZeroSpec+"/edits",
			map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": more.String()}}}, "", http.StatusOK)
		for query, small := range before {
			if large := measure("/api/v2/issues/" + f.Zero + "/tree?" + query); large > small {
				t.Errorf("no-per-kind-or-per-node-database-walk %s: %d statements for 66 statements versus %d for two", query, large, small)
			}
		}
	})
	t.Run("default-still-loads-no-scope-candidates", func(t *testing.T) {
		target := "/api/v1/issues/" + f.Issue + "/tree"
		before := measure(target)
		for index := range 3 {
			created := apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": f.Project, "title": fmt.Sprintf("Scope default gate %d", index),
				"parent": f.Issue, "spec": ":::callout{#m}\nDescendant.\n:::\n", "force": true,
			}, "", http.StatusCreated)
			owner, _ := apitest.TreeCreatedIssue(t, created)
			apitest.TreeUploadedDocument(t, send, owner, "plan.md",
				":::plan_task{#t serves=\"dispatch://"+f.Issue+"/spec#b-r1\"}\nDescendant serving task.\n:::\n")
			apitest.TreeUploadedDocument(t, send, owner, "verification.md",
				":::check{#c serves=\"dispatch://"+f.Issue+"/spec#b-r1\" surface=\"api\" run=\"go test ./tree\"}\nDescendant check.\n:::\n")
		}
		if after := measure(target); after > before {
			t.Errorf("default read must not load scope candidates: %d statements after adding descendants versus %d before", after, before)
		}
	})
}

func TestTreeRequirementCountsEqualVisibleServingChecks(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	send := treeTestSender(t, handler)
	f := apitest.SeedTreeViewFixture(t, database.Pool, send, "VISCHECKS")
	outside := apitest.TreeUploadedDocument(t, send, f.Child, "other.md", checkServing("outside", "dispatch://"+f.Issue+"/spec#b-r1"))
	outsideKey := apitest.TreeRefKey(t, database.Pool, outside)
	for _, id := range []string{f.VerificationKey + "#c1", f.ChildVerificationKey + "#cx", f.SpecKey + "#unserved"} {
		if _, err := database.Pool.Exec(context.Background(), `update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"bob"}' where kind = 'block' and id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(context.Background(), `update issues set status = 'done' where key = $1`, f.Child); err != nil {
		t.Fatal(err)
	}
	coverageAnswer := apitest.TreeRequire(t, send, http.MethodGet, "/api/v1/issues/"+f.Issue+"/coverage", nil, "", http.StatusOK)
	var coverage model.IssueCoverage
	if err := json.Unmarshal(coverageAnswer.Body, &coverage); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"r1": 1, "r2": 0}
	for _, r := range coverage.Requirements {
		if count, ok := want[r.BlockID]; ok && r.Checks != count {
			t.Errorf("coverage visible serving check %s: %d, want %d", r.BlockID, r.Checks, count)
		}
	}
	for _, view := range []string{"conversation", "graph"} {
		read := apitest.TreeJSON(t, send(http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?view="+view, nil, ""))
		var checks []string
		for _, node := range read.Nodes {
			if node.Supertag == "check" {
				checks = append(checks, node.ID)
			}
			if node.Supertag == "requirement" {
				if count, ok := want[node.BlockID]; ok && (node.Checks == nil || *node.Checks != count) {
					t.Errorf("tree requirement %s: %+v, want %d", node.BlockID, node.Checks, count)
				}
				if node.BlockID == "unserved" {
					t.Error("hidden requirement leaked")
				}
			}
		}
		if !slices.Equal(checks, []string{outsideKey + "#outside"}) {
			t.Errorf("%s visible serving evidence: %v, want [%s#outside]", view, checks, outsideKey)
		}
	}
}
