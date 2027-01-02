package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"syscall"
	"testing"
)

const noSuchHost = ""

const connectionRefused = "connection refused"

const resolvedHostsVar = "AGENT_SECRETS_TEST_RESOLVED_HOSTS"

func useResolver(t *testing.T, hosts map[string]string) {
	t.Helper()
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t.Fatalf("http.DefaultTransport is a %T, not the *http.Transport that useResolver dials through", http.DefaultTransport)
	}
	own := base.Clone()
	dial := own.DialContext
	own.Proxy = nil
	own.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		to, owned := hosts[address]
		if !owned {
			if _, err := netip.ParseAddr(host); err == nil {
				return dial(ctx, network, address)
			}
			to, owned = hosts[host]
		}
		switch {
		case !owned:
			return nil, fmt.Errorf("the test's resolver has no answer for %s", host)
		case to == noSuchHost:
			return nil, &net.OpError{Op: "dial", Net: network, Err: &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}}
		case to == connectionRefused:
			refused := &net.OpError{Op: "dial", Net: network, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
			if at, err := netip.ParseAddrPort(address); err == nil {
				refused.Addr = net.TCPAddrFromAddrPort(at)
			}
			return nil, refused
		}
		if _, err := netip.ParseAddrPort(to); err == nil {
			return dial(ctx, network, to)
		}
		return dial(ctx, network, net.JoinHostPort(to, port))
	}
	http.DefaultTransport = own
	t.Cleanup(func() {
		http.DefaultTransport = base
		own.CloseIdleConnections()
	})
}

func runResolved(t *testing.T, hosts map[string]string, broker, keyDir string, extraEnv []string, args ...string) (stdout, stderr string, exitCode int) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(hosts)
	if err != nil {
		t.Fatal(err)
	}
	env := append([]string{resolvedHostsVar + "=" + string(encoded), "TMPDIR=" + t.TempDir()}, extraEnv...)
	return runAgentSecrets(t, self, broker, keyDir, env, append([]string{"-test.run=^TestAgentSecretsResolvedHelper$", "--"}, args...)...)
}

// TestAgentSecretsResolvedHelper is agent-secrets in a child process of runResolved: it runs run
// on the arguments after "--", with the hosts in resolvedHostsVar as its resolver (useResolver),
// and exits with the code of run. The exec form replaces this process with the command, as it
// replaces agent-secrets. The built binary's main adds only os.Exit to run. This helper also
// runs TestMain, which unsets inheritedSettings and disables launchRenewer. A test that
// runResolved runs holds no sign-in to renew (hostIsolation).
//
//nolint:paralleltest // it signals the test process or changes its signal handling (main.run, main.cmdLogin, signal.NotifyContext at login.go:48); it replaces a value of the whole process (main.useResolver, http.DefaultTransport set at resolver_test.go:83); it sets a package variable the package's other tests read (main.run, main.loadClientConfig, clientConfig set at config.go:98).
func TestAgentSecretsResolvedHelper(t *testing.T) {
	encoded := os.Getenv(resolvedHostsVar)
	if encoded == "" {
		t.Fatal(resolvedHostsVar + " is unset: the parent sets it when it starts this child")
	}
	var hosts map[string]string
	if err := json.Unmarshal([]byte(encoded), &hosts); err != nil {
		t.Fatalf("%s holds no hosts: %v", resolvedHostsVar, err)
	}
	useResolver(t, hosts)
	os.Exit(run(flag.Args(), os.Stdout, os.Stderr))
}
