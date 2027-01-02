//go:build testhooks

package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	BrokerTestSession = "ses_b1c2d3e4f5a6"
	BrokerTestPerson  = "alice"
	BrokerTestService = "example-fleet"
	BrokerTestJob     = "system:serviceaccount:example-ns:example-job"
	BrokerTestReader  = "example-reader"
	BrokerTestProject = "BRK"
	BrokerTestAddress = "203.0.113.9:40001"
)

func longestValidFor() *int64 { return new(int64(cipheroauth.MaxValidFor / time.Second)) }

func LiveNamedToken(jkt string) ciphertoken.Introspection {
	return LiveNamedTokenAt(jkt, time.Now())
}

func LiveNamedTokenAt(jkt string, now time.Time) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      BrokerTestSession,
		Person:       BrokerTestPerson,
		ProjectScope: cipheroauth.ProjectScopeNamed,
		Projects:     []string{BrokerTestProject},
		Scope:        "dispatch.write",
		ExpiresAt:    now.Add(time.Hour).Unix(),
		ValidFor:     longestValidFor(),
		ClientID:     cipheroauth.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func PersonScopedTokenAnswer(jkt string) ciphertoken.Introspection {
	answer := LiveNamedToken(jkt)
	answer.ProjectScope, answer.Projects = cipheroauth.ProjectScopePerson, nil
	return answer
}

const consentedSignIn = "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d11"

func ConsentedToken(jkt, scope string) ciphertoken.Introspection {
	answer := PersonScopedTokenAnswer(jkt)
	answer.ProjectScope, answer.Scope, answer.SignIn = cipheroauth.ProjectScopeConsented, scope, consentedSignIn
	return answer
}

func ServiceOnlyToken(jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      BrokerTestSession,
		Service:      BrokerTestService,
		ProjectScope: cipheroauth.ProjectScopePerson,
		Scope:        "dispatch.write",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ValidFor:     longestValidFor(),
		ClientID:     cipheroauth.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func LiveJobNamedToken(jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      BrokerTestSession,
		Service:      BrokerTestJob,
		ProjectScope: cipheroauth.ProjectScopeNamed,
		Projects:     []string{BrokerTestProject},
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ValidFor:     longestValidFor(),
		ClientID:     cipheroauth.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func LiveJobPublicToken(jkt string, projects ...string) ciphertoken.Introspection {
	answer := LiveJobNamedToken(jkt)
	answer.ProjectScope, answer.Projects = cipheroauth.ProjectScopePublic, projects
	return answer
}

const BrokerTestAccount = "system:serviceaccount:example-ns:example-public"

func PersonlessAccountToken(jkt string) ciphertoken.Introspection {
	answer := LiveJobNamedToken(jkt)
	answer.Service, answer.Projects = BrokerTestAccount, nil
	return answer
}

func ReadOnlyToken(jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      BrokerTestSession,
		Service:      BrokerTestReader,
		ProjectScope: cipheroauth.ProjectScopeNone,
		Scope:        cipheroauth.ScopeRead,
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ValidFor:     longestValidFor(),
		ClientID:     cipheroauth.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func LiveIssueCreateToken(jkt, project, session string) ciphertoken.Introspection {
	token := LiveNamedToken(jkt)
	token.Session, token.Projects, token.Scope = session, []string{project}, cipheroauth.ScopeIssueCreate
	return token
}

func MachineLoginToken(jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:     true,
		Scope:      "machine",
		ExpiresAt:  time.Now().Add(time.Hour).Unix(),
		ValidFor:   longestValidFor(),
		ClientID:   "agent-secrets-helper",
		Thumbprint: jkt,
	}
}

func BrokerRequest(t *testing.T, method, path string, body any, authorization, dpop string) *http.Request {
	t.Helper()
	var reader io.Reader = bytes.NewReader(nil)
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the request body: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, path, reader)
	request.RemoteAddr = BrokerTestAddress
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	if dpop != "" {
		request.Header.Set("DPoP", dpop)
	}
	return request
}

type stubBrokerDeadlineExceeded struct{}

func (stubBrokerDeadlineExceeded) Error() string {
	return "the test binary is out of time for a broker token"
}

func (stubBrokerDeadlineExceeded) Timeout() bool { return true }

func (stubBrokerDeadlineExceeded) Unwrap() error { return context.DeadlineExceeded }

// StubBrokerArm ends each wait for a broker token, its introspection or the spend of its proof, at the later of the
// wait's own bound and the test's give-up: a cleanup's request after the give-up is then still answered.
func StubBrokerArm(t testing.TB) func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		deadline, bounded := testwait.GiveUpAt(t)
		if !bounded {
			return context.WithCancel(ctx)
		}
		if own := time.Now().Add(bound); own.After(deadline) {
			deadline = own
		}
		return context.WithDeadlineCause(ctx, deadline, stubBrokerDeadlineExceeded{})
	}
}

// StubBrokerTokens gives ciphertoken.Options.WaitArm an arm that ends each introspection at the
// later of its own bound and the test's give-up (stubBrokerArm), as a verifier built in a test that
// asks that test's stub broker (ciphertokentest.StubBroker) needs. Do not give such a verifier
// testwait.BoundArm(t): that arm ends each introspection at the give-up alone, so each request with
// a broker token that needs a fresh introspection after the give-up gets 503 BROKER_UNAVAILABLE at
// once from a stub broker that answers. When an introspection runs out on stubBrokerArm, the
// verifier's error carries "the test binary is out of time for broker introspection".
func StubBrokerTokens(t *testing.T, broker *ciphertokentest.StubBroker, options ...func(*ciphertoken.Options)) func(*store.Store) *ciphertoken.Verifier {
	return StubBrokerTokensAt(t, broker.Server.URL, options...)
}

func StubBrokerTokensAt(t *testing.T, brokerURL string, options ...func(*ciphertoken.Options)) func(*store.Store) *ciphertoken.Verifier {
	return func(database *store.Store) *ciphertoken.Verifier {
		opts := ciphertoken.Options{
			BrokerURL:         brokerURL,
			Account:           ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", AccountTokenFile(t, CredentialTestAccountToken)),
			Origins:           []string{TestServerURL},
			Replay:            dpopreplay.NewArmedDPoPProofs(database.Pool, StubBrokerArm(t)),
			Address:           auth.ForwardedAddress,
			ServesReadOnly:    true,
			ServesResults:     true,
			ServesApproveOnly: true,
			WaitArm:           StubBrokerArm(t),
			ServesDeploys:     true,
		}
		for _, option := range options {
			option(&opts)
		}
		verifier, err := ciphertoken.New(opts)
		if err != nil {
			t.Fatalf("build the broker token verifier: %v", err)
		}
		return verifier
	}
}

type WhoamiAnswer struct {
	Kind           string   `json:"kind"`
	Login          string   `json:"login"`
	Owner          *string  `json:"owner"`
	Service        *string  `json:"service"`
	Session        *string  `json:"session"`
	Project        *string  `json:"project"`
	Scopes         []string `json:"scopes"`
	ProjectScope   *string  `json:"project_scope"`
	ProjectLost    *bool    `json:"project_lost"`
	SignInRequired *bool    `json:"sign_in_required"`
}

type MeAnswer struct {
	Kind           string   `json:"kind"`
	Person         *string  `json:"person"`
	Service        *string  `json:"service"`
	Session        *string  `json:"session"`
	Project        *string  `json:"project"`
	Scopes         []string `json:"scopes"`
	ProjectScope   *string  `json:"project_scope"`
	SignInRequired *bool    `json:"sign_in_required"`
}

type RefusalAnswer = refusalform.ErrorBody

func RequireSessionProven(t *testing.T, what string, actor model.Actor, want bool) {
	t.Helper()
	if actor.Kind != "session" || actor.ID != BrokerTestSession {
		t.Fatalf("%s = %s:%s, want the session %s", what, actor.Kind, actor.ID, BrokerTestSession)
	}
	if actor.Proven != want {
		t.Fatalf("%s proven = %t, want %t", what, actor.Proven, want)
	}
	switch {
	case want && (actor.Act == nil || actor.Act.Session != BrokerTestSession || !actor.Act.SessionProven ||
		actor.Act.TokenID != "" || actor.Act.TokenName != ""):
		t.Fatalf("%s act = %+v, want the session %s alone, proven", what, actor.Act, BrokerTestSession)
	case !want && actor.Act != nil:
		t.Fatalf("%s act = %+v, want none", what, *actor.Act)
	}
}

func WithPerson(request *http.Request, login string) *http.Request {
	request.Header.Set("X-Dispatch-User", login)
	return request
}
