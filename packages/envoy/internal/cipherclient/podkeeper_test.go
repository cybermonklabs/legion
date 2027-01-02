//go:build unix

package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	keeperPodAccount = "system:serviceaccount:harness:harness"
	keeperPodUID     = "22222222-3333-4444-5555-666666666666"
	keeperService    = "harness"
	keeperLockWait   = "cipherclient: another enrolment holds the enrollment lock of the pod's directory, so this one waits for it"
)

var keeperStart = time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

// keeperToken is a projected token of the keeper's pod; serial tells one token from the next.
func keeperToken(t *testing.T, serial int) string {
	t.Helper()
	claims, err := json.Marshal(map[string]any{
		"iss": "https://kubernetes.example/cluster", "aud": []string{"agent-secrets"}, "sub": keeperPodAccount,
		"jti":           fmt.Sprintf("token-%d", serial),
		"kubernetes.io": map[string]any{"pod": map[string]any{"uid": keeperPodUID}},
	})
	require.NoError(t, err)
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc.EncodeToString(claims) + ".c2ln"
}

func writeKeeperToken(t *testing.T, path, token string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(token+"\n"), 0o600))
}

// keeperCall is a call the broker took, at its fake's time.
type keeperCall struct {
	path  string
	proof string
	body  map[string]any
	at    time.Time
}

// keeperBroker answers as the broker does: the enrollment of a thumbprint it holds live answers
// 200 with that enrollment's id and the lease it holds, any other 201 with a new one, and the
// renewal of an enrollment it ended answers ENROLLMENT_NOT_LIVE. A lease ends an hour after the
// fake's now when the broker makes or renews its enrollment, and only a renewal moves it.
type keeperBroker struct {
	clock  *clocktest.Fake
	server *httptest.Server

	mu       sync.Mutex
	calls    []keeperCall
	live     map[string]string
	leases   map[string]time.Time
	ended    map[string]bool
	renewsOf map[string]int
	made     int
	// endsAtOnce ends each enrollment as the broker makes it, noLease answers each renewal with
	// no lease end, and refusal refuses each renewal for good with that code. endAfter ends each
	// enrollment once the broker renewed it that many times, and slotHeld answers each enrolment
	// 409 ALREADY_ENROLLED, as the broker does while another key's enrollment of the pod is live.
	// unavailable answers each renewal 503, a failure the keeper tries again.
	endsAtOnce  bool
	noLease     bool
	refusal     string
	endAfter    int
	slotHeld    bool
	unavailable bool
}

func newKeeperBroker(t *testing.T, fake *clocktest.Fake) *keeperBroker {
	t.Helper()
	b := &keeperBroker{clock: fake, live: map[string]string{}, leases: map[string]time.Time{}, ended: map[string]bool{}, renewsOf: map[string]int{}}
	b.server = httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(b.server.Close)
	return b
}

func (b *keeperBroker) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	body := map[string]any{}
	_ = json.Unmarshal(raw, &body)
	b.mu.Lock()
	b.calls = append(b.calls, keeperCall{path: r.URL.Path, proof: r.Header.Get("Proof"), body: body, at: b.clock.Now()})
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	renewed, renewal := strings.CutPrefix(r.URL.Path, "/v1/enrollments/")
	switch {
	case r.URL.Path == "/v1/launcher-credentials/token":
		_ = json.NewEncoder(w).Encode(map[string]any{"credential_id": "credential-of-the-pod", "expires_at": b.clock.Now().Add(time.Hour)})
	case r.URL.Path == "/v1/enrollments":
		thumbprint, _ := body["thumbprint"].(string)
		b.mu.Lock()
		if b.slotHeld {
			b.mu.Unlock()
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "ALREADY_ENROLLED", "error": "another enrollment of this pod is live"})
			return
		}
		id, live := b.live[thumbprint]
		if !live {
			b.made++
			id = fmt.Sprintf("enrollment-%d", b.made)
			b.live[thumbprint] = id
			b.leases[id] = b.clock.Now().Add(time.Hour)
			if b.endsAtOnce {
				b.ended[id] = true
				delete(b.live, thumbprint)
			}
		}
		lease := b.leases[id]
		b.mu.Unlock()
		if live {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusCreated)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"enrollment_id": id, "lease_expires_at": lease})
	case renewal && strings.HasSuffix(renewed, "/renew"):
		b.mu.Lock()
		if b.unavailable {
			b.mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "UNAVAILABLE", "error": "the broker cannot renew now"})
			return
		}
		id := strings.TrimSuffix(renewed, "/renew")
		if b.endAfter > 0 && !b.ended[id] {
			b.renewsOf[id]++
			if b.renewsOf[id] > b.endAfter {
				b.endLocked(id)
			}
		}
		ended, noLease, refusal := b.ended[id], b.noLease, b.refusal
		lease := b.clock.Now().Add(time.Hour)
		if !ended && refusal == "" && !noLease {
			b.leases[id] = lease
		}
		b.mu.Unlock()
		switch {
		case ended:
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "ENROLLMENT_NOT_LIVE", "error": "enrollment is not live"})
		case refusal != "":
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": refusal, "error": "the broker refuses this renewal for good"})
		case noLease:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"lease_expires_at": lease})
		}
	default:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "NOT_FOUND", "error": r.URL.Path})
	}
}

// end ends the enrollment id: its renewals answer ENROLLMENT_NOT_LIVE, and its key enrols anew.
func (b *keeperBroker) end(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.endLocked(id)
}

func (b *keeperBroker) endLocked(id string) {
	b.ended[id] = true
	for thumbprint, live := range b.live {
		if live == id {
			delete(b.live, thumbprint)
		}
	}
}

// endAtOnce, while on, has each enrolment answer 201 with a new enrollment, whose first renewal
// answers ENROLLMENT_NOT_LIVE.
func (b *keeperBroker) endAtOnce(on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.endsAtOnce = on
}

// answerNoLease has each renewal answer 200 with no lease end while on.
func (b *keeperBroker) answerNoLease(on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.noLease = on
}

// endAfterRenewals ends each enrollment once the broker renewed it n times: its next renewal
// answers ENROLLMENT_NOT_LIVE.
func (b *keeperBroker) endAfterRenewals(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.endAfter = n
}

// holdSlot answers each enrolment 409 ALREADY_ENROLLED.
func (b *keeperBroker) holdSlot() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.slotHeld = true
}

// refuseRenewals has each renewal refused for good with code.
func (b *keeperBroker) refuseRenewals(code string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refusal = code
}

// failRenewals has each renewal answer 503 while on.
func (b *keeperBroker) failRenewals(on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.unavailable = on
}

func (b *keeperBroker) enrollmentsMade() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.made
}

func (b *keeperBroker) callsSoFar() []keeperCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.calls)
}

func (b *keeperBroker) callsTo(match func(path string) bool) []keeperCall {
	var matched []keeperCall
	for _, call := range b.callsSoFar() {
		if match(call.path) {
			matched = append(matched, call)
		}
	}
	return matched
}

func (b *keeperBroker) renewals() []keeperCall {
	return b.callsTo(func(path string) bool { return strings.HasSuffix(path, "/renew") })
}

func (b *keeperBroker) enrolments() []keeperCall {
	return b.callsTo(func(path string) bool { return path == "/v1/enrollments" })
}

func callPaths(calls []keeperCall) []string {
	paths := make([]string, len(calls))
	for i, call := range calls {
		paths[i] = call.path
	}
	return paths
}

func newTestKeeper(t *testing.T, b *keeperBroker, fake *clocktest.Fake, tokenFile, dir string) *PodKeeper {
	t.Helper()
	keeper, err := NewPodKeeper(PodKeeperConfig{
		Broker: cipheraddr.New(b.server.URL), Service: keeperService, TokenFile: tokenFile, Dir: dir, HTTP: ownHTTPClient(t),
	})
	require.NoError(t, err)
	keeper.clock = fake
	return keeper
}

// logTo sends keeper's log, at every level, to a buffer of JSON lines that the test reads. It
// comes before Start.
func logTo(keeper *PodKeeper) *logtest.Buffer {
	logs := &logtest.Buffer{}
	keeper.log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logs
}

// logged is the lines of logs whose message is msg, each as its level and the attributes keys
// name.
func logged(t *testing.T, logs *logtest.Buffer, msg string, keys ...string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] != msg {
			continue
		}
		picked := map[string]any{"level": line["level"]}
		for _, key := range keys {
			picked[key] = line[key]
		}
		lines = append(lines, picked)
	}
	return lines
}

// keeperStopBound bounds the wait for a keeper that was told to stop, which stops at once: a
// keeper stuck in a wait its context cannot end fails its test here, not at the test binary's
// deadline.
const keeperStopBound = 10 * time.Second

// stopsWithin answers the error of stop, which must return within keeperStopBound.
func stopsWithin(t *testing.T, what string, stop func() error) error {
	t.Helper()
	answered := make(chan error, 1)
	go func() { answered <- stop() }()
	err, ok := testwait.Within[error](answered, keeperStopBound)
	if !ok {
		t.Fatalf("%s did not return within %s", what, keeperStopBound)
	}
	return err
}

// startKeeper starts keeper, and at the test's end stops it and waits, bounded, for it to stop.
// Start is bounded as well: with a free lock and a broker that answers at once it waits on no
// timer, so a Start that waits on the fake clock, which only the test moves, fails here.
func startKeeper(t *testing.T, keeper *PodKeeper) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = stopsWithin(t, "the keeper's Wait at the test's end", keeper.Wait)
	})
	require.NoError(t, stopsWithin(t, "Start", func() error { return keeper.Start(ctx) }))
	return cancel
}

// holdKeeperLock holds dir's enrollment lock through an open file description of its own, as an
// agent-secrets enroll --pod in another process holds it, until the test ends or the answered
// func lets go. A cleanup registered after it runs before it, while the lock is still held.
func holdKeeperLock(t *testing.T, dir string) func() {
	t.Helper()
	unlock, err := LockPodFile(filepath.Join(dir, PodLockFile), "the test's directory", nil)
	require.NoError(t, err)
	release := sync.OnceFunc(unlock)
	t.Cleanup(release)
	return release
}

// awaitRenewal waits until the keeper's one wait, for its next renewal or the next try of
// another step, is armed for at.
func awaitRenewal(t *testing.T, fake *clocktest.Fake, at time.Time, what string) {
	t.Helper()
	testwait.Until(t, what, func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, len(armed) == 1 && armed[0].Equal(at)
	})
}

// awaitPause waits until the keeper's one wait is armed, or until the broker has seen more than
// made enrolments, and answers the waits armed and the enrolments seen: a keeper that enrols again
// at once arms no wait, so its next enrolment ends this wait.
func awaitPause(t *testing.T, fake *clocktest.Fake, broker *keeperBroker, made int, what string) ([]time.Time, []keeperCall) {
	t.Helper()
	type pause struct {
		armed      []time.Time
		enrolments []keeperCall
	}
	seen := testwait.Until(t, what, func() (pause, bool) {
		p := pause{armed: fake.Armed(), enrolments: broker.enrolments()}
		return p, len(p.armed) == 1 || len(p.enrolments) > made
	})
	return seen.armed, seen.enrolments
}

// requireLease requires keeper's Lease to answer id and ends, or no lease where id is "".
func requireLease(t *testing.T, keeper *PodKeeper, id string, ends time.Time, why string) {
	t.Helper()
	gotID, gotEnds := keeper.Lease()
	require.Equal(t, id, gotID, why)
	require.True(t, gotEnds.Equal(ends), "%s: the lease ends at %s, want %s", why, gotEnds, ends)
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info.Mode().Perm()
}

func TestAPodKeeperWritesTheFilesEnrollPodWrites(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")
	token := keeperToken(t, 1)
	writeKeeperToken(t, tokenFile, token)
	dir := filepath.Join(t.TempDir(), "keys")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, PodEnrollmentErrorFile), []byte("an earlier enrolment's refusal\n"), 0o600))
	keeper := newTestKeeper(t, broker, fake, tokenFile, dir)
	startKeeper(t, keeper)

	require.Equal(t, "enrollment-1", keeper.EnrollmentID())
	enrollment, err := os.ReadFile(filepath.Join(dir, PodEnrollmentFile))
	require.NoError(t, err)
	require.Equal(t, "enrollment-1\n", string(enrollment), "the enrollment file holds the id and a newline, as enroll --pod writes it")
	require.Equal(t, os.FileMode(0o600), fileMode(t, filepath.Join(dir, PodEnrollmentFile)))
	keyPEM, err := os.ReadFile(filepath.Join(dir, PodKeyFile))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), fileMode(t, filepath.Join(dir, PodKeyFile)))
	block, rest := pem.Decode(keyPEM)
	require.NotNil(t, block, "key.pem is a PEM file")
	require.Equal(t, "PRIVATE KEY", block.Type, "key.pem is the PKCS#8 PEM block enroll --pod writes")
	require.Empty(t, rest, "key.pem holds its one block and nothing after it")
	pkcs8, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	require.NoError(t, err, "key.pem's block is PKCS#8")
	key, err := ParsePEMKey(keyPEM, PodKeyFile)
	require.NoError(t, err)
	require.True(t, key.Equal(pkcs8), "the key the keeper signs with is the PKCS#8 key in key.pem")
	for _, gone := range []string{PodKeyWaitFile, PodEnrollmentErrorFile} {
		_, err := os.Stat(filepath.Join(dir, gone))
		require.ErrorIs(t, err, os.ErrNotExist, "%s stays after an enrolment that succeeded", gone)
	}

	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	require.NoError(t, err)
	awaitRenewal(t, fake, keeperStart.Add(20*time.Minute), "the wait after the first renewal, a third of the hour's lease")
	calls := broker.callsSoFar()
	require.Equal(t, []string{"/v1/launcher-credentials/token", "/v1/enrollments", "/v1/enrollments/enrollment-1/renew"}, callPaths(calls))
	require.Equal(t, token, calls[0].body["token"])
	enrol := calls[1].body
	require.Equal(t, "pod", enrol["kind"])
	require.Equal(t, keeperPodUID, enrol["runtime_id"])
	require.Equal(t, thumbprint, enrol["thumbprint"], "the enrollment is of key.pem's key")
	require.Equal(t, token, enrol["pod_token"])
	verifier := &proof.Verifier{
		Skew: time.Minute,
		Lookup: func(_ context.Context, id string) (proof.Enrollment, bool, error) {
			return proof.Enrollment{Thumbprint: thumbprint}, id == "enrollment-1", nil
		},
		LookupLauncher: func(context.Context, string) (string, bool, error) { return "", false, nil },
		Replay:         func(context.Context, string, time.Time) (bool, error) { return true, nil },
	}
	_, err = verifier.Verify(context.Background(), calls[2].proof, http.MethodPost, broker.server.URL+"/v1/enrollments/enrollment-1/renew", time.Now())
	require.NoError(t, err, "the renewal is signed by key.pem's key for the enrollment the file names")
	require.Equal(t, token, calls[2].body["pod_token"])
}

func TestAPodKeeperStartedAgainTakesUpItsKeyAndEnrollment(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	dir := t.TempDir()
	first := newTestKeeper(t, broker, fake, tokenFile, dir)
	stop := startKeeper(t, first)
	awaitRenewal(t, fake, keeperStart.Add(20*time.Minute), "the first keeper's wait after its first renewal")
	stop()
	require.NoError(t, stopsWithin(t, "the first keeper's Wait after its context ended", first.Wait))
	keyPEM, err := os.ReadFile(filepath.Join(dir, PodKeyFile))
	require.NoError(t, err)
	before := len(broker.callsSoFar())
	// The clock moves on before the second keeper starts, so the lease its renewal of the
	// enrollment it takes up wins (70 minutes after keeperStart) differs from the lease the
	// broker's take-up answer names, which no renewal has moved since the first keeper's.
	fake.Set(keeperStart.Add(10 * time.Minute))

	second := newTestKeeper(t, broker, fake, tokenFile, dir)
	logs := logTo(second)
	startKeeper(t, second)
	require.Equal(t, "enrollment-1", second.EnrollmentID(), "a keeper started again takes up the live enrollment of the key it holds")
	require.Equal(t, []map[string]any{
		{"level": "INFO", "enrollment": "enrollment-1", "lease_expires_at": keeperStart.Add(70 * time.Minute).Format(time.RFC3339), "enrolled": false},
	}, logged(t, logs, "cipherclient: the pod's enrollment is live", "enrollment", "lease_expires_at", "enrolled"),
		"a keeper started again logs the enrollment it took up, with the lease of the renewal that took it up")
	again, err := os.ReadFile(filepath.Join(dir, PodKeyFile))
	require.NoError(t, err)
	require.Equal(t, string(keyPEM), string(again), "a keeper started again keeps key.pem")
	enrollment, err := os.ReadFile(filepath.Join(dir, PodEnrollmentFile))
	require.NoError(t, err)
	require.Equal(t, "enrollment-1\n", string(enrollment))
	awaitRenewal(t, fake, keeperStart.Add(30*time.Minute), "the second keeper's wait after its first renewal, a third of what is left of its lease")
	calls := broker.callsSoFar()[before:]
	require.Equal(t, []string{
		"/v1/launcher-credentials/token", "/v1/enrollments",
		"/v1/enrollments/enrollment-1/renew", "/v1/enrollments/enrollment-1/renew",
	}, callPaths(calls), "the enrollment the broker holds live is renewed at once, and then by the renewals")
	key, err := ParsePEMKey(keyPEM, PodKeyFile)
	require.NoError(t, err)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	require.NoError(t, err)
	require.Equal(t, thumbprint, calls[1].body["thumbprint"])
	require.Equal(t, 1, broker.enrollmentsMade(), "the broker made one enrollment in all")
}

func TestAPodKeeperThatTakesUpAnEnrollmentKeepsItsLeaseEndWhenTheRenewalNamesNone(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	dir := t.TempDir()
	first := newTestKeeper(t, broker, fake, tokenFile, dir)
	stop := startKeeper(t, first)
	awaitRenewal(t, fake, keeperStart.Add(20*time.Minute), "the first keeper's wait after its first renewal")
	stop()
	require.NoError(t, stopsWithin(t, "the first keeper's Wait after its context ended", first.Wait))
	fake.Set(keeperStart.Add(10 * time.Minute))
	broker.answerNoLease(true)

	second := newTestKeeper(t, broker, fake, tokenFile, dir)
	startKeeper(t, second)
	require.Equal(t, 1, broker.enrollmentsMade(), "the second keeper took up the enrollment")
	requireLease(t, second, "enrollment-1", keeperStart.Add(time.Hour), "a take-up renewal that names no lease end keeps the end the broker's take-up answer named")
}

func TestAPodKeeperKeyIsTheKeyItEnrolsWhateverKeyPemHolds(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	dir := t.TempDir()
	keeper := newTestKeeper(t, broker, fake, tokenFile, dir)
	require.Nil(t, keeper.Key(), "a keeper that has not started holds no key")
	startKeeper(t, keeper)
	awaitRenewal(t, fake, keeperStart.Add(20*time.Minute), "the wait after the first renewal")
	held, err := LoadPEMKey(filepath.Join(dir, PodKeyFile), PodKeyFile)
	require.NoError(t, err)
	requireKey(t, keeper, held, "Key is the key the keeper enrolled")

	// Another enrolment puts its own key in key.pem while the keeper's lease is live.
	other, err := proof.NewKey()
	require.NoError(t, err)
	otherPEM, err := EncodePEMKey(other)
	require.NoError(t, err)
	require.NoError(t, WriteFileAtomic(filepath.Join(dir, PodKeyFile), otherPEM))
	requireLease(t, keeper, "enrollment-1", keeperStart.Add(time.Hour), "the keeper's lease is live")
	requireKey(t, keeper, held, "Key stays the key of the live lease, not the key key.pem holds now")

	broker.end("enrollment-1")
	fake.Set(keeperStart.Add(20 * time.Minute))
	testwait.Until(t, "the keeper names the enrollment it made again", func() (string, bool) {
		id := keeper.EnrollmentID()
		return id, id == "enrollment-2"
	})
	requireKey(t, keeper, held, "the keeper enrols the same key again, and Key stays that key")
	thumbprint, err := proof.Thumbprint(&held.PublicKey)
	require.NoError(t, err)
	enrolments := broker.enrolments()
	require.Len(t, enrolments, 2)
	require.Equal(t, thumbprint, enrolments[1].body["thumbprint"], "the enrolment again enrols the key Key names")
}

// requireKey fails the test, where Equal on a nil key would panic and stop the whole test binary.
func requireKey(t *testing.T, keeper *PodKeeper, want *ecdsa.PrivateKey, msg string) {
	t.Helper()
	got := keeper.Key()
	require.NotNil(t, got, msg)
	require.True(t, got.Equal(want), msg)
}

func TestAPodKeeperRenewsWithTheTokenItReadsBeforeEachRenewal(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")
	first, rotated := keeperToken(t, 1), keeperToken(t, 2)
	writeKeeperToken(t, tokenFile, first)
	keeper := newTestKeeper(t, broker, fake, tokenFile, t.TempDir())
	startKeeper(t, keeper)
	awaitRenewal(t, fake, keeperStart.Add(20*time.Minute), "the wait after the first renewal")
	require.Len(t, broker.renewals(), 1, "the keeper renews once, then waits for a third of the lease")

	writeKeeperToken(t, tokenFile, rotated)
	fake.Set(keeperStart.Add(20 * time.Minute))
	awaitRenewal(t, fake, keeperStart.Add(40*time.Minute), "the wait after the second renewal")
	renewals := broker.renewals()
	require.Len(t, renewals, 2)
	require.Equal(t, first, renewals[0].body["pod_token"])
	require.Equal(t, rotated, renewals[1].body["pod_token"], "the second renewal sends the token the file holds then")
}

func TestAPodKeeperEnrolsAgainWhenTheBrokerEndsItsEnrollment(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	dir := t.TempDir()
	keeper := newTestKeeper(t, broker, fake, tokenFile, dir)
	startKeeper(t, keeper)
	awaitRenewal(t, fake, keeperStart.Add(20*time.Minute), "the wait after the first renewal")
	keyPEM, err := os.ReadFile(filepath.Join(dir, PodKeyFile))
	require.NoError(t, err)
	enrollmentPath := filepath.Join(dir, PodEnrollmentFile)
	before, err := os.Stat(enrollmentPath)
	require.NoError(t, err)

	broker.end("enrollment-1")
	fake.Set(keeperStart.Add(20 * time.Minute))
	testwait.Until(t, "the keeper names the enrollment it made again", func() (string, bool) {
		id := keeper.EnrollmentID()
		return id, id == "enrollment-2"
	})
	awaitRenewal(t, fake, keeperStart.Add(40*time.Minute), "the wait after the new enrollment's first renewal")

	enrollment, err := os.ReadFile(enrollmentPath)
	require.NoError(t, err)
	require.Equal(t, "enrollment-2\n", string(enrollment))
	require.Equal(t, os.FileMode(0o600), fileMode(t, enrollmentPath))
	after, err := os.Stat(enrollmentPath)
	require.NoError(t, err)
	require.False(t, os.SameFile(before, after), "the new id replaces the file by a rename, so no reader finds a part of it")
	again, err := os.ReadFile(filepath.Join(dir, PodKeyFile))
	require.NoError(t, err)
	require.Equal(t, string(keyPEM), string(again), "the keeper enrols the same key again")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	require.Equal(t, []string{PodLockFile, PodEnrollmentFile, PodKeyFile}, names, "no temporary file stays")
	renewals := broker.renewals()
	require.Equal(t, []string{
		"/v1/enrollments/enrollment-1/renew", "/v1/enrollments/enrollment-1/renew", "/v1/enrollments/enrollment-2/renew",
	}, callPaths(renewals))
}

func TestAPodKeeperEnrolsTheKeyItHoldsAgainWhenKeyPemIsGone(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	dir := t.TempDir()
	keeper := newTestKeeper(t, broker, fake, tokenFile, dir)
	startKeeper(t, keeper)
	awaitRenewal(t, fake, keeperStart.Add(20*time.Minute), "the wait after the first renewal")
	keyPEM, err := os.ReadFile(filepath.Join(dir, PodKeyFile))
	require.NoError(t, err)
	key, err := ParsePEMKey(keyPEM, PodKeyFile)
	require.NoError(t, err)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	require.NoError(t, err)

	require.NoError(t, os.Remove(filepath.Join(dir, PodKeyFile)))
	broker.end("enrollment-1")
	fake.Set(keeperStart.Add(20 * time.Minute))
	testwait.Until(t, "the keeper names the enrollment it made again", func() (string, bool) {
		id := keeper.EnrollmentID()
		return id, id == "enrollment-2"
	})
	awaitRenewal(t, fake, keeperStart.Add(40*time.Minute), "the wait after the new enrollment's first renewal")

	enrolments := broker.enrolments()
	require.Len(t, enrolments, 2)
	require.Equal(t, thumbprint, enrolments[0].body["thumbprint"])
	require.Equal(t, thumbprint, enrolments[1].body["thumbprint"], "the keeper enrols the key it holds again, not one it makes for an empty directory")
	again, err := os.ReadFile(filepath.Join(dir, PodKeyFile))
	require.NoError(t, err)
	require.Equal(t, string(keyPEM), string(again), "the keeper writes the key it holds back to key.pem, beside its enrollment")
	enrollment, err := os.ReadFile(filepath.Join(dir, PodEnrollmentFile))
	require.NoError(t, err)
	require.Equal(t, "enrollment-2\n", string(enrollment))
	_, err = os.Stat(filepath.Join(dir, PodKeyWaitFile))
	require.ErrorIs(t, err, os.ErrNotExist, "the keeper made no key, so no key's wait is recorded")
}

func TestAPodKeeperWaitsLongerBeforeEachEnrolmentTheBrokerEndsAtOnce(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	broker.endAtOnce(true)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	keeper := newTestKeeper(t, broker, fake, tokenFile, t.TempDir())
	startKeeper(t, keeper)

	// Start enrols at keeperStart. The broker ends each new enrollment before its first renewal,
	// so the keeper waits before each next enrolment, and the wait doubles up to its cap.
	enrolled := []time.Time{keeperStart}
	for _, wait := range []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second, 10 * time.Second} {
		next := enrolled[len(enrolled)-1].Add(wait)
		armed, made := awaitPause(t, fake, broker, len(enrolled), fmt.Sprintf("the keeper's wait of %s after enrolment %d", wait, len(enrolled)))
		require.Len(t, made, len(enrolled), "the keeper enrolled again before it waited %s", wait)
		require.Equal(t, []time.Time{next}, armed, "the keeper's wait after enrolment %d", len(enrolled))
		fake.Set(next)
		enrolled = append(enrolled, next)
	}
	armed, made := awaitPause(t, fake, broker, len(enrolled), "the keeper's wait after its last enrolment")
	require.Equal(t, []time.Time{enrolled[len(enrolled)-1].Add(10 * time.Second)}, armed, "the wait stays at its cap")
	at := make([]time.Time, len(made))
	for i, call := range made {
		at[i] = call.at
	}
	require.Equal(t, enrolled, at, "the broker saw each enrolment after the wait before it, not back to back")
	require.Len(t, broker.renewals(), len(enrolled), "each enrollment was renewed once, and refused")
}

func TestAPodKeeperWaitsLongerAfterEachRenewalThatNamesNoLease(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	broker.answerNoLease(true)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	keeper := newTestKeeper(t, broker, fake, tokenFile, t.TempDir())
	startKeeper(t, keeper)
	floor := keeper.model.BackoffInitial

	armed := fake.AwaitArmed(t, "the wait after a renewal that named no lease end", 1)
	require.Equal(t, []time.Time{keeperStart.Add(floor)}, armed, "a renewal with no lease end waits the first backoff, not a third of a second")
	requireLease(t, keeper, "enrollment-1", keeperStart.Add(time.Hour), "a renewal that names no lease end keeps the end the enrolment named")
	fake.Set(keeperStart.Add(floor))
	armed = fake.AwaitArmed(t, "the wait after the second renewal that named no lease end", 1)
	require.Equal(t, []time.Time{keeperStart.Add(3 * floor)}, armed, "the wait doubles while renewals name no lease end")
	fake.Set(keeperStart.Add(3 * floor))
	armed = fake.AwaitArmed(t, "the wait after the third renewal that named no lease end", 1)
	require.Equal(t, []time.Time{keeperStart.Add(7 * floor)}, armed, "the wait doubles while renewals name no lease end")
	require.Len(t, broker.renewals(), 3, "the keeper renewed once after each wait")

	// A renewal with a lease puts the keeper back on a third of it, and the next renewal that
	// names no lease end waits the first backoff again.
	broker.answerNoLease(false)
	fake.Set(keeperStart.Add(7 * floor))
	renewedAt := keeperStart.Add(7 * floor)
	awaitRenewal(t, fake, renewedAt.Add(20*time.Minute), "the wait after a renewal of an hour's lease")
	broker.answerNoLease(true)
	fake.Set(renewedAt.Add(20 * time.Minute))
	awaitRenewal(t, fake, renewedAt.Add(20*time.Minute).Add(floor), "the wait after a renewal with no lease end that follows one with a lease")
	require.Len(t, broker.renewals(), 5)
}

func TestAPodKeeperWaitsLongerBeforeEachEnrolmentTheBrokerEndsSoonAfterARenewal(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	// The broker renews each enrollment once, with no lease end, and answers its next renewal,
	// the first backoff later, ENROLLMENT_NOT_LIVE: a renewal succeeded, but the enrollment did
	// not last, so the keeper's backoff goes on doubling.
	broker.answerNoLease(true)
	broker.endAfterRenewals(1)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	keeper := newTestKeeper(t, broker, fake, tokenFile, t.TempDir())
	startKeeper(t, keeper)
	floor := keeper.model.BackoffInitial

	at := keeperStart
	for i, wait := range []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second, 10 * time.Second} {
		at = at.Add(floor)
		awaitRenewal(t, fake, at, fmt.Sprintf("enrollment %d's wait after its one renewal", i+1))
		fake.Set(at)
		at = at.Add(wait)
		awaitRenewal(t, fake, at, fmt.Sprintf("the keeper's wait of %s before enrolment %d", wait, i+2))
		require.Equal(t, i+1, broker.enrollmentsMade(), "the keeper enrolled again before it waited %s", wait)
		fake.Set(at)
	}
	awaitRenewal(t, fake, at.Add(floor), "the last enrollment's wait after its one renewal")
	require.Equal(t, 6, broker.enrollmentsMade())
}

func TestAPodKeeperHoldsNoLeaseOnceItsLeaseEndsWhileItsRenewalsFail(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	broker.failRenewals(true)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	keeper := newTestKeeper(t, broker, fake, tokenFile, t.TempDir())
	requireLease(t, keeper, "", time.Time{}, "a keeper that has not started holds no lease")
	startKeeper(t, keeper)

	// Each move goes to exactly the time of the keeper's one armed wait: a move past it fires the
	// wait on the way, and the keeper could then act at any time between the two.
	retry := keeperStart.Add(2 * time.Second)
	awaitRenewal(t, fake, retry, "the wait after the first renewal failed")
	requireLease(t, keeper, "enrollment-1", keeperStart.Add(time.Hour), "the keeper holds the lease its enrolment named, while its renewals fail")
	broker.failRenewals(false)
	fake.Set(retry)
	renewal := retry.Add(20 * time.Minute)
	awaitRenewal(t, fake, renewal, "the wait after the renewal at 2 seconds")
	ends := retry.Add(time.Hour)
	requireLease(t, keeper, "enrollment-1", ends, "a renewal moves the lease's end to the end it names")

	broker.failRenewals(true)
	fake.Set(renewal)
	awaitRenewal(t, fake, renewal.Add(2*time.Second), "the wait after the renewal at 20 minutes 2 seconds failed")
	requireLease(t, keeper, "enrollment-1", ends, "a failed renewal takes no lease away while the lease lasts")
	// Only the keeper's clock reaches the lease's end, and its retry still waits, so nothing but
	// Lease's own reading of the clock can take the lease away.
	fake.StepWall(ends.Sub(fake.Now()))
	awaitRenewal(t, fake, renewal.Add(2*time.Second), "the keeper's retry, which still waits once its clock reaches the lease's end")
	requireLease(t, keeper, "", time.Time{}, "the keeper holds no lease once its clock reaches the lease's end")
	require.Equal(t, "enrollment-1", keeper.EnrollmentID(), "the directory still names the enrollment")
	require.Len(t, broker.enrolments(), 1, "the keeper did not enrol again: the broker never said the enrollment was not live")
}

func TestAPodKeeperHoldsNoLeaseFromTheEndOfItsEnrollmentUntilItEnrolsAgain(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	broker.endAtOnce(true)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	keeper := newTestKeeper(t, broker, fake, tokenFile, t.TempDir())
	stop := startKeeper(t, keeper)

	// The broker ends enrollment-1 as it makes it, so its first renewal answers
	// ENROLLMENT_NOT_LIVE and the keeper waits the first backoff before it enrols again.
	awaitRenewal(t, fake, keeperStart.Add(2*time.Second), "the wait before the keeper enrols again")
	requireLease(t, keeper, "", time.Time{}, "the keeper holds no lease from the broker's answer that the enrollment is not live, an hour before the lease's end")
	require.Equal(t, "enrollment-1", keeper.EnrollmentID(), "the directory still names the enrollment")

	broker.endAtOnce(false)
	broker.failRenewals(true)
	fake.Set(keeperStart.Add(2 * time.Second))
	awaitRenewal(t, fake, keeperStart.Add(4*time.Second), "the wait after the new enrollment's first renewal failed")
	requireLease(t, keeper, "enrollment-2", keeperStart.Add(2*time.Second).Add(time.Hour), "the keeper holds the lease of the enrolment that succeeded, before any renewal of it")

	stop()
	require.NoError(t, stopsWithin(t, "the keeper's Wait after its context ended", keeper.Wait))
	requireLease(t, keeper, "", time.Time{}, "a keeper that stopped holds no lease")
}

func TestRestoringAnotherKeyRemovesTheEnrollmentOfTheKeyItReplaces(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	keys := PodKeyDir{Path: dir, Named: "the test's directory"}
	held, err := proof.NewKey()
	require.NoError(t, err)
	restored, err := proof.NewKey()
	require.NoError(t, err)
	heldPEM, err := EncodePEMKey(held)
	require.NoError(t, err)
	require.NoError(t, WriteFileAtomic(filepath.Join(dir, PodKeyFile), heldPEM))
	enrollmentPath := filepath.Join(dir, PodEnrollmentFile)
	require.NoError(t, WriteFileAtomic(enrollmentPath, []byte("enrollment-of-the-held-key\n")))

	require.NoError(t, keys.Restore(held))
	enrollment, err := os.ReadFile(enrollmentPath)
	require.NoError(t, err)
	require.Equal(t, "enrollment-of-the-held-key\n", string(enrollment), "restoring the key key.pem holds changes nothing")

	require.NoError(t, keys.Restore(restored))
	_, err = os.Stat(enrollmentPath)
	require.ErrorIs(t, err, os.ErrNotExist, "a reader would find the restored key beside the enrollment of the key it replaced")
	got, err := LoadPEMKey(filepath.Join(dir, PodKeyFile), PodKeyFile)
	require.NoError(t, err)
	require.True(t, got.Equal(restored), "key.pem holds the restored key")
}

func TestAPodLockForAnEndedContextTakesNoLock(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), PodLockFile)
	ended, end := context.WithCancel(context.Background())
	end()
	unlock, err := LockPodFileContext(ended, clocktest.New(keeperStart), path, "the test's directory", nil)
	if err == nil {
		unlock()
	}
	require.ErrorIs(t, err, context.Canceled, "a context that ended took a free lock")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	unlock, err = LockPodFileContext(ctx, clocktest.New(keeperStart), path, "the test's directory", func() {
		t.Error("the lock is held after the try for an ended context")
		cancel()
	})
	require.NoError(t, err, "the lock is free after the try for an ended context")
	unlock()
}

func TestAPodKeeperRefusedBesideAnotherKeyLeavesThatKeysFilesAsTheyAre(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	dir := t.TempDir()
	keeper := newTestKeeper(t, broker, fake, tokenFile, dir)
	startKeeper(t, keeper)
	awaitRenewal(t, fake, keeperStart.Add(20*time.Minute), "the wait after the first renewal")

	// Another enrolment, as the wait of agent-secrets enroll --pod for a lost key makes one, put
	// its own key and enrollment in the directory, and the broker holds that one live for the pod.
	other, err := proof.NewKey()
	require.NoError(t, err)
	otherPEM, err := EncodePEMKey(other)
	require.NoError(t, err)
	require.NoError(t, WriteFileAtomic(filepath.Join(dir, PodKeyFile), otherPEM))
	require.NoError(t, WriteFileAtomic(filepath.Join(dir, PodEnrollmentFile), []byte("enrollment-of-another-key\n")))
	broker.holdSlot()
	broker.end("enrollment-1")
	fake.Set(keeperStart.Add(20 * time.Minute))
	awaitRenewal(t, fake, keeperStart.Add(21*time.Minute), "the keeper's wait after the broker refused its enrolment: a minute, as enroll --pod waits for a lost key")

	require.Len(t, broker.enrolments(), 2, "the keeper asked to enrol its key again, and was refused")
	keyPEM, err := os.ReadFile(filepath.Join(dir, PodKeyFile))
	require.NoError(t, err)
	require.Equal(t, string(otherPEM), string(keyPEM), "the keeper wrote its key over another enrolment's")
	enrollment, err := os.ReadFile(filepath.Join(dir, PodEnrollmentFile))
	require.NoError(t, err)
	require.Equal(t, "enrollment-of-another-key\n", string(enrollment))
	_, err = os.Stat(filepath.Join(dir, PodEnrollmentErrorFile))
	require.ErrorIs(t, err, os.ErrNotExist, "the keeper recorded its refusal beside another key, whose readers would take it for theirs")

	// The refusal left the keeper's backoff as it was. An enrolment that then fails for another
	// reason, here a token file that is gone, waits the first backoff; after a doubled one it
	// would wait 4 seconds.
	require.NoError(t, os.Remove(tokenFile))
	fake.Set(keeperStart.Add(21 * time.Minute))
	awaitRenewal(t, fake, keeperStart.Add(21*time.Minute).Add(keeper.model.BackoffInitial), "the keeper's wait after an enrolment that failed for want of its token")
	require.Len(t, broker.enrolments(), 2, "an enrolment that failed for want of its token asked the broker nothing")
}

func TestAPodKeeperStopsWithItsContext(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	keeper := newTestKeeper(t, broker, fake, tokenFile, t.TempDir())
	stop := startKeeper(t, keeper)
	awaitRenewal(t, fake, keeperStart.Add(20*time.Minute), "the wait after the first renewal")

	stop()
	require.NoError(t, stopsWithin(t, "the keeper's Wait after its context ended", keeper.Wait), "a keeper whose context ended stopped as asked")
	require.Empty(t, fake.Armed(), "a stopped keeper waits for nothing")
	calls := len(broker.callsSoFar())
	fake.Set(keeperStart.Add(time.Hour))
	require.Len(t, broker.callsSoFar(), calls, "a stopped keeper renews nothing")
}

func TestAPodKeeperStopsWhileAnotherEnrolmentHoldsItsLock(t *testing.T) {
	t.Parallel()
	t.Run("at Start", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(keeperStart)
		broker := newKeeperBroker(t, fake)
		tokenFile := filepath.Join(t.TempDir(), "token")
		writeKeeperToken(t, tokenFile, keeperToken(t, 1))
		dir := t.TempDir()
		holdKeeperLock(t, dir)
		keeper := newTestKeeper(t, broker, fake, tokenFile, dir)
		logs := logTo(keeper)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		started := make(chan error, 1)
		go func() { started <- keeper.Start(ctx) }()
		logtest.AwaitLogged(t, logs, "Start's wait for the lock another enrolment holds", keeperLockWait)

		cancel()
		err := stopsWithin(t, "Start after its context ended in the wait for the lock", func() error { return <-started })
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorIs(t, stopsWithin(t, "Wait after Start stopped", keeper.Wait), context.Canceled, "Wait answers what stopped Start")
		require.Empty(t, fake.Armed(), "a keeper that stopped in the wait for the lock waits for nothing")
		require.Empty(t, broker.callsSoFar(), "a keeper that never took the lock calls nothing")
		require.Empty(t, keeper.EnrollmentID())
	})
	t.Run("as it enrols again", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(keeperStart)
		broker := newKeeperBroker(t, fake)
		tokenFile := filepath.Join(t.TempDir(), "token")
		writeKeeperToken(t, tokenFile, keeperToken(t, 1))
		dir := t.TempDir()
		keeper := newTestKeeper(t, broker, fake, tokenFile, dir)
		logs := logTo(keeper)
		stop := startKeeper(t, keeper)
		awaitRenewal(t, fake, keeperStart.Add(20*time.Minute), "the wait after the first renewal")
		holdKeeperLock(t, dir)
		broker.end("enrollment-1")
		fake.Set(keeperStart.Add(20 * time.Minute))
		logtest.AwaitLogged(t, logs, "the wait, as the keeper enrols again, for the lock another enrolment holds", keeperLockWait)

		stop()
		require.NoError(t, stopsWithin(t, "Wait after the context ended in the wait for the lock", keeper.Wait), "a keeper whose context ended stopped as asked")
		require.Empty(t, fake.Armed(), "a keeper that stopped in the wait for the lock waits for nothing")
		require.Equal(t, 1, broker.enrollmentsMade(), "a keeper that never took the lock again enrols nothing")
	})
}

func TestAPodKeeperTakesTheLockOnceAnotherEnrolmentLetsGo(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	dir := t.TempDir()
	release := holdKeeperLock(t, dir)
	keeper := newTestKeeper(t, broker, fake, tokenFile, dir)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = stopsWithin(t, "the keeper's Wait at the test's end", keeper.Wait)
	})
	started := make(chan error, 1)
	go func() { started <- keeper.Start(ctx) }()
	awaitRenewal(t, fake, keeperStart.Add(podLockPoll), "the keeper's next try for the lock another enrolment holds")
	require.Empty(t, broker.callsSoFar(), "a keeper that waits for the lock calls nothing")

	release()
	fake.Set(keeperStart.Add(podLockPoll))
	require.NoError(t, stopsWithin(t, "Start once the lock is free", func() error { return <-started }))
	require.Equal(t, "enrollment-1", keeper.EnrollmentID())
}

func TestAPodKeeperStopsWhenTheBrokerRefusesARenewalForGood(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	keeper := newTestKeeper(t, broker, fake, tokenFile, t.TempDir())
	startKeeper(t, keeper)
	awaitRenewal(t, fake, keeperStart.Add(20*time.Minute), "the wait after the first renewal")

	broker.refuseRenewals("POD_TOKEN_REQUIRED")
	fake.Set(keeperStart.Add(20 * time.Minute))
	err := stopsWithin(t, "Wait after the broker refused a renewal for good", keeper.Wait)
	var refused *PodRenewalRefused
	require.True(t, errors.As(err, &refused), "Wait answered %v, want the broker's refusal for good", err)
	require.Equal(t, "POD_TOKEN_REQUIRED", refused.Answer.Code)
	require.False(t, refused.Answer.NotLive, "a refusal for good that is not ENROLLMENT_NOT_LIVE enrols nothing again")
	require.Empty(t, fake.Armed(), "a keeper the broker refused for good waits for nothing")
	require.Equal(t, 1, broker.enrollmentsMade())
	require.Len(t, broker.renewals(), 2)
}

func TestAPodKeeperThatCannotReadItsTokenDoesNotStart(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	dir := t.TempDir()
	keeper := newTestKeeper(t, broker, fake, filepath.Join(t.TempDir(), "absent"), dir)
	err := keeper.Start(context.Background())
	var failed *PodEnrolError
	require.True(t, errors.As(err, &failed), "Start answered %v, want the enrolment's failure", err)
	require.Contains(t, failed.Line, "read the file "+keeperTokenSetting+" names")
	require.Equal(t, err, stopsWithin(t, "Wait after Start failed", keeper.Wait), "Wait answers the failure that stopped Start")
	require.Empty(t, broker.callsSoFar(), "a keeper with no token calls nothing")
	require.Empty(t, keeper.EnrollmentID())
}

func TestAPodKeeperLogsItsEnrollmentAndEachRenewal(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(keeperStart)
	broker := newKeeperBroker(t, fake)
	tokenFile := filepath.Join(t.TempDir(), "token")
	token := keeperToken(t, 1)
	writeKeeperToken(t, tokenFile, token)
	dir := t.TempDir()
	keeper := newTestKeeper(t, broker, fake, tokenFile, dir)
	logs := logTo(keeper)
	startKeeper(t, keeper)
	awaitRenewal(t, fake, keeperStart.Add(20*time.Minute), "the wait after the first renewal")
	fake.Set(keeperStart.Add(20 * time.Minute))
	awaitRenewal(t, fake, keeperStart.Add(40*time.Minute), "the wait after the second renewal")
	broker.end("enrollment-1")
	fake.Set(keeperStart.Add(40 * time.Minute))
	awaitRenewal(t, fake, keeperStart.Add(60*time.Minute), "the wait after the new enrollment's first renewal")

	lease := func(after time.Duration) string { return keeperStart.Add(after).Format(time.RFC3339) }
	require.Equal(t, []map[string]any{
		{"level": "INFO", "enrollment": "enrollment-1", "lease_expires_at": lease(time.Hour), "enrolled": true},
	}, logged(t, logs, "cipherclient: the pod's enrollment is live", "enrollment", "lease_expires_at", "enrolled"))
	require.Equal(t, []map[string]any{
		{"level": "INFO", "enrollment": "enrollment-1", "lease_expires_at": lease(time.Hour)},
		{"level": "INFO", "enrollment": "enrollment-1", "lease_expires_at": lease(80 * time.Minute)},
		{"level": "INFO", "enrollment": "enrollment-2", "lease_expires_at": lease(100 * time.Minute)},
	}, logged(t, logs, "cipherclient: the pod's enrollment was renewed", "enrollment", "lease_expires_at"),
		"each renewal is logged with the lease it won, which ends later each time")
	require.Equal(t, []map[string]any{
		{"level": "INFO", "enrollment": "enrollment-2", "ended_enrollment": "enrollment-1", "lease_expires_at": lease(100 * time.Minute)},
	}, logged(t, logs, "cipherclient: the pod enrolled again", "enrollment", "ended_enrollment", "lease_expires_at"))

	keyPEM, err := os.ReadFile(filepath.Join(dir, PodKeyFile))
	require.NoError(t, err)
	block, _ := pem.Decode(keyPEM)
	require.NotNil(t, block)
	secrets := map[string]string{
		"the projected token":        token,
		"the projected token's body": strings.Split(token, ".")[1],
		"key.pem":                    string(keyPEM),
		"key.pem's key":              base64.StdEncoding.EncodeToString(block.Bytes),
	}
	for i, call := range broker.callsSoFar() {
		if call.proof != "" {
			secrets[fmt.Sprintf("the proof of call %d, %s", i, call.path)] = call.proof
		}
	}
	written := logs.String()
	for what, secret := range secrets {
		require.NotContains(t, written, secret, "the keeper's log holds %s", what)
	}
}

func TestAPodRegistrationTakesALoginWhoseExpiryItDoesNotRead(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/launcher-credentials/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"credential_id": "credential-of-the-pod", "expires_at": "not a time"})
		case "/v1/enrollments":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"enrollment_id": "enrollment-of-the-session", "lease_expires_at": time.Now().Add(time.Hour)})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "NOT_FOUND", "error": r.URL.Path})
		}
	}))
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeKeeperToken(t, tokenFile, keeperToken(t, 1))
	session, err := NewAccountSession(AccountSessionConfig{
		Broker: cipheraddr.New(server.URL), HTTP: ownHTTPClient(t), Reason: "the registration's test",
		PodToken: ProjectedToken{Path: tokenFile}, PodService: keeperService, Log: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	registered, err := session.registerPod(t.Context())
	require.NoError(t, err, "a pod's registration uses the credential alone, so an expires_at it never reads refuses nothing")
	require.Equal(t, "enrollment-of-the-session", registered.enrollment)

	broker := &podHTTPBroker{http: ownHTTPClient(t), broker: cipheraddr.New(server.URL)}
	_, _, err = broker.TokenLogin(t.Context(), keeperToken(t, 1), "the keeper's login request")
	require.ErrorContains(t, err, "expires_at", "a keeper, which logs in again before the credential ends, still reads it")
}
