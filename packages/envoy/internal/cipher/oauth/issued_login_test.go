package oauth_test

import (
	"net/http"
	"net/url"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

const toldSession = "example-told-session"

// tellsDispatch is d for a broker that tells dispatch of its logins, as one does that has just started.
func (d *holdDispatch) tellsDispatch(dispatch *projectaccesstest.Logins) func(*oauth.Config) {
	return func(c *oauth.Config) {
		d.configure(c)
		c.Exchange.Logins = projectaccess.NewLogins(clock.Real(), projectaccess.New(dispatch.URL, dispatch.Account, nil))
	}
}

func wantTold(t *testing.T, when string, dispatch *projectaccesstest.Logins, want ...oauthwire.IssuedLogin) {
	t.Helper()
	if got := dispatch.Recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("%s, Dispatch has the logins %+v, want %+v", when, got, want)
	}
}

func TestDispatchHasALoginOfProjectsWhenTheBrokerHandsItOut(t *testing.T) {
	t.Parallel()
	type trade = func(t *testing.T, tells func(*oauth.Config)) (int, map[string]any)
	pod := func(t *testing.T, tells func(*oauth.Config)) (int, map[string]any) {
		f := newExchangeFixture(t, tells)
		f.registers(t, account, "pod-uid-1", toldSession)
		return f.exchange(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, toldSession), newKey(t))
	}
	machine := func(t *testing.T, tells func(*oauth.Config)) (int, map[string]any) {
		f, key := newExchangeFixture(t, tells), newKey(t)
		return f.machineTrade(t, f.devBoxToken(t, key, person), project, key)
	}
	signIn := func(t *testing.T, tells func(*oauth.Config)) (int, map[string]any) {
		f := newSignInFixtureWith(t, tells)
		return f.exchange(t, f.projectSignInForm(t, toldSession), newKey(t))
	}
	signInForNone := func(t *testing.T, tells func(*oauth.Config)) (int, map[string]any) {
		f := newSignInFixtureWith(t, tells)
		form := signInForm(f.personToken(t, person, deviceAudience, true, signInDomain), f.machineToken(t, signInMachine, machineAudience, true), toldSession)
		return f.exchange(t, form, newKey(t))
	}
	podWithoutAPath := func(t *testing.T, tells func(*oauth.Config)) (int, map[string]any) {
		var question pathQuestion
		f := newExchangeFixture(t, func(c *oauth.Config) {
			tells(c)
			question.configure(c)
		})
		f.registers(t, account, "pod-uid-1", toldSession)
		f.refusesTokenRewrites(t)
		question.answers(sessionpath.Told{Path: sessionpath.Native}, nil)
		return f.exchange(t, f.podPathForm(t, "pod-uid-1", toldSession, url.Values{oauthwire.FormPaths: {"native"}}), newKey(t))
	}
	approve := func(t *testing.T, tells func(*oauth.Config)) (int, map[string]any) {
		f := newSignInFixtureWith(t, func(c *oauth.Config) {
			tells(c)
			c.Approve = approveSettings()
		})
		return f.exchange(t, withProjects(f.placeholderForm(t, toldSession), project), newKey(t))
	}
	results := func(t *testing.T, tells func(*oauth.Config)) (int, map[string]any) {
		f := newResultsFixture(t, tells)
		return f.exchange(t, askingForThePlaceholder(f.resultRunForm(t, "7")), newKey(t))
	}
	hidden := projectaccesstest.Row{Visibility: "private", Listed: []string{"carol@example.com"}}
	for _, tc := range []struct {
		name  string
		row   projectaccesstest.Row
		trade trade
		want  []oauthwire.IssuedLogin
		fails bool
	}{
		{name: "a pod's entry", row: privateFor(person), trade: pod,
			want: []oauthwire.IssuedLogin{{Session: toldSession, Person: person, Projects: []string{project}, ProjectScope: oauthwire.ProjectScopeNamed}}},
		{name: "a pod's entry for a public project", row: projectaccesstest.Row{Visibility: "public"}, trade: pod,
			want: []oauthwire.IssuedLogin{{Session: toldSession, Person: person, Projects: []string{project}, ProjectScope: oauthwire.ProjectScopeNamed}}},
		{name: "a machine login that names it", row: projectaccesstest.Row{Visibility: "public"}, trade: machine,
			want: []oauthwire.IssuedLogin{{Session: "ada-devbox", Person: person, Projects: []string{project}, ProjectScope: oauthwire.ProjectScopePerson}}},
		{name: "a person's sign-in that names it", row: privateFor(person), trade: signIn,
			want: []oauthwire.IssuedLogin{{Session: toldSession, Person: person, Projects: []string{project}, ProjectScope: oauthwire.ProjectScopePerson}}},
		{name: "a sign-in that names no project", row: privateFor(person), trade: signInForNone},
		{name: "a result entry's placeholder, whose grant names its project", row: privateFor(person), trade: results,
			want: []oauthwire.IssuedLogin{{Session: resultsSession, Person: person, Projects: []string{project}, ProjectScope: oauthwire.ProjectScopeResults}}},
		{name: "a sign-in's approve placeholder, whose grant names no project", row: privateFor(person), trade: approve},
		{name: "a pod's entry whose person does not see the project", row: hidden, trade: pod, fails: true},
		{name: "a pod's entry whose token cannot be given its mail path", row: privateFor(person), trade: podWithoutAPath, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dispatch := projectaccesstest.NewLogins(t)
			d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: tc.row}, person)
			status, body := tc.trade(t, d.tellsDispatch(dispatch))
			if granted := status == http.StatusOK && body["access_token"] != nil; granted == tc.fails {
				t.Fatalf("the trade = %d %v, want it granted: %t", status, body, !tc.fails)
			}
			wantTold(t, "as the trade answers", dispatch, tc.want...)
		})
	}
}

func TestALoginIsToldToTheDispatchThatItsPolicyAsks(t *testing.T) {
	t.Parallel()
	asked, other := projectaccesstest.NewLogins(t), projectaccesstest.NewLogins(t)
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person)
	f := newExchangeFixture(t, func(c *oauth.Config) {
		d.tellsDispatch(other)(c)
		c.Exchange.Projects = projectaccess.New(other.URL, other.Account, nil)
		c.Exchange.ProjectsUnder = func(*policy.Set, projectaccess.Access) projectaccess.Access { return d.access }
		tells := projectaccess.NewLogins(clock.Real(), projectaccess.New(asked.URL, asked.Account, nil))
		c.Exchange.LoginsUnder = func(reader projectaccess.Access) *projectaccess.Logins {
			if reader != d.access {
				return nil
			}
			return tells
		}
	})
	f.registers(t, account, "pod-uid-1", toldSession)
	f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, toldSession), newKey(t))
	wantTold(t, "where the policy asks it", asked,
		oauthwire.IssuedLogin{Session: toldSession, Person: person, Projects: []string{project}, ProjectScope: oauthwire.ProjectScopeNamed})
	wantTold(t, "where another policy asks it", other)
}

func TestALoginIsHandedOutWithoutDispatchAndToldAgainByARestartedBroker(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewLogins(t)
	dispatch.Answers(func(oauthwire.IssuedLogin) int { return http.StatusServiceUnavailable })
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person)
	f := newExchangeFixture(t, d.tellsDispatch(dispatch))
	f.registers(t, account, "pod-uid-1", toldSession)
	form, key := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, toldSession), newKey(t)
	f.exchanged(t, form, key)
	wantTold(t, "while it records nothing", dispatch)

	recording := projectaccesstest.NewLogins(t)
	f.replicaWith(t, d.tellsDispatch(recording)).exchanged(t, form, key)
	wantTold(t, "after a renewal at a restarted broker", recording,
		oauthwire.IssuedLogin{Session: toldSession, Person: person, Projects: []string{project}, ProjectScope: oauthwire.ProjectScopeNamed})
}
