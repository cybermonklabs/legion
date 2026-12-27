package rendering_test

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/internal/testnats"
)

const singleNodeCompose = "../../../deploy/compose/single-node.compose.yml"

func digestOf(t *testing.T, what, reference string) string {
	t.Helper()
	_, digest, found := strings.Cut(reference, "@")
	if !found || !strings.HasPrefix(digest, "sha256:") || len(digest) != len("sha256:")+64 {
		t.Fatalf("%s is %q, which names no image by its sha256 digest", what, reference)
	}
	return digest
}

// TestSetupHubPinsEqualHubImage holds the two setups' hub images to the image the tests run the hub on: a pull
// request that moves testnats.HubImage moves the one-machine setup's pin and aws:NatsService's default with it.
// The references may differ, since HubImage names CI's copy; the digests may not.
func TestSetupHubPinsEqualHubImage(t *testing.T) {
	hub := digestOf(t, "testnats.HubImage", testnats.HubImage)
	text, err := os.ReadFile(singleNodeCompose)
	if err != nil {
		t.Fatalf("read the one-machine setup: %v", err)
	}
	var compose struct {
		Services map[string]struct {
			Image string `yaml:"image"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(text, &compose); err != nil {
		t.Fatalf("parse %s: %v", singleNodeCompose, err)
	}
	nats, ok := compose.Services["nats"]
	if !ok {
		t.Fatalf("%s has no nats service", singleNodeCompose)
	}
	for _, pin := range []struct{ what, reference string }{
		{"single-node.compose.yml's nats image", nats.Image},
		{"aws:NatsService's default image", rendering.DefaultNatsImage},
	} {
		if got := digestOf(t, pin.what, pin.reference); got != hub {
			t.Errorf("%s is at %s, and testnats.HubImage at %s: move both setups' pins with the hub image", pin.what, got, hub)
		}
	}
}
