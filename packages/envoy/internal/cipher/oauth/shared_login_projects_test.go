package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

const sharedRulePodAccount = "system:serviceaccount:example-people:example-session"

// sharedRulePods says that each pod of sharedRulePodAccount, which no entry lists, acts for ada.
type sharedRulePods struct{}

func (sharedRulePods) Rostered(_, subject string) bool { return subject == sharedRulePodAccount }

func (sharedRulePods) PersonOfPodForExchange(context.Context, string, identity.PodClaims) (string, identity.SandboxAssignment, error) {
	return person, identity.SandboxAssignment{}, nil
}

func sharedRuleEntries(id *identities) {
	id.accounts = []kubernetes.AccountEntry{{Account: account, Project: project, Person: person}}
	id.personPods = sharedRulePods{}
}

// newSharedRuleFixture is a broker and the Dispatch that it asks, which holds one public project, OPEN. ada, a
// full member, sees every project but HIDDEN. bob, a restricted member, sees LARK and OPEN.
func newSharedRuleFixture(t *testing.T) (*signInFixture, *holdDispatch) {
	t.Helper()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{
		project:  {Visibility: "private", Owner: otherPerson, Listed: []string{person}},
		"LARK":   {Visibility: "private", Owner: otherPerson, Listed: []string{person, servedBob}},
		"OPEN":   {Visibility: "public", Owner: otherPerson, Listed: []string{servedBob}},
		"HIDDEN": {Visibility: "private", Owner: otherPerson},
	}, person)
	d.standIn.SetMemberKind(servedBob, projectaccess.MemberRestricted)
	return newSignInFixtureWith(t, func(c *oauth.Config) {
		d.configure(c)
		c.DispatchSignIn = true
	}, sharedRuleEntries), d
}

// sharedRuleLogin is one login. A renewal is a second trade of the same login.
type sharedRuleLogin struct {
	key  *ecdsa.PrivateKey
	form url.Values
}

func (l sharedRuleLogin) trade(t *testing.T, f *signInFixture, asks string) (int, map[string]any) {
	t.Helper()
	return f.exchange(t, withProjects(l.form, asks), l.key)
}

func sharedRulePod(t *testing.T, f *signInFixture, session string) sharedRuleLogin {
	t.Helper()
	return sharedRuleLogin{newKey(t), exchangeForm(f.podTokenOf(t, sharedRulePodAccount, session), oauthwire.SubjectTokenTypeKubernetes, session)}
}

func sharedRuleMachine(t *testing.T, f *signInFixture, of, session string) sharedRuleLogin {
	t.Helper()
	key := newKey(t)
	return sharedRuleLogin{key, exchangeForm(f.devBoxToken(t, key, of), oauthwire.SubjectTokenTypeAccessToken, session)}
}

// requireSharedRuleToken requires a trade that answered a live token of scope for keeps alone, and an answer
// whose report members are exactly report. It answers what each introspection reads.
func requireSharedRuleToken(t *testing.T, f *signInFixture, status int, body map[string]any, scope string, keeps []string, report string) map[string]oauthwire.Introspection {
	t.Helper()
	token := accessTokenOf(t, status, body)
	alone, err := f.provider.IntrospectAs(t.Context(), token, testReader)
	if err != nil {
		t.Errorf("IntrospectAs: %v", err)
	}
	batch, err := f.provider.IntrospectBatch(t.Context(), []string{token}, testReader)
	if err != nil || len(batch) != 1 || batch[0].Err != nil {
		t.Fatalf("IntrospectBatch = %+v, %v; want one answer and no error", batch, err)
	}
	reads := map[string]oauthwire.Introspection{"IntrospectAs": alone, "IntrospectBatch": batch[0].Answer}
	for by, read := range reads {
		if !read.Active || read.ProjectScope != scope || !slices.Equal(read.Projects, keeps) || read.IssuedProjects != nil {
			t.Errorf("%s answers active %t, scope %q, projects %v, issued projects %v; want a live token of scope %q for %v with no issued list",
				by, read.Active, read.ProjectScope, read.Projects, read.IssuedProjects, scope, keeps)
		}
	}
	told := map[string]any{}
	for _, member := range []string{"issued_projects", "projects"} {
		if value, in := body[member]; in {
			told[member] = value
		}
	}
	if got, err := json.Marshal(told); err != nil || string(got) != report {
		t.Errorf("the trade's answer reports %s, want %s", got, report)
	}
	return reads
}

// requireSharedRuleRefusal answers the words of the refusal.
func requireSharedRuleRefusal(t *testing.T, f *signInFixture, login sharedRuleLogin, asks, code, says string) string {
	t.Helper()
	before := f.count(t, "oauth_access_tokens")
	status, body := login.trade(t, f, asks)
	expectTrade(t, "the trade", status, body, http.StatusBadRequest, code, says)
	expectNothingMinted(t, f.exchangeFixture, "the trade", before)
	description, _ := body["error_description"].(string)
	return description
}

// withoutTokenParts is read without the members that two tokens of one login do not share.
func withoutTokenParts(read oauthwire.Introspection) oauthwire.Introspection {
	read.ExpiresAt, read.ValidFor, read.Records = 0, nil, oauthwire.TokenRecords{}
	return read
}

func TestASharedLoginIsGivenNoProjectThatItNames(t *testing.T) {
	t.Parallel()
	f, _ := newSharedRuleFixture(t)
	for i, asks := range []struct{ what, names, scope, report string }{
		{"a public project", "OPEN", oauthwire.ProjectScopePerson, `{"issued_projects":["OPEN"],"projects":[]}`},
		{"public and private projects", "OPEN LARK ACME", oauthwire.ProjectScopePerson, `{"issued_projects":["ACME","LARK","OPEN"],"projects":[]}`},
		{"a project that its person cannot see", "HIDDEN", oauthwire.ProjectScopePerson, `{"issued_projects":["HIDDEN"],"projects":[]}`},
		{"public and private projects to read alone", "OPEN LARK ACME", oauthwire.ProjectScopeReadPerson, `{"issued_projects":["ACME","LARK","OPEN"],"projects":[]}`},
	} {
		for what, login := range map[string]sharedRuleLogin{
			"a shared pod":     sharedRulePod(t, f, fmt.Sprintf("shared-pod-%d", i)),
			"a shared machine": sharedRuleMachine(t, f, person, fmt.Sprintf("ada-devbox-%d", i)),
		} {
			if asks.scope == oauthwire.ProjectScopeReadPerson {
				login.form.Set("scope", oauthwire.ScopeRead)
			}
			for _, when := range []string{"at its first trade", "at its renewal"} {
				t.Run(fmt.Sprintf("%s names %s %s", what, asks.what, when), func(t *testing.T) {
					status, body := login.trade(t, f, asks.names)
					named := requireSharedRuleToken(t, f, status, body, asks.scope, nil, asks.report)
					// This trade comes second, so that the login's first trade is one that names projects.
					status, body = login.trade(t, f, "")
					plain := requireSharedRuleToken(t, f, status, body, asks.scope, nil, "{}")
					for by, read := range named {
						if got, want := withoutTokenParts(read), withoutTokenParts(plain[by]); !reflect.DeepEqual(got, want) {
							t.Errorf("%s answers %+v; want %+v, as for the token of the same login that names nothing", by, got, want)
						}
					}
				})
			}
		}
	}
	t.Run("a limited member's machine names a private project that its person sees", func(t *testing.T) {
		requireSharedRuleRefusal(t, f, sharedRuleMachine(t, f, servedBob, "bob-devbox"), "LARK", "invalid_request", "The token names the private project LARK")
	})
	t.Run("a limited member's machine names at its renewal a project that turned private", func(t *testing.T) {
		broker, d := newSharedRuleFixture(t)
		limited := sharedRuleMachine(t, broker, servedBob, "bob-devbox")
		status, body := limited.trade(t, broker, "OPEN")
		requireSharedRuleToken(t, broker, status, body, oauthwire.ProjectScopeNamed, []string{"OPEN"}, "{}")
		d.standIn.SetRow("OPEN", projectaccesstest.Row{Visibility: "private", Owner: otherPerson, Listed: []string{servedBob}})
		d.pastCache()
		requireSharedRuleRefusal(t, broker, limited, "OPEN", "invalid_request", "The token names the private project OPEN")
	})
}

func TestTheSharedLoginRuleLeavesOtherTradesAsTheyWere(t *testing.T) {
	t.Parallel()
	f, _ := newSharedRuleFixture(t)
	unchecked := newSignInFixtureWith(t, func(*oauth.Config) {}, sharedRuleEntries)
	for which, broker := range map[string]*signInFixture{"a broker that asks Dispatch": f, "a broker without Dispatch": unchecked} {
		for _, row := range []struct {
			what  string
			login sharedRuleLogin
			pod   bool
		}{
			{"a shared pod", sharedRulePod(t, broker, "shared-pod"), true},
			{"a shared machine", sharedRuleMachine(t, broker, person, "ada-devbox"), false},
		} {
			t.Run(row.what+" names nothing to "+which, func(t *testing.T) {
				status, body := row.login.trade(t, broker, "")
				for by, read := range requireSharedRuleToken(t, broker, status, body, oauthwire.ProjectScopePerson, nil, "{}") {
					caller, err := ciphertoken.SessionCaller(read)
					if err != nil || caller.Principal() != "person:"+person || read.PersonPod != row.pod {
						t.Errorf("Envoy reads the answer of %s as %+v, %v, with person_pod %t; want the principal person:%s and person_pod %t",
							by, caller, err, read.PersonPod, person, row.pod)
					}
				}
			})
		}
	}
	for what, login := range map[string]sharedRuleLogin{
		"a shared pod":     sharedRulePod(t, unchecked, "refused-pod"),
		"a shared machine": sharedRuleMachine(t, unchecked, person, "refused-devbox"),
	} {
		t.Run(what+" names a project to a broker without Dispatch", func(t *testing.T) {
			requireSharedRuleRefusal(t, unchecked, login, project, "invalid_request", "this broker checks no project against Dispatch")
		})
	}

	f.registers(t, account, "worker-pod", "worker-1")
	signInKey := newKey(t)
	sees := []string{project, "LARK", "OPEN"}
	for _, row := range []struct {
		what, asks, scope string
		login             sharedRuleLogin
		keeps             []string
	}{
		{"a worker's pod names its own project", project, oauthwire.ProjectScopeNamed,
			sharedRuleLogin{newKey(t), exchangeForm(f.podToken(t, "worker-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "worker-1")}, []string{project}},
		{"a sign-in by hand names what its person sees", "ACME LARK OPEN", oauthwire.ProjectScopePerson,
			sharedRuleLogin{newKey(t), signInForm(f.personToken(t, person, deviceAudience, true, signInDomain), f.machineToken(t, signInMachine, machineAudience, true), "ada-box-1")}, sees},
		{"a Dispatch sign-in names what its person sees", "ACME LARK OPEN", oauthwire.ProjectScopeConsented,
			sharedRuleLogin{signInKey, exchangeForm(f.signInToken(t, signInKey, person, []string{oauthwire.ScopePerson}), oauthwire.SubjectTokenTypeAccessToken, "ada-signin")}, sees},
		{"a limited member's machine names a public project", "OPEN", oauthwire.ProjectScopeNamed,
			sharedRuleMachine(t, f, servedBob, "bob-devbox"), []string{"OPEN"}},
	} {
		t.Run(row.what, func(t *testing.T) {
			status, body := row.login.trade(t, f, row.asks)
			requireSharedRuleToken(t, f, status, body, row.scope, row.keeps, "{}")
		})
	}
	t.Run("a worker's pod that nobody registered names its own project", func(t *testing.T) {
		stranger := sharedRuleLogin{newKey(t), exchangeForm(f.podToken(t, "unregistered-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "worker-2")}
		requireSharedRuleRefusal(t, f, stranger, project, "invalid_grant", oauthwire.PodSessionNotRegistered)
	})
	t.Run("a limited member's machine names a private project that its person cannot see, then one that does not exist", func(t *testing.T) {
		limited := sharedRuleMachine(t, f, servedBob, "bob-devbox-2")
		unseen := requireSharedRuleRefusal(t, f, limited, "HIDDEN", "invalid_request", "The token names a project its person cannot see: HIDDEN.")
		missing := requireSharedRuleRefusal(t, f, limited, "NOWHERE", "invalid_request", "The token names a project its person cannot see: NOWHERE.")
		if missing != strings.ReplaceAll(unseen, "HIDDEN", "NOWHERE") {
			t.Errorf("the refusal of a private project reads %q, and of one that does not exist %q: the two must read alike", unseen, missing)
		}
	})
}

func TestALimitedLoginIsNotRenewedOnAnOlderAnswer(t *testing.T) {
	t.Parallel()
	const (
		private = "The token names the private project OPEN"
		unasked = "Dispatch could not be asked whether the token's person sees the projects it names"
	)
	for _, row := range []struct {
		what                  string
		turnsPrivate, silence bool
		status                int
		code, says            string
	}{
		{"nothing has changed", false, false, http.StatusOK, "", ""},
		{"its project has turned private", true, false, http.StatusBadRequest, "invalid_request", private},
		{"Dispatch does not answer", false, true, http.StatusServiceUnavailable, "temporarily_unavailable", unasked},
		{"its project has turned private and Dispatch does not answer", true, true, http.StatusServiceUnavailable, "temporarily_unavailable", unasked},
	} {
		t.Run(row.what, func(t *testing.T) {
			f, d := newSharedRuleFixture(t)
			renews, starts := sharedRuleMachine(t, f, servedBob, "bob-devbox"), sharedRuleMachine(t, f, servedBob, "bob-devbox-2")
			status, body := renews.trade(t, f, "OPEN")
			requireSharedRuleToken(t, f, status, body, oauthwire.ProjectScopeNamed, []string{"OPEN"}, "{}")
			if row.turnsPrivate {
				d.standIn.SetRow("OPEN", projectaccesstest.Row{Visibility: "private", Owner: otherPerson, Listed: []string{servedBob}})
			}
			d.standIn.SetProjectsDown(row.silence)
			// The clock is not moved ahead, so the broker still keeps what Dispatch answered for the trade above.
			for what, login := range map[string]sharedRuleLogin{
				"the renewal":                                   renews,
				"the first trade of the member's other machine": starts,
			} {
				before := f.count(t, "oauth_access_tokens")
				status, body = login.trade(t, f, "OPEN")
				expectTrade(t, what, status, body, row.status, row.code, row.says)
				if row.status != http.StatusOK {
					expectNothingMinted(t, f.exchangeFixture, what, before)
				}
			}
			d.standIn.SetProjectsDown(false)
			if row.turnsPrivate {
				requireSharedRuleRefusal(t, f, renews, "OPEN", "invalid_request", private)
				return
			}
			status, body = renews.trade(t, f, "OPEN")
			requireSharedRuleToken(t, f, status, body, oauthwire.ProjectScopeNamed, []string{"OPEN"}, "{}")
		})
	}
}

func TestALimitedMembersSharedPodIsRefusedWhateverItNames(t *testing.T) {
	t.Parallel()
	f, d := newSharedRuleFixture(t)
	d.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
	for i, asks := range []struct{ what, names, scope string }{
		{"nothing", "", ""},
		{"a public project", "OPEN", ""},
		{"a private project", "LARK", ""},
		{"a public project to read alone", "OPEN", oauthwire.ScopeRead},
	} {
		t.Run("it names "+asks.what, func(t *testing.T) {
			login := sharedRulePod(t, f, fmt.Sprintf("limited-pod-%d", i))
			if asks.scope != "" {
				login.form.Set("scope", asks.scope)
			}
			requireSharedRuleRefusal(t, f, login, asks.names, "invalid_request", "the pod acts for "+person+", a restricted member")
		})
	}
}

func TestASharedLoginThatAsksToReadStaysReadOnly(t *testing.T) {
	t.Parallel()
	f, _ := newSharedRuleFixture(t)
	for what, login := range map[string]sharedRuleLogin{
		"a shared pod":     sharedRulePod(t, f, "reading-pod"),
		"a shared machine": sharedRuleMachine(t, f, person, "reading-devbox"),
	} {
		t.Run(what, func(t *testing.T) {
			login.form.Set("scope", oauthwire.ScopeRead)
			status, body := login.trade(t, f, "OPEN LARK")
			for by, read := range requireSharedRuleToken(t, f, status, body, oauthwire.ProjectScopeReadPerson, nil, `{"issued_projects":["LARK","OPEN"],"projects":[]}`) {
				if want := oauthwire.ScopeRead + " " + oauthwire.ScopePerson; read.Scope != want {
					t.Errorf("%s answers the scope %q, want %q", by, read.Scope, want)
				}
				if caller, err := ciphertoken.SessionCaller(read); !errors.Is(err, ciphertoken.ErrNotASession) {
					t.Errorf("Envoy reads the answer of %s as %+v, %v; want no session, since a session may write", by, caller, err)
				}
			}
		})
	}
}
