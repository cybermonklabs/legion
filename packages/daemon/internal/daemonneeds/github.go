package daemonneeds

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Repository is the one repository on the stand-in of GitHub, which Dispatch names for every issue. It holds one
// commit, on its default branch main.
const Repository = "example/widgets"

const gitHubAPI = "api.github.com"

var appIDs = map[string]int{"implement": 1, "review": 2}

func (n *Needs) startGitHub() error {
	git, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	root := filepath.Join(n.dir, "github")
	head, err := makeRepository(git, filepath.Join(root, Repository))
	if err != nil {
		return err
	}
	certificate, trusted, err := gitHubCertificate()
	if err != nil {
		return err
	}
	if err := os.WriteFile(n.authority(), trusted, 0o644); err != nil {
		return err
	}
	for app := range appIDs {
		owner, _, _ := strings.Cut(Repository, "/")
		release, err := json.Marshal(map[string]any{"installations": map[string]any{owner: map[string]any{
			"installation_id": appIDs[app], "token": tokenOf(app), "expires_at": time.Now().Add(lifetime).UTC().Format(time.RFC3339)}}})
		if err != nil {
			return err
		}
		if err := os.WriteFile(n.release(app), append(release, '\n'), 0o600); err != nil {
			return err
		}
	}
	routes := http.NewServeMux()
	routes.Handle("/"+Repository+"/", &cgi.Handler{Path: git, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}, Stderr: io.Discard})
	repository := map[string]any{"id": 1, "full_name": Repository, "default_branch": "main"}
	routes.HandleFunc("GET /repos/"+Repository, func(w http.ResponseWriter, _ *http.Request) { answer(w, http.StatusOK, repository) })
	routes.HandleFunc("GET /repos/"+Repository+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": head, "type": "commit"}})
	})
	routes.HandleFunc("GET /repos/"+Repository+"/git/trees/"+head, func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, map[string]any{"sha": head, "tree": []any{}, "truncated": false})
	})
	routes.HandleFunc("GET /repos/"+Repository+"/contents/", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	})
	routes.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, map[string]any{"total_count": 1, "repositories": []any{repository}})
	})
	routes.HandleFunc("GET /apps/{slug}", func(w http.ResponseWriter, r *http.Request) {
		slug := r.PathValue("slug")
		answer(w, http.StatusOK, map[string]any{"id": appIDs[strings.TrimPrefix(slug, slugOf(""))], "slug": slug})
	})
	routes.HandleFunc("GET /users/{login}", func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusOK, map[string]any{"id": 1, "login": r.PathValue("login"), "type": "Bot"})
	})
	routes.HandleFunc("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		_, app, _ := strings.Cut(r.Header.Get("Authorization"), tokenOf(""))
		answer(w, http.StatusOK, map[string]any{"data": map[string]any{"viewer": map[string]string{"login": slugOf(app) + "[bot]"}}})
	})
	routes.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		slog.Warn("no route of the stand-in of GitHub", "method", r.Method, "path", r.URL.Path)
		answer(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	})
	n.git = httptest.NewUnstartedServer(routes)
	n.git.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}}
	n.git.StartTLS()
	n.stops = append(n.stops, n.git.Close)
	n.proxy = httptest.NewServer(http.HandlerFunc(n.relay))
	n.stops = append(n.stops, n.proxy.Close)
	return nil
}

func (n *Needs) authority() string { return filepath.Join(n.dir, "github-ca.pem") }

func (n *Needs) release(app string) string { return filepath.Join(n.dir, app+"-release.json") }

func slugOf(app string) string { return "legion-" + app }

func tokenOf(app string) string { return "ghs_" + app }

func (n *Needs) relay(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect || r.Host != gitHubAPI+":443" {
		slog.Warn("no host of the stand-in's proxy", "method", r.Method, "host", r.Host)
		http.Error(w, "the stand-in's proxy leads to "+gitHubAPI+" alone", http.StatusBadGateway)
		return
	}
	upstream, err := net.Dial("tcp", n.git.Listener.Addr().String())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	downstream, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer downstream.Close()
	if _, err := io.WriteString(downstream, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(upstream, buffered)
		_ = upstream.Close()
	}()
	_, _ = io.Copy(downstream, upstream)
}

func makeRepository(git, path string) (head string, err error) {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return "", err
	}
	run := func(args ...string) string {
		if err != nil {
			return ""
		}
		command := exec.Command(git, append([]string{"--git-dir=" + path}, args...)...)
		command.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_AUTHOR_NAME=daemonneeds", "GIT_AUTHOR_EMAIL=daemonneeds@example.test",
			"GIT_COMMITTER_NAME=daemonneeds", "GIT_COMMITTER_EMAIL=daemonneeds@example.test"}
		said, failed := command.CombinedOutput()
		if failed != nil {
			err = fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), failed, said)
		}
		return strings.TrimSpace(string(said))
	}
	run("init", "--quiet", "--bare", "--initial-branch=main")
	head = run("commit-tree", "-m", "The first commit", run("mktree"))
	run("update-ref", "refs/heads/main", head)
	return head, err
}

func gitHubCertificate() (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{gitHubAPI}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(lifetime), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}
