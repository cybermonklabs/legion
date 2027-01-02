package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/serviceends"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	scopeLegionStatus   = "legion-status"
	otherProjectAccount = "system:serviceaccount:example-ns:example-otherp"
	crossProjectAccount = "system:serviceaccount:example-ns:example-cross"
	noProjectAccount    = "system:serviceaccount:example-ns:example-noproject"
	roleAccount         = "system:serviceaccount:example-ns:example-role"
	roleSession         = "legion-acme-acme-1-implementer"
	legionWorkflow      = ".github/workflows/legion.yaml"
	vmMachine           = "example-vm@example-project.iam.gserviceaccount.com"
	vmService           = "example-vm"
	dispatchOrigin      = "https://dispatch.example"
)

// If this test fails because it is brittle, delete it.
func TestTheBrokerGivesLegionStatusToTheDaemonAlone(t *testing.T) {
	t.Parallel()
	legion := func(claims map[string]any) {
		claims["workflow_ref"] = repository + "/" + legionWorkflow + "@" + ref
		claims["job_workflow_ref"] = claims["workflow_ref"]
	}
	f := newSignInFixtureWith(t, func(*oauth.Config) {}, listingWithReads(
		[]kubernetes.AccountEntry{
			{Account: account, Project: project, Person: person},
			{Account: daemonAccount, Project: project, Person: person, Session: daemonSession},
			{Account: otherProjectAccount, Project: "OTHERP", Person: person},
			{Account: crossProjectAccount, Project: "P2", Person: person, Session: "legion-daemon:P3"},
			{Account: noProjectAccount, Person: person, Session: "legion-daemon:"},
			{Account: roleAccount, Project: project, Person: person, Session: roleSession},
		},
		[]kubernetes.ReadEntry{{Account: readAccount, Service: readService, Session: readSession}},
		[]github.WorkflowEntry{
			{Repository: repository, Workflow: legionWorkflow, Ref: ref, Project: "WF", Person: person, Session: "legion-daemon:WF"},
		},
		google.GoogleEntry{Account: signInMachine, Service: signInFleet},
		google.GoogleEntry{Account: vmMachine, Service: vmService, Project: "VM", Person: person, Session: "legion-daemon:VM"},
	))
	broker, verifier := newDispatchVerifier(t)

	for _, c := range []struct {
		name   string
		trade  func(t *testing.T, key *ecdsa.PrivateKey) string
		scope  string
		caller ciphertoken.Caller
	}{
		{name: "the daemon's entry, an account of ACME fixing legion-daemon:ACME",
			trade: func(t *testing.T, key *ecdsa.PrivateKey) string {
				return f.exchanged(t, exchangeForm(f.podTokenOf(t, daemonAccount, "pod-uid-daemon"), oauthwire.SubjectTokenTypeKubernetes, ""), key)
			},
			scope: scopeLegionStatus,
			caller: ciphertoken.Caller{Session: daemonSession, Person: person, Projects: []string{project},
				ProjectScope: ciphertoken.ProjectScopeNamed, LegionStatus: true}},
		{name: "the daemon's entry, whose trade asks for read",
			trade: func(t *testing.T, key *ecdsa.PrivateKey) string {
				asked := exchangeForm(f.podTokenOf(t, daemonAccount, "pod-uid-daemon"), oauthwire.SubjectTokenTypeKubernetes, "")
				asked.Set("scope", oauthwire.ScopeRead)
				return f.exchanged(t, asked, key)
			},
			scope: oauthwire.ScopeRead,
			caller: ciphertoken.Caller{Session: daemonSession, Person: person, Projects: []string{project},
				ProjectScope: ciphertoken.ProjectScopeNamed, ReadOnly: true}},
		{name: "the plain account entry, which fixes no session",
			trade: func(t *testing.T, key *ecdsa.PrivateKey) string {
				f.registers(t, account, "pod-uid-plain", "implementer-g1")
				return f.exchanged(t, exchangeForm(f.podTokenOf(t, account, "pod-uid-plain"), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
			},
			caller: ciphertoken.Caller{Session: "implementer-g1", Person: person, Projects: []string{project}, ProjectScope: ciphertoken.ProjectScopeNamed}},
		{name: "an account of P2 fixing legion-daemon:P3",
			trade: func(t *testing.T, key *ecdsa.PrivateKey) string {
				return f.exchanged(t, exchangeForm(f.podTokenOf(t, crossProjectAccount, "pod-uid-cross"), oauthwire.SubjectTokenTypeKubernetes, ""), key)
			},
			caller: ciphertoken.Caller{Session: "legion-daemon:P3", Person: person, Projects: []string{"P2"}, ProjectScope: ciphertoken.ProjectScopeNamed}},
		{name: "an account naming no project, fixing legion-daemon:",
			trade: func(t *testing.T, key *ecdsa.PrivateKey) string {
				return f.exchanged(t, exchangeForm(f.podTokenOf(t, noProjectAccount, "pod-uid-noproject"), oauthwire.SubjectTokenTypeKubernetes, ""), key)
			},
			caller: ciphertoken.Caller{Session: "legion-daemon:", Person: person, ProjectScope: ciphertoken.ProjectScopeNamed}},
		{name: "an account of ACME fixing the role's session legion-acme-acme-1-implementer",
			trade: func(t *testing.T, key *ecdsa.PrivateKey) string {
				return f.exchanged(t, exchangeForm(f.podTokenOf(t, roleAccount, "pod-uid-role"), oauthwire.SubjectTokenTypeKubernetes, ""), key)
			},
			caller: ciphertoken.Caller{Session: roleSession, Person: person, Projects: []string{project}, ProjectScope: ciphertoken.ProjectScopeNamed}},
		{name: "a workflow of WF fixing legion-daemon:WF",
			trade: func(t *testing.T, key *ecdsa.PrivateKey) string {
				return f.exchanged(t, exchangeForm(f.workflowToken(t, "7001", legion), oauthwire.SubjectTokenTypeGitHub, ""), key)
			},
			caller: ciphertoken.Caller{Session: "legion-daemon:WF", Person: person, Projects: []string{"WF"}, ProjectScope: ciphertoken.ProjectScopeNamed}},
		{name: "a VM entry with a person, of VM, fixing legion-daemon:VM",
			trade: func(t *testing.T, key *ecdsa.PrivateKey) string {
				return f.exchanged(t, exchangeForm(f.machineToken(t, vmMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, ""), key)
			},
			caller: ciphertoken.Caller{Session: "legion-daemon:VM", Person: person, Projects: []string{"VM"}, ProjectScope: ciphertoken.ProjectScopeNamed}},
		{name: "the read entry",
			trade: func(t *testing.T, key *ecdsa.PrivateKey) string {
				return f.exchanged(t, f.readPodForm(t), key)
			},
			scope:  oauthwire.ScopeRead,
			caller: ciphertoken.Caller{Session: readSession, Service: readService, ProjectScope: ciphertoken.ProjectScopeNone, ReadOnly: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			token := c.trade(t, newKey(t))
			answer := f.introspected(t, token)
			if answer.Scope != c.scope {
				t.Errorf("the broker's introspection answered the scope %q, want %q", answer.Scope, c.scope)
			}
			authority, err := native.DecodeTokenAnswer(answer.Authority)
			if err != nil {
				t.Fatalf("the introspection's authority %s: %v", answer.Authority, err)
			}
			c.caller.Authority = &authority
			broker.Says(token, answer)
			caller := liveCaller(t, verifier, token)
			c.caller.Authority = caller.Authority
			switch {
			case caller.LegionStatus != c.caller.LegionStatus:
				t.Errorf("Dispatch's verifier read LegionStatus %t from %+v, want %t", caller.LegionStatus, answer, c.caller.LegionStatus)
			case !reflect.DeepEqual(caller, c.caller):
				t.Errorf("Dispatch's verifier read %+v, want %+v", caller, c.caller)
			}
		})
	}

	t.Run("the daemon's entry, whose request names legion-status in its scope parameter", func(t *testing.T) {
		before := f.count(t, "oauth_access_tokens")
		asked := exchangeForm(f.podTokenOf(t, daemonAccount, "pod-uid-daemon"), oauthwire.SubjectTokenTypeKubernetes, "")
		asked.Set("scope", scopeLegionStatus)
		status, body := f.exchange(t, asked, newKey(t))
		if status != http.StatusBadRequest || body["error"] != "invalid_scope" || body["access_token"] != nil {
			t.Fatalf("an exchange naming the scope %s = %d %v, want 400 invalid_scope and no access token", scopeLegionStatus, status, body)
		}
		if after := f.count(t, "oauth_access_tokens"); after != before {
			t.Fatalf("access tokens after the refused exchange = %d, want the %d there were", after, before)
		}
	})

	t.Run("a caller that names a Legion daemon's session for itself", func(t *testing.T) {
		if _, err := f.provider.RegisterPodSession(context.Background(), registrar, serviceends.Origin{}, oauthstore.PodEvidence{Account: otherProjectAccount}, "pod-uid-otherp", "legion-daemon:OTHERP", "", 0); !errors.Is(err, exchange.ErrSessionInvalid) {
			t.Errorf("the registration of %s's pod for legion-daemon:OTHERP = %v, want exchange.ErrSessionInvalid", otherProjectAccount, err)
		}
		podKey, devKey, boxKey := newKey(t), newKey(t), newKey(t)
		trades := []struct {
			name string
			form url.Values
			key  *ecdsa.PrivateKey
		}{
			{"a pod of an account of OTHERP fixing no session, naming legion-daemon:OTHERP",
				exchangeForm(f.podTokenOf(t, otherProjectAccount, "pod-uid-otherp"), oauthwire.SubjectTokenTypeKubernetes, "legion-daemon:OTHERP"), podKey},
			{"a machine login's trade, naming legion-daemon:DEV",
				exchangeForm(f.devBoxToken(t, devKey, person), oauthwire.SubjectTokenTypeAccessToken, "legion-daemon:DEV"), devKey},
			{"a person's sign-in trade, naming legion-daemon:BOX",
				signInForm(f.personToken(t, person, deviceAudience, true, signInDomain), f.machineToken(t, signInMachine, machineAudience, true), "legion-daemon:BOX"), boxKey},
		}
		before := f.count(t, "oauth_access_tokens")
		for _, c := range trades {
			status, body := f.exchange(t, c.form, c.key)
			description, _ := body["error_description"].(string)
			if status != http.StatusBadRequest || body["error"] != "invalid_request" || !strings.Contains(description, exchange.DaemonSessionRule) || body["access_token"] != nil {
				t.Errorf("%s = %d %v, want 400 invalid_request saying %q and no access token", c.name, status, body, exchange.DaemonSessionRule)
			}
		}
		if after := f.count(t, "oauth_access_tokens"); after != before {
			t.Fatalf("access tokens after the refused exchanges = %d, want the %d there were", after, before)
		}
	})
}

func newDispatchVerifier(t *testing.T, adjust ...func(*ciphertoken.Options)) (*ciphertokentest.StubBroker, *ciphertoken.Verifier) {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	accountToken := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountToken, []byte("dispatch-account-token\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's own account token: %v", err)
	}
	options := ciphertoken.Options{
		BrokerURL:      broker.Server.URL,
		Account:        ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountToken),
		Origins:        []string{dispatchOrigin},
		Replay:         unusedProofs{},
		Address:        func(r *http.Request) string { return r.RemoteAddr },
		ServesReadOnly: true,
		WaitArm:        testwait.BoundArm(t),
	}
	for _, change := range adjust {
		change(&options)
	}
	verifier, err := ciphertoken.New(options)
	if err != nil {
		t.Fatalf("ciphertoken.New: %v", err)
	}
	return broker, verifier
}

func liveCaller(t *testing.T, verifier *ciphertoken.Verifier, token string) ciphertoken.Caller {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
	request.Header.Set("Authorization", "DPoP "+token)
	caller, _, err := verifier.LiveUntil(t.Context(), request)
	if err != nil {
		t.Fatalf("Verifier.LiveUntil: %v", err)
	}
	return caller
}

type unusedProofs struct{}

func (unusedProofs) CheckAndSetDPoPProofUsed(context.Context, string, string, string, string, string, time.Time) (bool, error) {
	return false, errors.New("a DPoP proof reached the replay store, but Verifier.LiveUntil checks no proof")
}
