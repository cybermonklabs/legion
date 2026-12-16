package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The dispatch env template: read is the path from this package's directory, path names the same
// file from the repository root for a failure read in CI.
var (
	transportDispatchEnvRead = filepath.Join("..", "..", "deploy", "compose", "dispatch.env.example")
	transportDispatchEnvPath = "packages/envoy/deploy/compose/dispatch.env.example"
)

// transportPlainURLs is nil when every URL of list, one URL or a comma-separated NATS_URLS value,
// names the nats scheme, plain TCP, as nats.go reads the scheme. A Compose interpolation after the
// scheme (${NATS_PORT:-4222}) is read as written, since only the scheme is checked. A URL naming
// tls, ws, wss or no scheme at all is refused by position and scheme: nats.go dials tls:// and
// wss:// over TLS, where the bus's loss witness can lag a drop by close_notify's write deadline,
// 5 s (internal/bus severableDialer).
func transportPlainURLs(list string) error {
	if strings.TrimSpace(list) == "" {
		return errors.New("no URL to check")
	}
	for i, raw := range strings.Split(list, ",") {
		scheme, _, found := strings.Cut(strings.TrimSpace(raw), "://")
		if !found {
			return fmt.Errorf("URL %d (%q) names no scheme, where every first-party URL names nats://", i, raw)
		}
		if !strings.EqualFold(scheme, "nats") {
			return fmt.Errorf("URL %d (%q) names %s://, where every first-party URL names nats:// (plain TCP)", i, raw, scheme)
		}
	}
	return nil
}

// transportToTLS is list with each URL's scheme turned to tls://, what a file that named TLS would
// hold.
func transportToTLS(list string) string {
	urls := strings.Split(list, ",")
	for i, raw := range urls {
		if _, rest, found := strings.Cut(raw, "://"); found {
			urls[i] = "tls://" + rest
		}
	}
	return strings.Join(urls, ",")
}

// transportNoTLSFlags is nil when no argument of args is a nats-server TLS flag (--tls, --tlscert,
// --tlskey, --tlscacert, --tlsverify, with one dash or two, and with a value after = or not).
func transportNoTLSFlags(args []string) error {
	for i, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if strings.HasPrefix(strings.ToLower(name), "tls") {
			return fmt.Errorf("argument %d (%q) asks nats-server for TLS", i, arg)
		}
	}
	return nil
}

// transportTLSFlags are the arguments a nats-server launched for TLS would carry.
var transportTLSFlags = []string{"--tls", "--tlscert=/etc/nats/tls/cert.pem", "--tlskey=/etc/nats/tls/key.pem"}

// transportRequirePlainURL holds url, what the file names at site, to nats://, and shows the check
// failing on url with its scheme turned to tls://, logging the failure.
func transportRequirePlainURL(t *testing.T, site, url string) {
	t.Helper()
	if err := transportPlainURLs(url); err != nil {
		t.Errorf("%s names %q: %v", site, url, err)
	}
	mutated := transportToTLS(url)
	err := transportPlainURLs(mutated)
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
	if err := transportNoTLSFlags(nats.Command); err != nil {
		t.Errorf("%s: the nats service's command %q: %v", singleNodeComposePath, nats.Command, err)
	}
	if err := transportNoTLSFlags(slices.Concat(nats.Command, transportTLSFlags)); err == nil {
		t.Errorf("%s: the check passed the nats service's command with %q added", singleNodeComposePath, transportTLSFlags)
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
