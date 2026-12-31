package buckets

import (
	"errors"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
)

func privateProjectKeys(t *testing.T, js natsgo.JetStreamContext) []string {
	t.Helper()
	bucket, err := js.KeyValue(bus.PrivateProjectsBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.PrivateProjectsBucket, err)
	}
	keys, err := bucket.Keys()
	if errors.Is(err, natsgo.ErrNoKeysFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("list %s: %v", bus.PrivateProjectsBucket, err)
	}
	slices.Sort(keys)
	return keys
}

// TestCreateFinishesAnEmptyPrivateProjectsListOnlyInAnEmptyBucket: on a hub that no Dispatch serves,
// create with --empty-private-projects makes envoy_private_projects and writes its completion marker
// alone. A run after it, and a run over a bucket where Dispatch wrote a project's key, write nothing.
func TestCreateFinishesAnEmptyPrivateProjectsListOnlyInAnEmptyBucket(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	t.Run("no bucket", func(t *testing.T) {
		uri, js := server(t)
		code, stdout, stderr := runCreate(t, "create", "--nats", uri, "--bucket", bus.KnownSessionBucket, "--empty-private-projects")
		if code != 0 || stderr != "" || !strings.Contains(stdout, "created "+bus.PrivateProjectsBucket+" (1 copies)\n") ||
			!strings.HasSuffix(stdout, "wrote in "+bus.PrivateProjectsBucket+" a finished list that names no private project\n") {
			t.Fatalf("create with --empty-private-projects = %d, want 0, the bucket made and the list written\nstdout: %s\nstderr: %s", code, stdout, stderr)
		}
		if keys := privateProjectKeys(t, js); !slices.Equal(keys, []string{bus.PrivateProjectsSyncedKey}) {
			t.Fatalf("%s holds %v, want its completion marker alone", bus.PrivateProjectsBucket, keys)
		}
		before := streamOf(t, js, bus.PrivateProjectsBucket)
		code, stdout, stderr = runCreate(t, "create", "--nats", uri, "--bucket", bus.KnownSessionBucket, "--empty-private-projects")
		if want := bus.PrivateProjectsBucket + " holds 1 messages, a list that Dispatch or an earlier run wrote: left as it is, and nothing is written\n"; code != 0 || stderr != "" || !strings.HasSuffix(stdout, want) {
			t.Fatalf("a second create = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
		}
		assertUnchanged(t, js, bus.PrivateProjectsBucket, before)
	})
	t.Run("a list Dispatch wrote", func(t *testing.T) {
		uri, js := server(t)
		if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
			t.Fatal(err)
		}
		bucket, err := js.KeyValue(bus.PrivateProjectsBucket)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bucket.Put("PRIV", []byte("private")); err != nil {
			t.Fatal(err)
		}
		before := streamOf(t, js, bus.PrivateProjectsBucket)
		code, stdout, stderr := runCreate(t, "create", "--nats", uri, "--bucket", bus.KnownSessionBucket, "--empty-private-projects")
		if want := bus.PrivateProjectsBucket + " holds 1 messages, a list that Dispatch or an earlier run wrote: left as it is, and nothing is written\n"; code != 0 || stderr != "" || !strings.HasSuffix(stdout, want) {
			t.Fatalf("create over Dispatch's list = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
		}
		assertUnchanged(t, js, bus.PrivateProjectsBucket, before)
		if keys := privateProjectKeys(t, js); !slices.Equal(keys, []string{"PRIV"}) {
			t.Fatalf("%s holds %v after the run, want Dispatch's PRIV alone", bus.PrivateProjectsBucket, keys)
		}
	})
	t.Run("not create's", func(t *testing.T) {
		uri, js := server(t)
		for _, args := range [][]string{
			{"check", "--nats", uri, "--this-machine", "--empty-private-projects"},
			{"create", "--nats", uri, "--break-glass", "--operator", "me", "--bucket", bus.SessionBucket, "--empty-private-projects"},
		} {
			code, stdout, stderr := runCreate(t, args...)
			if want := "--empty-private-projects is create's alone, without --break-glass"; code != 2 || !strings.Contains(stderr, want) {
				t.Errorf("%s with --empty-private-projects = %d, want the usage error %q\n%s%s", args[0], code, want, stdout, stderr)
			}
		}
		if _, err := js.StreamInfo("KV_" + bus.PrivateProjectsBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Fatalf("a run refused as a usage error made KV_%s: %v", bus.PrivateProjectsBucket, err)
		}
	})
}
