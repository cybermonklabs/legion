package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testport"
)

const edgeListenerAccount = "system:serviceaccount:example-ns:example-edge-listener"

const edgeGoogleAccount = "example-edge@example-project.iam.gserviceaccount.com"

func TestTheBrokerBinaryRelaysAnEdgeListenersRepositories(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	nats := natsCalloutEnv(t, "edge-listener/edge-a/PRIV="+edgeListenerAccount+" listener/host-a/*="+listenerAccount)
	apiAccounts := []string{"BROKER_API_ACCOUNTS=listener=" + listenerAccount}
	wired := startBroker(t, brokerOptions{Binary: rig.binary, Env: rig.env(nats, apiAccounts, rig.repositories)})
	live := newPlainBroker(wired.Addr)
	edge := accountToken(t, rig.cluster, rig.key, edgeListenerAccount)
	listener := accountToken(t, rig.cluster, rig.key, listenerAccount)

	status, answer := live.callAs(t, http.MethodGet, "/v1/project-repositories?project=PRIV", edge, "", "")
	requirePRIVsRepositories(t, "the edge listener of PRIV", status, answer)
	status, answer = live.callAs(t, http.MethodGet, "/v1/project-repositories?project=PRIV", listener, "", "")
	if status != http.StatusForbidden || answer["code"] != "NOT_AN_EDGE_LISTENER" {
		t.Fatalf("the Envoy listener was answered %d %v, want 403 NOT_AN_EDGE_LISTENER", status, answer)
	}
	rig.dispatch.SetDown(true)
	status, answer = live.callAs(t, http.MethodGet, "/v1/project-repositories?project=PRIV", edge, "", "")
	if status != http.StatusServiceUnavailable || answer["code"] != "REPOSITORIES_UNKNOWN" {
		t.Fatalf("with Dispatch down the edge listener was answered %d %v, want 503 REPOSITORIES_UNKNOWN", status, answer)
	}

	wired.stop(t)
	// The repositories' settings are no policy, so the first row serves the generation the head is at.
	served := rig.env(nats, apiAccounts)
	checks := rig.env(nats, apiAccounts, rig.access, []string{emptyProfilesAt(t, 1)})
	for _, row := range []struct {
		name   string
		env    []string
		raises bool
	}{{"no Dispatch at all", served, false}, {"BROKER_PROJECT_ACCESS_URL alone", checks, true}} {
		if row.raises {
			raiseGeneration(t, rig.binary, served, row.env)
		}
		broker := startBroker(t, brokerOptions{Binary: rig.binary, Env: row.env})
		status, answer = newPlainBroker(broker.Addr).callAs(t, http.MethodGet, "/v1/project-repositories?project=PRIV", edge, "", "")
		if status != http.StatusServiceUnavailable || answer["code"] != "REPOSITORIES_UNKNOWN" {
			t.Fatalf("a broker with %s and no BROKER_PROJECT_REPOSITORIES_URL answered the edge listener %d %v, want 503 REPOSITORIES_UNKNOWN", row.name, status, answer)
		}
		broker.stop(t)
	}
}

func TestTheBrokerBinaryAnswersAnEdgeListenerWithNoAuthService(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	broker := startBroker(t, brokerOptions{Binary: rig.binary, Env: rig.env(rig.repositories, []string{"BROKER_NATS_SERVICES=edge-listener/edge-a/PRIV=" + edgeListenerAccount})})
	record := broker.AwaitRecord(t, "NATS auth service", nil)
	if record["state"] != "off" || record["edge_listeners"] != float64(1) {
		t.Fatalf("the boot recorded the NATS auth service as %v, want state off with 1 edge listener", record)
	}
	live := newPlainBroker(broker.Addr)
	status, answer := live.callAs(t, http.MethodGet, "/v1/project-repositories?project=PRIV", accountToken(t, rig.cluster, rig.key, edgeListenerAccount), "", "")
	requirePRIVsRepositories(t, "a broker with no NATS auth service answered the edge listener of PRIV", status, answer)
	if calls := rig.dispatch.Calls(); calls != 1 {
		t.Fatalf("Dispatch was asked %d times, want 1", calls)
	}
}

func TestTheBrokerBinaryAnswersAGoogleEdgeListener(t *testing.T) {
	t.Parallel()
	google := oidctest.New(t)
	googleKey := google.PublishKey(t, "google-key")
	rig := newEdgeRig(t)
	live := newPlainBroker(startBroker(t, brokerOptions{Binary: rig.binary, Env: rig.env(rig.repositories, []string{
		"BROKER_NATS_SERVICES=edge-listener/edge-g/PRIV=google:" + edgeGoogleAccount,
		"BROKER_GOOGLE_OIDC_ISSUER=" + google.URL(), "BROKER_GOOGLE_OIDC_AUDIENCE=" + machineAudience,
	})}).Addr)
	status, answer := live.callAs(t, http.MethodGet, "/v1/project-repositories?project=PRIV", edgeIdentityToken(t, google, googleKey, edgeGoogleAccount), "", "")
	requirePRIVsRepositories(t, "the Google edge listener of PRIV", status, answer)
	status, answer = live.callAs(t, http.MethodGet, "/v1/project-repositories?project=PRIV", edgeIdentityToken(t, google, googleKey, "example-stranger@example-project.iam.gserviceaccount.com"), "", "")
	if status != http.StatusForbidden || answer["code"] != "NOT_AN_EDGE_LISTENER" {
		t.Fatalf("a Google account no entry names was answered %d %v, want 403 NOT_AN_EDGE_LISTENER", status, answer)
	}
	if calls := rig.dispatch.Calls(); calls != 1 {
		t.Fatalf("Dispatch was asked %d times, want 1", calls)
	}
}

func TestTheBrokerBinaryAnswersEdgeListenersBesideAPodAudienceList(t *testing.T) {
	t.Parallel()
	google := oidctest.New(t)
	googleKey := google.PublishKey(t, "google-key")
	rig := newEdgeRig(t)
	live := newPlainBroker(startBroker(t, brokerOptions{Binary: rig.binary, Env: rig.env(rig.repositories, []string{
		"BROKER_K8S_OIDC_AUDIENCE=" + podAudienceList,
		"BROKER_NATS_SERVICES=edge-listener/edge-g/PRIV=google:" + edgeGoogleAccount + " edge-listener/edge-a/PRIV=" + edgeListenerAccount,
		"BROKER_GOOGLE_OIDC_ISSUER=" + google.URL(), "BROKER_GOOGLE_OIDC_AUDIENCE=" + machineAudience,
	})}).Addr)
	status, answer := live.callAs(t, http.MethodGet, "/v1/project-repositories?project=PRIV",
		audienceToken(t, rig.cluster, rig.key, edgeListenerAccount, podAudienceOld, "", false), "", "")
	requirePRIVsRepositories(t, "the Kubernetes edge listener of PRIV, with its token of the second listed audience", status, answer)
	status, answer = live.callAs(t, http.MethodGet, "/v1/project-repositories?project=PRIV",
		edgeIdentityToken(t, google, googleKey, edgeGoogleAccount), "", "")
	requirePRIVsRepositories(t, "the Google edge listener of PRIV", status, answer)
}

func requirePRIVsRepositories(t *testing.T, who string, status int, answer map[string]any) {
	t.Helper()
	repositories, _ := answer["repositories"].([]any)
	if status != http.StatusOK || answer["project"] != "PRIV" || len(repositories) != 2 || repositories[0] != "acme/pub" || repositories[1] != "acme/two" {
		t.Fatalf("%s: answered %d %v, want 200 about PRIV with acme/pub and acme/two", who, status, answer)
	}
}

func edgeIdentityToken(t *testing.T, google *oidctest.Issuer, key *oidctest.Key, account string) string {
	t.Helper()
	claims := google.Claims(account, machineAudience)
	claims["email"] = account
	claims["email_verified"] = true
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	return google.Mint(t, key, claims)
}

type edgeRig struct {
	dispatch                   *projectaccesstest.Server
	cluster                    *oidctest.Issuer
	key                        *oidctest.Key
	binary, giveUp             string
	base, repositories, access []string
}

func newEdgeRig(t *testing.T) edgeRig {
	t.Helper()
	cluster := oidctest.New(t)
	rig := edgeRig{
		dispatch: projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
			"PRIV": {Visibility: "private", Repositories: []string{"acme/member"}, Resolved: []string{"acme/pub", "acme/two"}},
		}, nil),
		cluster: cluster,
		key:     cluster.PublishKey(t, "signing-key"),
	}
	rig.binary, rig.giveUp = brokerGivingUp(t)
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "dispatch-access-token")
	memorySecretsFile := filepath.Join(dir, "memory-secrets.json")
	for path, body := range map[string]string{tokenFile: rig.dispatch.Token + "\n", memorySecretsFile: `{"secrets": []}`} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rig.base = []string{
		"BROKER_DATABASE_URL=" + storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_K8S_OIDC_ISSUER=" + cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		rig.giveUp,
	}
	rig.repositories = []string{"BROKER_PROJECT_REPOSITORIES_URL=" + rig.dispatch.URL, "BROKER_PROJECT_REPOSITORIES_TOKEN_FILE=" + tokenFile}
	rig.access = []string{"BROKER_PROJECT_ACCESS_URL=" + rig.dispatch.URL, "BROKER_PROJECT_ACCESS_TOKEN_FILE=" + tokenFile}
	return rig
}

func (r edgeRig) env(more ...[]string) []string {
	env := append([]string{}, r.base...)
	for _, settings := range more {
		env = append(env, settings...)
	}
	return env
}

func natsCalloutEnv(t *testing.T, services string) []string {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, create func() (nkeys.KeyPair, error)) string {
		pair, err := create()
		if err != nil {
			t.Fatal(err)
		}
		seed, err := pair.Seed()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, append(seed, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	hub := "nats://" + testport.Refused(t)
	return []string{
		"BROKER_NATS_URLS=" + hub,
		"BROKER_NATS_LEGION_PROJECTS=PRIV",
		"BROKER_NATS_LISTENER_MACHINE_IDS=edge-a host-a",
		"BROKER_NATS_SEED_FILE=" + write("user.seed", nkeys.CreateUser),
		"BROKER_NATS_ISSUER_SEED_FILE=" + write("issuer.seed", nkeys.CreateAccount),
		"BROKER_NATS_XKEY_SEED_FILE=" + write("xkey.seed", nkeys.CreateCurveKeys),
		"BROKER_NATS_SERVICES=" + services,
		"BROKER_NATS_K8S_AUDIENCE=example-envoy-nats",
	}
}
