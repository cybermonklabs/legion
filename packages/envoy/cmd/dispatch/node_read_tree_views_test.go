//go:build basebuild

package main

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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
		_, read := apitest.TreeVerificationPages(t, f, narrow, 5)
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
			apitest.CheckTreeUnservedControl(t, f, read)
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
		apitest.CheckTreeEquivalentKindCursors(t, f, narrow, 5)
	})
}

func nodeReadTreeQueryErrors(t *testing.T, builds *namedBuildRun, conn *pgx.Conn, databaseURL string, send apitest.TreeSend) {
	f := apitest.SeedTreeViewFixture(t, conn, send, "NQUERY")
	keepTreeFixture(t, builds, "legacy-query-errors-fixture", f)
	for _, row := range apitest.TreeQueryErrors() {
		t.Run(row.Name, func(t *testing.T) { apitest.CheckTreeQueryError(t, send, "/api/v1", f.Issue, row) })
	}
	builds.start(t, headBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour, Env: map[string]string{"DISPATCH_TEST_TREE_PAGE_NODES": "5"}})
	narrow := treeBuildSender(t, builds, headBuild, false)
	otherReader := treeBuildSenderAs(t, builds, headBuild, false, "bob")
	cursor := apitest.TreeKindCursor(t, f, narrow)
	for _, row := range apitest.TreeCursorQueryErrors(f, cursor) {
		t.Run(row.Name, func(t *testing.T) { apitest.CheckTreeQueryError(t, narrow, "/api/v1", f.Issue, row) })
	}
	t.Run("wrong-reader", func(t *testing.T) {
		apitest.CheckTreeQueryError(t, otherReader, "/api/v1", f.Issue, apitest.TreeKindCursorError("wrong-reader", cursor))
	})
	t.Run("wrong-issue", func(t *testing.T) {
		apitest.CheckTreeQueryError(t, narrow, "/api/v1", f.Zero, apitest.TreeKindCursorError("wrong-issue", cursor))
	})
	t.Run("cursor-node-kind-separate", func(t *testing.T) {
		apitest.CheckTreeKindCursor(t, cursor)
	})
	t.Run("changed-source", func(t *testing.T) {
		apitest.CheckTreeChangedSourceCursor(t, f, narrow, cursor)
	})
}
