package main

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// The single-node compose file: read is the path from this package's directory, path names the
// same file from the repository root for a failure read in CI.
var (
	singleNodeComposeRead = filepath.Join("..", "..", "deploy", "compose", "single-node.compose.yml")
	singleNodeComposePath = "packages/envoy/deploy/compose/single-node.compose.yml"
)

// composeService is the part of a Compose service this check reads.
type composeService struct {
	Command   []string `yaml:"command"`
	DependsOn map[string]struct {
		Condition string `yaml:"condition"`
	} `yaml:"depends_on"`
	Environment map[string]string `yaml:"environment"`
	Healthcheck struct {
		Test []string `yaml:"test"`
	} `yaml:"healthcheck"`
	Volumes []string `yaml:"volumes"`
}

// singleNodeCompose is the single-node compose file's services, by name.
func singleNodeCompose(t *testing.T) map[string]composeService {
	t.Helper()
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
	return file.Services
}

// TestTheSingleNodeComposeFileMakesItsListenersBucketsBeforeItStarts holds the single-node compose
// file to the start this listener makes. No listener creates a bucket it copies, and a start that
// finds one missing waits with every route answering 503 (awaitCopiedBuckets), so on a fresh
// nats-data volume the file's listener would never serve unless something made the buckets
// first. The file does that with a one-shot `envoy-infra topology apply --no-credential` service
// the listener depends on with service_completed_successfully: it makes every store of the
// topology table, the buckets this listener copies among them (listenerCopiedBuckets, with the
// GitHub webhook route exactly when the file's listener mounts it), at one copy, the file's server
// being in no cluster. This check holds that one-shot to the apply with no credential, which the
// file's server takes none of, on the NATS server the listener connects to, and the listener's
// health check to a curl that fails on the 503 "waiting" a held start answers, so `up --wait` fails
// rather than passes a listener that serves nothing.
func TestTheSingleNodeComposeFileMakesItsListenersBucketsBeforeItStarts(t *testing.T) {
	t.Parallel()
	services := singleNodeCompose(t)
	listener, ok := services["listener"]
	if !ok {
		t.Fatalf("%s has no listener service; services: %v", singleNodeComposePath, slices.Sorted(maps.Keys(services)))
	}

	var makers []string
	for name, dependency := range listener.DependsOn {
		if dependency.Condition == "service_completed_successfully" {
			makers = append(makers, name)
		}
	}
	if len(makers) != 1 {
		t.Fatalf("%s: the listener depends with service_completed_successfully on %v, want exactly one service, the one-shot that makes the buckets it copies: a start on a fresh volume finds them missing and waits for ever, every route answering 503", singleNodeComposePath, makers)
	}
	maker := services[makers[0]]
	if len(maker.Command) < 2 || maker.Command[0] != "topology" || maker.Command[1] != "apply" {
		t.Fatalf("%s: the listener's one-shot %q runs %q, want `topology apply ...` (envoy-infra topology apply)", singleNodeComposePath, makers[0], maker.Command)
	}
	servers := ""
	noCredential := false
	for _, arg := range maker.Command[2:] {
		if url, ok := strings.CutPrefix(arg, "--servers="); ok {
			servers = url
		}
		noCredential = noCredential || arg == "--no-credential"
		if strings.HasPrefix(arg, "--token-file") || strings.HasPrefix(arg, "--seed-file") {
			t.Errorf("%s: the one-shot %q passes %q: the file's server has no authorization, so the apply takes no credential", singleNodeComposePath, makers[0], arg)
		}
	}
	if !noCredential {
		t.Errorf("%s: the one-shot %q runs %q without --no-credential, which the file's server, with no authorization, needs", singleNodeComposePath, makers[0], maker.Command)
	}
	if servers == "" || servers != listener.Environment["NATS_URLS"] {
		t.Errorf("%s: the one-shot %q applies the table on --servers=%q, want the listener's NATS_URLS %q", singleNodeComposePath, makers[0], servers, listener.Environment["NATS_URLS"])
	}
	declared := map[string]bool{}
	for _, store := range topology.Declared() {
		if store.Bucket != nil {
			declared[store.Bucket.Bucket] = true
		}
	}
	github := slices.Contains(strings.Split(listener.Environment["ENVOY_WEBHOOKS"], ","), "github")
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	want := slices.Sorted(slices.Values(listenerCopiedBuckets(github)))
	if !slices.Equal(made, want) {
		t.Errorf("%s: the one-shot %q creates %v, want %v, the buckets the file's listener copies (listenerCopiedBuckets(%t)): a bucket left out holds the start, and one more makes a bucket the file's listener never uses", singleNodeComposePath, makers[0], made, want, github)
	}
	if nats == "" || nats != listener.Environment["NATS_URLS"] {
		t.Errorf("%s: the one-shot %q makes the buckets on --nats=%q, want the listener's NATS_URLS %q", singleNodeComposePath, makers[0], nats, listener.Environment["NATS_URLS"])
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	want := slices.Sorted(slices.Values(listenerCopiedBuckets(github)))
	if !slices.Equal(made, want) {
		t.Errorf("%s: the one-shot %q creates %v, want %v, the buckets the file's listener copies (listenerCopiedBuckets(%t)): a bucket left out holds the start, and one more puts a writer the listener does not run into the proof", singleNodeComposePath, makers[0], made, want, github)
	}
	if nats == "" || nats != listener.Environment["NATS_URLS"] {
		t.Errorf("%s: the one-shot %q makes the buckets on --nats=%q, want the listener's NATS_URLS %q", singleNodeComposePath, makers[0], nats, listener.Environment["NATS_URLS"])
=======
	for _, bucket := range listenerCopiedBuckets(github) {
		if !declared[bucket] {
			t.Errorf("%s: the one-shot's apply makes no bucket %s, which the file's listener copies (listenerCopiedBuckets(%t)): its start would wait for it for ever", singleNodeComposePath, bucket, github)
		}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}

	check := listener.Healthcheck.Test
	failsOn503 := slices.ContainsFunc(check, func(arg string) bool {
		return strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "f")
	})
	if !slices.Contains(check, "curl") || !failsOn503 || !strings.HasSuffix(check[len(check)-1], "/healthz") {
		t.Errorf("%s: the listener's health check is %q, want curl -f against /healthz: a start held for a missing bucket answers 503 \"waiting\", which only a curl that fails on a 5xx reads as unhealthy", singleNodeComposePath, check)
	}
}

// maxFileStore is a nats-server configuration's max_file_store, a whole number of bytes on a line
// of its own.
var maxFileStore = regexp.MustCompile(`(?m)^\s*max_file_store:\s*(\d+)\s*$`)

// The single-node compose file's server takes the configuration file the compose file mounts at its
// --config path, and that file's max_file_store holds the topology table's byte limits at one copy,
// the copies the one-shot's apply takes on a server in no cluster (reconcile.FileStore of
// topology.DeclaredFor at one copy). nats-server refuses a stream whose byte limit its file store
// cannot reserve, so a smaller limit would stop the apply part way and with it the listener's start;
// a server with no limit takes 75% of its volume's free disk, which a small disk gives less of. Its
// fault control is a max_file_store one byte below the table's, which fails it.
func TestTheSingleNodeComposeServerHoldsTheTablesByteLimits(t *testing.T) {
	t.Parallel()
	nats, ok := singleNodeCompose(t)["nats"]
	if !ok {
		t.Fatalf("%s has no nats service", singleNodeComposePath)
	}
	config := ""
	for _, arg := range nats.Command {
		if path, ok := strings.CutPrefix(arg, "--config="); ok {
			config = path
		}
	}
	if config == "" {
		t.Fatalf("%s: the nats service runs %q, with no --config=<path>: its server takes no max_file_store of the file's", singleNodeComposePath, nats.Command)
	}
	mounted := ""
	for _, volume := range nats.Volumes {
		source, rest, _ := strings.Cut(volume, ":")
		if target, _, _ := strings.Cut(rest, ":"); target == config {
			mounted = source
		}
	}
	if mounted == "" {
		t.Fatalf("%s: the nats service mounts nothing at its --config path %s (volumes %q)", singleNodeComposePath, config, nats.Volumes)
	}
	path := filepath.Join(filepath.Dir(singleNodeComposeRead), mounted)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the nats service's configuration %s: %v", mounted, err)
	}
	match := maxFileStore.FindSubmatch(raw)
	if match == nil {
		t.Fatalf("%s: the nats service's configuration %s sets no max_file_store of whole bytes", singleNodeComposePath, mounted)
	}
	limit, err := strconv.ParseInt(string(match[1]), 10, 64)
	if err != nil {
		t.Fatalf("%s: read max_file_store %s: %v", mounted, match[1], err)
	}
	if need := reconcile.FileStore(topology.DeclaredFor(topology.Inputs{Replicas: 1})); limit < need {
		t.Errorf("%s: max_file_store is %d bytes, below the %d the topology table's byte limits at one copy need (reconcile.FileStore): the apply would be refused the streams that do not fit", mounted, limit, need)
	}
}
