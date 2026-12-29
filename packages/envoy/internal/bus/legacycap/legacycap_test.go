//go:build natslive

package legacycap_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

var listening = regexp.MustCompile(`Listening for client connections on (127\.0\.0\.1:\d+)`)

func legacyBroker(t *testing.T) (string, nats.JetStreamContext) {
	t.Helper()
	binary := os.Getenv("TESTNATS_SERVER_2_10_29")
	if binary == "" {
		t.Fatal("TESTNATS_SERVER_2_10_29 must name the pinned NATS executable")
	}
	if !filepath.IsAbs(binary) {
		root := os.Getenv("TEST_SRCDIR")
		if root == "" {
			t.Fatal("a relative TESTNATS_SERVER_2_10_29 needs TEST_SRCDIR")
		}
		binary = filepath.Join(root, filepath.FromSlash(binary))
	}
	broker := cmdtest.Start(t, "NATS 2.10.29", exec.Command(binary, "-a", "127.0.0.1", "-p", "-1", "-js", "-sd", t.TempDir()))
	broker.WaitForOutput(t, "Server is ready")
	addr := listening.FindStringSubmatch(broker.Output.String())
	if addr == nil {
		t.Fatalf("the broker did not report a loopback endpoint:\n%s", broker.Output.String())
	}
	url := "nats://" + addr[1]
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	if got := conn.ConnectedServerVersion(); got != "2.10.29" {
		t.Fatalf("connected broker version = %q, want 2.10.29", got)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return url, js
}

func TestOwningStreamHandlesTheLegacyConsumerCap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cap  int
	}{
		{"unlimited stays unlimited", -1},
		{"positive cap cannot be raised", 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			url, js := legacyBroker(t)
			cfg := nats.StreamConfig{
				Name:         bus.Stream,
				Subjects:     bus.StreamCarriedSubjects(),
				MaxConsumers: tc.cap,
				MaxAge:       contracts.DeliveryDuplicateWindow,
				Duplicates:   contracts.DeliveryDuplicateWindow,
				Discard:      nats.DiscardNew,
				Storage:      nats.FileStorage,
				Replicas:     1,
				Metadata:     map[string]string{bus.StreamIDMetadataKey: "legacy-deployed-stream"},
			}
			before, err := js.AddStream(&cfg)
			if err != nil {
				t.Fatalf("create the deployed stream: %v", err)
			}
			if got := before.Config.MaxConsumers; got != tc.cap {
				t.Fatalf("the deployed cap = %d, want %d", got, tc.cap)
			}
			client, err := bus.ConnectOwningStream([]string{url}, bus.WithEnvironment(testnats.SeedOnly("")))
			if client != nil {
				t.Cleanup(client.Close)
			}
			if tc.cap == -1 {
				if err != nil {
					t.Fatalf("start owning the uncapped stream: %v", err)
				}
			} else {
				var refusal *nats.APIError
				if !errors.As(err, &refusal) || refusal.ErrorCode != nats.JSStreamInvalidConfig ||
					!strings.Contains(err.Error(), "max_consumers 24000") || !strings.Contains(err.Error(), "v2.12.5") {
					t.Fatalf("start with a lower cap = %v, want the broker's refusal and the version that can raise it", err)
				}
			}
			after, err := js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if got := after.Config.MaxConsumers; got != tc.cap {
				t.Fatalf("cap after start = %d, want %d", got, tc.cap)
			}
		})
	}
}
