package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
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
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/workloadsession"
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

// knownSessionsRead is a record of the sessions a listener knows, in which the session
// unreadKnownSession cannot be read.
type knownSessionsRead map[string]session.KnownSession

const unreadKnownSession = "ses_unread"

func (k knownSessionsRead) Read(_ context.Context, sessionID string) (session.KnownSession, bool, error) {
	if sessionID == unreadKnownSession {
		return session.KnownSession{}, false, session.ErrKnownSessionsUnavailable
	}
	record, found := k[sessionID]
	return record, found, nil
}

func TestTheListenerRegistersOnlyASessionItKnowsAsTheAccountsOwn(t *testing.T) {
	t.Parallel()
	recorded := func(principal string) session.KnownSession {
		return session.KnownSession{Principal: principal, PrincipalRecorded: true}
	}
	known := knownSessionsRead{
		"ses_ada":           recorded("person:ada"),
		"ses_ada_named":     recorded("named:INFRA:ada"),
		"ses_ada_reads":     recorded("read:person:ada"),
		"ses_ada_consented": recorded("consented:ada:6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d11"),
		"ses_bob":           recorded("person:bob"),
		"ses_service":       recorded("service:example-fleet"),
		"ses_identity":      recorded(ciphertoken.IdentityPrincipal("system:serviceaccount:example-ns:example-worker")),
		"ses_project":       recorded("project:INFRA"),
		"ses_other_project": recorded("project:OTHER"),
		"ses_tokenless":     {PrincipalRecorded: true},
		"ses_unrecorded":    {Principal: "person:ada"},
	}
	ada := workloadsession.Account{Principal: workloadsession.PersonPrefix + "ada"}
	infra := workloadsession.Account{Principal: workloadsession.ProjectPrefix + "INFRA"}
	tiedElsewhere := knownTiedElsewhere(known)
	for _, row := range []struct {
		name    string
		session string
		account workloadsession.Account
		want    bool
	}{
		{"a session the listener does not know", "ses_new", ada, false},
		{"a session of the person", "ses_ada", ada, false},
		{"a session of the person held to projects", "ses_ada_named", ada, false},
		{"a session of the person that only reads", "ses_ada_reads", ada, false},
		{"a session of the person's sign-in", "ses_ada_consented", ada, false},
		{"another person's session", "ses_bob", ada, true},
		{"a service's session", "ses_service", ada, true},
		{"a session of an identity token", "ses_identity", ada, true},
		{"a project's session under a person's account", "ses_project", ada, true},
		{"a session of no token", "ses_tokenless", ada, true},
		{"a session whose principal nobody recorded", "ses_unrecorded", ada, true},
		{"a session the listener does not know, under a project's account", "ses_new", infra, false},
		{"a session of the project", "ses_project", infra, false},
		{"another project's session", "ses_other_project", infra, true},
		{"a person's session under a project's account", "ses_ada", infra, true},
	} {
		tied, err := tiedElsewhere(t.Context(), row.session, row.account)
		if err != nil || tied != row.want {
			t.Errorf("%s: tied elsewhere = %v, %v; want %v", row.name, tied, err, row.want)
		}
	}
	if _, err := tiedElsewhere(t.Context(), unreadKnownSession, ada); !errors.Is(err, session.ErrKnownSessionsUnavailable) {
		t.Fatalf("tied elsewhere of a record that cannot be read = %v; want %v", err, session.ErrKnownSessionsUnavailable)
	}

	const owner = "system:serviceaccount:watch:watch"
	config, err := workloadsession.LoadConfig(func(name string) string {
		return map[string]string{
			EnvWorkloadIssuers:  "actors=https://actors.example=https://envoy.example=/actor.example/space=/actor.example/uid",
			EnvWorkloadAccounts: "oidc:actors:team-a=person:ada=" + owner,
		}[name]
	}, workloadsession.Settings{Issuers: EnvWorkloadIssuers, Accounts: EnvWorkloadAccounts, Owner: workloadsession.EnvoyOwner, OwnerForm: workloadsession.EnvoyOwnerForm})
	if err != nil {
		t.Fatalf("read the workload settings: %v", err)
	}
	if routes := (*listenerWorkloads)(nil).registrationRoutes(known); routes != nil {
		t.Fatalf("the routes of a listener that takes no workload session = %v; want none", routes)
	}
	routes := (&listenerWorkloads{routes: &workloadsession.Routes{Config: config,
		Caller: func(http.ResponseWriter, *http.Request) (string, bool) { return owner, true }}}).registrationRoutes(known)
	for _, row := range []struct {
		session string
		status  int
		code    string
	}{
		{"ses_bob", http.StatusConflict, "SESSION_OF_ANOTHER_OWNER"},
		{unreadKnownSession, http.StatusServiceUnavailable, listenerwire.CodeAssignmentsUnavailable},
	} {
		raw, err := json.Marshal(map[string]any{"session": row.session, "principal": "person:ada", "runtime": "actor", "issuer": "https://actors.example",
			"account": "team-a", "workload_uid": "actor-1", "thumbprint": strings.Repeat("A", 43), "generation": 1})
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		routes.Register(recorder, httptest.NewRequest(http.MethodPost, workloadAssignmentsRoute, bytes.NewReader(raw)))
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		if recorder.Code != row.status || body.Code != row.code {
			t.Errorf("the registration of %s at the listener = %d %s; want %d %s", row.session, recorder.Code, recorder.Body.String(), row.status, row.code)
		}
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
