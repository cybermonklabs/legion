package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/googlesessionkeys"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/jwkspublish"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// sessionSecret is the stored google-session secret whose assertions the published keys
	// verify, and keySetDestination the Secret Manager secret they are published to.
	sessionSecret     = "google.session"
	keySetDestination = "projects/000000000000/secrets/example-key-set"
	otherDestination  = "projects/000000000000/secrets/another-key-set"
	// verifierOne and verifierTwo are two versions of the one Cloud KMS key a rotation moves
	// between: the version the stored value signs with, and the version brought in beside it.
	verifierOne = "projects/example/locations/us-central1/keyRings/sessions/cryptoKeys/verifier/cryptoKeyVersions/1"
	verifierTwo = "projects/example/locations/us-central1/keyRings/sessions/cryptoKeys/verifier/cryptoKeyVersions/2"
	signingKid  = "session-a"
	incomingKid = "session-b"
	// firstCommit and secondCommit are two deployments of the same key set, as two checkouts of
	// the infrastructure repository that configures it.
	firstCommit  = "3c1d9a0b7e5f2d48c6a1b0e9f8d7c6b5a4938271"
	secondCommit = "9b8a7c6d5e4f30291a0b2c3d4e5f60718293a4b5"
	// digestOne, digestBoth and digestTwo are the key-set digests a deployment writes into the
	// file it projects and into the alert it declares for the destination. The deployment and
	// this broker must agree on them exactly, so they are written here rather than computed:
	// TestTheKeySetDigestNamesTheConfiguredPairs derives each from its token bytes.
	digestOne  = "b88d38a0a602fb98"
	digestBoth = "e3468f565f703dff"
	digestTwo  = "5870633cbe23aa72"

	verifiedMetric    = "broker_google_session_key_sets_verified_seconds"
	unpublishedMetric = "broker_google_session_key_sets_unpublished"
)

// sessionValue is a stored google-session value signed by version under kid, as a deployment
// writes one.
func sessionValue(kid, version string) string {
	return `{"kms_key_version":"` + version + `","issuer":"https://issuer.example.com",` +
		`"audience":"https://iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/sessions/providers/broker",` +
		`"kid":"` + kid + `","accounts":{"fleet":["dev-box-acme-dev"]}}`
}

// deploying is the file the deployment projects into the pod: one commit, and the destination and
// digest of the key set it intends for the stored secret. The bytes are written out here rather
// than encoded from the broker's own type, so a renamed member fails these tests instead of
// passing them.
func deploying(commit, digest string) string { return deployingTo(commit, keySetDestination, digest) }

func deployingTo(commit, destination, digest string) string {
	return `{"commit":"` + commit + `","publications":{"` + sessionSecret + `":{"destination":"` + destination + `","pairs":"` + digest + `"}}}`
}

// sessionKeySetRig is one deployment: the broker's database, the policy serving the stored
// google-session secret, the fake Secret Manager holding the destination, the fake Cloud KMS
// holding the verification keys, and the projected file every publication reads. Replicas are
// sessionKeySets values over all of them, as the pods of one deployment share a database and a
// destination.
type sessionKeySetRig struct {
	store   *store.Store
	secrets *memory.Store
	current *policy.Current
	fake    *gcptest.FakeSecretManager
	kms     *kmssigntest.Server
	file    string
}

// newSessionKeySetRig holds a key for each version named, and no key for any other, so a pair
// naming a version it was not given is a version Cloud KMS will not answer for.
func newSessionKeySetRig(t *testing.T, held ...string) *sessionKeySetRig {
	t.Helper()
	kms := kmssigntest.Start(t)
	for _, version := range held {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		kms.AddVersion(version, key)
	}
	secrets := memory.New(policytest.TypeSecret(sessionSecret, policy.OwnerShared, policy.TierAgent,
		policy.TypeGoogleSession, sessionValue(signingKid, verifierOne)))
	return &sessionKeySetRig{
		store:   storetest.Open(t),
		secrets: secrets,
		// The deployment declares the namespaces that are its own and no person's. A secret
		// named google.session stands in the namespace session, and a shared owner in a
		// person's namespace is refused, so the policy would serve nothing to publish.
		current: policytest.ProfiledCurrent(t, secrets, policytest.Declaring(policytest.ProfilesFile(), "session")),
		fake:    gcptest.NewFake(map[string]gcptest.Stored{keySetDestination: {NoVersion: true}, otherDestination: {NoVersion: true}}),
		kms:     kms,
		file:    filepath.Join(t.TempDir(), "deployment.json"),
	}
}

// project writes the deployment file, as the kubelet rewrites a projected file in place under a
// running pod.
func (r *sessionKeySetRig) project(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(r.file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// attempts is how many times a replica asked Secret Manager to add a version, whether or not the
// service applied it; stored is what the destination holds.
func (r *sessionKeySetRig) attempts() int {
	n := 0
	for _, method := range r.fake.Called() {
		if method == "AddSecretVersion" {
			n++
		}
	}
	return n
}

func (r *sessionKeySetRig) stored() [][]byte {
	r.fake.Mu.Lock()
	defer r.fake.Mu.Unlock()
	return r.fake.Secrets[keySetDestination].Payloads
}

// publishBehindTheLock starts the replicas' publications while the test holds the lock that a
// claim of the destination takes, waits until each stands behind it, runs meanwhile, and lets them
// go. Every replica has then decided to add, and none has claimed.
func (r *sessionKeySetRig) publishBehindTheLock(t *testing.T, meanwhile func(), replicas ...*keySetReplica) {
	t.Helper()
	holder, err := r.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock(hashtextextended($1, 0))`, "google-session-publication:"+keySetDestination); err != nil {
		t.Fatal(err)
	}
	var publishing sync.WaitGroup
	for _, replica := range replicas {
		publishing.Go(func() { replica.publish(t) })
	}
	storetest.AwaitLockWaiters(t, r.store.Pool, holder, len(replicas))
	meanwhile()
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	publishing.Wait()
}

// unmoved is the recheck of a claim whose deployment stood still.
func unmoved(context.Context) error { return nil }

// row is the destination's durable record, which is what decides for every replica.
func (r *sessionKeySetRig) row(t *testing.T) store.GoogleSessionPublication {
	t.Helper()
	held, err := r.store.GoogleSessionPublication(t.Context(), keySetDestination)
	if err != nil {
		t.Fatalf("read the publication row of %s: %v", keySetDestination, err)
	}
	return held
}

func (r *sessionKeySetRig) refuse(method string, code codes.Code) {
	r.fake.Mu.Lock()
	defer r.fake.Mu.Unlock()
	if r.fake.RefuseMethods == nil {
		r.fake.RefuseMethods = map[string]codes.Code{}
	}
	r.fake.RefuseMethods[method] = code
}

// loseAnswer applies the call and answers that it failed, which is the add a broker cannot
// account for: it carries no request id, so nothing tells it from one that never happened.
func (r *sessionKeySetRig) loseAnswer(method string, code codes.Code) {
	r.fake.Mu.Lock()
	defer r.fake.Mu.Unlock()
	if r.fake.AnswerAfter == nil {
		r.fake.AnswerAfter = map[string]codes.Code{}
	}
	r.fake.AnswerAfter[method] = code
}

func (r *sessionKeySetRig) answer(method string) {
	r.fake.Mu.Lock()
	defer r.fake.Mu.Unlock()
	delete(r.fake.AnswerAfter, method)
	delete(r.fake.RefuseMethods, method)
}

// keySetReplica is one pod's sessionKeySets, with the metrics it exports and the lines it logs.
type keySetReplica struct {
	rig      *sessionKeySetRig
	sets     *sessionKeySets
	registry *metrics.Registry
	logged   *logtest.Recorder
}

func (r *sessionKeySetRig) replica(t *testing.T, name string, pairs ...googlesessionkeys.Pair) *keySetReplica {
	t.Helper()
	return r.replicaTo(t, name, keySetDestination, pairs...)
}

func (r *sessionKeySetRig) replicaTo(t *testing.T, name, destination string, pairs ...googlesessionkeys.Pair) *keySetReplica {
	t.Helper()
	registry, logged := metrics.New(), &logtest.Recorder{}
	cfg := config.Config{
		GoogleSessionSecrets:    map[string]string{sessionSecret: verifierOne},
		GoogleSessionJWKS:       map[string]config.GoogleSessionPublication{sessionSecret: {Secret: destination, Keys: pairs}},
		GoogleSessionDeployment: r.file,
	}
	sets := newSessionKeySets(cfg, r.kms.Client(), gcptest.Start(t, r.fake), r.secrets, r.store, name, registry, slog.New(logged))
	if sets == nil {
		t.Fatal("newSessionKeySets answered nil for a configured destination")
	}
	return &keySetReplica{rig: r, sets: sets, registry: registry, logged: logged}
}

func (k *keySetReplica) publish(t *testing.T) {
	t.Helper()
	k.sets.PublishAll(t.Context(), k.rig.current)
}

// receipts is every line this replica certified, oldest first, read as an operator reads them.
func (k *keySetReplica) receipts() []map[string]string {
	var lines []map[string]string
	for _, record := range k.logged.Records() {
		if record.Message != KeySetVerifiedMessage {
			continue
		}
		line := map[string]string{}
		record.Attrs(func(a slog.Attr) bool {
			line[a.Key] = a.Value.String()
			return true
		})
		lines = append(lines, line)
	}
	return lines
}

func (k *keySetReplica) receipt(t *testing.T) map[string]string {
	t.Helper()
	lines := k.receipts()
	if len(lines) == 0 {
		t.Fatalf("the replica certified nothing; it refused with %v", k.refusals(t))
	}
	return lines[len(lines)-1]
}

// refusals is the error of each publication this replica could not finish.
func (k *keySetReplica) refusals(t *testing.T) []error {
	t.Helper()
	var refused []error
	for _, record := range k.logged.Records() {
		if record.Message != KeySetUnpublishedMessage {
			continue
		}
		record.Attrs(func(a slog.Attr) bool {
			if a.Key != "error" {
				return true
			}
			err, isError := a.Value.Any().(error)
			if !isError {
				t.Fatalf("the refusal line carries error=%v, which is no error", a.Value)
			}
			refused = append(refused, err)
			return true
		})
	}
	return refused
}

func (k *keySetReplica) confirmed() []string { return seriesOf(k.registry, verifiedMetric) }

// seriesOf is the sample lines of one metric, as a scrape reads them, without its help and type.
func seriesOf(registry *metrics.Registry, name string) []string {
	var lines []string
	for line := range strings.Lines(string(registry.Text(name))) {
		if strings.HasPrefix(line, name) {
			lines = append(lines, strings.TrimSuffix(line, "\n"))
		}
	}
	return lines
}

// TestTheKeySetDigestNamesTheConfiguredPairs pins the digests a deployment writes into the file it
// projects and into the alert it declares. Each expected value is derived here from the token
// bytes the contract spells out, with crypto/sha256, never by calling the owner's Digest.
func TestTheKeySetDigestNamesTheConfiguredPairs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		pairs  []googlesessionkeys.Pair
		tokens []string
		want   string
	}{
		{
			"the signing key alone",
			[]googlesessionkeys.Pair{{Kid: signingKid, KeyVersion: verifierOne}},
			[]string{"session-a\x00" + verifierOne + "\x00"},
			digestOne,
		},
		{
			"both keys of a rotation",
			[]googlesessionkeys.Pair{{Kid: signingKid, KeyVersion: verifierOne}, {Kid: incomingKid, KeyVersion: verifierTwo}},
			[]string{"session-a\x00" + verifierOne + "\x00", "session-b\x00" + verifierTwo + "\x00"},
			digestBoth,
		},
		{
			"both keys written in the other order",
			[]googlesessionkeys.Pair{{Kid: incomingKid, KeyVersion: verifierTwo}, {Kid: signingKid, KeyVersion: verifierOne}},
			[]string{"session-a\x00" + verifierOne + "\x00", "session-b\x00" + verifierTwo + "\x00"},
			digestBoth,
		},
		{
			"the incoming key alone",
			[]googlesessionkeys.Pair{{Kid: incomingKid, KeyVersion: verifierTwo}},
			[]string{"session-b\x00" + verifierTwo + "\x00"},
			digestTwo,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sum := sha256.Sum256([]byte(strings.Join(row.tokens, "")))
			if spelled := hex.EncodeToString(sum[:])[:16]; spelled != row.want {
				t.Fatalf("the token bytes of %s digest to %s; the pinned value is %s", row.name, spelled, row.want)
			}
			if got := googlesessionkeys.Digest(row.pairs); got != row.want {
				t.Fatalf("Digest(%v) = %s; want %s, the digest the deployment names for this key set", row.pairs, got, row.want)
			}
		})
	}
}

// TestAProjectionThatDoesNotNameThisKeySetPublishesNothing: a replica publishes only where the
// projected file names its destination and a commit it can carry. Anything else is a failure: it
// writes no version, certifies nothing, claims nothing and leaves the destination unconfirmed.
func TestAProjectionThatDoesNotNameThisKeySetPublishesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, projected, says string }{
		{"no file where the deployment projects one", "", "BROKER_GOOGLE_SESSION_DEPLOYMENT"},
		{"a commit that is no commit", deploying("HEAD", digestOne), "no 40-character lowercase hexadecimal commit"},
		{"a commit in uppercase hexadecimal", deploying(strings.ToUpper(firstCommit), digestOne), "no 40-character lowercase hexadecimal commit"},
		{"a member this broker does not read", strings.TrimSuffix(deploying(firstCommit, digestOne), "}") + `,"pin":"1"}`, "pin"},
		{"a second document after the first", deploying(firstCommit, digestOne) + deploying(secondCommit, digestOne), "something after its document"},
		{"no entry for this secret", strings.Replace(deploying(firstCommit, digestOne), sessionSecret, "other.session", 1), "names no key set for"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionKeySetRig(t, verifierOne)
			if row.projected != "" {
				rig.project(t, row.projected)
			}
			replica := rig.replica(t, "replica-a", googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne})

			replica.publish(t)

			if stored := rig.stored(); len(stored) != 0 {
				t.Fatalf("the destination holds %d versions; want none", len(stored))
			}
			if n := rig.attempts(); n != 0 {
				t.Fatalf("the replica asked for %d adds; want none, since it cannot answer for this projection", n)
			}
			if lines := replica.receipts(); len(lines) != 0 {
				t.Fatalf("the replica certified %v; want nothing a reviewer could pin", lines)
			}
			if lines := replica.confirmed(); len(lines) != 0 {
				t.Fatalf("%s holds %v; want no series, so the destination reads as unconfirmed", verifiedMetric, lines)
			}
			if lines := seriesOf(replica.registry, unpublishedMetric); len(lines) != 1 {
				t.Fatalf("%s holds %v; want the one destination this replica could not publish", unpublishedMetric, lines)
			}
			refusals := replica.refusals(t)
			if len(refusals) != 1 || !strings.Contains(refusals[0].Error(), row.says) {
				t.Fatalf("the replica refused with %v; want one refusal saying %q", refusals, row.says)
			}
			if held := rig.row(t); held.Verified != 0 || held.Outstanding() {
				t.Fatalf("the publication row is %+v; want nothing verified and nothing claimed", held)
			}
		})
	}
}

// TestASignerThatIsNotPublishedPublishesNothing: the key the stored value signs with must be among
// the published ones, under the key id it signs with. Otherwise nothing would verify what it signs.
func TestASignerThatIsNotPublishedPublishesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, kid, version, says string }{
		{"under a key id that is not published", incomingKid, verifierOne, "which BROKER_GOOGLE_SESSION_JWKS does not publish"},
		{"with a key version the deployment does not bind", signingKid, verifierTwo, "stores the key version " + verifierTwo},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionKeySetRig(t, verifierOne)
			rig.project(t, deploying(firstCommit, digestOne))
			rig.secrets.Put(policytest.TypeSecret(sessionSecret, policy.OwnerShared, policy.TierAgent,
				policy.TypeGoogleSession, sessionValue(row.kid, row.version)))
			replica := rig.replica(t, "replica-a", googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne})

			replica.publish(t)

			if refusals := replica.refusals(t); len(refusals) != 1 || !strings.Contains(refusals[0].Error(), row.says) {
				t.Fatalf("the replica refused with %v; want one refusal saying %q", refusals, row.says)
			}
			if receipts, n := replica.receipts(), rig.attempts(); len(receipts) != 0 || n != 0 {
				t.Fatalf("the replica certified %v and asked for %d adds; want neither", receipts, n)
			}
			if failed := seriesOf(replica.registry, unpublishedMetric); len(failed) != 1 {
				t.Fatalf("%s holds %v; want the replica's failure", unpublishedMetric, failed)
			}
		})
	}
}

// TestEachPublicationCarriesTheCommitOfTheDeploymentThatConfiguredIt is the rollover: the kubelet
// rewrites the projected file in place, and the next publication of the same running replica
// certifies the commit the file now names. A replica that read the file once would go on naming
// the deployment it started under.
func TestEachPublicationCarriesTheCommitOfTheDeploymentThatConfiguredIt(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne)
	rig.project(t, deploying(firstCommit, digestOne))
	replica := rig.replica(t, "replica-a", googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne})

	replica.publish(t)
	first := replica.receipt(t)
	if first["revision"] != firstCommit || first["version"] != "1" || first["outcome"] != "added" {
		t.Fatalf("the first receipt is %v; want version 1 added under %s", first, firstCommit)
	}

	rig.project(t, deploying(secondCommit, digestOne))
	replica.publish(t)
	second := replica.receipt(t)
	if second["revision"] != secondCommit || second["version"] != "1" || second["outcome"] != "unchanged" {
		t.Fatalf("the receipt of the second deployment is %v; want version 1 unchanged under %s", second, secondCommit)
	}
	if n := rig.attempts(); n != 1 {
		t.Fatalf("the replica asked for %d adds across both deployments; want one, since the keys did not change", n)
	}
	if refusals := replica.refusals(t); len(refusals) != 0 {
		t.Fatalf("the replica refused %v; want both publications to stand", refusals)
	}
}

// TestTheConfirmationSeriesNamesTheSetAndWhenItWasRead: the series an alert reads carries the
// destination, the version read back and the digest of the key set that version holds, and its
// value is the unix second of the confirmation. A standing 1 would leave a replica that is still
// scraped while it has stopped checking reading as healthy.
func TestTheConfirmationSeriesNamesTheSetAndWhenItWasRead(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne)
	rig.project(t, deploying(firstCommit, digestOne))
	replica := rig.replica(t, "replica-a", googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne})

	before := time.Now().Unix()
	replica.publish(t)
	after := time.Now().Unix()

	lines := replica.confirmed()
	if len(lines) != 1 {
		t.Fatalf("%s holds %v; want one series for the confirmed destination", verifiedMetric, lines)
	}
	labels, value, split := strings.Cut(lines[0], " ")
	want := verifiedMetric + `{secret="` + sessionSecret + `",destination="` + keySetDestination + `",version="1",pairs="` + digestOne + `"}`
	if !split || labels != want {
		t.Fatalf("the series reads %q; want the labels %q", lines[0], want)
	}
	read, err := strconv.ParseInt(value, 10, 64)
	if err != nil || read < before || read > after {
		t.Fatalf("the series carries %q (%v); want the unix second of the confirmation, between %d and %d", value, err, before, after)
	}
}

// TestAConfirmationKeepsTheTimeOfItsCheck: a broker whose checks have stopped is still scraped, and
// what it exports then is the time of its last check and not of the scrape.
func TestAConfirmationKeepsTheTimeOfItsCheck(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne)
	replica := rig.replica(t, "replica-a", googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne})
	replica.sets.note(sessionSecret, confirmation{version: "1", at: time.Unix(1_700_000_000, 0)})

	lines := replica.confirmed()
	if len(lines) != 1 || !strings.HasSuffix(lines[0], " 1700000000") {
		t.Fatalf("%s holds %v for a check made at 1700000000; want that second", verifiedMetric, lines)
	}
}

// TestAReplicaThatStopsConfirmingStopsAnsweringForTheDestination: a check that fails drops the
// confirmation before it, so the destination reads as confirmed by nobody rather than as healthy.
func TestAReplicaThatStopsConfirmingStopsAnsweringForTheDestination(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne)
	rig.project(t, deploying(firstCommit, digestOne))
	replica := rig.replica(t, "replica-a", googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne})

	replica.publish(t)
	if lines := replica.confirmed(); len(lines) != 1 {
		t.Fatalf("%s holds %v after the publication; want the destination confirmed", verifiedMetric, lines)
	}

	rig.refuse("AccessSecretVersion", codes.PermissionDenied)
	replica.publish(t)

	if lines := replica.confirmed(); len(lines) != 0 {
		t.Fatalf("%s still holds %v; want no series once this replica can no longer answer for the destination", verifiedMetric, lines)
	}
	if lines := seriesOf(replica.registry, unpublishedMetric); len(lines) != 1 {
		t.Fatalf("%s holds %v; want the check that failed", unpublishedMetric, lines)
	}
}

// TestAReplicaTheDeploymentHasMovedPastAnswersForNothing: a rollout rewrites the projected file
// under the pods it has yet to replace, whose environment still holds the key set before. Such a
// replica must not confirm or certify that set, and has failed at nothing. What it left unsettled
// stays recorded, and the replica that replaces it reports that.
func TestAReplicaTheDeploymentHasMovedPastAnswersForNothing(t *testing.T) {
	t.Parallel()
	outgoing := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}
	failing := func(code codes.Code) func(*testing.T, *sessionKeySetRig, *keySetReplica) {
		return func(t *testing.T, r *sessionKeySetRig, k *keySetReplica) {
			r.refuse("AddSecretVersion", code)
			k.publish(t)
			r.answer("AddSecretVersion")
			if lines := seriesOf(k.registry, unpublishedMetric); len(lines) != 1 {
				t.Fatalf("%s holds %v before the rollout; want the check that failed", unpublishedMetric, lines)
			}
		}
	}
	for _, row := range []struct {
		name      string
		before    func(*testing.T, *sessionKeySetRig, *keySetReplica)
		adds      int
		unsettled bool
	}{
		{"after it confirmed its own key set", func(t *testing.T, _ *sessionKeySetRig, k *keySetReplica) {
			k.publish(t)
			if lines := k.confirmed(); len(lines) != 1 {
				t.Fatalf("%s holds %v before the rollout; want the destination confirmed", verifiedMetric, lines)
			}
		}, 1, false},
		{"after an add that was refused", failing(codes.PermissionDenied), 1, false},
		{"after an add that nothing settled", failing(codes.DeadlineExceeded), 1, true},
		{"before its first check", func(*testing.T, *sessionKeySetRig, *keySetReplica) {}, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionKeySetRig(t, verifierOne, verifierTwo)
			rig.project(t, deploying(firstCommit, digestOne))
			replica := rig.replica(t, "replica-a", outgoing)
			row.before(t, rig, replica)
			refused, certified := len(replica.refusals(t)), len(replica.receipts())

			rig.project(t, deploying(secondCommit, digestBoth))
			replica.publish(t)

			if confirmed, failed := replica.confirmed(), seriesOf(replica.registry, unpublishedMetric); len(confirmed) != 0 || len(failed) != 0 {
				t.Fatalf("the replica exports the confirmations %v and the failures %v; want neither", confirmed, failed)
			}
			if receipts := replica.receipts(); len(receipts) != certified {
				t.Fatalf("the replica certified %v; want no receipt after the rollout", receipts)
			}
			if refusals := replica.refusals(t); len(refusals) != refused {
				t.Fatalf("the replica logged the failures %v; want none for a rollout", refusals)
			}
			if n := rig.attempts(); n != row.adds {
				t.Fatalf("the replica asked for %d adds; want %d, none of them after the rollout", n, row.adds)
			}
			if held := rig.row(t); held.Outstanding() != row.unsettled {
				t.Fatalf("the publication row is %+v; want outstanding %t", held, row.unsettled)
			}

			next := rig.replica(t, "replica-b", outgoing, googlesessionkeys.Pair{Kid: incomingKid, KeyVersion: verifierTwo})
			next.sets.publisher.Now = func() time.Time { return time.Now().Add(time.Hour) }
			next.publish(t)
			confirmed, failed := next.confirmed(), seriesOf(next.registry, unpublishedMetric)
			if row.unsettled && (len(confirmed) != 0 || len(failed) != 1) || !row.unsettled && (len(confirmed) != 1 || len(failed) != 0) {
				t.Fatalf("the replica of the new deployment exports the confirmations %v and the failures %v; want the key set confirmed, or the add nothing settled reported", confirmed, failed)
			}
		})
	}
}

// TestAReplicaOfTheDestinationBeforeAnswersForNothing: a deployment moves the same keys to another
// destination, so nothing but the destination tells its replicas from those of the deployment
// before. One of those must not certify the destination it still holds under the new commit, nor
// go on confirming it. It answers again where the deployment moves back.
func TestAReplicaOfTheDestinationBeforeAnswersForNothing(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne)
	signing := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}
	rig.project(t, deploying(firstCommit, digestOne))
	stuck := rig.replica(t, "replica-a", signing)
	stuck.publish(t)
	if lines := stuck.confirmed(); len(lines) != 1 || !strings.Contains(lines[0], `destination="`+keySetDestination+`"`) {
		t.Fatalf("%s holds %v before the move; want %s confirmed", verifiedMetric, lines, keySetDestination)
	}

	rig.project(t, deployingTo(secondCommit, otherDestination, digestOne))
	stuck.publish(t)
	if confirmed, failed := stuck.confirmed(), seriesOf(stuck.registry, unpublishedMetric); len(confirmed) != 0 || len(failed) != 0 {
		t.Fatalf("the replica of the destination before exports the confirmations %v and the failures %v; want neither", confirmed, failed)
	}
	if receipts := stuck.receipts(); len(receipts) != 1 || receipts[0]["revision"] != firstCommit {
		t.Fatalf("the replica of the destination before certified %v; want its one receipt under %s", receipts, firstCommit)
	}

	next := rig.replicaTo(t, "replica-b", otherDestination, signing)
	next.publish(t)
	if receipt := next.receipt(t); receipt["destination"] != otherDestination || receipt["revision"] != secondCommit || receipt["version"] != "1" || receipt["outcome"] != "added" {
		t.Fatalf("the replica of the new destination certified %v; want version 1 added to %s under %s", receipt, otherDestination, secondCommit)
	}
	if lines := next.confirmed(); len(lines) != 1 || !strings.Contains(lines[0], `destination="`+otherDestination+`"`) {
		t.Fatalf("%s holds %v; want %s confirmed", verifiedMetric, lines, otherDestination)
	}

	rig.project(t, deploying(firstCommit, digestOne))
	stuck.publish(t)
	next.publish(t)
	if receipt := stuck.receipt(t); len(stuck.receipts()) != 2 || receipt["destination"] != keySetDestination || receipt["outcome"] != "unchanged" {
		t.Fatalf("after the deployment moved back the replica certified %v; want %s unchanged", receipt, keySetDestination)
	}
	if back, left := stuck.confirmed(), next.confirmed(); len(back) != 1 || len(left) != 0 {
		t.Fatalf("after the deployment moved back the replicas confirm %v and %v; want the first destination alone", back, left)
	}
	if n := rig.attempts(); n != 2 {
		t.Fatalf("one key set at two destinations asked for %d adds; want one for each", n)
	}
}

// TestTwoReplicasPublishingOneDestinationAddOneVersionBetweenThem: the destination's row, not a
// lock either replica holds, is what keeps two pods that both decided to publish from both
// sending. Both have decided before either may claim. Whichever loses writes nothing, and both
// certify the one version at their next check.
func TestTwoReplicasPublishingOneDestinationAddOneVersionBetweenThem(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne)
	rig.project(t, deploying(firstCommit, digestOne))
	pair := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}
	replicas := []*keySetReplica{rig.replica(t, "replica-a", pair), rig.replica(t, "replica-b", pair)}

	rig.publishBehindTheLock(t, func() {}, replicas...)

	if n := rig.attempts(); n != 1 {
		t.Fatalf("two replicas that both decided to publish asked for %d adds; want one", n)
	}

	if stored := rig.stored(); len(stored) != 1 {
		t.Fatalf("the destination holds %d versions; want one between the two replicas", len(stored))
	}
	for _, replica := range replicas {
		for _, refused := range replica.refusals(t) {
			if !errors.Is(refused, jwkspublish.ErrPublish) {
				t.Fatalf("a replica that did not publish reported %v; want a refusal of the publication", refused)
			}
		}
	}

	for _, replica := range replicas {
		replica.publish(t)
	}
	for i, replica := range replicas {
		receipt := replica.receipt(t)
		if receipt["version"] != "1" || receipt["revision"] != firstCommit {
			t.Fatalf("replica %d reports %v; want version 1 under %s", i, receipt, firstCommit)
		}
		if lines := replica.confirmed(); len(lines) != 1 {
			t.Fatalf("replica %d holds %v in %s; want the destination confirmed", i, lines, verifiedMetric)
		}
	}
	if stored := rig.stored(); len(stored) != 1 {
		t.Fatalf("the destination holds %d versions once both replicas checked again; want one", len(stored))
	}
	if held := rig.row(t); held.Verified != 1 || held.Outstanding() {
		t.Fatalf("the publication row is %+v; want version 1 verified and nothing outstanding", held)
	}
}

// TestAReplicaThatFindsAnothersAddLandedCertifiesItAndAddsNothing: one replica is held inside the
// add it sent, so its claim stands while the version it made is already stored. The other finds
// those exact bytes, certifies that version, writes nothing and reports no uncertainty.
func TestAReplicaThatFindsAnothersAddLandedCertifiesItAndAddsNothing(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne)
	rig.project(t, deploying(firstCommit, digestOne))
	pair := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}
	landed, release := make(chan struct{}), make(chan struct{})
	var holding, releasing sync.Once
	let := func() { releasing.Do(func() { close(release) }) }
	defer let()
	rig.fake.AfterCall = func(method string) {
		if method != "AddSecretVersion" {
			return
		}
		holding.Do(func() {
			close(landed)
			<-release
		})
	}
	adding, finding := rig.replica(t, "replica-a", pair), rig.replica(t, "replica-b", pair)

	published := make(chan struct{})
	go func() {
		defer close(published)
		adding.publish(t)
	}()
	testwait.Receive(t, "the add of replica-a to land in Secret Manager", landed)

	finding.publish(t)

	if stored := rig.stored(); len(stored) != 1 {
		t.Fatalf("the destination holds %d versions; want the one the held replica added", len(stored))
	}
	if n := rig.attempts(); n != 1 {
		t.Fatalf("%d adds were asked for; want one, with none from the replica that found it", n)
	}
	for _, refused := range finding.refusals(t) {
		t.Fatalf("the replica that found the landed add reported %v; want it to certify that version", refused)
	}
	if receipt := finding.receipt(t); receipt["version"] != "1" || receipt["outcome"] != "unchanged" {
		t.Fatalf("it reports %v; want version 1 unchanged", receipt)
	}

	let()
	testwait.Receive(t, "replica-a's publication to finish", published)
	if receipt := adding.receipt(t); receipt["version"] != "1" {
		t.Fatalf("the replica that added reports %v; want the version it made", receipt)
	}
	if held := rig.row(t); held.Verified != 1 || held.Outstanding() {
		t.Fatalf("the publication row is %+v; want version 1 verified and nothing outstanding", held)
	}
}

// TestAnAddWhoseAnswerIsLostIsSettledByTheVersionItMade: an add that landed and answered that it
// failed is settled by the one thing that shows what it did, a numbered read of those exact
// bytes, which the publication that sent it can take at once. It adds no second version, and the
// claim it recorded does not outlive the publication that made it.
func TestAnAddWhoseAnswerIsLostIsSettledByTheVersionItMade(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne)
	rig.project(t, deploying(firstCommit, digestOne))
	pair := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}
	rig.loseAnswer("AddSecretVersion", codes.Unavailable)
	lost := rig.replica(t, "replica-a", pair)

	lost.publish(t)

	if refusals := lost.refusals(t); len(refusals) != 0 {
		t.Fatalf("the replica whose answer was lost reported %v; want the version that add made certified", refusals)
	}
	if receipt := lost.receipt(t); receipt["version"] != "1" || receipt["revision"] != firstCommit {
		t.Fatalf("it reports %v; want version 1 under %s", receipt, firstCommit)
	}
	if stored := rig.stored(); len(stored) != 1 {
		t.Fatalf("the destination holds %d versions; want the one the lost add made and no repeat of it", len(stored))
	}
	if n := rig.attempts(); n != 1 {
		t.Fatalf("%d adds were asked for; want the one whose answer was lost", n)
	}
	if answers := rig.fake.LostAnswers; len(answers) != 1 {
		t.Fatalf("the fake lost %d answers; want the one it was asked to lose, or this publication is not the one described", len(answers))
	}
	if lines := lost.confirmed(); len(lines) != 1 {
		t.Fatalf("%s holds %v; want the destination confirmed", verifiedMetric, lines)
	}
	if held := rig.row(t); held.Outstanding() || held.Verified != 1 {
		t.Fatalf("the publication row is %+v; want version 1 verified and the claim cleared", held)
	}
}

// TestWhileAnUnsettledAddStandsNoReplicaAdds: an add whose answer proves nothing leaves a claim, and
// no replica adds until a version carrying its bytes settles it. Another replica cannot tell that
// claim from an add still in flight, so it reports a failure only once the claim is older than a
// publication can run.
func TestWhileAnUnsettledAddStandsNoReplicaAdds(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne)
	rig.project(t, deploying(firstCommit, digestOne))
	pair := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}
	rig.refuse("AddSecretVersion", codes.Unavailable)
	first, second := rig.replica(t, "replica-a", pair), rig.replica(t, "replica-b", pair)

	first.publish(t)
	if held := rig.row(t); !held.Outstanding() {
		t.Fatalf("the publication row is %+v; want the claim of an add nothing settled", held)
	}

	rig.answer("AddSecretVersion")
	second.publish(t)

	if refusals := second.refusals(t); len(refusals) != 0 {
		t.Fatalf("the second replica reported %v; want it to defer on another replica's fresh intent, not raise a failure", refusals)
	}
	if receipts := second.receipts(); len(receipts) != 0 {
		t.Fatalf("the second replica certified %v; want nothing while another replica's add may still land", receipts)
	}
	if stored := rig.stored(); len(stored) != 0 {
		t.Fatalf("the destination holds %d versions; want none while an add nothing settled stands", len(stored))
	}
	if n := rig.attempts(); n != 1 {
		t.Fatalf("%d adds were asked for; want the one the service refused, and none while its claim stands", n)
	}
	if lines := second.confirmed(); len(lines) != 0 {
		t.Fatalf("%s holds %v; want nothing confirmed", verifiedMetric, lines)
	}
	if series := seriesOf(second.registry, unpublishedMetric); len(series) != 0 {
		t.Fatalf("%s holds %v; want no failure series: the second replica deferred rather than failing", unpublishedMetric, series)
	}

	second.sets.publisher.Now = func() time.Time { return time.Now().Add(time.Hour) }
	second.publish(t)
	if refusals := second.refusals(t); len(refusals) != 1 || !errors.Is(refusals[0], jwkspublish.ErrUncertain) {
		t.Fatalf("an hour later the second replica reported %v; want the uncertainty of the add nothing settled", refusals)
	}
	if series := seriesOf(second.registry, unpublishedMetric); len(series) != 1 {
		t.Fatalf("%s holds %v an hour later; want the destination's failure", unpublishedMetric, series)
	}
	if n := rig.attempts(); n != 1 {
		t.Fatalf("%d adds were asked for an hour later; want still one", n)
	}
}

// TestAnAddRefusedOutrightClearsTheClaimAndOneThatTimedOutDoesNot: a refusal is the one answer
// that proves no version was made, so the claim it was sent under is cleared and the next
// publication adds. Every other answer leaves it standing.
func TestAnAddRefusedOutrightClearsTheClaimAndOneThatTimedOutDoesNot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		code        codes.Code
		outstanding bool
	}{
		{"an outright refusal", codes.PermissionDenied, false},
		{"an answer that timed out", codes.DeadlineExceeded, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionKeySetRig(t, verifierOne)
			rig.project(t, deploying(firstCommit, digestOne))
			pair := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}
			rig.refuse("AddSecretVersion", row.code)
			replica := rig.replica(t, "replica-a", pair)

			replica.publish(t)

			held := rig.row(t)
			if held.Outstanding() != row.outstanding {
				t.Fatalf("after %s the publication row is %+v; want outstanding %t", row.name, held, row.outstanding)
			}
			if stored := rig.stored(); len(stored) != 0 {
				t.Fatalf("the destination holds %d versions; want none", len(stored))
			}
			if series := seriesOf(replica.registry, unpublishedMetric); len(series) != 1 {
				t.Fatalf("%s holds %v after %s; want the destination's failure", unpublishedMetric, series, row.name)
			}

			rig.answer("AddSecretVersion")
			replica.publish(t)

			if row.outstanding {
				if stored := rig.stored(); len(stored) != 0 {
					t.Fatalf("the destination holds %d versions; want none while a claim nothing settled stands", len(stored))
				}
				return
			}
			if receipt := replica.receipt(t); receipt["version"] != "1" || receipt["outcome"] != "added" {
				t.Fatalf("the publication after a refused add reports %v; want version 1 added", receipt)
			}
			if held = rig.row(t); held.Outstanding() || held.Verified != 1 {
				t.Fatalf("the publication row is %+v; want version 1 verified and nothing outstanding", held)
			}
			if series := seriesOf(replica.registry, unpublishedMetric); len(series) != 0 {
				t.Fatalf("%s holds %v after a publication succeeded; want the failure cleared", unpublishedMetric, series)
			}
		})
	}
}

// TestARestartWithTheKeysAlreadyPublishedAddsNothing: a pod that starts where the destination
// already holds its keys reads what is stored and certifies it. A restart that added a version
// would add one per restart.
func TestARestartWithTheKeysAlreadyPublishedAddsNothing(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne)
	rig.project(t, deploying(firstCommit, digestOne))
	pair := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}
	rig.replica(t, "replica-a", pair).publish(t)

	restarted := rig.replica(t, "replica-a", pair)
	restarted.publish(t)

	if receipt := restarted.receipt(t); receipt["version"] != "1" || receipt["outcome"] != "unchanged" {
		t.Fatalf("the restarted replica reports %v; want version 1 unchanged", receipt)
	}
	if stored := rig.stored(); len(stored) != 1 {
		t.Fatalf("the destination holds %d versions; want the one the first start published", len(stored))
	}
	if n := rig.attempts(); n != 1 {
		t.Fatalf("%d adds were asked for across the two starts; want one", n)
	}
}

// TestAStaleAliasDecidesNothingForAReplica: Secret Manager may answer the latest alias with an
// older version. The version a publication compares and reports is read by its number, which is
// consistent, so a lagging alias adds nothing. The control reads the alias itself and finds the
// older key set that would have driven another add.
func TestAStaleAliasDecidesNothingForAReplica(t *testing.T) {
	t.Parallel()
	rig := newSessionKeySetRig(t, verifierOne, verifierTwo)
	signing := googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne}
	incoming := googlesessionkeys.Pair{Kid: incomingKid, KeyVersion: verifierTwo}
	rig.project(t, deploying(firstCommit, digestOne))
	rig.replica(t, "replica-a", signing).publish(t)

	rig.project(t, deploying(secondCommit, digestBoth))
	rotating := rig.replica(t, "replica-b", signing, incoming)
	rotating.publish(t)
	if receipt := rotating.receipt(t); receipt["version"] != "2" || receipt["outcome"] != "added" {
		t.Fatalf("the rotation reports %v; want version 2 added", receipt)
	}

	rig.fake.Mu.Lock()
	rig.fake.StaleLatest = 1
	rig.fake.Mu.Unlock()
	rotating.publish(t)

	if receipt := rotating.receipt(t); receipt["version"] != "2" || receipt["outcome"] != "unchanged" {
		t.Fatalf("the publication whose alias lags reports %v; want version 2 unchanged", receipt)
	}
	if stored := rig.stored(); len(stored) != 2 {
		t.Fatalf("the destination holds %d versions; want two, with no duplicate of keys already stored", len(stored))
	}

	alias, err := rotating.sets.publisher.Secrets.AccessSecretVersion(t.Context(),
		&secretmanagerpb.AccessSecretVersionRequest{Name: keySetDestination + "/versions/latest"})
	if err != nil {
		t.Fatal(err)
	}
	if alias.GetName() != keySetDestination+"/versions/1" {
		t.Fatalf("the lagging alias answered %q; want version 1, so the control holds", alias.GetName())
	}
}

// TestALateAnswerFromAReplacedWriterCannotClearItsReplacementsClaim drives the broker's durable
// record directly: sessionKeySets cannot reach this ordering, because the late answer is sent
// inside a publication that has no way to wait for two other publications to pass it. The claim a
// replaced writer took is cleared by evidence of its own add alone, never by its id's reappearance
// over a row that has moved on.
func TestALateAnswerFromAReplacedWriterCannotClearItsReplacementsClaim(t *testing.T) {
	t.Parallel()
	state := publicationState{store: storetest.Open(t)}
	ctx, now := t.Context(), time.Now()
	replaced := sha256.Sum256([]byte(`{"keys":["the replaced writer's document"]}`))
	replacement := sha256.Sum256([]byte(`{"keys":["the replacement's document"]}`))

	if claimed, err := state.Claim(ctx, keySetDestination, "replica-a", "claim-a", replaced[:], 0, now, unmoved); err != nil || !claimed {
		t.Fatalf("the first claim = %t, %v; want it taken", claimed, err)
	}
	if err := state.Resolve(ctx, keySetDestination, "claim-a", 0, 1, now); err != nil {
		t.Fatalf("settle the first claim against the version it made: %v", err)
	}
	if claimed, err := state.Claim(ctx, keySetDestination, "replica-b", "claim-b", replacement[:], 1, now, unmoved); err != nil || !claimed {
		t.Fatalf("the replacement's claim = %t, %v; want it taken against version 1", claimed, err)
	}

	if err := state.Resolve(ctx, keySetDestination, "claim-a", 0, 1, now); err != nil {
		t.Fatalf("the replaced writer's late answer: %v", err)
	}
	held, err := state.Publication(ctx, keySetDestination)
	if err != nil {
		t.Fatal(err)
	}
	if held.Claim != "claim-b" || len(held.Intent) == 0 || held.Against != 1 {
		t.Fatalf("the row holds %+v; want the replacement's claim still outstanding", held)
	}

	if err := state.Resolve(ctx, keySetDestination, "claim-b", 1, 2, now); err != nil {
		t.Fatalf("the replacement's own answer: %v", err)
	}
	if held, err = state.Publication(ctx, keySetDestination); err != nil || held.Claim != "" || len(held.Intent) != 0 || held.Verified != 2 {
		t.Fatalf("the row holds %+v (%v); want version 2 verified and nothing outstanding", held, err)
	}
}

// TestAClaimAgainstAnOutOfDatePredecessorIsRefusedOnAVacantSlot: a replica that read the row before
// another settled a version decides from a predecessor that is no longer the row's. No intent is
// outstanding, so nothing but that predecessor stands between it and a second add of a document a
// newer one has already replaced. The claim names the version it was read against, and the row
// refuses a claim made against any other.
func TestAClaimAgainstAnOutOfDatePredecessorIsRefusedOnAVacantSlot(t *testing.T) {
	t.Parallel()
	state := publicationState{store: storetest.Open(t)}
	ctx, now := t.Context(), time.Now()
	first := sha256.Sum256([]byte(`{"keys":["the document version 1 holds"]}`))
	stale := sha256.Sum256([]byte(`{"keys":["a document read before version 1 was settled"]}`))
	next := sha256.Sum256([]byte(`{"keys":["the document after version 1"]}`))

	if claimed, err := state.Claim(ctx, keySetDestination, "replica-a", "claim-a", first[:], 0, now, unmoved); err != nil || !claimed {
		t.Fatalf("the first claim = %t, %v; want it taken", claimed, err)
	}
	if err := state.Resolve(ctx, keySetDestination, "claim-a", 0, 1, now); err != nil {
		t.Fatalf("settle the first claim against the version it made: %v", err)
	}
	held, err := state.Publication(ctx, keySetDestination)
	if err != nil || held.Verified != 1 || len(held.Intent) != 0 {
		t.Fatalf("the row holds %+v (%v); want version 1 verified and the slot vacant, so only the predecessor can refuse what follows", held, err)
	}

	if claimed, err := state.Claim(ctx, keySetDestination, "replica-b", "claim-b", stale[:], 0, now, unmoved); err != nil || claimed {
		t.Fatalf("a claim against version 0, which the row no longer holds = %t, %v; want it refused", claimed, err)
	}
	if held, err = state.Publication(ctx, keySetDestination); err != nil || len(held.Intent) != 0 || held.Verified != 1 {
		t.Fatalf("the row holds %+v (%v) after the refused claim; want it unchanged", held, err)
	}
	if claimed, err := state.Claim(ctx, keySetDestination, "replica-b", "claim-c", next[:], 1, now, unmoved); err != nil || !claimed {
		t.Fatalf("a claim against version 1, which the row holds = %t, %v; want it taken", claimed, err)
	}
}

// TestAClaimIsRefusedWhileAnotherAddStands: the row refuses a second claim while an add nothing
// settled stands, and it must do so itself. Publish reaches the same conclusion earlier, from the
// intent it read, so a replica that read the row before that intent was written arrives at the
// claim with the Go check already passed. The database is the only thing between it and a second
// add, and that is what this asks, with no publisher in the way.
func TestAClaimIsRefusedWhileAnotherAddStands(t *testing.T) {
	t.Parallel()
	state := publicationState{store: storetest.Open(t)}
	ctx, now := t.Context(), time.Now()
	standing := sha256.Sum256([]byte(`{"keys":["the document whose answer was lost"]}`))
	second := sha256.Sum256([]byte(`{"keys":["what a second replica would add"]}`))

	if claimed, err := state.Claim(ctx, keySetDestination, "replica-a", "claim-a", standing[:], 0, now, unmoved); err != nil || !claimed {
		t.Fatalf("the first claim = %t, %v; want it taken", claimed, err)
	}
	if claimed, err := state.Claim(ctx, keySetDestination, "replica-b", "claim-b", second[:], 0, now, unmoved); err != nil || claimed {
		t.Fatalf("a claim while another add stands = %t, %v; want it refused", claimed, err)
	}
	held, err := state.Publication(ctx, keySetDestination)
	if err != nil || held.Claim != "claim-a" || !bytes.Equal(held.Intent, standing[:]) {
		t.Fatalf("the row holds %+v (%v); want the first replica's claim and its intent untouched", held, err)
	}

	// Only evidence clears it, and then the next claim is taken.
	if err := state.Resolve(ctx, keySetDestination, "claim-a", 0, 1, now); err != nil {
		t.Fatalf("settle the standing claim: %v", err)
	}
	if claimed, err := state.Claim(ctx, keySetDestination, "replica-b", "claim-c", second[:], 1, now, unmoved); err != nil || !claimed {
		t.Fatalf("a claim once the slot is vacant = %t, %v; want it taken", claimed, err)
	}
}

// TestAKeyCloudKMSWillNotGivePublishesNothingAndClaimsNothing: a publication reads every key it
// names before it writes, so a key version Cloud KMS will not answer for publishes no document at
// all rather than one missing a key a verifier needs, and claims nothing in the database.
func TestAKeyCloudKMSWillNotGivePublishesNothingAndClaimsNothing(t *testing.T) {
	t.Parallel()
	t.Run("the key version this replica signs with", func(t *testing.T) {
		t.Parallel()
		rig := newSessionKeySetRig(t, verifierOne)
		rig.project(t, deploying(firstCommit, digestOne))
		rig.kms.RefusePublicKey(codes.FailedPrecondition)
		replica := rig.replica(t, "replica-a", googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne})

		replica.publish(t)
		assertNothingPublished(t, rig, replica)
	})

	t.Run("one key version of the two a rotation names", func(t *testing.T) {
		t.Parallel()
		rig := newSessionKeySetRig(t, verifierOne)
		rig.project(t, deploying(firstCommit, digestBoth))
		replica := rig.replica(t, "replica-a",
			googlesessionkeys.Pair{Kid: signingKid, KeyVersion: verifierOne},
			googlesessionkeys.Pair{Kid: incomingKid, KeyVersion: verifierTwo})

		replica.publish(t)
		assertNothingPublished(t, rig, replica)
	})
}

// assertNothingPublished is the whole of what a failed publication must leave: no document, no
// claim, no confirmation and a refusal an operator can read.
func assertNothingPublished(t *testing.T, rig *sessionKeySetRig, replica *keySetReplica) {
	t.Helper()
	if stored := rig.stored(); len(stored) != 0 {
		t.Fatalf("the destination holds %d versions; want none, not a set missing a key", len(stored))
	}
	if n := rig.attempts(); n != 0 {
		t.Fatalf("%d adds were asked for; want none", n)
	}
	if held := rig.row(t); held.Verified != 0 || held.Outstanding() {
		t.Fatalf("the publication row is %+v; want nothing verified and nothing claimed", held)
	}
	if lines := replica.confirmed(); len(lines) != 0 {
		t.Fatalf("%s holds %v; want no series", verifiedMetric, lines)
	}
	if refusals := replica.refusals(t); len(refusals) != 1 || !errors.Is(refusals[0], jwkspublish.ErrPublish) {
		t.Fatalf("the replica refused with %v; want one refusal of the publication", refusals)
	}
}
