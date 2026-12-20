// The worker image runs this probe with its real kubectl and temporary fake credentials.
package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	root, err := os.MkdirTemp("", "kubectl-image-check-")
	must(err)
	defer os.RemoveAll(root)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	must(err)
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	must(err)
	certificate := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	cert := filepath.Join(root, "ca.crt")
	must(os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	type server struct {
		*httptest.Server
		mu       sync.Mutex
		requests []string
	}
	newServer := func() *server {
		s := &server{}
		s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			s.requests = append(s.requests, r.Header.Get("Authorization"))
			s.mu.Unlock()
			_, _ = w.Write([]byte("{}"))
		}))
		s.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}}
		s.StartTLS()
		return s
	}
	pod, target := newServer(), newServer()
	defer pod.Close()
	defer target.Close()
	sa := filepath.Join(root, "sa")
	must(os.Mkdir(sa, 0700))
	must(os.WriteFile(filepath.Join(sa, "token"), []byte("FAKE-POD-TOKEN"), 0600))
	must(os.WriteFile(filepath.Join(sa, "ca.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	fallback := filepath.Join(root, "fallback")
	config := func(url, auth string) string {
		return fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: test\n  cluster:\n    server: %s\n    certificate-authority: %s\nusers:\n- name: test\n  user:\n    %s\ncontexts:\n- name: test\n  context:\n    cluster: test\n    user: test\ncurrent-context: test\n", url, cert, auth)
	}
	must(os.WriteFile(fallback, []byte(config(pod.URL, "tokenFile: "+filepath.Join(sa, "token"))), 0600))
	const script = `. /opt/legion/lib/kubectl-incluster/fallback.sh; legion_kubectl_incluster "$1" "$2" "${@:3}" || :; shift 2; exec /usr/local/bin/kubectl "$@"`
	run := func(home, path string, args ...string) (string, error) {
		argv := append([]string{"-c", script, "image-check", sa, fallback}, args...)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/bin/bash", argv...)
		cmd.Env = []string{"PATH=" + path, "HOME=" + home, "KUBERNETES_SERVICE_HOST=127.0.0.1", "KUBERNETES_SERVICE_PORT=443", "NO_PROXY=*"}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	path := "/opt/legion/bin:/usr/local/bin:/usr/bin:/bin"
	newHome := func(name string) string {
		home := filepath.Join(root, name)
		must(os.Mkdir(home, 0700))
		return home
	}
	check := func(name string, prepare func(string), args []string, wantPod, wantTarget string) {
		home := newHome(name)
		if prepare != nil {
			prepare(home)
		}
		pod.mu.Lock()
		pod.requests = nil
		pod.mu.Unlock()
		target.mu.Lock()
		target.requests = nil
		target.mu.Unlock()
		out, err := run(home, path, args...)
		pod.mu.Lock()
		p := append([]string(nil), pod.requests...)
		pod.mu.Unlock()
		target.mu.Lock()
		t := append([]string(nil), target.requests...)
		target.mu.Unlock()
		match := func(got []string, want string) bool {
			if want == "none" {
				return len(got) == 0
			}
			return len(got) == 1 && got[0] == want
		}
		if err != nil || !match(p, wantPod) || !match(t, wantTarget) {
			panic(fmt.Sprintf("%s: %v output=%q pod=%q target=%q", name, err, out, p, t))
		}
		fmt.Printf("kubectl TLS control: %s: pod=%q target=%q\n", name, p, t)
	}
	raw := []string{"--request-timeout=5s", "get", "--raw", "/version"}
	check("timeout", nil, raw, "Bearer FAKE-POD-TOKEN", "none")
	file := filepath.Join(root, "object.json")
	must(os.WriteFile(file, []byte("{}"), 0600))
	check("create-file", nil, []string{"--request-timeout=5s", "create", "-f", file, "--raw", "/version"}, "Bearer FAKE-POD-TOKEN", "none")
	check("explicit-token", nil, append([]string{"--server=" + target.URL, "--certificate-authority=" + cert, "--token=EXPLICIT-FAKE-TOKEN"}, raw...), "none", "Bearer EXPLICIT-FAKE-TOKEN")
	// With no credentials and a non-interactive terminal kubectl may refuse with EOF before
	// sending anything. If it sends a request, it must have no authorization header.
	homeServerOnly := newHome("explicit-server")
	pod.mu.Lock()
	pod.requests = nil
	pod.mu.Unlock()
	target.mu.Lock()
	target.requests = nil
	target.mu.Unlock()
	out, err := run(homeServerOnly, path, append([]string{"--server=" + target.URL, "--certificate-authority=" + cert}, raw...)...)
	pod.mu.Lock()
	p := append([]string(nil), pod.requests...)
	pod.mu.Unlock()
	target.mu.Lock()
	requests := append([]string(nil), target.requests...)
	target.mu.Unlock()
	if len(p) != 0 || (err != nil && (!strings.Contains(out, "EOF") || len(requests) != 0)) || (err == nil && (len(requests) != 1 || requests[0] != "")) {
		panic(fmt.Sprintf("explicit-server: %v output=%q pod=%q target=%q", err, out, p, requests))
	}
	fmt.Printf("kubectl TLS control: explicit-server: no pod credential (error=%v)\n", err)
	check("kuberc", func(home string) {
		dir := filepath.Join(home, ".kube")
		must(os.Mkdir(dir, 0700))
		data := fmt.Sprintf("apiVersion: kubectl.config.k8s.io/v1beta1\nkind: Preference\ndefaults:\n- command: get\n  options:\n  - name: server\n    default: %s\n  - name: certificate-authority\n    default: %s\n  - name: token\n    default: EXPLICIT-FAKE-TOKEN\n", target.URL, cert)
		must(os.WriteFile(filepath.Join(dir, "kuberc"), []byte(data), 0600))
	}, raw, "none", "Bearer EXPLICIT-FAKE-TOKEN")
	check("home-config", func(home string) {
		dir := filepath.Join(home, ".kube")
		must(os.Mkdir(dir, 0700))
		must(os.WriteFile(filepath.Join(dir, "config"), []byte(config(target.URL, "token: EXPLICIT-FAKE-TOKEN")), 0600))
	}, raw, "none", "Bearer EXPLICIT-FAKE-TOKEN")
	home := newHome("config-write")
	before, err := os.ReadFile(fallback)
	must(err)
	out, err = run(home, path, "--request-timeout=5s", "config", "set-cluster", "other", "--server=https://example.invalid")
	if err != nil {
		panic(fmt.Sprintf("config write: %v %s", err, out))
	}
	_, err = os.Stat(filepath.Join(home, ".kube", "config"))
	must(err)
	after, err := os.ReadFile(fallback)
	must(err)
	if string(after) != string(before) {
		panic("config write changed fallback")
	}
	fmt.Println("kubectl config control: wrote HOME config, left fallback untouched")
	plugins := filepath.Join(root, "plugins")
	must(os.Mkdir(plugins, 0700))
	stub := filepath.Join(root, "plugin-stub")
	must(os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s\\n' \"${KUBECONFIG-UNSET}\"\n"), 0600))
	for _, name := range []string{"kubectl-sample", "kubectl-create-sample"} {
		must(exec.Command("install", "-m", "0755", stub, filepath.Join(plugins, name)).Run())
	}
	pluginHome := newHome("plugin-home")
	for _, args := range [][]string{{"sample", "--request-timeout=5s"}, {"create", "sample", "--request-timeout=5s"}} {
		out, err := run(pluginHome, plugins+":"+path, args...)
		if err != nil || out != "UNSET\n" {
			panic(fmt.Sprintf("plugin %q: %v %q", args, err, out))
		}
		fmt.Printf("kubectl plugin control: %q: fallback unset\n", args)
	}
}
