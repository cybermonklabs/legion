// packages/envoy/internal/cipher/approval/project_profile_page_test.go
// What the approval page says about a record that asks for a GitHub profile in the project form
// (policy.RepositoriesProject): the repositories its target names, held to the requesting
// credential's projects, and never every repository the App's installations reach.
package approval_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestTheApprovalPagePrintsAProjectProfilesRepositories: ben's session, naming PRIV, whose issues
// resolve to acme/widgets, asks for GITHUB_TASK, a human-tier profile in the project form, with
// --target acme/widgets. The record's block prints the profile's repositories as the requesting
// credential's projects' repositories the target names, and the target itself, and does not say
// the token reaches every repository the App's installations reach, which a profile of no list
// would.
func TestTheApprovalPagePrintsAProjectProfilesRepositories(t *testing.T) {
	r := newRig(t)
	local := r.machine.Secrets.(*memory.Store)
	local.Put(policytest.TypeSecret("ADA_APP", ada, policy.TierHuman, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, policytest.KindsFile(
		`{"name": "GITHUB_TASK", "source": "ADA_APP", "github": {"accounts": ["acme"], "repositories": "project", "permissions": {"contents": "write", "metadata": "read"}}, "proxy": "github"}`,
	))
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV": {Visibility: "private", Owner: ada, Resolved: []string{"acme/widgets"}},
	}, nil)
	r.machine.ProjectRepositories = projectrepos.New(dispatch.URL, dispatch.Account, nil)
	enrollmentID, key := r.benSession(t, "ben-box")
	if _, err := r.st.Pool.Exec(t.Context(), `update enrollments set projects=$2 where id=$1`, enrollmentID, []string{"PRIV"}); err != nil {
		t.Fatalf("name the session's projects: %v", err)
	}
	compact, err := record.Sign(key, r.url, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: "GITHUB_TASK", Actions: []string{"inject"}, Locations: []string{"https://github.com/acme/widgets"}},
	}, "push the task's branch", "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	status, out := r.session(t, key, enrollmentID, http.MethodPost, "/v1/requests", map[string]any{"request": compact})
	created := decode[struct {
		State    string  `json:"state"`
		RecordID *string `json:"record_id"`
	}](t, out)
	if status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
		t.Fatalf("POST /v1/requests for GITHUB_TASK --target acme/widgets = %d %s, want it pending with a record", status, out)
	}

	b := r.browser(t)
	b.SignIn(t, *created.RecordID, person(ada))
	block := pageText(t, recordBlock(t, b.Page(t, *created.RecordID).Body, *created.RecordID))
	for _, want := range []string{
		"Repositories the repositories of the requesting credential's projects' issues that the target names",
		"Target acme/widgets",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("the record's block does not print %q:\n%s", want, block)
		}
	}
	if strings.Contains(block, "every repository the App's installations") {
		t.Errorf("the record's block says the project-form profile reaches every repository the App's installations reach:\n%s", block)
	}
}
