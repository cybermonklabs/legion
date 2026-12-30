package buckets

import (
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

func declaredPrivateProjects(t *testing.T, replicas int) topology.Store {
	t.Helper()
	declared := topology.Declared()
	row := slices.IndexFunc(declared, func(store topology.Store) bool {
		return store.Bucket != nil && store.Bucket.Bucket == topology.PrivateProjectsBucket
	})
	if row < 0 {
		t.Fatalf("the topology declares no bucket %s", topology.PrivateProjectsBucket)
	}
	store := declared[row]
	store.Bucket.Replicas = replicas
	return store
}

func TestCreateMakesTheBucketOfPrivateProjectsAsTheTopologyDeclaresIt(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	const bucket = topology.PrivateProjectsBucket
	for _, hub := range []struct {
		name, replicas, created string
		copies                  int
	}{
		{"one server", "1", "created " + bucket + " (1 copies)", 1},
		{"a cluster", "3", "created " + bucket + " (3 copies)", 3},
	} {
		t.Run(hub.name, func(t *testing.T) {
			var uri string
			if hub.copies == 1 {
				_, uri = testnats.Start(t)
			} else {
				uri = testnats.StartCluster(t, hub.copies).Servers[0].URL()
			}
			conn, js := jetStream(t, uri)
			args := []string{"create", "--nats", uri, "--bucket", bucket, "--replicas", hub.replicas}
			code, stdout, stderr := runCreate(t, args...)
			if code != 0 || !strings.HasPrefix(stdout, hub.created) || stderr != "" {
				t.Fatalf("create = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, hub.created, stdout, stderr)
			}

			stores := []topology.Store{declaredPrivateProjects(t, hub.copies)}
			differences, err := reconcile.Check(testwait.Context(t), conn, stores)
			if err != nil || len(differences) != 0 {
				t.Fatalf("topology check finds %v (%v) in the bucket that create made, want nothing", differences, err)
			}
			kv, err := js.KeyValue(bucket)
			if err != nil {
				t.Fatalf("open %s: %v", bucket, err)
			}
			if _, err := kv.Put("PRIV", []byte("private")); err != nil {
				t.Fatalf("write a project: %v", err)
			}
			before := streamOf(t, js, bucket)
			changes, err := reconcile.Apply(testwait.Context(t), conn, stores)
			if err != nil || len(changes) != 0 {
				t.Fatalf("topology apply makes the changes %v (%v) to the bucket that create made, want none", changes, err)
			}

			code, stdout, stderr = runCreate(t, args...)
			if want := bucket + " present at " + hub.replicas + " copies with its own configuration: left as it is\n"; code != 0 || stdout != want || stderr != "" {
				t.Fatalf("the create again = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
			}
			assertUnchanged(t, js, bucket, before)
		})
	}
}

func TestCreateLeavesABucketOfPrivateProjectsThatIsNotTheDeclaredOne(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	uri, js := server(t)
	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: topology.PrivateProjectsBucket, History: 5, Storage: natsgo.FileStorage}); err != nil {
		t.Fatalf("make the other bucket: %v", err)
	}
	before := streamOf(t, js, topology.PrivateProjectsBucket)
	code, stdout, stderr := runCreate(t, "create", "--nats", uri, "--bucket", topology.PrivateProjectsBucket, "--bucket", bus.RoleClaimBucket)
	if want := "differs: KV_" + topology.PrivateProjectsBucket + ": history 5, want 1"; code != 1 || stdout != "" || !strings.Contains(stderr, want) {
		t.Fatalf("create = %d, want 1 naming %q\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	assertUnchanged(t, js, topology.PrivateProjectsBucket, before)
	if _, err := js.StreamInfo("KV_" + bus.RoleClaimBucket); err == nil {
		t.Fatalf("the refused create made KV_%s", bus.RoleClaimBucket)
	}
}

func TestOnlyANamedCreateTakesTheBucketOfPrivateProjects(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	uri, js := server(t)
	if code, stdout, stderr := runCreate(t, "create", "--nats", uri); code != 0 {
		t.Fatalf("create of every copied bucket = %d\n%s%s", code, stdout, stderr)
	}
	if _, err := js.StreamInfo("KV_" + topology.PrivateProjectsBucket); err == nil {
		t.Fatalf("a create that names no bucket made %s, which no listener copies", topology.PrivateProjectsBucket)
	}
	code, stdout, stderr := runCreate(t, "check", "--nats", uri, "--this-machine", "--bucket", topology.PrivateProjectsBucket)
	if want := topology.PrivateProjectsBucket + " is no bucket a listener copies"; code != 2 || !strings.Contains(stderr, want) {
		t.Fatalf("check of %s = %d, want the usage error %q\nstdout: %s\nstderr: %s", topology.PrivateProjectsBucket, code, want, stdout, stderr)
	}
}
