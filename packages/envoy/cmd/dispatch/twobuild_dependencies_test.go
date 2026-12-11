//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

// Both servers share one database. The current build writes both dependency spellings, and the
// previous release reads and writes blocked_by alone. The current CLI must keep that spelling in
// its writes too: a previous server ignores needs and would otherwise lose the dependency.
func TestTwoBuildsKeepADependencyBothWays(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "DEP")
	previous.createProject(t, project, "Two-build dependencies")
	target, _ := previous.createIssueIn(t, project, "The dependency target", "The work to finish first.")
	want := []string{target}
	cli := currentCLI(t)

	requireDependency := func(t *testing.T, reader, issue string, answer []byte) {
		t.Helper()
		var got struct {
			BlockedBy []string `json:"blocked_by"`
		}
		if err := json.Unmarshal(answer, &got); err != nil {
			t.Fatalf("%s: %s reads %s as invalid JSON: %v:\n%s", t.Name(), reader, issue, err, answer)
		}
		if !slices.Equal(got.BlockedBy, want) {
			t.Fatalf("%s: %s reads %s with blocked_by %v, want %v:\n%s", t.Name(), reader, issue, got.BlockedBy, want, answer)
		}
	}

	t.Run("current_server_to_previous_server", func(t *testing.T) {
		issue, _ := current.createIssueIn(t, project, "A dependency written by the current server", "")
		path := "/api/v1/issues/" + issue
		answer := current.call(t, http.MethodPatch, path,
			jsonBody(t, map[string]any{"needs": want, "blocked_by": want}), http.StatusOK)
		var written struct {
			Needs     []string `json:"needs"`
			BlockedBy []string `json:"blocked_by"`
		}
		if err := json.Unmarshal(answer, &written); err != nil || !slices.Equal(written.Needs, want) || !slices.Equal(written.BlockedBy, want) {
			t.Fatalf("current server to previous server: the %s answers the PATCH of %s with %s (decode error %v), want needs and blocked_by both %v",
				builds.buildName(current), issue, answer, err, want)
		}
		requireDependency(t, builds.buildName(previous), issue, getJSON(t, previous, path, nil))
	})

	t.Run("previous_server_to_current_cli", func(t *testing.T) {
		issue, _ := previous.createIssueIn(t, project, "A dependency written by the previous server", "")
		path := "/api/v1/issues/" + issue
		previous.call(t, http.MethodPatch, path,
			jsonBody(t, map[string]any{"blocked_by": want}), http.StatusOK)

		home := t.TempDir()
		cli.runOK(t, previous, builds.buildName(previous), home, "read", "--issue", issue)
		// read has no --json, and issues --json omits dependencies. api prints the issue's JSON;
		// assert that list rather than matching the read command's prose.
		read := cli.runOK(t, previous, builds.buildName(previous), home, "api", "--path", path)
		requireDependency(t, cli.name+" against the "+builds.buildName(previous), issue, []byte(read.stdout))
	})

	t.Run("current_cli_to_previous_server", func(t *testing.T) {
		issue, _ := previous.createIssueIn(t, project, "A dependency written by the current CLI", "")
		cli.runOK(t, previous, builds.buildName(previous), t.TempDir(),
			"issue-update", "--issue", issue, "--blocked-by", target)
		requireDependency(t, builds.buildName(previous), issue,
			getJSON(t, previous, "/api/v1/issues/"+issue, nil))
	})
}
