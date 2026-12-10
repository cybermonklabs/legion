//go:build linux

package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
)

const runtimeDriverLabel = "//packages/envoy/infra/writerhold/holdnative/holddriver:holddriver_test"

type natsRelease struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

func TestRuntimeExclusion(t *testing.T) {
	pgDSN := ""
	for _, key := range []string{"BROKER_TEST_DATABASE_URL", "LEGION_TEST_PG_DSN", "DATABASE_URL"} {
		if pgDSN = strings.TrimSpace(os.Getenv(key)); pgDSN != "" {
			break
		}
	}
	if pgDSN == "" {
		t.Fatalf("runtime exclusion requires BROKER_TEST_DATABASE_URL (or LEGION_TEST_PG_DSN / DATABASE_URL)")
	}
	if os.Getenv("HOLDDRIVER_CIPHERD") == "" || os.Getenv("HOLDDRIVER_OIDC_ISSUER") == "" {
		t.Fatalf("HOLDDRIVER_CIPHERD and HOLDDRIVER_OIDC_ISSUER must name declared Bazel runfiles")
	}
	cipherd := testcheckout.Runfile(os.Getenv("HOLDDRIVER_CIPHERD"))
	issuer := testcheckout.Runfile(os.Getenv("HOLDDRIVER_OIDC_ISSUER"))
	for name, path := range map[string]string{"cipherd": cipherd, "dev-oidc-issuer": issuer} {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("%s is missing or not an executable regular file: %q (%v)", name, path, err)
		}
		digest, err := fileSHA256(path)
		if err != nil {
			t.Fatalf("hash %s: %v", name, err)
		}
		t.Logf("candidate binary=%s path=%s sha256=%s", name, path, digest)
	}
	driverPath, driverDigest, revision := driverIdentity()
	if driverPath == "" || driverDigest == "" {
		t.Fatalf("the driver executable and its SHA-256 are required: path=%q sha256=%q", driverPath, driverDigest)
	}
	if candidate := strings.TrimSpace(os.Getenv("GITHUB_SHA")); candidate != "" {
		revision = candidate
	}
	t.Logf("candidate_revision=%s driver_label=%s driver_path=%s driver_sha256=%s", revision, runtimeDriverLabel, driverPath, driverDigest)

	raw, err := os.ReadFile("testdata/nats-server-releases.json")
	if err != nil {
		t.Fatalf("read declared nats-server release data: %v", err)
	}
	var releases map[string]map[string]natsRelease
	if err := json.Unmarshal(raw, &releases); err != nil {
		t.Fatalf("decode nats-server releases: %v", err)
	}
	cases := []string{
		"existing-client", "new-client", "reconnect", "new-ordinary-credential",
		"operator-auth-only", "queued-work", "server-originated-write", "unknown-row",
		"unenforcing-replica", "incomplete-restart", "unsupported-topology", "release", "abort",
	}
	runners := caseTable()
	if len(runners) != 13 {
		t.Fatalf("runtime case table has %d cases, want 13", len(runners))
	}
	for _, deployment := range []struct{ version, source string }{
		{"2.15.3", "clustered hub: packages/envoy/infra/gcp/clusteredhub.go"},
		{"2.15.1", "VM hub: packages/envoy/infra/gcp/natshub.go"},
	} {
		platform := runtime.GOOS + "-" + runtime.GOARCH
		server := downloadNATSServer(t, deployment.version, platform, releases[deployment.version][platform])
		digest, err := fileSHA256(server)
		if err != nil {
			t.Fatalf("hash nats-server %s: %v", deployment.version, err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		version, err := exec.CommandContext(ctx, server, "-v").CombinedOutput()
		cancel()
		if err != nil || strings.TrimSpace(string(version)) != "nats-server: v"+deployment.version {
			t.Fatalf("nats-server version: got %q (%v), want v%s", version, err, deployment.version)
		}
		t.Logf("server_binary_version=%s server_binary_sha256=%s deployment_source=%s", strings.TrimSpace(string(version)), digest, deployment.source)
		executed := 0
		for _, name := range cases {
			t.Run(deployment.version+"/"+name, func(t *testing.T) {
				runner, ok := runners[name]
				if !ok {
					t.Fatalf("missing runtime case %q", name)
				}
				cfg := driverConfig{caseName: name, natsBin: server, natsVersion: deployment.version,
					brokerBin: cipherd, issuerBin: issuer, workDir: t.TempDir(), pgDSN: pgDSN, timeout: 4 * time.Minute}
				report := caseReport{Case: name, Version: deployment.version, Status: statusUnknown,
					DriverPath: driverPath, DriverSHA256: driverDigest, DriverRevision: revision, Evidence: map[string]any{}}
				ctx, cancel := context.WithTimeout(t.Context(), cfg.timeout)
				defer cancel()
				runner(ctx, cfg, &report)
				executed++
				raw, err := json.Marshal(report)
				if err != nil {
					t.Fatalf("marshal caseReport: %v", err)
				}
				t.Logf("candidate_revision=%s driver_label=%s driver_sha256=%s server_version=%s server_sha256=%s deployment_source=%s server_membership=%+v auth_replica_membership=%+v", revision, runtimeDriverLabel, driverDigest, deployment.version, digest, deployment.source, report.Servers, report.AuthReplicas)
				t.Logf("caseReport=%s", raw)
				if report.Status != statusPass {
					t.Fatalf("runtime case %s/%s status=%s assertion=%s step=%s detail=%s", deployment.version, name, report.Status, report.Assertion, report.Step, report.Detail)
				}
			})
		}
		if executed != 13 {
			t.Fatalf("nats-server %s executed %d cases, want 13", deployment.version, executed)
		}
	}
}

// downloadNATSServer verifies the whole tarball before opening it as an archive.
// Only the single expected regular executable is extracted; archive paths are never used as output paths.
func downloadNATSServer(t *testing.T, version, platform string, release natsRelease) string {
	t.Helper()
	base := "nats-server-v" + version + "-" + platform
	wantURL := "https://github.com/nats-io/nats-server/releases/download/v" + version + "/" + base + ".tar.gz"
	checksum, err := hex.DecodeString(release.SHA256)
	if release.URL != wantURL || err != nil || len(checksum) != sha256.Size {
		t.Fatalf("missing or invalid pinned release/checksum for %s/%s: url=%q sha256=%q", version, platform, release.URL, release.SHA256)
	}
	dir := t.TempDir()
	archive, err := os.Create(filepath.Join(dir, "release.tar.gz"))
	if err != nil {
		t.Fatalf("create release download: %v", err)
	}
	defer archive.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, release.URL, nil)
	if err != nil {
		t.Fatalf("create release request: %v", err)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("download nats-server %s: %v", version, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("download nats-server %s: HTTP %s", version, response.Status)
	}
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(archive, hash), response.Body); err != nil {
		t.Fatalf("download nats-server %s tarball: %v", version, err)
	}
	got := fmt.Sprintf("%x", hash.Sum(nil))
	if got != release.SHA256 {
		t.Fatalf("nats-server %s tarball SHA-256=%s, want %s; refusing extraction", version, got, release.SHA256)
	}
	t.Logf("verified_release_url=%s tarball_sha256=%s", release.URL, got)
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		t.Fatalf("rewind verified release: %v", err)
	}
	compressed, err := gzip.NewReader(archive)
	if err != nil {
		t.Fatalf("open verified gzip: %v", err)
	}
	defer compressed.Close()
	members := tar.NewReader(compressed)
	for {
		header, err := members.Next()
		if err == io.EOF {
			t.Fatalf("verified nats-server %s archive has no %s/nats-server", version, base)
		}
		if err != nil {
			t.Fatalf("read verified tarball: %v", err)
		}
		if header.Name != base+"/nats-server" {
			continue
		}
		if header.Typeflag != tar.TypeReg || header.Size <= 0 {
			t.Fatalf("nats-server archive member is not a nonempty regular file: %+v", header)
		}
		path := filepath.Join(dir, "nats-server")
		binary, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
		if err != nil {
			t.Fatalf("create nats-server executable: %v", err)
		}
		_, copyErr := io.Copy(binary, members)
		closeErr := binary.Close()
		if copyErr != nil || closeErr != nil {
			t.Fatalf("extract nats-server: copy=%v close=%v", copyErr, closeErr)
		}
		return path
	}
}
