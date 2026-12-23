package stream

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestWorkerStreamOverTLS(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	address := "wss://" + server.Listener.Addr().String() + "/stream"
	l, err := Listen(ctx, address, func(token string) (claim.Token, uint64, bool, bool, error) {
		return testClaim, testGeneration, false, token == "shim-token", nil
	}, Options{RPCTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range l.Events() {
		}
	}()
	launcherHello := make(chan shimwire.LauncherHello, 1)
	launcherState := make(chan error, 1)
	l.SetLauncherResolver(func(hello shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		launcherHello <- hello
		return readLauncherState{launcherState}, shimwire.LauncherHelloAck{}, ""
	})
	server.Config = api.NewServer("127.0.0.1", 0, api.Options{WorkerStream: l, Project: "test", DispatchProject: "TEST"})
	server.StartTLS()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	privateDir := t.TempDir()
	launchDone := make(chan error, 1)
	go func() {
		launchDone <- launcher.Run(ctx, launcher.Config{Connect: address, StreamCAFile: ca, Token: "launcher-token", Sandbox: "test", Role: "builder", PodUID: "pod-uid", PrivateDir: privateDir, Stdout: io.Discard, Stderr: io.Discard})
	}()
	defer func() { cancel(); <-launchDone }()
	select {
	case hello := <-launcherHello:
		if hello.Token != "launcher-token" || hello.Role != "builder" {
			t.Fatalf("unexpected launcher hello: role %q", hello.Role)
		}
	case err := <-launchDone:
		launchDone <- err
		t.Fatalf("launcher exited: %v", err)
	case <-ctx.Done():
		t.Fatal("no launcher_hello")
	}
	select {
	case err := <-launcherState:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("launcher did not receive its acknowledgement")
	}
	network, destination, err := shim.ParseAddress(address)
	if err != nil {
		t.Fatal(err)
	}
	code, err := shim.Run(ctx, shim.Config{Network: network, Address: destination, StreamCAFile: ca, BootToken: "shim-token", Argv: []string{"/bin/sh", "-c", "exit 42"}, Log: io.Discard})
	if code != 42 || err != nil {
		t.Fatalf("shim child after hello2: exit %d, error %v", code, err)
	}
	resp, err := server.Client().Get(server.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health on the same port: %s", resp.Status)
	}
	var health api.Health
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil || health.Project != "test" {
		t.Fatalf("daemon API health = %+v, %v", health, err)
	}
}

type readLauncherState struct{ done chan<- error }

func (r readLauncherState) ServeLauncher(_ net.Conn, reader *bufio.Reader, _ *shimwire.Writer) {
	line, err := reader.ReadBytes('\n')
	if err == nil {
		var frame shimwire.Frame
		frame, err = shimwire.Decode(line)
		if err == nil && frame.FrameType() != shimwire.TypeLauncherState {
			err = fmt.Errorf("expected launcher_state, got %s", frame.FrameType())
		}
	}
	r.done <- err
	if err == nil {
		_, _ = io.Copy(io.Discard, reader)
	}
}
