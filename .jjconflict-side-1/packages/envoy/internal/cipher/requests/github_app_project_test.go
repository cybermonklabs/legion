package requests

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// GITHUB_TASK has more write permissions but only covers widgets; GITHUB_WRITE covers acme.
func fieldProfiles(taskRequester string) string {
	return policytest.ProfilesFile(
		`{"name": "GITHUB_WRITE", "source": "TASK_APP", "requesters": ["`+fixtureService+`"], "github": {"accounts": ["acme"], "permissions": {"contents": "write", "metadata": "read"}}}`,
		`{"name": "GITHUB_TASK", "source": "TASK_APP", "requesters": ["`+taskRequester+`"], "github": {"accounts": ["acme"], "repositories": ["acme/widgets"], "permissions": {"contents": "write", "pull_requests": "write", "metadata": "read"}}}`,
	)
}

func newFieldFixture(t *testing.T, taskRequester string) *taskFixture {
	t.Helper()
	f := newTaskFixtureServing(t, policy.TierAgent, fieldProfiles(taskRequester))
	set, err := kubernetesPolicy([]kubernetes.AccountEntry{{Account: fixtureSubject, Project: privProject, Person: insider}})
	if err != nil {
		t.Fatalf("exchange.NewSet: %v", err)
	}
	f.m.Exchange = set
	f.enr, f.key = newServiceEnrollment(t, f.m.Store, fixtureService, fixtureSubject, "pod-field-"+t.Name())
	f.m.GitHubAppFieldRequesters, f.m.GitHubAppFieldSecrets = []string{fixtureService}, []string{"TASK_APP"}
	return f
}

func (f *taskFixture) askField(t *testing.T, repository string) (Request, GitHubAppNarrowing, error) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"owner": "acme", "repositories": []string{repository}})
	if err != nil {
		t.Fatal(err)
	}
	narrowing, err := f.m.GitHubAppNarrowing(raw)
	if err != nil {
		t.Fatalf("GitHubAppNarrowing: %v", err)
	}
	request, err := f.m.CreateNarrowed(t.Context(), fixturePrincipal(t, f.m, f.enr), signRequest(t, f.m, f.key, "push the branch", "TASK_APP"), "", narrowing, "")
	return request, narrowing, err
}

func grantedName(request Request) string {
	if request.GrantID == nil || len(request.Secrets) != 1 {
		return ""
	}
	return request.Secrets[0].Name
}

// Profile selection still honors the requester and fixed repository list. The fallback profile
// can mint for a repository the pod's project does not name, even if the project route is down.
func TestGitHubAppFieldChoosesAnAuthorizedProfileForItsTarget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, requester, repository, want string
		permissions                       map[string]string
	}{
		{"fixed profile not granted", otherPerson, "widgets", "GITHUB_WRITE", map[string]string{"contents": "write", "metadata": "read"}},
		{"fixed profile covers target", fixtureService, "widgets", "GITHUB_TASK", map[string]string{"contents": "write", "pull_requests": "write", "metadata": "read"}},
		{"fixed profile does not cover target", fixtureService, "other", "GITHUB_WRITE", map[string]string{"contents": "write", "metadata": "read"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newFieldFixture(t, row.requester)
			f.dispatch.SetProjectsDown(true)
			request, narrowing, err := f.askField(t, row.repository)
			if err != nil || grantedName(request) != row.want {
				t.Fatalf("CreateNarrowed(TASK_APP, acme/%s) = %+v, %v; want a grant of %s", row.repository, request, err, row.want)
			}
			release, err := f.m.ValuesNarrowed(t.Context(), *request.GrantID, f.enr, ReleaseCall{}, narrowing)
			if err != nil || release.Values["TASK_APP"] == "" {
				t.Fatalf("ValuesNarrowed(%s) = %+v, %v; want its token under TASK_APP", row.want, release, err)
			}
			if bodies := f.tokenBodies(t); len(bodies) != 1 || !slices.Equal(bodies[0], []string{row.repository}) {
				t.Fatalf("GitHub was asked for tokens of %v; want one, of %s", bodies, row.repository)
			}
			for _, seen := range f.github.Requests() {
				if seen.Method != http.MethodPost || !strings.HasSuffix(seen.Path, "/access_tokens") {
					continue
				}
				var body struct {
					Permissions map[string]string `json:"permissions"`
				}
				if err := json.Unmarshal([]byte(seen.Body), &body); err != nil {
					t.Fatalf("decode token request: %v", err)
				}
				if !maps.Equal(body.Permissions, row.permissions) {
					t.Fatalf("GitHub was asked for permissions %v; want %v", body.Permissions, row.permissions)
				}
			}
			if calls := f.dispatch.ProjectCalls(); calls != 0 {
				t.Fatalf("Dispatch's project routes were called %d times; want none", calls)
			}
		})
	}
}
