package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/plaintransport"
)

// The dispatch env template: read is the path from this package's directory, path names the same
// file from the repository root for a failure read in CI.
var (
	transportDispatchEnvRead = filepath.Join("..", "..", "deploy", "compose", "dispatch.env.example")
	transportDispatchEnvPath = "packages/envoy/deploy/compose/dispatch.env.example"
)

// transportRequirePlainURL holds url, what the file names at site, to nats://, and shows the check
// failing on url with its scheme turned to tls://, logging the failure.
func transportRequirePlainURL(t *testing.T, site, url string) {
	t.Helper()
	if err := plaintransport.URLs(url); err != nil {
		t.Errorf("%s names %q: %v", site, url, err)
	}
	mutated := plaintransport.ToTLS(url)
	err := plaintransport.URLs(mutated)
	if err == nil {
		t.Errorf("%s: the check passed %q, the URL with its scheme turned to tls://", site, mutated)
		return
	}
	t.Logf("%s: the check fails the URL turned to tls://: %v", site, err)
}

// TestTheDeployFilesNameOnlyPlainNATS holds the first-party deploy files to plain TCP, the
// transport on which the bus's loss witness is prompt: single-node.compose.yml's NATS server takes
// no TLS flag (its command, which runs it with no configuration file), the URL its listener dials
// (NATS_URLS) and the one its buckets one-shot makes the buckets on (--nats=) name nats://, and
// dispatch.env.example's NATS_URLS, Dispatch's template, names nats:// too. Each check is shown
// failing on what the file holds turned to TLS, the scheme to tls:// or TLS flags added, so a file
// that named TLS fails the row. It bounds what these files ship and bans nothing: a deployment may
// set its own NATS_URLS to a tls:// server, which the bus serves (infra/core
// TestASuppliedTLSURLStaysValid).
func TestTheDeployFilesNameOnlyPlainNATS(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(singleNodeComposeRead)
	if err != nil {
		t.Fatalf("read %s: %v", singleNodeComposePath, err)
	}
	var file struct {
		Services map[string]composeService `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		t.Fatalf("parse %s: %v", singleNodeComposePath, err)
	}
	nats, ok := file.Services["nats"]
	if !ok || len(nats.Command) == 0 {
		t.Fatalf("%s has no nats service with a command; services: %v", singleNodeComposePath, slices.Sorted(maps.Keys(file.Services)))
	}
	if err := plaintransport.NoTLSFlags(nats.Command); err != nil {
		t.Errorf("%s: the nats service's command %q: %v", singleNodeComposePath, nats.Command, err)
	}
	tlsFlags := plaintransport.TLSFlags()
	if err := plaintransport.NoTLSFlags(slices.Concat(nats.Command, tlsFlags)); err == nil {
		t.Errorf("%s: the check passed the nats service's command with %q added", singleNodeComposePath, tlsFlags)
	} else {
		t.Logf("%s: the check fails the nats service's command with TLS flags added: %v", singleNodeComposePath, err)
	}

	transportRequirePlainURL(t, singleNodeComposePath+" listener's NATS_URLS", file.Services["listener"].Environment["NATS_URLS"])
	bucketsURL := ""
	for _, arg := range file.Services["buckets"].Command {
		if value, found := strings.CutPrefix(arg, "--nats="); found {
			bucketsURL = value
		}
	}
	transportRequirePlainURL(t, singleNodeComposePath+" buckets one-shot's --nats", bucketsURL)

	env, err := os.ReadFile(transportDispatchEnvRead)
	if err != nil {
		t.Fatalf("read %s: %v", transportDispatchEnvPath, err)
	}
	dispatchURLs := ""
	for line := range strings.Lines(string(env)) {
		if value, found := strings.CutPrefix(strings.TrimSpace(line), "NATS_URLS="); found {
			dispatchURLs = value
		}
	}
	transportRequirePlainURL(t, transportDispatchEnvPath+" NATS_URLS", dispatchURLs)
}
