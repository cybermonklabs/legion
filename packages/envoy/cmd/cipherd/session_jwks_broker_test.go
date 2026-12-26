package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/kms/apiv1/kmspb"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"

	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const runningKeySetSecret = "GOOGLE_SESSION"

// runningKeySets is one deployment of the built broker: its environment, and the Google services
// its processes reach through a proxy, as they reach the real ones by name and over TLS.
type runningKeySets struct {
	*sessionKeySetRig
	env        []string
	thumbprint string
}

func newRunningKeySets(t *testing.T) *runningKeySets {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	kms := kmssigntest.Start(t)
	kms.AddVersion(verifierOne, key)
	fake := gcptest.NewFake(map[string]gcptest.Stored{keySetDestination: {NoVersion: true}})

	// A service account signs its own token. For a person's credentials these clients ask Google's
	// own token address, whatever address the file names.
	google := &fakeGoogle{credentialsFile: filepath.Join(t.TempDir(), "service-account.json")}
	gcptest.WriteServiceAccountFile(t, google.credentialsFile, "broker@example.iam.gserviceaccount.com", gcptest.StartGoogleTokenServer(t))
	caPEM, leaf := fakeGoogleCertificate(t, "secretmanager.googleapis.com", "cloudkms.googleapis.com")
	google.caFile = writeTempFile(t, "google-ca.pem", caPEM)
	server := grpc.NewServer(grpc.Creds(credentials.NewServerTLSFromCert(&leaf)), grpc.UnaryInterceptor(fake.Intercept))
	secretmanagerpb.RegisterSecretManagerServiceServer(server, fake)
	kmspb.RegisterKeyManagementServiceServer(server, kms)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	google.proxyURL = "http://" + startConnectProxy(t, google, listener.Addr().String())

	stored := &requesterStore{path: filepath.Join(t.TempDir(), "memory-secrets.json"), rows: []memory.Secret{
		requesterRow(runningKeySetSecret, policy.OwnerShared, policy.TierAgent, sessionValue(signingKid, verifierOne), map[string]string{
			policy.TagType: policy.TypeGoogleSession, policy.TagMaxGrant: requesterMaxGrant,
		}),
	}}
	stored.write(t)

	rig := &sessionKeySetRig{fake: fake, kms: kms, file: filepath.Join(t.TempDir(), "deployment.json")}
	rig.project(t, runningDeployment(firstCommit, digestOne))
	member := sha256.Sum256([]byte(`{"e":"AQAB","kty":"RSA","n":"` + base64.RawURLEncoding.EncodeToString(key.N.Bytes()) + `"}`))
	return &runningKeySets{
		sessionKeySetRig: rig,
		thumbprint:       base64.RawURLEncoding.EncodeToString(member[:]),
		env: append([]string{
			"BROKER_DATABASE_URL=" + storetest.URL(t),
			"BROKER_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_PUBLIC_URL=http://broker.test",
			"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL,
			"BROKER_SECRETS_STORE=memory",
			"BROKER_MEMORY_SECRETS_FILE=" + stored.path,
			"BROKER_GOOGLE_SESSION_SECRETS=" + runningKeySetSecret + "=" + verifierOne,
			runningKeySetting(runningKey(signingKid, verifierOne)),
			"BROKER_GOOGLE_SESSION_DEPLOYMENT=" + rig.file,
		}, google.env()...),
	}
}

func runningDeployment(commit, digest string) string {
	return `{"commit":"` + commit + `","publications":{"` + runningKeySetSecret + `":{"destination":"` + keySetDestination + `","pairs":"` + digest + `"}}}`
}

func runningKey(kid, version string) string {
	return `{"kid":"` + kid + `","kms_key_version":"` + version + `"}`
}

func runningKeySetting(keys ...string) string {
	return `BROKER_GOOGLE_SESSION_JWKS={"` + runningKeySetSecret + `":{"secret":"` + keySetDestination + `","keys":[` + strings.Join(keys, ",") + `]}}`
}

type keySetBroker struct {
	*brokerProcess
	started time.Time
	// failures is how many failed publications the test has caused.
	failures int
}

func (r *runningKeySets) start(t *testing.T, binary string, env ...string) *keySetBroker {
	t.Helper()
	started := time.Now()
	b := &keySetBroker{started: started, brokerProcess: startBroker(t, brokerOptions{Binary: binary, Env: append(r.env, env...)})}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the broker at %s logged:\n%s", b.Addr, b.Log())
		}
	})
	return b
}

func (b *keySetBroker) awaitLine(t *testing.T, message, severity string) map[string]any {
	t.Helper()
	var lines []map[string]any
	testwait.Eventually(t, fmt.Sprintf("the broker at %s to log %q at %s", b.Addr, message, severity), func() bool {
		lines = recordsWith(b.Log(), message, map[string]any{"secret": runningKeySetSecret, "severity": severity})
		return len(lines) != 0
	})
	return lines[0]
}

// awaitReceipts fails at the first failed publication that the test did not cause, so that a broker
// which cannot publish at all is not waited for.
func (b *keySetBroker) awaitReceipts(t *testing.T, n int) []map[string]any {
	t.Helper()
	var receipts []map[string]any
	testwait.Eventually(t, fmt.Sprintf("receipt %d of the broker at %s", n, b.Addr), func() bool {
		log := b.Log()
		if failures := recordsWith(log, KeySetUnpublishedMessage, nil); len(failures) > b.failures {
			t.Fatalf("the broker at %s reported %v before receipt %d; want %d failures", b.Addr, failures, n, b.failures)
		}
		receipts = recordsWith(log, KeySetVerifiedMessage, map[string]any{"secret": runningKeySetSecret})
		return len(receipts) >= n
	})
	return receipts
}

// receipt is the broker's nth and newest receipt, which only its start or a reread can have led to:
// one that comes after a policy refresh was due says nothing of either.
func (b *keySetBroker) receipt(t *testing.T, n int, outcome string) map[string]any {
	t.Helper()
	receipts := b.awaitReceipts(t, n)
	if waited := time.Since(b.started); waited >= policyRefresh {
		t.Fatalf("receipt %d of the broker at %s came %s after its start; a policy refresh, due every %s, may have led to it", n, b.Addr, waited, policyRefresh)
	}
	want := map[string]any{"destination": keySetDestination, "version": "1", "revision": firstCommit, "outcome": outcome}
	if len(receipts) != n || !carries(receipts[n-1], want) {
		t.Fatalf("the broker at %s logged the receipts %v; want %d, the last carrying %v", b.Addr, receipts, n, want)
	}
	return receipts[n-1]
}

func (b *keySetBroker) reread(t *testing.T) {
	t.Helper()
	if status, _, body := post(t, "http://"+b.Addr+"/v1/secrets/"+runningKeySetSecret+"/reread"); status != http.StatusAccepted {
		t.Fatalf("the reread at %s = %d %v; want 202", b.Addr, status, body)
	}
}

// requireVerified answers the unix second of the confirmation the broker exports.
func (b *keySetBroker) requireVerified(t *testing.T, version, pairs string) float64 {
	t.Helper()
	verified := scrapeMetric(t, b.MetricsAddr(t), verifiedMetric)
	at := verified[`secret="`+runningKeySetSecret+`",destination="`+keySetDestination+`",version="`+version+`",pairs="`+pairs+`"`]
	if len(verified) != 1 || at < float64(b.started.Unix()) || at > float64(time.Now().Unix()) {
		t.Fatalf("the broker at %s exports %s as %v; want version %s of %s, checked since its start", b.Addr, verifiedMetric, verified, version, pairs)
	}
	if failed := scrapeMetric(t, b.MetricsAddr(t), unpublishedMetric); len(failed) != 0 {
		t.Fatalf("the broker at %s exports %s as %v; want no failure", b.Addr, unpublishedMetric, failed)
	}
	return at
}

func TestRunningBrokersPublishAtTheirStartAndAtEachReread(t *testing.T) {
	t.Parallel()
	rig, binary := newRunningKeySets(t), buildBroker(t)

	asked := rig.start(t, binary)
	added := asked.receipt(t, 1, "added")
	// An operator finds the receipt by this name, so it is written out rather than read from the code.
	if added["message"] != "google_session_keys_verified" {
		t.Fatalf("the receipt is logged as %v; want google_session_keys_verified", added["message"])
	}
	keys := []any{map[string]any{"kid": signingKid, "kms_key_version": verifierOne, "thumbprint": rig.thumbprint}}
	if !reflect.DeepEqual(added["keys"], keys) {
		t.Fatalf("the receipt names the keys %v; want %v", added["keys"], keys)
	}
	peer := rig.start(t, binary)
	peer.receipt(t, 1, "unchanged")

	asked.reread(t)
	asked.receipt(t, 2, "unchanged")
	peer.receipt(t, 2, "unchanged")
	asked.requireVerified(t, "1", digestOne)
	peer.requireVerified(t, "1", digestOne)

	asked.Terminate(t)
	if err := asked.AwaitExit(t); err != nil {
		t.Fatalf("the broker at %s exited with %v after its SIGTERM; want 0:\n%s", asked.Addr, err, asked.Log())
	}
	rig.start(t, binary).receipt(t, 1, "unchanged")
	if n := rig.attempts(); n != 1 {
		t.Fatalf("three starts and a reread of one key set asked for %d adds; want one", n)
	}
}

// keySetUnit is the broker's second in the tests that wait for a policy refresh.
const keySetUnit = 50 * time.Millisecond

func TestARunningBrokerPublishesAtEachPolicyRefresh(t *testing.T) {
	t.Parallel()
	// The program that deploys this broker alerts after ten minutes without a confirmation, for two
	// refreshes, so a longer refresh here would raise that alert over a healthy broker.
	if policyRefresh != 5*time.Minute {
		t.Fatalf("the policy refresh is every %s; the missing-confirmation alert counts on five minutes", policyRefresh)
	}
	refresh := time.Duration(policyRefresh/time.Second) * keySetUnit
	rig := newRunningKeySets(t)
	broker := rig.start(t, buildBrokerWithTestTimeUnit(t), "BROKER_TEST_SECOND="+keySetUnit.String())

	broker.awaitReceipts(t, 1)
	first := time.Now()
	confirmed := broker.requireVerified(t, "1", digestOne)
	receipts := broker.awaitReceipts(t, 2)
	// The first receipt and the first refresh are both counted from the start of serving.
	if waited, apart := time.Since(broker.started), time.Since(first); waited < refresh || apart > refresh*3/2 {
		t.Fatalf("the second receipt came %s after the start and %s after the first; want one refresh, %s", waited, apart, refresh)
	}
	if !carries(receipts[0], map[string]any{"outcome": "added"}) || !carries(receipts[1], map[string]any{"outcome": "unchanged", "version": "1"}) {
		t.Fatalf("the broker logged the receipts %v; want version 1 added, then found unchanged", receipts)
	}
	// The missing-confirmation alert reads this time, so a check that finds nothing changed moves it.
	if again := broker.requireVerified(t, "1", digestOne); again-confirmed < (refresh / 2).Seconds() {
		t.Fatalf("the check one refresh later, %s, moved the confirmation from %.0f to %.0f; want the time of that check", refresh, confirmed, again)
	}
	if n := rig.attempts(); n != 1 {
		t.Fatalf("a start and a refresh of one key set asked for %d adds; want one", n)
	}
}

func TestARunningBrokerRecoversAtTheNextPolicyRefresh(t *testing.T) {
	t.Parallel()
	rig := newRunningKeySets(t)
	rig.refuse("AccessSecretVersion", codes.PermissionDenied)
	broker := rig.start(t, buildBrokerWithTestTimeUnit(t), "BROKER_TEST_SECOND="+keySetUnit.String())
	broker.awaitLine(t, KeySetUnpublishedMessage, "ERROR")
	broker.failures = 1

	rig.answer("AccessSecretVersion")
	if receipt := broker.awaitReceipts(t, 1)[0]; !carries(receipt, map[string]any{"version": "1", "outcome": "added"}) {
		t.Fatalf("the broker certified %v; want version 1 added with nobody asking for a reread", receipt)
	}
	broker.requireVerified(t, "1", digestOne)
	if n := rig.attempts(); n != 1 {
		t.Fatalf("%d adds were asked for; want one", n)
	}
}

// TestARunningBrokerThatARolloutHasMovedPastReportsNoFailure is one rotation: the projected file
// changes under a broker of the key set before, as the kubelet changes it, while a broker of the
// new key set starts. A broker that cannot read its deployment then fails beside the new one.
func TestARunningBrokerThatARolloutHasMovedPastReportsNoFailure(t *testing.T) {
	t.Parallel()
	rig, binary := newRunningKeySets(t), buildBroker(t)
	incoming, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rig.kms.AddVersion(verifierTwo, incoming)
	both := runningKeySetting(runningKey(signingKid, verifierOne), runningKey(incomingKid, verifierTwo))
	replaced := rig.start(t, binary)
	replaced.receipt(t, 1, "added")

	rig.project(t, runningDeployment(secondCommit, digestBoth))
	healthy := rig.start(t, binary, both)
	if receipt := healthy.awaitReceipts(t, 1)[0]; !carries(receipt, map[string]any{"version": "2", "revision": secondCommit, "outcome": "added"}) {
		t.Fatalf("the broker of the new key set certified %v; want version 2 added under %s", receipt, secondCommit)
	}
	healthy.reread(t)
	replaced.awaitLine(t, KeySetSupersededMessage, "INFO")
	for _, metric := range []string{verifiedMetric, unpublishedMetric} {
		if exported := scrapeMetric(t, replaced.MetricsAddr(t), metric); len(exported) != 0 {
			t.Fatalf("the broker the rollout has moved past exports %s as %v; want nothing", metric, exported)
		}
	}
	if failures, receipts := recordsWith(replaced.Log(), KeySetUnpublishedMessage, nil), replaced.awaitReceipts(t, 1); len(failures) != 0 || len(receipts) != 1 {
		t.Fatalf("the broker the rollout has moved past logged the failures %v and the receipts %v; want no failure and the one receipt from before", failures, receipts)
	}
	healthy.awaitReceipts(t, 2)
	healthy.requireVerified(t, "2", digestBoth)

	broken := rig.start(t, binary, both, "BROKER_GOOGLE_SESSION_DEPLOYMENT="+writeTempFile(t, "malformed.json", []byte(`{"commit":`)))
	broken.awaitLine(t, KeySetUnpublishedMessage, "ERROR")
	if failed := scrapeMetric(t, broken.MetricsAddr(t), unpublishedMetric); failed[`secret="`+runningKeySetSecret+`"`] != 1 {
		t.Fatalf("a broker that cannot read its deployment exports %s as %v; want its failure", unpublishedMetric, failed)
	}
	healthy.reread(t)
	healthy.awaitReceipts(t, 3)
	healthy.requireVerified(t, "2", digestBoth)
	if n := rig.attempts(); n != 2 {
		t.Fatalf("one rotation asked for %d adds; want one for each key set", n)
	}
}

func TestARunningBrokerRecoversFromARefusalWithoutARestart(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	for _, row := range []struct {
		name, method string
		adds         int
	}{
		{"a refused read of the destination", "AccessSecretVersion", 1},
		{"a refused write to the destination", "AddSecretVersion", 2},
		{"a refused read of the public key", "GetPublicKey", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRunningKeySets(t)
			rig.refuse(row.method, codes.PermissionDenied)
			broker := rig.start(t, binary)
			refused, _ := broker.awaitLine(t, KeySetUnpublishedMessage, "ERROR")["error"].(string)
			if !strings.Contains(refused, codes.PermissionDenied.String()) {
				t.Fatalf("the broker reported %q; want %s", refused, row.name)
			}
			broker.failures = 1
			if failed := scrapeMetric(t, broker.MetricsAddr(t), unpublishedMetric); failed[`secret="`+runningKeySetSecret+`"`] != 1 {
				t.Fatalf("after %s the broker exports %s as %v; want the secret's failure", row.name, unpublishedMetric, failed)
			}
			if verified := scrapeMetric(t, broker.MetricsAddr(t), verifiedMetric); len(verified) != 0 {
				t.Fatalf("after %s the broker exports %s as %v; want nothing verified", row.name, verifiedMetric, verified)
			}

			rig.answer(row.method)
			broker.reread(t)
			broker.receipt(t, 1, "added")
			broker.requireVerified(t, "1", digestOne)
			if n := rig.attempts(); n != row.adds {
				t.Fatalf("%d adds were asked for; want %d", n, row.adds)
			}
		})
	}
}
