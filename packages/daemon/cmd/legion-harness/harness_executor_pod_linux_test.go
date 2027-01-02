package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/tunnel"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

const podTestServerName = "executor.harness.test"

// podTestTLS is a CA, a certificate for podTestServerName that it signs, and the client config
// that trusts it.
func podTestTLS(t *testing.T) (server, client *tls.Config) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: podTestServerName}, DNSNames: []string{podTestServerName},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	server = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: key}},
		MinVersion:   tls.VersionTLS13,
	}
	return server, &tls.Config{RootCAs: pool, ServerName: podTestServerName, MinVersion: tls.VersionTLS13}
}

// podKeyPEM is a P-256 key in the PKCS#8 PEM form agent-secrets keygen writes.
func podKeyPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

// fakeAgentSecrets is a stand-in for agent-secrets. keygen copies a real P-256 key into --out and
// prints thumb-1; renew records its arguments and the key directory and broker it was given, then
// exits with renewExit, or waits to be killed when renewExit is negative. runs gets a line per run.
func fakeAgentSecrets(t *testing.T, renewExit int) (path, runs string) {
	t.Helper()
	dir := t.TempDir()
	key := filepath.Join(dir, "key.src")
	if err := os.WriteFile(key, podKeyPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	runs = filepath.Join(dir, "runs")
	renew := fmt.Sprintf("exit %d", renewExit)
	if renewExit < 0 {
		renew = "exec sleep 600"
	}
	script := fmt.Sprintf(`#!/bin/sh
set -eu
case "$1" in
keygen)
	[ "$2" = --out ] || exit 64
	cp %[1]s "$3/key.pem"
	echo "keygen $3" >>%[2]s
	echo thumb-1
	;;
renew)
	echo "renew $* key_dir=${AGENT_SECRETS_KEY_DIR:-} url=${AGENT_SECRETS_URL:-}" >>%[2]s
	%[3]s
	;;
*)
	exit 64
	;;
esac
`, shellprefix.Literal(key), shellprefix.Literal(runs), renew)
	path = filepath.Join(dir, "agent-secrets")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, runs
}

func fakeRuns(t *testing.T, runs string) []string {
	t.Helper()
	body, err := os.ReadFile(runs)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
}

// keepDumpable undoes the pod mode's prctl on this test process when the test ends.
func keepDumpable(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if err := unix.Prctl(unix.PR_SET_DUMPABLE, 1, 0, 0, 0); err != nil {
			t.Fatal(err)
		}
	})
}

// An issue pod's executor has no database or listener of its own and tools that cannot read its
// key; an executor that writes its own database has no use for the pod's flags. Each refusal
// holds whether the flag came from the command line or from --config.
func TestPodExecutorRefusesTheOtherModesFlags(t *testing.T) {
	keepDumpable(t)
	pod := []string{"executor", "--harness-address", "127.0.0.1:1", "--tool-user", "legion-test"}
	config := writeFile(t, "harness.yaml", "harness:\n  postgres_dsn_file: /run/dsn\n")
	for _, tc := range []struct {
		name string
		args []string
		says string
	}{
		{"a DSN file", append(pod, "--postgres-dsn-file", "/run/dsn"), "--postgres-dsn-file is refused with --harness-address"},
		{"a DSN file from --config", append(pod, "--config", config), "--postgres-dsn-file is refused with --harness-address"},
		{"a listener", append(pod, "--executor-listen", "127.0.0.1:2"), "--executor-listen is refused with --harness-address"},
		{"a token file", append(pod, "--executor-token-file", "/run/token"), "--executor-token-file is refused with --harness-address"},
		{"a URL", append(pod, "--executor-url", "http://127.0.0.1:2"), "--executor-url is refused with --harness-address"},
		{"an executor id", append(pod, "--executor-id", "host-a"), "--executor-id is refused with --harness-address"},
		{"no tool user", []string{"executor", "--harness-address", "127.0.0.1:1"}, "--tool-user is required with --harness-address"},
	} {
		code, stdout, stderr := harnessRun(t, tc.args...)
		if code != 1 || stdout != "" || !strings.Contains(stderr, tc.says) {
			t.Errorf("pod executor with %s: exit %d, stdout %q, stderr %q; want exit 1 saying %q", tc.name, code, stdout, stderr, tc.says)
		}
	}
	for _, flag := range podOnlyFlags {
		value := "/x"
		if flag == "generation" {
			value = "3"
		}
		code, _, stderr := harnessRun(t, "executor", "--"+flag, value, "--postgres-dsn-file", "/run/dsn")
		if want := "--" + flag + " is for an issue pod's executor"; code != 1 || !strings.Contains(stderr, want) {
			t.Errorf("executor --%s without --harness-address: exit %d, stderr %q; want exit 1 saying %q", flag, code, stderr, want)
		}
	}
}

// The pod's executor turns off its dumpable flag before it opens anything, so that no process of
// the pod's user reads its key through /proc.
func TestPodExecutorIsNotDumpable(t *testing.T) {
	keepDumpable(t)
	if code, _, stderr := harnessRun(t, "executor", "--harness-address", "127.0.0.1:1"); code != 1 || !strings.Contains(stderr, "--tool-user is required") {
		t.Fatalf("exit %d, stderr %q; want the tool user refusal", code, stderr)
	}
	dumpable, err := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0)
	if err != nil || dumpable != 0 {
		t.Fatalf("after the pod executor started, dumpable = %d, %v; want 0", dumpable, err)
	}
}

// The rig's control turns tool namespaces off through a field only test code sets. The shipped
// command tree and configuration give no way to do the same.
func TestPodExecutorShipsNoNamespaceSwitch(t *testing.T) {
	t.Parallel()
	var found []string
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		cmd.Flags().VisitAll(func(f *pflag.Flag) {
			if strings.Contains(f.Name, "namespaces") || strings.Contains(f.Name, "userns") || f.Name == "tool-namespace" {
				found = append(found, cmd.CommandPath()+" --"+f.Name)
			}
		})
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(newHarnessRoot(&bytes.Buffer{}, &bytes.Buffer{}))
	if len(found) != 0 {
		t.Fatalf("the command tree has namespace switches %v", found)
	}
	for _, key := range []string{"tool_namespaces", "enable_tool_namespaces", "namespaces_off"} {
		for _, body := range []string{"harness:\n  " + key + ": false\n", "harness:\n  executor:\n    " + key + ": false\n"} {
			if _, err := loadHarnessConfig(writeFile(t, "harness.yaml", body)); err == nil {
				t.Errorf("the configuration accepted %q", body)
			}
		}
	}
}

func TestPodEnrolmentDirectory(t *testing.T) {
	t.Parallel()
	mode := func(t *testing.T, dir string) fs.FileMode {
		t.Helper()
		info, err := os.Lstat(dir)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode()
	}
	t.Run("a missing directory is made 0700", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "enrolment")
		if err := prepareEnrolmentDir(dir); err != nil {
			t.Fatal(err)
		}
		if got := mode(t, dir); got != fs.ModeDir|0o700 {
			t.Fatalf("mode %s, want drwx------", got)
		}
	})
	t.Run("an open empty volume is narrowed to 0700", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "volume")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o777|fs.ModeSetgid); err != nil {
			t.Fatal(err)
		}
		if err := prepareEnrolmentDir(dir); err != nil {
			t.Fatal(err)
		}
		if got := mode(t, dir); got != fs.ModeDir|0o700 {
			t.Fatalf("mode %s, want drwx------", got)
		}
	})
	for _, held := range []string{"key.pem", enrolmentIDFile} {
		t.Run("an open directory that holds "+held+" is refused", func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "volume")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, held), []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			err := prepareEnrolmentDir(dir)
			if err == nil || !strings.Contains(err.Error(), "already holds "+held) {
				t.Fatalf("prepareEnrolmentDir = %v, want a refusal naming %s", err, held)
			}
			if got := mode(t, dir); got != fs.ModeDir|0o750 {
				t.Fatalf("a refused directory's mode changed to %s", got)
			}
		})
	}
	t.Run("a symlink is refused", func(t *testing.T) {
		target := t.TempDir()
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if err := prepareEnrolmentDir(link); err == nil || !strings.Contains(err.Error(), "is not a directory") {
			t.Fatalf("prepareEnrolmentDir(symlink) = %v, want a refusal", err)
		}
	})
	t.Run("a relative path is refused", func(t *testing.T) {
		if err := prepareEnrolmentDir("enrolment"); err == nil || !strings.Contains(err.Error(), "not an absolute path") {
			t.Fatalf("prepareEnrolmentDir(relative) = %v, want a refusal", err)
		}
	})
}

func TestPodKeyEnrolment(t *testing.T) {
	t.Parallel()
	agentSecrets, runs := fakeAgentSecrets(t, 0)
	dir := filepath.Join(t.TempDir(), "enrolment")
	if err := prepareEnrolmentDir(dir); err != nil {
		t.Fatal(err)
	}
	tokenFile := writeFile(t, "pod-token", "token-1\n")
	ctx := context.Background()
	e, err := openEnrolment(ctx, agentSecrets, dir, tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := fakeRuns(t, runs); len(got) != 1 || got[0] != "keygen "+dir {
		t.Fatalf("agent-secrets runs %q, want one keygen --out %s", got, dir)
	}
	if _, err := loadEnrolmentKey(dir); err != nil {
		t.Fatalf("the key keygen wrote does not load: %v", err)
	}
	enrol, pending, err := e.Pending()
	if err != nil || !pending || enrol.Thumbprint != "thumb-1" || enrol.PodToken != "token-1" {
		t.Fatalf("Pending = %+v, %v, %v; want thumb-1 and token-1", enrol, pending, err)
	}
	// The kubelet replaces the projected token; each hello sends the one on disk now.
	if err := os.WriteFile(tokenFile, []byte("token-2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if enrol, _, _ := e.Pending(); enrol.PodToken != "token-2" {
		t.Fatalf("Pending sent token %q after the token file changed, want token-2", enrol.PodToken)
	}
	if err := e.Enrolled("enrolment-1"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-e.enrolled:
	default:
		t.Fatal("Enrolled did not start the lease renewer")
	}
	if _, pending, _ := e.Pending(); pending {
		t.Fatal("an enrolled key still asks for an enrolment")
	}
	if err := e.Enrolled("enrolment-2"); err == nil {
		t.Fatal("a second, different enrolment ID was kept")
	}
	body, err := os.ReadFile(filepath.Join(dir, enrolmentIDFile))
	if err != nil || string(body) != "enrolment-1\n" {
		t.Fatalf("the enrolment file holds %q, %v; want enrolment-1", body, err)
	}
	names, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 {
		t.Fatalf("the enrolment directory holds %v, want key.pem and %s only", names, enrolmentIDFile)
	}

	// A container restart in the same pod finds both and needs no key and no relay.
	again, err := openEnrolment(ctx, agentSecrets, dir, tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	if id, ok := again.ID(); !ok || id != "enrolment-1" {
		t.Fatalf("after a restart the enrolment is %q, %v; want enrolment-1", id, ok)
	}
	if got := fakeRuns(t, runs); len(got) != 1 {
		t.Fatalf("a restart with a key and its enrolment ran agent-secrets again: %q", got)
	}

	// A key whose enrolment file is gone, and an enrolment whose key is gone, get a new key and
	// no stale enrolment.
	if err := os.Remove(filepath.Join(dir, enrolmentIDFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := openEnrolment(ctx, agentSecrets, dir, tokenFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "key.pem")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, enrolmentIDFile), []byte("stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh, err := openEnrolment(ctx, agentSecrets, dir, tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fresh.ID(); ok {
		t.Fatal("a new key kept the enrolment of the key it replaced")
	}
	if got := fakeRuns(t, runs); len(got) != 3 {
		t.Fatalf("agent-secrets runs %q, want a keygen for each missing half", got)
	}
}

func TestPodKeyRenewer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		exit int
		runs func(n int) bool
		want string
	}{
		{"a renewer that ends starts again", 1, func(n int) bool { return n >= 3 }, "three runs or more"},
		{"a refused renewer stops", renewRefusedExit, func(n int) bool { return n == 1 }, "exactly one run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			agentSecrets, runs := fakeAgentSecrets(t, tc.exit)
			dir, tokenFile := t.TempDir(), writeFile(t, "pod-token", "token-1\n")
			ctx, cancel := context.WithCancel(context.Background())
			enrolled := make(chan struct{})
			done := make(chan struct{})
			go func() {
				defer close(done)
				renewer{agentSecrets: agentSecrets, broker: "https://broker.test", dir: dir, tokenFile: tokenFile, delay: 20 * time.Millisecond, logger: slog.New(slog.DiscardHandler)}.run(ctx, enrolled)
			}()
			time.Sleep(100 * time.Millisecond)
			if got := fakeRuns(t, runs); len(got) != 0 {
				cancel()
				t.Fatalf("the renewer ran before the key was enrolled: %q", got)
			}
			close(enrolled)
			time.Sleep(500 * time.Millisecond)
			cancel()
			<-done
			got := fakeRuns(t, runs)
			if !tc.runs(len(got)) {
				t.Fatalf("renewer runs %q, want %s", got, tc.want)
			}
			if want := "renew renew --pod-token-file " + tokenFile + " key_dir=" + dir + " url=https://broker.test"; got[0] != want {
				t.Fatalf("renewer ran %q, want %q", got[0], want)
			}
		})
	}
}

func TestPodReadiness(t *testing.T) {
	t.Parallel()
	r := &readiness{}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	status := func(method, path string) int {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := status(http.MethodGet, "/readyz"); got != http.StatusServiceUnavailable {
		t.Fatalf("before the first registration /readyz = %d, want 503", got)
	}
	lost := make(chan struct{})
	r.registered(lost)
	if got := status(http.MethodGet, "/readyz"); got != http.StatusOK {
		t.Fatalf("after the registration /readyz = %d, want 200", got)
	}
	for _, path := range []string{"/", "/healthz", "/readyz/x"} {
		if got := status(http.MethodGet, path); got != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404: the listener serves /readyz alone", path, got)
		}
	}
	if got := status(http.MethodPost, "/readyz"); got != http.StatusNotFound {
		t.Fatalf("POST /readyz = %d, want 404", got)
	}
	close(lost)
	if got := status(http.MethodGet, "/readyz"); got != http.StatusServiceUnavailable {
		t.Fatalf("after the executor was lost /readyz = %d, want 503", got)
	}
}

// tlsStates completes a TLS 1.3 handshake over a pipe and answers both sides' states.
func tlsStates(t *testing.T) (client, server tls.ConnectionState) {
	t.Helper()
	serverTLS, clientTLS := podTestTLS(t)
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	c, s := tls.Client(a, clientTLS), tls.Server(b, serverTLS)
	done := make(chan error, 1)
	go func() { done <- s.Handshake() }()
	if err := c.Handshake(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return c.ConnectionState(), s.ConnectionState()
}

type skewedSigner struct{ fakeSigner }

func (skewedSigner) HarnessEnrollmentNonce([]byte) string { return strings.Repeat("A", 43) }

func TestPodProverSignsOnlyThroughTheSigner(t *testing.T) {
	t.Parallel()
	state, _ := tlsStates(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), podKeyPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := loadEnrolmentKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	enrolled := &keyEnrolment{dir: dir, id: "enrolment-1", enrolled: make(chan struct{})}
	nonce, err := tunnel.Nonce(state, "claim-a")
	if err != nil {
		t.Fatal(err)
	}
	target := "https://broker.test/v1/harness-enrollments/claim-a/" + nonce
	for _, tc := range []struct {
		name   string
		signer enrolmentSigner
		e      *keyEnrolment
		says   string
	}{
		{"a build without the signer", noSigner{}, enrolled, errNoSigner.Error()},
		{"a signer whose nonce is not the link's", skewedSigner{}, enrolled, "is not the link's"},
		{"a key with no enrolment", fakeSigner{}, &keyEnrolment{dir: dir, enrolled: make(chan struct{})}, "no enrolment"},
	} {
		p := &keyProver{signer: tc.signer, broker: "https://broker.test", key: key, enrolment: tc.e, now: time.Now}
		if proof, err := p.Prove(state, "claim-a", target); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: Prove = %q, %v; want a refusal saying %q", tc.name, proof, err, tc.says)
		}
	}
	p := &keyProver{signer: fakeSigner{}, broker: "https://broker.test", key: key, enrolment: enrolled, now: time.Now}
	proof, err := p.Prove(state, "claim-a", target)
	if err != nil || proof != "signed enrolment-1 "+target {
		t.Fatalf("Prove = %q, %v; want the signer's proof for %s", proof, err, target)
	}
}

// A pod's executor maps its tool user into each tool namespace, and binds no /readyz unless told
// to: the pod's launcher owns the pod's readiness. The host's config is the control: it leaves
// ToolUserNamespaces unset, so a host with a separate tool user keeps process-group cleanup.
func TestPodExecutorMapsItsToolUserIntoTheNamespaces(t *testing.T) {
	host := executor.Config{EnableToolNamespaces: true}
	if host.ToolUserNamespaces {
		t.Fatal("the host's config maps a tool user into its namespaces")
	}
	pod := host
	podExecutorConfig(&pod, "claim-a/3", false)
	if !pod.ToolUserNamespaces || !pod.EnableToolNamespaces || pod.URL != "tunnel://claim-a/3" {
		t.Fatalf("pod config = ToolUserNamespaces %v, EnableToolNamespaces %v, URL %q; want both on and the tunnel URL", pod.ToolUserNamespaces, pod.EnableToolNamespaces, pod.URL)
	}
	off := host
	podExecutorConfig(&off, "claim-a/3", true)
	if off.EnableToolNamespaces {
		t.Fatal("the test-only switch left the namespaces on")
	}
	cmd := &cobra.Command{Use: "executor"}
	var pf podFlags
	pf.register(cmd)
	if got := cmd.Flags().Lookup("readyz-listen").DefValue; got != "" {
		t.Fatalf("--readyz-listen defaults to %q; the pod's launcher owns its readiness, so the executor binds none by default", got)
	}
}
