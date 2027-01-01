package oauth_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	cipherstore "github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	lostWhileDecided = "Access to a project was lost while this request was decided"

	lostSession = "example-lost-session"
)

// keepsIn has d keep its answers in f's own database, where a loss that f is told of finds them.
func (d *holdDispatch) keepsIn(f *fixture) *holdDispatch {
	d.access.Keep(&cipherstore.Store{Pool: f.pool}, nil, nil)
	return d
}

// restarted is d as a broker sees it that has just started and reaches it through client at url: it
// remembers no answer of its own.
func (d *holdDispatch) restarted(url string, client *http.Client) *holdDispatch {
	again := &holdDispatch{standIn: d.standIn, account: d.account, access: projectaccess.New(url, d.account, client), store: d.store}
	again.access.UseClock(again.now)
	again.gate = hold.New(hold.Config{Access: again.access, Now: again.now})
	return again
}

func (d *holdDispatch) askedAboutPeople() int { return d.standIn.Calls() - d.standIn.ProjectCalls() }

func awaitKept(t *testing.T, d *holdDispatch) {
	t.Helper()
	if err := d.access.AwaitKept(testwait.Context(t)); err != nil {
		t.Fatalf("wait until Dispatch's answers are kept: %v", err)
	}
}

func lossOf(loss wire.AccessLoss) []wire.AccessLoss {
	loss.ID, loss.RecordedAt = uuid.NewString(), time.Now()
	return []wire.AccessLoss{loss}
}

func (f *fixture) loses(t *testing.T, loss wire.AccessLoss) {
	t.Helper()
	if err := f.provider.EndLost(t.Context(), lossOf(loss)); err != nil {
		t.Fatalf("EndLost(%+v): %v", loss, err)
	}
}

func (f *fixture) expectNoGoodToken(t *testing.T, session string) {
	t.Helper()
	var good int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_access_tokens where active and request #>> '{session,extra,session}' = $1`, session).Scan(&good); err != nil {
		t.Fatalf("count the good tokens of %s: %v", session, err)
	}
	if good != 0 {
		t.Errorf("%s has %d good tokens, want none", session, good)
	}
}

func privateFor(people ...string) projectaccesstest.Row {
	return projectaccesstest.Row{Visibility: "private", Listed: people}
}

func (f *signInFixture) projectSignInForm(t *testing.T, session string) url.Values {
	t.Helper()
	form := signInForm(f.personToken(t, person, deviceAudience, true, signInDomain), f.machineToken(t, signInMachine, machineAudience, true), session)
	return withProjects(form, project)
}

// lateTrade is a trade whose person loses the project while Dispatch's answer about it is on its way.
// With limited they become a limited member then, and the broker remembers from before the trade that
// they are a full one.
type lateTrade struct {
	store   *oauthstore.Store
	person  string
	trade   func() (int, map[string]any)
	refused string
	limited bool
	// lives is the most that the token of a limited member may live, 0 for no such limit.
	lives time.Duration
}

func machineLoginTrade(t *testing.T, d *holdDispatch) lateTrade {
	f, key := newExchangeFixture(t, d.configure), newKey(t)
	d.keepsIn(f.fixture)
	token := f.devBoxToken(t, key, person)
	return lateTrade{store: f.store, person: person, trade: func() (int, map[string]any) { return f.machineTrade(t, token, project, key) }, refused: "invalid_request", lives: exchange.RestrictedLifetime}
}

func podEntryTrade(t *testing.T, d *holdDispatch) lateTrade {
	f := newExchangeFixture(t, d.configure)
	d.keepsIn(f.fixture)
	f.registers(t, account, "pod-uid-1", lostSession)
	form := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, lostSession)
	return lateTrade{store: f.store, person: person, trade: func() (int, map[string]any) { return f.exchange(t, form, newKey(t)) }, refused: "invalid_request"}
}

func limitedIn(prepare func(*testing.T, *holdDispatch) lateTrade) func(*testing.T, *holdDispatch) lateTrade {
	return func(t *testing.T, d *holdDispatch) lateTrade {
		late := prepare(t, d)
		late.limited = true
		return late
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAnswerFromBeforeTheLossGivesNothingBack(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*testing.T, *holdDispatch) lateTrade{
		"a machine login": machineLoginTrade,
		"a pod's entry":   podEntryTrade,
		"a pod's entry, once its person is limited": limitedIn(podEntryTrade),
		"a machine login whose approver is limited": limitedIn(machineLoginTrade),
		"a person's sign-in": func(t *testing.T, d *holdDispatch) lateTrade {
			f := newSignInFixtureWith(t, d.configure)
			d.keepsIn(f.fixture)
			return lateTrade{store: f.store, person: person, trade: func() (int, map[string]any) {
				return f.exchange(t, f.projectSignInForm(t, lostSession), newKey(t))
			}, refused: "invalid_request"}
		},
		"a delegation": func(t *testing.T, d *holdDispatch) lateTrade {
			rig := ciphertest.NewDelegationRig(t, ciphertest.WithDispatchAccess(d.standIn.URL, d.account, d.now))
			if rig.Response.Status != http.StatusOK {
				t.Fatalf("the delegation before the loss = %d %s, want 200", rig.Response.Status, rig.Response.Body)
			}
			return lateTrade{store: oauthstore.New(rig.Broker.Store.Pool), person: ciphertest.DelegationPerson, trade: func() (int, map[string]any) {
				answer := rig.Trade(t, rig.Subject.Session)
				var body map[string]any
				if err := json.Unmarshal(answer.Body, &body); err != nil {
					t.Fatalf("decode the delegation's answer %s: %v", answer.Body, err)
				}
				if code, coded := body["code"]; coded {
					body["error"] = code
				}
				return answer.Status, body
			}, refused: oauthwire.DelegationSubjectProjectUnseen}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			people := []string{person, ciphertest.DelegationPerson, ciphertest.DelegationDaemonPerson}
			d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(people...)}, people...)
			late := prepare(t, d)
			d.pastCache()
			loss, change := wire.AccessLoss{Person: late.person, Project: project}, func() { d.standIn.SetRow(project, privateFor()) }
			if late.limited {
				loss, change = wire.AccessLoss{Person: late.person, Limited: true}, func() { d.standIn.SetMemberKind(late.person, projectaccess.MemberRestricted) }
				if kind, err := d.access.MemberKind(t.Context(), late.person); err != nil || kind != projectaccess.MemberFull {
					t.Fatalf("Dispatch calls %s %q before the loss (%v), want %q", late.person, kind, err, projectaccess.MemberFull)
				}
			}

			asked := false
			d.standIn.WhileOnItsWay(project, func() {
				asked = true
				change()
				if err := late.store.EndLost(context.WithoutCancel(t.Context()), lossOf(loss)); err != nil {
					t.Errorf("EndLost while Dispatch's answer is on its way: %v", err)
				}
			})
			before := d.askedAboutPeople()
			status, body := late.trade()
			if !asked {
				t.Fatalf("the trade answered %d %v and asked Dispatch nothing about %s", status, body, project)
			}
			expectTrade(t, "the trade that the loss overtook", status, body, http.StatusServiceUnavailable, "temporarily_unavailable", lostWhileDecided)
			if !late.limited {
				status, body = late.trade()
				expectTrade(t, "the next trade", status, body, http.StatusBadRequest, late.refused, "")
				return
			}
			if questions := d.askedAboutPeople() - before; questions != 0 {
				t.Errorf("the trade that the loss overtook asked Dispatch %d times about its person, want none: the answer from before it is remembered", questions)
			}
			status, body = late.trade()
			expectTrade(t, "the limited member's next trade", status, body, http.StatusOK, "", "")
			if questions := d.askedAboutPeople() - before; questions != 1 {
				t.Errorf("after the note the next trade asked Dispatch %d times about its person, want 1: the remembered answer is from before the note", questions)
			}
			if late.lives > 0 && !t.Failed() {
				if lives := expiresIn(t, body); lives > late.lives {
					t.Errorf("the limited member's token lives %s, want at most %s", lives, late.lives)
				}
			}
		})
	}
}

// memberWordTrade is a trade that asks for the word member of a full member. Once the member is limited
// it says so, or it is refused in the words of refused.
type memberWordTrade struct {
	*fixture
	dispatch *holdDispatch
	trade    func() (int, map[string]any)
	refused  string
}

func (m memberWordTrade) knowsTheLimit(t *testing.T, what string) {
	t.Helper()
	if m.refused == "" {
		m.says(t, what, "limited")
		return
	}
	status, body := m.trade()
	expectTrade(t, what, status, body, http.StatusBadRequest, "invalid_request", m.refused)
}

func (m memberWordTrade) says(t *testing.T, what, word string) (token string) {
	t.Helper()
	status, body := m.trade()
	expectTrade(t, what, status, body, http.StatusOK, "", "")
	requireMember(t, body, word)
	token, _ = body["access_token"].(string)
	return token
}

// If this test fails because it is brittle, delete it.
func TestNoTokenAfterALossSaysThatItsPersonIsFull(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*testing.T) memberWordTrade{
		"a pod's entry where nothing asks for a hold first": func(t *testing.T) memberWordTrade {
			d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person)
			f := newExchangeFixture(t, func(c *oauth.Config) {
				c.Exchange.Projects, c.Exchange.Member = d.access, projectaccess.Members(d.access, []string{signInDomain})
			})
			f.registers(t, account, "pod-uid-1", lostSession)
			form := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, lostSession)
			form.Set(oauthwire.FormMember, "true")
			return memberWordTrade{fixture: f.fixture, dispatch: d, trade: func() (int, map[string]any) { return f.exchange(t, form, newKey(t)) }}
		},
		"a machine under the name that its person enrolled": func(t *testing.T) memberWordTrade {
			b := newBoxUnder(t, adasMachine)
			form := b.boxTrade(t, signInMachine, b.session)
			form.Set(oauthwire.FormMember, "true")
			return memberWordTrade{fixture: b.fixture, dispatch: b.dispatch, trade: func() (int, map[string]any) { return b.exchange(t, form, b.key) }}
		},
		"a machine under an old pane name": func(t *testing.T) memberWordTrade {
			b := newBoxUnder(t, adasMachine)
			for _, old := range []string{
				`insert into pane_session_registrars (session_name, machine) select session, principal from oauth_session_bindings where session = $1`,
				`update oauth_session_bindings set pane = true where session = $1`,
			} {
				if _, err := b.pool.Exec(t.Context(), old, b.session); err != nil {
					t.Fatal(err)
				}
			}
			broker := b.restarted(t, adasMachine)
			form := b.boxTrade(t, signInMachine, b.session)
			form.Set(oauthwire.FormMember, "true")
			return memberWordTrade{fixture: broker.fixture, dispatch: b.dispatch, trade: func() (int, map[string]any) { return broker.exchange(t, form, b.key) }}
		},
		"an attested pod that took over the name of an old session": func(t *testing.T) memberWordTrade {
			const oldAccount, pod, box = "system:serviceaccount:example-legacy:agent-session", "pod-uid-moved", "moved-box"
			d := newHoldDispatch(t, nil, person)
			f := newPersonPodFixture(t, func(c *oauth.Config) {
				c.Exchange.Projects, c.Exchange.Member = d.access, projectaccess.Members(d.access, []string{signInDomain})
				c.Exchange.SessionMoveLegacyAccount = oldAccount
			})
			if _, err := f.pool.Exec(t.Context(), `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() + interval '1 hour')`,
				agentSession, "account:"+oldAccount); err != nil {
				t.Fatal(err)
			}
			attested := time.Now().Add(-time.Hour)
			f.persons.SandboxAttestedAfter = map[string]time.Time{"engineering": attested}
			form, key := f.adasPodForm(t, pod, agentSession), newKey(t)
			f.api.ControlledBy("engineering", "pod-"+pod, box, "uid-of-"+box, attested.Add(time.Minute))
			f.api.RecordSession("engineering", box, agentSession)
			form.Set(oauthwire.FormMember, "true")
			return memberWordTrade{fixture: f.fixture, dispatch: d, trade: func() (int, map[string]any) { return f.exchange(t, form, key) },
				refused: "the pod acts for " + person + ", a restricted member"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := prepare(t)
			d := m.dispatch.keepsIn(m.fixture)
			token := m.says(t, "the trade of a full member", "full")
			d.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
			m.loses(t, wire.AccessLoss{Person: person, Limited: true})
			if m.introspectedAs(t, token).Active {
				t.Error("the token that calls its person full is still good after the loss")
			}
			m.knowsTheLimit(t, "the next trade, while the broker still remembers the answer from before the loss")
		})
		t.Run(name+" while its trade runs", func(t *testing.T) {
			t.Parallel()
			m := prepare(t)
			d := m.dispatch.keepsIn(m.fixture)
			d.pastCache()
			asked := false
			d.standIn.WhileOnItsWay(person, func() {
				asked = true
				d.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
				if err := m.store.EndLost(context.WithoutCancel(t.Context()), lossOf(wire.AccessLoss{Person: person, Limited: true})); err != nil {
					t.Errorf("EndLost while Dispatch's answer is on its way: %v", err)
				}
			})
			status, body := m.trade()
			if !asked {
				t.Fatalf("the trade answered %d %v and asked Dispatch nothing about %s", status, body, person)
			}
			expectTrade(t, "the trade that the loss overtook", status, body, http.StatusServiceUnavailable, "temporarily_unavailable", lostWhileDecided)
			m.knowsTheLimit(t, "the next trade")
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestALimitedMemberStaysOutAfterARestart(t *testing.T) {
	t.Parallel()
	answers := func(status int, body string) func(*testing.T, *holdDispatch) (string, *http.Client) {
		return func(_ *testing.T, d *holdDispatch) (string, *http.Client) {
			d.standIn.SetAnswer(status, body)
			return d.standIn.URL, nil
		}
	}
	for name, reach := range map[string]func(*testing.T, *holdDispatch) (string, *http.Client){
		"Dispatch is down": answers(http.StatusServiceUnavailable, ""),
		"the certificate is not trusted": func(t *testing.T, _ *holdDispatch) (string, *http.Client) {
			server := httptest.NewTLSServer(http.NotFoundHandler())
			t.Cleanup(server.Close)
			return server.URL, nil
		},
		"the name is not found": func(*testing.T, *holdDispatch) (string, *http.Client) {
			return "http://dispatch.example", &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, &net.DNSError{Err: "no such host", Name: "dispatch.example", IsNotFound: true}
			}}}
		},
		"the answer is a redirect": func(t *testing.T, d *holdDispatch) (string, *http.Client) {
			server := httptest.NewServer(http.RedirectHandler(d.standIn.URL, http.StatusTemporaryRedirect))
			t.Cleanup(server.Close)
			return server.URL, nil
		},
		"the answer is a 404 without a code": answers(http.StatusNotFound, ""),
		"the answer is a page":               answers(http.StatusOK, "<html>"),
		"the answer is empty":                answers(http.StatusOK, ""),
		"the answer is too long":             answers(http.StatusOK, strings.Repeat(" ", 1<<17)),
		"the answer has no kind":             answers(http.StatusOK, "{}"),
		"the answer has a kind that nobody knows": func(_ *testing.T, d *holdDispatch) (string, *http.Client) {
			d.standIn.SetMemberKind(person, "guest")
			return d.standIn.URL, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			staysOutAfterARestart(t, afterRestart{lose: func(f *signInFixture, d *holdDispatch) {
				f.loses(t, wire.AccessLoss{Person: person, Limited: true})
				d.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
			}, reach: reach, signIn: http.StatusOK})
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAPersonWhoseKeptKindCannotBeReadStaysOutAfterARestart(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]string{
		"a kind that nobody knows": `update person_member_kind set member_kind = 'guest'`,
		"no kind":                  `update person_member_kind set member_kind = null`,
		"a failed read":            `alter table person_member_kind rename member_kind to other_kind`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			staysOutAfterARestart(t, afterRestart{lose: func(f *signInFixture, _ *holdDispatch) {
				for _, statement := range []string{change, `update oauth_access_tokens set active = false where request #>> '{session,extra,person}' is not null`} {
					if _, err := f.pool.Exec(t.Context(), statement); err != nil {
						t.Fatal(err)
					}
				}
			}, reach: func(_ *testing.T, d *holdDispatch) (string, *http.Client) {
				d.standIn.SetDown(true)
				return d.standIn.URL, nil
			}, signIn: http.StatusServiceUnavailable})
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAKindThatNobodyKnowsRefusesWhomItIsKeptFor(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		first      string
		word       bool
		status     int
		code, says string
	}{
		"a full members own sign-in":                   {projectaccess.MemberFull, false, http.StatusInternalServerError, "server_error", "a member kind this broker does not know"},
		"a limited members sign-in that asks the word": {projectaccess.MemberRestricted, true, http.StatusServiceUnavailable, "temporarily_unavailable", "sees every public project; try again"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newHoldDispatch(t, nil, person)
			f := newSignInFixtureWith(t, d.configure)
			d.standIn.SetMemberKind(person, c.first)
			if kind, err := d.access.MemberKind(t.Context(), person); err != nil || kind != c.first {
				t.Fatalf("Dispatch calls %s %q (%v), want %q", person, kind, err, c.first)
			}
			awaitKept(t, d)
			d.standIn.SetMemberKind(person, "guest")
			d.pastCache()
			form := f.personTrade(t, "ada-box-1")
			if c.word {
				form.Set(oauthwire.FormMember, "true")
			}
			status, body := f.exchange(t, form, newKey(t))
			expectTrade(t, name+" once Dispatch answers a kind that nobody knows", status, body, c.status, c.code, c.says)
			expectNothingMinted(t, f.exchangeFixture, name, 0)
		})
	}
}

// afterRestart is what a person has lost while the broker was away, how the broker then reaches Dispatch,
// and what the person's own sign-in for no project is answered.
type afterRestart struct {
	lose   func(*signInFixture, *holdDispatch)
	reach  func(*testing.T, *holdDispatch) (string, *http.Client)
	signIn int
}

func staysOutAfterARestart(t *testing.T, after afterRestart) {
	t.Helper()
	d := newHoldDispatch(t, nil, person)
	f := newSignInFixtureWith(t, d.configure, listing([]kubernetes.AccountEntry{{Account: account, Person: person}}, nil,
		google.GoogleEntry{Account: signInMachine, Service: signInFleet}))
	d.keepsIn(f.fixture)
	key := newKey(t)
	machine := f.devBoxToken(t, key, person)
	f.registers(t, account, "pod-uid-1", lostSession)
	pod := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, lostSession)
	own := signInForm(f.personToken(t, person, deviceAudience, true, signInDomain), f.machineToken(t, signInMachine, machineAudience, true), "ada-box-1")
	trades := []struct {
		name, session string
		form          url.Values
		key           *ecdsa.PrivateKey
		status        int
		code          string
	}{
		{"a machine login", "ada-devbox", exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key, http.StatusServiceUnavailable, "temporarily_unavailable"},
		{"a pod's entry", lostSession, pod, newKey(t), http.StatusServiceUnavailable, "temporarily_unavailable"},
		{"the person's own sign-in", "ada-box-1", own, newKey(t), after.signIn, "temporarily_unavailable"},
	}
	for _, c := range trades {
		status, body := f.exchange(t, c.form, c.key)
		expectTrade(t, c.name+" of a full member", status, body, http.StatusOK, "", "")
	}
	awaitKept(t, d)

	after.lose(f, d)
	again := d.restarted(after.reach(t, d)).keepsIn(f.fixture)
	broker := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
		c.Exchange = f.config
		c.Exchange.MachineCredentials, c.Exchange.PersonSignIns = recordCredential, f.record
		again.configure(c)
	})
	for _, when := range []string{"at the first failure", "once Dispatch is down after it"} {
		for _, c := range trades {
			status, _, body := broker.post(t, "/token", c.form, c.key)
			expectTrade(t, c.name+" that names no project, of a person who can be limited, "+when, status, body, c.status, c.code, "")
			f.expectNoGoodToken(t, c.session)
		}
		d.standIn.SetDown(true)
		again.pastCache()
	}
}

func TestANotedHoldRefusesAndThenAcceptsATokenMintedBeforeTheNote(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		delayed bool
	}{
		{name: "a normal note"},
		{name: "a delayed note", delayed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			d := newHoldDispatch(t, nil, person)
			f := newPersonPodFixture(t, d.configure)
			d.keepsIn(f.fixture)
			standingStore := &cipherstore.Store{Pool: f.pool}
			token := f.exchanged(t, f.adasPodForm(t, "pod-uid-ada", agentSession), newKey(t))
			before := f.introspectedAs(t, token)
			if !before.Active || before.Held || before.Person != person || before.Session != agentSession || before.Records.Request == "" {
				t.Fatalf("before the note introspection = %+v, want an active, not-held token with a request ID for %s in %s", before, person, agentSession)
			}
			const storedToken = `select expires_at, active from oauth_access_tokens where request_id = $1`
			var expiry time.Time
			var active bool
			if err := f.pool.QueryRow(ctx, storedToken, before.Records.Request).Scan(&expiry, &active); err != nil || !active {
				t.Fatalf("token row before the note: active=%t, error=%v, want an active row", active, err)
			}
			grant := storetest.Grant(t, f.store, oauthstore.MintedGrant{
				Subject: person, Session: agentSession, Principal: "person:" + person,
				Claims: oauthwire.Claims{Person: person},
			})
			name := accesscount.Person(person)
			counts, err := accesscount.Read(ctx, f.pool, name)
			if err != nil {
				t.Fatalf("read the person's count before the note: %v", err)
			}
			awaitKept(t, d)

			note := lossOf(wire.AccessLoss{Person: person, Held: true})
			note[0].RecordedAt = note[0].RecordedAt.UTC().Truncate(time.Microsecond)
			wantHeldAt := note[0].RecordedAt
			if row.delayed {
				// Dispatch can date a not-held read after recording a hold if the read overlaps the hold transaction.
				d.pastCache()
				if answer := f.introspectedAs(t, token); !answer.Active || answer.Held {
					t.Fatalf("the token before the delayed note arrived is active=%t held=%t, want active and not held", answer.Active, answer.Held)
				}
				awaitKept(t, d)
			}
			standing, found, err := standingStore.PersonStanding(ctx, person)
			if err != nil || !found || standing.Held || standing.AsOf.IsZero() {
				t.Fatalf("standing before the hold note = %+v (found %t, %v), want a saved not-held answer", standing, found, err)
			}
			if row.delayed {
				if !standing.AsOf.After(note[0].RecordedAt) {
					t.Fatalf("saved answer at %v, want later than the delayed note recorded at %v", standing.AsOf, note[0].RecordedAt)
				}
				wantHeldAt = standing.AsOf
			} else if !note[0].RecordedAt.After(standing.AsOf) {
				t.Fatalf("normal note recorded at %v, want later than the saved answer at %v", note[0].RecordedAt, standing.AsOf)
			}
			d.standIn.SetHeld(person, true)
			if err := f.provider.EndLost(ctx, note); err != nil {
				t.Fatal(err)
			}
			if saved, found, err := standingStore.PersonStanding(ctx, person); err != nil || !found || !saved.Held || !saved.AsOf.Equal(wantHeldAt) {
				t.Errorf("standing after the hold note = %+v (found %t, %v), want a saved hold at %v", saved, found, err, wantHeldAt)
			}

			d.standIn.SetDown(true)
			again := d.restarted(d.standIn.URL, nil).keepsIn(f.fixture)
			replica := f.replicaWith(t, again.configure)
			asked := d.askedAboutPeople()
			held := replica.introspectedAs(t, token)
			if d.askedAboutPeople() <= asked {
				t.Error("the empty-cache broker did not ask Dispatch during the outage")
			}
			if held.Active && !held.Held {
				t.Errorf("the original token was accepted while Dispatch was down, want %s", oauthwire.MembershipHeld)
			}
			if !held.Active {
				t.Error("the original token was inactive while held, want it active and held")
			}
			var heldExpiry time.Time
			if err := f.pool.QueryRow(ctx, storedToken, before.Records.Request).Scan(&heldExpiry, &active); err != nil || !active || !heldExpiry.Equal(expiry) {
				t.Errorf("token row during the hold: expiry=%v, active=%t, error=%v, want expiry=%v and active", heldExpiry, active, err, expiry)
			}
			if ends, err := f.store.UnwrittenEnds(ctx); err != nil || len(ends) != 1 || ends[0].Loss != note[0].ID || len(ends[0].Tokens) != 1 || ends[0].Tokens[0] != before.Records.Request {
				t.Errorf("connection cuts = %+v, %v, want note %s to name token %s", ends, err, note[0].ID, before.Records.Request)
			}
			if _, err := f.store.ResultGrants().MintedByID(ctx, grant.ID); err != nil {
				t.Errorf("the hold did not retain the person's live grant: %v", err)
			}
			if raised, err := accesscount.Read(ctx, f.pool, name); err != nil || raised[name] != counts[name]+1 {
				t.Errorf("count after the hold note = %d, %v, want %d", raised[name], err, counts[name]+1)
			}

			d.standIn.SetHeld(person, false)
			d.standIn.SetDown(false)
			again.pastCache()
			asked = d.askedAboutPeople()
			old := replica.introspectedAs(t, token)
			if d.askedAboutPeople() <= asked {
				t.Error("checking the original token after Dispatch returned did not read the person's standing live")
			}
			awaitKept(t, again)
			if released, found, err := standingStore.PersonStanding(ctx, person); err != nil || !found || released.Held || !released.AsOf.After(wantHeldAt) {
				t.Errorf("standing after Dispatch answers not held = %+v (found %t, %v), want a not-held answer later than %v", released, found, err, wantHeldAt)
			}
			if !old.Active || old.Held || old.Person != person || old.Session != agentSession || old.Records.Request != before.Records.Request {
				t.Errorf("the original token after release = %+v, want the same active, not-held token for %s in %s", old, person, agentSession)
			}
		})
	}
}

func TestANoteWithoutTheHoldMarkEndsTheTokensItNames(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d := newHoldDispatch(t, nil, person)
	f := newPersonPodFixture(t, d.configure)
	d.keepsIn(f.fixture)
	standingStore := &cipherstore.Store{Pool: f.pool}
	token := f.exchanged(t, f.adasPodForm(t, "pod-uid-ada", agentSession), newKey(t))
	before := f.introspectedAs(t, token)
	if !before.Active || before.Held || before.Person != person || before.Records.Request == "" {
		t.Fatalf("before the unmarked note introspection = %+v, want an active, not-held token and its request ID", before)
	}
	awaitKept(t, d)
	saved, found, err := standingStore.PersonStanding(ctx, person)
	if err != nil || !found || saved.Held {
		t.Fatalf("standing before the unmarked note = %+v (found %t, %v), want a saved not-held answer", saved, found, err)
	}
	note := lossOf(wire.AccessLoss{Person: person})
	encoded, err := json.Marshal(note[0])
	if err != nil || bytes.Contains(encoded, []byte(`"held"`)) {
		t.Fatalf("the ordinary loss must omit held: %s, %v", encoded, err)
	}
	d.standIn.SetHeld(person, true)
	if err := f.provider.EndLost(ctx, note); err != nil {
		t.Fatal(err)
	}
	var active bool
	err = f.pool.QueryRow(ctx, `select active from oauth_access_tokens where request_id = $1`, before.Records.Request).Scan(&active)
	if err != nil || active {
		t.Errorf("token row after the unmarked note: active=%t, error=%v, want an inactive row", active, err)
	}
	if next, found, err := standingStore.PersonStanding(ctx, person); err != nil || !found || next.Held || !next.AsOf.Equal(saved.AsOf) {
		t.Errorf("standing after the unmarked note = %+v (found %t, %v), want the original not-held answer", next, found, err)
	}

	d.standIn.SetDown(true)
	again := d.restarted(d.standIn.URL, nil).keepsIn(f.fixture)
	replica := f.replicaWith(t, again.configure)
	if got := replica.introspectedAs(t, token); got.Active {
		t.Errorf("the unmarked note left the original token active during the outage: %+v", got)
	}
	d.standIn.SetHeld(person, false)
	d.standIn.SetDown(false)
	again.pastCache()
	live, err := again.access.Person(projectaccess.Fresh(ctx), person)
	if err != nil || live.Held || !live.AsOf.After(note[0].RecordedAt) {
		t.Fatalf("Dispatch standing at release = %+v, %v, want a later not-held answer", live, err)
	}
	awaitKept(t, again)
	if got := replica.introspectedAs(t, token); got.Active {
		t.Errorf("the original token became active after the release of an unmarked note: %+v", got)
	}
}

func TestANoteOfAHoldKeepsThePersonHeldWhileDispatchCannotBeAsked(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, nil, person)
	f := newPersonPodFixture(t, d.configure)
	d.keepsIn(f.fixture)
	standingStore := &cipherstore.Store{Pool: f.pool}
	form := f.adasPodForm(t, "pod-uid-ada", agentSession)
	key := newKey(t)
	status, body := f.exchange(t, form, key)
	expectTrade(t, "the trade before the hold note", status, body, http.StatusOK, "", "")
	token := accessTokenOf(t, status, body)
	if before := f.introspectedAs(t, token); !before.Active || before.Held || before.Person != person || before.Session != agentSession {
		t.Fatal("the token before the hold note was not active, unheld, and bound to the expected person and session")
	}
	tokens := f.count(t, "oauth_access_tokens")
	awaitKept(t, d)
	standing, found, err := standingStore.PersonStanding(t.Context(), person)
	if err != nil || !found || standing.Held {
		t.Fatalf("standing before the hold note = %+v (found %t, %v), want a saved not-held answer", standing, found, err)
	}

	note := lossOf(wire.AccessLoss{Person: person, Held: true})
	note[0].RecordedAt = standing.AsOf.Add(-time.Second)
	if err := f.provider.EndLost(t.Context(), note); err != nil {
		t.Fatal(err)
	}
	heldStanding, found, err := standingStore.PersonStanding(t.Context(), person)
	if err != nil || !found || !heldStanding.Held || !heldStanding.AsOf.Equal(standing.AsOf) {
		t.Errorf("standing after the delayed hold note = %+v (found %t, %v), want a saved hold at the later time %v", heldStanding, found, err, standing.AsOf)
	}
	d.standIn.SetDown(true)
	again := d.restarted(d.standIn.URL, nil).keepsIn(f.fixture)
	replica := f.replicaWith(t, again.configure)
	for _, row := range []struct {
		name   string
		broker *exchangeFixture
	}{
		{"on the broker that kept the last answer", f.exchangeFixture},
		{"on a broker with an empty cache", replica},
	} {
		status, body := row.broker.exchange(t, form, key)
		expectTrade(t, "the trade "+row.name+" after the note and outage", status, body,
			http.StatusBadRequest, oauthwire.MembershipHeld, heldWords(person))
		if got := f.count(t, "oauth_access_tokens"); got != tokens {
			t.Errorf("the refused trade %s left %d stored tokens, want %d", row.name, got, tokens)
		}
	}
	if held := f.introspectedAs(t, token); !held.Active || !held.Held {
		t.Errorf("the existing token during the hold is active=%t held=%t, want active and held", held.Active, held.Held)
	}

	d.standIn.SetDown(false)
	d.pastCache()
	asked := d.askedAboutPeople()
	status, body = f.exchange(t, form, key)
	expectTrade(t, "the trade after Dispatch answers not held", status, body, http.StatusOK, "", "")
	if d.askedAboutPeople() <= asked {
		t.Error("the trade after Dispatch returned did not read the person's standing live")
	}
	awaitKept(t, d)
	released, found, err := standingStore.PersonStanding(t.Context(), person)
	if err != nil || !found || released.Held || !released.AsOf.After(heldStanding.AsOf) {
		t.Errorf("standing after Dispatch answers not held = %+v (found %t, %v), want a later not-held answer", released, found, err)
	}
	if old := f.introspectedAs(t, token); !old.Active || old.Held || old.Person != person || old.Session != agentSession {
		t.Errorf("the same token after release is active=%t held=%t, want active and unheld under its original person and session", old.Active, old.Held)
	}
}

// If this test fails because it is brittle, delete it.
func TestASignInWithAGoodTokenNeedsNoDispatch(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person)
	f := newSignInFixtureWith(t, d.configure)
	d.keepsIn(f.fixture)
	token := f.exchanged(t, f.projectSignInForm(t, lostSession), newKey(t))
	d.standIn.SetDown(true)
	d.pastCache()
	asked := d.standIn.ProjectCalls()
	if answer := f.introspected(t, token); !answer.Active || answer.Person != person {
		t.Errorf("the token of %s while Dispatch is away introspects %+v, want it good", person, answer)
	}
	if asked := d.standIn.ProjectCalls() - asked; asked != 0 {
		t.Errorf("the check of a token asked Dispatch about its projects %d times, want none", asked)
	}
}

// If this test fails because it is brittle, delete it.
func TestWithoutContactNoTokenNamesThePrivateProject(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person)
	f := newSignInFixtureWith(t, d.configure, listing([]kubernetes.AccountEntry{{Account: account, Project: project, Person: person}}, nil,
		google.GoogleEntry{Account: signInMachine, Service: signInFleet}))
	d.keepsIn(f.fixture)
	key := newKey(t)
	machine := f.devBoxToken(t, key, person)
	f.registers(t, account, "pod-uid-1", lostSession)
	pod := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, lostSession)
	trades := []struct {
		name  string
		trade func() (int, map[string]any)
	}{
		{"a machine login", func() (int, map[string]any) { return f.machineTrade(t, machine, project, key) }},
		{"a pod's entry", func() (int, map[string]any) { return f.exchange(t, pod, newKey(t)) }},
		{"a person's sign-in", func() (int, map[string]any) {
			return f.exchange(t, f.projectSignInForm(t, "ada-box-1"), newKey(t))
		}},
	}
	for _, c := range trades {
		status, body := c.trade()
		expectTrade(t, c.name+" while Dispatch answers", status, body, http.StatusOK, "", "")
	}
	awaitKept(t, d)
	d.standIn.SetDown(true)
	d.pastCache()
	before := f.count(t, "oauth_access_tokens")
	for _, c := range trades {
		status, body := c.trade()
		expectTrade(t, c.name+" for "+project+" while Dispatch is away", status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "")
		expectNothingMinted(t, f.exchangeFixture, c.name, before)
	}
}

type googleMachine struct{ token string }

func (m googleMachine) Token(context.Context) (string, string, error) {
	return m.token, oauthwire.SubjectTokenTypeGoogle, nil
}

func (googleMachine) Describe() string { return signInMachine }

// tokenTap keeps the last answer that passes with an access token, which the client does not show.
type tokenTap struct {
	mu     sync.Mutex
	answer map[string]any
}

func (tap *tokenTap) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	var answer map[string]any
	if json.Unmarshal(raw, &answer) == nil && answer["access_token"] != nil && strings.HasSuffix(r.URL.Path, cipherclient.TokenPath) {
		tap.mu.Lock()
		defer tap.mu.Unlock()
		tap.answer = answer
	}
	return resp, nil
}

func (tap *tokenTap) last() map[string]any {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	return tap.answer
}

// signedInBox is what the helper of a machine holds on which person is signed in at broker.
func (f *signInFixture) signedInBox(t *testing.T, broker *fixture) (*cipherclient.SignInAuthority, *tokenTap) {
	t.Helper()
	clientWord := "example-device-client-" + "word"
	f.googleIssuer.EnableDeviceFlow(f.googleKey, deviceAudience, clientWord)
	f.googleIssuer.SignInByDefault(map[string]any{"sub": "109" + person, "email": person, "email_verified": true, "hd": signInDomain})
	flow := &cipherclient.DeviceFlow{Issuer: f.googleIssuer.URL(), ClientID: deviceAudience, ClientSecret: clientWord}
	ctx := testwait.Context(t)
	authorization, err := flow.Start(ctx)
	if err != nil {
		t.Fatalf("start %s's sign-in: %v", person, err)
	}
	if err := f.googleIssuer.ApproveDeviceCode(authorization.UserCode); err != nil {
		t.Fatalf("%s types the code in: %v", person, err)
	}
	signedIn, err := flow.Wait(ctx, authorization)
	if err != nil {
		t.Fatalf("wait for %s's sign-in: %v", person, err)
	}
	key := newKey(t)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	signIns := cipherclient.SignInStore{Dir: filepath.Join(t.TempDir(), "signins")}
	if err := signIns.Write(cipherclient.SignInRecord{
		Person: person, Issuer: flow.Issuer, ClientID: flow.ClientID, RefreshToken: signedIn.RefreshToken,
		BoxKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), Thumbprint: thumbprint(t, key), SignedInAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("keep the sign-in: %v", err)
	}
	tap := &tokenTap{}
	return &cipherclient.SignInAuthority{
		Store: signIns, Machine: googleMachine{f.machineToken(t, signInMachine, machineAudience, true)}, Flow: flow,
		BrokerURL: cipheraddr.New(broker.url), HTTP: &http.Client{Transport: tap},
	}, tap
}

// If this test fails because it is brittle, delete it.
func TestALimitedMembersOwnSignInGivesNoToken(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		limited, away bool
		kept          bool
	}{
		{"a limited member, while Dispatch answers", true, false, false},
		{"a member who became limited, while Dispatch is away", true, true, true},
		{"a full member, while Dispatch is away", false, true, true},
		{"a member of whom nothing is kept, while Dispatch is away", false, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person)
			f := newSignInFixture(t)
			d.keepsIn(f.fixture)
			enrollments, err := enroll.New(&enroll.Service{
				Store: &cipherstore.Store{Pool: f.pool}, Lease: time.Hour,
				Subjects: f.config.Registry, Policy: f.config.Registry.Policy(), Projects: d.access,
			}, requests.PendingEnder{})
			if err != nil {
				t.Fatalf("enroll.New: %v", err)
			}
			broker := newFixtureOn(t, f.dsn, func(cfg *oauth.Config) {
				cfg.Exchange = f.config
				cfg.Exchange.MachineCredentials, cfg.Exchange.PersonSignIns = enrollments.MachineCredentials(), enrollments.PersonSignIns(true)
				d.configure(cfg)
			})
			if c.kept {
				if _, err := d.access.MemberKind(t.Context(), person); err != nil {
					t.Fatalf("ask Dispatch about %s: %v", person, err)
				}
				awaitKept(t, d)
			}
			if c.limited {
				d.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
			}
			if c.limited && c.away {
				f.loses(t, wire.AccessLoss{Person: person, Limited: true})
			}
			d.standIn.SetDown(c.away)
			d.pastCache()

			box, tap := f.signedInBox(t, broker)
			authority, err := box.Current(testwait.Context(t))
			if err != nil || authority == nil {
				t.Fatalf("the sign-in's authority on this machine = %+v, %v; want the launcher credential of the trade", authority, err)
			}
			traded := tap.last()
			token, _ := traded["access_token"].(string)
			if token == "" {
				t.Fatal("the trade of the sign-in answered no token")
			}
			required, said := traded[oauthwire.ExtraProjectsRequired]
			if said != c.limited || said && required != true {
				t.Errorf("the answer of the sign-in says %s: %v (there: %t), want it true for a limited member and absent for any other", oauthwire.ExtraProjectsRequired, required, said)
			}
			if answer := broker.introspectedAs(t, token); answer.Active == c.limited {
				t.Errorf("the token of the sign-in introspects active %t, want %t", answer.Active, !c.limited)
			}
			if left := storetest.EndedRights(t, f.pool); len(left) != 0 {
				t.Errorf("the sign-in leaves the ended rights %q, want none: its token never had a connection", left)
			}

			d.standIn.SetDown(false)
			d.pastCache()
			credential, err := enrollments.CredentialForKey(t.Context(), authority.CredentialID, thumbprint(t, authority.Key))
			if err != nil {
				t.Fatalf("the launcher credential of the sign-in: %v", err)
			}
			login := person
			enrolled, err := enrollments.Create(t.Context(), credential, enroll.Enrollment{
				Kind: "session", RuntimeID: "session-" + uuid.NewString(), Operator: &login, Thumbprint: thumbprint(t, newKey(t)), Projects: []string{project},
			})
			if err != nil {
				t.Fatalf("enroll a session that names %s under the sign-in: %v", project, err)
			}
			if _, err := enrollments.Renew(t.Context(), enrolled.ID.String(), ""); err != nil {
				t.Errorf("renew that session's enrollment: %v", err)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestALimitedMembersSignInForNoProjectGetsNoReadTokenAndNoPlaceholder(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, nil, person)
	f := newSignInFixtureWith(t, func(c *oauth.Config) {
		d.configure(c)
		c.Approve = approveSettings()
	})
	d.keepsIn(f.fixture)
	box, holder := newKey(t), newKey(t)
	f.exchanged(t, f.personTrade(t, lostSession), box)
	trades := map[string]func() (int, map[string]any){
		"a read token": func() (int, map[string]any) {
			form := f.personTrade(t, lostSession)
			form.Set("scope", oauthwire.ScopeRead)
			return f.postWithHeaders(t, form, http.Header{
				"DPoP": {dpopProof(t, box, f.url+"/token")}, oauthwire.HeaderDPoPHolder: {dpopProof(t, holder, f.url+"/token")},
			})
		},
		"an approve placeholder": func() (int, map[string]any) { return f.exchange(t, f.placeholderForm(t, lostSession), box) },
	}
	for name, trade := range trades {
		status, body := trade()
		expectTrade(t, "a full member's trade for "+name, status, body, http.StatusOK, "", "")
	}
	d.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
	d.pastCache()
	for name, trade := range trades {
		status, body := trade()
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "The sign-in names no project, and its person "+person+" is a restricted member")
		if body["proxy"] != nil {
			t.Errorf("the refused trade for %s answered %v, want no proxy", name, body)
		}
	}
}

func (f *fixture) introspectedAs(t *testing.T, token string) oauthwire.Introspection {
	t.Helper()
	answer, err := f.provider.IntrospectAs(t.Context(), token, testReader)
	if err != nil {
		t.Fatalf("Introspect: %v", err)
	}
	return answer
}
