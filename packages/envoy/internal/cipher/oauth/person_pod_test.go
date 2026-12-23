package oauth_test

import (
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/podperson/podpersontest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	engineeringPods = "system:serviceaccount:engineering:agent-session"
	researchPods    = "system:serviceaccount:research:agent-session"
	agentSession    = "01a28aca-4b67-7b70-95e9-33d7e6441d3f"
)

type personPodFixture struct {
	*exchangeFixture
	central    *oidctest.Issuer
	centralKey *oidctest.Key
	api        *podpersontest.Cluster
	rosters    *groupstest.Directory
	persons    *podperson.Persons
}

func newPersonPodFixture(t *testing.T, adjust func(*oauth.Config)) *personPodFixture {
	t.Helper()
	central := oidctest.New(t)
	centralKey := central.PublishKey(t, "central-key")
	cluster := podpersontest.New()
	rosters := groupstest.New()
	rosters.Set("engineering@example.com", person)
	rosters.Set("research@example.com", person)
	persons := &podperson.Persons{
		Issuer: "central", Rosters: map[string]string{"engineering": "engineering@example.com", "research": "research@example.com"},
		Domain: signInDomain, Audiences: []string{podAudience}, Cluster: cluster, Groups: rosters,
	}
	f := newExchangeFixture(t, adjust, func(id *identities) {
		id.clusters = []oidc.NamedIssuer{{Name: "boxes", URL: id.cluster.URL}, {Name: "central", URL: central.URL()}}
		id.accounts = []kubernetes.AccountEntry{
			{Account: account, Project: project, Person: person, Issuers: []string{"boxes"}},
			{Account: otherAccount, Project: otherProject, Person: otherPerson, Issuers: []string{"boxes"}},
		}
		id.reads = nil
		id.personPods = persons
	}, warmedToo(central, centralKey))
	return &personPodFixture{exchangeFixture: f, central: central, centralKey: centralKey, api: cluster, rosters: rosters, persons: persons}
}

func (f *personPodFixture) podOf(t *testing.T, of, namespace, uid, owner string) string {
	t.Helper()
	token := podTokenOfIssuer(t, f.central, f.centralKey, of, uid)
	f.api.AddPod(token, of, namespace, "pod-"+uid, uid, podpersontest.Owned(owner), podAudience)
	return token
}

func (f *personPodFixture) adasPodForm(t *testing.T, uid, session string) url.Values {
	t.Helper()
	return exchangeForm(f.podOf(t, engineeringPods, "engineering", uid, "ada"), oauthwire.SubjectTokenTypeKubernetes, session)
}

// If this test fails because it is brittle, delete it.
func TestAPersonsPodTradesForItsPersonsToken(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	answer := f.introspected(t, f.exchanged(t, f.adasPodForm(t, "pod-uid-ada", agentSession), key))
	want := oauthwire.Introspection{Active: true, ClientID: oauthwire.ExchangeClientID, Thumbprint: thumbprint(t, key), Session: agentSession,
		Person: person, PersonPod: true, ProjectScope: oauthwire.ProjectScopePerson, ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor}
	if !reflect.DeepEqual(answer, want) {
		t.Fatalf("Introspect = %+v, want %+v", answer, want)
	}
}

func TestAPersonsPodIsItsPersonOnEnvoyAsItsBoxIs(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	box, pod := newKey(t), newKey(t)
	principalOf := func(what, token string) string {
		t.Helper()
		caller, err := ciphertoken.SessionCaller(f.introspected(t, token))
		if err != nil {
			t.Fatalf("SessionCaller(%s's token): %v", what, err)
		}
		return caller.Principal()
	}
	boxPrincipal := principalOf("the dev box", f.exchanged(t, exchangeForm(f.devBoxToken(t, box, person), oauthwire.SubjectTokenTypeAccessToken, agentSession), box))
	podPrincipal := principalOf("the pod", f.exchanged(t, f.adasPodForm(t, "pod-uid-moved", agentSession), pod))
	if want := "person:" + person; boxPrincipal != want || podPrincipal != want {
		t.Fatalf("Envoy reads the box's token as %q and the pod's as %q; want both %q", boxPrincipal, podPrincipal, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPersonsPodNamesOnlyProjectsItsPersonSees(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(c *oauth.Config) { c.Exchange.Projects = newFakeAccess() })
	f.introspectsAs(t, f.exchanged(t, withProjects(f.adasPodForm(t, "pod-uid-seen", agentSession), project), newKey(t)), agentSession, person, project)
	before := f.count(t, "oauth_access_tokens")
	status, body := f.exchange(t, withProjects(f.adasPodForm(t, "pod-uid-unseen", agentSession), "SECRET"), newKey(t))
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "The token names a project its person cannot see: SECRET.")
	if after := f.count(t, "oauth_access_tokens"); after != before {
		t.Fatalf("access tokens after the refused trade = %d, want the %d there were", after, before)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPersonsPodTradesOnlyWhatItsClusterSays(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	stranger := oidctest.New(t)
	strangerKey := stranger.PublishKey(t, "stranger-key")
	gone := f.podOf(t, engineeringPods, "engineering", "pod-uid-gone", "ada")
	f.exchanged(t, exchangeForm(gone, oauthwire.SubjectTokenTypeKubernetes, agentSession), key)
	f.api.DeletePod("engineering", "pod-pod-uid-gone")
	for _, c := range []struct {
		name, token, says string
	}{
		{"a pod the cluster no longer holds", gone, "the cluster does not accept"},
		{"a pod whose owner label names nobody", f.podOf(t, engineeringPods, "engineering", "pod-uid-unowned", ""), "label names no person"},
		{"an owner the roster group does not list", f.podOf(t, engineeringPods, "engineering", "pod-uid-mallory", "mallory"), "does not list mallory@example.com"},
		{"the shared account from boxes", podTokenOfIssuer(t, f.cluster, f.clusterKey, engineeringPods, "pod-uid-boxes"), "no entry lists the service account " + engineeringPods},
		{"a central token bound to no pod", f.central.Mint(t, f.centralKey, f.central.Claims(engineeringPods, podAudience)), "bound to no pod"},
		{"a token of an issuer the exchange does not take", podTokenOfIssuer(t, stranger, strangerKey, engineeringPods, "pod-uid-stranger"),
			"Claim 'iss' from token names no issuer this broker's exchange takes."},
		{"an account of a namespace no roster names", f.podOf(t, "system:serviceaccount:sandbox:agent-session", "sandbox", "pod-uid-sandbox", "ada"),
			"no entry lists the service account system:serviceaccount:sandbox:agent-session"},
	} {
		t.Run(c.name+" is refused", func(t *testing.T) {
			status, body := f.exchange(t, exchangeForm(c.token, oauthwire.SubjectTokenTypeKubernetes, agentSession), key)
			refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", c.says)
		})
	}
	t.Run("a cluster that cannot be asked is refused for now", func(t *testing.T) {
		token := f.podOf(t, engineeringPods, "engineering", "pod-uid-down", "ada")
		f.api.Down(errors.New("the API server is down"))
		defer f.api.Down(nil)
		status, body := f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, agentSession), key)
		refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "could not be asked whom this pod acts for")
	})
	t.Run("an exact entry's pod trades as before", func(t *testing.T) {
		f.registers(t, account, "pod-uid-exact", "implementer-g1")
		f.introspectsAs(t, f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-exact", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key), "implementer-g1", person, project)
	})
}

// If this test fails because it is brittle, delete it.
func TestAPersonsPodsSessionIsItsPersons(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	t.Run("a name another identity holds is refused", func(t *testing.T) {
		f.registers(t, otherAccount, "pod-uid-other", "held-session")
		f.exchanged(t, exchangeForm(f.podTokenOf(t, otherAccount, "pod-uid-other"), oauthwire.SubjectTokenTypeKubernetes, "held-session"), newKey(t))
		status, body := f.exchange(t, f.adasPodForm(t, "pod-uid-ada", "held-session"), newKey(t))
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "The session name 'held-session' belongs to another identity")
	})
	t.Run("a second pod of the person takes over the first pod's name", func(t *testing.T) {
		f.exchanged(t, f.adasPodForm(t, "pod-uid-first", agentSession), newKey(t))
		second := f.podOf(t, researchPods, "research", "pod-uid-second", "ada")
		f.introspectsAs(t, f.exchanged(t, exchangeForm(second, oauthwire.SubjectTokenTypeKubernetes, agentSession), newKey(t)), agentSession, person, "")
	})
	t.Run("a pod takes over the name the person's dev box traded under", func(t *testing.T) {
		box := newKey(t)
		f.exchanged(t, exchangeForm(f.devBoxToken(t, box, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), box)
		f.introspectsAs(t, f.exchanged(t, f.adasPodForm(t, "pod-uid-moved", "ada-devbox"), newKey(t)), "ada-devbox", person, "")
	})
	t.Run("a trade naming no session is refused naming the person's pod's account", func(t *testing.T) {
		status, body := f.exchange(t, f.adasPodForm(t, "pod-uid-nameless", ""), newKey(t))
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", engineeringPods+" is the account of a person's pod, whose token writes under the session its trade names")
	})
}

// If this test fails because it is brittle, delete it.
func TestARestrictedMembersPersonPodIsRefused(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	access.kinds[person] = projectaccess.MemberRestricted
	f := newPersonPodFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	for what, form := range map[string]url.Values{
		"naming no project":        f.adasPodForm(t, "pod-uid-none", agentSession),
		"naming a project it sees": withProjects(f.adasPodForm(t, "pod-uid-one", agentSession), project),
	} {
		t.Run(what, func(t *testing.T) {
			status, body := f.exchange(t, form, newKey(t))
			refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "the pod acts for "+person+", a restricted member")
		})
	}
}

func TestAPersonsPodMintsNothingWhileDispatchCannotSayWhoItsPersonIs(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	access.down = true
	f := newPersonPodFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	before := f.count(t, "oauth_access_tokens")
	token := f.podOf(t, engineeringPods, "engineering", "pod-uid-down", "ada")
	for _, projects := range []string{"", project} {
		status, body := f.exchange(t, withProjects(exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, agentSession), projects), newKey(t))
		refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "Dispatch could not be asked what kind of member")
	}
	if after := f.count(t, "oauth_access_tokens"); after != before {
		t.Fatalf("access tokens while Dispatch is down = %d, want the %d there were", after, before)
	}
	access.set(func(a *fakeAccess) { a.down = false })
	f.introspectsAs(t, f.exchanged(t, exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, agentSession), newKey(t)), agentSession, person, "")
}

// If this test fails because it is brittle, delete it.
func TestAnAccountASettingNamesIsNoPersonsPod(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	f.persons.Named = map[string]string{researchPods: "BROKER_SERVICES binds it to the service example-fleet"}
	bound := f.podOf(t, researchPods, "research", "pod-uid-bound", "ada")
	status, body := f.exchange(t, exchangeForm(bound, oauthwire.SubjectTokenTypeKubernetes, agentSession), newKey(t))
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "no entry lists the service account "+researchPods)
	f.introspectsAs(t, f.exchanged(t, f.adasPodForm(t, "pod-uid-unbound", agentSession), newKey(t)), agentSession, person, "")
}

func TestPersonPodTradeRetriesWhenRosterIsStale(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	token := f.podOf(t, engineeringPods, "engineering", "pod-uid-stale", "ada")
	key := newKey(t)
	before := f.count(t, "oauth_access_tokens")
	f.rosters.MarkStale("engineering@example.com")
	status, body := f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, agentSession), key)
	refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "roster")
	if after := f.count(t, "oauth_access_tokens"); after != before {
		t.Fatalf("stale roster minted %d tokens; want %d", after, before)
	}
	f.rosters.Set("engineering@example.com", person)
	f.introspectsAs(t, f.exchanged(t, exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, agentSession), key), agentSession, person, "")
}

// If this test fails because it is brittle, delete it.
func TestAPersonsPodIgnoresEveryIdentityItsRequestNames(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"person", "operator", "owner", "email", "agent-session/owner"} {
		t.Run(field, func(t *testing.T) {
			f := newPersonPodFixture(t, func(*oauth.Config) {})
			form := f.adasPodForm(t, "pod-uid-request-identity", agentSession)
			form.Set(field, otherPerson)
			f.introspectsAs(t, f.exchanged(t, form, newKey(t)), agentSession, person, "")
		})
	}
}

func TestAPersonsPodStopsTradingOnceItsRosterDropsItsPerson(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	form := f.adasPodForm(t, "pod-uid-roster-removal", agentSession)
	f.exchanged(t, form, key)
	before := f.count(t, "oauth_access_tokens")
	f.rosters.Set("engineering@example.com")
	status, body := f.exchange(t, form, key)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "does not list "+person)
	if got := f.count(t, "oauth_access_tokens"); got != before {
		t.Fatalf("access tokens after the roster dropped %s = %d, want the %d there were", person, got, before)
	}
	f.rosters.Set("engineering@example.com", person)
	f.introspectsAs(t, f.exchanged(t, form, key), agentSession, person, "")
}

// If this test fails because it is brittle, delete it.
func TestAPersonsPodTokenIsRefusedPastItsOwnLife(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"expired", "too-long-lived"} {
		t.Run(when, func(t *testing.T) {
			f := newPersonPodFixture(t, func(*oauth.Config) {})
			uid := "pod-uid-" + when
			claims := f.central.Claims(engineeringPods, podAudience)
			claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": uid}}
			now := time.Now()
			claims["iat"] = now.Add(-30 * time.Minute).Unix()
			if when == "expired" {
				claims["exp"] = now.Add(-10 * time.Minute).Unix()
			} else {
				claims["exp"] = now.Add(48 * time.Hour).Unix()
			}
			token := f.central.Mint(t, f.centralKey, claims)
			f.api.AddPod(token, engineeringPods, "engineering", "pod-"+uid, uid, podpersontest.Owned("ada"), podAudience)
			status, body := f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, agentSession), newKey(t))
			if status != http.StatusBadRequest || body["access_token"] != nil {
				t.Fatalf("a %s subject token traded: status %d, error %v", when, status, body["error"])
			}
			if got := f.count(t, "oauth_access_tokens"); got != 0 {
				t.Fatalf("a %s subject token minted %d tokens; want none", when, got)
			}
		})
	}
}
