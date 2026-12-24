//go:build intake_image

package envoy_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func rootRunfile(t *testing.T, name string) string {
	t.Helper()
	root, path := os.Getenv("TEST_SRCDIR"), os.Getenv(name)
	if root == "" || path == "" {
		t.Fatalf("Bazel must supply TEST_SRCDIR and %s", name)
	}
	return filepath.Join(root, filepath.FromSlash(path))
}

func TestIntakeImageStartsAndServesReadiness(t *testing.T) {
	tmp := t.TempDir()
	archive := rootRunfile(t, "INTAKE_IMAGE_ARCHIVE")
	member := func(name string) []byte {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "tar", "-xOf", archive, "--", name).Output()
		if err != nil {
			t.Fatalf("read image member %s: %v", name, err)
		}
		return out
	}
	var manifest []struct{ Config string }
	if err := json.Unmarshal(member("manifest.json"), &manifest); err != nil || len(manifest) != 1 || manifest[0].Config == "" {
		t.Fatalf("read the single image manifest: %v", err)
	}
	var image struct {
		Architecture string
		Config       struct {
			User, WorkingDir     string
			Entrypoint, Env, Cmd []string
		}
	}
	if err := json.Unmarshal(member(manifest[0].Config), &image); err != nil {
		t.Fatalf("read image config: %v", err)
	}
	if !slices.Equal(image.Config.Entrypoint, []string{"/usr/local/bin/envoy-intake-receiver"}) || image.Config.User != "10001:10001" || image.Architecture != "amd64" {
		t.Fatalf("unexpected image entrypoint, user or architecture: %v %q %q", image.Config.Entrypoint, image.Config.User, image.Architecture)
	}
	file, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	flat := filepath.Join(tmp, "root.tar")
	export := exec.CommandContext(t.Context(), rootRunfile(t, "INTAKE_CRANE"), "export", "-", flat)
	export.Stdin = file
	if out, err := export.CombinedOutput(); err != nil {
		t.Fatalf("flatten the declared image: %v\n%s", err, out)
	}
	rootfs := filepath.Join(tmp, "root")
	if err := os.Mkdir(rootfs, 0700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "tar", "--extract", "--file", flat, "--directory", rootfs, "--no-same-owner", "--no-same-permissions").CombinedOutput(); err != nil {
		t.Fatalf("unpack the declared root: %v\n%s", err, out)
	}

	natsURL := os.Getenv("LEGION_TEST_NATS_URLS")
	if natsURL == "" || strings.Contains(natsURL, ",") {
		t.Fatalf("expected one declared JetStream service, got %q", natsURL)
	}
	conn, err := nats.Connect(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	intaketest.MakeStores(t, conn)
	args := []string{"--die-with-parent", "--unshare-user", "--unshare-pid", "--uid", "10001", "--gid", "10001", "--ro-bind", rootfs, "/", "--dev", "/dev", "--tmpfs", "/tmp", "--clearenv"}
	for _, setting := range image.Config.Env {
		key, value, ok := strings.Cut(setting, "=")
		if !ok || key == "" {
			t.Fatalf("invalid image environment key: %q", key)
		}
		args = append(args, "--setenv", key, value)
	}
	if cwd := image.Config.WorkingDir; cwd != "" {
		args = append(args, "--chdir", cwd)
	}
	runner := rootRunfile(t, "INTAKE_BWRAP")
	helpArgs := append(slices.Clone(args), "--", image.Config.Entrypoint[0], "--help")
	if out, err := exec.CommandContext(t.Context(), runner, helpArgs...).CombinedOutput(); err != nil || !bytes.Contains(out, []byte("usage: envoy-intake-receiver")) {
		t.Fatalf("unconfigured image --help: %v\n%s", err, out)
	}
	args = append(args,
		"--setenv", "ENVOY_GITHUB_WEBHOOK_SECRET", intaketest.GitHubSecret,
		"--setenv", "ENVOY_SLACK_SIGNING_SECRET", intaketest.SlackSecret,
		"--setenv", "NATS_URLS", natsURL,
		"--setenv", "ENVOY_INTAKE_LISTEN", "127.0.0.1:8080",
		"--setenv", "ENVOY_INTAKE_METRICS_LISTEN", "127.0.0.1:9090", "--")
	args = append(args, image.Config.Entrypoint...)
	args = append(args, image.Config.Cmd...)
	process := cmdtest.Start(t, "receiver image entrypoint", exec.CommandContext(t.Context(), runner, args...))
	client := &http.Client{Timeout: time.Second}
	testwait.Until(t, "the declared receiver image reports healthy readiness", func() (string, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("the receiver exited before readiness:\n%s", process.Output.String())
		default:
		}
		response, err := client.Get("http://127.0.0.1:8080/readyz")
		if err != nil {
			return "", false
		}
		defer response.Body.Close()
		var health listenerwire.Health
		err = json.NewDecoder(response.Body).Decode(&health)
		return string(health.Status), err == nil && response.StatusCode == http.StatusOK && health.Status == listenerwire.HealthHealthy
	})
	request := intaketest.GitHubRequest(t, "http://127.0.0.1:8080/webhook/github", "push", "image-smoke", []byte(`{"ref":"refs/heads/main"}`), nil)
	if got := intaketest.Send(t, request); got != http.StatusOK {
		t.Fatalf("signed delivery to the ready receiver: HTTP %d, want %d", got, http.StatusOK)
	}
	t.Log("declared OCI image: unconfigured help, healthy readiness, signed delivery HTTP 200")
}
