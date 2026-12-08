//go:build multiprocess

// cmd/cipherd/epoch_multiprocess_test.go
// A raise of a Legion epoch on one broker process that drains the airlock of the other: two
// cmd/cipherd processes on one database (startBrokerFleet, the pair a Deployment of two replicas
// runs), each with its airlock bound to a GitHub stand-in on api.github.com (newMeterStand). A
// write of a grant at an epoch registers in the database the two processes share before its
// airlock sends a byte of it (epochfence.Register), so a raise that reaches the other process
// waits for it there (epochfence.Drain), which no handler driven in one process can show.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/epochfence"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// epochWriteProfile is the one profile of the row: one value token of the stand's App on
// acme-org, behind the github kind on api.github.com, which the service's pod is granted at once.
const epochWriteProfile = "EPOCH_WRITE"

// epochRaise is one raise's answer, as the daemon reads it.
type epochRaise struct {
	WaitedFor []string `json:"waited_for"`
}

// TestARaiseOnOneProcessWaitsForAnOlderWriteOnTheOther: a grant at epoch 4, asked for through
// process A by a pod its service's launcher login enrolled there, carries a POST through A's
// airlock, which the GitHub stand-in holds for 5 s. A raise to 5 sent to process B answers only
// after the stand answered A, within 21 s of the write's arrival, and names A's registered write
// in waited_for.
//
// The named control: make epochfence.Drain return at once, and the raise on B answers before the
// stand answers A, so this fails.
func TestARaiseOnOneProcessWaitsForAnOlderWriteOnTheOther(t *testing.T) {
	// Not parallel: it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (the raise within 21 s of the write it waits for).
	binary := buildBroker(t)
	stand := newMeterStand(t, map[string]int64{"acme-org": 7}, nil)
	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "signing-key")
	certFile, keyFile := airlockCAFiles(t)
	value, err := json.Marshal(policytest.TypeValue(policy.TypeGitHubApp))
	if err != nil {
		t.Fatal(err)
	}
	secrets := writeTempFile(t, "memory-secrets.json", []byte(`{"secrets": [{"name": "`+testSecretsPrefix+`meter-app",
		"tags": {"owner": "`+meterService+`", "tier": "agent", "`+policy.TagType+`": "`+policy.TypeGitHubApp+`", "`+policy.TagGitHubOwners+`": "acme-org", "`+policy.TagProxy+`": "github"},
		"value": `+string(value)+`}]}`))
	profiles := policytest.KindsFileOf(`[{"name": "github", "hosts": ["`+meterAPIHost+`"], "headers": ["authorization"], "ways": ["swap", "mint"]}]`,
		`{"name": "`+epochWriteProfile+`", "source": "METER_APP", "github": {"accounts": ["acme-org"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`)
	// Each setting below comes after the fleet's own and so takes their place (os/exec keeps a
	// variable's last value): the row's issuer, which verifies its service's and its pod's tokens,
	// its store, and the airlock to the stand.
	fleet := startBrokerFleet(t, binary, make([]time.Duration, 2),
		"BROKER_MEMORY_SECRETS_FILE="+secrets,
		"BROKER_K8S_OIDC_ISSUER="+issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE="+meterAudience,
		"BROKER_SERVICE_LOGINS="+meterService+"="+meterLoginAccount,
		"BROKER_SERVICES="+meterService+"="+meterPodAccount,
		"BROKER_PROFILES_FILE="+profilesFile(t, profiles),
		"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381",
		"BROKER_AIRLOCK_CA_CERT_FILE="+certFile,
		"BROKER_AIRLOCK_CA_KEY_FILE="+keyFile,
		"BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_AIRLOCK_TEST_RESOLVE="+meterAPIHost+"="+stand.github.Addr(),
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW="+meterAPIHost+":443",
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE="+stand.caFile,
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE="+stand.minting.URL(),
	)
	a, b := fleet.Clients[0], fleet.Clients[1]
	serviceToken := func() string { return issuer.Mint(t, podKey, issuer.Claims(meterLoginAccount, meterAudience)) }
	raise := func(client *ciphertest.Client, epoch string) (int, []byte) {
		return client.Req(t, http.MethodPost, "/v1/legion-epoch/raise", map[string]string{"Authorization": "Bearer " + serviceToken(), epochfence.Header: epoch}, nil)
	}

	// The service logs in through A, enrols its pod there, raises its fence to 4 and asks for the
	// profile at INFRA/4, which A grants at once and releases behind its airlock.
	launcherKey := proofKey(t)
	login, err := record.Sign(launcherKey, multiprocessPublicURL, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: "example-host-" + meterService, Service: meterService},
	}, "", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, body := a.Req(t, http.MethodPost, "/v1/launcher-credentials/token", nil, map[string]any{"token": serviceToken(), "request": login})
	var launcher struct {
		CredentialID string `json:"credential_id"`
	}
	if err := json.Unmarshal(body, &launcher); status != http.StatusOK || err != nil || launcher.CredentialID == "" {
		t.Fatalf("the service's token login through A = %d %s; want 200 with a credential_id", status, body)
	}
	sessionKey := proofKey(t)
	thumbprint, err := proof.Thumbprint(&sessionKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	claims := issuer.Claims(meterPodAccount, meterAudience)
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": "epoch-pod"}}
	status, body = a.Launcher(t, launcherKey, launcher.CredentialID, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": "epoch-pod", "thumbprint": thumbprint, "pod_token": issuer.Mint(t, podKey, claims),
	})
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	if err := json.Unmarshal(body, &enrolled); status != http.StatusCreated || err != nil || enrolled.EnrollmentID == "" {
		t.Fatalf("the pod's enrolment through A = %d %s; want 201 with an enrollment_id", status, body)
	}
	if status, body := raise(a, "INFRA/4"); status != http.StatusOK {
		t.Fatalf("the raise to INFRA/4 through A = %d %s; want 200", status, body)
	}
	asked, err := record.Sign(sessionKey, multiprocessPublicURL, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: epochWriteProfile, Actions: []string{"inject"}},
	}, "epoch-pod writes a commit status", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	signed, err := proof.Sign(sessionKey, enrolled.EnrollmentID, http.MethodPost, multiprocessPublicURL+"/v1/requests", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, body = a.Req(t, http.MethodPost, "/v1/requests", map[string]string{"Proof": signed, epochfence.Header: "INFRA/4"}, map[string]any{"request": asked, "session_id": nil})
	var granted struct {
		GrantID *string `json:"grant_id"`
	}
	if err := json.Unmarshal(body, &granted); status != http.StatusOK || err != nil || granted.GrantID == nil {
		t.Fatalf("the pod's request for %s at INFRA/4 through A = %d %s; want a grant at once", epochWriteProfile, status, body)
	}
	status, body = a.Session(t, sessionKey, enrolled.EnrollmentID, http.MethodPost, "/v1/grants/"+*granted.GrantID+"/values", nil)
	var release struct {
		Airlock *struct {
			ProxyPassword string `json:"proxy_password"`
			Names         map[string]struct {
				Slots map[string]string `json:"slots"`
			} `json:"names"`
		} `json:"airlock"`
	}
	if err := json.Unmarshal(body, &release); status != http.StatusOK || err != nil || release.Airlock == nil || release.Airlock.Names[epochWriteProfile].Slots[requests.SlotValue] == "" {
		t.Fatalf("the release of grant %s through A = %d %s; want its placeholder behind the airlock", *granted.GrantID, status, body)
	}
	placeholder := release.Airlock.Names[epochWriteProfile].Slots[requests.SlotValue]

	// The command's POST through A's airlock, which the stand holds.
	certificate, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	trust := x509.NewCertPool()
	if !trust.AppendCertsFromPEM(certificate) {
		t.Fatalf("the airlock authority's certificate did not parse: %s", certFile)
	}
	proxyURL, err := url.Parse("http://agent:" + release.Airlock.ProxyPassword + "@" + airlockProxyAddr(t, fleet.Processes[0]))
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the proxy URL, which holds the grant's password, does not parse")
	}
	command := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{RootCAs: trust, MinVersion: tls.VersionTLS12}}}
	const heldPath = "/repos/acme-org/widgets/statuses/epoch-held"
	held := stand.holdCall(heldPath)
	written := make(chan string, 1)
	go func() {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "https://"+meterAPIHost+heldPath, strings.NewReader(`{"state": "pending"}`))
		if err != nil {
			written <- err.Error()
			return
		}
		request.Header.Set("Authorization", "Bearer "+placeholder)
		answer, err := command.Do(request)
		if err != nil {
			written <- err.Error()
			return
		}
		_, _ = io.Copy(io.Discard, answer.Body)
		_ = answer.Body.Close()
		written <- answer.Status + " " + answer.Header.Get("Cipher-Proxy-Forwarded")
	}()
	testwait.Receive(t, "A's POST to reach the GitHub stand-in", held.arrived)
	arrived := time.Now()
	db := fleet.database(t)
	rows, err := db.Query(context.Background(), `select id::text from legion_epoch_writes where not answered`)
	if err != nil {
		t.Fatalf("read the registered writes: %v", err)
	}
	registered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(registered) != 1 {
		t.Fatalf("the writes registered while A's POST is held = %v, %v; want one, A's", registered, err)
	}

	// The stand answers A 5 s after the POST arrived, while the raise to 5 waits on B.
	var releasedAt atomic.Int64
	go func() {
		testwait.Pause(time.Until(arrived.Add(5 * time.Second)))
		releasedAt.Store(time.Now().UnixNano())
		close(held.release)
	}()
	status, body = raise(b, "INFRA/5")
	answeredAt := time.Now()
	released := releasedAt.Load()
	if status != http.StatusOK {
		t.Fatalf("the raise to INFRA/5 through B = %d %s; want 200", status, body)
	}
	if released == 0 || answeredAt.Before(time.Unix(0, released)) {
		t.Fatalf("the raise to INFRA/5 through B answered at %s, %s after A's POST reached the stand, before the stand answered it (%v): it waited for no older write", answeredAt, answeredAt.Sub(arrived), released != 0)
	}
	if waited := answeredAt.Sub(arrived); waited > 21*time.Second {
		t.Errorf("the raise answered %s after A's POST reached the stand; want within 21 s", waited)
	}
	var raised epochRaise
	if err := json.Unmarshal(body, &raised); err != nil || !slices.Equal(raised.WaitedFor, registered) {
		t.Errorf("the raise's answer %s names waited_for %v (%v); want A's write %v", body, raised.WaitedFor, err, registered)
	}
	if answer := testwait.Receive(t, "A's POST to be answered", written); !strings.HasSuffix(answer, " true") {
		t.Errorf("A's POST was answered %q; want the stand's own answer, carried (Cipher-Proxy-Forwarded: true)", answer)
	}
	if left := countRows(t, db, `select count(*) from legion_epoch_writes`); left != 0 {
		t.Errorf("the table holds %d writes after the raise; want none, the drain deleting the one it waited for", left)
	}
}
