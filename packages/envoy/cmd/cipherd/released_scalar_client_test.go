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
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The driver is built inside a git archive of the actual released module, not linked to this
// checkout. testdata keeps its release-specific source out of ordinary package builds.
const releasedScalarClientVariable = "BROKER_TEST_RELEASED_CLIENT"

// scalarCaptureVariable names the directory both tests write their scalar captures into, one JSON
// file per shape. Unset, they write nothing.
const scalarCaptureVariable = "BROKER_TEST_SCALAR_CAPTURE_DIR"

// scalarCaptureRequest is the request whose answer every capture records.
const scalarCaptureRequest = "POST /v1/oauth/introspect"

type releasedScalarClient struct {
	dir, commit, version string
}

// releasedScalarResult is one token's result as the probe prints it: the release's outcome, the
// caller its Verifier read, and that Verifier's own Lapsed judgment of the caller.
type releasedScalarResult struct {
	Outcome string             `json:"outcome"`
	Caller  ciphertoken.Caller `json:"caller"`
	Lapsed  bool               `json:"lapsed"`
}

func openReleasedScalarClient(t *testing.T) releasedScalarClient {
	t.Helper()
	dir, set := os.LookupEnv(releasedScalarClientVariable)
	if !set {
		t.Skipf("%s is unset. Build the released client on CI or an authorized build machine with bash packages/envoy/scripts/build-released-scalar-client.sh (--previous-release | --commit <deployed release tag>) --with-broker --out <empty-dir-under-TMPDIR>, then set %s=<dir>.", releasedScalarClientVariable, releasedScalarClientVariable)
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

// candidateBroker builds this tree's broker and answers its path and vcs.revision, the candidate
// commit every capture names. Ordinary shared test builds suppress VCS metadata. This
// compatibility build needs the serving binary's source revision and dirty flag, including under
// the negative overlay. GOTOOLCHAIN=auto lets go.mod and go.work choose the toolchain. Both tests
// ask for the same build, so cmdtest builds it once per test process.
func candidateBroker(t *testing.T) (binary, revision string) {
	t.Helper()
	binary = cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "broker-scalar-compatibility", Flags: []string{"-buildvcs=true"},
		Env: append(os.Environ(), "GOTOOLCHAIN=auto"),
	})
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatalf("read the serving candidate binary's build information: %v", err)
	}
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
	return binary, revision
}

// releasedSession logs who's machine host in through the broker at addr under a key of its own, as
// devBoxSession does, and trades that login for a session token under the session name host. It
// answers the key beside the token, because the released probe signs that key's proofs for it.
func releasedSession(t *testing.T, addr, apiToken, who, host string) (*ecdsa.PrivateKey, string) {
	t.Helper()
	key := proofKey(t)
	live := newLiveBroker(addr, key)
	machine, _ := live.machineLoginAs(t, key, apiToken, who, host)
	return key, live.exchanged(t, machineTrade(machine, host, ""))
}

// stopBroker stops broker and waits for it to exit. A broker started next on the same database
// asks Dispatch afresh about each person, rather than serving a hold answer this one cached.
func stopBroker(t *testing.T, broker *brokerProcess) {
	t.Helper()
	broker.Terminate(t)
	if err := broker.AwaitExit(t); err != nil {
		t.Fatalf("stop the broker: %v", err)
	}
}

// scalarObservation is one scalar introspection: the moment the test sent the request, read just
// before it left, and the status and whole decoded body that came back.
type scalarObservation struct {
	sent   time.Time
	status int
	body   map[string]any
}

// observeScalar introspects token as the caller whose ServiceAccount token is bearer, and keeps
// when it sent the request. It holds the answer to nothing: the caller checks each shape.
func observeScalar(t *testing.T, live *liveBroker, token, bearer string) scalarObservation {
	t.Helper()
	sent := time.Now()
	status, body := live.introspect(t, token, bearer)
	return scalarObservation{sent: sent, status: status, body: body}
}

// validityPresent is whether the answer carries valid_for at all, whatever its value.
func (o scalarObservation) validityPresent() bool {
	_, present := o.body["valid_for"]
	return present
}

// scalarCaptures writes one test's captures into dir, named <prefix>-<shape>.json, each with that
// test's producer and candidate stamps. An empty dir writes nothing.
type scalarCaptures struct {
	dir, prefix, producerRelease, producerCommit, candidateCommit string
}

// openScalarCaptures reads BROKER_TEST_SCALAR_CAPTURE_DIR, which must name a directory when set.
func openScalarCaptures(t *testing.T, prefix, producerRelease, producerCommit, candidateCommit string) scalarCaptures {
	t.Helper()
	dir, set := os.LookupEnv(scalarCaptureVariable)
	if set && dir == "" {
		t.Fatalf("%s is set but empty", scalarCaptureVariable)
	}
	if dir != "" {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Fatalf("%s=%s is not a directory: %v", scalarCaptureVariable, dir, err)
		}
	}
	return scalarCaptures{dir: dir, prefix: prefix, producerRelease: producerRelease, producerCommit: producerCommit, candidateCommit: candidateCommit}
}

// write records one shape's observation, mode 0600; each caller writes a shape once its checks
// pass. The response is the whole decoded introspection body, which holds no token, caller
// credential, proof or key.
func (c scalarCaptures) write(t *testing.T, shape string, observed scalarObservation) {
	t.Helper()
	if c.dir == "" {
		return
	}
	raw, err := json.MarshalIndent(struct {
		ProducerRelease string         `json:"producer_release"`
		ProducerCommit  string         `json:"producer_commit"`
		CandidateCommit string         `json:"candidate_commit"`
		Shape           string         `json:"shape"`
		Request         string         `json:"request"`
		SentUnix        float64        `json:"sent_unix"`
		HTTPStatus      int            `json:"http_status"`
		ValidityPresent bool           `json:"validity_present"`
		Response        map[string]any `json:"response"`
	}{
		c.producerRelease, c.producerCommit, c.candidateCommit, shape, scalarCaptureRequest,
		float64(observed.sent.UnixNano()) / float64(time.Second), observed.status, observed.validityPresent(), observed.body,
	}, "", "  ")
	if err != nil {
		t.Fatalf("encode the %s capture: %v", shape, err)
	}
	path := filepath.Join(c.dir, c.prefix+"-"+shape+".json")
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatalf("write the %s capture: %v", shape, err)
	}
	// WriteFile keeps the mode of a file already there, and the umask can narrow a new one.
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("make the %s capture mode 0600: %v", shape, err)
	}
}

// requireBeforeDeadline fails t as late, not wrong, once the clock has reached deadline's whole
// second: an observation that ended after it no longer shows a deadline still ahead.
func requireBeforeDeadline(t *testing.T, deadline time.Time, observation string) {
	t.Helper()
	if now := time.Now(); !now.Before(time.Unix(deadline.Unix(), 0)) {
		t.Fatalf("the %s did not happen in time: setup or the request was late; it ended at %s, at or after not_held_until %d", observation, now.Format(time.RFC3339Nano), deadline.Unix())
	}
}

// requireFutureDeadline holds the release to its reading of a not-held answer whose deadline is
// still ahead: verified as who, not held, NotHeldUntil at the deadline's whole second, not lapsed.
func requireFutureDeadline(t *testing.T, result releasedScalarResult, who string, deadline time.Time) {
	t.Helper()
	if result.Outcome != "verified" || result.Caller.Person != who || result.Caller.Held ||
		!result.Caller.NotHeldUntil.Equal(time.Unix(deadline.Unix(), 0)) || result.Lapsed {
		t.Errorf("the actual released verifier read the future deadline as %+v, want verified as %s, not held, NotHeldUntil %d and not lapsed", result, who, deadline.Unix())
	}
}

// requireHeld holds the release to its reading of a held answer: verified as who, Held set, not
// lapsed. The Envoy listener refuses a held caller after verification; the Verifier does not.
func requireHeld(t *testing.T, result releasedScalarResult, who string) {
	t.Helper()
	if result.Outcome != "verified" || result.Caller.Person != who || !result.Caller.Held || result.Lapsed {
		t.Errorf("the actual released verifier read the held answer as %+v, want verified as %s with Held set and not lapsed", result, who)
	}
}

// TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer uses the released Verifier's real
// HTTP introspection and proof validation against a compiled candidate broker. A revoked token
// is the unaffected negative outcome. For the compatibility negative control, change the
// producer's old jkt member to another name: the released verifier refuses the live row and this
// same test fails, without changing the probe or its expected outcomes.
//
// The person rows hold the release to what it did before validity, against the same candidate
// binary on a second database, with the project-access check on and, once each person has logged
// in, a deadline required, as an IAP deployment's broker runs. A future not-held deadline verifies,
// names that deadline's whole second and is not lapsed. A held person verifies with Held set: the
// listener refuses a held caller after verification, not the verifier. A passed deadline verifies
// and the release's own Lapsed judges it lapsed, so no reader of that release takes it for a fresh
// admission.
func TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer(t *testing.T) {
	t.Parallel()
	const heldPerson, deadlinePerson, passedPerson = "ivy@example.com", "dan@example.com", "lee@example.com"
	client := openReleasedScalarClient(t)
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	key := proofKey(t)
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	registrarToken := accountToken(t, cluster, clusterKey, registrarAccount)
	binary, revision := candidateBroker(t)
	captures := openScalarCaptures(t, "candidate", "candidate", revision, revision)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds)})
	broker.Await(t, "token exchange")
	live := newLiveBroker(broker.Addr, key)
	const session, uid = "released-client-session", "released-client-pod"
	live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, uid), session, registrarToken)
	form := exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, uid), session)
	token := live.exchanged(t, form)
	ended := live.exchanged(t, form)
	live.revoked(t, ended, oauthwire.ExchangeClientID, apiToken)
	// introspected's own checks, made here so the capture keeps the request's send time and body.
	sent := time.Now()
	status, answer, body := live.scalarAnswer(t, token, apiToken)
	if status != http.StatusOK {
		t.Fatalf("introspection by the listed API account = %d %v, want 200", status, body)
	}
	if answer.ExpiresAt <= time.Now().Unix() {
		t.Errorf("introspection answered exp %d, which is not in the future", answer.ExpiresAt)
	}
	if !answer.Active || answer.ValidFor == nil || *answer.ValidFor != 8 {
		t.Fatalf("the candidate did not serve the expanded live answer: %+v", answer)
	}
	captures.write(t, "live", scalarObservation{sent: sent, status: status, body: body})
	results := client.verify(t, live.base, apiToken, key, token, ended)
	want := ciphertoken.Caller{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}
	if results[0].Outcome != "verified" || !reflect.DeepEqual(results[0].Caller, want) {
		t.Errorf("the actual released verifier read the candidate's live answer as %+v, want verified with %+v", results[0], want)
	}
	if results[1].Outcome != "not_active" {
		t.Errorf("the actual released verifier read the revoked control as %s, want not_active", results[1].Outcome)
	}

	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{
		heldPerson: projectaccess.MemberFull, deadlinePerson: projectaccess.MemberFull, passedPerson: projectaccess.MemberFull,
	})
	gateEnv := projectAccessEnv(t, storetest.URL(t), cluster, github, dispatch)
	gate := startBroker(t, brokerOptions{Binary: binary, Env: gateEnv})
	gate.Await(t, "token exchange")
	heldKey, heldToken := releasedSession(t, gate.Addr, apiToken, heldPerson, "released-client-ivy")
	deadlineKey, deadlineToken := releasedSession(t, gate.Addr, apiToken, deadlinePerson, "released-client-dan")
	passedKey, passedToken := releasedSession(t, gate.Addr, apiToken, passedPerson, "released-client-lee")
	// Each login asked the hold gate about its person. A fresh process reads each changed hold
	// decision instead of sleeping out the cache.
	stopBroker(t, gate)
	dispatch.SetHeld(heldPerson, true)
	gate = startBroker(t, brokerOptions{Binary: binary, Env: append(gateEnv, "BROKER_HOLD_REQUIRES_DEADLINE=true")})
	gate.Await(t, "token exchange")
	gated := newPlainBroker(gate.Addr)
	// Set the deadline after boot, before this process's first read of this person.
	deadline := time.Now().Add(6 * time.Second)
	dispatch.SetNotHeldUntil(deadlinePerson, deadline)
	status, answer, _ = gated.scalarAnswer(t, deadlineToken, apiToken)
	requireBeforeDeadline(t, deadline, "candidate's future-deadline answer")
	if status != http.StatusOK || !answer.Active || answer.Held || answer.NotHeldUntil != deadline.Unix() {
		t.Fatalf("the future deadline = %d %+v, want active, not held and not_held_until %d", status, answer, deadline.Unix())
	}
	results = client.verify(t, gated.base, apiToken, deadlineKey, deadlineToken)
	requireBeforeDeadline(t, deadline, "released verifier's reading of the future deadline")
	requireFutureDeadline(t, results[0], deadlinePerson, deadline)
	status, answer, _ = gated.scalarAnswer(t, heldToken, apiToken)
	if status != http.StatusOK || !answer.Active || !answer.Held {
		t.Fatalf("the held person's token = %d %+v, want active and held", status, answer)
	}
	requireHeld(t, client.verify(t, gated.base, apiToken, heldKey, heldToken)[0], heldPerson)

	// A fresh gate reads Dispatch's already-passed deadline without waiting for wall time.
	stopBroker(t, gate)
	dispatch.SetNotHeldUntil(passedPerson, time.Now().Add(-time.Hour))
	gate = startBroker(t, brokerOptions{Binary: binary, Env: append(gateEnv, "BROKER_HOLD_REQUIRES_DEADLINE=true")})
	gate.Await(t, "token exchange")
	gated = newPlainBroker(gate.Addr)
	status, answer, _ = gated.scalarAnswer(t, passedToken, apiToken)
	if status != http.StatusOK || !answer.Active || answer.Held || answer.NotHeldUntil != oauthwire.NotHeldUntilPassed || answer.ValidFor == nil || *answer.ValidFor != 0 {
		t.Fatalf("the passed deadline = %d %+v, want active, not held, not_held_until %d and explicit valid_for 0", status, answer, oauthwire.NotHeldUntilPassed)
	}
	passed := client.verify(t, gated.base, apiToken, passedKey, passedToken)[0]
	if passed.Outcome != "verified" || passed.Caller.Person != passedPerson || !passed.Lapsed {
		t.Errorf("the actual released verifier read the passed deadline as %+v, want verified as %s and lapsed: a reader of that release must never take it for a fresh admission", passed, passedPerson)
	}
}

// TestThePreviousScalarProducerResponse captures the actual previous producer's answers for the
// later strict-reader rollout check: live, inactive (a revoked token), held, and a future not-held
// deadline, from the released broker with the project-access check on. It does not grant missing
// validity a compatibility fallback. Future releases can carry validity, so record its presence
// rather than pinning its absence. The released verifier then reads its own producer's live, held
// and deadline answers as it reads the candidate's: verified, held caller reported held, and the
// future deadline not lapsed. --with-broker builds this binary from the same released source as
// the client.
func TestThePreviousScalarProducerResponse(t *testing.T) {
	t.Parallel()
	const heldPerson, deadlinePerson = "ivy@example.com", "dan@example.com"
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
	_, revision := candidateBroker(t)
	captures := openScalarCaptures(t, "previous", client.version, client.commit, revision)
	// The pod's entry names the project for its person, so Dispatch must show it to them.
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		project: {Visibility: "private", Owner: person},
	}, map[string]string{
		person: projectaccess.MemberFull, heldPerson: projectaccess.MemberFull, deadlinePerson: projectaccess.MemberFull,
	})
	env := projectAccessEnv(t, databaseURL, cluster, github, dispatch)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: env})
	broker.Await(t, "token exchange")
	key := proofKey(t)
	live := newLiveBroker(broker.Addr, key)
	const session, uid = "old-producer-session", "old-producer-pod"
	live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, uid), session, accountToken(t, cluster, clusterKey, registrarAccount))
	form := exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, uid), session)
	token := live.exchanged(t, form)
	ended := live.exchanged(t, form)
	live.revoked(t, ended, oauthwire.ExchangeClientID, apiToken)
	heldKey, heldToken := releasedSession(t, broker.Addr, apiToken, heldPerson, "old-producer-ivy")
	deadlineKey, deadlineToken := releasedSession(t, broker.Addr, apiToken, deadlinePerson, "old-producer-dan")
	// Introspection contains no token, credential value or private key. Capture the previous
	// producer's real response members instead of deleting validity from a current answer.
	captured := func(shape string, observed scalarObservation) {
		t.Helper()
		raw, err := json.Marshal(observed.body)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("previous scalar producer shape=%s version=%s commit=%s validity_present=%t response=%s", shape, client.version, client.commit, observed.validityPresent(), raw)
		captures.write(t, shape, observed)
	}

	observed := observeScalar(t, live, token, apiToken)
	if observed.status != http.StatusOK || observed.body["active"] != true || observed.body["session"] != session {
		t.Fatalf("the previous producer response = %d %v, want its live session answer", observed.status, observed.body)
	}
	captured("live", observed)
	observed = observeScalar(t, live, ended, apiToken)
	if observed.status != http.StatusOK || len(observed.body) != 1 || observed.body["active"] != false {
		t.Fatalf("the previous producer's revoked token = %d %v, want 200 with exactly {\"active\": false}", observed.status, observed.body)
	}
	captured("inactive", observed)
	want := ciphertoken.Caller{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}
	if result := client.verify(t, live.base, apiToken, key, token)[0]; result.Outcome != "verified" || !reflect.DeepEqual(result.Caller, want) || result.Lapsed {
		t.Errorf("the actual released verifier read its own producer's live answer as %+v, want verified with %+v and not lapsed", result, want)
	}

	// Each login asked the hold gate about its person. A fresh process reads each changed hold
	// decision instead of sleeping out the cache.
	stopBroker(t, broker)
	dispatch.SetHeld(heldPerson, true)
	broker = startBroker(t, brokerOptions{Binary: binary, Env: env})
	broker.Await(t, "token exchange")
	gated := newPlainBroker(broker.Addr)
	// Set the deadline after boot, before this process's first read of this person.
	deadline := time.Now().Add(6 * time.Second)
	dispatch.SetNotHeldUntil(deadlinePerson, deadline)
	observed = observeScalar(t, gated, deadlineToken, apiToken)
	requireBeforeDeadline(t, deadline, "previous producer's future-deadline answer")
	if observed.status != http.StatusOK || observed.body["active"] != true || observed.body["held"] == true || observed.body["not_held_until"] != float64(deadline.Unix()) {
		t.Fatalf("the previous producer's future deadline = %d %v, want active, not held and not_held_until %d", observed.status, observed.body, deadline.Unix())
	}
	captured("deadline", observed)
	results := client.verify(t, gated.base, apiToken, deadlineKey, deadlineToken)
	requireBeforeDeadline(t, deadline, "released verifier's reading of its own producer's future deadline")
	requireFutureDeadline(t, results[0], deadlinePerson, deadline)
	observed = observeScalar(t, gated, heldToken, apiToken)
	if observed.status != http.StatusOK || observed.body["active"] != true || observed.body["held"] != true {
		t.Fatalf("the previous producer's held person = %d %v, want active and held", observed.status, observed.body)
	}
	captured("held", observed)
	requireHeld(t, client.verify(t, gated.base, apiToken, heldKey, heldToken)[0], heldPerson)
}
