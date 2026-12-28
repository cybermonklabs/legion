package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest/podclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

func TestAnAccountProvesOnlyTheServiceItIsListedFor(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "signing-key")
	const (
		podAudience  = "example-broker-pod"
		service      = "example-service"
		otherService = "other-service"
		loginAccount = "system:serviceaccount:example-system:example-service-login"
		otherLogin   = "system:serviceaccount:other-system:other-service-login"
		accountA     = "system:serviceaccount:example:example-worker-a"
		accountB     = "system:serviceaccount:example-other:example-worker-b"
		accountD     = "system:serviceaccount:other:other-worker"
		secretName   = "SERVICE_KEY"
		otherSecret  = "OTHER_KEY"
	)
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	memorySecrets := `{"secrets": [
		{"name": "example/agent-secrets/service-key", "tags": {"owner": "` + service + `", "tier": "agent"}, "value": "service-value"},
		{"name": "example/agent-secrets/other-key", "tags": {"owner": "` + otherService + `", "tier": "agent"}, "value": "other-value"}
	]}`
	if err := os.WriteFile(memorySecretsFile, []byte(memorySecrets), 0o600); err != nil {
		t.Fatal(err)
	}

	binary, giveUp := brokerGivingUp(t)
	process := startBroker(t, brokerOptions{Binary: binary, Env: []string{
		giveUp,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + podAudience,
		"BROKER_SERVICE_LOGINS=" + service + "=" + loginAccount + " " + otherService + "=" + otherLogin,
		"BROKER_SERVICES=" + service + "=" + accountA + " " + service + "=" + accountB + " " + otherService + "=" + accountD,
	}})
	addr := process.Addr
	requireHealthy(t, addr)
	broker := testPods(t, "http://"+addr, podclient.IssuerTokens(t, issuer, podKey, podAudience))

	exampleLauncher := broker.LogIn(service, loginAccount)
	otherLauncher := broker.LogIn(otherService, otherLogin)

	t.Log("--- other-service's own pod, under its credential, is granted its secret")
	own := broker.Ask(broker.Enroll(otherLauncher, "pod-other-own", accountD), otherSecret)
	if own.State != "granted" || own.GrantID == nil || own.RecordID != nil || string(own.Approver) != "null" {
		t.Fatalf("other-service's own pod's request = %+v (approver %s), want granted with no record and approver null", own, own.Approver)
	}

	for who, c := range map[string]struct {
		by      podclient.Launcher
		runtime string
		account string
	}{
		"a pod under other-service's credential running as example-service's account A": {otherLauncher, "pod-other-as-a", accountA},
		"a pod under other-service's credential running as example-service's account B": {otherLauncher, "pod-other-as-b", accountB},
		"a pod under example-service's credential running as other-service's account":   {exampleLauncher, "pod-example-as-d", accountD},
	} {
		t.Logf("--- %s is refused", who)
		if status, code := broker.EnrollRefused(c.by, c.runtime, c.account); status != http.StatusForbidden || code != "POD_NOT_LAUNCHED" {
			t.Errorf("%s = %d %s, want 403 POD_NOT_LAUNCHED", who, status, code)
		}
	}
}
