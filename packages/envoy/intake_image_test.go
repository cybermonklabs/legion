//go:build intake_image

package envoy_test

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/testbridge"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

func intakeNetwork(t *testing.T) *testcontainers.DockerNetwork {
	t.Helper()
	bridge, err := network.New(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := bridge.Remove(context.WithoutCancel(t.Context())); err != nil {
			t.Error(err)
		}
	})
	return bridge
}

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
	testbridge.RequireReaperOff(t)
	help, err := testcontainers.Run(ctx, image,
		network.WithNetwork([]string{"intake"}, intakeNetwork(t)),
		testcontainers.WithCmd("--help"),
		testbridge.NoPublish(),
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
	testbridge.RequireReaperOff(t)
	bridge := intakeNetwork(t)
	capContainer := testcontainers.WithHostConfigModifier(func(config *container.HostConfig) {
		config.NanoCPUs = 1_000_000_000
		config.Memory = 512 << 20
	})
	hub, err := tcnats.Run(ctx, natsImage, network.WithNetwork([]string{"nats"}, bridge), capContainer,
		testbridge.NoPublish(),
		testcontainers.WithWaitStrategy(wait.ForLog("Server is ready")),
	)
	testcontainers.CleanupContainer(t, hub)
	if err != nil {
		t.Fatalf("start NATS: %v", err)
	}
	hubAddress, err := testbridge.Address(ctx, hub, bridge.Name)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := nats.Connect("nats://" + net.JoinHostPort(hubAddress, "4222"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	intaketest.MakeStores(t, conn)

	receiver, err := testcontainers.Run(ctx, image,
		network.WithNetwork([]string{"intake"}, bridge),
		capContainer,
		testbridge.NoPublish(),
		testcontainers.WithEnv(map[string]string{
			"ENVOY_GITHUB_WEBHOOK_SECRET": intaketest.GitHubSecret,
			"ENVOY_SLACK_SIGNING_SECRET":  intaketest.SlackSecret,
			"NATS_URLS":                   "nats://nats:4222",
		}),
	)
	testcontainers.CleanupContainer(t, receiver)
	if err != nil {
		t.Fatalf("start the receiver image: %v", err)
	}
	address, err := testbridge.Address(ctx, receiver, bridge.Name)
	if err != nil {
		t.Fatal(err)
	}
	baseURL := "http://" + net.JoinHostPort(address, "8080")
	testwait.Until(t, "the receiver at "+baseURL+" to answer /readyz 200 healthy with provisioned NATS", func() (string, bool) {
		req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, baseURL+"/readyz", nil)
		if err != nil {
			return err.Error(), false
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err.Error(), false
		}
		defer resp.Body.Close()
		var health listenerwire.Health
		if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
			return fmt.Sprintf("%d, a body that is no health answer: %v", resp.StatusCode, err), false
		}
		return fmt.Sprintf("%d %q", resp.StatusCode, health.Status), resp.StatusCode == http.StatusOK && health.Status == listenerwire.HealthHealthy
	})
	request := intaketest.GitHubRequest(t, baseURL+"/webhook/github", "push", "image-smoke", []byte(`{"ref":"refs/heads/main"}`), nil)
	if got := intaketest.Send(t, request); got != http.StatusOK {
		t.Fatalf("signed delivery to the ready receiver: HTTP %d, want %d", got, http.StatusOK)
	}
}
