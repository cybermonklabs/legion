//go:build unix

package cipherclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	keeperPodAccount = "system:serviceaccount:harness:harness"
	keeperPodUID     = "22222222-3333-4444-5555-666666666666"
	keeperService    = "harness"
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

type keeperCall struct {
	path  string
	proof string
	body  map[string]any
}

// keeperBroker answers as the broker does: the enrollment of a thumbprint it holds live answers
// 200 with that enrollment's id and any other 201 with a new one, and the renewal of an
// enrollment it ended answers ENROLLMENT_NOT_LIVE. Every lease ends an hour after the fake's now.
type keeperBroker struct {
	clock  *clocktest.Fake
	server *httptest.Server

	mu    sync.Mutex
	calls []keeperCall
	live  map[string]string
	ended map[string]bool
	made  int
}

func newKeeperBroker(t *testing.T, fake *clocktest.Fake) *keeperBroker {
	t.Helper()
	b := &keeperBroker{clock: fake, live: map[string]string{}, ended: map[string]bool{}}
	b.server = httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(b.server.Close)
	return b
}

func (b *keeperBroker) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	body := map[string]any{}
	_ = json.Unmarshal(raw, &body)
	b.mu.Lock()
	b.calls = append(b.calls, keeperCall{path: r.URL.Path, proof: r.Header.Get("Proof"), body: body})
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	renewed, renewal := strings.CutPrefix(r.URL.Path, "/v1/enrollments/")
	switch {
	case r.URL.Path == "/v1/launcher-credentials/token":
		_ = json.NewEncoder(w).Encode(map[string]any{"credential_id": "credential-of-the-pod", "expires_at": b.clock.Now().Add(time.Hour)})
	case r.URL.Path == "/v1/enrollments":
		thumbprint, _ := body["thumbprint"].(string)
		b.mu.Lock()
		id, live := b.live[thumbprint]
		if !live {
			b.made++
			id = fmt.Sprintf("enrollment-%d", b.made)
			b.live[thumbprint] = id
		}
		b.mu.Unlock()
		if live {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusCreated)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"enrollment_id": id, "lease_expires_at": b.clock.Now().Add(time.Hour)})
	case renewal && strings.HasSuffix(renewed, "/renew"):
		b.mu.Lock()
		ended := b.ended[strings.TrimSuffix(renewed, "/renew")]
		b.mu.Unlock()
		if ended {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "ENROLLMENT_NOT_LIVE", "error": "enrollment is not live"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"lease_expires_at": b.clock.Now().Add(time.Hour)})
	default:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "NOT_FOUND", "error": r.URL.Path})
	}
}

// end ends the enrollment id: its renewals answer ENROLLMENT_NOT_LIVE, and its key enrols anew.
func (b *keeperBroker) end(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ended[id] = true
	for thumbprint, live := range b.live {
		if live == id {
			delete(b.live, thumbprint)
		}
	}
}

func (b *keeperBroker) callsSoFar() []keeperCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.calls)
}

func (b *keeperBroker) renewals() []keeperCall {
	var renewals []keeperCall
	for _, call := range b.callsSoFar() {
		if strings.HasSuffix(call.path, "/renew") {
			renewals = append(renewals, call)
		}
	}
	return renewals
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

// startKeeper starts keeper, and stops it and waits for it at the test's end.
func startKeeper(t *testing.T, keeper *PodKeeper) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = keeper.Wait()
	})
	require.NoError(t, keeper.Start(ctx))
	return cancel
}

// awaitRenewal waits until the keeper's one wait for its next renewal is armed for at.
func awaitRenewal(t *testing.T, fake *clocktest.Fake, at time.Time, what string) {
	t.Helper()
	testwait.Until(t, what, func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, len(armed) == 1 && armed[0].Equal(at)
	})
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
	key, err := ParsePEMKey(keyPEM, PodKeyFile)
	require.NoError(t, err)
	encoded, err := EncodePEMKey(key)
	require.NoError(t, err)
	require.Equal(t, string(encoded), string(keyPEM), "key.pem is the PKCS#8 PEM block enroll --pod writes")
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
	require.NoError(t, first.Wait())
	keyPEM, err := os.ReadFile(filepath.Join(dir, PodKeyFile))
	require.NoError(t, err)
	before := len(broker.callsSoFar())

	second := newTestKeeper(t, broker, fake, tokenFile, dir)
	startKeeper(t, second)
	require.Equal(t, "enrollment-1", second.EnrollmentID(), "a keeper started again takes up the live enrollment of the key it holds")
	again, err := os.ReadFile(filepath.Join(dir, PodKeyFile))
	require.NoError(t, err)
	require.Equal(t, string(keyPEM), string(again), "a keeper started again keeps key.pem")
	enrollment, err := os.ReadFile(filepath.Join(dir, PodEnrollmentFile))
	require.NoError(t, err)
	require.Equal(t, "enrollment-1\n", string(enrollment))
	awaitRenewal(t, fake, keeperStart.Add(20*time.Minute), "the second keeper's wait after its first renewal")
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
	broker.mu.Lock()
	made := broker.made
	broker.mu.Unlock()
	require.Equal(t, 1, made, "the broker made one enrollment in all")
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
	var err error
	testwait.Returns(t, "the keeper's Wait after its context ended", func() { err = keeper.Wait() })
	require.NoError(t, err, "a keeper whose context ended stopped as asked")
	calls := len(broker.callsSoFar())
	fake.Set(keeperStart.Add(time.Hour))
	require.Len(t, broker.callsSoFar(), calls, "a stopped keeper renews nothing")
	require.Empty(t, fake.Armed(), "a stopped keeper waits for nothing")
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
	require.Equal(t, err, keeper.Wait(), "Wait answers the failure that stopped Start")
	require.Empty(t, broker.callsSoFar(), "a keeper with no token calls nothing")
	require.Empty(t, keeper.EnrollmentID())
}
