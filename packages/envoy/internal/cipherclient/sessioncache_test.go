package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/roundtrip"
)

func requireSessionCacheOS(t *testing.T) {
	t.Helper()
	switch runtime.GOOS {
	case "linux", "android", "darwin", "ios", "dragonfly", "freebsd", "netbsd", "openbsd", "solaris", "illumos":
	default:
		t.Skip("session cache requires flock")
	}
}

func TestSessionCredentialUsesOneTradeAcrossProcesses(t *testing.T) {
	requireSessionCacheOS(t)
	var observed = make(chan [2]string, 10)
	service := func(w http.ResponseWriter, r *http.Request) {
		observed <- [2]string{r.Header.Get("Authorization"), r.Header.Get("DPoP")}
		w.WriteHeader(http.StatusOK)
	}
	origin := newRawServer(t, service)
	otherOrigin := newRawServer(t, service)
	broker := newStubBroker(t, credentialAnswer)
	otherBroker := newStubBroker(t, credentialAnswer)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := privateRuntimeFixture(t)
	cmdFor := func(target, brokerURL, session, scope, cut, principal string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, executable, "-test.run=^TestSessionCredentialCacheChild$")
		cmd.Env = append(os.Environ(), "SESSION_CACHE_CHILD=1", "SESSION_CACHE_ORIGIN="+target, "AGENT_SECRETS_URL="+brokerURL,
			"SESSION_CACHE_SESSION="+session, "SESSION_CACHE_SCOPE="+scope, "SESSION_CACHE_CUT="+cut,
			"TEST_PRINCIPAL="+principal, "XDG_RUNTIME_DIR="+dir)
		return cmd
	}
	first := cmdFor(origin, broker.URL(), "agent-one", "read", "", "principal-one")
	second := cmdFor(origin, broker.URL(), " agent-one ", "read", "", "principal-one")
	if err := first.Start(); err != nil {
		t.Fatal("could not start first credential process")
	}
	if err := second.Start(); err != nil {
		_ = first.Wait()
		t.Fatal("could not start second credential process")
	}
	firstErr, secondErr := first.Wait(), second.Wait()
	if firstErr != nil || secondErr != nil {
		t.Fatal("a credential process could not complete its request")
	}
	if len(broker.Requests()) != 1 || len(observed) != 2 {
		t.Fatalf("two processes made %d broker trades and %d service requests, want 1 and 2", len(broker.Requests()), len(observed))
	}
	traded := broker.Requests()[0]
	assertSharedSessionCredential(t, <-observed, <-observed, origin, traded)
	if traded.Form.Get("session") != "agent-one" || traded.Form.Get("scope") != "read" {
		t.Error("the first exchange did not name its session and scope")
	}
	for _, row := range []struct{ name, target, brokerURL, session, scope, cut, principal string }{
		{"session", origin, broker.URL(), "agent-two", "read", "", "principal-one"},
		{"scope", origin, broker.URL(), "agent-one", "", "", "principal-one"},
		{"cut", origin, broker.URL(), "agent-one", "read", "1999-12-31T23:59:59Z", "principal-one"},
		{"origin", otherOrigin, broker.URL(), "agent-one", "read", "", "principal-one"},
		{"broker", origin, otherBroker.URL(), "agent-one", "read", "", "principal-one"},
		{"principal", origin, broker.URL(), "agent-one", "read", "", "principal-two"},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(broker.Requests()) + len(otherBroker.Requests())
			if err := cmdFor(row.target, row.brokerURL, row.session, row.scope, row.cut, row.principal).Run(); err != nil {
				t.Fatal("credential process for different cache key failed")
			}
			if after := len(broker.Requests()) + len(otherBroker.Requests()); after != before+1 {
				t.Errorf("changed %s caused %d fresh trades, want one", row.name, after-before)
			}
		})
	}
}

func TestSessionCredentialSerializesContendedRefill(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("observing child processes contend for the cache lock uses /proc")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	firstExchange := make(chan struct{})
	release := make(chan struct{})
	broker := newStubBroker(t, func(n int, form url.Values) (int, map[string]any) {
		if n == 0 {
			close(firstExchange)
			select {
			case <-release:
			case <-ctx.Done():
				return http.StatusGatewayTimeout, nil
			}
		}
		return credentialAnswer(n, form)
	})
	observed := make(chan [2]string, 10)
	origin := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case observed <- [2]string{r.Header.Get("Authorization"), r.Header.Get("DPoP")}:
			w.WriteHeader(http.StatusOK)
		case <-ctx.Done():
			w.WriteHeader(http.StatusGatewayTimeout)
		}
	})
	dir := privateRuntimeFixture(t)
	const (
		session   = "agent-one"
		scope     = "read"
		cut       = "1999-12-31T23:59:59Z"
		principal = "principal-one"
	)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal("locate the test executable")
	}
	start := func() (int, <-chan error) {
		cmd := exec.CommandContext(ctx, executable, "-test.run=^TestSessionCredentialCacheChild$")
		cmd.Env = append(os.Environ(), "SESSION_CACHE_CHILD=1", "SESSION_CACHE_ORIGIN="+origin, "AGENT_SECRETS_URL="+broker.URL(),
			"SESSION_CACHE_SESSION="+session, "SESSION_CACHE_SCOPE="+scope, "SESSION_CACHE_CUT="+cut,
			"TEST_PRINCIPAL="+principal, "XDG_RUNTIME_DIR="+dir)
		if err := cmd.Start(); err != nil {
			t.Fatal("start a credential process")
		}
		done := make(chan error, 1)
		go func() {
			done <- cmd.Wait()
			close(done)
		}()
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			<-done
		})
		return cmd.Process.Pid, done
	}

	_, firstDone := start()
	select {
	case <-firstExchange:
	case <-firstDone:
		t.Fatal("first credential process exited before the broker exchange")
	case <-ctx.Done():
		t.Fatal("first credential process did not reach the broker")
	}
	lookup := sessionCacheLookup{
		dir: dir,
		log: slog.New(slog.DiscardHandler),
		key: sessionCacheKey{
			Version: sessionCacheVersion, Broker: sessionDigest(broker.URL()), Origin: origin,
			Principal: sessionDigest(principal), Session: session, Scope: scope, Cut: cut,
		},
	}
	lock, err := os.Stat(filepath.Join(dir, "legion", "tokens", lookup.key.name()+".lock"))
	if err != nil {
		t.Fatal("stat the first process's cache key lock file")
	}
	probeCtx, stopProbe := context.WithTimeout(ctx, 100*time.Millisecond)
	probe, err := lockSessionCache(probeCtx, lookup, false)
	stopProbe()
	firstHoldsLock := errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil
	if probe != nil {
		probe.close()
	} else if !firstHoldsLock {
		t.Fatal("could not probe the first process's cache key lock")
	}

	secondPID, secondDone := start()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	seenWaiting := false
	for len(broker.Requests()) == 1 {
		waiting := firstHoldsLock && sessionCacheChildOpenedLock(secondPID, lock)
		if waiting && seenWaiting {
			break
		}
		seenWaiting = waiting
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("second credential process did not wait for the cache lock or reach the broker")
		}
	}
	close(release)

	for _, done := range []<-chan error{firstDone, secondDone} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal("a credential process failed to complete its request")
			}
		case <-ctx.Done():
			t.Fatal("credential processes did not complete after the exchange was released")
		}
	}
	trades := broker.Requests()
	if len(trades) != 1 {
		t.Fatalf("contended refill made %d broker exchanges, want 1", len(trades))
	}
	if len(observed) != 2 {
		t.Fatalf("contended refill made %d service requests, want 2", len(observed))
	}
	assertSharedSessionCredential(t, <-observed, <-observed, origin, trades[0])
}

func sessionCacheChildOpenedLock(pid int, lock os.FileInfo) bool {
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	dir := filepath.Join(proc, "fd")
	fds, _ := os.ReadDir(dir)
	for _, fd := range fds {
		if opened, err := os.Stat(filepath.Join(dir, fd.Name())); err == nil && os.SameFile(opened, lock) {
			return true
		}
	}
	return false
}

func assertSharedSessionCredential(t *testing.T, one, two [2]string, origin string, traded stubRequest) {
	t.Helper()
	assertCredentialProof(t, one[0], one[1], "GET", origin+"/service", nil)
	assertCredentialProof(t, two[0], two[1], "GET", origin+"/service", nil)
	firstHeader, _, firstProofErr := decodeProof(one[1])
	secondHeader, _, secondProofErr := decodeProof(two[1])
	if one[0] != "DPoP fixture-0" || two[0] != one[0] || firstProofErr != nil || secondProofErr != nil ||
		!reflect.DeepEqual(firstHeader["jwk"], traded.ProofHeader["jwk"]) || !reflect.DeepEqual(secondHeader["jwk"], traded.ProofHeader["jwk"]) || one[1] == two[1] {
		t.Error("the two processes did not present the traded token with distinct proofs signed by its key")
	}
}

func TestSessionCredentialCacheChild(t *testing.T) {
	if os.Getenv("SESSION_CACHE_CHILD") != "1" {
		t.Fatal("SESSION_CACHE_CHILD is not 1: this child runs only in the copy its parent test starts")
	}
	origin := os.Getenv("SESSION_CACHE_ORIGIN")
	cfg := SessionCredentialConfig{Getenv: os.Getenv, Origin: origin, Session: os.Getenv("SESSION_CACHE_SESSION"), Read: os.Getenv("SESSION_CACHE_SCOPE") == "read", AsOf: os.Getenv("SESSION_CACHE_CUT")}
	rt := credentialFixture(t, cfg).Transport(ownTransport(t))
	if status, err := credentialCall(t.Context(), rt, origin+"/service"); err != nil || status != 200 {
		t.Fatal("credential request failed")
	}
}

func TestSessionCredentialCacheModesAndRoundTrip(t *testing.T) {
	requireSessionCacheOS(t)
	const planted = "fixture-broker-extra-5d1c"
	extras := map[string]any{
		"credential_id": planted + "-credential", "credential_expires_at": "2049-05-06T07:08:09Z",
		"envoy_path": planted + "-path", "envoy_path_problem": planted + "-path-problem", "envoy_list_differs": planted + "-list-differs",
		"authority": map[string]any{"grant": planted + "-authority"},
	}
	broker := newStubBroker(t, func(n int, form url.Values) (int, map[string]any) {
		status, answer := credentialAnswer(n, form)
		maps.Copy(answer, extras)
		return status, answer
	})
	dir := privateRuntimeFixture(t)
	cfg := sessionCacheFixtureConfig(broker.URL(), dir)
	first := cacheFixtureRequest(t, cfg)
	path := onlySessionEntry(t, dir)
	for name, mode := range map[string]os.FileMode{filepath.Join(dir, "legion"): 0700, filepath.Dir(path): 0700, path: 0600} {
		info, err := os.Lstat(name)
		if err != nil || info.Mode().Perm() != mode {
			t.Error("cache directory or entry did not have the required mode")
		}
	}
	data := readCredentialFixture(t, path)
	var entry struct {
		Session string `json:"trade_session"`
		Key     []byte `json:"key"`
		Token   struct {
			AccessToken string    `json:"access_token"`
			Expiry      time.Time `json:"expiry"`
			RenewsAt    time.Time `json:"renews_at"`
		} `json:"token"`
	}
	if json.Unmarshal(data, &entry) != nil {
		t.Fatal("entry did not hold valid JSON")
	}
	for _, value := range []string{planted, "2049-05-06T07:08:09Z"} {
		if strings.Contains(string(data), value) {
			t.Errorf("the cache entry holds %q, which the broker answered beside the token; want only what a cache read presents", value)
		}
	}
	parsed, err := x509.ParsePKCS8PrivateKey(entry.Key)
	key, ok := parsed.(*ecdsa.PrivateKey)
	if err != nil || !ok {
		t.Fatal("cache entry lacked the PKCS#8 key")
	}
	const target = "https://example.test/service"
	assertCredentialProof(t, first[0], first[1], "GET", target, key)
	if entry.Token.AccessToken != "fixture-0" || entry.Token.RenewsAt.IsZero() || entry.Token.Expiry.Sub(entry.Token.RenewsAt) != 30*time.Minute ||
		entry.Session != "from-env" {
		t.Error("entry did not preserve the traded token fields")
	}
	second := cacheFixtureRequest(t, cfg)
	assertCredentialProof(t, second[0], second[1], "GET", target, key)
	if first[0] != second[0] || len(broker.Requests()) != 1 {
		t.Error("fresh credential did not restore the saved token")
	}
}

func TestSessionCredentialCacheRejectsUnsafeDirectories(t *testing.T) {
	requireSessionCacheOS(t)
	for _, row := range []string{"symlink", "group-readable", "foreign-owner", "relative runtime", "open runtime", "unset runtime"} {
		t.Run(row, func(t *testing.T) {
			broker := newStubBroker(t, credentialAnswer)
			runtimeDir := privateRuntimeFixture(t)
			legion := filepath.Join(runtimeDir, "legion")
			if err := os.Mkdir(legion, 0700); err != nil {
				t.Fatal(err)
			}
			tokens := filepath.Join(legion, "tokens")
			probe := tokens
			switch row {
			case "symlink":
				probe = filepath.Join(legion, "other")
				if err := os.Mkdir(probe, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("other", tokens); err != nil {
					t.Fatal(err)
				}
			case "group-readable":
				if err := os.Mkdir(tokens, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(tokens, 0750); err != nil {
					t.Fatal(err)
				}
			case "foreign-owner":
				if err := os.Mkdir(tokens, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chown(tokens, 1, -1); err != nil || os.Geteuid() == 1 {
					t.Skip("test cannot make a directory owned by another uid")
				}
			case "relative runtime", "open runtime", "unset runtime":
				probe = legion
				if row == "relative runtime" {
					cwd, err := os.Getwd()
					if err != nil {
						t.Fatal(err)
					}
					runtimeDir, err = filepath.Rel(cwd, runtimeDir)
					if err != nil {
						t.Fatal(err)
					}
				}
				if row == "open runtime" {
					if err := os.Chmod(runtimeDir, 0750); err != nil {
						t.Fatal(err)
					}
				}
			}
			home, scratch := t.TempDir(), t.TempDir()
			t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
			t.Setenv("TMPDIR", scratch)
			t.Setenv("HOME", home)
			paths := []string{probe, home, scratch}
			settings := []string{"runtime probe", "HOME", "TMPDIR"}
			if row == "unset runtime" {
				for _, setting := range []string{"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
					dir := privateRuntimeFixture(t)
					t.Setenv(setting, dir)
					if len(directoryNames(t, dir)) != 0 {
						t.Fatalf("fixture for %s is not empty", setting)
					}
					paths = append(paths, dir)
					settings = append(settings, setting)
				}
				if err := os.Unsetenv("XDG_RUNTIME_DIR"); err != nil {
					t.Fatal(err)
				}
			}
			before := make([][]string, len(paths))
			for i, path := range paths {
				before[i] = directoryNames(t, path)
			}
			cfg := sessionCacheFixtureConfig(broker.URL(), runtimeDir)
			cfg.Getenv = func(name string) string {
				switch name {
				case "AGENT_SECRETS_URL":
					return broker.URL()
				case "AGENT_SECRETS_SESSION":
					return "from-env"
				default:
					return os.Getenv(name)
				}
			}
			for range 2 {
				cacheFixtureRequest(t, cfg)
			}
			if trades := len(broker.Requests()); trades != 2 {
				t.Errorf("got %d trades in unsafe runtime, want 2", trades)
			}
			for i, path := range paths {
				if after := directoryNames(t, path); !reflect.DeepEqual(before[i], after) {
					t.Errorf("directory listing for %s changed during the %s credential requests", settings[i], row)
				}
			}
		})
	}
}

func TestSessionCredentialCacheDiscardsMalformedForeignOrDeadEntry(t *testing.T) {
	requireSessionCacheOS(t)
	for _, name := range []string{"malformed JSON", "different principal", "renewal passed", "read lifetime too short", "foreign file mode"} {
		t.Run(name, func(t *testing.T) {
			broker := newStubBroker(t, credentialAnswer)
			dir := privateRuntimeFixture(t)
			cfg := sessionCacheFixtureConfig(broker.URL(), dir)
			cfg.Read = true
			cacheFixtureRequest(t, cfg)
			path := onlySessionEntry(t, dir)
			original := readCredentialFixture(t, path)
			var entry map[string]any
			if json.Unmarshal(original, &entry) != nil {
				t.Fatal("expected a valid fixture entry")
			}
			token, ok := entry["token"].(map[string]any)
			if !ok {
				t.Fatal("expected a cached token object")
			}
			switch name {
			case "malformed JSON":
				credentialFileWrite(t, path, []byte(`{"v":1`))
			case "different principal":
				entry["principal"] = "other principal"
			case "renewal passed":
				token["renews_at"] = time.Now().Add(-time.Minute)
			case "read lifetime too short":
				token["renews_at"] = time.Now().Add(time.Minute)
				token["expiry"] = time.Now().Add(2 * time.Minute)
			case "foreign file mode":
				if err := os.Chmod(path, 0640); err != nil {
					t.Fatal(err)
				}
			}
			if name != "malformed JSON" && name != "foreign file mode" {
				data, err := json.Marshal(entry)
				if err != nil {
					t.Fatal("could not alter entry fixture")
				}
				credentialFileWrite(t, path, data)
			}
			if got := cacheFixtureRequest(t, cfg); got[0] != "DPoP fixture-1" || len(broker.Requests()) != 2 {
				t.Error("unusable entry did not cause a new trade")
			}
		})
	}
}

func TestSessionCredentialTokenFileIsReadOnEveryRequestAndNeverCached(t *testing.T) {
	dir, runDir := t.TempDir(), privateRuntimeFixture(t)
	key := testKey(t)
	credentialFileWrite(t, filepath.Join(dir, "key.pem"), credentialPEM(t, key))
	path := filepath.Join(dir, "credential.json")
	env := map[string]string{"AGENT_SECRETS_MACHINE_IDENTITY": "token-file", "AGENT_SECRETS_SESSION": "token-file-session", "AGENT_SECRETS_KEY_DIR": dir, "CIPHER_TOKEN_FILE": path, "XDG_RUNTIME_DIR": runDir}
	const origin = "https://example.test"
	c := credentialFixture(t, SessionCredentialConfig{Getenv: func(name string) string { return env[name] }, Origin: origin})
	c.newClient = func(_ context.Context, getenv func(string) string, _ string, _ *ReadTrade, _ SessionClientOptions) (*SessionClient, error) {
		client, err := NewTokenFileClient(getenv, false, "")
		return &SessionClient{Client: client, TokenFile: true}, err
	}
	seen := ""
	rt := c.Transport(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		seen = r.Header.Get("Authorization")
		assertCredentialProof(t, seen, r.Header.Get("DPoP"), "GET", origin+"/service", key)
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	}))
	for _, access := range []string{"file-example-one", "file-example-two"} {
		data, err := json.Marshal(map[string]any{"access_token": access, "token_type": "DPoP", "expires_at": time.Now().Add(time.Hour), "session": "token-file-session"})
		if err != nil {
			t.Fatal("could not marshal token-file fixture")
		}
		credentialFileWrite(t, path, data)
		if _, err := credentialCall(t.Context(), rt, origin+"/service"); err != nil || seen != "DPoP "+access {
			t.Error("request did not present the file's current token")
		}
	}
	if len(directoryNames(t, runDir)) != 0 {
		t.Error("the runtime cache was used for a token file")
	}
}

//nolint:paralleltest // the fixture uses HTTPClient.
func TestSessionCacheAuditRuntimeTokenFileReplaysOnce(t *testing.T) {
	const target = "https://example.test"
	const inactive = `{"code":"BROKER_TOKEN_NOT_ACTIVE"}`
	for _, tc := range []struct {
		name, mediaType, answer string
		wantRequests            int
	}{
		{"inactive", "application/json", inactive, 2},
		{"wrong media type", "text/plain", inactive, 1},
		{"duplicate code", "application/json", `{"code":"NO_IDENTITY","code":"BROKER_TOKEN_NOT_ACTIVE"}`, 1},
		{"duplicate nested member", "application/json", `{"code":"BROKER_TOKEN_NOT_ACTIVE","details":{"x":1,"x":2}}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTradeFixture(t, filepath.Join(dir, "key.pem"), credentialPEM(t, testKey(t)))
			path := filepath.Join(dir, "credential.json")
			env := map[string]string{
				"AGENT_SECRETS_MACHINE_IDENTITY": "token-file", "AGENT_SECRETS_SESSION": "token-file-session",
				"AGENT_SECRETS_KEY_DIR": dir, "CIPHER_TOKEN_FILE": path, "XDG_RUNTIME_DIR": privateRuntimeFixture(t),
			}
			writeToken := func(value string) {
				t.Helper()
				data, err := json.Marshal(map[string]any{
					"access_token": value, "token_type": "DPoP", "expires_at": time.Now().Add(time.Hour), "session": "token-file-session",
				})
				if err != nil {
					t.Fatal("marshal token-file fixture")
				}
				writeTradeFixture(t, path, data)
			}
			writeToken("file-example-one")
			c, err := NewSessionCredential(SessionCredentialConfig{Getenv: getenvOf(env), Origin: target})
			if err != nil {
				t.Fatal("construct token-file credential")
			}
			var presented []string
			rt := c.Transport(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
				presented = append(presented, r.Header.Get("Authorization"))
				if len(presented) == 1 {
					writeToken("file-example-two")
				}
				return &http.Response{
					StatusCode: 401, Header: http.Header{"Content-Type": {tc.mediaType}},
					Body: io.NopCloser(strings.NewReader(tc.answer)),
				}, nil
			}))
			r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target+"/service", nil)
			if err != nil {
				t.Fatal("construct service request")
			}
			resp, err := rt.RoundTrip(r)
			if err != nil {
				t.Fatal("send token-file request")
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != 401 || string(body) != tc.answer {
				t.Error("service's final response was not preserved")
			}
			if len(presented) != tc.wantRequests {
				t.Errorf("got %d sends, want %d", len(presented), tc.wantRequests)
			}
			if len(presented) == 0 || presented[0] != "DPoP file-example-one" || len(presented) == 2 && presented[1] != "DPoP file-example-two" {
				t.Error("the send did not use the token currently in the file")
			}
			if got := directoryNames(t, env["XDG_RUNTIME_DIR"]); len(got) != 0 {
				t.Error("the runtime token-file path wrote to the shared cache")
			}
		})
	}
}

// Not parallel: it times each request against the budget with 400 ms of slack, which a parallel
// run's load can stretch.
func TestSessionCredentialEndsEveryLockWaitWithinOneAttemptBudget(t *testing.T) {
	requireSessionCacheOS(t)
	const budget = time.Second
	const slack = 400 * time.Millisecond
	type held struct {
		cache, first *SessionCredential
		cfg          SessionCredentialConfig
		login        string
	}
	holdMutex := func(_ *testing.T, h held) func() {
		h.cache.mu.Lock()
		return h.cache.mu.Unlock
	}
	holdCache := func(t *testing.T, h held) func() {
		other, err := lockSessionCache(t.Context(), sessionCacheLookup{dir: h.cfg.Getenv("XDG_RUNTIME_DIR"), key: h.first.clientKey}, false)
		if err != nil || other == nil {
			t.Fatal("hold the cache lock as a stopped process would")
		}
		return other.close
	}
	holdDevice := func(t *testing.T, h held) func() {
		lock := h.login + ".lock"
		writeTradeFixture(t, lock, []byte("1 01234567-89ab-4cde-8fab-0123456789ab\n"))
		fresh := time.Now().Add(time.Minute)
		if err := os.Chtimes(lock, fresh, fresh); err != nil {
			t.Fatal("keep the other holder's device-login lock fresh")
		}
		return func() {
			if err := os.Remove(lock); err != nil {
				t.Error("release the other holder's device-login lock")
			}
		}
	}
	for _, row := range []struct {
		name  string
		first func(*testing.T, held) func()
		then  func(*testing.T, held) func()
	}{
		{"this process's other request", holdMutex, nil},
		{"the session cache lock", holdCache, nil},
		{"the device-login lock", holdDevice, nil},
		{"the session cache lock and then the device-login lock", holdCache, holdDevice},
	} {
		t.Run(row.name, func(t *testing.T) {
			broker, trades := cacheAuditBroker(t, nil)
			login := filepath.Join(t.TempDir(), "device-login.json")
			now := time.Now()
			writeDeviceLoginSpendFile(t, login, testKey(t), deviceLoginCorpusFields{
				CredentialID: "fixture-login", RefreshToken: "fixture-refresh", Broker: broker,
				ExpiresAt: now.Add(time.Hour), AccessToken: "fixture-access", AccessExpiresAt: now.Add(time.Hour),
			})
			cfg := cacheAuditConfig(t, map[string]string{IdentityVar: IdentityDeviceLogin, BrokerURLVar: broker, DeviceLoginFileVar: login, tradeAttemptVar: "1000"})
			first := mustSessionCredential(t, cfg)
			accept := acceptingService()
			if status, err := credentialCall(watchdogContext(t, 10*time.Second, "the setup request"), first.Transport(accept), cfg.Origin+"/service"); err != nil || status != http.StatusOK || len(trades) != 1 {
				t.Fatalf("setup request returned status %d with error %t after %d trades, want 200 from one trade", status, err != nil, len(trades))
			}
			entry := onlySessionEntry(t, cfg.Getenv("XDG_RUNTIME_DIR"))
			if err := os.Remove(entry); err != nil {
				t.Fatal("remove the cache entry so the next request must trade")
			}
			waiting := mustSessionCredential(t, cfg)
			h := held{cache: waiting, first: first, cfg: cfg, login: login}
			releaseFirst := row.first(t, h)
			var once sync.Once
			release := func() { once.Do(releaseFirst) }
			t.Cleanup(release)
			var releaseThen func()
			if row.then != nil {
				releaseThen = row.then(t, h)
				timer := time.AfterFunc(3*budget/4, release)
				t.Cleanup(func() { timer.Stop() })
			}

			started := time.Now()
			status, err := credentialCall(watchdogContext(t, 3*budget, "the request behind "+row.name), waiting.Transport(roundtrip.Func(func(*http.Request) (*http.Response, error) {
				t.Error("the service saw a request while another holder had the lock")
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})), cfg.Origin+"/service")
			elapsed := time.Since(started)
			if status != 0 || !errors.Is(err, context.DeadlineExceeded) || elapsed < budget || elapsed > budget+slack || len(trades) != 1 {
				t.Fatalf("behind %s, the request returned status %d after %s on a %s attempt budget, deadline exceeded %t, %d trades; want the deadline within %s of the budget and no trade",
					row.name, status, elapsed, budget, errors.Is(err, context.DeadlineExceeded), len(trades), slack)
			}

			release()
			if releaseThen != nil {
				releaseThen()
			}
			if status, err := credentialCall(watchdogContext(t, 10*time.Second, "the request after the release"), waiting.Transport(accept), cfg.Origin+"/service"); err != nil || status != http.StatusOK || len(trades) != 2 {
				t.Fatalf("after the other holder released %s, the same credential returned status %d with error %t after %d trades, want 200 from a second trade", row.name, status, err != nil, len(trades))
			}
			if _, err := os.Lstat(entry); err != nil {
				t.Error("the refill under the cache lock did not store its entry")
			}
		})
	}
}

func TestSessionCachePartialRefusalMarkerDoesNotBlockALaterRefill(t *testing.T) {
	requireSessionCacheOS(t)
	broker, trades := cacheAuditBroker(t, nil)
	cfg := cacheAuditConfig(t, sessionPodEnv(t, broker))
	refused := strings.TrimPrefix(cacheAuditRequest(t, cfg), "DPoP ")
	entry := onlySessionEntry(t, cfg.Getenv("XDG_RUNTIME_DIR"))
	lock, err := os.OpenFile(entry+".lock", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal("open the cache lock")
	}
	_, err = lock.WriteAt([]byte(sessionDigest(refused)[:sha256.Size]), 0)
	if closeErr := lock.Close(); err != nil || closeErr != nil {
		t.Fatal("write half of a refusal marker into the cache lock")
	}
	if err := os.Remove(entry); err != nil {
		t.Fatal("remove the refused entry")
	}

	refilled := cacheAuditRequest(t, cfg)
	if len(trades) != 2 {
		t.Fatalf("the refill after the refusal made %d trades in all, want 2", len(trades))
	}
	if next := cacheAuditRequest(t, cfg); next != refilled || len(trades) != 2 {
		t.Errorf("a new process after the refill presented the refilled token %t after %d trades in all, want the cached token and no third trade", next == refilled, len(trades))
	}
}

func mustSessionCredential(t *testing.T, cfg SessionCredentialConfig) *SessionCredential {
	t.Helper()
	c, err := NewSessionCredential(cfg)
	if err != nil {
		t.Fatal("construct session credential")
	}
	return c
}

func privateRuntimeFixture(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(t.TempDir(), "runtime-")
	if err != nil {
		t.Fatal("could not create the owner-only runtime fixture")
	}
	return dir
}

func sessionCacheFixtureConfig(broker, runtimeDir string) SessionCredentialConfig {
	env := map[string]string{"AGENT_SECRETS_URL": broker, "XDG_RUNTIME_DIR": runtimeDir, "AGENT_SECRETS_SESSION": "from-env"}
	return SessionCredentialConfig{Origin: "https://example.test", Getenv: func(name string) string { return env[name] }}
}

func cacheFixtureRequest(t *testing.T, cfg SessionCredentialConfig) [2]string {
	t.Helper()
	var seen [2]string
	base := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		seen = [2]string{r.Header.Get("Authorization"), r.Header.Get("DPoP")}
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	if status, err := credentialCall(t.Context(), credentialFixture(t, cfg).Transport(base), cfg.Origin+"/service"); err != nil || status != 200 {
		t.Fatal("cache fixture request failed")
	}
	return seen
}

func readCredentialFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal("could not read credential fixture")
	}
	return data
}

func directoryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal("could not list the test directory")
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func onlySessionEntry(t *testing.T, dir string) string {
	t.Helper()
	tokens := filepath.Join(dir, "legion", "tokens")
	entries, err := os.ReadDir(tokens)
	if err != nil {
		t.Fatal("the session credential cache directory was not created")
	}
	var entry string
	for _, file := range entries {
		if strings.HasSuffix(file.Name(), ".lock") {
			continue
		}
		if entry != "" {
			t.Fatal("expected only one session cache entry")
		}
		entry = file.Name()
	}
	if len(entry) != 64 {
		t.Fatal("the session cache entry did not have a SHA-256 hex name")
	}
	return filepath.Join(tokens, entry)
}
