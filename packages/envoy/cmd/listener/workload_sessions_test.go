package main

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/serverwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestEachWorkloadRefusalAtTheListener(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		err        error
		status     int
		code       string
		retryAfter string
	}{
		{"a token that does not verify", ciphertoken.ErrWorkloadToken, http.StatusUnauthorized, listenerwire.CodeBrokerTokenNotActive, ""},
		{"an account no entry lists", ciphertoken.ErrWorkloadAccount, http.StatusUnauthorized, "", ""},
		{"no session named", ciphertoken.ErrWorkloadSession, http.StatusUnauthorized, "", ""},
		{"no assignment", ciphertoken.ErrAssignmentMissing, http.StatusUnauthorized, "", ""},
		{"another assignment", ciphertoken.ErrAssignmentMismatch, http.StatusUnauthorized, "", ""},
		{"a move not yet in force", &serverwait.Waited{Err: fmt.Errorf("moved: %w", ciphertoken.ErrAssignmentFencing), Wait: 12 * time.Second},
			http.StatusServiceUnavailable, listenerwire.CodeAssignmentFencing, "12"},
		{"a record that cannot be read", ciphertoken.ErrAssignmentsUnread, http.StatusServiceUnavailable, listenerwire.CodeAssignmentsUnavailable, "1"},
		{"an issuer whose keys cannot be read", ciphertoken.ErrWorkloadIssuerDown, http.StatusServiceUnavailable, listenerwire.CodeIdentityUnchecked, "1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			recorder := httptest.NewRecorder()
			refuseBrokerToken(recorder, logging.New("test"), httptest.NewRequest(http.MethodGet, "/v1/agents", nil), nil, nil, row.err)
			var body struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(recorder.Body.Bytes(), &body)
			if recorder.Code != row.status || body.Code != row.code || recorder.Header().Get("Retry-After") != row.retryAfter {
				t.Fatalf("refused %d %s with Retry-After %q, want %d %q with Retry-After %q", recorder.Code, recorder.Body.String(),
					recorder.Header().Get("Retry-After"), row.status, row.code, row.retryAfter)
			}
		})
	}
}

func TestTheListenerRefusesWorkloadSettingsWithoutWhatTheyNeed(t *testing.T) {
	t.Parallel()
	const database = "postgres://login@db.internal.example:5432/login"
	broker := listenerBrokerConfig{BrokerURL: "https://broker.example"}
	issuers := map[string]string{
		EnvWorkloadIssuers:  "actors=https://actors.example=https://envoy.example=/actor.example/space=/actor.example/uid",
		EnvWorkloadAccounts: "oidc:actors:team-a=person:ada=system:serviceaccount:watch:watch",
	}
	withDatabase := maps.Clone(issuers)
	withDatabase[EnvLoginDatabaseURL] = database
	for _, row := range []struct {
		name    string
		env     map[string]string
		brokers listenerBrokerConfig
		missing string
	}{
		{"a login database with no issuer", map[string]string{EnvLoginDatabaseURL: database}, broker, EnvWorkloadIssuers},
		{"issuers with no login database", issuers, broker, EnvLoginDatabaseURL},
		{"issuers with no broker-token settings", withDatabase, listenerBrokerConfig{}, EnvBrokerURL},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			workloads, err := resolveListenerWorkloads(t.Context(), func(name string) string { return row.env[name] }, row.brokers)
			if workloads != nil || err == nil || !strings.Contains(err.Error(), row.missing) {
				t.Fatalf("resolveListenerWorkloads = %v, %v; want a refusal that names %s", workloads, err, row.missing)
			}
		})
	}
	if workloads, err := resolveListenerWorkloads(t.Context(), func(string) string { return "" }, listenerBrokerConfig{}); workloads != nil || err != nil {
		t.Fatalf("resolveListenerWorkloads(nothing set) = %v, %v; want the path off", workloads, err)
	}
}

func TestTheListenerSignsInToAnRDSLoginDatabaseByIAMToken(t *testing.T) {
	dir := t.TempDir()
	empty, bundle := filepath.Join(dir, "aws-config"), filepath.Join(dir, "rds.pem")
	server := httptest.NewTLSServer(http.NotFoundHandler())
	server.Close()
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"AWS_REGION": "us-west-2", "AWS_PROFILE": "", "AWS_CONFIG_FILE": empty, "AWS_SHARED_CREDENTIALS_FILE": empty} {
		t.Setenv(name, value)
	}
	const host = "login.cluster-abcdefghijkl.us-west-2.rds.amazonaws.com"
	env := map[string]string{
		EnvWorkloadIssuers:  "actors=https://actors.example=https://envoy.example=/actor.example/space=/actor.example/uid",
		EnvWorkloadAccounts: "oidc:actors:team-a=person:ada=system:serviceaccount:watch:watch",
		EnvLoginDatabaseURL: "postgres://login@" + host + ":5432/login?sslmode=require",
	}
	getenv := func(name string) string { return env[name] }
	broker := listenerBrokerConfig{BrokerURL: "https://broker.example"}
	if workloads, err := resolveListenerWorkloads(t.Context(), getenv, broker); workloads != nil || err == nil || !strings.Contains(err.Error(), host) {
		t.Fatalf("resolveListenerWorkloads(an RDS login database it cannot verify) = %v, %v; want a refusal that names %s", workloads, err, host)
	}
	env[EnvLoginDatabaseURL] = "postgres://login@" + host + ":5432/login?sslmode=verify-full&sslrootcert=" + url.QueryEscape(bundle)
	workloads, err := resolveListenerWorkloads(t.Context(), getenv, broker)
	if err != nil {
		t.Fatalf("resolveListenerWorkloads(a verified RDS login database) = %v", err)
	}
	t.Cleanup(workloads.database.Close)
	if workloads.database.Pool.Config().BeforeConnect == nil {
		t.Fatal("the listener opened its RDS login database with no RDS IAM sign-in; want each connection to sign in by token")
	}
}
