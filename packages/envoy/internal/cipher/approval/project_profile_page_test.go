// The approval page describes an account-wide GitHub profile and its requested target.
package approval_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// A session naming PRIV asks for acme/other. The page shows both the account-wide profile and
// the target, rather than claiming the profile is limited to the project's repositories.
// If this test fails because it is brittle, delete it.
func TestTheApprovalPagePrintsAnAccountWideProfilesScope(t *testing.T) {
	r := newRig(t)
	local := r.machine.Secrets.(*memory.Store)
	local.Put(policytest.TypeSecret("ADA_APP", ada, policy.TierHuman, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, policytest.KindsFile(
		`{"name": "GITHUB_TASK", "source": "ADA_APP", "github": {"accounts": ["acme"], "permissions": {"contents": "write", "metadata": "read"}}, "proxy": "github"}`,
	))
	enrollmentID, key := r.benSession(t, "ben-box")
	if _, err := r.st.Pool.Exec(t.Context(), `update enrollments set projects=$2 where id=$1`, enrollmentID, []string{"PRIV"}); err != nil {
		t.Fatalf("name the session's projects: %v", err)
	}
	compact, err := record.Sign(key, r.url, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: "GITHUB_TASK", Actions: []string{"inject"}, Locations: []string{"https://github.com/acme/other"}},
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
		t.Fatalf("POST /v1/requests for GITHUB_TASK --target acme/other = %d %s, want it pending with a record", status, out)
	}

	b := r.browser(t)
	b.SignIn(t, *created.RecordID, person(ada))
	block := pageText(t, recordBlock(t, b.Page(t, *created.RecordID).Body, *created.RecordID))
	for _, want := range []string{
		"Repositories every repository the App's installations on these accounts reach",
		"Target acme/other",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("the record's block does not print %q:\n%s", want, block)
		}
	}
	if strings.Contains(block, "repositories of the requesting credential's projects") {
		t.Errorf("the record's block says the account-wide profile is limited to project repositories:\n%s", block)
	}
}
