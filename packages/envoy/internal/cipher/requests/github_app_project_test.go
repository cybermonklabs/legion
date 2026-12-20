// packages/envoy/internal/cipher/requests/github_app_project_test.go
// The github_app field of an earlier agent-secrets on a stored secret whose profiles include some
// in the project form (policy.RepositoriesProject): the field's choice of profile reads Dispatch's
// repositories only for a project-form profile it would choose, so a broker that reads none keeps
// serving the other profiles a requester is granted.
package requests

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// fieldProfiles is TASK_APP served as GITHUB_WRITE, account-wide on acme and granted to the
// fixture's service, beside GITHUB_TASK in the project form, granted to taskRequester and holding
// more write permissions, so the field's choice takes it wherever it is granted and holds the
// field's target.
func fieldProfiles(taskRequester string) string {
	return policytest.ProfilesFile(
		`{"name": "GITHUB_WRITE", "source": "TASK_APP", "requesters": ["`+fixtureService+`"], "github": {"accounts": ["acme"], "permissions": {"contents": "write", "metadata": "read"}}}`,
		`{"name": "GITHUB_TASK", "source": "TASK_APP", "requesters": ["`+taskRequester+`"], "github": {"accounts": ["acme"], "repositories": "project", "permissions": {"contents": "write", "pull_requests": "write", "metadata": "read"}}}`,
	)
}

// newFieldFixture is newTaskFixtureServing with fieldProfiles, whose requester is a pod of the
// fixture's service that its operator's exchange entry maps to PRIV, and which answers that
// service the github_app field of TASK_APP, as BROKER_GITHUB_APP_FIELD_REQUESTERS and
// BROKER_GITHUB_APP_FIELD_SECRETS answer legion-daemon its App.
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

// askField is CreateNarrowed of TASK_APP by f's requester, with a github_app field of acme/widgets,
// answering the narrowing it sent.
func (f *taskFixture) askField(t *testing.T) (Request, GitHubAppNarrowing, error) {
	t.Helper()
	narrowing, err := f.m.GitHubAppNarrowing(json.RawMessage(`{"owner": "acme", "repositories": ["widgets"]}`))
	if err != nil {
		t.Fatalf("GitHubAppNarrowing: %v", err)
	}
	request, err := f.m.CreateNarrowed(t.Context(), fixturePrincipal(t, f.m, f.enr), signRequest(t, f.m, f.key, "push the branch", "TASK_APP"), "", narrowing, "")
	return request, narrowing, err
}

// grantedName is the one name request was granted as, "" for none.
func grantedName(request Request) string {
	if request.GrantID == nil || len(request.Secrets) != 1 {
		return ""
	}
	return request.Secrets[0].Name
}

// TestTheGitHubAppFieldReadsNoRepositoriesForAProfileItDoesNotChoose: on a broker that reads no
// project's repositories, a pod whose credential names PRIV sends the github_app field of TASK_APP
// naming acme/widgets. GITHUB_TASK, in the project form, is no profile the pod is granted, so the
// choice is GITHUB_WRITE, which needs no answer of Dispatch: the request is granted as it, its
// release mints a token of widgets alone, and Dispatch's project routes are asked nothing.
func TestTheGitHubAppFieldReadsNoRepositoriesForAProfileItDoesNotChoose(t *testing.T) {
	t.Parallel()
	f := newFieldFixture(t, otherPerson)
	f.m.ProjectRepositories = nil
	request, narrowing, err := f.askField(t)
	if err != nil || grantedName(request) != "GITHUB_WRITE" {
		t.Fatalf("CreateNarrowed(TASK_APP, acme/widgets) on a broker that reads no repositories = %+v, %v; want a grant of GITHUB_WRITE", request, err)
	}
	release, err := f.m.ValuesNarrowed(t.Context(), *request.GrantID, f.enr, ReleaseCall{}, narrowing)
	if err != nil || release.Values["TASK_APP"] == "" {
		t.Fatalf("ValuesNarrowed(GITHUB_WRITE) = %+v, %v; want its token under TASK_APP", release, err)
	}
	if bodies := f.tokenBodies(t); len(bodies) != 1 || !slices.Equal(bodies[0], []string{"widgets"}) {
		t.Fatalf("GitHub was asked for tokens of %v; want one, of widgets", bodies)
	}
	if calls := f.dispatch.ProjectCalls(); calls != 0 {
		t.Fatalf("Dispatch's project routes were asked %d times; want none, since no project-form profile was chosen", calls)
	}
}

// TestTheGitHubAppFieldReadsTheRepositoriesOfAProjectProfileItChooses: the controls. Where the pod
// is granted GITHUB_TASK, which the choice prefers, the choice reads Dispatch's repositories for
// it: with PRIV's issues resolving to acme/widgets, the request is granted as GITHUB_TASK; with
// them resolving elsewhere, GITHUB_TASK does not hold the target, and the choice goes on to
// GITHUB_WRITE; and on a broker that reads no repositories the chosen GITHUB_TASK cannot be
// checked, so the request is refused ErrProjectAccessUnavailable, a retryable refusal, rather than
// served as another profile while Dispatch cannot say.
func TestTheGitHubAppFieldReadsTheRepositoriesOfAProjectProfileItChooses(t *testing.T) {
	t.Parallel()
	t.Run("Dispatch lists the target", func(t *testing.T) {
		t.Parallel()
		f := newFieldFixture(t, fixtureService)
		request, _, err := f.askField(t)
		if err != nil || grantedName(request) != "GITHUB_TASK" {
			t.Fatalf("CreateNarrowed(TASK_APP, acme/widgets) granted GITHUB_TASK = %+v, %v; want a grant of GITHUB_TASK", request, err)
		}
		if f.dispatch.ProjectCalls() == 0 {
			t.Fatal("GITHUB_TASK was chosen with Dispatch's repositories unread; want the choice to rest on Dispatch's answer")
		}
	})
	t.Run("Dispatch does not list the target", func(t *testing.T) {
		t.Parallel()
		f := newFieldFixture(t, fixtureService)
		f.dispatch.SetRepositories(privProject, []string{"acme/gadgets"})
		request, _, err := f.askField(t)
		if err != nil || grantedName(request) != "GITHUB_WRITE" {
			t.Fatalf("CreateNarrowed(TASK_APP, acme/widgets) with PRIV resolving to acme/gadgets = %+v, %v; want a grant of GITHUB_WRITE", request, err)
		}
		if f.dispatch.ProjectCalls() == 0 {
			t.Fatal("GITHUB_TASK was passed over with Dispatch's repositories unread")
		}
	})
	t.Run("the broker reads no repositories", func(t *testing.T) {
		t.Parallel()
		f := newFieldFixture(t, fixtureService)
		f.m.ProjectRepositories = nil
		if request, _, err := f.askField(t); !errors.Is(err, ErrProjectAccessUnavailable) {
			t.Fatalf("CreateNarrowed(TASK_APP, acme/widgets) choosing GITHUB_TASK on a broker that reads no repositories = %+v, %v; want ErrProjectAccessUnavailable", request, err)
		}
		f.requireNothingWritten(t, "the refused request")
	})
}
