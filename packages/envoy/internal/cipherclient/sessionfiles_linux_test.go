package cipherclient

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/roundtrip"
)

func TestSessionCredentialRejectsNonRegularIdentityFile(t *testing.T) {
	t.Parallel()
	broker, trades := cacheAuditBroker(t, nil)
	env := sessionPodEnv(t, broker)
	const marker = "fixture-projected-path-marker"
	path := filepath.Join(t.TempDir(), marker)
	env[MachineTokenFileVar] = path
	writeProjected(t, path, "fixture.projected.first")
	const origin = "https://example.test"
	credential, err := NewSessionCredential(SessionCredentialConfig{Origin: origin, Session: sessionTradeName, Getenv: getenvOf(env)})
	if err != nil {
		t.Fatal("construct session credential")
	}
	var sent atomic.Int32
	transport := credential.Transport(roundtrip.Func(func(*http.Request) (*http.Response, error) {
		sent.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))
	request := func() error {
		status, err := credentialCall(t.Context(), transport, origin+"/service")
		if err == nil && status != http.StatusOK {
			return fmt.Errorf("origin returned HTTP %d", status)
		}
		return err
	}
	if err := request(); err != nil || sent.Load() != 1 || len(trades) != 1 {
		t.Fatal("the initial projected token did not make one trade and one request")
	}
	if err := os.Remove(path); err != nil || syscall.Mkfifo(path, 0o600) != nil {
		t.Fatal("replace the projected token with a FIFO")
	}
	credential.held.token.renewsAt = time.Time{}
	done := make(chan error, 1)
	go func() { done <- request() }()
	select {
	case err := <-done:
		if err == nil || strings.Contains(err.Error(), marker) {
			t.Error("the FIFO did not return a path-free error")
		}
	case <-time.After(3 * time.Second):
		writer, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0)
		if err == nil {
			_ = writer.Close()
		}
		t.Fatal("the request blocked for three seconds on a projected token FIFO without a writer")
	}
	if sent.Load() != 1 || len(trades) != 1 {
		t.Error("the FIFO caused another exchange or origin request")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal("remove the projected token FIFO")
	}
	writeProjected(t, path, "fixture.projected.second")
	if err := request(); err != nil || sent.Load() != 2 || len(trades) != 2 {
		t.Error("the regular replacement did not make a second exchange and origin request")
	}
}
