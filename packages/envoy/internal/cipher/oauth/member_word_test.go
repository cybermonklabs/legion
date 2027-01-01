package oauth_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/logtest"
)

const outsider = "eve@" + otherPersonDomain

type memberTrade struct {
	*exchangeFixture
	narrowingTrade
	renew string
}

type memberRow struct {
	name       string
	kind       string
	noDispatch bool
	noDomain   bool
	trade      func(t *testing.T, adjust func(*oauth.Config)) memberTrade
	rights     authorityRow
	member     string
	noWord     string

	kindsAsked, kindsUnasked int
}

func podOfPerson(person string) func(*testing.T, func(*oauth.Config)) memberTrade {
	return func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
		f := newExchangeFixture(t, adjust, listing([]kubernetes.AccountEntry{{Account: account, Project: project, Person: person}}, nil))
		f.registers(t, account, "pod-uid-1", "worker-1")
		return memberTrade{exchangeFixture: f, narrowingTrade: narrowingTrade{
			form: exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "worker-1"), key: newKey(t), session: "worker-1"}}
	}
}

func underAMachinesName(holder google.GoogleEntry) func(*testing.T, func(*oauth.Config)) memberTrade {
	return func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
		f := newSignInFixtureWith(t, adjust, listing(nil, nil, google.GoogleEntry{Account: signInMachine, Service: signInFleet}, holder))
		key, session := newKey(t), "machine-session"
		f.machineEnrols(t, holder, key, session)
		return memberTrade{exchangeFixture: f.exchangeFixture, narrowingTrade: narrowingTrade{form: f.boxTrade(t, signInMachine, session), key: key, session: session}}
	}
}

func underAPersonsName(t *testing.T, adjust func(*oauth.Config)) memberTrade {
	f, box := newSignInFixtureWith(t, adjust), newKey(t)
	f.enrolsBox(t, box, "box-session")
	return memberTrade{exchangeFixture: f.exchangeFixture, narrowingTrade: narrowingTrade{form: f.boxTrade(t, signInMachine, "box-session"), key: box, session: "box-session"}}
}

func underTheNameOfAMachineThatIsListedNoMore(t *testing.T, adjust func(*oauth.Config)) memberTrade {
	own := google.GoogleEntry{Account: signInMachine, Service: signInFleet}
	f, key := newSignInFixtureWith(t, adjust, listing(nil, nil, own, adasMachine)), newKey(t)
	f.machineEnrols(t, adasMachine, key, "machine-session")
	later := f.replicaWith(t, func(c *oauth.Config) {
		c.Exchange.MachineCredentials, c.Exchange.PersonSignIns = recordCredential, f.record
		adjust(c)
	}, listing(nil, nil, own))
	return memberTrade{exchangeFixture: later, narrowingTrade: narrowingTrade{form: f.boxTrade(t, signInMachine, "machine-session"), key: key, session: "machine-session"}}
}

var memberRows = []memberRow{
	{name: "full", kind: projectaccess.MemberFull, trade: podOfPerson(outsider),
		rights: authorityRow{scope: "named", projects: oneProject, connects: true, onBehalfOf: "person:" + outsider, principal: "named:" + project + ":" + outsider}, member: "full", kindsAsked: 1},
	{name: "none-on-a-workspace-domain", kind: projectaccess.MemberNone, trade: podOfPerson(person),
		rights: authorityRow{scope: "named", projects: oneProject, connects: true, onBehalfOf: itsPerson, principal: namedPrincipal}, member: "full", kindsAsked: 1},
	{name: "none-elsewhere", kind: projectaccess.MemberNone, trade: podOfPerson(outsider),
		rights: authorityRow{scope: "named", projects: oneProject, connects: true, onBehalfOf: "person:" + outsider, principal: "named:" + project + ":" + outsider}, member: "limited", kindsAsked: 1},
	{name: "restricted-machine-login", kind: projectaccess.MemberRestricted, trade: func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
		f, key := newExchangeFixture(t, adjust), newKey(t)
		form := withProjects(exchangeForm(f.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), project)
		return memberTrade{exchangeFixture: f, narrowingTrade: narrowingTrade{form: form, key: key, session: "ada-devbox"}}
	}, rights: authorityRow{scope: "named", projects: oneProject, connects: true, onBehalfOf: itsPerson, principal: namedPrincipal}, member: "limited", kindsAsked: 2, kindsUnasked: 1},
	{name: "program", kind: projectaccess.MemberRestricted, trade: func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
		f := newExchangeFixture(t, adjust, listing([]kubernetes.AccountEntry{{Account: personlessAccount, Session: personlessSession}}, nil))
		return memberTrade{exchangeFixture: f, narrowingTrade: narrowingTrade{
			form: exchangeForm(f.podTokenOf(t, personlessAccount, "pod-uid-1"), oauthwire.SubjectTokenTypeKubernetes, ""), key: newKey(t), session: personlessSession}}
	}, rights: authorityRow{scope: "named", projects: noProjects, connects: true, onBehalfOf: "service:" + personlessAccount, principal: "service:" + personlessAccount}, member: "full"},
	{name: "persons-pod", kind: projectaccess.MemberFull, trade: func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
		f := newPersonPodFixture(t, adjust)
		return memberTrade{exchangeFixture: f.exchangeFixture, narrowingTrade: narrowingTrade{form: f.adasPodForm(t, "pod-uid-ada", agentSession), key: newKey(t), session: agentSession}}
	}, rights: authorityRow{scope: "person", projects: noProjects, owner: "theorem-session", connects: true, onBehalfOf: itsPerson, principal: itsPerson}, member: "full", kindsAsked: 2, kindsUnasked: 1},
	{name: "machine-under-a-persons-name", kind: projectaccess.MemberFull, trade: underAPersonsName,
		rights: authorityRow{scope: "person", projects: noProjects, connects: true, onBehalfOf: "service:" + signInFleet, principal: "service:" + signInFleet}, member: "full", kindsAsked: 1},
	{name: "machine-under-the-name-of-a-persons-machine", kind: projectaccess.MemberRestricted, trade: underAMachinesName(google.GoogleEntry{
		Account: "example-ada-box@example-project.iam.gserviceaccount.com", Service: "example-ada-fleet", Project: project, Person: person,
	}), rights: authorityRow{scope: "person", projects: noProjects, connects: true, onBehalfOf: "service:" + signInFleet, principal: "service:" + signInFleet}, member: "limited", kindsAsked: 1},
	{name: "machine-under-the-name-of-a-machine-that-is-listed-no-more", kind: projectaccess.MemberFull, trade: underTheNameOfAMachineThatIsListedNoMore,
		rights: authorityRow{scope: "person", projects: noProjects, connects: true, onBehalfOf: "service:" + signInFleet, principal: "service:" + signInFleet},
		noWord: "the name of the session belongs to a machine that no exchange entry lists, so nobody can tell whom it acts for"},
	{name: "machine-under-a-programs-name", kind: projectaccess.MemberRestricted, trade: underAMachinesName(google.GoogleEntry{
		Account: "example-other-fleet@example-project.iam.gserviceaccount.com", Service: "example-other-fleet",
	}), rights: authorityRow{scope: "person", projects: noProjects, connects: true, onBehalfOf: "service:" + signInFleet, principal: "service:" + signInFleet}, member: "full"},
	{name: "actor", kind: projectaccess.MemberFull, trade: func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
		f, key := pilotFixtureWith(t, adjust, nil), newKey(t)
		binding := registerPilot(t, f, key, 1)
		return memberTrade{exchangeFixture: f.exchangeFixture, renew: "/actor-bindings/" + binding.ID + "/renew", narrowingTrade: narrowingTrade{
			form: exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key: key, session: pilotSession}}
	}, rights: authorityRow{scope: "named", projects: oneProject, owner: pilotOwner, binding: "1", connects: true, onBehalfOf: itsPerson, principal: namedPrincipal},
		noWord: "it is an actor's token, whose renewal cannot ask for the word"},
	{name: "no-dispatch", noDispatch: true, trade: podOfPerson(person),
		rights: authorityRow{scope: "named", projects: oneProject, connects: true, onBehalfOf: itsPerson, principal: namedPrincipal}, member: "full"},
	{name: "no-dispatch-elsewhere", noDispatch: true, trade: podOfPerson(outsider),
		rights: authorityRow{scope: "named", projects: oneProject, connects: true, onBehalfOf: "person:" + outsider, principal: "named:" + project + ":" + outsider}, member: "limited"},
	{name: "no-dispatch-and-no-domain", noDispatch: true, noDomain: true, trade: podOfPerson(person),
		rights: authorityRow{scope: "named", projects: oneProject, connects: true, onBehalfOf: itsPerson, principal: namedPrincipal},
		noWord: "this broker has neither Dispatch to ask for the member kind of a person nor a Workspace domain to go by (BROKER_PROJECT_ACCESS_URL, BROKER_SIGNIN_DOMAIN)"},
}

func asks(access projectaccess.Access) func(*oauth.Config) {
	return func(c *oauth.Config) {
		c.Exchange.Projects, c.Exchange.Member = access, projectaccess.Members(access, []string{signInDomain})
	}
}

func (r memberRow) made(t *testing.T) (memberTrade, *fakeAccess) {
	t.Helper()
	access := newFakeAccess()
	access.sees[outsider] = []string{project}
	access.kinds[person], access.kinds[outsider] = r.kind, r.kind
	var paths pathQuestion
	paths.answers(sessionpath.Told{Path: sessionpath.Native}, nil)
	made := r.trade(t, func(c *oauth.Config) {
		paths.configure(c)
		switch {
		case !r.noDispatch:
			asks(access)(c)
		case !r.noDomain:
			c.Exchange.Member = projectaccess.Members(nil, []string{signInDomain})
		default:
			c.Exchange.Member = projectaccess.Members(nil, nil)
		}
	})
	made.form.Set(oauthwire.FormPaths, "legacy native")
	access.questions()
	return made, access
}

func requireKindsAsked(t *testing.T, access *fakeAccess, want int) {
	t.Helper()
	asked, kinds := access.questions(), 0
	for _, question := range asked {
		if strings.HasPrefix(question, "kind ") {
			kinds++
		}
	}
	if kinds != want {
		t.Errorf("Dispatch was asked %q, want %d questions for a member kind", asked, want)
	}
}

func TestTheRightsSayWhoIsLimited(t *testing.T) {
	t.Parallel()
	for _, row := range memberRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			made, access := row.made(t)
			made.form.Set(oauthwire.FormMember, "true")
			want := row.rights
			want.member = row.member
			made.requireOneAuthority(t, made.key, made.session, made.tradeAnswer(t, made.narrowingTrade, ""), want)
			requireKindsAsked(t, access, row.kindsAsked)
			if made.renew != "" {
				renewed := made.answered(t, made.renew, nil, http.Header{"Dpop": {dpopProof(t, made.key, made.url+made.renew)}})
				made.requireOneAuthority(t, made.key, made.session, renewed, want)
			}
		})
	}
}

func TestTheMemberWordUsesCommittedMachineListings(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, before string
		holder       google.GoogleEntry
		retained     bool
		after        any
	}{
		{"removed person's machine", "limited", adasMachine, false, nil},
		{"removed machine without a person", "full", google.GoogleEntry{Account: adasMachine.Account, Service: adasMachine.Service}, false, nil},
		{"retained person's machine", "limited", adasMachine, true, "limited"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b := newBoxUnder(t, row.holder)
			serving := map[string]string{signInMachine: signInFleet, row.holder.Account: row.holder.Service}
			next := map[string]string{signInMachine: signInFleet}
			if row.retained {
				next[row.holder.Account] = row.holder.Service
			}
			activate := machineSwitch(t, b.signInFixture, serving, next)
			b.dispatch.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
			trade := func() map[string]any {
				form := b.boxTrade(t, signInMachine, b.session)
				form.Set(oauthwire.FormMember, "true")
				status, body := b.exchange(t, form, b.key)
				accessTokenOf(t, status, body)
				return body
			}
			requireMember(t, trade(), row.before)
			activate()
			requireMember(t, trade(), row.after)
			b.requireHolder(t)
		})
	}
}

//nolint:paralleltest // logtest.SetDefault
func TestARequestThatGetsNoWordIsLoggedWithTheReason(t *testing.T) {
	const line = "broker: a token request asked for the word member and gets none, so its session counts as limited"
	for _, row := range memberRows {
		t.Run(row.name, func(t *testing.T) {
			made, _ := row.made(t)
			logs := &lockedBuffer{}
			logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
			made.tradeAnswer(t, made.narrowingTrade, "")
			if lines := logs.lines(line); len(lines) != 0 {
				t.Fatalf("a request that does not ask wrote %q, want no line", lines)
			}
			made.form.Set(oauthwire.FormMember, "true")
			made.tradeAnswer(t, made.narrowingTrade, "")
			lines, want := logs.lines(line), 0
			if row.member == "" {
				want = 1
			}
			if len(lines) != want {
				t.Fatalf("the request that asks wrote %q, want %d lines", lines, want)
			}
			if want == 1 && !strings.HasSuffix(lines[0], fmt.Sprintf("level=INFO msg=%q session=%s reason=%q", line, made.session, row.noWord)) {
				t.Errorf("the line is %q, want the session %s and the reason %q alone", lines[0], made.session, row.noWord)
			}
		})
	}
}

type rightsWithoutTheWord struct {
	Scope             string   `json:"scope"`
	ReadOnly          bool     `json:"read_only"`
	ApproveOnly       bool     `json:"approve_only"`
	Projects          []string `json:"projects"`
	Owner             string   `json:"owner"`
	BindingGeneration uint64   `json:"binding_generation"`
	OnBehalfOf        string   `json:"on_behalf_of"`
}

func TestAClientThatDoesNotAskGetsTodaysAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range memberRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			made, access := row.made(t)
			answer := made.tradeAnswer(t, made.narrowingTrade, "")
			made.requireOneAuthority(t, made.key, made.session, answer, row.rights)
			requireKindsAsked(t, access, row.kindsUnasked)
			var body map[string]json.RawMessage
			if err := json.Unmarshal(answer, &body); err != nil {
				t.Fatal(err)
			}
			older := json.NewDecoder(bytes.NewReader(body[oauthwire.ExtraAuthority]))
			older.DisallowUnknownFields()
			if err := older.Decode(new(rightsWithoutTheWord)); err != nil {
				t.Errorf("a reader that does not know the word refuses the rights %s: %v", body[oauthwire.ExtraAuthority], err)
			}
		})
	}
}

func dispatchAnswering(kind string) func(*testing.T) projectaccess.Access {
	return func(t *testing.T) projectaccess.Access {
		server := projectaccesstest.NewServer(t, nil, map[string]string{person: kind})
		return projectaccess.New(server.URL, server.Account, nil)
	}
}

func TestAnUnreadKindRefusesOnlyTheClientThatAsks(t *testing.T) {
	t.Parallel()
	const session = "ada-box-1"
	today := authorityRow{scope: "person", projects: noProjects, connects: true, onBehalfOf: itsPerson, principal: itsPerson}
	asking := func(t *testing.T, f *signInFixture) url.Values {
		form := f.personTrade(t, session)
		form.Set(oauthwire.FormMember, "true")
		return form
	}
	faked := func(change func(*fakeAccess)) func(*testing.T) projectaccess.Access {
		return func(*testing.T) projectaccess.Access {
			access := newFakeAccess()
			change(access)
			return access
		}
	}
	for _, row := range []struct {
		name       string
		dispatch   func(*testing.T) projectaccess.Access
		status     int
		code, says string
	}{
		{"dispatch-down", faked(func(a *fakeAccess) { a.down = true }), http.StatusServiceUnavailable, "temporarily_unavailable", "sees every public project; try again"},
		{"no-kind", dispatchAnswering(""), http.StatusInternalServerError, "server_error", "a member kind this broker does not know"},
		{"broker-refused", faked(func(a *fakeAccess) { a.refused = true }), http.StatusInternalServerError, "server_error", "BROKER_PROJECT_ACCESS_TOKEN_FILE"},
		{"new-kind", faked(func(a *fakeAccess) { a.kinds[person] = "guest" }), http.StatusInternalServerError, "server_error", "a member kind this broker does not know"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			access := row.dispatch(t)
			f, key := newSignInFixtureWith(t, asks(access)), newKey(t)
			status, body := f.exchange(t, asking(t, f), key)
			refusedSaying(t, status, body, row.status, row.code, row.says)
			if stored := f.count(t, "oauth_access_tokens"); stored != 0 {
				t.Errorf("the refused trade stored %d tokens, want none", stored)
			}
			silent := narrowingTrade{form: f.personTrade(t, session), key: key}
			f.requireOneAuthority(t, key, session, f.tradeAnswer(t, silent, ""), today)
		})
	}
	t.Run("the-holder-of-the-name", func(t *testing.T) {
		t.Parallel()
		dispatch := newHoldDispatch(t, nil)
		made := underAPersonsName(t, dispatch.configure)
		dispatch.standIn.SetDown(true)
		status, body := made.exchange(t, made.form, made.key)
		accessTokenOf(t, status, body)
		made.form.Set(oauthwire.FormMember, "true")
		status, body = made.exchange(t, made.form, made.key)
		refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "sees every public project; try again")
	})
	t.Run("a-kept-full", func(t *testing.T) {
		t.Parallel()
		dispatch := newHoldDispatch(t, nil, person)
		f, key := newSignInFixtureWith(t, dispatch.configure), newKey(t)
		full := today
		full.member = "full"
		f.requireOneAuthority(t, key, session, f.tradeAnswer(t, narrowingTrade{form: asking(t, f), key: key}, ""), full)
		dispatch.standIn.SetDown(true)
		dispatch.pastCache()
		f.requireOneAuthority(t, key, session, f.tradeAnswer(t, narrowingTrade{form: asking(t, f), key: key}, ""), full)
		dispatch.ahead.Add(int64(2 * time.Hour))
		f.requireOneAuthority(t, key, session, f.tradeAnswer(t, narrowingTrade{form: asking(t, f), key: key}, ""), full)
	})
}

func TestAPodAndAMachineLoginTradeTwoHoursIntoADispatchOutage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		member    string
		makeTrade func(*testing.T, func(*oauth.Config)) memberTrade
	}{
		{"pod-without-a-project", "full", func(t *testing.T, configure func(*oauth.Config)) memberTrade {
			f := newPersonPodFixture(t, configure)
			form := f.adasPodForm(t, "pod-uid-ada", agentSession)
			form.Set(oauthwire.FormMember, "true")
			return memberTrade{exchangeFixture: f.exchangeFixture, narrowingTrade: narrowingTrade{form: form, key: newKey(t)}}
		}},
		{"machine-login-without-a-project", "", func(t *testing.T, configure func(*oauth.Config)) memberTrade {
			f, key := newExchangeFixture(t, configure), newKey(t)
			form := exchangeForm(f.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox")
			return memberTrade{exchangeFixture: f, narrowingTrade: narrowingTrade{form: form, key: key}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dispatch := newHoldDispatch(t, nil, person)
			trade := row.makeTrade(t, dispatch.configure)
			trade.tradeAnswer(t, trade.narrowingTrade, "")
			if err := dispatch.access.AwaitKept(t.Context()); err != nil {
				t.Fatal(err)
			}
			dispatch.standIn.SetDown(true)
			dispatch.ahead.Add(int64(2 * time.Hour))
			status, body := trade.exchange(t, trade.form, trade.key)
			if status != http.StatusOK || body["access_token"] == nil {
				t.Fatalf("trade two hours into the Dispatch outage = %d %v; want a token from the last full answer", status, body["error"])
			}
			if row.member != "" {
				rights, _ := body[oauthwire.ExtraAuthority].(map[string]any)
				if got := rights["member"]; got != row.member {
					t.Errorf("the token's rights say member = %v; want %q", got, row.member)
				}
			}
		})
	}
}

//nolint:paralleltest // logtest.SetDefault
func TestNoRefusalForAnUnreadKindLogsThePerson(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	dispatches := []struct {
		name     string
		dispatch func(*testing.T) projectaccess.Access
		says     string
	}{
		{"no-answer", func(*testing.T) projectaccess.Access {
			return projectaccess.New(closed.URL, projectaccesstest.StaticAccount("token"), nil)
		}, "the broker could not ask Dispatch"},
		{"no-answer-and-no-kept-kind", func(t *testing.T) projectaccess.Access {
			dispatch := newHoldDispatch(t, nil)
			dispatch.standIn.SetDown(true)
			return dispatch.access
		}, "the broker could not ask Dispatch"},
		{"new-kind", dispatchAnswering("guest"), "Dispatch answered a member kind this broker does not know"},
	}
	for _, trade := range []struct {
		name string
		made func(*testing.T, func(*oauth.Config)) memberTrade
	}{
		{"the-word", func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
			f := newSignInFixtureWith(t, adjust)
			form := f.personTrade(t, "ada-box-1")
			form.Set(oauthwire.FormMember, "true")
			return memberTrade{exchangeFixture: f.exchangeFixture, narrowingTrade: narrowingTrade{form: form, key: newKey(t)}}
		}},
		{"machine-login", func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
			f, key := newExchangeFixture(t, adjust), newKey(t)
			return memberTrade{exchangeFixture: f, narrowingTrade: narrowingTrade{
				form: exchangeForm(f.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key: key}}
		}},
		{"persons-pod", func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
			f := newPersonPodFixture(t, adjust)
			return memberTrade{exchangeFixture: f.exchangeFixture, narrowingTrade: narrowingTrade{form: f.adasPodForm(t, "pod-uid-ada", agentSession), key: newKey(t)}}
		}},
	} {
		for _, row := range dispatches {
			t.Run(trade.name+"/"+row.name, func(t *testing.T) {
				access := row.dispatch(t)
				made := trade.made(t, asks(access))
				logs := &lockedBuffer{}
				logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
				status, body := made.exchange(t, made.form, made.key)
				if status < http.StatusInternalServerError || body["access_token"] != nil {
					t.Fatalf("the trade is answered %d %v, want a refusal of the broker's own", status, body["error"])
				}
				lines := logs.lines(oauthFailedLine)
				if len(lines) != 1 || !strings.Contains(lines[0], row.says) {
					t.Fatalf("the log holds %q, want one line of the refusal that says %q", lines, row.says)
				}
				for _, address := range []string{person, url.QueryEscape(person)} {
					if strings.Contains(lines[0], address) {
						t.Errorf("the line of the refusal names the person as %s: %s", address, lines[0])
					}
				}
			})
		}
	}
}

func TestAMalformedAskIsRefused(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	f := newSignInFixtureWith(t, asks(access), listing(
		[]kubernetes.AccountEntry{{Account: personlessAccount, Session: personlessSession}}, nil, google.GoogleEntry{Account: signInMachine, Service: signInFleet}))
	for who, form := range map[string]func(*testing.T) url.Values{
		"person": func(t *testing.T) url.Values { return f.personTrade(t, "ada-box-1") },
		"program": func(t *testing.T) url.Values {
			return exchangeForm(f.podTokenOf(t, personlessAccount, "pod-uid-1"), oauthwire.SubjectTokenTypeKubernetes, "")
		},
	} {
		for name, values := range map[string][]string{"empty": {""}, "false": {"false"}, "twice": {"true", "true"}, "beside-another": {"true", "false"}} {
			t.Run(who+"/"+name, func(t *testing.T) {
				malformed := form(t)
				malformed[oauthwire.FormMember] = values
				status, body := f.exchange(t, malformed, newKey(t))
				refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", oauthwire.FormMember+"=true exactly once")
				requireKindsAsked(t, access, 0)
			})
		}
	}
	if stored := f.count(t, "oauth_access_tokens"); stored != 0 {
		t.Errorf("the refused trades stored %d tokens, want none", stored)
	}
}
