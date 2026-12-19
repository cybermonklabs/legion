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

// IsCILaneEvent takes the two events the CI lane carries and no other.
func TestTheCILaneCarriesWorkflowJobAndWorkflowRunAlone(t *testing.T) {
	t.Parallel()
	for event, want := range map[string]bool{"workflow_job": true, "workflow_run": true, "check_run": false, "check_suite": false, "status": false, "": false} {
		if got := IsCILaneEvent(event); got != want {
			t.Errorf("IsCILaneEvent(%q) = %t, want %t", event, got, want)
		}
	}
}
