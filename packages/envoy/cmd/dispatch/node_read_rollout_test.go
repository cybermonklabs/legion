//go:build basebuild

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestNodeReadRollout checks legacy responses: the immutable baseline and head
// serve one database, both write through supported routes, every retained read stays byte-for-byte
// equal, and only the head serves the new unswitched tree route.
func TestNodeReadRollout(t *testing.T) {
	builds := prepareNamedBuilds(t)
	if builds.evidence == "" {
		couldNotRun(t, "EVIDENCE_DIR is required")
	}
	databaseURL := storetest.Empty(t)
	builds.start(t, baselineBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour})
	builds.start(t, headBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour})
	conn, err := pgx.Connect(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	baseline := treeBuildSender(t, builds, baselineBuild, true)
	head := treeBuildSender(t, builds, headBuild, true)
	t.Run("legacy-response", func(t *testing.T) {
		fixture := apitest.SeedTreeFixture(t, conn, head)
		keepTreeFixture(t, builds, "legacy-rollout-fixture", fixture)
		t.Run("baseline-has-named-not-found", func(t *testing.T) {
			path := "/api/v1/issues/" + fixture.Issue + "/tree"
			a := baseline(http.MethodGet, path, nil, "")
			var refused struct {
				Code  string `json:"code"`
				Error string `json:"error"`
				Hint  string `json:"hint"`
			}
			if err := json.Unmarshal(a.Body, &refused); err != nil {
				t.Fatal(err)
			}
			if a.Status != http.StatusNotFound || refused.Code != "NOT_FOUND" || refused.Error != "no route for GET "+path || refused.Hint != "GET /api/v1 lists every route" {
				t.Fatalf("baseline tree refusal must be the named not-found answer: %d %s", a.Status, a.Body)
			}
		})
		paths := []string{
			"/api/v1/issues/" + fixture.Issue,
			"/api/v1/issues/" + fixture.Issue + "/comments",
			"/api/v1/comments/" + fixture.Head,
			"/api/v1/issues/" + fixture.Issue + "/artifacts",
			"/api/v1/artifacts/" + fixture.Spec,
			"/api/v1/artifacts/" + fixture.Spec + "/text",
			"/api/v1/artifacts/" + fixture.Spec + "/blocks",
			"/api/v1/artifacts/" + fixture.Spec + "/versions/1",
			"/api/v2/issues/" + fixture.Issue,
			"/api/v2/issues/" + fixture.Issue + "/comments",
			"/api/v2/comments/" + fixture.Head,
			"/api/v2/artifacts/" + fixture.Spec,
			// /api/v2 has no list of a document's blocks; both builds serve one block's read.
			"/api/v2/artifacts/" + fixture.Spec + "/blocks/r1",
			"/api/v2/artifacts/" + fixture.Spec + "/versions/1",
		}
		compare := func(t *testing.T) {
			t.Helper()
			for _, path := range paths {
				old, current := baseline(http.MethodGet, path, nil, ""), head(http.MethodGet, path, nil, "")
				if old.Status != http.StatusOK || current.Status != old.Status || old.Header.Get("Content-Type") != current.Header.Get("Content-Type") || !bytes.Equal(old.Body, current.Body) {
					t.Fatalf("retained legacy answer differs at %s: baseline %d %s; head %d %s", path, old.Status, old.Body, current.Status, current.Body)
				}
			}
		}
		t.Run("retained-answers-before-tree", compare)
		t.Run("head-tree-keeps-old-answers", func(t *testing.T) {
			apitest.CheckTreeFixture(t, fixture, head(http.MethodGet, "/api/v1/issues/"+fixture.Issue+"/tree", nil, ""))
			compare(t)
		})
		t.Run("writes-through-both-builds", func(t *testing.T) {
			written := baseline(http.MethodPost, "/api/v2/issues/"+fixture.Issue+"/comments", map[string]any{"body": "Written through the baseline."}, "")
			if written.Status != http.StatusCreated {
				t.Fatalf("baseline v2 write: %d %s", written.Status, written.Body)
			}
			var oldComment string
			if err := conn.QueryRow(context.Background(), `select id::text from comments where issue_key = $1 and body = 'Written through the baseline.'`, fixture.Issue).Scan(&oldComment); err != nil {
				t.Fatal(err)
			}
			newComment := apitest.TreeComment(t, head, fixture.Issue, "Written through the head.")
			for _, writer := range []struct {
				name string
				send apitest.TreeSend
			}{{"baseline", baseline}, {"head", head}} {
				a := writer.send(http.MethodPost, "/api/v1/issues/"+fixture.Issue+"/artifacts", map[string]any{"name": writer.name + "-write.md", "content": "Written through " + writer.name + ".\n"}, "")
				if a.Status != http.StatusCreated {
					t.Fatalf("supported document write through %s: %d %s", writer.name, a.Status, a.Body)
				}
			}
			compare(t)
			pages := treeWalkPages(t, head, fixture.Issue, "", contracts.TreePageMaxNodes)
			ids := treePageIDs(pages, true)
			for _, id := range []string{oldComment, newComment} {
				found := false
				for _, named := range ids {
					found = found || named == "comment:"+id
				}
				if !found {
					t.Errorf("head tree must read writes of both builds: missing %s", id)
				}
			}
			for _, role := range []*string{pages[0].Documents.Spec, pages[0].Documents.Verification, pages[0].Documents.Plan} {
				if role == nil || *role == "" {
					t.Error("retained role-document id disappeared")
				}
			}
			for _, page := range pages {
				if page.Converted {
					t.Error("rolling fixture switched its owner")
				}
			}
			var switched bool
			if err := conn.QueryRow(context.Background(), `select to_regclass('issue_trees') is not null or to_regclass('document_rooms') is not null`).Scan(&switched); err != nil {
				t.Fatal(err)
			}
			if switched {
				t.Fatal("read-only tree change introduced switch tables")
			}
		})
		t.Run("retained-role-and-dependency-fields", func(t *testing.T) {
			issue := head(http.MethodGet, "/api/v1/issues/"+fixture.Issue, nil, "")
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(issue.Body, &fields); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"blocked_by", "primary_artifact_id", "verification_artifact_id", "plan_artifact_id"} {
				if _, held := fields[name]; !held {
					t.Errorf("retained issue response member missing: %s", name)
				}
			}
			documents := head(http.MethodGet, "/api/v1/issues/"+fixture.Issue+"/artifacts", nil, "")
			if !strings.Contains(string(documents.Body), `"role":"verification"`) || !strings.Contains(string(documents.Body), `"role":"plan"`) {
				t.Error("retained document roles missing")
			}
		})
	})
}
