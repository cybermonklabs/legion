package requests

import (
	"encoding/json"
	"errors"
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

// fieldNarrowing is the github_app field naming acme's repository as a released client sends it.
func (f *taskFixture) fieldNarrowing(t *testing.T, repository string) GitHubAppNarrowing {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"owner": "acme", "repositories": []string{repository}})
	if err != nil {
		t.Fatal(err)
	}
	narrowing, err := f.m.GitHubAppNarrowing(raw)
	if err != nil {
		t.Fatalf("GitHubAppNarrowing: %v", err)
	}
	return narrowing
}

func (f *taskFixture) askField(t *testing.T, repository string) (Request, GitHubAppNarrowing, error) {
	t.Helper()
	narrowing := f.fieldNarrowing(t, repository)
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

// narrowedFieldProfile is GITHUB_NARROWED, the one profile of TASK_APP once TASK_APP is tagged
// proxy-narrowed=true: behind the github kind, its allow narrowing TASK_APP to reads of acme's
// repositories, granted to fixtureService at once.
const narrowedFieldProfile = `{"name": "GITHUB_NARROWED", "source": "TASK_APP", "requesters": ["` + fixtureService + `"], "github": {"accounts": ["acme"], "permissions": {"contents": "read", "metadata": "read"}}, "proxy": "github", "allow": [{"method": "GET", "pathPrefix": "/repos/acme/"}]}`

// newNarrowedFieldFixture is newFieldFixture with TASK_APP tagged proxy-narrowed=true and served
// through GITHUB_NARROWED alone, while BROKER_GITHUB_APP_FIELD_SECRETS still names TASK_APP and
// the field still serves fixtureService.
func newNarrowedFieldFixture(t *testing.T) *taskFixture {
	t.Helper()
	f := newFieldFixture(t, fixtureService)
	local := fixtureStore(f.m)
	app, ok := local.Get(policytest.ID("TASK_APP"))
	if !ok {
		t.Fatalf("the store holds no %s", policytest.ID("TASK_APP"))
	}
	app.Tags = maps.Clone(app.Tags)
	local.Put(policytest.Narrowed(app))
	f.m.Policy = policytest.Roll(t, f.m.Policy, local, f.m.Store, policytest.KindsFile(narrowedFieldProfile), fixtureService)
	set := f.m.Policy.Get()
	if served := set.Secrets["GITHUB_NARROWED"]; !served.ProxyNarrowed || served.Profile == nil || served.Profile.GitHub == nil {
		t.Fatalf("the policy serves GITHUB_NARROWED as %+v (refused: %+v); want a GitHub profile narrowed at the proxy", served, set.Refused)
	}
	return f
}

// fieldGrant writes the rows of an automatic grant of name to the fixture's pod made from
// narrowing, as a broker that served name through the github_app field wrote them: the request,
// decided under the live policy's version, its one name with the fingerprint and the kind that
// policy serves it with and narrowing's target and read_only, and its grant of an hour. It answers
// the grant's id.
func (f *taskFixture) fieldGrant(t *testing.T, name string, narrowing GitHubAppNarrowing) string {
	t.Helper()
	set := f.m.Policy.Get()
	served := set.Secrets[name]
	target := narrowing.target()
	var grantID string
	if err := f.m.Store.Pool.QueryRow(t.Context(), `with request as (
			insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds, decided_at)
			values (gen_random_uuid(), $1::uuid, 'push the branch', 'granted', $2, 3600, now()) returning id
		), secret as (
			insert into request_secrets (request_id, name, decision, source, airlock_digest, airlock_kind, target_account, target_repositories, github_app_field, github_app_read_only)
			select id, $3, $4, $5, $6, $7::jsonb, $8, $9, true, $10 from request
		)
		insert into grants (id, request_id, enrollment_id, expires_at)
		select gen_random_uuid(), id, $1::uuid, now() + interval '1 hour' from request
		returning id`,
		f.enr, set.Version, name, policy.Automatic, served.Source, served.ProfileDigest, reachOf(set, name).column(),
		target.Account, target.Repositories, narrowing.ReadOnly).Scan(&grantID); err != nil {
		t.Fatalf("write the field's grant of %s: %v", name, err)
	}
	return grantID
}

// TestAProxyNarrowedGitHubAppIsNeverHandedOverThroughTheField: a github-app secret tagged
// proxy-narrowed=true is never handed over through the github_app field, though
// BROKER_GITHUB_APP_FIELD_SECRETS names it and the field serves the requester, since its one
// profile's allow narrows it at the proxy alone and the field's token goes past the proxy. A
// request with the field is refused ErrGitHubAppFieldRefused with nothing written and nothing
// asked of GitHub, and the release of a grant made from the field, as a broker that served such an
// App through the field made it, is refused the same way, with no token asked for.
func TestAProxyNarrowedGitHubAppIsNeverHandedOverThroughTheField(t *testing.T) {
	t.Parallel()
	const refusal = "TASK_APP is no github-app profile the field may narrow"
	t.Run("a request with the field", func(t *testing.T) {
		t.Parallel()
		f := newNarrowedFieldFixture(t)
		request, _, err := f.askField(t, "widgets")
		if !errors.Is(err, ErrGitHubAppFieldRefused) || !strings.Contains(err.Error(), refusal) {
			t.Fatalf("CreateNarrowed(TASK_APP, acme/widgets) = %+v, %v; want ErrGitHubAppFieldRefused saying %q", request, err, refusal)
		}
		f.requireNothingWritten(t, "the refused request")
	})
	t.Run("the release of a grant made from the field", func(t *testing.T) {
		t.Parallel()
		f := newNarrowedFieldFixture(t)
		narrowing := f.fieldNarrowing(t, "widgets")
		grantID := f.fieldGrant(t, "GITHUB_NARROWED", narrowing)
		release, err := f.m.ValuesNarrowed(t.Context(), grantID, f.enr, ReleaseCall{}, narrowing)
		if !errors.Is(err, ErrGitHubAppFieldRefused) || !strings.Contains(err.Error(), refusal) {
			t.Fatalf("ValuesNarrowed(GITHUB_NARROWED) answered a token under TASK_APP: %t, and %v; want ErrGitHubAppFieldRefused saying %q", release.Values["TASK_APP"] != "", err, refusal)
		}
		if asked := f.tokenRequests(t); len(asked) != 0 {
			t.Fatalf("GitHub was asked for tokens %+v; want none", asked)
		}
	})
}
