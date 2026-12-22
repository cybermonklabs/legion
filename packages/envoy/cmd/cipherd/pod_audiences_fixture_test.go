// Broker fixtures for tests of projected tokens and the NATS auth service.
package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testport"
)

// edgeListenerAccount is the ServiceAccount whose token the NATS auth service admits as an edge.
const edgeListenerAccount = "system:serviceaccount:example-ns:example-edge-listener"

// edgeRig holds the project access stand-in and the cluster issuer used by the audience tests.
type edgeRig struct {
	dispatch     *projectaccesstest.Server
	cluster      *oidctest.Issuer
	key          *oidctest.Key
	base, access []string
}

func newEdgeRig(t *testing.T) edgeRig {
	t.Helper()
	cluster := oidctest.New(t)
	rig := edgeRig{
		dispatch: projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
			"PRIV": {Visibility: "private"},
		}, nil),
		cluster: cluster,
		key:     cluster.PublishKey(t, "signing-key"),
	}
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
	}
	rig.access = []string{"BROKER_PROJECT_ACCESS_URL=" + rig.dispatch.URL, "BROKER_PROJECT_ACCESS_TOKEN_FILE=" + tokenFile}
	return rig
}

// env is a broker's environment: the rig's base settings, then each of more in turn.
func (r edgeRig) env(more ...[]string) []string {
	env := append([]string{}, r.base...)
	for _, settings := range more {
		env = append(env, settings...)
	}
	return env
}

// natsCalloutEnv is the NATS auth service's settings for a broker whose hub is not up: an address
// that refuses every dial (the service connects in the background and retries), the three seeds,
// and services as BROKER_NATS_SERVICES, for the cluster audience a service's NATS token carries.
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
	// A port the test holds and nothing listens on, so nothing answers there: a closed listener's
	// port is any process's to take.
	hub := "nats://" + testport.Refused(t)
	return []string{
		"BROKER_NATS_URLS=" + hub,
		"BROKER_NATS_SEED_FILE=" + write("user.seed", nkeys.CreateUser),
		"BROKER_NATS_ISSUER_SEED_FILE=" + write("issuer.seed", nkeys.CreateAccount),
		"BROKER_NATS_XKEY_SEED_FILE=" + write("xkey.seed", nkeys.CreateCurveKeys),
		"BROKER_NATS_SERVICES=" + services,
		"BROKER_NATS_K8S_AUDIENCE=example-envoy-nats",
	}
}
