// packages/envoy/internal/cipher/helper/expiry_test.go
//go:build linux

package helper

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// expiryLogin logs b in against f, whose poll answers issued at once, and waits for the
// credential to be installed. Where b runs on a fake clock (installExpiryTimers), it moves that
// clock to the login's first poll (fireFirstPoll), which waits on it.
func expiryLogin(t *testing.T, b *Broker) *machineCredential {
	t.Helper()
	before := b.cred.Load()
	if _, err := b.Login(context.Background(), "example-host-devbox"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	return testwait.Until(t, "the login to install a credential", func() (*machineCredential, bool) {
		cred := b.cred.Load()
		return cred, cred != nil && cred != before
	})
}

// logRecords parses a JSON slog buffer, keeping each record's time.
func logRecords(t *testing.T, out *syncBuffer) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		records = append(records, rec)
	}
	return records
}

const expiredMsg = dropExpired + "; cleared: no session can enroll under this machine's credential; run: agent-secrets machine login, and have a human approve it"

// expiryWatch drives the timers watchExpiry arms on the helper's own clock: each one is armed
// for a moment the test reads back (AwaitArmed) and fires only when the test moves the fake to
// it, so a row reads what the watch asked for instead of waiting for it.
type expiryWatch struct{ fake *clocktest.Fake }

func installExpiryTimers(b *Broker) *expiryWatch {
	fake := clocktest.New(time.Now())
	b.Clock = fake
	return &expiryWatch{fake: fake}
}

// fire waits for the watch's next wait to be armed, answers the moment it was armed for, and
// moves the fake to it, which fires it.
func (et *expiryWatch) fire(t *testing.T, what string) time.Time {
	t.Helper()
	armed := et.fake.AwaitArmed(t, what, 1)[0]
	et.fake.Set(armed)
	return armed
}

// TestTheHelperWarnsBeforeItsLauncherCredentialExpiresAndDropsItThen: with no refresh moving its
// expiry (here the helper's refresh loop has not run), the helper says ahead of time (a day,
// shortened here) that the credential lapses soon, and at the stored expiry drops it as a refusal
// would and says so at ERROR: login-status then reads expired rather than reporting a credential
// the broker will refuse. The watch's timers are the test's, so it checks how long each waits
// instead of waiting for them.
func TestTheHelperWarnsBeforeItsLauncherCredentialExpiresAndDropsItThen(t *testing.T) {
	t.Parallel()
	var out syncBuffer
	f := newFakeBroker(t)
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(),
		Log: slog.New(slog.NewJSONHandler(&out, nil)), expiryWarning: 2 * time.Hour}
	t.Cleanup(b.Close)
	timers := installExpiryTimers(b)

	cred := expiryLogin(t, b)
	status := b.LoginStatus()
	if !status.CredentialHeld || !status.CredentialExpiresAt.Equal(cred.expiresAt) {
		t.Fatalf("login-status after the login: %+v; want the credential held until %s", status, cred.expiresAt)
	}
	if at := timers.fire(t, "the warning before the credential's expiry"); !at.Equal(cred.expiresAt.Add(-2 * time.Hour)) {
		t.Fatalf("the warning is armed for %s; want %s, the 2 h warning before the expiry", at, cred.expiresAt.Add(-2*time.Hour))
	}
	warned := waitForRecord(t, &out, expiresSoonMsg)
	expiresAt := cred.expiresAt.Format(time.RFC3339)
	if warned["level"] != "WARN" || warned["credential_id"] != cred.id || warned["expires_at"] != expiresAt {
		t.Fatalf("the warning before the expiry: %v; want a WARN naming %s and %s", warned, cred.id, expiresAt)
	}
	if !b.HasCredential() {
		t.Fatal("the warning dropped the credential")
	}
	if at := timers.fire(t, "the drop at the credential's expiry"); !at.Equal(cred.expiresAt) {
		t.Fatalf("the drop is armed for %s; want the expiry %s", at, cred.expiresAt)
	}
	expired := waitForRecord(t, &out, expiredMsg)
	if expired["level"] != "ERROR" || expired["credential_id"] != cred.id || expired["expires_at"] != expiresAt {
		t.Fatalf("the expiry line: %v; want an ERROR naming %s and %s (log: %s)", expired, cred.id, expiresAt, out.String())
	}
	if status := b.LoginStatus(); status.State != "expired" || !status.Refused || status.Dropped != dropExpired || status.CredentialHeld || !status.CredentialExpiresAt.IsZero() {
		t.Fatalf("login-status after the expiry: %+v; want expired, dropped at its expiry, no credential and no expiry", status)
	}
	if why := b.noCredentialReason(); why != dropExpired {
		t.Fatalf("why a session cannot enroll after the expiry: %q; want %q, not the broker's refusal", why, dropExpired)
	}
}

// TestANewerLoginSilencesTheExpiryOfTheCredentialItReplaces: a re-login installs a fresh
// credential before the old one lapses; the old one's warning and expiry must then say nothing,
// and above all must not drop the credential that replaced it. The old one's warning fires while
// the install holds the fresh credential and has not yet closed the old one's gone channel, the
// moment a timer can fire in on a busy host.
func TestANewerLoginSilencesTheExpiryOfTheCredentialItReplaces(t *testing.T) {
	t.Parallel()
	var out syncBuffer
	f := newFakeBroker(t)
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(),
		Log: slog.New(slog.NewJSONHandler(&out, nil)), expiryWarning: time.Hour}
	t.Cleanup(b.Close)
	timers := installExpiryTimers(b)
	watchEnded := make(chan *machineCredential, 4)
	b.testWatchEnded = func(cred *machineCredential) { watchEnded <- cred }

	// The old credential lives 3 h and the newer one a week, so the old one's warning is armed
	// days before the newer one's and the move that fires it leaves the newer one's armed: the
	// fake names expiries in whole seconds of the wall clock, so equal lifetimes would arm both
	// warnings for one moment, and that move would fire the newer credential's own warning too.
	f.mu.Lock()
	f.loginLifetime = 3 * time.Hour
	f.mu.Unlock()
	old := expiryLogin(t, b)
	// The first install reads testInstalled on the poll goroutine after it publishes old, and only
	// then starts old's watch, which arms its warning under the fake's lock: waiting for that arm
	// orders the write of the hook below after that read.
	timers.fake.AwaitArmedAt(t, "the old credential's warning", old.expiresAt.Add(-time.Hour))
	inWindow := make(chan struct{})
	release := make(chan struct{})
	b.testInstalled = func() {
		close(inWindow)
		<-release
	}
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	f.mu.Lock()
	f.loginLifetime = 7 * 24 * time.Hour
	f.mu.Unlock()
	fresh := expiryLogin(t, b)
	testwait.Receive(t, "the newer login's install to stop before it ends the old credential", inWindow)
	if at := timers.fire(t, "the warning of the credential the newer login replaced"); !at.Before(fresh.expiresAt.Add(-time.Hour)) {
		t.Fatalf("the move to the old credential's warning went to %s, not before the newer credential's own warning at %s", at, fresh.expiresAt.Add(-time.Hour))
	}
	// The install ends the old credential only once its watch has read the warning's timer, by
	// ending or by logging, so the watch cannot see the old credential end first.
	ended := testwait.Until(t, "the old credential's watch to end or to log its warning", func() (bool, bool) {
		select {
		case cred := <-watchEnded:
			return true, cred == old
		default:
			return false, strings.Contains(out.String(), expiresSoonMsg)
		}
	})
	close(release)
	// The old credential's watch has said all it will once it ends.
	for !ended && testwait.Receive(t, "the expiry watch of the credential the newer login replaced to end", watchEnded) != old {
	}

	if b.cred.Load() != fresh {
		t.Fatalf("the credential held after the old one's timers is %+v; want the newer login's %s", b.cred.Load(), fresh.id)
	}
	for _, rec := range logRecords(t, &out) {
		if rec["msg"] == expiresSoonMsg || rec["msg"] == expiredMsg {
			t.Fatalf("a replaced credential's expiry was logged: %v", rec)
		}
	}
}

// TestATokenAnswerWithoutTheCredentialIsNotKept: a token answer that does not name the launcher
// credential's expiry is not a login the helper can keep or watch. It installs nothing, writes no
// machine file, says so at ERROR, and the login reads expired, so `machine login` exits 1.
func TestATokenAnswerWithoutTheCredentialIsNotKept(t *testing.T) {
	t.Parallel()
	var out syncBuffer
	f := newFakeBroker(t)
	f.mu.Lock()
	f.loginLifetime = 0
	f.mu.Unlock()
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(),
		Clock: clocktest.New(time.Now()), Log: slog.New(slog.NewJSONHandler(&out, nil))}
	t.Cleanup(b.Close)
	if _, err := b.Login(context.Background(), "example-host-devbox"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	line := waitForRecord(t, &out, "machine login approved, but the helper could not keep it; run: agent-secrets machine login, and have a human approve it")
	if line["level"] != "ERROR" {
		t.Fatalf("the line: %v; want an ERROR", line)
	}
	waitFor(t, func() bool { return b.LoginStatus().State == "expired" })
	if b.HasCredential() {
		t.Fatal("a login the helper cannot keep must not install a credential")
	}
	if _, err := LoadMachineFile(b.MachineFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a login the helper cannot keep wrote a machine file: %v", err)
	}
}
