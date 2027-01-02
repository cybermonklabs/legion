package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cloud.google.com/go/kms/apiv1/kmspb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/sjawhar/envoy/cipherappops"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testgrpc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheBinaryCountsAnAppOperationWhoseCallerLeavesAsCancelled: a caller that closes its connection
// while the compiled broker waits on Cloud KMS for its App operation is counted cancelled, and the
// broker writes no failure line for it. The same caller's next operation, whose 429 GitHub cuts off,
// is the broker's failure: one ERROR line, counted failed, with GitHub's refusal and the unread body
// each written once as a warning. That second operation also shows that this test sees the failure
// line when there is one.
//
// The wait is on Cloud KMS because its client answers a cancel in words and not as a context error, so
// the broker knows the caller left only from the cancellation kmssign keeps beside those words.
// Control: have kmssign's signature drop that cancellation, and the first operation is counted failed
// with an ERROR line. A wait on GitHub's answer passes either way.
func TestTheBinaryCountsAnAppOperationWhoseCallerLeavesAsCancelled(t *testing.T) {
	t.Parallel()
	const (
		source      = "WIDGETS_APP"
		failureLine = "broker: GitHub App operation failed"
		served      = `outcome="served",code="HTTP_401",caller_class="account"`
		cancelled   = `outcome="cancelled",code="HTTP_503",caller_class="account"`
		failed      = `outcome="failed",code="HTTP_502",caller_class="account"`
	)

	routes := http.NewServeMux()
	routes.HandleFunc("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id": 123456}`)
	})
	routes.HandleFunc("POST /app/hook/deliveries/9/attempts", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	routes.HandleFunc("GET /app/installations/7", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"message":"You have exceeded`)
	})
	github := httptest.NewServer(routes)
	t.Cleanup(github.Close)

	kms, google := startFakeCloudKMS(t)
	secretsFile, err := json.Marshal(map[string]any{"secrets": []memory.Secret{
		policytest.TypeSecret(source, policy.OwnerShared, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS)),
	}})
	if err != nil {
		t.Fatal(err)
	}
	cluster := oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append([]string{
		giveUp,
		"BROKER_DATABASE_URL=" + storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + writeTempFile(t, "memory-secrets.json", secretsFile),
		"BROKER_PROFILES_FILE=" + profilesFile(t, policytest.ProfilesFile(policytest.AppProfile(source))),
		"BROKER_KMS_APP_SECRETS=" + source + "=" + policytest.FixtureKMSKeyVersion,
		"BROKER_K8S_OIDC_ISSUER=" + cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_API_ACCOUNTS=" + dispatchCaller + "=" + apiAccount,
		"BROKER_GITHUB_APP_OPERATIONS=" + dispatchCaller + "=" + source + ":123456",
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + github.URL,
	}, google.env()...)})
	caller := cipherappops.New("http://"+broker.Addr, staticAccount(accountToken(t, cluster, clusterKey, apiAccount)))
	caller.HTTP = brokerHTTP // A stand-in another test closes also closes http.DefaultTransport's idle connections.
	metricsAddr := broker.MetricsAddr(t)
	answers := func(total float64) map[string]float64 {
		t.Helper()
		return testwait.Until(t, fmt.Sprintf("the broker to count %v answers to its account's calls", total), func() (map[string]float64, bool) {
			counted, sum := map[string]float64{}, 0.0
			for labels, count := range scrapeMetric(t, metricsAddr, "broker_answers_total") {
				if strings.Contains(labels, `caller_class="account"`) {
					counted[labels] = count
					sum += count
				}
			}
			return counted, sum >= total
		})
	}

	// The boot signed the App's token to check the binding and reuses it for minutes. A redelivery
	// GitHub answers 401 drops it, so the next operation has Cloud KMS sign another.
	if answered, err := caller.RedeliverHookDelivery(testwait.Context(t), 9); err != nil || answered.Status != http.StatusUnauthorized {
		t.Fatalf("a redelivery GitHub answered 401 = %+v, %v; want GitHub's 401 carried", answered, err)
	}

	arrived, _ := kms.Hold(policytest.FixtureKMSKeyVersion)
	ctx, leave := context.WithCancel(testwait.Context(t))
	defer leave()
	left := make(chan error, 1)
	go func() {
		_, err := caller.GetInstallation(ctx, 7)
		left <- err
	}()
	testwait.Receive(t, "the operation to wait on Cloud KMS", arrived)
	leave()
	if err := testwait.Receive(t, "the caller to leave", left); !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller that left was answered %v; want it to have left before any answer", err)
	}
	if counted, want := answers(2), map[string]float64{served: 1, cancelled: 1}; !maps.Equal(counted, want) {
		t.Errorf("after an operation whose caller left, the counts are %v; want %v", counted, want)
	}
	awaitLogCaughtUp(t, broker)
	if lines := recordsWith(broker.Log(), failureLine, nil); len(lines) != 0 {
		t.Errorf("an operation whose caller left wrote %v; want no %q line", lines, failureLine)
	}

	var refused *cipherappops.RefusedError
	if _, err := caller.GetInstallation(testwait.Context(t), 7); !errors.As(err, &refused) || refused.Status != http.StatusBadGateway || refused.Code != "GITHUB_ANSWER_INCOMPLETE" {
		t.Fatalf("an operation whose 429 GitHub cut off = %v; want 502 GITHUB_ANSWER_INCOMPLETE", err)
	}
	if counted, want := answers(3), map[string]float64{served: 1, cancelled: 1, failed: 1}; !maps.Equal(counted, want) {
		t.Errorf("after an operation whose 429 GitHub cut off, the counts are %v; want %v", counted, want)
	}
	awaitLogCaughtUp(t, broker)
	for message, want := range map[string]map[string]any{
		failureLine:                      {"severity": "ERROR", "caller": dispatchCaller, "operation": "getInstallation"},
		githubrate.QuotaRefusalMsg:       {"severity": "WARNING", "app": "123456"},
		githubrate.QuotaInspectionGapMsg: {"severity": "WARNING", "app": "123456"},
	} {
		if lines := recordsWith(broker.Log(), message, nil); len(lines) != 1 || !carries(lines[0], want) {
			t.Errorf("the two operations wrote %v as their %q lines; want one, the second's, carrying %v", lines, message, want)
		}
	}
}

// startFakeCloudKMS serves a stand-in for Cloud KMS that signs with policytest.FixtureKMSKeyVersion,
// and answers it with the environment that has a broker's own Cloud KMS client reach it: the broker
// has no setting for that endpoint, so it dials cloudkms.googleapis.com through a proxy that leads
// here. The credentials are of a key made for this run, which no Google account holds.
func startFakeCloudKMS(t *testing.T) (*kmssigntest.Server, *fakeGoogle) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	// A service account's key signs the client's own token, so no token endpoint is asked for one.
	account, err := json.Marshal(map[string]string{
		"type":           "service_account",
		"project_id":     "example-project",
		"client_email":   "example-broker@example-project.iam.gserviceaccount.com",
		"private_key_id": "example-key",
		"private_key":    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	if err != nil {
		t.Fatal(err)
	}

	kms := kmssigntest.Start(t)
	kms.AddVersion(policytest.FixtureKMSKeyVersion, key)
	authority, leaf := fakeGoogleCertificate(t, "cloudkms.googleapis.com")
	server := grpc.NewServer(grpc.Creds(credentials.NewServerTLSFromCert(&leaf)))
	kmspb.RegisterKeyManagementServiceServer(server, kms)

	google := &fakeGoogle{
		credentialsFile: writeTempFile(t, "application_default_credentials.json", account),
		caFile:          writeTempFile(t, "kms-ca.pem", authority),
	}
	google.proxyURL = "http://" + startConnectProxy(t, google, testgrpc.Serve(t, server))
	return kms, google
}
