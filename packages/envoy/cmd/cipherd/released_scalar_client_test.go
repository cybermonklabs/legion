package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/x509"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The driver is built inside a git archive of the actual released module, not linked to this
// checkout. testdata keeps its release-specific source out of ordinary package builds.
const releasedScalarClientVariable = "BROKER_TEST_RELEASED_CLIENT"

type releasedScalarClient struct {
	dir, commit, version string
}

type releasedScalarResult struct {
	Outcome string             `json:"outcome"`
	Caller  ciphertoken.Caller `json:"caller"`
}

func openReleasedScalarClient(t *testing.T) releasedScalarClient {
	t.Helper()
	dir, set := os.LookupEnv(releasedScalarClientVariable)
	if !set {
		t.Skipf("%s is unset. Build the released client on CI or an authorized build machine with bash packages/envoy/scripts/build-released-scalar-client.sh --previous-release --with-broker --out <empty-dir-under-TMPDIR>, then set %s=<dir>.", releasedScalarClientVariable, releasedScalarClientVariable)
	}
	if dir == "" {
		t.Fatalf("%s is set but empty", releasedScalarClientVariable)
	}
	read := func(name string) string {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("the released-client directory lacks %s: %v", name, err)
		}
		return strings.TrimSpace(string(body))
	}
	client := releasedScalarClient{dir: dir, commit: read("COMMIT"), version: read("RELEASE")}
	decoded, err := hex.DecodeString(client.commit)
	if err != nil || len(decoded) != 20 || !strings.HasPrefix(client.version, "legion-envoy-v") {
		t.Fatal("the released-client COMMIT or RELEASE stamp is invalid")
	}
	if info, err := os.Stat(filepath.Join(dir, "released-scalar-client")); err != nil || !info.Mode().IsRegular() {
		t.Fatal("the released-client directory lacks the released-scalar-client executable")
	}
	return client
}

// verify sends every credential through memory and the child's stdin pipe. Only the probe's
// nonsecret outcomes, caller identities and release stamp can reach test output.
func (c releasedScalarClient) verify(t *testing.T, brokerURL, accountToken string, key *ecdsa.PrivateKey, tokens ...string) []releasedScalarResult {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal("encode the fixture's signing key")
	}
	input, err := json.Marshal(struct {
		BrokerURL    string   `json:"broker_url"`
		AccountToken string   `json:"account_token"`
		KeyPKCS8     []byte   `json:"key_pkcs8"`
		Tokens       []string `json:"tokens"`
	}{brokerURL, accountToken, der, tokens})
	if err != nil {
		t.Fatal("encode the released client's input")
	}
	command := exec.CommandContext(testwait.Context(t), filepath.Join(c.dir, "released-scalar-client"))
	command.Stdin = bytes.NewReader(input)
	body, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("the released-client probe exited %v: %s", err, body)
	}
	var output struct {
		Commit  string                 `json:"commit"`
		Version string                 `json:"version"`
		Results []releasedScalarResult `json:"results"`
	}
	if err := json.Unmarshal(body, &output); err != nil {
		t.Fatalf("the released client returned no result JSON: %v", err)
	}
	if output.Commit != c.commit || output.Version != c.version || len(output.Results) != len(tokens) {
		t.Fatalf("the released client's stamp or result count disagrees with its build: commit=%s version=%s results=%d", output.Commit, output.Version, len(output.Results))
	}
	t.Logf("released scalar client version=%s commit=%s results=%s", output.Version, output.Commit, body)
	return output.Results
}

// TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer uses the released Verifier's real
// HTTP introspection and proof validation against a compiled candidate broker. A revoked token
// is the unaffected negative outcome. For the compatibility negative control, change the
// producer's old jkt member to another name: the released verifier refuses the live row and this
// same test fails, without changing the probe or its expected outcomes.
func TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer(t *testing.T) {
	t.Parallel()
	client := openReleasedScalarClient(t)
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	key := proofKey(t)
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	registrarToken := accountToken(t, cluster, clusterKey, registrarAccount)
	// Ordinary shared test builds suppress VCS metadata. This compatibility build needs the
	// serving binary's source revision and dirty flag, including under the negative overlay.
	binary := cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "broker-scalar-compatibility", Flags: []string{"-buildvcs=true"},
		Env: append(os.Environ(), "GOTOOLCHAIN=go1.27.3"),
	})
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatalf("read the serving candidate binary's build information: %v", err)
	}
	var revision string
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" || setting.Key == "vcs.modified" {
			t.Logf("candidate broker %s=%s", setting.Key, setting.Value)
			if setting.Key == "vcs.revision" {
				revision = setting.Value
			}
		}
	}
	if revision == "" {
		t.Fatal("the candidate binary has no VCS revision. Build this test from its repository checkout")
	}
	broker := startBroker(t, brokerOptions{Binary: binary, Env: exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds)})
	broker.Await(t, "token exchange")
	live := newLiveBroker(broker.Addr, key)
	const session, uid = "released-client-session", "released-client-pod"
	live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, uid), session, registrarToken)
	form := exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, uid), session)
	token := live.exchanged(t, form)
	ended := live.exchanged(t, form)
	live.revoked(t, ended, oauthwire.ExchangeClientID, apiToken)
	answer := live.introspected(t, token, apiToken)
	if !answer.Active || answer.ValidFor == nil || *answer.ValidFor != 8 {
		t.Fatalf("the candidate did not serve the expanded live answer: %+v", answer)
	}
	results := client.verify(t, live.base, apiToken, key, token, ended)
	want := ciphertoken.Caller{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}
	if results[0].Outcome != "verified" || !reflect.DeepEqual(results[0].Caller, want) {
		t.Errorf("the actual released verifier read the candidate's live answer as %+v, want verified with %+v", results[0], want)
	}
	if results[1].Outcome != "not_active" {
		t.Errorf("the actual released verifier read the revoked control as %s, want not_active", results[1].Outcome)
	}
}

// TestThePreviousScalarProducerResponse captures the actual previous producer response for the
// later strict-reader rollout check. It does not grant missing validity a compatibility fallback.
// Future releases can carry validity, so record its presence rather than pinning its absence.
// --with-broker builds this binary from the same released source as the client.
func TestThePreviousScalarProducerResponse(t *testing.T) {
	t.Parallel()
	client := openReleasedScalarClient(t)
	binary := filepath.Join(client.dir, "envoy-broker")
	if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() {
		t.Fatal("the released-client directory lacks envoy-broker. Rebuild with --with-broker to capture the actual old producer response")
	}
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds)})
	broker.Await(t, "token exchange")
	key := proofKey(t)
	live := newLiveBroker(broker.Addr, key)
	const session, uid = "old-producer-session", "old-producer-pod"
	live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, uid), session, accountToken(t, cluster, clusterKey, registrarAccount))
	token := live.exchanged(t, exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, uid), session))
	status, body := live.introspect(t, token, apiToken)
	if status != http.StatusOK || body["active"] != true || body["session"] != session {
		t.Fatalf("the previous producer response = %d %v, want its live session answer", status, body)
	}
	// Introspection contains no token, credential value or private key. Capture the previous
	// producer's real response members instead of deleting validity from a current answer.
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	_, hasValidity := body["valid_for"]
	t.Logf("previous scalar producer version=%s commit=%s validity_present=%t response=%s", client.version, client.commit, hasValidity, raw)
	result := client.verify(t, live.base, apiToken, key, token)
	if result[0].Outcome != "verified" {
		t.Errorf("the actual released verifier refused its own producer: %s", result[0].Outcome)
	}
}
