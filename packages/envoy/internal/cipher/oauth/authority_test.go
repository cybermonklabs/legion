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

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	}, nil, natscallout.Request{
		UserNkey: "UUSER", ServerID: "NSERVER", Host: "127.0.0.1", Nonce: nonce, Token: token, Sig: base64.RawURLEncoding.EncodeToString([]byte(proof)),
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(decision.Grant.Publish), func(subject string) bool {
		return !strings.HasPrefix(subject, native.RoleServicePrefix)
	}), nil
}

type authorityRow struct {
	scope    string
	readOnly bool
	projects string
	owner    string
	binding  string
	connects bool
}

func (r authorityRow) text() string {
	owner := ""
	if r.owner != "" {
		owner = `"owner":"` + r.owner + `",`
	}
	return `{"scope":"` + r.scope + `","read_only":` + strconv.FormatBool(r.readOnly) + `,"approve_only":false,"projects":` + r.projects +
		`,` + owner + `"binding_generation":` + cmp.Or(r.binding, "0") + `}`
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
)

func TestAClientAndTheAuthServiceComputeOneSendSubjectFromEachTrade(t *testing.T) {
	t.Parallel()
	t.Run("each kind of trade, ordinary and narrowed to read", func(t *testing.T) {
		t.Parallel()
		f := newNarrowingFixture(t, func(*oauth.Config) {})
		for kind, want := range map[string]authorityRow{
			"pod-entry":                     {scope: "named", projects: oneProject, connects: true},
			"pod-entry-no-person":           {scope: "named", projects: noProjects, connects: true},
			"workflow-entry":                {scope: "named", projects: oneProject, connects: true},
			"google-identity-no-person":     {scope: "person", projects: noProjects, connects: true},
			"google-identity-with-a-person": {scope: "named", projects: oneProject, connects: true},
			"person-sign-in":                {scope: "person", projects: noProjects, connects: true},
			"machine-login":                 {scope: "person", projects: noProjects, connects: true},
			"pane-session":                  {scope: "named", projects: oneProject, owner: legionOwner, connects: true},
			"read-entry":                    {scope: "none", readOnly: true, projects: noProjects},
		} {
			t.Run(kind, func(t *testing.T) {
				trade := narrowingRows[kind].trade(t, f)
				f.requireOneAuthority(t, trade.key, trade.session, f.tradeAnswer(t, trade, ""), want)
				if kind == "workflow-entry" {
					trade = narrowingRows[kind].trade(t, f)
				}
				want.readOnly, want.connects = true, false
				f.requireOneAuthority(t, trade.readKey(), trade.session, f.tradeAnswer(t, trade, oauthwire.ScopeRead), want)
			})
		}
	})
	t.Run("a job's lists of projects", func(t *testing.T) {
		t.Parallel()
		f, key := newJobFixture(t, newFakeAccess()), newKey(t)
		answer := f.tradeAnswer(t, narrowingTrade{form: exchangeForm(f.podTokenOf(t, publicJobAccount, "pod-uid-sweeper"), oauthwire.SubjectTokenTypeKubernetes, ""), key: key}, "")
		f.requireOneAuthority(t, key, publicJobSession, answer, authorityRow{scope: "public", projects: `["PRIVA","PRIVB"]`, connects: true})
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
			f.requireOneAuthority(t, key, session, f.tradeAnswer(t, narrowingTrade{form: form, key: key}, ""),
				authorityRow{scope: "person", projects: `["` + project + `","PRIV"]`, connects: true})
		}
	})
	t.Run("a sign-in whose request to approve waits", func(t *testing.T) {
		t.Parallel()
		f, box := newApproveSignInFixture(t), newKey(t)
		form := f.personTrade(t, approveBoxSession)
		form.Set(oauthwire.FormApprove, "true")
		f.requireOneAuthority(t, box, approveBoxSession, f.tradeAnswer(t, narrowingTrade{form: form, key: box}, ""),
			authorityRow{scope: "person", projects: noProjects, connects: true})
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
			want := authorityRow{scope: "named", projects: oneProject, owner: row.owner, connects: true}
			f.requireOneAuthority(t, key, row.session, f.tradeAnswer(t, trade, ""), want)
			f.requireOneAuthority(t, key, row.session, f.tradeAnswer(t, trade, ""), want)
			want.readOnly, want.connects = true, false
			f.requireOneAuthority(t, key, row.session, f.tradeAnswer(t, trade, oauthwire.ScopeRead), want)
		}
		delegated := narrowingTrade{form: ciphertest.DelegationForm("legion-acme-acme-1-implementer", daemonToken), key: daemon}
		f.requireOneAuthority(t, daemon, "legion-acme-acme-1-implementer", f.tradeAnswer(t, delegated, ""),
			authorityRow{scope: "named", projects: oneProject, owner: legionOwner})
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
		for _, row := range []struct{ machine, session, projects, owner string }{
			{daemonAccount, "pane-1", oneProject, legionOwner},
			{otherAccount, "pane-2", `["` + otherProject + `"]`, ""},
		} {
			key, machine := newKey(t), kubernetes.Principal(row.machine)
			if _, err := f.provider.RegisterPaneSession(t.Context(), machine, row.session, thumbprint(t, key), 1); err != nil {
				t.Fatal(err)
			}
			trade := narrowingTrade{form: exchangeForm(machine, oauthwire.SubjectTokenTypePaneSession, row.session), key: key}
			f.requireOneAuthority(t, key, row.session, f.tradeAnswer(t, trade, ""), authorityRow{scope: "named", projects: row.projects, owner: row.owner, connects: true})
		}
	})
	t.Run("a person's pod", func(t *testing.T) {
		t.Parallel()
		f, key := newPersonPodFixture(t, func(*oauth.Config) {}), newKey(t)
		answer := f.tradeAnswer(t, narrowingTrade{form: f.adasPodForm(t, "pod-uid-ada", agentSession), key: key}, "")
		f.requireOneAuthority(t, key, agentSession, answer, authorityRow{scope: "person", projects: noProjects, owner: "theorem-session", connects: true})
	})
	t.Run("an actor, its renewal and its next binding", func(t *testing.T) {
		t.Parallel()
		f, key := pilotFixture(t), newKey(t)
		trade := narrowingTrade{form: exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key: key}
		want := authorityRow{scope: "named", projects: oneProject, owner: pilotOwner, binding: "1", connects: true}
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
	want := authorityRow{scope: "named", projects: oneProject, owner: legionOwner, connects: true}
	answer := f.tradeAnswer(t, trade, "")
	if _, err := f.pool.Exec(t.Context(), `delete from oauth_pod_sessions where session = $1`, session); err != nil {
		t.Fatal(err)
	}
	unlisted := f.replica(t, func(id *identities) {
		id.accounts = []kubernetes.AccountEntry{{Account: account, Project: project, Person: person}}
	})
	unlisted.requireOneAuthority(t, key, session, answer, want)
}

func TestOnlyATokenThatAnExchangeDecidedHasAnAuthority(t *testing.T) {
	t.Parallel()
	t.Run("a deploy entry's token", func(t *testing.T) {
		t.Parallel()
		f, key := newDeployEntryFixture(t), newKey(t)
		answer := f.tradeAnswer(t, narrowingTrade{form: f.deployRun(t, "41", nil), key: key}, "")
		f.requireOneAuthority(t, key, deployRecordsSession, answer, authorityRow{scope: "deploys", projects: noProjects})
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
