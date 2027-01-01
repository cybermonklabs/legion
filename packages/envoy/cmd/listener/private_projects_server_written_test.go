package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func hubOfAGrantedListener(t *testing.T) (*testnats.Granted, *natsgo.Conn) {
	t.Helper()
	seed, public := testnats.User(t)
	grant := natsgrant.Listener("private-reader", natslayout.StoreAccountWords())
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: append(grant.Publish, natsgrant.PrivateProjectsRead()...), Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	client, err := bus.Connect([]string{hub.URL()}, bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	return hub, client.Connection()
}

func requireNoCallRefused(t *testing.T, hub *testnats.Granted) {
	t.Helper()
	for line := range strings.Lines(hub.Log()) {
		if strings.Contains(line, "Violation") {
			t.Errorf("the listener's grant refused a call: %s", line)
		}
	}
}

func dispatchsPass(t *testing.T, url string, says map[string]bus.ProjectPrivacy) func() {
	t.Helper()
	writer, err := bus.ConnectPrivateProjects([]string{url})
	if err != nil {
		t.Fatalf("connect Dispatch's writer: %v", err)
	}
	t.Cleanup(writer.Close)
	testwait.Eventually(t, "Dispatch's writer to connect", writer.Connected)
	return func() {
		t.Helper()
		if _, err := writer.Sync(testwait.Context(t), func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) {
			return says, nil
		}); err != nil {
			t.Fatalf("Dispatch's pass: %v", err)
		}
	}
}

// TestAListenerTakesNoEntryThatTheServerWrote: an entry of the NATS server stands under the name of a public
// project, of a private one and of none. Each of them counts as private, for a deletion too, until Dispatch's
// next pass. Where the server wrote the completion marker, or it holds no time, no list counts.
func TestAListenerTakesNoEntryThatTheServerWrote(t *testing.T) {
	t.Parallel()
	for _, written := range testnats.ServerWrites() {
		t.Run(written.Name, func(t *testing.T) {
			t.Parallel()
			hub, granted := hubOfAGrantedListener(t)
			conn := testnats.Connect(t, hub.AdminURL)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
				t.Fatalf("create %s: %v", bus.PrivateProjectsBucket, err)
			}
			bucket, err := js.KeyValue(bus.PrivateProjectsBucket)
			if err != nil {
				t.Fatal(err)
			}
			pass := dispatchsPass(t, hub.AdminURL, map[string]bus.ProjectPrivacy{"PRIV": {Explained: true, Newest: 5, NewestState: "committed"}})
			newReader := func() *privateProjects {
				return newPrivateProjects(func() *natsgo.Conn { return granted }, logging.New("test"))
			}
			reader := newReader()
			requireList := func(what string, want ...string) {
				t.Helper()
				reader.refresh(t.Context())
				if projects, ok := reader.current(); !ok || !slices.Equal(projects, want) {
					t.Errorf("%s: the listener reads %v as private (a list it may act on: %t), want %v", what, projects, ok, want)
				}
			}
			requireUnknown := func(what string) {
				t.Helper()
				cold := newReader()
				for whose, read := range map[string]*privateProjects{"a listener with a list": reader, "a listener that starts": cold} {
					read.refresh(t.Context())
					if projects, ok := read.current(); ok || read.unknown() != 1 || read.absent() != 0 {
						t.Errorf("%s: %s acts on %v (envoy_private_projects_absent %d), want no list and no absent bucket", what, whose, projects, read.absent())
					}
				}
			}
			pass()
			requireList("Dispatch's list", "PRIV")
			for _, key := range []string{"NONE", "PRIV", "PUB"} {
				written.Write(t, conn, bus.PrivateProjectsBucket, key, "5 committed")
			}
			requireList("beside the server's entries", "NONE", "PRIV", "PUB")
			pass()
			requireList("after Dispatch's next pass", "PRIV")
			written.Write(t, conn, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, time.Now().UTC().Format(time.RFC3339Nano))
			requireUnknown("the server's completion marker")
			pass()
			requireList("once Dispatch marked its list again", "PRIV")
			if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte("by hand")); err != nil {
				t.Fatal(err)
			}
			requireUnknown("a completion marker that holds no time")
			if _, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte("2026-12-21T00:00:00Z")); err != nil {
				t.Fatal(err)
			}
			requireList("a completion marker that a person wrote", "PRIV")
			requireNoCallRefused(t, hub)
		})
	}
}

// TestAListenerSaysOnceThatItFoundTheBucket: a completion marker that the server wrote stands between the
// bucket that no listing could count and Dispatch's first pass.
func TestAListenerSaysOnceThatItFoundTheBucket(t *testing.T) {
	t.Parallel()
	for _, provisioned := range []bool{false, true} {
		t.Run(fmt.Sprintf("bucket provisioned %t", provisioned), func(t *testing.T) {
			t.Parallel()
			hub, granted := hubOfAGrantedListener(t)
			conn := testnats.Connect(t, hub.AdminURL)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			logs := &logtest.Buffer{}
			reader := newPrivateProjects(func() *natsgo.Conn { return granted }, logging.NewWithWriter("test", logs))
			provision := func() {
				t.Helper()
				if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
					t.Fatalf("create %s: %v", bus.PrivateProjectsBucket, err)
				}
			}
			requireRead := func(what string, absent, unknown int64, found int) {
				t.Helper()
				reader.refresh(t.Context())
				if reader.absent() != absent || reader.unknown() != unknown {
					t.Errorf("%s: envoy_private_projects_absent %d and envoy_private_projects_unknown %d, want %d and %d", what, reader.absent(), reader.unknown(), absent, unknown)
				}
				if got := strings.Count(logs.String(), privateProjectsFoundLine); got != found {
					t.Errorf("%s: the log says %d times that the listener found the bucket, want %d:\n%s", what, got, found, logs.String())
				}
			}
			if provisioned {
				provision()
			}
			requireRead("before Dispatch's first pass", 1, 0, 0)
			if !provisioned {
				provision()
			}
			testnats.ServerWrites()[0].Write(t, conn, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, "")
			requireRead("beside the server's completion marker", 0, 1, 0)
			pass := dispatchsPass(t, hub.AdminURL, map[string]bus.ProjectPrivacy{"PRIV": {Explained: true, Newest: 5, NewestState: "committed"}})
			pass()
			requireRead("after Dispatch's first pass", 0, 0, 1)
			requireRead("at the read after that", 0, 0, 1)
		})
	}
}

// TestAListenerReadsTheListThatDispatch5930Wrote: the messages are those of the Dispatch release 59.3.0, which
// runs beside a newer listener for a while. Its deletion has an empty value and is a deletion all the same, for
// the listener and for a newer Dispatch's pass.
func TestAListenerReadsTheListThatDispatch5930Wrote(t *testing.T) {
	t.Parallel()
	hub, granted := hubOfAGrantedListener(t)
	js, err := testnats.Connect(t, hub.AdminURL).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("create %s: %v", bus.PrivateProjectsBucket, err)
	}
	publish := func(key, value string, header natsgo.Header) uint64 {
		t.Helper()
		stored, err := js.PublishMsg(&natsgo.Msg{Subject: "$KV.envoy_private_projects." + key, Data: []byte(value), Header: header})
		if err != nil {
			t.Fatalf("publish %s: %v", key, err)
		}
		return stored.Sequence
	}
	publish("PRIV", "private", nil)
	put := publish("GONE", "private", nil)
	deleted := publish("GONE", "", natsgo.Header{
		"KV-Operation":                        {"DEL"},
		"Nats-Expected-Last-Subject-Sequence": {strconv.FormatUint(put, 10)},
	})
	publish("synced", "2026-12-24T08:15:30.123456789Z", nil)
	reader := newPrivateProjects(func() *natsgo.Conn { return granted }, logging.New("test"))
	requireHeldBack := func(when string) {
		t.Helper()
		reader.refresh(t.Context())
		hold := &privateHold{source: reader}
		for project, want := range map[string]bool{"PRIV": true, "GONE": false} {
			if refused, err := hold.refuses(project); err != nil || refused != want {
				t.Errorf("%s: the listener holds %s back: %t (%v), want %t from a known list", when, project, refused, err, want)
			}
		}
	}
	requireHeldBack("beside Dispatch 59.3.0")
	dispatchsPass(t, hub.AdminURL, map[string]bus.ProjectPrivacy{"PRIV": {Explained: true, Newest: 5, NewestState: "committed"}})()
	requireHeldBack("after a newer Dispatch's pass")
	last, err := js.GetLastMsg("KV_envoy_private_projects", "$KV.envoy_private_projects.GONE")
	if err != nil || last.Sequence != deleted {
		t.Errorf("the newest message of GONE after the pass is %+v (%v), want the deletion at %d", last, err, deleted)
	}
	requireNoCallRefused(t, hub)
}
