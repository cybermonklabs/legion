//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const upgradePredecessorEnv = "LEGION_E2E_UPGRADE_PREDECESSOR"

type upgradeNative struct {
	binaries [2]string
	commits  [2]string
	tag      string
	version  string
	proxy    string
	ca       string
	direct   string
}

type upgradeDaemonBoot struct {
	PID     int    `json:"pid"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Image   string `json:"image"`
}

func upgradeNativeFromEnv(t *testing.T) *upgradeNative {
	t.Helper()
	path := os.Getenv(upgradePredecessorEnv)
	if path == "" {
		return nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the signed predecessor receipt: %v", err)
	}
	var predecessor struct {
		Tag         string `json:"tag"`
		Commit      string `json:"commit"`
		Version     string `json:"version"`
		WorkerImage string `json:"workerImage"`
	}
	if err := json.Unmarshal(body, &predecessor); err != nil {
		t.Fatalf("decode the signed predecessor receipt: %v", err)
	}
	if predecessor.Tag != "legion-"+predecessor.Version || predecessor.WorkerImage != os.Getenv("LEGION_E2E_IMAGE") {
		t.Fatal("the first worker image and version must match the signed predecessor")
	}
	source := roleProfileEnv(t, "LEGION_E2E_TESTED_SHA")
	if len(source) != 40 || len(predecessor.Commit) != 40 || predecessor.Commit == source {
		t.Fatalf("the predecessor and candidate must name distinct commits, got %q and %q", predecessor.Commit, source)
	}
	return &upgradeNative{
		binaries: [2]string{filepath.Join(filepath.Dir(path), "legiond"), roleProfileEnv(t, "LEGION_E2E_UPGRADE_CANDIDATE_DAEMON")},
		commits:  [2]string{predecessor.Commit, source}, tag: predecessor.Tag, version: predecessor.Version,
	}
}

func (r *upgradeRun) configureNativeGitHub(kubernetesURL string) {
	t := r.t
	t.Helper()
	directHosts := []string{"localhost", "127.0.0.0/8", r.host}
	for _, endpoint := range []string{kubernetesURL, r.broker.URL} {
		address, err := url.Parse(endpoint)
		if err != nil || address.Hostname() == "" {
			t.Fatal("the native proof needs a hostname for the Kind API and broker")
		}
		directHosts = append(directHosts, address.Hostname())
	}
	r.native.direct = strings.Join(directHosts, ",")
	target, err := url.Parse(r.github)
	if err != nil {
		t.Fatal(err)
	}
	origin := httputil.NewSingleHostReverseProxy(target)
	r.native.proxy, r.native.ca = loopbackGitHub(t, r.work, r.origin.head(r.origin.branch), func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.URL.Path == "/installation/repositories":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "repositories": []map[string]string{{"full_name": upgradeRepository.String()}}})
		case strings.HasPrefix(req.URL.Path, "/repos/"+upgradeRepository.String()):
			origin.ServeHTTP(w, req)
		default:
			return false
		}
		return true
	})
}

func upgradeGitHubTokenCommand(role string) string {
	released := fmt.Sprintf(`{"installations":{"legion-e2e":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`,
		role, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	return `printf '%s\n' ` + shellQuote(released)
}

func (r *upgradeRun) bootNative(s *upgradeStep, path, dir, image string) {
	t := r.t
	index := r.boots - 1
	native := r.native
	if index == 0 {
		if err := r.streamSocket.Close(); err != nil {
			s.fail("release the reserved worker stream port %d for legiond: %v", r.streamPort, err)
		}
	}
	process := exec.Command(native.binaries[index], "start", "--config", path)
	process.Dir = r.work
	environ := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "SSL_CERT_FILE", "LEGION_LISTEN_FD":
			return true
		}
		return false
	})
	process.Env = sharedScratchBroker().withDaemonIdentity(append(environ,
		"LEGION_LISTEN_FD=3", "HTTPS_PROXY="+native.proxy, "HTTP_PROXY="+native.proxy,
		"NO_PROXY="+native.direct, "SSL_CERT_FILE="+native.ca))
	process.ExtraFiles = []*os.File{r.apiSocket}
	log := evidenceFile(t, filepath.Join(dir, "daemon.log"))
	process.Stdout, process.Stderr = log, log
	if err := process.Start(); err != nil {
		s.fail("start the daemon at commit %s: %v", native.commits[index], err)
	}
	exited := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- process.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		select {
		case <-exited:
		default:
			_ = process.Process.Kill()
			<-exited
		}
	})
	transport := &http.Transport{}
	r.d = &daemon{t: t, cfg: r.cfg, base: "http://127.0.0.1:" + strconv.Itoa(r.apiPort), transport: transport,
		client: &http.Client{Transport: transport}, cancel: func() { _ = process.Process.Signal(syscall.SIGTERM) }, done: done}
	t.Cleanup(r.d.stop)
	s.await(3*time.Minute, "the independently started daemon to serve healthz", func() (bool, string) {
		select {
		case <-exited:
			s.fail("daemon PID %d exited before serving; see %s/daemon.log", process.Process.Pid, dir)
		default:
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.d.base+"/healthz", nil)
		if err != nil {
			return false, err.Error()
		}
		response, err := r.d.client.Do(request)
		if err != nil {
			return false, err.Error()
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK, response.Status
	})
	// Run version through the executable of the process that actually answered healthz.
	binary := fmt.Sprintf("/proc/%d/exe", process.Process.Pid)
	out, err := exec.CommandContext(t.Context(), binary, "version").CombinedOutput()
	first, _, _ := strings.Cut(string(out), "\n")
	words := strings.Fields(first)
	if err != nil || len(words) != 4 || words[0] != "legiond" || words[2] != "commit" || words[3] != native.commits[index] {
		s.fail("daemon PID %d does not report commit %s: %q, error %v", process.Process.Pid, native.commits[index], first, err)
	}
	if index == 0 && words[1] != native.version {
		s.fail("predecessor daemon PID %d reports version %s, want %s from %s", process.Process.Pid, words[1], native.version, native.tag)
	}
	if index == 1 && words[1] == r.report.DaemonBoots[0].Version {
		s.fail("both daemons report version %s", words[1])
	}
	r.report.DaemonBoots = append(r.report.DaemonBoots, upgradeDaemonBoot{PID: process.Process.Pid, Version: words[1], Commit: words[3], Image: image})
	s.note("daemon PID %d reports %s commit %s and serves the worker image %s", process.Process.Pid, words[1], words[3], image)
}
