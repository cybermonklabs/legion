package buckets

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/topology"
)

const (
	oldMachine    = "box-1"
	unknownBucket = "envoy_unknown"
)

var oldSessions = []string{"s-ses_one", "s-ses_two", "session~0Aa1Bb2Cc3Dd4Ee5Ff6Gg7"}

func leaveOldPath(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	for i, bucket := range append(topology.RetiredBuckets(), bus.LegionAgentBucket, legiontasks.Bucket, unknownBucket) {
		kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket})
		if err != nil {
			t.Fatalf("make %s: %v", bucket, err)
		}
		for key := range i + 1 {
			if _, err := kv.Put(fmt.Sprintf("key-%d", key), []byte("held")); err != nil {
				t.Fatalf("write a key of %s: %v", bucket, err)
			}
		}
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}}); err != nil {
		t.Fatalf("make the log: %v", err)
	}
	if _, err := js.Publish("notifications.envoy.session.ses_one", []byte("held")); err != nil {
		t.Fatalf("store a message in the log: %v", err)
	}
	repairs := bus.ListenerCIRepairsDurableConfig()
	consumers := []*natsgo.ConsumerConfig{&repairs,
		{Durable: bus.DispatchDeliveryDurable, AckPolicy: natsgo.AckExplicitPolicy},
		{Durable: bus.ListenerDurable(oldMachine), AckPolicy: natsgo.AckExplicitPolicy, DeliverSubject: "_INBOX.old-listener", DeliverGroup: bus.ListenerQueue(oldMachine)},
	}
	for _, name := range oldSessions {
		consumers = append(consumers, &natsgo.ConsumerConfig{Durable: name, AckPolicy: natsgo.AckExplicitPolicy})
	}
	for _, config := range consumers {
		if _, err := js.AddConsumer(bus.Stream, config); err != nil {
			t.Fatalf("make the consumer %s: %v", config.Durable, err)
		}
	}
}

type heldStream struct {
	Created   time.Time
	Messages  uint64
	Consumers []string
}

func heldStreams(t *testing.T, conn *natsgo.Conn) map[string]heldStream {
	t.Helper()
	ctx := testwait.Context(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	held := map[string]heldStream{}
	streams := js.ListStreams(ctx)
	for info := range streams.Info() {
		stream, err := js.Stream(ctx, info.Config.Name)
		if err != nil {
			t.Fatalf("read %s: %v", info.Config.Name, err)
		}
		names := stream.ConsumerNames(ctx)
		var consumers []string
		for name := range names.Name() {
			consumers = append(consumers, name)
		}
		slices.Sort(consumers)
		if err := names.Err(); err != nil {
			t.Fatalf("list the consumers of %s: %v", info.Config.Name, err)
		}
		held[info.Config.Name] = heldStream{Created: info.Created, Messages: info.State.Msgs, Consumers: consumers}
	}
	if err := streams.Err(); err != nil {
		t.Fatalf("list the streams: %v", err)
	}
	return held
}

func withoutTheOldPath(held map[string]heldStream) map[string]heldStream {
	left := maps.Clone(held)
	for _, stream := range prefixed(topology.RetiredBuckets()) {
		delete(left, stream)
	}
	log := left[bus.Stream]
	log.Consumers = []string{bus.DispatchDeliveryDurable, bus.ListenerCIRepairsDurable}
	left[bus.Stream] = log
	return left
}

func wantHeld(t *testing.T, conn *natsgo.Conn, when string, want map[string]heldStream) {
	t.Helper()
	if held := heldStreams(t, conn); !reflect.DeepEqual(held, want) {
		t.Fatalf("the hub %s holds\n%+v\nwant\n%+v", when, held, want)
	}
}

func runRetire(t *testing.T, uri string, args ...string) (int, string, string) {
	t.Helper()
	return runCreateWithEnv(t, testnats.SeedOnly(""), append([]string{"retire", "--nats", uri}, args...)...)
}

const nothingLeft = "nothing is left to delete: this hub holds no store and no consumer of the listener's old path\n"

type hubUse struct {
	name, stream, says string
	start              func(*testing.T, *natsgo.Conn)
}

func bucketWatch(bucket string) hubUse {
	stream := "KV_" + bucket
	return hubUse{"a watcher on " + bucket, stream, "in use: " + stream + ": a program is bound to the consumer ", func(t *testing.T, conn *natsgo.Conn) {
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("jetstream: %v", err)
		}
		kv, err := js.KeyValue(bucket)
		if err != nil {
			t.Fatalf("open %s: %v", bucket, err)
		}
		if _, err := kv.WatchAll(); err != nil {
			t.Fatalf("watch %s: %v", bucket, err)
		}
	}}
}

func waitingPull(consumer string) hubUse {
	return hubUse{"a pull on " + consumer, bus.Stream, "in use: " + bus.Stream + ": 1 pulls wait on the consumer " + consumer + "\n", func(t *testing.T, conn *natsgo.Conn) {
		inbox := conn.NewInbox()
		if _, err := conn.SubscribeSync(inbox); err != nil {
			t.Fatalf("subscribe the pull's inbox: %v", err)
		}
		if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+consumer, inbox, []byte(`{"batch":100,"expires":600000000000}`)); err != nil {
			t.Fatalf("pull on %s: %v", consumer, err)
		}
	}}
}

func boundListener() hubUse {
	consumer := bus.ListenerDurable(oldMachine)
	return hubUse{"a listener bound to " + consumer, bus.Stream, "in use: " + bus.Stream + ": a program is bound to the consumer " + consumer + "\n", func(t *testing.T, conn *natsgo.Conn) {
		if _, err := conn.QueueSubscribeSync("_INBOX.old-listener", bus.ListenerQueue(oldMachine)); err != nil {
			t.Fatalf("subscribe as the old listener: %v", err)
		}
	}}
}

func awaitUse(t *testing.T, conn *natsgo.Conn, use hubUse, want bool) {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	testwait.Until(t, fmt.Sprintf("%s to show as in use: %t", use.name, want), func() (string, bool) {
		ctx := testwait.Context(t)
		stream, err := js.Stream(ctx, use.stream)
		if err != nil {
			return err.Error(), false
		}
		used := false
		consumers := stream.ListConsumers(ctx)
		for info := range consumers.Info() {
			used = used || info.PushBound || info.NumWaiting > 0
		}
		return fmt.Sprintf("in use %t, error %v", used, consumers.Err()), consumers.Err() == nil && used == want
	})
}

func TestRetireDeletesWhatTheOldPathLeftAndNothingElse(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn, js := jetStream(t, uri)
	leaveOldPath(t, js)
	serving := testnats.Connect(t, uri)
	t.Cleanup(serving.Close)
	for _, use := range []hubUse{bucketWatch(bus.LegionAgentBucket), waitingPull(bus.ListenerCIRepairsDurable)} {
		use.start(t, serving)
		awaitUse(t, conn, use, true)
	}
	before := heldStreams(t, conn)

	var streams, deleted strings.Builder
	for i, stream := range prefixed(topology.RetiredBuckets()) {
		fmt.Fprintf(&streams, "%s: %d messages\n", stream, i+1)
		fmt.Fprintf(&deleted, "deleted %s (%d messages)\n", stream, i+1)
	}
	code, stdout, stderr := runRetire(t, uri)
	want := streams.String() + bus.Stream + ": 2 consumers s-*\n" + bus.Stream + ": 1 consumers session~*\n" + bus.Stream + ": 1 consumers listener-<machine>\n" +
		fmt.Sprintf("nothing is deleted: --apply would delete these %d streams and 4 consumers\n", len(topology.RetiredBuckets()))
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("retire = %d, want 0 and\n%s\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	wantHeld(t, conn, "after the run without --apply", before)

	left := withoutTheOldPath(before)
	if len(left) != 4 {
		t.Fatalf("the fixture leaves %d streams, want the log and three buckets: %+v", len(left), left)
	}
	code, stdout, stderr = runRetire(t, uri, "--apply")
	want = deleted.String() + "deleted 2 consumers s-* of " + bus.Stream + "\ndeleted 1 consumers session~* of " + bus.Stream + "\ndeleted 1 consumers listener-<machine> of " + bus.Stream + "\n"
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("retire --apply = %d, want 0 and\n%s\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	wantHeld(t, conn, "after --apply", left)

	for _, args := range [][]string{{"--apply"}, nil} {
		if code, stdout, stderr := runRetire(t, uri, args...); code != 0 || stdout != nothingLeft || stderr != "" {
			t.Fatalf("retire %v again = %d, want 0 and %q\nstdout: %s\nstderr: %s", args, code, nothingLeft, stdout, stderr)
		}
	}
	wantHeld(t, conn, "after the second --apply", left)
}

func TestRetireOfAHubThatHoldsNothingSucceeds(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	if code, stdout, stderr := runRetire(t, uri, "--apply"); code != 0 || stdout != nothingLeft || stderr != "" {
		t.Fatalf("retire --apply of an empty hub = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, nothingLeft, stdout, stderr)
	}
}

func TestRetireDeletesNothingWhileSomethingIsInUse(t *testing.T) {
	t.Parallel()
	retiredBuckets := topology.RetiredBuckets()
	for _, use := range []hubUse{
		bucketWatch(retiredBuckets[0]),
		bucketWatch(retiredBuckets[len(retiredBuckets)-1]),
		waitingPull(oldSessions[1]),
		waitingPull(oldSessions[2]),
		boundListener(),
	} {
		t.Run(use.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			conn, js := jetStream(t, uri)
			leaveOldPath(t, js)
			user := testnats.Connect(t, uri)
			t.Cleanup(user.Close)
			use.start(t, user)
			awaitUse(t, conn, use, true)
			before := heldStreams(t, conn)

			code, stdout, stderr := runRetire(t, uri, "--apply")
			if code != 1 || stdout != "" || !strings.Contains(stderr, "refused: something still uses what it deletes, and nothing is deleted") ||
				strings.Count(stderr, "in use: ") != 1 || !strings.Contains(stderr, use.says) || !strings.Contains(stderr, stopItsReaders) {
				t.Errorf("retire --apply beside %s = %d, want 1 naming %q alone and what to stop\nstdout: %s\nstderr: %s", use.name, code, use.says, stdout, stderr)
			}
			wantHeld(t, conn, "after the refused --apply", before)
			code, stdout, stderr = runRetire(t, uri)
			if code != 0 || stderr != "" || !strings.Contains(stdout, "nothing is deleted: --apply would refuse") || !strings.Contains(stdout, use.says) {
				t.Errorf("retire beside %s = %d, want 0 saying that --apply would refuse, for %q\nstdout: %s\nstderr: %s", use.name, code, use.says, stdout, stderr)
			}
			wantHeld(t, conn, "after the run without --apply", before)

			user.Close()
			awaitUse(t, conn, use, false)
			if code, stdout, stderr := runRetire(t, uri, "--apply"); code != 0 {
				t.Fatalf("retire --apply once %s ended = %d\nstdout: %s\nstderr: %s", use.name, code, stdout, stderr)
			}
			wantHeld(t, conn, "after --apply", withoutTheOldPath(before))
		})
	}
}

type stopAfterLine struct {
	strings.Builder
	stop context.CancelFunc
}

func (w *stopAfterLine) Write(p []byte) (int, error) {
	w.stop()
	return w.Builder.Write(p)
}

func TestAnInterruptedRetireFinishesAtTheNextRun(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn, js := jetStream(t, uri)
	leaveOldPath(t, js)
	before := heldStreams(t, conn)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stdout := &stopAfterLine{stop: cancel}
	var stderr strings.Builder
	run, client := noProof(t)
	code := command(ctx, clock.Real(), testnats.SeedOnly(""), []string{"retire", "--nats", uri, "--apply"}, stdout, &stderr, run, client)
	first := "KV_" + topology.RetiredBuckets()[0]
	if want := "deleted " + first + " (1 messages)\n"; code != 1 || stdout.String() != want || !strings.Contains(stderr.String(), "what it had not deleted yet stays: run it again") {
		t.Fatalf("retire --apply stopped after its first delete = %d, want 1 and %q\nstdout: %s\nstderr: %s", code, want, stdout.String(), stderr.String())
	}
	cut := maps.Clone(before)
	delete(cut, first)
	wantHeld(t, conn, "after the interrupted --apply", cut)
	if code, stdout, stderr := runRetire(t, uri, "--apply"); code != 0 || strings.Contains(stdout, first+" ") {
		t.Fatalf("retire --apply after the interrupted one = %d, want 0 with no word of %s\nstdout: %s\nstderr: %s", code, first, stdout, stderr)
	}
	wantHeld(t, conn, "after the next --apply", withoutTheOldPath(before))
}

func TestRetireReadsEveryPageOfTheLogsConsumers(t *testing.T) {
	t.Parallel()
	const serverPage, old = 256, 300
	_, uri := testnats.Start(t)
	conn, js := jetStream(t, uri)
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}}); err != nil {
		t.Fatalf("make the log: %v", err)
	}
	last := ""
	for i := range old {
		last = fmt.Sprintf("s-ses_%03d", i)
		if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: last, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
			t.Fatalf("make the consumer %s: %v", last, err)
		}
	}
	if old <= serverPage {
		t.Fatalf("%d consumers fit the server's page of %d", old, serverPage)
	}
	user := testnats.Connect(t, uri)
	t.Cleanup(user.Close)
	use := waitingPull(last)
	use.start(t, user)
	awaitUse(t, conn, use, true)
	if code, stdout, stderr := runRetire(t, uri, "--apply"); code != 1 || !strings.Contains(stderr, use.says) {
		t.Fatalf("retire --apply beside %s, on the second page = %d, want 1 naming it\nstdout: %s\nstderr: %s", use.name, code, stdout, stderr)
	}
	user.Close()
	awaitUse(t, conn, use, false)
	if code, stdout, stderr := runRetire(t, uri, "--apply"); code != 0 || stdout != fmt.Sprintf("deleted %d consumers s-* of %s\n", old, bus.Stream) {
		t.Fatalf("retire --apply of %d consumers = %d\nstdout: %s\nstderr: %s", old, code, stdout, stderr)
	}
	if left := heldStreams(t, conn)[bus.Stream].Consumers; len(left) != 0 {
		t.Fatalf("the log after --apply holds the consumers %v, want none", left)
	}
}

type cannedLists struct {
	pages []string
	asked []string
}

func (c *cannedLists) RequestWithContext(_ context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	c.asked = append(c.asked, subject+" "+string(data))
	page := c.pages[0]
	c.pages = c.pages[1:]
	return &natsgo.Msg{Data: []byte(page)}, nil
}

func listPage(total int, missing []string, names ...string) string {
	type consumer struct {
		Name string `json:"name"`
	}
	consumers := []consumer{}
	for _, name := range names {
		consumers = append(consumers, consumer{name})
	}
	page, _ := json.Marshal(map[string]any{"total": total, "consumers": consumers, "missing": missing})
	return string(page)
}

func TestAConsumerListThatDoesNotAddUpIsNoList(t *testing.T) {
	t.Parallel()
	moved := []string{listPage(3, nil, "a", "b"), listPage(3, nil, "c", "d")}
	for _, c := range []struct {
		name  string
		pages []string
		want  []string
		says  string
	}{
		{"whole in two pages", []string{listPage(3, nil, "a", "b"), listPage(3, nil, "b", "c")}, []string{"a", "b", "c"}, ""},
		{"none", []string{listPage(0, nil)}, nil, ""},
		{"a consumer whose server did not answer", []string{listPage(2, []string{"b"}, "a")}, nil, "the servers did not say whether these are in use: b"},
		{"a page that starts after a consumer that moved, then a whole read", append(slices.Clone(moved), listPage(1, nil, "a")), []string{"a"}, ""},
		{"another total on the second page, then a whole read", []string{listPage(3, nil, "a", "b"), listPage(4, nil, "b", "c"), listPage(1, nil, "a")}, []string{"a"}, ""},
		{"never whole", slices.Concat(moved, moved, moved), nil, "they changed during each of 3 reads"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			lists := &cannedLists{pages: c.pages}
			r := retirement{clock: clock.Real(), stderr: os.Stderr, api: lists, deadline: time.Now()}
			consumers, err := r.consumersOf(t.Context(), bus.Stream)
			var names []string
			for _, consumer := range consumers {
				names = append(names, consumer.Name)
			}
			if !slices.Equal(names, c.want) || (err == nil) != (c.says == "") || err != nil && !strings.Contains(err.Error(), c.says) || len(lists.pages) != 0 {
				t.Fatalf("the list = %v, %v; want %v and an error saying %q; asked %v, %d pages left", names, err, c.want, c.says, lists.asked, len(lists.pages))
			}
		})
	}
}

func TestRetireNamesNoStoreThatThisReleaseKeeps(t *testing.T) {
	t.Parallel()
	kept := append(bus.ListenerBuckets(), append(bus.CopiedBuckets(), legiontasks.Bucket)...)
	for _, bucket := range topology.RetiredBuckets() {
		if slices.Contains(kept, bucket) {
			t.Errorf("retire deletes %s, which a program of this release keeps", bucket)
		}
		if servers, err := topology.ServersOf("KV_" + bucket); err == nil {
			t.Errorf("retire deletes %s, which this release places on the servers %d", bucket, servers)
		}
	}
}

func TestRetireTakesItsOwnFlagsAlone(t *testing.T) {
	t.Parallel()
	const nowhere = "nats://127.0.0.1:1"
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"retire", "--nats", nowhere, "--bucket", "envoy_roles"}, "leave --bucket off"},
		{[]string{"retire", "--nats", nowhere, "--break-glass", "--operator", "op", "--apply"}, "leave --break-glass and --operator off"},
		{[]string{"create", "--nats", nowhere, "--apply"}, "--apply is retire's alone"},
		{[]string{"check", "--nats", nowhere, "--host", "box-1", "--apply"}, "--apply is retire's alone"},
		{[]string{"retire", "--apply"}, "--nats is required"},
	} {
		if code, stdout, stderr := runCreateWithEnv(t, testnats.SeedOnly(""), c.args...); code != 2 || stdout != "" || !strings.Contains(stderr, c.says) {
			t.Errorf("%q = %d, want the usage error %q\nstdout: %s\nstderr: %s", c.args, code, c.says, stdout, stderr)
		}
	}
}
