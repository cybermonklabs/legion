//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"gopkg.in/yaml.v3"
)

const runtimeDriverLabel = "//packages/envoy/infra/writerhold/holdnative/holddriver:holddriver_test"

type natsRelease struct {
	URL          string `json:"url"`
	SHA256       string `json:"sha256"`
	BinarySHA256 string `json:"binary_sha256"`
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
	imageFile := strings.TrimSpace(os.Getenv("HOLDDRIVER_CI_IMAGES"))
	if imageFile == "" {
		t.Fatalf("HOLDDRIVER_CI_IMAGES must name the declared .github/ci-images.yaml runfile")
	}
	raw, err = os.ReadFile(testcheckout.Runfile(imageFile))
	if err != nil {
		t.Fatalf("read declared CI image pins: %v", err)
	}
	var pins struct {
		Images []struct {
			Upstream string `yaml:"upstream"`
			Tag      string `yaml:"tag"`
			Digest   string `yaml:"digest"`
		} `yaml:"images"`
	}
	if err := yaml.Unmarshal(raw, &pins); err != nil {
		t.Fatalf("decode CI image pins: %v", err)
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
	for _, deployment := range []struct{ version, env, source string }{
		{"2.15.3", "HOLDDRIVER_NATS_2_15_3", "clustered hub / testnats.HubImage"},
		{"2.15.1", "HOLDDRIVER_NATS_2_15_1", "VM hub / testnats.VMHubImage"},
	} {
		source := ""
		prefix := "docker.io/library/nats:" + deployment.version + "-alpine@"
		for _, image := range pins.Images {
			if strings.HasPrefix(image.Upstream, prefix) && strings.TrimPrefix(image.Upstream, prefix) == image.Digest && image.Digest != "" {
				source = ".github/ci-images.yaml: " + deployment.source + " upstream=" + image.Upstream + " tag=" + image.Tag + " digest=" + image.Digest
				break
			}
		}
		if source == "" {
			t.Fatalf(".github/ci-images.yaml has no pinned deployment image for %s", deployment.version)
		}
		platform := runtime.GOOS + "-" + runtime.GOARCH
		server, digest := declaredNATSServer(t, deployment.version, platform, deployment.env, releases[deployment.version][platform])
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		version, err := exec.CommandContext(ctx, server, "-v").CombinedOutput()
		cancel()
		if err != nil || strings.TrimSpace(string(version)) != "nats-server: v"+deployment.version {
			t.Fatalf("nats-server version: got %q (%v), want v%s", version, err, deployment.version)
		}
		t.Logf("server_binary_version=%s server_binary_sha256=%s deployment_source=%s", strings.TrimSpace(string(version)), digest, source)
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
				t.Logf("candidate_revision=%s driver_label=%s driver_sha256=%s server_version=%s server_sha256=%s deployment_source=%s server_membership=%+v auth_replica_membership=%+v", revision, runtimeDriverLabel, driverDigest, deployment.version, digest, source, report.Servers, report.AuthReplicas)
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

// declaredNATSServer verifies the extracted binary Bazel supplies; it downloads nothing.
// rlocationpath already includes the external repository, so it is joined directly to the
// runfiles root, never to TEST_WORKSPACE.
func declaredNATSServer(t *testing.T, version, platform, env string, release natsRelease) (string, string) {
	t.Helper()
	base := "nats-server-v" + version + "-" + platform
	wantURL := "https://github.com/nats-io/nats-server/releases/download/v" + version + "/" + base + ".tar.gz"
	for name, digest := range map[string]string{"tarball": release.SHA256, "binary": release.BinarySHA256} {
		checksum, err := hex.DecodeString(digest)
		if release.URL != wantURL || err != nil || len(checksum) != sha256.Size {
			t.Fatalf("missing or invalid pinned %s release/checksum for %s/%s: url=%q sha256=%q", name, version, platform, release.URL, digest)
		}
	}
	rloc := strings.TrimSpace(os.Getenv(env))
	if rloc == "" {
		t.Fatalf("%s must name the declared nats-server %s runfile", env, version)
	}
	path := ""
	if filepath.IsAbs(rloc) {
		path = rloc
	} else {
		for _, root := range []string{os.Getenv("TEST_SRCDIR"), os.Getenv("RUNFILES_DIR")} {
			if root == "" {
				continue
			}
			candidate := filepath.Join(root, rloc)
			if _, err := os.Stat(candidate); err == nil {
				path = candidate
				break
			}
		}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("%s is missing or not an executable regular file: %q (%v)", env, rloc, err)
	}
	digest, err := fileSHA256(path)
	if err != nil {
		t.Fatalf("hash nats-server %s: %v", version, err)
	}
	if !binaryMatchesPin(digest, release.BinarySHA256) {
		t.Fatalf("nats-server %s binary SHA-256=%s, want sha256:%s", version, digest, release.BinarySHA256)
	}
	t.Logf("declared_release_url=%s tarball_sha256=%s verified_binary_sha256=%s", release.URL, release.SHA256, digest)
	return path, digest
}

// binaryMatchesPin reports whether digest, a binary's SHA-256 as fileSHA256 spells it
// ("sha256:<hex>"), is pin, the bare hex testdata/nats-server-releases.json pins as a release's
// binary_sha256.
func binaryMatchesPin(digest, pin string) bool {
	return digest == "sha256:"+pin
}

// declaredNATSServer's digest check passes a binary whose bytes its pin names and fails one whose
// bytes it does not, with the digest fileSHA256 reads from the file. It fails when the two
// spellings are compared as they are, which fails every pinned binary, or when a pin of other bytes
// passes.
func TestTheBinaryPinMatchesOnlyItsOwnBytes(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "nats-server")
	if err := os.WriteFile(path, []byte("nats-server"), 0o600); err != nil {
		t.Fatal(err)
	}
	digest, err := fileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	own, other := sha256.Sum256([]byte("nats-server")), sha256.Sum256([]byte("another nats-server"))
	if !binaryMatchesPin(digest, hex.EncodeToString(own[:])) {
		t.Fatalf("%s does not match %x, the pin of its own bytes", digest, own)
	}
	if binaryMatchesPin(digest, hex.EncodeToString(other[:])) {
		t.Fatalf("%s matches %x, the pin of other bytes", digest, other)
	}
}
