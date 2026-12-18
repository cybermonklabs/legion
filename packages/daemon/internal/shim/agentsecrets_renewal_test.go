package shim_test

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Go's internal-package boundary prevents importing the real renewer's leasetime constants.
const (
	renewalUnanswered = 30 * time.Second // packages/envoy/internal/cipher/leasetime.RenewClientTimeout
	renewalRetry      = 2 * time.Second  // packages/envoy/internal/cipher/leasetime.RenewBackoffInitial
	renewalSlack      = 6 * time.Second
)

func TestARenewalTheBrokerNeverAnswersIsMadeAgain(t *testing.T) {
	t.Parallel()
	const enrollment = "enr-unanswered"
	renewer := buildAgentSecrets(t)
	brokerURL, renewals := silentBroker(t, enrollment)

	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	dir := t.TempDir()
	keyDir := filepath.Join(dir, "keys")
	if err := os.Mkdir(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("eyJhbGciOiJSUzI1NiJ9.e30.sig\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config(t, path, o)
	cfg.AgentSecrets = &shim.AgentSecrets{KeyDir: keyDir, TokenFile: tokenFile, Binary: renewer}
	cfg.Env = append(withoutAgentSecrets(cfg.Env), "AGENT_SECRETS_KEY_DIR="+keyDir, "AGENT_SECRETS_URL="+brokerURL)
	clock := newClock()
	r := run(t, cfg, clock)
	peer := stub.accept(t)
	peer.open(t)
	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-1", EnrollmentID: enrollment})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-1", OK: true})

	first := testwait.Receive(t, "the renewer's first renewal", renewals)
	bound := renewalUnanswered + renewalRetry + renewalSlack
	second := testwait.ReceiveWithin(t, bound, "a second renewal", "the real renewer's client timeout and first retry must end the unanswered call", renewals)
	gap := second.Sub(first)
	if gap < renewalUnanswered-time.Second {
		t.Fatalf("the second renewal came %s after the first, before its %s client timeout", gap, renewalUnanswered)
	}
	t.Logf("the second renewal reached the broker %s after the unanswered first renewal (bound %s)", gap, bound)
	if err := renewalWithoutRestart(r); err != nil {
		t.Fatal(err)
	}
	clock.idle(t)
	r.stop(t)
}

func TestATransientRenewerRestartCannotPassForARetriedRenewal(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	cfg, _, _ := agentSecretsConfig(t, path, o)
	cfg.Env = append(withoutAgentSecrets(cfg.Env), "AGENT_SECRETS_KEY_DIR="+cfg.AgentSecrets.KeyDir, "AGENT_SECRETS_URL=http://broker.test", "AGENT_SECRETS_TEST_RENEW_EXIT=1")
	clock := newClock()
	r := run(t, cfg, clock)
	peer := stub.accept(t)
	peer.open(t)
	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-1", EnrollmentID: "enr-transient"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-1", OK: true})
	clock.next(t, fakeRenewRestartDelay).elapse()
	clock.next(t, fakeRenewRestartDelay)
	if err := renewalWithoutRestart(r); err == nil {
		t.Fatal("a transient exit passed the no-restart assertion")
	} else {
		t.Logf("the no-restart assertion rejects the transient-exit control: %v", err)
	}
	r.stop(t)
}

func renewalWithoutRestart(r *running) error {
	if r.log.count("renewer started") != 1 || r.log.count("renewer exited") != 0 {
		return fmt.Errorf("the shim restarted the renewer; the renewal must be made again by the renewer itself. log:\n%s", r.log)
	}
	return nil
}

func buildAgentSecrets(t *testing.T) string {
	t.Helper()
	envoy := filepath.Join(testcheckout.Dir(t), "..", "..", "..", "envoy")
	out := filepath.Join(t.TempDir(), "agent-secrets")
	build := exec.CommandContext(testwait.Context(t), "go", "build", "-o", out, "./cmd/cipher")
	build.Dir = envoy
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/cipher in %s: %v\n%s", envoy, err, output)
	}
	return out
}

func silentBroker(t *testing.T, enrollment string) (string, <-chan time.Time) {
	t.Helper()
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	renewals := make(chan time.Time, 16)
	renewal := "POST /v1/enrollments/" + enrollment + "/renew "
	var mu sync.Mutex
	var held []net.Conn
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
			go func() {
				line, err := bufio.NewReader(conn).ReadString('\n')
				if err == nil && strings.HasPrefix(line, renewal) {
					renewals <- time.Now()
				}
			}()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-stopped
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range held {
			_ = conn.Close()
		}
	})
	return "http://" + ln.Addr().String(), renewals
}

func withoutAgentSecrets(env []string) []string {
	kept := make([]string, 0, len(env))
	for _, entry := range env {
		if !strings.HasPrefix(entry, "AGENT_SECRETS_") {
			kept = append(kept, entry)
		}
	}
	return kept
}
