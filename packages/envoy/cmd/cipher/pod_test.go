//go:build unix

package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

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

func TestEnrollPodAgainstTheBrokerWaitsOutAnUnreadableKeySetsRetryAfter(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv), and it replaces http.DefaultTransport, which the command's broker client sends through (newClient leaves its Transport unset).
	rig := ciphertest.NewRig(t)
	t.Setenv("AGENT_SECRETS_URL", rig.URL)
	out := filepath.Join(t.TempDir(), "keys")
	tokenFile := writePodToken(t, rig.MintAccountPodToken(t, ciphertest.DaemonAccount, uuid.NewString(), time.Hour))

	type login struct {
		sent, answered time.Time
		status         int
	}
	var mu sync.Mutex
	var logins []login
	base := http.DefaultTransport
	http.DefaultTransport = roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.String() != rig.URL+"/v1/launcher-credentials/token" {
			return base.RoundTrip(r)
		}
		sent := time.Now()
		resp, err := base.RoundTrip(r)
		each := login{sent: sent, answered: time.Now()}
		if err == nil {
			each.status = resp.StatusCode
		}
		mu.Lock()
		first := len(logins) == 0
		logins = append(logins, each)
		mu.Unlock()
		if first && each.status == http.StatusServiceUnavailable {
			rig.FailPodKeys(0)
		}
		return resp, err
	})
	t.Cleanup(func() { http.DefaultTransport = base })

	rig.FailPodKeys(http.StatusServiceUnavailable)
	var stdout, stderr strings.Builder
	if code := cmdEnrollPod("legion-daemon", tokenFile, out, podProjects{}, &stdout, &stderr); code != 0 {
		t.Fatalf("enroll --pod through an unreadable key set = exit %d, stderr %q; want it to wait the outage out and enrol", code, stderr.String())
	}

	mu.Lock()
	sentLogins := append([]login(nil), logins...)
	mu.Unlock()
	if len(sentLogins) < 2 || sentLogins[0].status != http.StatusServiceUnavailable || sentLogins[len(sentLogins)-1].status != http.StatusOK {
		t.Fatalf("the command's token logins = %+v; want the broker's 503 first, and its 200 last", sentLogins)
	}
	for i, each := range sentLogins[:len(sentLogins)-1] {
		if each.status != http.StatusServiceUnavailable {
			t.Fatalf("token login %d was answered %d before the last, want 503 while the key set could not be read", i+1, each.status)
		}
	}
	if gap := sentLogins[1].sent.Sub(sentLogins[0].answered); gap < 5*time.Second {
		t.Fatalf("the second token login left %s after the broker answered the first 503 with Retry-After: 5, want no sooner than 5 s", gap)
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

func TestEnrollPodWhoseKeyDirectoryWasEmptiedWaitsOutTheLostKeysLease(t *testing.T) {
	// Not parallel: t.Setenv of AGENT_SECRETS_URL, which enrolPod reads through brokerBaseURL
	rig := ciphertest.NewRig(t)
	t.Setenv("AGENT_SECRETS_URL", rig.URL)
	podUID := uuid.NewString()
	tokenFile := writePodToken(t, rig.MintAccountPodToken(t, ciphertest.DaemonAccount, podUID, time.Hour))

	var stdout, stderr strings.Builder
	if code := cmdEnrollPod("legion-daemon", tokenFile, filepath.Join(t.TempDir(), "keys"), podProjects{}, &stdout, &stderr); code != 0 {
		t.Fatalf("the pod's first enroll --pod = exit %d, stderr %q", code, stderr.String())
	}
	lost := strings.TrimSpace(stdout.String())

	out := filepath.Join(t.TempDir(), "keys")
	fake := clocktest.New(time.Now())
	run := startEnrolPod(t, fake, "legion-daemon", tokenFile, out)
	until, exited := run.next(t)
	if exited {
		t.Fatalf("enroll --pod over the emptied key directory of a pod whose enrollment %s is live = exit %d, stderr %q; want it to wait until that enrollment's lease ends, then enrol", lost, run.code, run.stderr.String())
	}
	if wait := until.Sub(fake.Now()); wait != time.Minute {
		t.Fatalf("enroll --pod armed a wait of %s, want a minute before it asks again", wait)
	}
	waiting := strings.TrimSpace(run.stderr.String())
	for _, words := range []string{"pod uid " + podUID, "that enroll --pod made at", "HTTP 409 ALREADY_ENROLLED", "asks again every 1m0s until that enrollment's lease ends", "1h0m0s after it made the key"} {
		if !strings.Contains(waiting, words) {
			t.Errorf("stderr while the run waits, %q, does not say %q", waiting, words)
		}
	}
	if recorded, err := readTrimmed(filepath.Join(out, enrollmentErrorFile)); err != nil || recorded != waiting {
		t.Fatalf("%s while the run waits = %q (%v), want the line stderr printed, %q", enrollmentErrorFile, recorded, err, waiting)
	}
	if _, err := rig.Store.Pool.Exec(context.Background(), `update enrollments set lease_expires_at = now() - interval '1 second' where id=$1`, lost); err != nil {
		t.Fatalf("end the lease of the lost key's enrollment %s: %v", lost, err)
	}
	fake.Set(until)
	if until, exited := run.next(t); !exited {
		t.Fatalf("enroll --pod armed another wait, until %s, once the lost key's lease had ended; want it enrolled at once", until)
	}
	if run.code != 0 {
		t.Fatalf("enroll --pod once the lost key's lease ended = exit %d, stderr %q; want it enrolled", run.code, run.stderr.String())
	}
	id := strings.TrimSpace(run.stdout.String())
	if id == "" || id == lost {
		t.Fatalf("enroll --pod printed %q, want a new enrollment in place of the lost key's %s", id, lost)
	}
	key, err := loadKey(filepath.Join(out, keyFile), outKeyFile)
	if err != nil {
		t.Fatalf("read the key enroll --pod wrote: %v", err)
	}
	want, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint the key enroll --pod wrote: %v", err)
	}
	var thumbprint, runtimeID string
	if err := rig.Store.Pool.QueryRow(context.Background(), `select thumbprint, runtime_id from enrollments where id=$1 and revoked_at is null`, id).
		Scan(&thumbprint, &runtimeID); err != nil {
		t.Fatalf("read the enrollment %q the command printed: %v", id, err)
	}
	if thumbprint != want || runtimeID != podUID {
		t.Fatalf("the new enrollment holds key %s for runtime %s, want key %s of the emptied directory for pod %s", thumbprint, runtimeID, want, podUID)
	}
	var revoked bool
	if err := rig.Store.Pool.QueryRow(context.Background(), `select revoked_at is not null from enrollments where id=$1`, lost).Scan(&revoked); err != nil || !revoked {
		t.Fatalf("the lost key's enrollment %s ended = %v (%v), want it ended", lost, revoked, err)
	}
	if said := run.stderr.String(); !strings.HasPrefix(said, waiting+"\n") || !strings.Contains(said, "enroll --pod: enrolled") {
		t.Errorf("stderr %q, want the wait line once, then the line that says it enrolled", said)
	}
	if got, err := readTrimmed(filepath.Join(out, enrollmentFile)); err != nil || got != id {
		t.Fatalf("the enrollment file = %q (%v), want %s", got, err, id)
	}
	for _, left := range []string{enrollmentErrorFile, lostKeyMarker} {
		if _, err := os.Stat(filepath.Join(out, left)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s is left in the key directory (%v); want it gone once the command enrolled", left, err)
		}
	}
}
