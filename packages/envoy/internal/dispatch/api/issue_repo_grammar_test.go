package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

// An issue's own repository is any `owner/name` GitHub could hold, and nothing else. Since
// migration 20261112004945 no rule of the schema holds it to its project, so the shape check in
// parseIssueRepo is the whole gate on the value, and the value goes on to the CI repair
// (cireconcile's covered), which asks GitHub about every distinct repository an issue names, and
// to the Legion daemon's preparation. A name GitHub's own grammar refuses — an owner that starts
// with a hyphen, a repository named `.` or `..`, a repository name longer than GitHub's 100
// characters, a character GitHub allows in neither half — is refused at the write, as any other
// value that is not `owner/name` is (R3), and a name GitHub holds is taken whatever its case or
// `.git` suffix, and with space around it, which the route trims before it reads the value. The
// name is judged as it is stored: `acme/.git.git` and `acme/...git.git` are `acme/.git` and
// `acme/...git` stored, which every later read refuses once it trims that `.git`.
//
// The negative control for the trim is a route that reads the value untrimmed, which refuses
// ` Acme/Widgets.git\n`.
func TestAnIssuesRepositoryIsRefusedUnlessGitHubCouldHoldIt(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"x/..",
		"x/.",
		"-bad/x",
		"own%er/x",
		"owner/na me",
		"owner/" + strings.Repeat("a", 101),
		"acme/.git.git",
		"acme/...git.git",
	} {
		raw, _ := json.Marshal(value)
		if repo, _, err := parseIssueRepo(raw, "repo", apicode.InvalidIssue); err == nil {
			t.Errorf("parseIssueRepo(%q) = %q, want it refused: GitHub holds no repository of that name", value, *repo)
		}
	}
	for value, want := range map[string]string{
		"acme/widgets":                  "acme/widgets",
		"Acme/Widgets.git":              "acme/widgets",
		" Acme/Widgets.git\n":           "acme/widgets",
		"sjawhar/.knives-ledger":        "sjawhar/.knives-ledger",
		"a-b/c_d.e":                     "a-b/c_d.e",
		"o/" + strings.Repeat("a", 100): "o/" + strings.Repeat("a", 100),
	} {
		raw, _ := json.Marshal(value)
		repo, _, err := parseIssueRepo(raw, "repo", apicode.InvalidIssue)
		if err != nil || repo == nil || *repo != want {
			t.Errorf("parseIssueRepo(%q) = %v, %v, want %q", value, repo, err, want)
		}
	}
}
