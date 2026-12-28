package main

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest/podclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

func TestADaemonLoginEnrolsAWorkerPodThatAsksAsItsService(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "signing-key")
	const (
		podAudience   = "example-broker-pod"
		daemonService = "legion-daemon"
		workerService = "legion-worker"
		cacheService  = "legion-cache"
		daemonLogin   = "system:serviceaccount:legion-system:legion-daemon-legion"
		workerAccount = "system:serviceaccount:legion:legion-worker"
		cacheAccount  = "system:serviceaccount:legion:legion-cache"
		secretName    = "WORKER_KEY"
	)
	memorySecretsFile := writeTempFile(t, "memory-secrets.json", []byte(`{"secrets": [
		{"name": "`+testSecretsPrefix+`worker-key", "tags": {"owner": "`+workerService+`", "tier": "agent"}, "value": "worker-value"}
	]}`))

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
		"BROKER_SERVICE_LOGINS=" + daemonService + "=" + daemonLogin,
		"BROKER_SERVICES=" + workerService + "=" + workerAccount + " " + cacheService + "=" + cacheAccount,
		"BROKER_SERVICE_ENROLLERS=" + daemonService + "=" + workerService,
	}})
	addr := process.Addr
	requireHealthy(t, addr)
	broker := testPods(t, "http://"+addr, podclient.IssuerTokens(t, issuer, podKey, podAudience))

	daemon := broker.LogIn(daemonService, daemonLogin)

	t.Log("--- the daemon's login enrols a worker pod, which is granted legion-worker's secret")
	worker := broker.Ask(broker.Enroll(daemon, "pod-worker", workerAccount), secretName)
	if worker.State != "granted" || worker.GrantID == nil || worker.RecordID != nil || string(worker.Approver) != "null" {
		t.Fatalf("the worker pod's request = %+v (approver %s), want granted with no record and approver null", worker, worker.Approver)
	}

	t.Log("--- the daemon's login is refused a legion-cache pod")
	if status, code := broker.EnrollRefused(daemon, "pod-cache", cacheAccount); status != http.StatusForbidden || code != "POD_NOT_LAUNCHED" {
		t.Errorf("a legion-cache pod under the daemon's login = %d %s, want 403 POD_NOT_LAUNCHED", status, code)
	}
}
