package api

import (
	"fmt"
	"net/http"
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
				"project": brokerTestProject, "external": "example/private-import#"+map[string]string{"v1": "72", "v2": "73"}[version], "force": true,
			}, "bob")
			requireTaken(t, "unused external reference", created, http.StatusCreated)
		})
	}
}
