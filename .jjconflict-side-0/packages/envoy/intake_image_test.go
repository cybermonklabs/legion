//go:build intake_image

package envoy_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

func TestIntakeImageInventoryExcludesTheListener(t *testing.T) {
	t.Parallel()
	image, root := os.Getenv("INTAKE_IMAGE"), os.Getenv("TEST_SRCDIR")
	if image == "" || root == "" {
		t.Fatal("run this test with Bazel: the inventory check needs a declared image and runfiles")
	}
	runfile := func(name string) string {
		value := os.Getenv(name)
		if value == "" {
			t.Fatalf("Bazel did not set %s", name)
		}
		return filepath.Join(root, value)
	}
	cmd := exec.CommandContext(t.Context(), "bash", runfile("INTAKE_INVENTORY_HARNESS"),
		image, runfile("INTAKE_INVENTORY_CHECKER"), runfile("INTAKE_LISTENER"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("check the receiver inventory: %v\n%s", err, output)
	}
}

func TestIntakeImageHelpDoesNotNeedServiceSettings(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	image := os.Getenv("INTAKE_IMAGE")
	if image == "" {
		t.Fatal("run this test with Bazel: the receiver needs a declared image")
	}
	help, err := testcontainers.Run(ctx, image,
		testcontainers.WithCmd("--help"),
		testcontainers.WithWaitStrategy(wait.ForExit().WithExitTimeout(10*time.Second)),
	)
	testcontainers.CleanupContainer(t, help)
	if err != nil {
		t.Fatalf("start the receiver image with --help: %v", err)
	}
	got, err := help.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Config.Entrypoint, []string{"/usr/local/bin/envoy-intake-receiver"}) {
		t.Errorf("unexpected receiver entry point: %q", got.Config.Entrypoint)
	}
	logs, err := help.Logs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	output, err := io.ReadAll(logs)
	if err != nil {
		t.Fatal(err)
	}
	if got.State.ExitCode != 0 || !strings.Contains(string(output), "usage: envoy-intake-receiver") {
		t.Errorf("unconfigured receiver --help exited %d, output:\n%s", got.State.ExitCode, output)
	}
}

func TestIntakeImageStartsAndServesReadiness(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	image, natsImage := os.Getenv("INTAKE_IMAGE"), os.Getenv("INTAKE_NATS_IMAGE")
	if image == "" || natsImage == "" {
		t.Fatal("run this test with Bazel: the receiver and NATS need declared images")
	}
	bridge, err := network.New(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := bridge.Remove(context.WithoutCancel(ctx)); err != nil {
			t.Error(err)
		}
	})
	capContainer := testcontainers.WithHostConfigModifier(func(config *container.HostConfig) {
		config.NanoCPUs = 1_000_000_000
		config.Memory = 512 << 20
	})
	hub, err := tcnats.Run(ctx, natsImage, network.WithNetwork([]string{"nats"}, bridge), capContainer)
	testcontainers.CleanupContainer(t, hub)
	if err != nil {
		t.Fatalf("start NATS: %v", err)
	}
	url, err := hub.ConnectionString(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	intaketest.MakeStores(t, conn)

	const port = "8080/tcp"
	receiver, err := testcontainers.Run(ctx, image,
		network.WithNetwork([]string{"intake"}, bridge),
		capContainer,
		testcontainers.WithEnv(map[string]string{
			"ENVOY_GITHUB_WEBHOOK_SECRET": intaketest.GitHubSecret,
			"ENVOY_SLACK_SIGNING_SECRET":  intaketest.SlackSecret,
			"NATS_URLS":                   "nats://nats:4222",
		}),
		testcontainers.WithExposedPorts(port),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/readyz").WithPort(port).WithStartupTimeout(time.Minute).
			WithResponseMatcher(func(body io.Reader) bool {
				var health listenerwire.Health
				return json.NewDecoder(body).Decode(&health) == nil && health.Status == listenerwire.HealthHealthy
			})),
	)
	testcontainers.CleanupContainer(t, receiver)
	if err != nil {
		t.Fatalf("the receiver image did not become ready with provisioned NATS: %v", err)
	}
	host, err := receiver.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mapped, err := receiver.MappedPort(ctx, port)
	if err != nil {
		t.Fatal(err)
	}
	request := intaketest.GitHubRequest(t, "http://"+net.JoinHostPort(host, mapped.Port())+"/webhook/github", "push", "image-smoke", []byte(`{"ref":"refs/heads/main"}`), nil)
	if got := intaketest.Send(t, request); got != http.StatusOK {
		t.Fatalf("signed delivery to the ready receiver: HTTP %d, want %d", got, http.StatusOK)
	}
}
