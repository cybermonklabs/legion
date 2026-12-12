//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// Both servers share one database. This CLI sends and reads needs alone, so the previous release
// must already accept needs and answer both dependency spellings. The two directions below keep
// a previous server's blocked_by write visible and require it to store the CLI's needs write.
func TestTwoBuildsKeepADependencyBothWays(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "DEP")
	previous.createProject(t, project, "Two-build dependencies")
	target, _ := previous.createIssueIn(t, project, "The dependency target", "The work to finish first.")
	want := []string{target}
	cli := currentCLI(t)

	requireDependency := func(t *testing.T, answerer, issue string, answer []byte) {
		t.Helper()
		var got struct {
			BlockedBy []string `json:"blocked_by"`
		}
		if err := json.Unmarshal(answer, &got); err != nil {
			t.Fatalf("%s: %s answers %s with invalid JSON: %v:\n%s", t.Name(), answerer, issue, err, answer)
		}
		if !slices.Equal(got.BlockedBy, want) {
			t.Fatalf("%s: %s answers %s with blocked_by %v, want %v:\n%s", t.Name(), answerer, issue, got.BlockedBy, want, answer)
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
		// read has no --json. Its exit status shows that this CLI accepts the previous release's
		// issue answer. api prints that server's answer, whose blocked_by must hold the target.
		cli.runOK(t, previous, builds.buildName(previous), home, "read", "--issue", issue)
		answered := cli.runOK(t, previous, builds.buildName(previous), home, "api", "--path", path)
		requireDependency(t, "the "+builds.buildName(previous)+", as "+cli.name+"'s dispatch api prints it,",
			issue, []byte(answered.stdout))
	})

	t.Run("current_cli_to_previous_server", func(t *testing.T) {
		issue, _ := previous.createIssueIn(t, project, "A dependency written by the current CLI", "")
		updated := cli.runOK(t, previous, builds.buildName(previous), t.TempDir(),
			"issue-update", "--issue", issue, "--blocked-by", target)
		requireDependency(t, builds.buildName(previous), issue,
			getJSON(t, previous, "/api/v1/issues/"+issue, nil))
		// issue-update prints its change line from needs in the previous server's answer.
		if want := "blocked by " + target; !strings.Contains(updated.stdout, want) {
			t.Fatalf("%s: %s against the %s printed no %q after it updated %s:\n%s",
				t.Name(), cli.name, builds.buildName(previous), want, issue, updated)
		}
	})
}
