//go:build intake_image

package envoy_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/intaketest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testimage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/nats-io/nats.go"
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

	var baseURL string
	err = testport.RetryAddressInUse(func() error {
		host, ports, err := testport.LoopbackPorts(2)
		if err != nil {
			return err
		}
		public := net.JoinHostPort(host, strconv.Itoa(ports[0]))
		metrics := net.JoinHostPort(host, strconv.Itoa(ports[1]))
		baseURL = "http://" + public
		cmd := intakeCommand(t, image, image.Config.Cmd)
		cmd.Env = append(cmd.Env,
			"ENVOY_GITHUB_WEBHOOK_SECRET="+intaketest.GitHubSecret,
			"ENVOY_SLACK_SIGNING_SECRET="+intaketest.SlackSecret,
			"NATS_URLS="+natsURL,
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
	request := intaketest.GitHubRequest(t, baseURL+"/webhook/github", "push", "image-smoke", []byte(`{"ref":"refs/heads/main"}`), nil)
	if got := intaketest.Send(t, request); got != http.StatusOK {
		t.Fatalf("signed delivery to the ready receiver: HTTP %d, want %d", got, http.StatusOK)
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
