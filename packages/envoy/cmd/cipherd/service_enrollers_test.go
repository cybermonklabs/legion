package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// TestADaemonLoginEnrolsAWorkerPodThatAsksAsItsService drives the REAL compiled broker on a real
// Postgres, over HTTP alone, on the settings Legion's worker split leaves: the daemon logs in as
// legion-daemon with its own token (BROKER_SERVICE_LOGINS), BROKER_SERVICES binds the workers'
// account to legion-worker and the cache's account to legion-cache and no account to
// legion-daemon, and BROKER_SERVICE_ENROLLERS=legion-daemon=legion-worker. The daemon's login
// enrols a worker pod, and that pod's request for an agent-tier secret legion-worker owns is
// granted at once, so the pod asks as legion-worker. The same login is refused
// 403 POD_NOT_LAUNCHED for a pod of legion-cache, which the setting does not list for
// legion-daemon. It proves the setting through the compiled broker's own reading of its
// environment and its wiring of both the enrolment (enroll.Service.ServiceEnrollers) and the
// request decision (requests.Machine.ServiceEnrollers): with the first unwired the worker pod's
// enrolment is refused, and with the second unwired its request is denied.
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
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	memorySecrets := `{"secrets": [
		{"name": "` + testSecretsPrefix + `worker-key", "tags": {"owner": "` + workerService + `", "tier": "agent"}, "value": "worker-value"}
	]}`
	if err := os.WriteFile(memorySecretsFile, []byte(memorySecrets), 0o600); err != nil {
		t.Fatal(err)
	}

	process := startBroker(t, brokerOptions{Env: []string{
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
	broker := podclient.Pods{T: t, Base: "http://" + addr, Token: podclient.IssuerTokens(t, issuer, podKey, podAudience)}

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
