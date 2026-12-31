package buckets

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/infra/core"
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

// TestCreateWithPrivateProjectsBucketMakesTheBucketAndWritesNothing: create with
// --private-projects-bucket, alone or beside --empty-private-projects=false as the single-node compose
// file passes them for a Dispatch beside the hub, makes envoy_private_projects where it is absent and
// writes nothing in it. A run after Dispatch wrote a project's key leaves the bucket as it is and ends
// at 0. --empty-private-projects=false alone leaves the bucket absent, and the flag is create's alone,
// without --break-glass.
func TestCreateWithPrivateProjectsBucketMakesTheBucketAndWritesNothing(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	const created = "created " + bus.PrivateProjectsBucket + " (1 copies)\n"
	const present = bus.PrivateProjectsBucket + " present: left as it is, and nothing is written in it\n"
	for _, flags := range [][]string{
		{"--private-projects-bucket"},
		{"--private-projects-bucket", "--empty-private-projects=false"},
	} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			uri, js := server(t)
			run := func() (int, string, string) {
				t.Helper()
				return runCreate(t, append([]string{"create", "--nats", uri, "--bucket", bus.KnownSessionBucket}, flags...)...)
			}
			code, stdout, stderr := run()
			if code != 0 || stderr != "" || !strings.HasSuffix(stdout, created) {
				t.Fatalf("create with %v = %d, want 0 ending %q\nstdout: %s\nstderr: %s", flags, code, created, stdout, stderr)
			}
			if info := streamOf(t, js, bus.PrivateProjectsBucket); info.State.LastSeq != 0 {
				t.Fatalf("KV_%s after the run holds last sequence %d, want 0: nothing written", bus.PrivateProjectsBucket, info.State.LastSeq)
			}
			bucket, err := js.KeyValue(bus.PrivateProjectsBucket)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := bucket.Put("PRIV", []byte("private")); err != nil {
				t.Fatal(err)
			}
			before := streamOf(t, js, bus.PrivateProjectsBucket)
			code, stdout, stderr = run()
			if code != 0 || stderr != "" || !strings.HasSuffix(stdout, present) {
				t.Fatalf("create with %v over Dispatch's key = %d, want 0 ending %q\nstdout: %s\nstderr: %s", flags, code, present, stdout, stderr)
			}
			assertUnchanged(t, js, bus.PrivateProjectsBucket, before)
			if keys := privateProjectKeys(t, js); !slices.Equal(keys, []string{"PRIV"}) {
				t.Fatalf("%s holds %v after the run, want Dispatch's PRIV alone", bus.PrivateProjectsBucket, keys)
			}
		})
	}
	t.Run("--empty-private-projects=false alone", func(t *testing.T) {
		uri, js := server(t)
		code, stdout, stderr := runCreate(t, "create", "--nats", uri, "--bucket", bus.KnownSessionBucket, "--empty-private-projects=false")
		if code != 0 || stderr != "" || strings.Contains(stdout, bus.PrivateProjectsBucket) {
			t.Fatalf("create with --empty-private-projects=false = %d, want 0 naming no %s\nstdout: %s\nstderr: %s", code, bus.PrivateProjectsBucket, stdout, stderr)
		}
		if _, err := js.StreamInfo("KV_" + bus.PrivateProjectsBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Fatalf("create with --empty-private-projects=false made KV_%s: %v", bus.PrivateProjectsBucket, err)
		}
	})
	t.Run("not create's", func(t *testing.T) {
		uri, js := server(t)
		for _, args := range [][]string{
			{"check", "--nats", uri, "--this-machine", "--private-projects-bucket"},
			{"create", "--nats", uri, "--break-glass", "--operator", "me", "--bucket", bus.SessionBucket, "--private-projects-bucket"},
		} {
			code, stdout, stderr := runCreate(t, args...)
			if want := "--private-projects-bucket is create's alone, without --break-glass"; code != 2 || !strings.Contains(stderr, want) {
				t.Errorf("%s with --private-projects-bucket = %d, want the usage error %q\n%s%s", args[0], code, want, stdout, stderr)
			}
		}
		if _, err := js.StreamInfo("KV_" + bus.PrivateProjectsBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Fatalf("a run refused as a usage error made KV_%s: %v", bus.PrivateProjectsBucket, err)
		}
	})
}

// grantedBut renders the hub's users: the run's user, whose nkey is public, may publish to every
// subject but each of refused and subscribe to every subject, and the test's own watcher may do
// both everywhere.
func grantedBut(t *testing.T, public, watcher string, refused ...string) string {
	t.Helper()
	everything := core.Rules{Allow: []string{">"}}
	publish := core.Rules{Allow: []string{">"}, Deny: refused}
	config, err := core.Authorization{Users: []core.User{
		{Name: "run", NKey: public, Publish: &publish, Subscribe: &everything, HasSeed: true},
		{Name: "watcher", NKey: watcher, Publish: &everything, Subscribe: &everything},
	}, NoAuthUser: "watcher"}.Render(nil)
	if err != nil {
		t.Fatalf("render the hub's users: %v", err)
	}
	return config
}

// TestEmptyPrivateProjectsEndsByTheRunsOneDeadline: create's read and create of
// KV_envoy_private_projects, which the user's grant refuses, are sent again every refusalRetry only
// up to the deadline that the copied bucket's sends had, refusalWait after the run's connection is
// up, on that one connection. The grant refuses the copied bucket's read for 60 seconds, then the
// private-projects bucket's read for 60 more, then its create: the run sends its last create 175
// seconds after its start and fails naming that refusal, and the bucket is not made. Each refusal
// reaches the run as bus.ErrPublishDenied through the connection's own JetStream context (nc.JS()),
// or the run would wait out each request's own timeout and arm no retry.
func TestEmptyPrivateProjectsEndsByTheRunsOneDeadline(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Time{})
	seed, public := testnats.User(t)
	_, watcher := testnats.User(t)
	known, private := "KV_"+bus.KnownSessionBucket, "KV_"+bus.PrivateProjectsBucket
	readPrivate, createPrivate := "$JS.API.STREAM.INFO."+private, "$JS.API.STREAM.CREATE."+private
	server, uri := testnats.StartConfig(t, grantedBut(t, public, watcher, "$JS.API.STREAM.INFO."+known, readPrivate, createPrivate), []string{"-js"}, true)
	_, js := jetStream(t, uri)

	stdout, stderr := &syncBuffer{}, &syncBuffer{}
	done := startCreate(t, t.Context(), fake, testnats.SeedOnly(seed), stdout, stderr, "create", "--bucket", bus.KnownSessionBucket, "--empty-private-projects", "--nats", uri)
	start := fake.Now()
	end := start.Add(refusalWait)
	grants := map[time.Time][]string{
		start.Add(60 * time.Second):  {readPrivate, createPrivate},
		start.Add(120 * time.Second): {createPrivate},
	}
	for next := start.Add(refusalRetry); next.Before(end); next = next.Add(refusalRetry) {
		fake.AwaitArmedAt(t, "the next send of a request that the grant refuses", next)
		if refused, ok := grants[next]; ok {
			if err := server.Reload(t, grantedBut(t, public, watcher, refused...)); err != nil {
				t.Fatalf("reload with the grant refusing %v: %v", refused, err)
			}
		}
		fake.Set(next)
	}
	code := testwait.Receive(t, "the run to end by its one deadline, "+refusalWait.String()+" after its start", done)
	if code != 1 || !strings.Contains(stdout.String(), "created "+bus.KnownSessionBucket) ||
		!strings.Contains(stderr.String(), "envoy-infra buckets create: create "+private+": ") ||
		!strings.Contains(stderr.String(), `Permissions Violation for Publish to "`+createPrivate+`"`) {
		t.Fatalf("the run = %d, want 1 failing the refused create of %s after it made %s\nstdout: %s\nstderr: %s", code, private, bus.KnownSessionBucket, stdout, stderr)
	}
	for _, what := range []string{"read " + known, "read " + private, "create " + private} {
		if lines := strings.Count(stderr.String(), what+": refused under this user's grant"); lines != 1 {
			t.Errorf("the run wrote %d lines saying %s is refused, want 1\n%s", lines, what, stderr)
		}
	}
	if _, err := js.StreamInfo(private); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the run made %s although the grant refused its create: %v", private, err)
	}
}
