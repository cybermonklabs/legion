package buckets

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func initialize(t *testing.T, uri string, args ...string) (int, string, string) {
	t.Helper()
	w := &world{}
	code, stdout, stderr := runCommand(t, w, nil, append([]string{"initialize", "--nats", uri}, args...)...)
	if len(w.calls) != 0 || strings.Contains(stderr, bestEffortWarning) || strings.Contains(stderr, "break-glass") {
		t.Fatalf("initialize took a writer proof or reported an operator run: %v\n%s", w.calls, stderr)
	}
	return code, stdout, stderr
}

func copiedStreams(t *testing.T, js natsgo.JetStreamContext, replicas int) {
	t.Helper()
	for bucket, age := range map[string]time.Duration{
		"envoy_interests": 0, "envoy_roles": 0, "envoy_sessions": 2 * time.Hour,
		"envoy_known_sessions": 30 * 24 * time.Hour, "envoy_ci_state": 7 * 24 * time.Hour,
	} {
		info, err := js.StreamInfo("KV_" + bucket)
		if err != nil {
			t.Fatalf("read %s: %v", bucket, err)
		}
		if info.Config.Replicas != replicas || info.Config.Storage != natsgo.FileStorage || info.Config.MaxAge != age || info.Config.MaxMsgsPerSubject != 1 {
			t.Fatalf("%s configuration = %+v; want %d file copies, age %s, one value per key", bucket, info.Config, replicas, age)
		}
	}
}

func streamWrites(requests []string) []string {
	return slices.DeleteFunc(requests, func(request string) bool { return strings.HasPrefix(request, "INFO.") })
}

func TestInitializeCreatesMissingBucketsAndRepeatsWithoutWrites(t *testing.T) {
	config, seed := listenerUsers(t)
	cluster := testnats.StartClusterConfig(t, 3, config)
	uri := cluster.Servers[0].URL()
	watcher, js := jetStream(t, uri)
	requests := watchStreamRequests(t, watcher)
	seedFile := filepath.Join(t.TempDir(), "nats-seed")
	if err := os.WriteFile(seedFile, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NATS_NKEY_SEED_FILE", seedFile)
	t.Setenv(bus.ReplicasEnvVar, "3")
	if _, err := js.StreamInfo("KV_envoy_interests"); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("control: fresh server holds the interest bucket: %v", err)
	}
	requests.take(t)
	if code, stdout, stderr := initialize(t, uri); code != 0 {
		t.Fatalf("initialize fresh hub = %d\n%s%s", code, stdout, stderr)
	}
	want := []string{"CREATE.KV_envoy_interests", "CREATE.KV_envoy_roles", "CREATE.KV_envoy_sessions", "CREATE.KV_envoy_known_sessions", "CREATE.KV_envoy_ci_state"}
	if got := streamWrites(requests.take(t)); !slices.Equal(got, want) {
		t.Fatalf("initialize wrote %v, want only %v", got, want)
	}
	copiedStreams(t, js, 3)
	requests.take(t)
	if code, stdout, stderr := initialize(t, uri, "--replicas", "1"); code != 0 {
		t.Fatalf("repeat initialize = %d\n%s%s", code, stdout, stderr)
	}
	if got := streamWrites(requests.take(t)); len(got) != 0 {
		t.Fatalf("repeat initialize wrote %v", got)
	}
	copiedStreams(t, js, 3)
	requests.take(t)
	if err := js.DeleteKeyValue("envoy_ci_state"); err != nil {
		t.Fatal(err)
	}
	if got := streamWrites(requests.take(t)); !slices.Equal(got, []string{"DELETE.KV_envoy_ci_state"}) {
		t.Fatalf("control: stream watch missed the delete: %v", got)
	}
	t.Log("control: fresh bucket was absent; watch saw all five creates, no write on repeat, and the explicit delete")
}

func TestInitializeLeavesDifferentExistingConfigurationAndRecords(t *testing.T) {
	config, seed := listenerUsers(t)
	cluster := testnats.StartClusterConfig(t, 3, config)
	uri := cluster.Servers[0].URL()
	watcher, js := jetStream(t, uri)
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: "envoy_sessions", History: 4, TTL: time.Hour, Storage: natsgo.FileStorage, Replicas: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put("kept", []byte("acknowledged")); err != nil {
		t.Fatal(err)
	}
	before, err := js.StreamInfo("KV_envoy_sessions")
	if err != nil {
		t.Fatal(err)
	}
	requests := watchStreamRequests(t, watcher)
	t.Setenv("NATS_NKEY_SEED", seed)
	if code, stdout, stderr := initialize(t, uri, "--replicas", "3"); code != 0 {
		t.Fatalf("initialize mixed hub = %d\n%s%s", code, stdout, stderr)
	}
	want := []string{"CREATE.KV_envoy_interests", "CREATE.KV_envoy_roles", "CREATE.KV_envoy_known_sessions", "CREATE.KV_envoy_ci_state"}
	if got := streamWrites(requests.take(t)); !slices.Equal(got, want) {
		t.Fatalf("mixed initialize wrote %v, want %v", got, want)
	}
	after, err := js.StreamInfo("KV_envoy_sessions")
	if err != nil || !after.Created.Equal(before.Created) || !reflect.DeepEqual(after.Config, before.Config) || after.State.LastSeq != before.State.LastSeq {
		t.Fatalf("existing stream changed: %v\nbefore %+v\nafter %+v", err, before, after)
	}
	if entry, err := kv.Get("kept"); err != nil || string(entry.Value()) != "acknowledged" {
		t.Fatalf("existing record = %v, %v", entry, err)
	}
	for _, bucket := range []string{"envoy_interests", "envoy_roles", "envoy_known_sessions", "envoy_ci_state"} {
		if info, err := js.StreamInfo("KV_" + bucket); err != nil || info.Config.Replicas != 3 {
			t.Fatalf("new %s = %+v, %v; want three copies", bucket, info, err)
		}
	}
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	if _, err := bus.CreateCopiedBucket(t.Context(), admin, js, "envoy_sessions", 3); err != nil {
		t.Fatalf("control: normal open raises existing bucket: %v", err)
	}
	if info, err := js.StreamInfo("KV_envoy_sessions"); err != nil || info.Config.Replicas != 3 {
		t.Fatalf("control: normal open did not raise the bucket: %+v, %v", info, err)
	}
	t.Log("control: ordinary CreateCopiedBucket raised the existing stream to three copies; initialize left its one copy, age, history and record unchanged")
}

func TestInitializeRefusesUnreadBucketsBeforeCreatingAny(t *testing.T) {
	for _, unanswered := range []bool{false, true} {
		name := "refused"
		if unanswered {
			name = "unanswered"
		}
		t.Run(name, func(t *testing.T) {
			seed, public := testnats.User(t)
			grant := testnats.ListenerGrant(t, "gke")
			const subject = "$JS.API.STREAM.INFO.KV_envoy_sessions"
			if !unanswered {
				grant.Publish.Deny = append(grant.Publish.Deny, subject)
			}
			hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
			_, js := jetStream(t, hub.AdminURL)
			uri := hub.URL()
			var relay *testnats.UnansweredRelay
			if unanswered {
				relay = testnats.StartUnansweredRelayOn(t, uri, subject)
				relay.Arm(1)
				uri = relay.URL()
			}
			t.Setenv("NATS_NKEY_SEED", seed)
			t.Setenv(bus.ReplicasEnvVar, "1")
			code, stdout, stderr := initialize(t, uri)
			if code != 1 || !strings.Contains(stderr, "read envoy_sessions") || !strings.Contains(stderr, "context deadline exceeded") || strings.Contains(stdout, "created") {
				t.Fatalf("initialize with %s read = %d\n%s%s", name, code, stdout, stderr)
			}
			for _, bucket := range bus.CopiedBuckets() {
				if _, err := js.StreamInfo("KV_" + bucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
					t.Fatalf("failed preflight created %s: %v", bucket, err)
				}
			}
			if unanswered {
				if relay.Sent() != 1 {
					t.Fatalf("control: dropped read count = %d, want 1", relay.Sent())
				}
			} else {
				hub.Regrant(t, testnats.GrantedUser{Public: public, Grant: testnats.ListenerGrant(t, "gke")})
			}
			if code, stdout, stderr := initialize(t, uri); code != 0 {
				t.Fatalf("control: initialize after answering the read = %d\n%s%s", code, stdout, stderr)
			}
			copiedStreams(t, js, 1)
			t.Logf("control: the same hub created all five buckets once its %s read was answered", name)
		})
	}
}

func TestInitializeNeedsTheListenersCreateGrant(t *testing.T) {
	seed, public := testnats.User(t)
	grant := testnats.ListenerGrant(t, "gke")
	grant.Publish.Deny = []string{"$JS.API.STREAM.CREATE.KV_envoy_interests"}
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	_, js := jetStream(t, hub.AdminURL)
	t.Setenv("NATS_NKEY_SEED", seed)
	t.Setenv(bus.ReplicasEnvVar, "1")
	code, stdout, stderr := initialize(t, hub.URL())
	if code != 1 || !strings.Contains(stderr, "create envoy_interests") || !strings.Contains(stderr, "Permissions Violation for Publish") {
		t.Fatalf("initialize without CREATE = %d\n%s%s", code, stdout, stderr)
	}
	for _, bucket := range bus.CopiedBuckets() {
		if _, err := js.StreamInfo("KV_" + bucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Fatalf("control without CREATE made %s: %v", bucket, err)
		}
	}
	hub.Regrant(t, testnats.GrantedUser{Public: public, Grant: testnats.ListenerGrant(t, "gke")})
	if code, stdout, stderr := initialize(t, hub.URL()); code != 0 {
		t.Fatalf("initialize with listener grant restored = %d\n%s%s", code, stdout, stderr)
	}
	copiedStreams(t, js, 1)
	t.Log("control: removing the listener's CREATE grant failed with the server's refusal and no bucket; restoring it created all five")
}

func TestInitializeRejectsWrongInputBeforeConnecting(t *testing.T) {
	for _, args := range [][]string{
		nil, {"--nats", "nats://127.0.0.1:1", "--replicas", "0"},
		{"--nats", "nats://127.0.0.1:1", "--replicas", "6"},
		{"--nats", "nats://127.0.0.1:1", "--replicas", "wrong"},
		{"--nats", "nats://127.0.0.1:1", "--bucket", "envoy_sessions"},
		{"--nats", "nats://127.0.0.1:1", "--break-glass"},
	} {
		code, _, stderr := runCommand(t, &world{}, nil, append([]string{"initialize"}, args...)...)
		if code != 2 || strings.Contains(stderr, "connect to") {
			t.Errorf("initialize %q = %d, want usage error before connecting: %s", args, code, stderr)
		}
	}
	seed, _ := testnats.User(t)
	code, _, stderr := runCommand(t, &world{}, nil, "initialize", "--nats", "nats://127.0.0.1:1", "--replicas", seed)
	if code != 2 || strings.Contains(stderr, seed) {
		t.Fatalf("seed in replica flag = %d, %s", code, stderr)
	}
}
