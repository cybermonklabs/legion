package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

const personsPodAccount = "system:serviceaccount:example-people:example-session"

type rosteredAccounts []string

func (accounts rosteredAccounts) Rostered(_, subject string) bool {
	return slices.Contains(accounts, subject)
}

func (rosteredAccounts) PersonOfPodForExchange(context.Context, string, identity.PodClaims) (string, identity.SandboxAssignment, error) {
	return person, identity.SandboxAssignment{}, nil
}

func publicFor(people ...string) projectaccesstest.Row {
	return projectaccesstest.Row{Visibility: projectaccess.VisibilityPublic, Listed: people}
}

func newLoginsFixture(t *testing.T) (*signInFixture, *holdDispatch) {
	t.Helper()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{
		project: privateFor(person), "LARK": privateFor(person, servedBob), "HIDDEN": privateFor(), "OPEN": publicFor(servedBob),
	}, person)
	d.standIn.SetMemberKind(servedBob, projectaccess.MemberRestricted)
	return newSignInFixtureWith(t, func(c *oauth.Config) {
		d.configure(c)
		c.DispatchSignIn = true
	}, func(id *identities) {
		id.accounts = []kubernetes.AccountEntry{
			{Account: daemonAccount, Project: project, Person: person, Session: daemonSession},
			{Account: account, Project: project, Person: person},
		}
		id.personPods = rosteredAccounts{personsPodAccount, daemonAccount, account}
	}), d
}

type login struct {
	key  *ecdsa.PrivateKey
	form url.Values
}

func (l login) trade(t *testing.T, f *signInFixture, asks string) (int, map[string]any) {
	t.Helper()
	return f.exchange(t, withProjects(maps.Clone(l.form), asks), l.key)
}

func (f *signInFixture) machineLogin(t *testing.T, of, session string) login {
	t.Helper()
	key := newKey(t)
	return login{key, exchangeForm(f.devBoxToken(t, key, of), oauthwire.SubjectTokenTypeAccessToken, session)}
}

func (f *signInFixture) automaticLogins(t *testing.T, session string) map[string]login {
	t.Helper()
	return map[string]login{
		"a machine login": f.machineLogin(t, person, session+"-box"),
		"a person's pod": {newKey(t), exchangeForm(f.podTokenOf(t, personsPodAccount, session+"-uid"),
			oauthwire.SubjectTokenTypeKubernetes, session+"-pod")},
	}
}

func (f *signInFixture) requireNames(t *testing.T, status int, body map[string]any, scope string, projects []string, told string) oauthwire.Introspection {
	t.Helper()
	answer := f.introspected(t, accessTokenOf(t, status, body))
	if !answer.Active || answer.ProjectScope != scope || !slices.Equal(answer.Projects, projects) || answer.IssuedProjects != nil {
		t.Errorf("the token is active %t with scope %q, projects %v and issued projects %v; want a live token of scope %q for %v with no issued projects",
			answer.Active, answer.ProjectScope, answer.Projects, answer.IssuedProjects, scope, projects)
	}
	members := map[string]any{}
	for _, name := range []string{"issued_projects", "projects"} {
		if value, present := body[name]; present {
			members[name] = value
		}
	}
	if got, err := json.Marshal(members); err != nil || string(got) != told {
		t.Errorf("the trade's answer tells %s (%v), want %s", got, err, told)
	}
	return answer
}

func TestALoginThatAMachineGetsByItselfNamesNoProject(t *testing.T) {
	t.Parallel()
	f, _ := newLoginsFixture(t)
	for i, asks := range []struct{ what, projects, scope, told string }{
		{"a private project that its person sees", project, "", `{"issued_projects":["ACME"],"projects":[]}`},
		{"public and private projects", "OPEN LARK ACME", "", `{"issued_projects":["ACME","LARK","OPEN"],"projects":[]}`},
		{"a project that its person cannot see", "HIDDEN", "", `{"issued_projects":["HIDDEN"],"projects":[]}`},
		{"a private project to read alone", project, oauthwire.ScopeRead, `{"issued_projects":["ACME"],"projects":[]}`},
		{"no project", "", "", `{}`},
	} {
		for what, l := range f.automaticLogins(t, fmt.Sprintf("automatic-%d", i)) {
			scope := oauthwire.ProjectScopePerson
			if asks.scope != "" {
				l.form.Set("scope", asks.scope)
				scope = oauthwire.ProjectScopeReadPerson
			}
			for _, when := range []string{"when it is made", "at its renewal"} {
				t.Run(what+" asks for "+asks.what+" "+when, func(t *testing.T) {
					status, body := l.trade(t, f, asks.projects)
					answer := f.requireNames(t, status, body, scope, nil, asks.told)
					authority, _ := body["authority"].(map[string]any)
					if named, listed := authority["projects"].([]any); !listed || len(named) != 0 {
						t.Errorf("the answer's authority is %v, want one with an empty list of projects", authority)
					}
					if asks.scope != "" {
						return
					}
					caller, err := ciphertoken.SessionCaller(answer)
					if err != nil || caller.Principal() != "person:"+person || len(caller.NamedProjects()) != 0 || len(caller.RefusedProjects()) != 0 {
						t.Errorf("a service reads the token as %+v (%v), want person:%s with no project named and none lost", caller, err, person)
					}
				})
			}
		}
	}
}

func TestAnAutomaticLoginLosesAnOlderTokensProjectAtItsNextTrade(t *testing.T) {
	t.Parallel()
	f, d := newLoginsFixture(t)
	older := map[string]login{}
	for what, l := range f.automaticLogins(t, "older") {
		status, body := l.trade(t, f, "")
		token := accessTokenOf(t, status, body)
		tag, err := f.pool.Exec(t.Context(), `update oauth_access_tokens set request = jsonb_set(request, '{session,extra,projects}', '"OPEN"')
			where request #>> '{session,extra,session}' = $1`, l.form.Get(oauthwire.FormSession))
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("write the token of %s as an older broker stored it: %v, %d rows; want one row", what, err, tag.RowsAffected())
		}
		f.introspectsProjects(t, token, oauthwire.ProjectScopePerson, []string{"OPEN"})
		older[what] = l
	}
	d.standIn.SetRow("OPEN", privateFor(person))
	for what, l := range older {
		t.Run(what, func(t *testing.T) {
			status, body := l.trade(t, f, "OPEN")
			f.requireNames(t, status, body, oauthwire.ProjectScopePerson, nil, `{"issued_projects":["OPEN"],"projects":[]}`)
		})
	}
}

func TestALoginThatAPersonConfirmsOrAnEntryListsKeepsItsPrivateProject(t *testing.T) {
	t.Parallel()
	f, _ := newLoginsFixture(t)
	f.registers(t, account, "worker-uid", "worker-1")
	signIn := newKey(t)
	for _, row := range []struct {
		what  string
		login login
		asks  string
		scope string
		keeps []string
	}{
		{"a sign-in on the machine", login{newKey(t), signInForm(f.personToken(t, person, deviceAudience, true, signInDomain), f.machineToken(t, signInMachine, machineAudience, true), "ada-box-1")},
			"ACME LARK OPEN", oauthwire.ProjectScopePerson, []string{"ACME", "LARK", "OPEN"}},
		{"a Dispatch sign-in", login{signIn, exchangeForm(f.signInToken(t, signIn, person, []string{oauthwire.ScopePerson}), oauthwire.SubjectTokenTypeAccessToken, "ada-signin")},
			"ACME LARK OPEN", oauthwire.ProjectScopeConsented, []string{"ACME", "LARK", "OPEN"}},
		{"the project's Legion daemon", login{newKey(t), exchangeForm(f.podTokenOf(t, daemonAccount, "daemon-uid"), oauthwire.SubjectTokenTypeKubernetes, "")},
			"", oauthwire.ProjectScopeNamed, []string{project}},
		{"a pod that the daemon registered", login{newKey(t), exchangeForm(f.podToken(t, "worker-uid", nil), oauthwire.SubjectTokenTypeKubernetes, "worker-1")},
			"", oauthwire.ProjectScopeNamed, []string{project}},
	} {
		t.Run(row.what, func(t *testing.T) {
			status, body := row.login.trade(t, f, row.asks)
			f.requireNames(t, status, body, row.scope, row.keeps, `{}`)
		})
	}
}
