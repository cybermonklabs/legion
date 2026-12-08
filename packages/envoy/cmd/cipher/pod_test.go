//go:build unix

// packages/envoy/cmd/cipher/pod_test.go
//
// The key `enroll --pod` enrols, against the real broker (ciphertest.NewRig: real handlers, real
// Postgres). It skips without BROKER_TEST_DATABASE_URL, as every rig test does.
package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestEnrollPodProvesTheKeyItKeeps: a role's key directory already holds the key.pem `agent-secrets
// keygen` wrote before the role's first hello, and `enroll --pod` enrols that key rather than one
// of its own, so the enrollment the broker makes names that key's thumbprint. A role's trade
// proves the same file (cipherclient.MachineKey), and the broker holds a pod session's trade to
// the key its registration names, so a role whose enrolment and trade proved two keys would be
// refused the trade.
func TestEnrollPodProvesTheKeyItKeeps(t *testing.T) {
	// Not parallel: t.Setenv of AGENT_SECRETS_URL, which cmdEnrollPod reads through brokerBaseURL
	rig := ciphertest.NewRig(t)
	t.Setenv("AGENT_SECRETS_URL", rig.URL)
	out := filepath.Join(t.TempDir(), "keys")

	var stdout, stderr strings.Builder
	if code := cmdKeygen([]string{"--out", out}, &stdout, &stderr); code != 0 {
		t.Fatalf("keygen = exit %d, stderr %q", code, stderr.String())
	}
	kept := strings.TrimSpace(stdout.String())

	tokenFile := writePodToken(t, rig.MintAccountPodToken(t, ciphertest.DaemonAccount, uuid.NewString(), time.Hour))
	stdout.Reset()
	stderr.Reset()
	if code := cmdEnrollPod("legion-daemon", tokenFile, out, podProjects{}, &stdout, &stderr); code != 0 {
		t.Fatalf("enroll --pod over keygen's directory = exit %d, stderr %q", code, stderr.String())
	}
	id := strings.TrimSpace(stdout.String())

	var enrolled string
	if err := rig.Store.Pool.QueryRow(context.Background(), `select thumbprint from enrollments where id=$1 and revoked_at is null`, id).
		Scan(&enrolled); err != nil {
		t.Fatalf("read the enrollment %q the broker made: %v", id, err)
	}
	if enrolled != kept {
		t.Fatalf("enroll --pod's enrollment %s names the key of thumbprint %s, want the key.pem keygen wrote, %s", id, enrolled, kept)
	}
}

// TestEnrollPodAgainstTheBrokerWaitsOutAnUnreadableKeySetsRetryAfter: enroll --pod against the
// real broker while the key set of the issuer that signed the pod's token cannot be read. The
// broker answers two token logins 503 ISSUER_UNAVAILABLE with Retry-After: 5, the spacing of its
// reads of a key set that failed. The command and the key set share a fake clock: each next login
// leaves no sooner than the Retry-After its preceding answer advertised. The set is served again
// during the second wait, and the command completes: the broker holds the enrollment it printed,
// and no refusal is left in enrollment.error.
func TestEnrollPodAgainstTheBrokerWaitsOutAnUnreadableKeySetsRetryAfter(t *testing.T) {
	// Not parallel: t.Setenv changes AGENT_SECRETS_URL, and http.DefaultTransport is replaced under newClient's tlstimeout.Transport.
	fake := clocktest.New(time.Now())
	rig := ciphertest.NewRig(t, ciphertest.WithKeysClock(fake.Now))
	t.Setenv("AGENT_SECRETS_URL", rig.URL)
	out := filepath.Join(t.TempDir(), "keys")
	tokenFile := writePodToken(t, rig.MintAccountPodToken(t, ciphertest.DaemonAccount, uuid.NewString(), time.Hour))

	// Each token login the command sends: when it left, when its answer came back, and the
	// answer's status and unmodified Retry-After header.
	type login struct {
		sent, answered time.Time
		status         int
		retryAfter     string
	}
	var mu sync.Mutex
	var logins []login
	base := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.String() != rig.URL+"/v1/launcher-credentials/token" {
			return base.RoundTrip(r)
		}
		sent := fake.Now()
		resp, err := base.RoundTrip(r)
		each := login{sent: sent, answered: fake.Now()}
		if err == nil {
			each.status = resp.StatusCode
			each.retryAfter = resp.Header.Get("Retry-After")
		}
		mu.Lock()
		logins = append(logins, each)
		mu.Unlock()
		return resp, err
	})
	t.Cleanup(func() { http.DefaultTransport = base })

	rig.FailPodKeys(http.StatusServiceUnavailable)
	var stdout, stderr strings.Builder
	exited := make(chan int, 1)
	go func() {
		exited <- enrolPod(fake, "legion-daemon", tokenFile, out, podProjects{}, brokerBaseURL(), "agent-secrets enroll", &stdout, &stderr)
	}()
	// As enrolPodOnFakeClock does, wait for an arm or an exit before moving the fake. This
	// row keeps legion-daemon, not that driver's stand-in broker's k8s-session service.
	for i := range 2 {
		until := testwait.Until(t, "the broker's Retry-After wait to arm on the pod clock", func() (time.Time, bool) {
			select {
			case code := <-exited:
				t.Fatalf("enroll --pod exited %d before Retry-After wait %d, stderr %q", code, i+1, stderr.String())
			default:
			}
			armed := fake.Armed()
			if len(armed) == 0 {
				return time.Time{}, false
			}
			return armed[0], true
		})
		if i == 1 {
			rig.FailPodKeys(0)
		}
		fake.Set(until)
	}
	if code := testwait.Receive(t, "enroll --pod to complete after both broker Retry-After waits", exited); code != 0 {
		t.Fatalf("enroll --pod through an unreadable key set = exit %d, stderr %q; want it to wait the outage out and enrol", code, stderr.String())
	}

	mu.Lock()
	sentLogins := append([]login(nil), logins...)
	mu.Unlock()
	if len(sentLogins) != 3 || sentLogins[0].status != http.StatusServiceUnavailable || sentLogins[1].status != http.StatusServiceUnavailable || sentLogins[2].status != http.StatusOK {
		t.Fatalf("the command's token logins = %+v; want exactly two 503 answers, then one 200", sentLogins)
	}
	for i, each := range sentLogins[:len(sentLogins)-1] {
		if each.status != http.StatusServiceUnavailable {
			t.Fatalf("token login %d was answered %d before the last, want 503 while the key set could not be read", i+1, each.status)
		}
		seconds, err := strconv.Atoi(each.retryAfter)
		if err != nil || seconds != 5 {
			t.Fatalf("token login %d advertised Retry-After %q (%v), want the key set's 5 s failure spacing", i+1, each.retryAfter, err)
		}
		if gap, wait := sentLogins[i+1].sent.Sub(each.answered), time.Duration(seconds)*time.Second; gap < wait {
			t.Fatalf("token login %d left %s after the preceding 503 advertised Retry-After: %s, want no sooner than %s on the fake clock", i+2, gap, each.retryAfter, wait)
		}
	}
	id := strings.TrimSpace(stdout.String())
	var thumbprint string
	if err := rig.Store.Pool.QueryRow(context.Background(), `select thumbprint from enrollments where id=$1 and revoked_at is null`, id).
		Scan(&thumbprint); err != nil {
		t.Fatalf("read the enrollment %q the command printed: %v", id, err)
	}
	if _, err := os.Stat(filepath.Join(out, enrollmentErrorFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s is left in the key directory (%v); want no refusal recorded once the command enrolled", enrollmentErrorFile, err)
	}
}
