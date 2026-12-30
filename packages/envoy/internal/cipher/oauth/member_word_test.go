package oauth_test

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	trade      func(t *testing.T, adjust func(*oauth.Config)) memberTrade
	rights     authorityRow
	member     string
	// kindsAsked and kindsUnasked are how many questions for a member kind Dispatch hears of a trade
	// that asks for the word and of one that does not.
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

// underAMachinesName is the trade of a fleet's machine under the session name of another machine, whose
// entry is holder, with the key that this other machine enrolled for the session.
func underAMachinesName(holder google.GoogleEntry) func(*testing.T, func(*oauth.Config)) memberTrade {
	return func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
		f := newSignInFixtureWith(t, adjust, listing(nil, nil, google.GoogleEntry{Account: signInMachine, Service: signInFleet}, holder))
		key, session := newKey(t), "machine-session"
		svc, err := enroll.New(&enroll.Service{Store: &store.Store{Pool: f.pool}, Lease: time.Hour, Sessions: f.store,
			Subjects: f.config.Registry, Policy: f.config.Registry.Policy()}, requests.PendingEnder{})
		if err != nil {
			t.Fatalf("enroll.New: %v", err)
		}
		subject := google.MachineSubject(google.Identity{Account: holder.Account}, thumbprint(t, key))
		cred := enroll.Credential{ID: uuid.MustParse(f.newCredential(t)), Service: &holder.Service, Subject: &subject, Host: "example-host"}
		if _, err := svc.Create(t.Context(), cred, enroll.Enrollment{
			Kind: "session", RuntimeID: "runtime-" + session, Thumbprint: thumbprint(t, key), SessionID: &session,
		}); err != nil {
			t.Fatalf("the machine %s enrols its session: %v", holder.Account, err)
		}
		if got, want := f.holderOf(t, session), google.Principal(holder.Account); got != want {
			t.Fatalf("the name %s is held by %q, want the machine that enrolled it, %q", session, got, want)
		}
		return memberTrade{exchangeFixture: f.exchangeFixture, narrowingTrade: narrowingTrade{form: f.boxTrade(t, signInMachine, session), key: key, session: session}}
	}
}

var memberRows = []memberRow{
	{name: "full", kind: projectaccess.MemberFull, trade: podOfPerson(outsider),
		rights: authorityRow{scope: "named", projects: oneProject, onBehalfOf: "person:" + outsider}, member: "full", kindsAsked: 1},
	{name: "none-on-a-workspace-domain", kind: projectaccess.MemberNone, trade: podOfPerson(person),
		rights: authorityRow{scope: "named", projects: oneProject, onBehalfOf: itsPerson}, member: "full", kindsAsked: 1},
	{name: "none-elsewhere", kind: projectaccess.MemberNone, trade: podOfPerson(outsider),
		rights: authorityRow{scope: "named", projects: oneProject, onBehalfOf: "person:" + outsider}, member: "limited", kindsAsked: 1},
	{name: "restricted-machine-login", kind: projectaccess.MemberRestricted, trade: func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
		f, key := newExchangeFixture(t, adjust), newKey(t)
		form := withProjects(exchangeForm(f.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), project)
		return memberTrade{exchangeFixture: f, narrowingTrade: narrowingTrade{form: form, key: key, session: "ada-devbox"}}
	}, rights: authorityRow{scope: "named", projects: oneProject, onBehalfOf: itsPerson}, member: "limited", kindsAsked: 2, kindsUnasked: 1},
	{name: "program", kind: projectaccess.MemberRestricted, trade: func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
		f := newExchangeFixture(t, adjust, listing([]kubernetes.AccountEntry{{Account: personlessAccount, Session: personlessSession}}, nil))
		return memberTrade{exchangeFixture: f, narrowingTrade: narrowingTrade{
			form: exchangeForm(f.podTokenOf(t, personlessAccount, "pod-uid-1"), oauthwire.SubjectTokenTypeKubernetes, ""), key: newKey(t), session: personlessSession}}
	}, rights: authorityRow{scope: "named", projects: noProjects, onBehalfOf: "service:" + personlessAccount}, member: "full"},
	{name: "persons-pod", kind: projectaccess.MemberFull, trade: func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
		f := newPersonPodFixture(t, adjust)
		return memberTrade{exchangeFixture: f.exchangeFixture, narrowingTrade: narrowingTrade{form: f.adasPodForm(t, "pod-uid-ada", agentSession), key: newKey(t), session: agentSession}}
	}, rights: authorityRow{scope: "person", projects: noProjects, owner: "theorem-session", onBehalfOf: itsPerson}, member: "full", kindsAsked: 2, kindsUnasked: 1},
	{name: "machine-under-a-persons-name", kind: projectaccess.MemberFull, trade: func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
		f, box := newSignInFixtureWith(t, adjust), newKey(t)
		f.enrolsBox(t, box, "box-session")
		return memberTrade{exchangeFixture: f.exchangeFixture, narrowingTrade: narrowingTrade{form: f.boxTrade(t, signInMachine, "box-session"), key: box, session: "box-session"}}
	}, rights: authorityRow{scope: "person", projects: noProjects, onBehalfOf: "service:" + signInFleet}},
	{name: "machine-under-the-name-of-a-persons-machine", kind: projectaccess.MemberRestricted, trade: underAMachinesName(google.GoogleEntry{
		Account: "example-ada-box@example-project.iam.gserviceaccount.com", Service: "example-ada-fleet", Project: project, Person: person,
	}), rights: authorityRow{scope: "person", projects: noProjects, onBehalfOf: "service:" + signInFleet}},
	{name: "machine-under-a-programs-name", kind: projectaccess.MemberRestricted, trade: underAMachinesName(google.GoogleEntry{
		Account: "example-other-fleet@example-project.iam.gserviceaccount.com", Service: "example-other-fleet",
	}), rights: authorityRow{scope: "person", projects: noProjects, onBehalfOf: "service:" + signInFleet}, member: "full"},
	{name: "actor", kind: projectaccess.MemberFull, trade: func(t *testing.T, adjust func(*oauth.Config)) memberTrade {
		f, key := pilotFixtureWith(t, adjust, nil), newKey(t)
		binding := registerPilot(t, f, key, 1)
		return memberTrade{exchangeFixture: f.exchangeFixture, renew: "/actor-bindings/" + binding.ID + "/renew", narrowingTrade: narrowingTrade{
			form: exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key: key, session: pilotSession}}
	}, rights: authorityRow{scope: "named", projects: oneProject, owner: pilotOwner, binding: "1", onBehalfOf: itsPerson}},
	{name: "no-dispatch", noDispatch: true, trade: podOfPerson(person),
		rights: authorityRow{scope: "named", projects: oneProject, onBehalfOf: itsPerson}},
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
		c.Exchange.WorkspaceDomains = []string{signInDomain}
		if !r.noDispatch {
			c.Exchange.Projects = access
		}
	})
	made.form.Set(oauthwire.FormPaths, "legacy native")
	access.questions()
	return made, access
}

func rightsText(row authorityRow, member string) string {
	text := row.text()
	if member == "" {
		return text
	}
	return strings.TrimSuffix(text, "}") + `,"member":"` + member + `"}`
}

func (f *fixture) requireRights(t *testing.T, key *ecdsa.PrivateKey, session string, answer []byte, want string) {
	t.Helper()
	if !bytes.Contains(answer, []byte(authorityMember+want)) {
		t.Errorf("the trade answered %s, want in it %s%s", answer, authorityMember, want)
	}
	token := tokenOfAClient(t, key, session, answer)
	introspected, err := f.provider.IntrospectAs(t.Context(), token.AccessToken, testReader)
	if err != nil || string(introspected.Authority) != want {
		t.Fatalf("the introspection answers the rights %s, %v, want the trade's, %s", introspected.Authority, err, want)
	}
	stated, err := token.Authority()
	if err != nil {
		t.Fatalf("the client refuses the rights of the trade: %v", err)
	}
	read, err := native.DecodeTokenAnswer(introspected.Authority)
	if err != nil {
		t.Fatalf("the auth service refuses the rights of the introspection: %v", err)
	}
	statedID, statedErr := stated.ContextID(session)
	readID, readErr := read.ContextID(session)
	if statedErr != nil || readErr != nil || statedID != readID {
		t.Errorf("the client computes the context %s, %v, and the auth service %s, %v, want one", statedID, statedErr, readID, readErr)
	}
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
			want := rightsText(row.rights, row.member)
			made.requireRights(t, made.key, made.session, made.tradeAnswer(t, made.narrowingTrade, ""), want)
			requireKindsAsked(t, access, row.kindsAsked)
			if made.renew != "" {
				renewed := made.answered(t, made.renew, nil, http.Header{"Dpop": {dpopProof(t, made.key, made.url+made.renew)}})
				made.requireRights(t, made.key, made.session, renewed, want)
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
			made.requireRights(t, made.key, made.session, answer, row.rights.text())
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

func TestAnUnreadKindRefusesOnlyTheClientThatAsks(t *testing.T) {
	t.Parallel()
	const session = "ada-box-1"
	today := authorityRow{scope: "person", projects: noProjects, onBehalfOf: itsPerson}
	asking := func(t *testing.T, f *signInFixture) url.Values {
		form := f.personTrade(t, session)
		form.Set(oauthwire.FormMember, "true")
		return form
	}
	for _, row := range []struct {
		name       string
		dispatch   func(*fakeAccess)
		status     int
		code, says string
	}{
		{"dispatch-down", func(a *fakeAccess) { a.down = true }, http.StatusServiceUnavailable, "temporarily_unavailable", "sees every public project; try again"},
		{"no-kind", func(a *fakeAccess) { a.kinds[person] = "" }, http.StatusServiceUnavailable, "temporarily_unavailable", "sees every public project; try again"},
		{"broker-refused", func(a *fakeAccess) { a.refused = true }, http.StatusInternalServerError, "server_error", "BROKER_PROJECT_ACCESS_TOKEN_FILE"},
		{"new-kind", func(a *fakeAccess) { a.kinds[person] = "guest" }, http.StatusInternalServerError, "server_error", "a member kind this broker does not know"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			access := newFakeAccess()
			row.dispatch(access)
			f, key := newSignInFixtureWith(t, func(c *oauth.Config) { c.Exchange.Projects = access }), newKey(t)
			status, body := f.exchange(t, asking(t, f), key)
			refusedSaying(t, status, body, row.status, row.code, row.says)
			if stored := f.count(t, "oauth_access_tokens"); stored != 0 {
				t.Errorf("the refused trade stored %d tokens, want none", stored)
			}
			silent := narrowingTrade{form: f.personTrade(t, session), key: key}
			f.requireRights(t, key, session, f.tradeAnswer(t, silent, ""), today.text())
		})
	}
	t.Run("a-kept-full", func(t *testing.T) {
		t.Parallel()
		dispatch := newHoldDispatch(t, nil, person)
		f, key := newSignInFixtureWith(t, dispatch.configure), newKey(t)
		full := rightsText(today, "full")
		f.requireRights(t, key, session, f.tradeAnswer(t, narrowingTrade{form: asking(t, f), key: key}, ""), full)
		dispatch.standIn.SetDown(true)
		dispatch.pastCache()
		f.requireRights(t, key, session, f.tradeAnswer(t, narrowingTrade{form: asking(t, f), key: key}, ""), full)
		dispatch.ahead.Add(int64(projectaccess.KeptAnswerTTL))
		status, body := f.exchange(t, asking(t, f), key)
		refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "sees every public project; try again")
	})
}

func TestAMalformedAskIsRefused(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	f := newSignInFixtureWith(t, func(c *oauth.Config) { c.Exchange.Projects = access }, listing(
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
