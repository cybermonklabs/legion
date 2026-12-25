package buckets

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

func TestRecreateRefusesOutsideTheHoldBeforeAnyCall(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	server, uri := testnats.Start(t)
	_, js := jetStream(t, uri)
	config, _ := bus.CopiedBucketConfig(bus.SessionBucket, 1)
	kv, err := js.CreateKeyValue(&config)
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	if _, err := kv.Put("session-1", []byte("held")); err != nil {
		t.Fatalf("write a key: %v", err)
	}
	accepted := func(t *testing.T) uint64 {
		t.Helper()
		response, err := http.Get(server.MonitorURL() + "/varz")
		if err != nil {
			t.Fatalf("read the server's /varz: %v", err)
		}
		defer response.Body.Close()
		var varz struct {
			TotalConnections *uint64 `json:"total_connections"`
		}
		if err := json.NewDecoder(response.Body).Decode(&varz); err != nil || varz.TotalConnections == nil {
			t.Fatalf("read total_connections from the server's /varz: %v", err)
		}
		return *varz.TotalConnections
	}
	before := accepted(t)
	control, err := natsgo.Connect(uri, natsgo.NoReconnect())
	if err != nil {
		t.Fatalf("control: connect to the server: %v", err)
	}
	control.Close()
	if after := accepted(t); after != before+1 {
		t.Fatalf("control: a connection opened and closed moved the server's accepted connections from %d to %d, want %d", before, after, before+1)
	}

	named := []string{"recreate", "--bucket", bus.SessionBucket, "--nats", uri}
	with := func(args ...string) []string { return append(slices.Clone(named), args...) }
	refused := []string{"outside the writer hold, envoy-infra hold", "envoy-infra buckets create"}
	// Every flag a held recreate takes but --hold, each with a value: --nats is the named server's.
	heldFlags := []string{"--reason", "r", "--broker-url", "https://broker.invalid", "--token-file", "/nonexistent/token",
		"--verify-keys", "k", "--signing-key-secret", "s", "--probe-token-file", "/nonexistent/probe"}
	for _, c := range []struct {
		name string
		args []string
		code int
		says []string
	}{
		{"no arguments", []string{"recreate"}, 1, refused},
		{"--bucket and --nats", named, 1, refused},
		{"--kube-context", with("--kube-context", "prod"), 1, refused},
		{"--host", with("--host", "box-1"), 1, refused},
		{"--ssh", with("--ssh", "ssm-ssh", "--host", "box-1"), 1, refused},
		{"--this-machine", with("--this-machine"), 1, refused},
		{"--connz", with("--connz", "http://hub.invalid:8222"), 1, refused},
		{"--first-deployment", with("--first-deployment", "--kube-context", "prod"), 1, refused},
		{"--break-glass", with("--break-glass"), 1, refused},
		{"a malformed flag", with("--replicas", "three"), 1, refused},
		{"--hold after --", with("--", "--hold", "h"), 1, refused},
		{"control: --hold", with("--hold", "h"), 2, []string{"envoy-infra buckets recreate: --broker-url is required"}},
		// An empty --hold names the flag, so no refusal stands in front of it, but it names no hold:
		// with every other flag the held path takes, the parse refuses it for the hold alone, before
		// a run that would set a new hold and leave the hub held.
		{"--hold=", with(append([]string{"--hold="}, heldFlags...)...), 2, []string{"recreate needs --hold, the buckets-recreate hold"}},
		{"--hold \"\"", with(append([]string{"--hold", ""}, heldFlags...)...), 2, []string{"recreate needs --hold, the buckets-recreate hold"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			stream := streamOf(t, js, bus.SessionBucket)
			connections := accepted(t)
			code, stdout, stderr := runCommand(t, noHold(t), c.args...)
			if code != c.code {
				t.Errorf("recreate exited %d, want %d", code, c.code)
			}
			for _, says := range c.says {
				if !strings.Contains(stderr, says) {
					t.Errorf("recreate's standard error does not name %q", says)
				}
			}
			if strings.Contains(stderr, "this build carries no recreate") {
				t.Errorf("recreate's refusal says this build carries no held recreate")
			}
			if c.code == 2 && strings.Contains(stderr, recreateRefusal) {
				t.Errorf("recreate with --hold was refused as one with none")
			}
			if after := accepted(t); after != connections {
				t.Errorf("the server accepted %d connections during the run, want none", after-connections)
			}
			if after, err := js.StreamInfo("KV_" + bus.SessionBucket); err != nil || !after.Created.Equal(stream.Created) || after.State.LastSeq != stream.State.LastSeq {
				if err != nil {
					t.Errorf("read KV_%s after the run: %v, want it there as it was", bus.SessionBucket, err)
				} else {
					t.Errorf("KV_%s after the run: created %s, last sequence %d; want created %s, last sequence %d", bus.SessionBucket, after.Created, after.State.LastSeq, stream.Created, stream.State.LastSeq)
				}
			}
			if t.Failed() {
				t.Logf("%q\nstdout:\n%s\nstderr:\n%s", c.args, stdout, stderr)
			}
		})
	}
}

// recreate makes a bucket again at its row of the topology table, byte limit and stamps included,
// so the topology Job finds nothing to change on it. The bucket it replaces was made with no byte
// limit, as an older create made one.
func TestRecreateMakesTheBucketAtItsRow(t *testing.T) {
	uri, js := server(t)
	makeBuckets(t, js, bus.RoleClaimBucket)
	if before := streamOf(t, js, bus.RoleClaimBucket); before.Config.MaxBytes > 0 {
		t.Fatalf("KV_%s holds the byte limit %d before the recreate, so this test proves nothing", bus.RoleClaimBucket, before.Config.MaxBytes)
	}
	conn, _ := jetStream(t, uri)
	if _, _, err := recreate(t.Context(), conn, &bytes.Buffer{}, []string{bus.RoleClaimBucket}, 1, topology.Declared(), time.Second); err != nil {
		t.Fatalf("recreate %s: %v", bus.RoleClaimBucket, err)
	}
	row := tableRow(t, bus.RoleClaimBucket)
	bucket := *row.Bucket
	bucket.Replicas = 1
	row.Bucket = &bucket
	differences, err := reconcile.Check(t.Context(), conn, []topology.Store{row})
	if err != nil || len(differences) != 0 {
		t.Fatalf("the topology Job's check of the recreated KV_%s = %v, %v; want no difference", bus.RoleClaimBucket, differences, err)
	}
}
