//go:build intake_image

package envoy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/intaketest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testimage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestIntakeImageHelpDoesNotNeedServiceSettings(t *testing.T) {
	image := intakeImage(t)
	cmd := intakeCommand(t, image, []string{"--help"})
	if out, err := cmd.CombinedOutput(); err != nil || !bytes.Contains(out, []byte("usage: envoy-intake-receiver")) {
		t.Fatalf("unconfigured image --help: %v\n%s", err, out)
	}
}

func TestIntakeImageStartsAndServesReadiness(t *testing.T) {
	image := intakeImage(t)
	fixture := queuetest.NewPubSub(t, nil)
	ci, _ := fixture.Addresses(t, "ci")
	other, _ := fixture.Addresses(t, "other")
	_, received := fixture.Queue(t, "other")

	var baseURL string
	err := testport.RetryAddressInUse(func() error {
		host, ports, err := testport.LoopbackPorts(2)
		if err != nil {
			return err
		}
		public := net.JoinHostPort(host, strconv.Itoa(ports[0]))
		metrics := net.JoinHostPort(host, strconv.Itoa(ports[1]))
		baseURL = "http://" + public
		cmd := intakeCommand(t, image, image.Config.Cmd)
		cmd.Env = append(cmd.Env, fixture.Env()...)
		cmd.Env = append(cmd.Env,
			"ENVOY_GITHUB_WEBHOOK_SECRET="+intaketest.GitHubSecret,
			"ENVOY_SLACK_SIGNING_SECRET="+intaketest.SlackSecret,
			"ENVOY_INTAKE_QUEUE_CI="+ci,
			"ENVOY_INTAKE_QUEUE_OTHER="+other,
			"ENVOY_INTAKE_LISTEN="+public,
			"ENVOY_INTAKE_METRICS_LISTEN="+metrics,
		)
		process := cmdtest.Start(t, "receiver image entrypoint", cmd)
		client := &http.Client{Timeout: time.Second}
		testwait.Until(t, "the packaged receiver to report healthy readiness or exit", func() (string, bool) {
			select {
			case <-process.Exited:
				return process.Output.String(), true
			default:
			}
			response, err := client.Get(baseURL + "/readyz")
			if err != nil {
				return err.Error(), false
			}
			defer response.Body.Close()
			var health listenerwire.Health
			err = json.NewDecoder(response.Body).Decode(&health)
			return string(health.Status), err == nil && response.StatusCode == http.StatusOK && health.Status == listenerwire.HealthHealthy
		})
		select {
		case <-process.Exited:
			return errors.New(process.Output.String())
		default:
			return nil
		}
	})
	if err != nil {
		t.Fatalf("start the packaged receiver: %v", err)
	}
	const id = "image-smoke"
	body := []byte(`{"ref":"refs/heads/main"}`)
	request := intaketest.GitHubRequest(t, baseURL+"/webhook/github", "push", id, body, nil)
	if got := intaketest.Send(t, request); got != http.StatusOK {
		t.Fatalf("signed delivery to the ready receiver: HTTP %d, want %d", got, http.StatusOK)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	batch, err := received.Take(ctx, 1)
	if err != nil || len(batch) != 1 {
		t.Fatalf("read the other-events queue after HTTP 200: %d messages, %v", len(batch), err)
	}
	stored, err := delivery.Read(batch[0].Message())
	if err != nil || stored.ID() != id || !bytes.Equal(stored.Body, body) {
		t.Fatalf("queued delivery %q body %q, error %v", stored.ID(), stored.Body, err)
	}
}

func intakeCommand(t *testing.T, image *testimage.Image, args []string) *exec.Cmd {
	t.Helper()
	cmd := image.Command(t, image.Config.Entrypoint[0], args...)
	for i, setting := range cmd.Env {
		if path, ok := strings.CutPrefix(setting, "SSL_CERT_FILE="); ok {
			cmd.Env[i] = "SSL_CERT_FILE=" + image.Path(t, path)
		}
	}
	return cmd
}
