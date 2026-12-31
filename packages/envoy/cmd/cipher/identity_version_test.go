//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
)

func versionedHelper(t *testing.T, signAnswer, versionAnswer string) string {
	t.Helper()
	sock := filepath.Join(shortTempDir(t), "h.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadBytes('\n')
			var req struct {
				Op string `json:"op"`
			}
			_ = json.Unmarshal(line, &req)
			answer := `{"code":"BAD_REQUEST","error":"unknown op ` + req.Op + `"}`
			switch req.Op {
			case "sign":
				answer = signAnswer
			case "version":
				answer = versionAnswer
			}
			_, _ = conn.Write([]byte(answer + "\n"))
			conn.Close()
		}
	}()
	return sock
}

const (
	helperSignsAnswer     = `{"ok":true,"proof":"eyJ.fake.proof"}`
	helperNotASession     = `{"code":"NOT_A_SESSION","error":"pid 5 is not inside a registered machine session"}`
	helperVersionAnswer   = `{"ok":true,"version":"legion-envoy-v0.0.0-test"}`
	olderHelperVersionAns = `{"code":"BAD_REQUEST","error":"unknown op version"}`
)

func TestIdentitySourceNamesTheHelpersVersion(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	rows := []struct {
		name  string
		setup func(t *testing.T, r *chainRig) string
	}{
		{name: "helper session", setup: func(t *testing.T, r *chainRig) string {
			sock := versionedHelper(t, helperSignsAnswer, helperVersionAnswer)
			r.env["AGENT_SECRETS_HELPER_SOCK"] = sock
			return "helper: " + sock + " (agent-secrets-helper legion-envoy-v0.0.0-test)\n"
		}},
		{name: "sign-in and a helper that says not a session", setup: func(t *testing.T, r *chainRig) string {
			writeSignInFixture(t, r, "ada@example.com")
			sock := versionedHelper(t, helperNotASession, helperVersionAnswer)
			r.env["AGENT_SECRETS_HELPER_SOCK"] = sock
			return "sign-in: ada@example.com\nhelper: " + sock + " (agent-secrets-helper legion-envoy-v0.0.0-test)\n"
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
			r := newChainRig(t, binary, broker)
			want := row.setup(t, r)
			code, stdout, stderr := r.run("identity", "--source")
			if code != 0 || stdout != want {
				t.Fatalf("identity --source: exit %d, stdout %q, stderr %q; want exit 0 and stdout %q", code, stdout, stderr, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestIdentitySourceNamesAnOlderHelper(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	r := newChainRig(t, binary, broker)
	sock := versionedHelper(t, helperSignsAnswer, olderHelperVersionAns)
	r.env["AGENT_SECRETS_HELPER_SOCK"] = sock
	want := fmt.Sprintf("helper: %s (a helper from before this release; its binary is /proc/%d/exe)\n", sock, os.Getpid())
	code, stdout, stderr := r.run("identity", "--source")
	if code != 0 || stdout != want {
		t.Fatalf("identity --source: exit %d, stdout %q, stderr %q; want exit 0 and stdout %q", code, stdout, stderr, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnOlderHelperIsNamedOnAKernelWithoutPeerPidfd(t *testing.T) {
	t.Parallel()
	sock := versionedHelper(t, helperSignsAnswer, olderHelperVersionAns)
	noPidfd := func(*net.UnixConn) (*helper.Peer, error) {
		return nil, fmt.Errorf("SO_PEERPIDFD: %w", syscall.ENOPROTOOPT)
	}
	want := fmt.Sprintf(" (a helper from before this release; its binary is /proc/%d/exe)", os.Getpid())
	if got := versionSuffix(clock.Real(), sock, noPidfd); got != want {
		t.Fatalf("versionSuffix with no SO_PEERPIDFD: %q, want %q", got, want)
	}
}
