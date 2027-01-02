package cipherclient

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/roundtrip"
)

const (
	deviceWriteProcess = "TEST_DEVICE_LOGIN_WRITER"
	deviceWriteWaiting = "waiting on the device-login lock"
)

const deviceWriteBunPreload = `const schedule = globalThis.setTimeout;
let told = false;
globalThis.setTimeout = function (handler, ms, ...rest) {
  if (!told && ms === 100 && String(new Error().stack).includes("withLoginLock")) {
    told = true;
    process.stdout.write("` + deviceWriteWaiting + `\n");
  }
  return schedule(handler, ms, ...rest);
};
`

func TestTwoDeviceLoginProcessesKeepBothRefreshes(t *testing.T) {
	t.Parallel()
	bunScript := os.Getenv("TEST_DEVICE_LOGIN_BUN_WRITER")
	const initial = "fixture-initial-refresh"
	firstRequest := make(chan string, 1)
	secondRequest := make(chan string, 1)
	answerFirst := make(chan struct{})
	answerSecond := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/oauth/token" || r.ParseForm() != nil || r.PostForm.Get("grant_type") != "refresh_token" || r.Header.Get("DPoP") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writer := r.Header.Get("X-Test-Writer")
		if writer == "" && bunScript != "" {
			writer = "second"
		}
		var observed chan string
		var release chan struct{}
		switch writer {
		case "first":
			observed, release = firstRequest, answerFirst
		case "second":
			observed, release = secondRequest, answerSecond
		default:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		refresh := r.PostForm.Get("refresh_token")
		select {
		case observed <- refresh:
		case <-r.Context().Done():
			return
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token_type": "DPoP", "refresh_token": refresh + "-" + writer, "access_token": "fixture-access-" + writer,
			"credential_id": "fixture-device", "credential_expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"expires_in": 1, "scope": "machine",
		})
	}))
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "device-login.json")
	writeDeviceLoginSpendFile(t, path, testKey(t), deviceLoginCorpusFields{
		CredentialID: "fixture-device", RefreshToken: initial, ExpiresAt: time.Now().Add(time.Hour), Broker: server.URL,
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	first := startDeviceLoginWriter(t, ctx, "first", path, server.URL, "")
	select {
	case got := <-firstRequest:
		if got != initial {
			t.Fatal("the first refresh did not use the seeded login")
		}
	case <-ctx.Done():
		t.Fatal("the first process never reached the broker")
	}

	second := startDeviceLoginWriter(t, ctx, "second", path, server.URL, bunScript)
	var secondInput string
	select {
	case <-second.waiting:
	case secondInput = <-secondRequest:
	case <-second.drained:
		t.Fatal("the second device login process ended before it waited on the lock or reached the broker")
	case <-ctx.Done():
		t.Fatal("the second process neither waited on the device-login lock nor reached the broker")
	}
	close(answerFirst)
	if err := first.wait(); err != nil {
		t.Fatal("the first device login process failed")
	}
	if secondInput == "" {
		select {
		case secondInput = <-secondRequest:
		case <-ctx.Done():
			t.Fatal("the second process never reached the broker")
		}
	}
	close(answerSecond)
	if err := second.wait(); err != nil {
		t.Fatal("the second device login process failed")
	}
	login, err := readDeviceLogin(path)
	if err != nil {
		t.Fatal("the two processes did not leave a valid login file")
	}
	if login.refreshToken != initial+"-first-second" || login.accessToken != "fixture-access-second" {
		t.Error("the final device login lost a refresh from one of the two processes")
	}
	if secondInput != initial+"-first" {
		t.Error("the second process presented a stale refresh token to the broker")
	}
	if got := directoryNames(t, filepath.Dir(path)); len(got) != 1 || got[0] != filepath.Base(path) {
		t.Error("a competing writer left an extra file beside the device login")
	}
}

type deviceLoginWriter struct {
	cmd              *exec.Cmd
	waiting, drained <-chan struct{}
}

func (w deviceLoginWriter) wait() error {
	<-w.drained
	return w.cmd.Wait()
}

func startDeviceLoginWriter(t *testing.T, ctx context.Context, writer, path, broker, bunScript string) deviceLoginWriter {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	childCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(childCtx, executable, "-test.run=^TestDeviceLoginWriterChild$")
	if bunScript != "" {
		preload := filepath.Join(t.TempDir(), "report-lock-wait.js")
		if err := os.WriteFile(preload, []byte(deviceWriteBunPreload), 0o600); err != nil {
			cancel()
			t.Fatal(err)
		}
		cmd = exec.CommandContext(childCtx, "bun", "--preload", preload, bunScript)
	}
	cmd.Env = append(os.Environ(), deviceWriteProcess+"="+writer, "TEST_DEVICE_LOGIN_WRITE_PATH="+path, "TEST_DEVICE_LOGIN_WRITE_BROKER="+broker, "AGENT_SECRETS_TRADE_ATTEMPT_MS=20000")
	output, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	})
	lines := bufio.NewReader(output)
	ready, err := lines.ReadString('\n')
	if err != nil || ready != "ready\n" {
		t.Fatalf("the %s device login process did not start", writer)
	}
	waiting, drained := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(drained)
		told := false
		for {
			line, err := lines.ReadString('\n')
			if line == deviceWriteWaiting+"\n" && !told {
				told = true
				close(waiting)
			}
			if err != nil {
				return
			}
		}
	}()
	return deviceLoginWriter{cmd: cmd, waiting: waiting, drained: drained}
}

func TestDeviceLoginWriterChild(t *testing.T) {
	t.Parallel()
	writer := os.Getenv(deviceWriteProcess)
	if writer == "" {
		t.Fatal(deviceWriteProcess + " is unset: this child runs only in the copy its parent test starts")
	}
	transport := ownTransport(t)
	client := &http.Client{Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("X-Test-Writer", writer)
		return transport.RoundTrip(r)
	})}
	login, err := deviceLoginSource(getenvOf(map[string]string{
		BrokerURLVar: os.Getenv("TEST_DEVICE_LOGIN_WRITE_BROKER"), DeviceLoginFileVar: os.Getenv("TEST_DEVICE_LOGIN_WRITE_PATH"),
		tradeAttemptVar: os.Getenv(tradeAttemptVar),
	}), client)
	if err != nil {
		t.Fatal("could not construct the device login writer")
	}
	fmt.Println("ready")
	stop := make(chan struct{})
	defer close(stop)
	go reportDeviceLoginLockWait(stop)
	access, _, err := login.Token(t.Context())
	if err != nil || access != "fixture-access-"+writer {
		t.Fatal("the device login process did not use its refreshed access token")
	}
}

func reportDeviceLoginLockWait(stop <-chan struct{}) {
	stacks := make([]byte, 1<<20)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
		}
		if waitingOnDeviceLoginLock(string(stacks[:runtime.Stack(stacks, true)])) {
			fmt.Println(deviceWriteWaiting)
			return
		}
	}
}

func waitingOnDeviceLoginLock(stacks string) bool {
	for _, goroutine := range strings.Split(stacks, "\n\n") {
		header, frames, _ := strings.Cut(goroutine, "\n")
		if !strings.Contains(header, "[select") {
			continue
		}
		for _, frame := range strings.Split(frames, "\n") {
			if strings.HasPrefix(frame, "\t") || strings.HasPrefix(frame, "runtime.") {
				continue
			}
			if strings.Contains(frame, "cipherclient.withDeviceLoginLock(") {
				return true
			}
			break
		}
	}
	return false
}
