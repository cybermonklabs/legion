package requests

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// GITHUB_TASK has more write permissions but only covers widgets; GITHUB_WRITE covers acme.
func fieldProfiles(taskRequester string) string {
	return policytest.ProfilesFile(
		`{"name": "GITHUB_WRITE", "source": "TASK_APP", "requesters": ["`+fixtureService+`"], "github": {"accounts": ["acme"], "permissions": {"contents": "write", "metadata": "read"}}}`,
		`{"name": "GITHUB_TASK", "source": "TASK_APP", "requesters": ["`+taskRequester+`"], "github": {"accounts": ["acme"], "repositories": ["acme/widgets"], "permissions": {"contents": "write", "pull_requests": "write", "metadata": "read"}}}`,
	)
}

// fieldTaskRows is what the conversion left for this deployment: TASK_APP, the App
// BROKER_GITHUB_APP_FIELD_SECRETS named, with the app-field permit of the one service
// BROKER_GITHUB_APP_FIELD_REQUESTERS named, and its two profiles, each granted at once to the
// requesters its own entry listed.
func fieldTaskRows(taskRequester string) policyrev.Rows {
	return convertedApp("TASK_APP", policy.OwnerShared, policy.TierAgent, []string{fieldEntity(fixtureService)},
		convertedProfile{
			name:       "GITHUB_WRITE",
			github:     convertedScope([]string{"acme"}, nil, map[string]string{"contents": "write", "metadata": "read"}),
			principals: []string{fieldEntity(fixtureService)},
		},
		convertedProfile{
			name:       "GITHUB_TASK",
			github:     convertedScope([]string{"acme"}, []string{"acme/widgets"}, map[string]string{"contents": "write", "pull_requests": "write", "metadata": "read"}),
			principals: []string{fieldEntity(taskRequester)},
		},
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
	loader := policytest.Loader(fixtureStore(f.m), fixtureService)
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, f.m.Policy, fieldProfiles(taskRequester)), fixtureService)
	rows := fieldTaskRows(taskRequester)
	loader.Policies = countingSource{rows: &rows, decided: &atomic.Int64{}}
	f.m.Policy = policytest.Bound(t, loader, f.m.Store, nil)
	return f
}

// newUnconvertedFieldFixture is newFieldFixture's deployment before its conversion, whose profiles
// file and tags decide, with BROKER_GITHUB_APP_FIELD_REQUESTERS naming the service and
// BROKER_GITHUB_APP_FIELD_SECRETS naming TASK_APP, which answer the field only while the served
// store has converted nothing. It says which side it stands on and fails if the set says
// otherwise.
func newUnconvertedFieldFixture(t *testing.T, taskRequester string) *taskFixture {
	t.Helper()
	f := newTaskFixtureServing(t, policy.TierAgent, fieldProfiles(taskRequester))
	set, err := kubernetesPolicy([]kubernetes.AccountEntry{{Account: fixtureSubject, Project: privProject, Person: insider}})
	if err != nil {
		t.Fatalf("exchange.NewSet: %v", err)
	}
	f.m.Exchange = set
	f.enr, f.key = newServiceEnrollment(t, f.m.Store, fixtureService, fixtureSubject, "pod-field-"+t.Name())
	configure(t, f.m, fieldProfiles(taskRequester), func(c *policy.Configuration) {
		c.GitHubAppFieldRequesters, c.GitHubAppFieldSecrets = []string{fixtureService}, []string{"TASK_APP"}
	})
	requireUnconverted(t, f.m)
	return f
}

// requireUnconverted fails t unless m serves a store that has converted nothing: a case of the two
// settings of the github_app field stands on that side, the one side they answer, and one that
// slipped to the converted side would go on passing while it tested the policy store.
func requireUnconverted(t *testing.T, m *Machine) {
	t.Helper()
	if !m.Policy.Get().Unconverted() {
		t.Fatal("the fixture's store has converted, so this case says nothing about the settings that answer an unconverted one")
	}
}

func (f *taskFixture) fieldNarrowing(t *testing.T, repository string) GitHubAppNarrowing {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"owner": "acme", "repositories": []string{repository}})
	if err != nil {
		t.Fatal(err)
	}
	narrowing, err := f.m.GitHubAppNarrowing(t.Context(), raw)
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
// Each row runs on both sides of the conversion: on the converted store the app-field permit and
// the use permits decide (newFieldFixture), and on the unconverted one the two settings and the
// profiles file decide (newUnconvertedFieldFixture). The planted fault
// requests-field-ignores-the-conversion refuses every unconverted row.
func TestGitHubAppFieldChoosesAnAuthorizedProfileForItsTarget(t *testing.T) {
	t.Parallel()
	for _, side := range []struct {
		name    string
		fixture func(t *testing.T, taskRequester string) *taskFixture
	}{
		{"converted", newFieldFixture},
		{"unconverted", newUnconvertedFieldFixture},
	} {
		for _, row := range []struct {
			name, requester, repository, want string
			permissions                       map[string]string
		}{
			{"fixed profile not granted", otherPerson, "widgets", "GITHUB_WRITE", map[string]string{"contents": "write", "metadata": "read"}},
			{"fixed profile covers target", fixtureService, "widgets", "GITHUB_TASK", map[string]string{"contents": "write", "pull_requests": "write", "metadata": "read"}},
			{"fixed profile does not cover target", fixtureService, "other", "GITHUB_WRITE", map[string]string{"contents": "write", "metadata": "read"}},
		} {
			t.Run(side.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				f := side.fixture(t, row.requester)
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
}

const narrowedFieldProfile = `{"name": "GITHUB_NARROWED", "source": "TASK_APP", "requesters": ["` + fixtureService + `"], "github": {"accounts": ["acme"], "permissions": {"contents": "read", "metadata": "read"}}, "proxy": "github", "allow": [{"method": "GET", "pathPrefix": "/repos/acme/"}]}`

func newNarrowedFieldFixture(t *testing.T) *taskFixture {
	t.Helper()
	f := newUnconvertedFieldFixture(t, fixtureService)
	local := fixtureStore(f.m)
	app, ok := local.Get(policytest.ID("TASK_APP"))
	if !ok {
		t.Fatalf("the store holds no %s", policytest.ID("TASK_APP"))
	}
	app.Tags = maps.Clone(app.Tags)
	local.Put(policytest.Narrowed(app))
	configure(t, f.m, policytest.KindsFile(narrowedFieldProfile), func(*policy.Configuration) {})
	requireUnconverted(t, f.m)
	set := f.m.Policy.Get()
	if served := set.Secrets["GITHUB_NARROWED"]; !served.ProxyNarrowed || served.Profile == nil || served.Profile.GitHub == nil {
		t.Fatalf("the policy serves GITHUB_NARROWED as %+v (refused: %+v); want a GitHub profile narrowed at the proxy", served, set.Refused)
	}
	return f
}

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

// TestAnUnconvertedStoreReleasesNoProxyNarrowedGrantThroughTheField is the release half of a rule
// whose request half TestAnUnconvertedStoreHandsOverNoProxyNarrowedApp holds: while the store has
// converted nothing, the release of a grant made from the github_app field of a github-app secret
// tagged proxy-narrowed=true, as a broker that served such an App through the field made it, is
// refused ErrGitHubAppFieldRefused with no token asked for, though BROKER_GITHUB_APP_FIELD_SECRETS
// names the App and BROKER_GITHUB_APP_FIELD_REQUESTERS the caller, since its one profile's allow
// narrows it at the proxy alone and the field's token goes past the proxy.
//
// Its control is the same App served through a profile the proxy does not narrow, whose grant
// from the field the same caller releases, token and all: so the refusal rests on the narrowing,
// and the release reaches the settings' rule at all. requests-field-serves-proxy-narrowed hands
// the narrowed grant's token over and must fail this test; requests-field-ignores-the-conversion
// refuses the control, since no credential of an unconverted store carries an app-field permit,
// and must fail it too.
func TestAnUnconvertedStoreReleasesNoProxyNarrowedGrantThroughTheField(t *testing.T) {
	t.Parallel()
	const refusal = "TASK_APP is no github-app profile the field may narrow"
	t.Run("the release of a grant made from the field", func(t *testing.T) {
		t.Parallel()
		f := unconvertedFieldFixture(t, unconvertedNarrowed)
		raw, err := json.Marshal(map[string]any{"owner": "acme", "repositories": []string{"widgets"}})
		if err != nil {
			t.Fatal(err)
		}
		narrowing, err := f.m.GitHubAppNarrowing(t.Context(), raw)
		if err != nil {
			t.Fatalf("GitHubAppNarrowing: %v", err)
		}
		// No broker of this build makes such a grant, so its rows are written as the release before this
		// one wrote them (convertedFieldGrant writes the same rows, and names no side).
		grantID := convertedFieldGrant(t, f.m, f.enr, "GITHUB_NARROWED", narrowing)
		release, err := f.m.ValuesNarrowed(t.Context(), grantID, f.enr, ReleaseCall{}, narrowing)
		if !errors.Is(err, ErrGitHubAppFieldRefused) || !strings.Contains(err.Error(), refusal) {
			t.Fatalf("ValuesNarrowed(GITHUB_NARROWED) answered a token under TASK_APP: %t, and %v; want ErrGitHubAppFieldRefused saying %q", release.Values["TASK_APP"] != "", err, refusal)
		}
		if asked := f.tokenRequests(t); len(asked) != 0 {
			t.Fatalf("GitHub was asked for tokens %+v; want none", asked)
		}
	})
	t.Run("the control, the same App with no narrowing", func(t *testing.T) {
		t.Parallel()
		f := unconvertedFieldFixture(t, unconvertedPlain)
		request, narrowing, err := f.askField(t, "widgets")
		if err != nil || grantedName(request) != "GITHUB_PLAIN" {
			t.Fatalf("the control, CreateNarrowed(TASK_APP, acme/widgets) through a profile the proxy does not hold = %+v, %v; want a grant of GITHUB_PLAIN", request, err)
		}
		release, err := f.m.ValuesNarrowed(t.Context(), *request.GrantID, f.enr, ReleaseCall{}, narrowing)
		if err != nil || release.Values["TASK_APP"] == "" {
			t.Fatalf("the control, ValuesNarrowed(GITHUB_PLAIN) = %+v, %v; want its token under TASK_APP, which is the difference this case rests on", release, err)
		}
	})
}
