package dispatchsettings

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const lockTestLogin = `{"key":"MIGHAgEAMBMGByqGSM49AgEGCCqGSM49AwEHBG0wawIBAQQgGM9Wvw+tQXOzaVM97PD+LVCIB7wB78SaIfS6bsGREJahRANCAAQWpEyxYrKC2BRu/uiyIWZoH+746DWOU6ajxFly1tF3AJqIsi2DfGhJVcccLRQLIdqnjWtcGfOIpVDnYmpuhbJQ","credential_id":"cred-device-1","refresh_token":"device-refresh-token-0001","expires_at":"2027-02-01T00:00:00.000Z","broker":"http://127.0.0.1:1"}`

func lockTestPath(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(testRoot(t), "legion")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "device-login.json")
	if err := os.WriteFile(path, []byte(lockTestLogin), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeLock(t *testing.T, path, text string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if !at.IsZero() {
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

func staleLockTime() time.Time {
	return time.Now().Add(-time.Duration(deviceLoginStaleLockMs()+1_000) * time.Millisecond)
}

func absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s is still there (%v)", path, err)
	}
}

func readText(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "(" + readErrorCode(err) + ")"
	}
	return string(raw)
}

func noWork(func() (bool, error)) error { return nil }

func TestOfTwoCallersThatFindOneStaleLockExactlyOneTakesIt(t *testing.T) {
	path := lockTestPath(t)
	lock := path + ".lock"
	writeLock(t, lock, "a process that died holding it", staleLockTime())

	var mu sync.Mutex
	var events []string
	holders, most := 0, 0
	work := func(name string, until <-chan struct{}) {
		mu.Lock()
		holders++
		most = max(most, holders)
		events = append(events, name+" starts")
		mu.Unlock()
		if until != nil {
			<-until
		}
		mu.Lock()
		events = append(events, name+" ends")
		holders--
		mu.Unlock()
	}
	bFound, bGoes, aWorking, aEnds, bDecided := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var decided sync.Once
	var foundOnce sync.Once
	errs := make(chan error, 2)
	go func() {
		errs <- withDeviceLoginLock(context.Background(), path, func(func() (bool, error)) error {
			decided.Do(func() { close(bDecided) })
			work("B", nil)
			return nil
		}, loginLockOptions{
			at: func(step string) {
				if step != "lock-stale" {
					return
				}
				foundOnce.Do(func() { close(bFound) })
				<-bGoes
			},
			sleep: func(context.Context, time.Duration) {
				decided.Do(func() { close(bDecided) })
				<-aEnds
			},
		})
	}()
	<-bFound
	go func() {
		errs <- withDeviceLoginLock(context.Background(), path, func(func() (bool, error)) error {
			close(aWorking)
			work("A", aEnds)
			return nil
		}, loginLockOptions{})
	}()
	<-aWorking
	close(bGoes)
	<-bDecided
	close(aEnds)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if most != 1 {
		t.Errorf("at most %d held the lock at once: %s", most, strings.Join(events, ", "))
	}
	if want := []string{"A starts", "A ends", "B starts", "B ends"}; !slices.Equal(events, want) {
		t.Errorf("events %q, want %q", events, want)
	}
	absent(t, lock)
	absent(t, lock+".steal")
}

func TestTheLoginsLockWaitsForALiveHolderAndTakesAStaleOne(t *testing.T) {
	cases := bunDeviceLoginCases(t)
	path := lockTestPath(t)
	lock := path + ".lock"

	writeLock(t, lock, "another process", time.Time{})
	waits, ranAfter := 0, -1
	err := withDeviceLoginLock(context.Background(), path, func(func() (bool, error)) error {
		ranAfter = waits
		return nil
	}, loginLockOptions{sleep: func(context.Context, time.Duration) {
		waits++
		if waits == 3 {
			_ = os.Remove(lock)
		}
	}})
	if err != nil || ranAfter != 3 {
		t.Fatalf("ran after %d waits (%v), want 3", ranAfter, err)
	}
	absent(t, lock)

	writeLock(t, lock, "a process that died holding it", staleLockTime())
	staleWaits := 0
	if err := withDeviceLoginLock(context.Background(), path, noWork, loginLockOptions{sleep: func(context.Context, time.Duration) { staleWaits++ }}); err != nil {
		t.Fatal(err)
	}
	if staleWaits != 0 {
		t.Errorf("waited %d times for a stale lock", staleWaits)
	}

	writeLock(t, lock, "another process", time.Time{})
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	ran := false
	stopped := withDeviceLoginLock(ctx, path, func(func() (bool, error)) error {
		ran = true
		return nil
	}, loginLockOptions{sleep: func(context.Context, time.Duration) {
		cancel(errors.New("the caller's deadline"))
	}})
	var held *lockHeldError
	if !errors.As(stopped, &held) {
		t.Fatalf("got %v, want a lockHeldError", stopped)
	}
	if held.Error() != cases.Texts["lockHeld"].Message {
		t.Errorf("message %q\nwant     %q", held.Error(), cases.Texts["lockHeld"].Message)
	}
	if held.cause == nil || held.cause.Error() != "the caller's deadline" {
		t.Errorf("cause %v, want the caller's deadline", held.cause)
	}
	if ran {
		t.Error("the work ran without the lock")
	}
	if got := readText(lock); got != "another process" {
		t.Errorf("the lock holds %q", got)
	}
}

func TestATakeOverWaitsWhileAnotherCallerTakesOverAndNotForOneThatDiedDoingSo(t *testing.T) {
	path := lockTestPath(t)
	lock := path + ".lock"
	steal := lock + ".steal"
	old := staleLockTime()
	writeLock(t, lock, "a process that died holding it", old)
	writeLock(t, steal, "another caller taking over", time.Time{})
	waits, ranAfter := 0, -1
	err := withDeviceLoginLock(context.Background(), path, func(func() (bool, error)) error {
		ranAfter = waits
		return nil
	}, loginLockOptions{sleep: func(context.Context, time.Duration) {
		waits++
		if waits == 3 {
			_ = os.Remove(steal)
		}
	}})
	if err != nil || ranAfter != 3 {
		t.Fatalf("ran after %d waits (%v), want 3", ranAfter, err)
	}

	writeLock(t, lock, "a process that died holding it", old)
	writeLock(t, steal, "a caller that died taking over", time.Now().Add(-6*time.Second))
	deadWaits := 0
	if err := withDeviceLoginLock(context.Background(), path, noWork, loginLockOptions{sleep: func(context.Context, time.Duration) { deadWaits++ }}); err != nil {
		t.Fatal(err)
	}
	if deadWaits != 1 {
		t.Errorf("waited %d times, want 1", deadWaits)
	}
	absent(t, steal)
}

func TestOfTwoCallersInsideOneTakeOverTheOneThatComesSecondPutsTheLockBack(t *testing.T) {
	path := lockTestPath(t)
	lock := path + ".lock"
	writeLock(t, lock, "a process that died holding it", staleLockTime())
	aTaking, aGoes := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	bHolds := false
	heldAtFirstWait := ""
	var ranWhileBHeld *bool
	done := make(chan error, 1)
	go func() {
		done <- withDeviceLoginLock(context.Background(), path, func(func() (bool, error)) error {
			mu.Lock()
			was := bHolds
			ranWhileBHeld = &was
			mu.Unlock()
			return nil
		}, loginLockOptions{
			at: func(step string) {
				if step != "taking" {
					return
				}
				close(aTaking)
				<-aGoes
			},
			sleep: func(context.Context, time.Duration) {
				if heldAtFirstWait == "" {
					heldAtFirstWait = readText(lock)
				}
				mu.Lock()
				bHolds = false
				mu.Unlock()
				_ = os.Remove(lock)
			},
		})
	}()
	<-aTaking
	writeLock(t, lock, "B holds it", time.Time{})
	mu.Lock()
	bHolds = true
	mu.Unlock()
	close(aGoes)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if heldAtFirstWait != "B holds it" {
		t.Errorf("at the first wait the lock held %q", heldAtFirstWait)
	}
	if ranWhileBHeld == nil || *ranWhileBHeld {
		t.Error("the work ran while B held the lock")
	}
	absent(t, lock)
}

func TestADeadTakeOverLockIsRemovedOnlyWhileItIsStillTheDeadOne(t *testing.T) {
	path := lockTestPath(t)
	lock := path + ".lock"
	steal := lock + ".steal"
	writeLock(t, lock, "a process that died holding it", staleLockTime())
	writeLock(t, steal, "a caller that died taking over", time.Now().Add(-6*time.Second))
	bFound, bGoes := make(chan struct{}), make(chan struct{})
	stealAtFirstWait := ""
	done := make(chan error, 1)
	go func() {
		done <- withDeviceLoginLock(context.Background(), path, noWork, loginLockOptions{
			at: func(step string) {
				if step != "steal-stale" || stealAtFirstWait != "" {
					return
				}
				close(bFound)
				<-bGoes
			},
			sleep: func(context.Context, time.Duration) {
				if stealAtFirstWait == "" {
					stealAtFirstWait = readText(steal)
				}
				_ = os.Remove(steal)
			},
		})
	}()
	<-bFound
	writeLock(t, steal, "C takes over", time.Time{})
	close(bGoes)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if stealAtFirstWait != "C takes over" {
		t.Errorf("at the first wait the take-over lock held %q", stealAtFirstWait)
	}
	absent(t, steal)
}

func TestANamedPipeAtTheLocksPathIsTakenOverAsADeadLockAndReadWithoutWaiting(t *testing.T) {
	path := lockTestPath(t)
	lock := path + ".lock"
	if err := unix.Mkfifo(lock, 0o600); err != nil {
		t.Fatal(err)
	}
	old := staleLockTime()
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	var heldAtFirst, heldAfterSwap bool
	err := withDeviceLoginLock(context.Background(), path, func(held func() (bool, error)) error {
		var err error
		if heldAtFirst, err = held(); err != nil {
			return err
		}
		if err := os.Remove(lock); err != nil {
			return err
		}
		if err := unix.Mkfifo(lock, 0o600); err != nil {
			return err
		}
		heldAfterSwap, err = held()
		return err
	}, loginLockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !heldAtFirst || heldAfterSwap {
		t.Errorf("held at first %v, after the swap %v; want true, false", heldAtFirst, heldAfterSwap)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if want := []string{"device-login.json", "device-login.json.lock"}; !slices.Equal(names, want) {
		t.Errorf("the directory holds %q, want %q", names, want)
	}
}

func TestWhetherAProcessHoldsTheLockIsReadAsEveryCallerReadsIt(t *testing.T) {
	path := lockTestPath(t)
	lock := path + ".lock"
	pid := os.Getpid()
	if DeviceLoginLockHeldBy(path, pid) {
		t.Error("held with no lock")
	}
	writeLock(t, lock, strconv.Itoa(pid)+" "+hookkit.RandomUUID()+"\n", time.Time{})
	if !DeviceLoginLockHeldBy(path, pid) {
		t.Error("not held with its own lock")
	}
	if DeviceLoginLockHeldBy(path, pid+1) {
		t.Error("held by another pid")
	}
	_ = os.Remove(lock)
	if err := unix.Mkfifo(lock, 0o600); err != nil {
		t.Fatal(err)
	}
	if DeviceLoginLockHeldBy(path, pid) {
		t.Error("held through a named pipe")
	}
	_ = os.Remove(lock)
	elsewhere := filepath.Join(filepath.Dir(path), "elsewhere.lock")
	writeLock(t, elsewhere, strconv.Itoa(pid)+" "+hookkit.RandomUUID()+"\n", time.Time{})
	if err := os.Symlink(elsewhere, lock); err != nil {
		t.Fatal(err)
	}
	if DeviceLoginLockHeldBy(path, pid) {
		t.Error("held through a link")
	}
}

func TestThisProcessHoldsTheLockFromBeforeItsPidIsInTheLockFile(t *testing.T) {
	path := lockTestPath(t)
	lock := path + ".lock"
	writeLock(t, lock, "another process", time.Time{})
	heldWhileWaiting := false
	err := withDeviceLoginLock(context.Background(), path, noWork, loginLockOptions{sleep: func(context.Context, time.Duration) {
		heldWhileWaiting = DeviceLoginLockHeldBy(path, os.Getpid())
		_ = os.Remove(lock)
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !heldWhileWaiting {
		t.Error("this process did not hold the lock while it waited to take it")
	}
	if DeviceLoginLockHeldBy(path, os.Getpid()) {
		t.Error("this process still holds the lock after it let go")
	}
}

func TestASaveRemovesTheCopiesAndLocksAProcessThatDiedLeftBesideTheLogin(t *testing.T) {
	path := lockTestPath(t)
	dir := filepath.Dir(path)
	old := time.Now().Add(-2 * time.Duration(tradeAttemptMs()) * time.Millisecond)
	leftCopy := filepath.Join(dir, ".device-login-00000000-0000-4000-8000-000000000001.json.tmp")
	leftLock := path + ".lock.stale-00000000-0000-4000-8000-000000000002"
	leftSteal := path + ".lock.steal.stale-00000000-0000-4000-8000-000000000003"
	for _, left := range []string{leftCopy, leftLock, leftSteal} {
		writeLock(t, left, "left by a process that died", old)
	}
	freshCopy := filepath.Join(dir, ".device-login-00000000-0000-4000-8000-000000000004.json.tmp")
	writeLock(t, freshCopy, "a live save's", time.Time{})
	login, err := readDeviceLogin(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = withDeviceLoginLock(context.Background(), path, func(held func() (bool, error)) error {
		return saveDeviceLogin(path, login, held)
	}, loginLockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, left := range []string{leftCopy, leftLock, leftSteal} {
		absent(t, left)
	}
	if got := readText(freshCopy); got != "a live save's" {
		t.Errorf("the live save's copy holds %q", got)
	}
}
