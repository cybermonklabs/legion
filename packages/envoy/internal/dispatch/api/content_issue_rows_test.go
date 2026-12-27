package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestAnExternalImportCollisionRollsBackWithoutNamingItsHiddenOwner(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const reference = "example/private-import#71"
	const external = "https://github.com/example/private-import/issues/71"
	owner := rig.issue(t, privateTestProject, "Hidden external owner title", map[string]any{"external": reference})
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			var before, after int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from issues`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/issues", map[string]any{
				"project": brokerTestProject, "external": reference, "title": "Uncommitted external import", "force": true,
			}, "bob")
			requireTaken(t, "hidden external collision", response, http.StatusBadRequest)
			if code := responseCode(t, response); code != "EXTERNAL_PROJECT_MISMATCH" {
				t.Fatalf("hidden external collision code = %s, body=%s", code, response.Body.String())
			}
			want := fmt.Sprintf("%s is already linked to an issue of another project, so it cannot be imported into project %s", reference, brokerTestProject)
			if !strings.Contains(response.Body.String(), want) {
				t.Errorf("collision body=%s, want generic refusal %q", response.Body.String(), want)
			}
			for _, hidden := range []string{owner, "Hidden external owner title", privateTestProject} {
				if strings.Contains(response.Body.String(), hidden) {
					t.Errorf("collision discloses %q: %s", hidden, response.Body.String())
				}
			}
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from issues`).Scan(&after); err != nil || before != after {
				t.Fatalf("collision leaves %d issues (%v), want unchanged %d", after, err, before)
			}
			var linked string
			if err := rig.database.Pool.QueryRow(t.Context(), `select issue_key from issue_external_links where url = $1`, external).Scan(&linked); err != nil || linked != owner {
				t.Fatalf("collision link owner=%q (%v), want unchanged %s", linked, err, owner)
			}
			read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/resolve?ref="+url.QueryEscape(reference), nil, "bob")
			requireTaken(t, "hidden external reference", read, http.StatusNotFound)
			created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/issues", map[string]any{
				"project": brokerTestProject, "external": "example/private-import#" + map[string]string{"v1": "72", "v2": "73"}[version], "force": true,
			}, "bob")
			requireTaken(t, "unused external reference", created, http.StatusCreated)
		})
	}
}

func TestAHiddenExternalLinkCollisionKeepsThePatchedIssuesPreviousLinks(t *testing.T) {
	t.Parallel()
	const reader = "bob@example.com"
	rig := newPrivateProjectRig(t, testServerOptions{})
	hidden := rig.issue(t, privateTestProject, "Hidden URL owner", nil)
	visible := rig.issue(t, brokerTestProject, "Visible URL owner", nil)
	const taken = "https://example.test/private-link"
	const kept = "https://example.test/visible-link"
	seedExec(t, rig.database, "seed hidden and visible URL owners", `insert into issue_external_links (issue_key, url, kind) values ($1, $3, 'url'), ($2, $4, 'url')`, hidden, visible, taken, kept)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, reader, "restricted", brokerTestProject)
	for _, version := range []string{"v1", "v2"} {
		response := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/"+version+"/issues/"+visible, map[string]any{
			"external_links": []map[string]string{{"url": taken}},
		}, reader)
		requireTaken(t, "hidden external URL collision", response, http.StatusConflict)
		if responseCode(t, response) != "EXTERNAL_LINK_TAKEN" || !strings.Contains(response.Body.String(), taken+" is already linked from an issue of another project") {
			t.Fatalf("collision body=%s, want generic EXTERNAL_LINK_TAKEN", response.Body.String())
		}
		if strings.Contains(response.Body.String(), hidden) || strings.Contains(response.Body.String(), "Hidden URL owner") {
			t.Fatalf("collision discloses its hidden owner: %s", response.Body.String())
		}
		var linked string
		if err := rig.database.Pool.QueryRow(t.Context(), `select url from issue_external_links where issue_key = $1`, visible).Scan(&linked); err != nil || linked != kept {
			t.Fatalf("refused patch links=%q (%v), want retained %s", linked, err, kept)
		}
	}
}

// TestIncrementalDependencyWritesKeepHiddenLinksAndWalkTheirCycles: a write of an issue's blockers changes only those that
// its writer sees. A hidden blocker still closes a cycle, and only a member of its project removes it.
func TestIncrementalDependencyWritesKeepHiddenLinksAndWalkTheirCycles(t *testing.T) {
	t.Parallel()
	const reader = "bob@example.com"
	rig := newPrivateProjectRig(t, testServerOptions{})
	visible := rig.issue(t, brokerTestProject, "Visible end of hidden path", nil)
	hidden := rig.issue(t, privateTestProject, "Hidden middle of wait path", map[string]any{"blocked_by": []string{visible}})
	subject := rig.issue(t, brokerTestProject, "Visible dependent", map[string]any{"blocked_by": []string{hidden}})
	added := rig.issue(t, brokerTestProject, "Additional visible blocker", nil)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, reader, "restricted", brokerTestProject)
	add := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+subject, map[string]any{"needs_add": []string{added}}, reader)
	requireTaken(t, "incremental add beside hidden blocker", add, http.StatusOK)
	if strings.Contains(add.Body.String(), hidden) || strings.Contains(add.Body.String(), "Hidden middle of wait path") {
		t.Fatalf("incremental add discloses hidden blocker: %s", add.Body.String())
	}
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from issue_links where issue_key = $1 and target_key = any($2::text[])`, subject, []string{hidden, added}).Scan(&count); err != nil || count != 2 {
		t.Fatalf("incremental add kept %d expected links (%v), want 2", count, err)
	}
	cycle := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+visible, map[string]any{"needs_add": []string{subject}}, reader)
	requireTaken(t, "cycle through hidden blocker", cycle, http.StatusConflict)
	if responseCode(t, cycle) != "DEPENDENCY_CYCLE" {
		t.Fatalf("cycle body=%s, want DEPENDENCY_CYCLE", cycle.Body.String())
	}
	unlink := map[string]any{"needs_remove": []string{hidden}}
	requireTaken(t, "remove a blocker that the writer cannot see", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+subject, unlink, reader), http.StatusOK)
	linked := func() (count int) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from issue_links where issue_key = $1 and target_key = $2`, subject, hidden).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if linked() != 1 {
		t.Error("a writer removed a blocker that they cannot see")
	}
	link := func() *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+visible, map[string]any{"needs_add": []string{subject}}, reader)
	}
	requireTaken(t, "the same cycle, which still stands", link(), http.StatusConflict)
	requireTaken(t, "remove it as a member of its project", rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+subject, unlink), http.StatusOK)
	if linked() != 0 {
		t.Fatal("a member of the blocker's project removed it, and it stands")
	}
	requireTaken(t, "the same dependency without the cycle", link(), http.StatusOK)
}
