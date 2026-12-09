//go:build basebuild

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func nodeReadLegacyViews(t *testing.T, builds *namedBuildRun, conn *pgx.Conn, databaseURL string, send apitest.TreeSend) {
	f := apitest.SeedTreeViewFixture(t, conn, send, "NVIEWS")
	keepTreeFixture(t, builds, "legacy-views-fixture", f)
	apitest.CheckTreeViews(t, f, send)
	t.Run("descendant-owner-and-visibility-scope", func(t *testing.T) {
		fixture := apitest.CheckTreeDescendantScope(t, conn, send, f.Project)
		keepTreeFixture(t, builds, "legacy-views-descendant-scope-fixture", fixture)
	})
	t.Run("human-voiced-anchored-thread-is-context", func(t *testing.T) {
		fixture := apitest.CheckTreeKindIdentitiesAndThreads(t, conn, send, f.Project)
		keepTreeFixture(t, builds, "legacy-views-human-text-thread-fixture", fixture)
	})
	t.Run("zero-check-and-small-pages", func(t *testing.T) {
		builds.start(t, headBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour, Env: map[string]string{"DISPATCH_TEST_TREE_PAGE_NODES": "5"}})
		narrow := treeBuildSender(t, builds, headBuild, false)
		pages := apitest.TreeViewPages(t, narrow, f.Issue, url.Values{"view": {"verification"}}, 5)
		read := apitest.TreeJoinPages(pages)
		if len(pages) < 2 {
			t.Fatal("verification view fixture must span multiple bounded pages")
		}
		if err := apitest.TreeUnservedRequirementError(read, f.SpecKey+"#unserved"); err != nil {
			t.Error(err)
		}
		apitest.TreeCheckViewPayloads(t, f, narrow, read)
		// Five requirements plus their issue context fill three pages at the two-node minimum.
		apitest.TreeRequire(t, narrow, http.MethodPost, "/api/v1/artifacts/"+f.ZeroSpec+"/edits",
			map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": ":::requirement{#z3}\nZero check three.\n:::\n\n" +
				":::requirement{#z4}\nZero check four.\n:::\n\n:::requirement{#z5}\nZero check five.\n:::\n"}}}, "", http.StatusOK)
		builds.start(t, headBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour, Env: map[string]string{"DISPATCH_TEST_TREE_PAGE_NODES": "2"}})
		minimum := treeBuildSender(t, builds, headBuild, false)
		zeroPages := apitest.TreeViewPages(t, minimum, f.Zero, url.Values{"view": {"verification"}}, 2)
		if len(zeroPages) != 3 {
			t.Fatalf("zero-check verification view must page all requirements: got %d pages", len(zeroPages))
		}
		zeroRead := apitest.TreeJoinPages(zeroPages)
		for _, id := range []string{f.ZeroSpecKey + "#z1", f.ZeroSpecKey + "#z2", f.ZeroSpecKey + "#z3", f.ZeroSpecKey + "#z4", f.ZeroSpecKey + "#z5"} {
			if err := apitest.TreeUnservedRequirementError(zeroRead, id); err != nil {
				t.Error(err)
			}
		}
		t.Run("drop-unserved-requirement", func(t *testing.T) {
			fault := read
			fault.Nodes = slices.DeleteFunc(slices.Clone(read.Nodes), func(node model.IssueTreeNode) bool { return node.ID == f.SpecKey+"#unserved" })
			err := apitest.TreeUnservedRequirementError(fault, f.SpecKey+"#unserved")
			if err == nil || !strings.Contains(err.Error(), "T03 compulsory unserved requirement") {
				t.Fatalf("drop-unserved-requirement control must fail its named assertion, got %v", err)
			}
		})
	})
}

func nodeReadLegacyKinds(t *testing.T, builds *namedBuildRun, conn *pgx.Conn, databaseURL string, send apitest.TreeSend) {
	f := apitest.SeedTreeViewFixture(t, conn, send, "NKINDS")
	keepTreeFixture(t, builds, "legacy-kind-fixture", f)
	apitest.CheckTreeKinds(t, f, send)
	t.Run("ask-uuid-and-human-selected-text-thread", func(t *testing.T) {
		fixture := apitest.CheckTreeKindIdentitiesAndThreads(t, conn, send, f.Project)
		keepTreeFixture(t, builds, "legacy-kind-ask-thread-fixture", fixture)
	})
	t.Run("equivalent-filter-cursors", func(t *testing.T) {
		builds.start(t, headBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour, Env: map[string]string{"DISPATCH_TEST_TREE_PAGE_NODES": "5"}})
		narrow := treeBuildSender(t, builds, headBuild, false)
		first := apitest.TreeJSON(t, narrow(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?kind=check&kind=result", nil, ""))
		if first.Cursor == nil {
			t.Fatal("kind filter fixture must require continuation")
		}
		left := narrow(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?"+url.Values{"kind": {"check", "result"}, "cursor": {*first.Cursor}}.Encode(), nil, "")
		right := narrow(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?"+url.Values{"kind": {"result", "check", "result"}, "cursor": {*first.Cursor}}.Encode(), nil, "")
		if left.Status != 200 || right.Status != 200 || !bytes.Equal(left.Body, right.Body) {
			t.Errorf("equivalent canonical kind filters must share continuation cursors: %d / %d", left.Status, right.Status)
		}
		pages := apitest.TreeViewPages(t, narrow, f.Issue, url.Values{"kind": {"check", "result"}}, 5)
		apitest.TreeSelection(t, apitest.TreeJoinPages(pages), "tree",
			[]string{"block:" + f.VerificationKey + "#c1", "result:" + f.Result, "block:" + f.ChildVerificationKey + "#cx", "result:" + f.ChildResult},
			[]string{"issue:" + f.Issue, "issue:" + f.Child, "block:" + f.SpecKey + "#r1", "block:" + f.SpecKey + "#r2", "comment:" + f.OnRequirement, "comment:" + f.OnCheck})
	})
}

func nodeReadTreeQueryErrors(t *testing.T, builds *namedBuildRun, conn *pgx.Conn, databaseURL string, send apitest.TreeSend) {
	f := apitest.SeedTreeViewFixture(t, conn, send, "NQUERY")
	keepTreeFixture(t, builds, "legacy-query-errors-fixture", f)
	for _, row := range apitest.TreeQueryErrors() {
		t.Run(row.Name, func(t *testing.T) { apitest.CheckTreeQueryError(t, send, f.Issue, row) })
	}
	builds.start(t, headBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour, Env: map[string]string{"DISPATCH_TEST_TREE_PAGE_NODES": "5"}})
	narrow := treeBuildSender(t, builds, headBuild, false)
	otherReader := treeBuildSender(t, builds, headBuild, false, "bob")
	first := apitest.TreeJSON(t, narrow(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?kind=check&kind=result", nil, ""))
	if first.Cursor == nil {
		t.Fatal("cursor validation fixture must require continuation")
	}
	cursor := *first.Cursor
	for _, row := range []apitest.TreeQueryError{
		{Name: "wrong-filter", Query: url.Values{"kind": {"ask"}, "cursor": {cursor}}.Encode(), Parameter: "cursor"},
		{Name: "wrong-view", Query: url.Values{"view": {"spec"}, "cursor": {cursor}}.Encode(), Parameter: "cursor"},
		{Name: "wrong-comment-window", Query: url.Values{"kind": {"check", "result"}, "cursor": {cursor}, "comments_before": {apitest.TreePagePosition(time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), f.OnRequirement)}}.Encode(), Parameter: "cursor"},
	} {
		t.Run(row.Name, func(t *testing.T) { apitest.CheckTreeQueryError(t, narrow, f.Issue, row) })
	}
	t.Run("wrong-reader", func(t *testing.T) {
		apitest.CheckTreeQueryError(t, otherReader, f.Issue, apitest.TreeQueryError{Name: "wrong-reader", Query: url.Values{"kind": {"check", "result"}, "cursor": {cursor}}.Encode(), Parameter: "cursor"})
	})
	t.Run("wrong-issue", func(t *testing.T) {
		apitest.CheckTreeQueryError(t, narrow, f.Zero, apitest.TreeQueryError{Name: "wrong-issue", Query: url.Values{"kind": {"check", "result"}, "cursor": {cursor}}.Encode(), Parameter: "cursor"})
	})
	t.Run("cursor-node-kind-separate", func(t *testing.T) {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil {
			t.Fatal(err)
		}
		var held struct {
			Kind  string   `json:"k"`
			Kinds []string `json:"kinds"`
		}
		if err := json.Unmarshal(raw, &held); err != nil {
			t.Fatal(err)
		}
		if held.Kind != "block" || !slices.Equal(held.Kinds, []string{"check", "result"}) {
			t.Errorf("cursor must keep continuation node kind separate from canonical filter: %s", raw)
		}
	})
	t.Run("changed-source", func(t *testing.T) {
		apitest.TreeRequire(t, narrow, http.MethodPost, "/api/v1/artifacts/"+f.Verification+"/edits", map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Own check.", "with": "Own check changed."}}}, "", 200)
		apitest.CheckTreeQueryError(t, narrow, f.Issue, apitest.TreeQueryError{Name: "changed-source", Query: url.Values{"kind": {"check", "result"}, "cursor": {cursor}}.Encode(), Parameter: "cursor"})
	})
}
