package oauth_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natscallout"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/login/people/rights"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const authorityMember = `"` + oauthwire.ExtraAuthority + `":`

func (f *fixture) answered(t *testing.T, path string, form url.Values, headers http.Header) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.url+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(request.Header, headers)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("POST %s = %d %s, %v, want 200", path, response.StatusCode, body, err)
	}
	return body
}

func (f *fixture) tradeAnswer(t *testing.T, tr narrowingTrade, scope string) []byte {
	t.Helper()
	form, headers := maps.Clone(tr.form), http.Header{"Dpop": {dpopProof(t, tr.key, f.url+"/token")}}
	if scope != "" {
		form.Set("scope", scope)
		if tr.holder != nil {
			headers.Set(oauthwire.HeaderDPoPHolder, dpopProof(t, tr.holder, f.url+"/token"))
		}
	}
	return f.answered(t, "/token", form, headers)
}

func tokenOfAClient(t *testing.T, key *ecdsa.PrivateKey, session string, answer []byte) *cipherclient.Token {
	t.Helper()
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
	}))
	t.Cleanup(broker.Close)
	identity := filepath.Join(t.TempDir(), "identity")
	if err := os.WriteFile(identity, []byte("an-identity"), 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker.URL), Key: key, Session: session, Subject: cipherclient.NewProjectedToken(identity),
	})
	if err != nil {
		t.Fatal(err)
	}
	token, err := client.Token(t.Context())
	if err != nil {
		t.Fatalf("the client refused the broker's answer %s: %v", answer, err)
	}
	return token
}

func callerOfToken(t *testing.T, token string, answer oauthwire.Introspection) ciphertoken.Caller {
	t.Helper()
	broker, verifier := newDispatchVerifier(t, func(options *ciphertoken.Options) {
		options.ServesResults, options.ServesApproveOnly, options.ServesDelegation, options.ServesDeploys = true, true, true, true
	})
	broker.Says(token, answer)
	return liveCaller(t, verifier, token)
}

func (f *fixture) sendSubjectsGranted(t *testing.T, key *ecdsa.PrivateKey, token string) ([]string, error) {
	t.Helper()
	const nonce = "nonce-of-this-connection"
	proof, err := cipherclient.ConnectionProof(key, token, nonce)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := natscallout.Decide(t.Context(), natscallout.Deps{
		Introspect: func(ctx context.Context, raw string) (oauthwire.Introspection, error) {
			return f.provider.IntrospectAs(ctx, raw, testReader)
		},
		Member: func(context.Context, string) (rights.Member, error) { return rights.MemberFull, nil },
		Log:    slog.Default(),
	}, nil, natscallout.Request{
		UserNkey: "UUSER", ServerID: "NSERVER", Received: time.Now(), Host: "127.0.0.1", Nonce: nonce, Token: token, Sig: base64.RawURLEncoding.EncodeToString([]byte(proof)),
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(decision.Grant.Publish), func(subject string) bool {
		return !strings.HasPrefix(subject, native.RoleServicePrefix+native.RoleSendVerb+".")
	}), nil
}

type authorityRow struct {
	scope    string
	readOnly bool
	projects string
	owner    string
	binding  string
	member   string
	connects bool

	onBehalfOf, principal string
}

func (r authorityRow) text() string {
	owner := ""
	if r.owner != "" {
		owner = `"owner":"` + r.owner + `",`
	}
	member := ""
	if r.member != "" {
		member = `,"member":"` + r.member + `"`
	}
	return `{"scope":"` + r.scope + `","read_only":` + strconv.FormatBool(r.readOnly) + `,"approve_only":false,"projects":` + r.projects +
		`,` + owner + `"binding_generation":` + cmp.Or(r.binding, "0") + `,"on_behalf_of":"` + r.onBehalfOf + `"` + member + `}`
}

func (f *fixture) requireOneAuthority(t *testing.T, key *ecdsa.PrivateKey, session string, answer []byte, want authorityRow) {
	t.Helper()
	if !bytes.Contains(answer, []byte(authorityMember+want.text())) {
		t.Errorf("the trade answered %s, want in it %s%s", answer, authorityMember, want.text())
	}
	token := tokenOfAClient(t, key, session, answer)
	introspected, err := f.provider.IntrospectAs(t.Context(), token.AccessToken, testReader)
	if err != nil || string(introspected.Authority) != want.text() {
		t.Errorf("the introspection answers the authority %s, %v, want the trade's, %s", introspected.Authority, err, want.text())
	}
	authority, err := token.Authority()
	if err != nil {
		t.Fatalf("Authority: %v", err)
	}
	caller := callerOfToken(t, token.AccessToken, introspected)
	if got := oauthwire.Principal(authority.OnBehalfOf, authority.Scope, authority.Projects, authority.ReadOnly); got != want.principal || caller.Principal() != want.principal {
		t.Errorf("the authority's principal is %q, and that of the listener's caller %q, want %q", got, caller.Principal(), want.principal)
	}
	contextID, err := authority.ContextID(session)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.RoleSendSubject(native.RoleCallerSession, session, contextID)
	if err != nil {
		t.Fatal(err)
	}
	granted, err := f.sendSubjectsGranted(t, key, token.AccessToken)
	if !want.connects {
		var refusal *natscallout.Refusal
		if !errors.As(err, &refusal) || refusal.Label != "not_a_session" {
			t.Fatalf("the auth service decided %v, %v for a token that may not connect, want its refusal not_a_session", granted, err)
		}
		return
	}
	if err != nil || !slices.Equal(granted, []string{subject}) {
		t.Fatalf("the auth service grants the sends %v, %v, and the client asks %s", granted, err, subject)
	}
}

const (
	oneProject  = `["` + project + `"]`
	noProjects  = `[]`
	legionOwner = "legion-acme"

	itsPerson      = "person:" + person
	namedPrincipal = "named:" + project + ":" + person
)

var tradeAuthorities = map[string]authorityRow{
	"pod-entry":                     {scope: "named", projects: oneProject, connects: true, onBehalfOf: itsPerson, principal: namedPrincipal},
	"pod-entry-no-person":           {scope: "named", projects: noProjects, connects: true, onBehalfOf: "service:" + personlessAccount, principal: "service:" + personlessAccount},
	"workflow-entry":                {scope: "named", projects: oneProject, connects: true, onBehalfOf: itsPerson, principal: namedPrincipal},
	"google-identity-no-person":     {scope: "person", projects: noProjects, connects: true, onBehalfOf: "service:" + signInFleet, principal: "service:" + signInFleet},
	"google-identity-with-a-person": {scope: "named", projects: oneProject, connects: true, onBehalfOf: itsPerson, principal: namedPrincipal},
	"person-sign-in":                {scope: "person", projects: noProjects, connects: true, onBehalfOf: itsPerson, principal: itsPerson},
	"machine-login":                 {scope: "person", projects: noProjects, connects: true, onBehalfOf: itsPerson, principal: itsPerson},
	"pane-session":                  {scope: "named", projects: oneProject, owner: legionOwner, connects: true, onBehalfOf: itsPerson, principal: namedPrincipal},
	"read-entry":                    {scope: "none", readOnly: true, projects: noProjects, onBehalfOf: "service:" + readService, principal: "read:service:" + readService},
}

func TestAClientAndTheAuthServiceComputeOneSendSubjectFromEachTrade(t *testing.T) {
	t.Parallel()
	t.Run("each kind of trade, ordinary and narrowed to read", func(t *testing.T) {
		t.Parallel()
		f := newNarrowingFixture(t, func(*oauth.Config) {})
		for kind, want := range tradeAuthorities {
			t.Run(kind, func(t *testing.T) {
				trade := narrowingRows[kind].trade(t, f)
				f.requireOneAuthority(t, trade.key, trade.session, f.tradeAnswer(t, trade, ""), want)
				trade = narrowingRows[kind].trade(t, f)
				want.readOnly, want.connects = true, false
				want.principal = "read:" + strings.TrimPrefix(want.principal, "read:")
				f.requireOneAuthority(t, trade.readKey(), trade.session, f.tradeAnswer(t, trade, oauthwire.ScopeRead), want)
			})
		}
	})
	t.Run("a job's lists of projects", func(t *testing.T) {
		t.Parallel()
		f, key := newJobFixture(t, newFakeAccess()), newKey(t)
		answer := f.tradeAnswer(t, narrowingTrade{form: exchangeForm(f.podTokenOf(t, publicJobAccount, "pod-uid-sweeper"), oauthwire.SubjectTokenTypeKubernetes, ""), key: key}, "")
		f.requireOneAuthority(t, key, publicJobSession, answer, authorityRow{scope: "public", projects: `["PRIVA","PRIVB"]`, connects: true, onBehalfOf: "service:" + publicJobAccount, principal: "service:" + publicJobAccount})
	})
	t.Run("the projects that a person's trade names", func(t *testing.T) {
		t.Parallel()
		f := newExchangeFixture(t, func(c *oauth.Config) { c.DispatchSignIn, c.Exchange.Projects = true, newFakeAccess() })
		for session, subject := range map[string]func(key *ecdsa.PrivateKey) string{
			"ada-devbox": func(key *ecdsa.PrivateKey) string { return f.devBoxToken(t, key, person) },
			"ada-signin": func(key *ecdsa.PrivateKey) string {
				return f.signInToken(t, key, person, []string{oauthwire.ScopePerson})
			},
		} {
			key := newKey(t)
			form := withProjects(exchangeForm(subject(key), oauthwire.SubjectTokenTypeAccessToken, session), "PRIV "+project)
			answer := f.tradeAnswer(t, narrowingTrade{form: form, key: key}, "")
			behind := itsPerson
			if signIn := f.introspected(t, tokenOfAClient(t, key, session, answer).AccessToken).SignIn; signIn != "" {
				behind = oauthwire.ConsentedPrincipal(person, signIn)
			}
			if consented := strings.HasPrefix(behind, "consented:"); consented != (session == "ada-signin") {
				t.Fatalf("%s is held on behalf of %s, want an approved sign-in for ada-signin alone", session, behind)
			}
			f.requireOneAuthority(t, key, session, answer,
				authorityRow{scope: "person", projects: `["` + project + `","PRIV"]`, connects: true, onBehalfOf: behind, principal: behind})
		}
	})
	t.Run("a sign-in whose request to approve waits", func(t *testing.T) {
		t.Parallel()
		f, box := newApproveSignInFixture(t), newKey(t)
		form := f.personTrade(t, approveBoxSession)
		form.Set(oauthwire.FormApprove, "true")
		f.requireOneAuthority(t, box, approveBoxSession, f.tradeAnswer(t, narrowingTrade{form: form, key: box}, ""),
			authorityRow{scope: "person", projects: noProjects, connects: true, onBehalfOf: itsPerson, principal: itsPerson})
	})
}

func TestEachKindOfSessionHasTheOwnerThatItsTokensTradeFixed(t *testing.T) {
	t.Parallel()
	t.Run("a Legion role and a pod of no daemon's", func(t *testing.T) {
		t.Parallel()
		f, daemon := newExchangeFixture(t, func(*oauth.Config) {}), newKey(t)
		daemonToken := f.exchanged(t, exchangeForm(f.podTokenOf(t, daemonAccount, "pod-uid-daemon"), oauthwire.SubjectTokenTypeKubernetes, ""), daemon)
		for _, row := range []struct {
			name, registrar, session, owner string
		}{
			{"registered by the project's daemon", daemonAccount, "legion-acme-acme-1-implementer", legionOwner},
			{"registered by an account that is no listed daemon", registrar, "worker-1", ""},
			{"registered by a listed account that is no daemon", otherAccount, "worker-2", ""},
		} {
			key, uid := newKey(t), "pod-uid-of-"+row.session
			if _, err := f.provider.RegisterPodSession(t.Context(), row.registrar, oauthstore.PodEvidence{Account: account, Issuer: f.cluster.URL()}, uid, row.session, "", 0); err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
			trade := narrowingTrade{form: exchangeForm(f.podTokenOf(t, account, uid), oauthwire.SubjectTokenTypeKubernetes, row.session), key: key}
			want := authorityRow{scope: "named", projects: oneProject, owner: row.owner, connects: true, onBehalfOf: itsPerson, principal: namedPrincipal}
			f.requireOneAuthority(t, key, row.session, f.tradeAnswer(t, trade, ""), want)
			f.requireOneAuthority(t, key, row.session, f.tradeAnswer(t, trade, ""), want)
			want.readOnly, want.connects, want.principal = true, false, "read:"+namedPrincipal
			f.requireOneAuthority(t, key, row.session, f.tradeAnswer(t, trade, oauthwire.ScopeRead), want)
		}
		delegated := narrowingTrade{form: ciphertest.DelegationForm("legion-acme-acme-1-implementer", daemonToken), key: daemon}
		f.requireOneAuthority(t, daemon, "legion-acme-acme-1-implementer", f.tradeAnswer(t, delegated, ""),
			authorityRow{scope: "named", projects: oneProject, owner: legionOwner, onBehalfOf: itsPerson, principal: namedPrincipal})
		daemonAnswer := f.tradeAnswer(t, narrowingTrade{form: exchangeForm(f.podTokenOf(t, daemonAccount, "pod-uid-daemon"), oauthwire.SubjectTokenTypeKubernetes, ""), key: daemon}, "")
		if authority, err := tokenOfAClient(t, daemon, daemonSession, daemonAnswer).Authority(); err != nil || authority.Owner != "" {
			t.Errorf("the daemon's own token has the authority %+v, %v, want no owner", authority, err)
		}
	})
	t.Run("a pane, by the entry of the machine that registered it", func(t *testing.T) {
		t.Parallel()
		f := newExchangeFixture(t, func(c *oauth.Config) {
			pods := c.Exchange.Registry.Pods().Kind()
			c.Exchange.PaneRegistrars = []identity.Account{{Kind: pods, Address: daemonAccount}, {Kind: pods, Address: otherAccount}}
		})
		for _, row := range []struct{ machine, session, projects, owner, onBehalfOf, principal string }{
			{daemonAccount, "pane-1", oneProject, legionOwner, itsPerson, namedPrincipal},
			{otherAccount, "pane-2", `["` + otherProject + `"]`, "", "person:" + otherPerson, "named:" + otherProject + ":" + otherPerson},
		} {
			key, machine := newKey(t), kubernetes.Principal(row.machine)
			if _, err := f.provider.RegisterPaneSession(t.Context(), machine, row.session, thumbprint(t, key), 1); err != nil {
				t.Fatal(err)
			}
			trade := narrowingTrade{form: exchangeForm(machine, oauthwire.SubjectTokenTypePaneSession, row.session), key: key}
			f.requireOneAuthority(t, key, row.session, f.tradeAnswer(t, trade, ""), authorityRow{scope: "named", projects: row.projects, owner: row.owner, connects: true, onBehalfOf: row.onBehalfOf, principal: row.principal})
		}
	})
	t.Run("a person's pod", func(t *testing.T) {
		t.Parallel()
		f, key := newPersonPodFixture(t, func(*oauth.Config) {}), newKey(t)
		answer := f.tradeAnswer(t, narrowingTrade{form: f.adasPodForm(t, "pod-uid-ada", agentSession), key: key}, "")
		f.requireOneAuthority(t, key, agentSession, answer, authorityRow{scope: "person", projects: noProjects, owner: "theorem-session", connects: true, onBehalfOf: itsPerson, principal: itsPerson})
	})
	t.Run("an actor, its renewal and its next binding", func(t *testing.T) {
		t.Parallel()
		f, key := pilotFixture(t), newKey(t)
		trade := narrowingTrade{form: exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key: key}
		want := authorityRow{scope: "named", projects: oneProject, owner: pilotOwner, binding: "1", connects: true, onBehalfOf: itsPerson, principal: namedPrincipal}
		binding := registerPilot(t, f, key, 1)
		f.requireOneAuthority(t, key, pilotSession, f.tradeAnswer(t, trade, ""), want)
		renew := "/actor-bindings/" + binding.ID + "/renew"
		f.requireOneAuthority(t, key, pilotSession, f.answered(t, renew, nil, http.Header{"Dpop": {dpopProof(t, key, f.url+renew)}}), want)
		if err := f.provider.EndActorBinding(t.Context(), registrar, binding); err != nil {
			t.Fatal(err)
		}
		registerPilot(t, f, key, 2)
		want.binding = "2"
		f.requireOneAuthority(t, key, pilotSession, f.tradeAnswer(t, trade, ""), want)
	})
}

func TestATokenKeepsTheAuthorityOfItsTrade(t *testing.T) {
	t.Parallel()
	f, key := newExchangeFixture(t, func(*oauth.Config) {}), newKey(t)
	const session, uid = "legion-acme-acme-1-planner", "pod-uid-planner"
	if _, err := f.provider.RegisterPodSession(t.Context(), daemonAccount, oauthstore.PodEvidence{Account: account}, uid, session, "", 0); err != nil {
		t.Fatal(err)
	}
	trade := narrowingTrade{form: exchangeForm(f.podTokenOf(t, account, uid), oauthwire.SubjectTokenTypeKubernetes, session), key: key}
	want := authorityRow{scope: "named", projects: oneProject, owner: legionOwner, connects: true, onBehalfOf: itsPerson, principal: namedPrincipal}
	answer := f.tradeAnswer(t, trade, "")
	if _, err := f.pool.Exec(t.Context(), `delete from oauth_pod_sessions where session = $1`, session); err != nil {
		t.Fatal(err)
	}
	unlisted := f.replica(t, func(id *identities) {
		id.accounts = []kubernetes.AccountEntry{{Account: account, Project: project, Person: person}}
	})
	unlisted.requireOneAuthority(t, key, session, answer, want)
}

func TestAPersonWhoseNameTheJSONWriterEscapesHasOneSendSubject(t *testing.T) {
	t.Parallel()
	const escaped, session = "a&b@example.com", "worker-1"
	f, key := newExchangeFixture(t, func(*oauth.Config) {}, listing([]kubernetes.AccountEntry{{Account: account, Project: project, Person: escaped}}, nil)), newKey(t)
	f.registers(t, account, "pod-uid-1", session)
	answer := f.tradeAnswer(t, narrowingTrade{form: exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, session), key: key}, "")
	if !bytes.Contains(answer, []byte(`"person:a\u0026b@example.com"`)) {
		t.Fatalf("the trade answered %s, want the person's & escaped: this test is about that text", answer)
	}
	want, err := native.TokenAnswer{Scope: "named", Projects: []string{project}, OnBehalfOf: "person:" + escaped}.ContextID(session)
	if err != nil {
		t.Fatal(err)
	}
	token := tokenOfAClient(t, key, session, answer)
	served, err := json.Marshal(f.introspected(t, token.AccessToken))
	if err != nil {
		t.Fatal(err)
	}
	var introspected struct {
		Authority native.TokenAnswer `json:"authority"`
	}
	if err := json.Unmarshal(served, &introspected); err != nil {
		t.Fatalf("read the introspection's answer: %v", err)
	}
	authority, err := token.Authority()
	if err != nil {
		t.Fatalf("the client refuses the answer of the trade: %v", err)
	}
	for side, read := range map[string]native.TokenAnswer{"the client": authority, "a reader of the introspection": introspected.Authority} {
		if got, err := read.ContextID(session); err != nil || got != want {
			t.Errorf("%s computes the context %s, %v, want %s, that of the text without escapes", side, got, err, want)
		}
	}
	subject, err := native.RoleSendSubject(native.RoleCallerSession, session, want)
	if err != nil {
		t.Fatal(err)
	}
	if granted, err := f.sendSubjectsGranted(t, key, token.AccessToken); err != nil || !slices.Equal(granted, []string{subject}) {
		t.Errorf("the auth service grants the sends %v, %v, and the client asks %s", granted, err, subject)
	}
}

func TestOnlyATokenThatAnExchangeDecidedHasAnAuthority(t *testing.T) {
	t.Parallel()
	t.Run("a deploy entry's token", func(t *testing.T) {
		t.Parallel()
		f, key := newDeployEntryFixture(t), newKey(t)
		answer := f.tradeAnswer(t, narrowingTrade{form: f.deployRun(t, "41", nil), key: key}, "")
		f.requireOneAuthority(t, key, deployRecordsSession, answer, authorityRow{scope: "deploys", projects: noProjects, onBehalfOf: "service:" + deployRecordsCaller, principal: "service:" + deployRecordsCaller})
	})
	t.Run("a login's own token", func(t *testing.T) {
		t.Parallel()
		f := newExchangeFixture(t, func(*oauth.Config) {})
		if answer := f.introspected(t, f.devBoxToken(t, newKey(t), person)); !answer.Active || answer.Authority != nil {
			t.Errorf("the introspection answers %+v, want a live token with no authority", answer)
		}
	})
	t.Run("a placeholder", func(t *testing.T) {
		t.Parallel()
		f := newSignInFixtureWith(t, func(c *oauth.Config) { c.Approve = approveSettings() })
		answer := f.tradeAnswer(t, narrowingTrade{form: f.placeholderForm(t, "ada-box-1"), key: newKey(t)}, "")
		var members map[string]json.RawMessage
		if err := json.Unmarshal(answer, &members); err != nil || members["access_token"] == nil || members[oauthwire.ExtraAuthority] != nil {
			t.Errorf("the placeholder's answer = %s, %v, want a placeholder and no authority", answer, err)
		}
	})
}

func TestAnApproveOnlyTokenIsHeldOnBehalfOfItsPerson(t *testing.T) {
	t.Parallel()
	f := newSignInFixtureWith(t, func(c *oauth.Config) { c.Approve = approveSettings() })
	_, body := f.exchange(t, f.placeholderForm(t, "ada-box-1"), newKey(t))
	id, _ := body[oauthwire.ExtraGrantID].(string)
	grant, err := oauthstore.ApproveGrants{Store: oauthstore.New(f.pool)}.MintedByID(t.Context(), strings.TrimPrefix(id, "approve:"))
	if err != nil {
		t.Fatalf("the grant %s: %v", id, err)
	}
	token, err := f.provider.MintGrantToken(t.Context(), grant, thumbprint(t, newKey(t)))
	if err != nil {
		t.Fatal(err)
	}
	answer := f.introspected(t, token)
	const want = `{"scope":"person","read_only":false,"approve_only":true,"projects":[],"binding_generation":0,"on_behalf_of":"` + itsPerson + `"}`
	if string(answer.Authority) != want {
		t.Errorf("the introspection answers the authority %s, want %s", answer.Authority, want)
	}
	if caller := callerOfToken(t, token, answer); !caller.ApproveOnly || caller.Principal() != itsPerson {
		t.Errorf("the verifier reads %+v with the principal %q, want an approve-only caller of %s", caller, caller.Principal(), itsPerson)
	}
}

//nolint:paralleltest // logtest.SetDefault
func TestNoTradeIntrospectionOrConnectionLogsWhoIsBehindItsToken(t *testing.T) {
	logs := &lockedBuffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f := newNarrowingFixture(t, func(c *oauth.Config) { c.DispatchSignIn = true })
	behind := map[string]bool{}
	for _, kind := range slices.Sorted(maps.Keys(narrowingRows)) {
		trade := narrowingRows[kind].trade(t, f)
		token := tokenOfAClient(t, trade.key, trade.session, f.tradeAnswer(t, trade, ""))
		authority, err := token.Authority()
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		behind[authority.OnBehalfOf] = true
		_, _ = f.sendSubjectsGranted(t, trade.key, token.AccessToken)
	}
	signIn := newKey(t)
	form := exchangeForm(f.signInToken(t, signIn, person, []string{oauthwire.ScopePerson}), oauthwire.SubjectTokenTypeAccessToken, "ada-signin")
	token := tokenOfAClient(t, signIn, "ada-signin", f.tradeAnswer(t, narrowingTrade{form: form, key: signIn}, ""))
	authority, err := token.Authority()
	if err != nil {
		t.Fatal(err)
	}
	behind[authority.OnBehalfOf] = true
	_, _ = f.sendSubjectsGranted(t, signIn, token.AccessToken)
	if len(behind) != 5 {
		t.Fatalf("the tokens are held on behalf of %d, want the person, three services and the approved sign-in", len(behind))
	}
	slog.Debug("the log is read")
	if len(logs.lines("the log is read")) != 1 {
		t.Fatal("the test does not read the broker's log")
	}
	for text := range behind {
		if lines := logs.lines(text); len(lines) != 0 {
			t.Errorf("%d logged lines hold who is behind a token: %q", len(lines), lines)
		}
	}
}

//nolint:paralleltest // logtest.SetDefault
func TestATokenWhoseHolderDoesNotFitTheFormIsAnsweredWithoutAnAuthority(t *testing.T) {
	logs := capturedLog(t)
	holder := strings.Repeat("ada.of.the.long.name.", 30) + "@example.com"
	f := newExchangeFixture(t, func(*oauth.Config) {}, listing([]kubernetes.AccountEntry{{Account: account, Project: project, Person: holder}}, nil))
	f.registers(t, account, "pod-uid-1", "worker-1")
	key := newKey(t)
	answer := f.tradeAnswer(t, narrowingTrade{form: exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "worker-1"), key: key}, "")
	token := tokenOfAClient(t, key, "worker-1", answer)
	if _, err := token.Authority(); !errors.Is(err, cipherclient.ErrNoAuthority) {
		t.Errorf("Authority = %v, want ErrNoAuthority: the token was answered without one", err)
	}
	introspected := f.introspected(t, token.AccessToken)
	if !introspected.Active || introspected.Person != holder || introspected.Authority != nil {
		t.Errorf("the token is active: %t, names its person: %t, and has the authority %s; want a live token of its person with none",
			introspected.Active, introspected.Person == holder, introspected.Authority)
	}
	if lines := logs.lines("a token was answered without its authority"); len(lines) != 1 || !strings.Contains(lines[0], "on_behalf_of") {
		t.Errorf("%d lines %q, want the one line of the trade, naming the member", len(lines), lines)
	}
	if lines := logs.lines("ada.of.the.long.name"); len(lines) != 0 {
		t.Errorf("%d logged lines name the token's person", len(lines))
	}
}
