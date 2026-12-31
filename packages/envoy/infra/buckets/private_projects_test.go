package buckets

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
// create with --empty-private-projects writes the completion marker alone in an envoy_private_projects
// that has never held a message, making the bucket where it is absent. A run after it leaves the
// marker as it is and ends at 0, and so does a run over a list that a Dispatch beside the hub
// finished. A bucket without a completion marker whose value is a time, one with a project's key
// alone above all, refuses the run, and nothing is written in it.
func TestCreateFinishesAnEmptyPrivateProjectsListOnlyInAnEmptyBucket(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	const wrote = "wrote in " + bus.PrivateProjectsBucket + " its completion marker alone, a finished list that names no private project\n"
	const kept = bus.PrivateProjectsBucket + " holds its completion marker alone, a finished list that names no private project: left as it is\n"
	run := func(t *testing.T, uri string) (int, string, string) {
		t.Helper()
		return runCreate(t, "create", "--nats", uri, "--bucket", bus.KnownSessionBucket, "--empty-private-projects")
	}
	t.Run("no bucket, and a run again", func(t *testing.T) {
		uri, js := server(t)
		code, stdout, stderr := run(t, uri)
		if code != 0 || stderr != "" || !strings.Contains(stdout, "created "+bus.PrivateProjectsBucket+" (1 copies)\n") || !strings.HasSuffix(stdout, wrote) {
			t.Fatalf("create with --empty-private-projects = %d, want 0, the bucket made and the marker written\nstdout: %s\nstderr: %s", code, stdout, stderr)
		}
		if keys := privateProjectKeys(t, js); !slices.Equal(keys, []string{bus.PrivateProjectsSyncedKey}) {
			t.Fatalf("%s holds %v, want its completion marker alone", bus.PrivateProjectsBucket, keys)
		}
		before := streamOf(t, js, bus.PrivateProjectsBucket)
		code, stdout, stderr = run(t, uri)
		if code != 0 || stderr != "" || !strings.HasSuffix(stdout, kept) {
			t.Fatalf("a second create = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, kept, stdout, stderr)
		}
		assertUnchanged(t, js, bus.PrivateProjectsBucket, before)
	})
	t.Run("an untouched bucket", func(t *testing.T) {
		uri, js := server(t)
		if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := run(t, uri)
		if code != 0 || stderr != "" || strings.Contains(stdout, "created "+bus.PrivateProjectsBucket) || !strings.HasSuffix(stdout, wrote) {
			t.Fatalf("create over an untouched bucket = %d, want 0 and the marker written\nstdout: %s\nstderr: %s", code, stdout, stderr)
		}
		if keys := privateProjectKeys(t, js); !slices.Equal(keys, []string{bus.PrivateProjectsSyncedKey}) {
			t.Fatalf("%s holds %v, want its completion marker alone", bus.PrivateProjectsBucket, keys)
		}
	})
	for _, row := range []struct {
		name  string
		keys  map[string]string
		holds string
		want  []string
	}{
		{"a project's key", map[string]string{"PRIV": "private"}, "1 project keys, 0 other keys and no completion marker", []string{"PRIV"}},
		{"a marker that is no time", map[string]string{bus.PrivateProjectsSyncedKey: "private"}, "0 project keys, 0 other keys and a completion marker that does not count (the NATS server wrote it, or its value is no time)", []string{bus.PrivateProjectsSyncedKey}},
	} {
		t.Run(row.name, func(t *testing.T) {
			uri, js := server(t)
			if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
				t.Fatal(err)
			}
			bucket, err := js.KeyValue(bus.PrivateProjectsBucket)
			if err != nil {
				t.Fatal(err)
			}
			for key, value := range row.keys {
				if _, err := bucket.Put(key, []byte(value)); err != nil {
					t.Fatal(err)
				}
			}
			before := streamOf(t, js, bus.PrivateProjectsBucket)
			code, stdout, stderr := run(t, uri)
			if code != 1 || !strings.Contains(stderr, "holds "+row.holds+"; it is left as it is and nothing is written") ||
				!strings.Contains(stderr, "envoy-infra topology apply") || !strings.Contains(stderr, "Dispatch's sync") {
				t.Fatalf("create over a bucket with %s = %d, want 1 and a refusal naming what it holds and the way a hub with Dispatch gets its list\nstdout: %s\nstderr: %s", row.name, code, stdout, stderr)
			}
			assertUnchanged(t, js, bus.PrivateProjectsBucket, before)
			if keys := privateProjectKeys(t, js); !slices.Equal(keys, row.want) {
				t.Fatalf("%s holds %v after the run, want %v", bus.PrivateProjectsBucket, keys, row.want)
			}
		})
	}
	t.Run("a list that Dispatch finished", func(t *testing.T) {
		// A Dispatch beside the hub wrote a project's key and its completion marker: the list is
		// finished, so a later run leaves it as it is and ends at 0.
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
		if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
			t.Fatal(err)
		}
		before := streamOf(t, js, bus.PrivateProjectsBucket)
		const finished = bus.PrivateProjectsBucket + " holds a finished list, its completion marker with 1 project keys and 0 other keys: left as it is\n"
		code, stdout, stderr := run(t, uri)
		if code != 0 || stderr != "" || !strings.HasSuffix(stdout, finished) {
			t.Fatalf("create over a list that Dispatch finished = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, finished, stdout, stderr)
		}
		assertUnchanged(t, js, bus.PrivateProjectsBucket, before)
		if keys := privateProjectKeys(t, js); !slices.Equal(keys, []string{"PRIV", bus.PrivateProjectsSyncedKey}) {
			t.Fatalf("%s holds %v after the run, want PRIV and the marker", bus.PrivateProjectsBucket, keys)
		}
	})
	for _, written := range testnats.ServerWrites() {
		t.Run("a project's key and a marker that the server wrote as "+written.Name, func(t *testing.T) {
			// The marker holds a time but the NATS server wrote it, so a listener does not count it
			// (bus.PrivateProjectsMarker): the bucket holds no list a listener takes, and the run fails.
			uri, js := server(t)
			conn, _ := jetStream(t, uri)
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
			written.Write(t, conn, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, time.Now().UTC().Format(time.RFC3339Nano))
			before := streamOf(t, js, bus.PrivateProjectsBucket)
			code, stdout, stderr := run(t, uri)
			if code != 1 || !strings.Contains(stderr, "holds 1 project keys, 0 other keys and a completion marker that does not count") {
				t.Fatalf("create over a project's key and a marker that the server wrote = %d, want 1 and the refusal\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}
			assertUnchanged(t, js, bus.PrivateProjectsBucket, before)
		})
	}
	t.Run("a project's key after the read", func(t *testing.T) {
		// Dispatch writes its first project key between the run's read of an untouched stream and
		// its marker: the marker's expected last sequence of 0 refuses it, and the bucket keeps
		// Dispatch's key alone.
		uri, js := server(t)
		conn, _ := jetStream(t, uri)
		if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
			t.Fatal(err)
		}
		if info := streamOf(t, js, bus.PrivateProjectsBucket); info.State.LastSeq != 0 {
			t.Fatalf("UNKNOWN: the untouched stream's last sequence is %d, want 0", info.State.LastSeq)
		}
		bucket, err := js.KeyValue(bus.PrivateProjectsBucket)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bucket.Put("PRIV", []byte("private")); err != nil {
			t.Fatal(err)
		}
		before := streamOf(t, js, bus.PrivateProjectsBucket)
		var stdout, stderr strings.Builder
		if code := finishPrivateProjects(t.Context(), &stdout, &stderr, conn, js); code != 1 || !strings.Contains(stderr.String(), "holds 1 project keys, 0 other keys and no completion marker") {
			t.Fatalf("the marker after a project's key landed = %d, want 1 and the refusal\nstdout: %s\nstderr: %s", code, stdout.String(), stderr.String())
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

// TestAListenerTakesTheListThatCreateWritesForFinished: the list that create --empty-private-projects
// writes, its completion marker alone published into a stream that has never held a message, is read as a
// listener reads envoy_private_projects (privateProjects.read in cmd/listener): its completion marker
// counts (bus.PrivateProjectsMarker), and it names no project. Controls: the same read refuses a marker
// written by hand that holds no time, and each form of a marker that the NATS server wrote, and counts a
// marker by hand that holds a time again.
func TestAListenerTakesTheListThatCreateWritesForFinished(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	_, uri := testnats.Start(t)
	conn, js := jetStream(t, uri)
	const wrote = "wrote in " + bus.PrivateProjectsBucket + " its completion marker alone"
	if code, stdout, stderr := runCreate(t, "create", "--nats", uri, "--bucket", bus.KnownSessionBucket, "--empty-private-projects"); code != 0 || stderr != "" || !strings.Contains(stdout, wrote) {
		t.Fatalf("create with --empty-private-projects = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, wrote, stdout, stderr)
	}
	read := func(what string) (found, counts bool, projects []string) {
		t.Helper()
		ctx := testwait.Context(t)
		kv, err := bus.OpenKeyValue(ctx, conn, js, bus.PrivateProjectsBucket)
		if err != nil {
			t.Fatalf("%s: open %s: %v", what, bus.PrivateProjectsBucket, err)
		}
		state, err := kv.ReadLeadersState(ctx)
		if err != nil {
			t.Fatalf("%s: read the state of %s from its stream's leader: %v", what, bus.PrivateProjectsBucket, err)
		}
		held, err := kv.HeldEntriesFrom(ctx, ">", state)
		if err != nil {
			t.Fatalf("%s: list %s: %v", what, bus.PrivateProjectsBucket, err)
		}
		found, counts = bus.PrivateProjectsMarker(held)
		for _, entry := range held.Entries {
			if entry.Key() != bus.PrivateProjectsSyncedKey {
				projects = append(projects, entry.Key())
			}
		}
		return found, counts, projects
	}
	requireCounts := func(what string) {
		t.Helper()
		if found, counts, projects := read(what); !found || !counts || len(projects) != 0 {
			t.Errorf("%s: the completion marker is found %t and counts %t, and the list names %v; want a marker that counts and no project", what, found, counts, projects)
		}
	}
	requireRefused := func(what string) {
		t.Helper()
		if found, counts, _ := read(what); !found || counts {
			t.Errorf("%s: the completion marker is found %t and counts %t, want found and refused", what, found, counts)
		}
	}
	requireCounts("the list that create wrote")
	bucket, err := js.KeyValue(bus.PrivateProjectsBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte("by hand")); err != nil {
		t.Fatal(err)
	}
	requireRefused("control: a marker by hand that holds no time")
	for _, written := range testnats.ServerWrites() {
		written.Write(t, conn, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, time.Now().UTC().Format(time.RFC3339Nano))
		requireRefused("control: a marker that the server wrote as " + written.Name)
	}
	if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
		t.Fatal(err)
	}
	requireCounts("control: a marker by hand that holds a time")
}
