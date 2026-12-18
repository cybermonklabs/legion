package contracts

import "testing"

// The subject makes the owner and the repository one token each, as the GitHub lane does, so a
// dotted repository name stays inside its own token and the stream's one subject captures it.
func TestTheCISubjectKeepsEachNameOneToken(t *testing.T) {
	t.Parallel()
	if got, want := GithubCISubject("acme", "site.io", GithubWorkflowJob), "notifications.ci.acme.site_io.workflow_job"; got != want {
		t.Errorf("subject = %q, want %q", got, want)
	}
}
