package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logtest"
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
		project: privateFor(person), "LARK": privateFor(person, servedBob), "HIDDEN": privateFor(), "OPEN": publicFor(servedBob), "PARK": publicFor(),
	}, person)
	d.standIn.SetMemberKind(servedBob, projectaccess.MemberRestricted)
	f := newSignInFixtureWith(t, func(c *oauth.Config) {
		d.configure(c)
		c.DispatchSignIn = true
	}, func(id *identities) {
		id.accounts = []kubernetes.AccountEntry{
			{Account: daemonAccount, Project: project, Person: person, Session: daemonSession},
			{Account: account, Project: project, Person: person},
		}
		id.personPods = rosteredAccounts{personsPodAccount, daemonAccount, account}
	})
	return f, d.keepsIn(f.fixture)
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

func TestALoginThatAMachineGetsByItselfNamesPublicProjectsAlone(t *testing.T) {
	t.Parallel()
	f, _ := newLoginsFixture(t)
	for i, asks := range []struct {
		what, projects, scope string
		keeps                 []string
		told                  string
	}{
		{"a private project that its person sees", project, "", nil, `{"issued_projects":["ACME"],"projects":[]}`},
		{"a public project", "OPEN", "", []string{"OPEN"}, `{"issued_projects":["OPEN"],"projects":["OPEN"]}`},
		{"public and private projects", "PARK LARK ACME OPEN", "", []string{"OPEN", "PARK"}, `{"issued_projects":["ACME","LARK","OPEN","PARK"],"projects":["OPEN","PARK"]}`},
		{"a project that its person cannot see", "HIDDEN", "", nil, `{"issued_projects":["HIDDEN"],"projects":[]}`},
		{"a project that Dispatch does not have beside a public one", "NOWHERE OPEN", "", []string{"OPEN"}, `{"issued_projects":["NOWHERE","OPEN"],"projects":["OPEN"]}`},
		{"public and private projects to read alone", "ACME OPEN", oauthwire.ScopeRead, []string{"OPEN"}, `{"issued_projects":["ACME","OPEN"],"projects":["OPEN"]}`},
		{"no project", "", "", nil, `{}`},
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
					answer := f.requireNames(t, status, body, scope, asks.keeps, asks.told)
					authority, _ := body["authority"].(map[string]any)
					named, listed := authority["projects"].([]any)
					if !listed || !slices.EqualFunc(named, asks.keeps, func(got any, want string) bool { return got == want }) {
						t.Errorf("the answer's authority is %v, want one for the projects %v", authority, asks.keeps)
					}
					if asks.scope != "" {
						return
					}
					caller, err := ciphertoken.SessionCaller(answer)
					if err != nil || caller.Principal() != "person:"+person || !slices.Equal(caller.NamedProjects(), asks.keeps) || len(caller.RefusedProjects()) != 0 {
						t.Errorf("a service reads the token as %+v (%v), want person:%s with the projects %v named and none lost", caller, err, person, asks.keeps)
					}
				})
			}
		}
	}
}

func TestAnAutomaticLoginLosesAProjectThatTurnsPrivate(t *testing.T) {
	t.Parallel()
	f, d := newLoginsFixture(t)
	logins, tokens := f.automaticLogins(t, "turned"), map[string]string{}
	for what, l := range logins {
		status, body := l.trade(t, f, "OPEN PARK")
		f.requireNames(t, status, body, oauthwire.ProjectScopePerson, []string{"OPEN", "PARK"}, `{"issued_projects":["OPEN","PARK"],"projects":["OPEN","PARK"]}`)
		tokens[what] = accessTokenOf(t, status, body)
	}
	d.standIn.SetRow("OPEN", privateFor(person))
	f.loses(t, wire.AccessLoss{Project: "OPEN"})
	for what, l := range logins {
		t.Run(what, func(t *testing.T) {
			if f.introspectedAs(t, tokens[what]).Active {
				t.Error("the token from before the switch is still good, want it ended")
			}
			status, body := l.trade(t, f, "OPEN PARK")
			f.requireNames(t, status, body, oauthwire.ProjectScopePerson, []string{"PARK"}, `{"issued_projects":["OPEN","PARK"],"projects":["PARK"]}`)
		})
	}
}

func TestAnAutomaticLoginLosesAPublicProjectOnceItsPersonIsLimited(t *testing.T) {
	t.Parallel()
	f, d := newLoginsFixture(t)
	logins := f.automaticLogins(t, "limited")
	for what, l := range logins {
		status, body := l.trade(t, f, "OPEN PARK")
		expectTrade(t, what+" of a full member", status, body, http.StatusOK, "", "")
	}
	d.standIn.SetRow("PARK", publicFor(person))
	d.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
	for what, l := range logins {
		t.Run(what, func(t *testing.T) {
			status, body := l.trade(t, f, "OPEN PARK")
			f.requireNames(t, status, body, oauthwire.ProjectScopePerson, []string{"PARK"}, `{"issued_projects":["OPEN","PARK"],"projects":["PARK"]}`)
		})
	}
}

//nolint:paralleltest // logtest.SetDefault
func TestAnAutomaticLoginGoesOnWithoutAProjectThatDispatchDoesNotAnswerAbout(t *testing.T) {
	f, d := newLoginsFixture(t)
	logins := f.automaticLogins(t, "silent")
	for what, l := range logins {
		status, body := l.trade(t, f, "OPEN PARK")
		f.requireNames(t, status, body, oauthwire.ProjectScopePerson, []string{"OPEN", "PARK"}, `{"issued_projects":["OPEN","PARK"],"projects":["OPEN","PARK"]}`)
		status, body = l.trade(t, f, "ACME")
		expectTrade(t, what+" for a private project", status, body, http.StatusOK, "", "")
	}
	awaitKept(t, d)
	for _, silence := range []struct {
		what  string
		falls func(t *testing.T)
		keeps []string
		told  string
	}{
		{"Dispatch answers about no project, and the broker remembers each answer", func(t *testing.T) {
			d.standIn.SetProjectsDown(true)
			t.Cleanup(func() { d.standIn.SetProjectsDown(false) })
		}, nil, `{"issued_projects":["ACME","OPEN","PARK"],"projects":[]}`},
		{"Dispatch answers about no project, and the broker has kept each answer", func(t *testing.T) {
			d.pastCache()
			d.standIn.SetProjectsDown(true)
			t.Cleanup(func() { d.standIn.SetProjectsDown(false) })
		}, nil, `{"issued_projects":["ACME","OPEN","PARK"],"projects":[]}`},
		{"Dispatch answers about one project and never about the one before it", func(t *testing.T) {
			hangs := make(chan struct{})
			d.standIn.WhileOnItsWay("OPEN", func() { <-hangs })
			t.Cleanup(func() { close(hangs) })
		}, []string{"PARK"}, `{"issued_projects":["ACME","OPEN","PARK"],"projects":["PARK"]}`},
	} {
		for what, l := range logins {
			t.Run(what+" while "+silence.what, func(t *testing.T) {
				logs := &logtest.Buffer{}
				logtest.SetDefault(t, slog.NewJSONHandler(logs, nil))
				silence.falls(t)
				status, body := l.trade(t, f, "ACME OPEN PARK")
				f.requireNames(t, status, body, oauthwire.ProjectScopePerson, silence.keeps, silence.told)
				var warned []map[string]any
				for _, line := range logtest.JSONLines(t, logs.String()) {
					if line["level"] == "WARN" && strings.Contains(fmt.Sprint(line["msg"]), "automatic login") {
						warned = append(warned, line)
					}
				}
				if len(warned) != 1 || warned[0]["session"] != l.form.Get(oauthwire.FormSession) || warned[0]["person"] != person || !strings.Contains(fmt.Sprint(warned[0]["error"]), "/projects/OPEN/") {
					t.Errorf("the trade warns %v, want one warning with its session, its person and the question about OPEN", warned)
				}
			})
		}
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
