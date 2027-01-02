//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package cipherclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/roundtrip"
)

// Not parallel: captures the process's standard error.
func TestSessionCacheLogsRenameFailure(t *testing.T) {
	operation := ""
	for _, custom := range []bool{true, false} {
		t.Run(fmt.Sprintf("custom_logger=%t", custom), func(t *testing.T) {
			broker, trades := cacheAuditBroker(t, nil)
			cfg := cacheAuditConfig(t, sessionPodEnv(t, broker))
			cacheAuditRequest(t, cfg)
			path := onlySessionEntry(t, cfg.Getenv("XDG_RUNTIME_DIR"))
			if err := os.Remove(path); err != nil {
				t.Fatal("remove seeded entry")
			}
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal("place directory at the cache entry path")
			}
			probe := filepath.Join(filepath.Dir(path), "rename-probe")
			writeTradeFixture(t, probe, []byte("probe"))
			var errno syscall.Errno
			if err := os.Rename(probe, path); !errors.As(err, &errno) {
				t.Fatal("the filesystem did not refuse renaming a file onto the seeded directory")
			}
			if err := os.Remove(probe); err != nil {
				t.Fatal("remove rename probe")
			}

			var logged bytes.Buffer
			if custom {
				cfg.Log = slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
			}
			stderr := sessionCacheStderr(t)
			token := cacheAuditRequest(t, cfg)
			if len(trades) != 2 {
				t.Fatal("cache rename failure prevented the second broker trade")
			}
			if info, err := os.Stat(path); err != nil || !info.IsDir() {
				t.Fatal("trade did not encounter the seeded rename destination")
			}
			var output string
			if custom {
				if stderr() != "" {
					t.Error("a configured logger also wrote to standard error")
				}
				output = logged.String()
			} else {
				output = stderr()
			}
			if strings.Count(output, "\n") != 1 {
				t.Fatalf("the chosen output received %q; want one line", output)
			}
			if custom {
				var line struct {
					Operation string `json:"operation"`
					Class     string `json:"error_class"`
				}
				if err := json.Unmarshal([]byte(output), &line); err != nil || line.Operation == "" || line.Class != errno.Error() {
					t.Fatalf("the configured logger received %q; want the operation and the error class of the refused rename, %q", output, errno.Error())
				}
				operation = line.Operation
			} else if operation == "" || !strings.Contains(output, operation) || !strings.HasSuffix(output, ": "+errno.Error()+"\n") {
				t.Errorf("standard error received %q; want the operation %q the configured logger named, then the error class %q", output, operation, errno.Error())
			}
			for _, private := range []string{filepath.Dir(path), filepath.Base(path), strings.TrimPrefix(token, "DPoP ")} {
				if strings.Contains(output, private) {
					t.Error("the cache failure disclosed private data")
				}
			}
		})
	}
}

// Not parallel: captures the process's standard error.
func TestSessionCacheLogsInvalidationLockTimeout(t *testing.T) {
	lookup := sessionReclaimLookup(privateRuntimeFixture(t), "held")
	holder := lockedCacheFixture(t, lookup)
	defer holder.close()
	stderr := sessionCacheStderr(t)
	started := time.Now()
	(&SessionCredential{}).drop(t.Context(), &sessionAccess{cache: lookup, token: &Token{AccessToken: "fixture-inactive"}})
	if elapsed := time.Since(started); elapsed < time.Second || elapsed > 4*time.Second {
		t.Fatalf("invalidation waited %s while the other holder kept the cache lock", elapsed)
	}
	output := stderr()
	if strings.Count(output, "\n") != 1 || !strings.HasSuffix(output, ": "+context.DeadlineExceeded.Error()+"\n") {
		t.Errorf("invalidation reported %q; want one line that ends with the cache lock's deadline, %q", output, context.DeadlineExceeded)
	}
}

func sessionCacheStderr(t *testing.T) func() string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal("open capture for standard error")
	}
	original := os.Stderr
	os.Stderr = file
	t.Cleanup(func() {
		os.Stderr = original
		_ = file.Close()
	})
	return func() string { return string(readCredentialFixture(t, file.Name())) }
}

func TestSessionCacheReclaimsCurrentKeyFiles(t *testing.T) {
	for _, name := range []string{"expired without lock", "expired with lock", "interrupted with lock", "undecodable with lock", "lock alone"} {
		t.Run(name, func(t *testing.T) {
			dir := privateRuntimeFixture(t)
			lookup := sessionReclaimLookup(dir, "sweep")
			cache := lockedCacheFixture(t, lookup)
			defer cache.close()
			other := sessionReclaimLookup(dir, "another session").key
			entry := filepath.Join(dir, "legion", "tokens", other.name())
			if name != "expired without lock" {
				writeTradeFixture(t, entry+".lock", nil)
			}
			now := time.Now()
			switch name {
			case "expired without lock", "expired with lock":
				stale := now.Add(-time.Hour)
				writeCacheAuditEntry(t, entry, sessionCacheEntry{sessionCacheKey: other, Token: sessionCacheToken{Expiry: stale, RenewsAt: stale}})
			case "interrupted with lock":
				writeTradeFixture(t, entry+".tmp", []byte("partial write"))
			case "undecodable with lock":
				writeTradeFixture(t, entry, []byte("{"))
			}
			cache.reclaim(now)
			for _, suffix := range []string{"", ".tmp", ".lock"} {
				if _, err := os.Lstat(entry + suffix); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("reclamation left the other key's file with suffix %q", suffix)
				}
			}
		})
	}
}

func TestSessionCacheThrottlesReclamation(t *testing.T) {
	dir := privateRuntimeFixture(t)
	first := lockedCacheFixture(t, sessionReclaimLookup(dir, "first"))
	first.reclaim(time.Now())
	first.close()
	cacheDir := filepath.Join(dir, "legion", "tokens")
	interrupted := sessionReclaimLookup(dir, "interrupted").key.name()
	temp := filepath.Join(cacheDir, interrupted+".tmp")
	writeTradeFixture(t, filepath.Join(cacheDir, interrupted+".lock"), nil)
	writeTradeFixture(t, temp, []byte("partial write"))

	second := lockedCacheFixture(t, sessionReclaimLookup(dir, "second"))
	second.reclaim(time.Now())
	second.close()
	if _, err := os.Stat(temp); err != nil {
		t.Fatal("a second cache access immediately swept a different key")
	}

	stale := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(cacheDir, ".sweep.lock"), stale, stale); err != nil {
		t.Fatal("age the cache directory's sweep marker")
	}
	third := lockedCacheFixture(t, sessionReclaimLookup(dir, "third"))
	defer third.close()
	third.reclaim(time.Now())
	if _, err := os.Stat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Error("reclamation did not resume after the sweep marker aged")
	}
}

func TestSessionCacheReclaimsAcrossProcesses(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("synchronizing with the child uses /proc")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := privateRuntimeFixture(t)
	lookup := sessionReclaimLookup(dir, "contended")
	first := lockedCacheFixture(t, lookup)
	t.Cleanup(func() {
		if first != nil {
			first.close()
		}
	})
	lock := filepath.Join(dir, "legion", "tokens", lookup.key.name()+".lock")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal("locate the test executable")
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestSessionCacheReclaimChild$")
	cmd.Env = append(os.Environ(), "SESSION_CACHE_RECLAIM_CHILD="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal("start the second cache process")
	}
	done := make(chan struct{})
	var childErr error
	go func() {
		childErr = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
	})
	proc := fmt.Sprintf("/proc/%d", cmd.Process.Pid)
	opened := func() bool {
		named, err := os.Stat(lock)
		if err != nil {
			return false
		}
		fds, _ := os.ReadDir(filepath.Join(proc, "fd"))
		for _, fd := range fds {
			path := filepath.Join(proc, "fd", fd.Name())
			if held, err := os.Stat(path); err == nil && os.SameFile(held, named) {
				return true
			}
		}
		return false
	}
	waitForCacheChild(t, ctx, done, opened, "open the original lock")
	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal("suspend the child with its original descriptor open")
	}
	waitForCacheChild(t, ctx, done, func() bool {
		status, _ := os.ReadFile(filepath.Join(proc, "status"))
		return bytes.Contains(status, []byte("\nState:\tT"))
	}, "stop before releasing the original lock")
	first.close()
	first = nil

	reclaimer := lockedCacheFixture(t, sessionReclaimLookup(dir, "sweeper"))
	reclaimer.reclaim(time.Now())
	reclaimer.close()
	if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reclamation left the lock that the suspended process had opened")
	}
	replacement := lockedCacheFixture(t, lookup)
	defer func() {
		if replacement != nil {
			replacement.close()
		}
	}()
	if err := cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal("resume the second cache process")
	}
	waitForCacheChild(t, ctx, done, opened, "reopen the replacement lock while it is held")
	replacement.close()
	replacement = nil
	select {
	case <-done:
		if childErr != nil {
			t.Fatal("the second cache process failed after the replacement lock was released")
		}
	case <-ctx.Done():
		t.Fatal("the second process never acquired the replacement lock")
	}
}

func TestSessionCacheReclaimChild(t *testing.T) {
	dir := os.Getenv("SESSION_CACHE_RECLAIM_CHILD")
	if dir == "" {
		t.Fatal("SESSION_CACHE_RECLAIM_CHILD is unset: this child runs only in the copy its parent test starts")
	}
	cache := lockedCacheFixture(t, sessionReclaimLookup(dir, "contended"))
	cache.close()
}

func waitForCacheChild(t *testing.T, ctx context.Context, done <-chan struct{}, ready func() bool, action string) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for !ready() {
		select {
		case <-done:
			t.Fatalf("second process exited before it could %s", action)
		case <-ctx.Done():
			t.Fatalf("second process timed out trying to %s", action)
		case <-tick.C:
		}
	}
}

func sessionReclaimLookup(dir, session string) sessionCacheLookup {
	return sessionCacheLookup{dir: dir, key: sessionCacheKey{Version: sessionCacheVersion, Session: session}}
}

func lockedCacheFixture(t *testing.T, lookup sessionCacheLookup) *lockedSessionCache {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cache, err := lockSessionCache(ctx, lookup, true)
	if err != nil || cache == nil {
		t.Fatal("could not lock the cache fixture")
	}
	return cache
}

func TestSessionCacheRejectsSyntheticForeignOwner(t *testing.T) {
	t.Parallel()
	info, err := os.Lstat(privateRuntimeFixture(t))
	if err != nil || !sessionDirectoryPrivate(info) {
		t.Fatal("the cache directory check rejected a private directory owned by this process")
	}
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Uid = uint32(os.Geteuid()) + 1
	if sessionDirectoryPrivate(sessionCacheForeignInfo{info, stat}) {
		t.Error("the cache directory check accepted another owner's private directory")
	}
	t.Logf("ran the owner check as uid %d", os.Geteuid())
}

type sessionCacheForeignInfo struct {
	os.FileInfo
	stat syscall.Stat_t
}

func (f sessionCacheForeignInfo) Sys() any { return &f.stat }

// Not parallel: it times the request against a 100 ms budget, which a parallel run's load can stretch.
func TestSessionCredentialDeviceLockAttempt(t *testing.T) {
	const budget = 100 * time.Millisecond
	broker, trades := cacheAuditBroker(t, nil)
	path := filepath.Join(t.TempDir(), "device-login.json")
	now := time.Now()
	writeDeviceLoginSpendFile(t, path, testKey(t), deviceLoginCorpusFields{
		CredentialID: "fixture-login", RefreshToken: "fixture-refresh", Broker: broker,
		ExpiresAt: now.Add(time.Hour), AccessToken: "fixture-access", AccessExpiresAt: now.Add(time.Hour),
	})
	cfg := cacheAuditConfig(t, map[string]string{IdentityVar: IdentityDeviceLogin, BrokerURLVar: broker, DeviceLoginFileVar: path, tradeAttemptVar: "100"})
	c, err := NewSessionCredential(cfg)
	if err != nil {
		t.Fatal("construct session credential")
	}
	lock := path + ".lock"
	lockInfo := []byte("1 01234567-89ab-4cde-8fab-0123456789ab\n")
	writeTradeFixture(t, lock, lockInfo)
	fresh := now.Add(time.Minute)
	if err := os.Chtimes(lock, fresh, fresh); err != nil {
		t.Fatal("keep the other holder's device lock fresh through the watchdog")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	watchdog := time.AfterFunc(12*budget, cancel)
	defer watchdog.Stop()
	started := time.Now()
	status, err := credentialCall(ctx, c.Transport(roundtrip.Func(func(*http.Request) (*http.Response, error) {
		t.Error("the service saw a request while the device lock was held")
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})), cfg.Origin+"/service")
	elapsed := time.Since(started)
	t.Logf("the request returned after %s on a %s device attempt", elapsed, budget)
	if status != 0 || !errors.Is(err, context.DeadlineExceeded) || elapsed < budget || elapsed > 8*budget {
		t.Errorf("public request returned status %d after %s, device deadline: %t", status, elapsed, errors.Is(err, context.DeadlineExceeded))
	}
	if len(trades) != 0 || !bytes.Equal(readCredentialFixture(t, lock), lockInfo) {
		t.Error("the request traded or changed the other holder's lock")
	}
	cacheFiles := directoryNames(t, filepath.Join(cfg.Getenv("XDG_RUNTIME_DIR"), "legion", "tokens"))
	for _, name := range cacheFiles {
		stem := strings.TrimSuffix(name, ".lock")
		if len(stem) == 64 && stem != name {
			return
		}
	}
	t.Error("the public request did not take a lock in an enabled session cache")
}

//nolint:paralleltest // t.Setenv of AGENT_SECRETS_TRADE_ATTEMPT_MS
func TestTheTradeAttemptBudgetIsReadThroughGetenvAlone(t *testing.T) {
	const setting = "AGENT_SECRETS_TRADE_ATTEMPT_MS"
	const budget = 200 * time.Millisecond
	const watchdog = 6 * budget
	for _, subject := range []struct {
		name  string
		trade func(t *testing.T, ctx context.Context, env map[string]string, key *ecdsa.PrivateKey) error
	}{
		{"a session credential", func(t *testing.T, ctx context.Context, env map[string]string, _ *ecdsa.PrivateKey) error {
			cfg := cacheAuditConfig(t, env)
			c, err := NewSessionCredential(cfg)
			if err != nil {
				t.Fatal("construct session credential")
			}
			_, err = credentialCall(ctx, c.Transport(roundtrip.Func(func(*http.Request) (*http.Response, error) {
				t.Error("the service saw a request while another process held the device-login lock")
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})), cfg.Origin+"/service")
			return err
		}},
		{"a client of MachineIdentity's device login", func(t *testing.T, ctx context.Context, env map[string]string, key *ecdsa.PrivateKey) error {
			login, err := MachineIdentity(getenvOf(env))
			if err != nil {
				t.Fatal("read the device-login identity")
			}
			client, err := New(Config{BrokerURL: cipheraddr.New(env[BrokerURLVar]), Key: key, Subject: login, HTTP: ownHTTPClient(t)})
			if err != nil {
				t.Fatal("construct the broker client")
			}
			_, err = client.Token(ctx)
			return err
		}},
	} {
		for _, row := range []struct {
			name, inGetenv, inProcess string
			heeded                    bool
		}{
			{"in getenv", "200", "", true},
			{"in the process environment alone", "", "200", false},
		} {
			t.Run(subject.name+", the setting "+row.name, func(t *testing.T) {
				t.Setenv(setting, row.inProcess)
				broker, trades := cacheAuditBroker(t, nil)
				path := filepath.Join(t.TempDir(), "device-login.json")
				key := testKey(t)
				now := time.Now()
				writeDeviceLoginSpendFile(t, path, key, deviceLoginCorpusFields{
					CredentialID: "fixture-login", RefreshToken: "fixture-refresh", Broker: broker,
					ExpiresAt: now.Add(time.Hour), AccessToken: "fixture-access", AccessExpiresAt: now.Add(time.Hour),
				})
				lock := path + ".lock"
				lockInfo := []byte("1 01234567-89ab-4cde-8fab-0123456789ab\n")
				writeTradeFixture(t, lock, lockInfo)
				fresh := now.Add(time.Minute)
				if err := os.Chtimes(lock, fresh, fresh); err != nil {
					t.Fatal("keep the other holder's device lock fresh through the watchdog")
				}
				env := map[string]string{IdentityVar: IdentityDeviceLogin, BrokerURLVar: broker, DeviceLoginFileVar: path}
				if row.inGetenv != "" {
					env[setting] = row.inGetenv
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				stop := time.AfterFunc(watchdog, cancel)
				defer stop.Stop()
				started := time.Now()
				err := subject.trade(t, ctx, env, key)
				elapsed := time.Since(started)
				t.Logf("the trade returned after %s, deadline exceeded %t, cancelled by the %s watchdog %t", elapsed, errors.Is(err, context.DeadlineExceeded), watchdog, errors.Is(err, context.Canceled))
				if row.heeded && (!errors.Is(err, context.DeadlineExceeded) || elapsed < budget || elapsed >= watchdog) {
					t.Errorf("with %s=%s in getenv, the trade behind a held device-login lock returned after %s, deadline exceeded %t; want its %s budget to end it before the %s watchdog",
						setting, row.inGetenv, elapsed, errors.Is(err, context.DeadlineExceeded), budget, watchdog)
				}
				if !row.heeded && (!errors.Is(err, context.Canceled) || elapsed < watchdog) {
					t.Errorf("with %s=%s in the process environment alone, the trade behind a held device-login lock returned after %s, deadline exceeded %t; want it to wait until the %s watchdog cancelled it",
						setting, row.inProcess, elapsed, errors.Is(err, context.DeadlineExceeded), watchdog)
				}
				if len(trades) != 0 || !bytes.Equal(readCredentialFixture(t, lock), lockInfo) {
					t.Error("the trade reached the broker or changed the other holder's lock")
				}
			})
		}
	}
}
