//go:build odatrace

package intake

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/testnatsinprocess"
	envoytestwait "github.com/sjawhar/envoy/testwait"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The daemon's race regressions on the hooked nats-server (packages/envoy/scripts/forced-order.sh
// -C packages/daemon ./internal/intake/), on the in-process server testnats.StartInProcess runs.
// Each holds the server at one point and so forces an order the server's scheduling only sometimes
// produces, then checks what the daemon's next boot makes of it. Each runs its control first: the
// same order on fixed names, where it loses messages or fails the boot, so the hold is shown to
// reach what it is meant to. On main's code the treatment is that control, and fails.

// collisionOrder is one order of family 1 at the daemon's creation site, a missing current made
// again: the predecessor's state write is held at predecessor, the predecessor is deleted, and the
// daemon's next boot creates the replacement; when replacement is set, the replacement's own store
// is held there too until the predecessor's write has been released and has finished. control is
// what the order does to the fixed name made again on one copy and on an R1 cluster, and controlR3
// on R3, where the copy the write was held on is a follower made leader after the restart.
type collisionOrder struct {
	name        string
	predecessor testnatsinprocess.Point
	replacement testnatsinprocess.Point
	control     controlOutcome
	controlR3   controlOutcome
}

// controlOutcome is what an order does to the fixed name made again.
type controlOutcome int

const (
	// loses: the predecessor's floor 21 lands in the replacement's state, and after the restart
	// it delivers 22 to 30 of the 20 to 30 it was created at.
	loses controlOutcome = iota
	// refuses: the late write takes the replacement's o.dat.tmp, its create fails with 10012,
	// and the boot with it.
	refuses
	// delivers: the late write lands nothing the replacement serves from, and it delivers 20 to
	// 30. The order is a compatibility row where its control delivers.
	delivers
	// losesOrDelivers: either of the two, as the server's scheduling falls; any other delivery,
	// or a failed boot, fails the control.
	losesOrDelivers
)

var collisionOrders = []collisionOrder{
	// A compatibility row on R3: the follower's late write finishes with no error, and the
	// follower, made leader after the restart, has delivered 20 to 30 in one run and 22 to 30 in
	// another (hooked v2.15.1, fo4 and fo5 of the build-t5 report), so it is no race regression
	// there, and its treatment must still deliver 21 to 30.
	{name: "the predecessor's write held before its IO, released after the replacement's create", predecessor: testnatsinprocess.WritePreIO, control: loses, controlR3: losesOrDelivers},
	// Held before its rename, the predecessor's write has its o.dat.tmp in the directory the delete
	// removes, so its late rename fails and lands nothing, whichever name the replacement has: the
	// order is a compatibility row everywhere, both names delivering from their own start.
	{name: "the predecessor's write held before its rename, released after the replacement's create", predecessor: testnatsinprocess.WritePreRename, control: delivers, controlR3: delivers},
	{name: "the predecessor's write released before the replacement loads its state", predecessor: testnatsinprocess.WritePreIO, replacement: testnatsinprocess.StoreCreate, control: loses, controlR3: loses},
	// On R3 the boot opens and the consumer delivers from 20 (seen on the hooked v2.15.1): a
	// compatibility row there.
	{name: "the create-error order: the predecessor's write released while the replacement's waits to rename", predecessor: testnatsinprocess.WritePreIO, replacement: testnatsinprocess.WritePreRename, control: refuses, controlR3: delivers},
}

// collision is what one run of an order ended with: the third boot's error, and, when it opened,
// the stream sequences the wake consumer it selected delivers after a restart of the server.
type collision struct {
	boot      error
	delivered []uint64
}

// writeDone is the hooked server's report of a consumer state write that has finished.
const writeDone testnatsinprocess.Point = "write.done"

// ackFloorOf takes the events carrying a consumer state whose ack floor is floor.
func ackFloorOf(floor uint64) testnatsinprocess.Match {
	return testnatsinprocess.Where(fmt.Sprintf("ack floor %d", floor), func(e testnatsinprocess.Event) bool {
		return e.State != nil && e.State.AckFloor.Stream == floor
	})
}

// storeGeneration takes the events of the consumer file store of generation gen.
func storeGeneration(gen uint64) testnatsinprocess.Match {
	return testnatsinprocess.Where(fmt.Sprintf("store generation %d", gen), func(e testnatsinprocess.Event) bool { return e.Gen == gen })
}

// inProcessJetStream is a client of the in-process server at url, named for t and closed when t
// ends. It is no client of the package's shared server, so the shared server's leak check does
// not hold it.
func inProcessJetStream(t *testing.T, url string) jetstream.JetStream {
	t.Helper()
	conn, err := nats.Connect(url, nats.Name(t.Name()), nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond))
	if err != nil {
		t.Fatalf("connect to the in-process server: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("JetStream on the in-process server: %v", err)
	}
	return js
}

// ackThrough fetches name's next messages up to stream sequence through, acknowledging each and
// waiting for the server to take each acknowledgement. Its bind waits out a cluster's 10008 for up
// to bindBound (bindConsumer).
func ackThrough(t *testing.T, stream jetstream.Stream, name string, through uint64) {
	t.Helper()
	consumer, err := bindConsumer(context.Background(), stream, name, bindBound(t))
	if err != nil {
		t.Fatalf("bind %s: %v", name, err)
	}
	for {
		batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(5*time.Second))
		if err != nil {
			t.Fatalf("fetch from %s: %v", name, err)
		}
		var last uint64
		for msg := range batch.Messages() {
			metadata, err := msg.Metadata()
			if err != nil {
				t.Fatalf("read a message's metadata: %v", err)
			}
			if err := msg.DoubleAck(context.Background()); err != nil {
				t.Fatalf("ack stream sequence %d: %v", metadata.Sequence.Stream, err)
			}
			last = metadata.Sequence.Stream
		}
		if err := batch.Error(); err != nil {
			t.Fatalf("fetch from %s: %v", name, err)
		}
		if last == 0 {
			t.Fatalf("%s delivered nothing before stream sequence %d", name, through)
		}
		if last >= through {
			return
		}
	}
}

// topology is where a collision runs: one in-process server (servers 0), or a cluster of servers
// whose notification stream, and so the daemon's consumers, keep replicas copies. On R3 the held
// write is a follower's, and that follower is made the replacement's leader after the restart, so
// the copy the late write reached is the one that serves.
type topology struct {
	name     string
	servers  int
	replicas int
}

var topologies = []topology{{name: "one copy"}, {name: "an R1 cluster", servers: 3, replicas: 1}, {name: "R3", servers: 3, replicas: 3}}

// collide runs order on where with the daemon on spec, fresh saying whether spec names fresh
// names: the wake consumer A of a project acknowledges 1 to 20 of 30 messages, with the daemon's
// checkpoint at 20, as the daemon leaves it after applying message 20; the daemon boots again; A's
// state write carrying floor 21 is held at order.predecessor on one copy of A; A is deleted outside
// the daemon; the daemon boots a third time, which makes the wake consumer again, A's write is
// released and finishes, the servers restart on their stores, and the copy the write was held on
// serves the consumer made again.
func collide(t *testing.T, where topology, order collisionOrder, specFor func(jetstream.JetStream) ConsumerSpec, fresh bool) collision {
	t.Helper()
	for _, point := range []testnatsinprocess.Point{order.predecessor, order.replacement} {
		if point == "" {
			continue
		}
		if ok, why := point.Exists(); !ok {
			t.Skipf("the linked nats-server has no %s: %s", point, why)
		}
	}
	var (
		url     string
		servers []*testnatsinprocess.Server
		restart func()
	)
	if where.servers == 0 {
		server, serverURL := testnats.StartInProcess(t)
		url, servers = serverURL, []*testnatsinprocess.Server{server}
		restart = func() { server.Stop(t); server.Start(t) }
	} else {
		cluster := testnatsinprocess.StartCluster(t, where.servers)
		url, servers = cluster.URL(), cluster.Servers
		restart = func() {
			for _, server := range cluster.Servers {
				server.Stop(t)
			}
			for _, server := range cluster.Servers {
				server.Start(t)
			}
			cluster.AwaitReady(t)
		}
	}
	hooks := testnatsinprocess.Hook(t)
	js := inProcessJetStream(t, url)
	stream, _ := identifiedStreamOf(t, js, where.replicas)
	pool := migratedPool(t)
	if fresh {
		cutover(t, pool, consumernames.CutoverDone)
	}
	spec := specFor(js)
	wake := WakeConsumerName(spec.Project)
	current := func(pool *pgxpool.Pool) string {
		if fresh {
			return currentName(t, pool, wake)
		}
		return wake
	}
	ctx := context.Background()

	clustered := where.servers > 0
	bootAs(t, "the first boot", js, stream, pool, spec)
	awaitGroups(t, "after the first boot", stream, clustered, where.replicas)
	publishWakes(t, js, 30)
	predecessor := current(pool)
	ackThrough(t, stream, predecessor, 20)
	applied, err := stream.GetMsg(ctx, 20)
	if err != nil {
		t.Fatalf("read message 20: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, 20, $2)`,
		wake, applied.Time.Truncate(time.Microsecond)); err != nil {
		t.Fatalf("keep the checkpoint of message 20: %v", err)
	}
	bootAs(t, "the second boot", js, stream, pool, spec)
	awaitGroups(t, "after the second boot", stream, clustered, where.replicas)

	target := copyOf(t, servers, stream, predecessor, where.replicas)
	held := hooks.Hold(order.predecessor, testnatsinprocess.OnServer(target), testnatsinprocess.Consumer(predecessor), ackFloorOf(21))
	ackThrough(t, stream, predecessor, 21)
	parked := held.Reached(t)
	t.Logf("held %s", parked)
	if err := stream.DeleteConsumer(ctx, predecessor); err != nil {
		t.Fatalf("delete %s outside the daemon: %v", predecessor, err)
	}
	var replacement *testnatsinprocess.Hold
	if order.replacement != "" {
		replacement = hooks.Hold(order.replacement, testnatsinprocess.OnServer(target),
			testnatsinprocess.Where("a later store of "+wake, func(e testnatsinprocess.Event) bool {
				return consumernames.LogicalOf(e.Consumer) == wake && e.Gen > parked.Gen
			}))
	}
	mark := hooks.Mark()
	booted := make(chan error, 1)
	go func() {
		boot, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		consumers, err := OpenConsumers(boot, js, testpg.ForProject(pool), spec)
		consumers.Close()
		booted <- err
	}()
	var result collision
	if replacement != nil {
		t.Logf("held %s", replacement.Reached(t))
		held.Release()
		t.Logf("finished %s", hooks.Await(t, writeDone, testnatsinprocess.Consumer(predecessor), storeGeneration(parked.Gen), testnatsinprocess.After(mark)))
		replacement.Release()
		result.boot = <-booted
	} else {
		result.boot = <-booted
		held.Release()
		t.Logf("finished %s", hooks.Await(t, writeDone, testnatsinprocess.Consumer(predecessor), storeGeneration(parked.Gen), testnatsinprocess.After(mark)))
	}
	if result.boot != nil {
		return result
	}
	selected := current(pool)
	restart()
	restarted := inProcessJetStream(t, url)
	var after jetstream.Stream
	testwait.Eventually(t, notificationStream+" answering after the restart", func() bool {
		read, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var err error
		after, err = restarted.Stream(read, notificationStream)
		return err == nil
	})
	if clustered {
		awaitGroups(t, "after the restart", after, clustered, where.replicas)
	} else {
		testwait.Eventually(t, selected+" answering after the restart", func() bool {
			read, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			_, err := after.Consumer(read, selected)
			return err == nil
		})
	}
	if where.replicas > 1 {
		leadOn(t, restarted.Conn(), after, selected, target.Name())
	}
	result.delivered = fetchSeqs(t, after, selected)
	return result
}

// bootAs boots the daemon's intake once, as openIntake does, and on a refusal fails t naming the
// boot (label) and every consumer's replica group as the stream reports it, so a boot that times
// out says which boot and which group was not ready.
func bootAs(t *testing.T, label string, js jetstream.JetStream, stream jetstream.Stream, pool *pgxpool.Pool, spec ConsumerSpec) {
	t.Helper()
	if _, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec); err != nil {
		t.Fatalf("%s: OpenConsumers: %v; the consumers' groups: %s", label, err, describeGroups(stream))
	}
}

// awaitGroups waits, on a cluster, until every consumer stream holds names a leader and, on a
// replicated stream, every replica current, and the consumers read number what the stream counts:
// a create or an update that follows a group still electing, or a follower still catching up,
// waits on that election past the client's request timeout (5 s) and fails a boot that has nothing
// to do with the order under test. One copy has no groups and returns at once.
func awaitGroups(t *testing.T, when string, stream jetstream.Stream, clustered bool, replicas int) {
	t.Helper()
	if !clustered {
		return
	}
	var why string
	if !envoytestwait.Holds(envoytestwait.Bounded(t, time.Minute, time.Second), envoytestwait.Poll, func() bool {
		why = groupsNotReady(stream, replicas)
		return why == ""
	}) {
		t.Fatalf("%s, the consumers' replica groups did not form within a minute: %s", when, why)
	}
}

// groupsNotReady says why stream's consumers' groups are not ready (awaitGroups), "" when they are.
func groupsNotReady(stream jetstream.Stream, replicas int) string {
	read, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	info, err := stream.Info(read)
	if err != nil {
		return "the stream: " + err.Error()
	}
	count := 0
	lister := stream.ListConsumers(read)
	for consumer := range lister.Info() {
		count++
		switch {
		case consumer.Cluster == nil || consumer.Cluster.Leader == "":
			return consumer.Name + " names no leader"
		case len(consumer.Cluster.Replicas) != max(replicas, 1)-1:
			return fmt.Sprintf("%s names %d replicas, want %d", consumer.Name, len(consumer.Cluster.Replicas), max(replicas, 1)-1)
		}
		for _, replica := range consumer.Cluster.Replicas {
			if !replica.Current {
				return fmt.Sprintf("%s's replica %s is not current", consumer.Name, replica.Name)
			}
		}
	}
	if err := lister.Err(); err != nil {
		return "the consumer listing: " + err.Error()
	}
	if count != info.State.Consumers {
		return fmt.Sprintf("read %d consumers of the %d the stream counts", count, info.State.Consumers)
	}
	return ""
}

// describeGroups is every consumer's replica group as stream reports it, for a failure message.
func describeGroups(stream jetstream.Stream) string {
	read, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var groups []string
	lister := stream.ListConsumers(read)
	for consumer := range lister.Info() {
		if consumer.Cluster == nil {
			groups = append(groups, consumer.Name+": no cluster block")
			continue
		}
		replicas := make([]string, 0, len(consumer.Cluster.Replicas))
		for _, replica := range consumer.Cluster.Replicas {
			replicas = append(replicas, fmt.Sprintf("%s current=%t active=%s lag=%d", replica.Name, replica.Current, replica.Active, replica.Lag))
		}
		groups = append(groups, fmt.Sprintf("%s: leader %q, replicas %v", consumer.Name, consumer.Cluster.Leader, replicas))
	}
	if err := lister.Err(); err != nil {
		groups = append(groups, "the listing: "+err.Error())
	}
	return strings.Join(groups, "; ")
}

// copyOf is the server holding the copy of consumer name whose write a collision holds: the one
// server, the server of an R1 consumer, or a follower of an R3 one. A consumer just updated may
// answer its info before its group reports a leader and every replica, so copyOf reads it until
// it does.
func copyOf(t *testing.T, servers []*testnatsinprocess.Server, stream jetstream.Stream, name string, replicas int) *testnatsinprocess.Server {
	t.Helper()
	if len(servers) == 1 {
		return servers[0]
	}
	var info *jetstream.ConsumerInfo
	testwait.Eventually(t, name+"'s leader and every replica reported", func() bool {
		info = heldInfo(t, stream, name)
		return info != nil && info.Cluster != nil && info.Cluster.Leader != "" && len(info.Cluster.Replicas) == max(replicas, 1)-1
	})
	copyName := info.Cluster.Leader
	if len(info.Cluster.Replicas) > 0 {
		copyName = info.Cluster.Replicas[0].Name
	}
	for _, server := range servers {
		if server.Name() == copyName {
			return server
		}
	}
	t.Fatalf("no server of the cluster is %s", copyName)
	return nil
}

// leadOn moves the leadership of consumer name to the server named server, stepping its leader
// down with that server preferred until it leads.
func leadOn(t *testing.T, conn *nats.Conn, stream jetstream.Stream, name, server string) {
	t.Helper()
	subject := "$JS.API.CONSUMER.LEADER.STEPDOWN." + notificationStream + "." + name
	body := []byte(`{"placement":{"preferred":"` + server + `"}}`)
	testwait.Eventually(t, name+" led by "+server, func() bool {
		consumer, err := stream.Consumer(context.Background(), name)
		if err != nil {
			return false
		}
		info := consumer.CachedInfo()
		if info.Cluster != nil && info.Cluster.Leader == server {
			return true
		}
		_, _ = conn.Request(subject, body, 2*time.Second)
		return false
	})
}

// Family 1 at the daemon's missing-current site, in each order, on one copy, an R1 cluster and R3:
// on fixed names the predecessor's late state write lands in the state of the consumer made again
// under its name, so after the restart it delivers from past the predecessor's floor and loses the
// messages it was created to deliver (the control, M4), or, in the create-error order, the create
// fails and the boot with it; an order whose control delivers is a compatibility row there
// (collisionOrder). On fresh names the consumer made again is another name, created at the
// predecessor's last floor + 1, and after the restart every message from there arrives.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnatsinprocess.Hook, through collide), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds consumer state writes at that hook's hold points (Hooks.Hold).
func TestForcedOrderAMissingCurrentIsMadeAgainOutOfReachOfItsPredecessorsLateWrite(t *testing.T) {
	// In Bazel each shard runs one topology/order pair. The fixed-name control and
	// its treatment stay together. Direct go test runs the entire matrix.
	row := -1
	if total := os.Getenv("TEST_TOTAL_SHARDS"); total != "" && total != "1" {
		count := len(topologies) * len(collisionOrders)
		if total != strconv.Itoa(count) {
			t.Fatalf("forced-order matrix has %d rows, but Bazel configured %s shards", count, total)
		}
		var err error
		row, err = strconv.Atoi(os.Getenv("TEST_SHARD_INDEX"))
		if err != nil || row < 0 || row >= count {
			t.Fatalf("invalid forced-order matrix shard %q for %d rows", os.Getenv("TEST_SHARD_INDEX"), count)
		}
	}
	for i, where := range topologies {
		if row >= 0 && row/len(collisionOrders) != i {
			continue
		}
		t.Run(where.name, func(t *testing.T) {
			for j, order := range collisionOrders {
				if row >= 0 && row%len(collisionOrders) != j {
					continue
				}
				t.Run(order.name, func(t *testing.T) {
					t.Run("control: the fixed name made again", func(t *testing.T) {
						got := collide(t, where, order, func(jetstream.JetStream) ConsumerSpec { return consumerSpec(&lockedBuffer{}) }, false)
						want := order.control
						if where.replicas > 1 {
							want = order.controlR3
						}
						switch {
						case want == refuses:
							if got.boot == nil || !strings.Contains(got.boot.Error(), "10012") {
								t.Fatalf("the boot in the create-error order = %v, delivered %v; want the create refused with 10012", got.boot, got.delivered)
							}
						case got.boot != nil:
							t.Fatalf("the third boot on fixed names: %v", got.boot)
						case want == loses && !slices.Equal(got.delivered, seqRange(22, 30)):
							t.Fatalf("the fixed name made again at message 20 delivered %v after the restart, want 22 to 30: the predecessor's floor 21 in its state", got.delivered)
						case want == delivers && !slices.Equal(got.delivered, seqRange(20, 30)):
							t.Fatalf("the fixed name made again at message 20 delivered %v after the restart, want 20 to 30: the late write lands nothing it serves from", got.delivered)
						case want == losesOrDelivers && !slices.Equal(got.delivered, seqRange(22, 30)) && !slices.Equal(got.delivered, seqRange(20, 30)):
							t.Fatalf("the fixed name made again at message 20 delivered %v after the restart, want 22 to 30 or 20 to 30", got.delivered)
						}
					})
					t.Run("treatment: a fresh name made again", func(t *testing.T) {
						got := collide(t, where, order, func(js jetstream.JetStream) ConsumerSpec { return freshSpec(t, &lockedBuffer{}, js) }, true)
						if got.boot != nil {
							t.Fatalf("the third boot: %v, want the wake consumer made again", got.boot)
						}
						if want := seqRange(21, 30); !slices.Equal(got.delivered, want) {
							t.Fatalf("the wake consumer made again delivered %v after the restart, want %v: every message from the predecessor's last floor + 1", got.delivered, want)
						}
					})
				})
			}
		})
	}
}

// Family 2, a paused creator: a boot's create of its wake consumer's fresh name is held before the
// server serves it, so the boot never hears an answer and stops with the operation open. The next
// boot finds the candidate nowhere, retires it once its reservation is two seconds old, and creates
// another; the held create is then served and the candidate lands, late. A third boot keeps the
// second boot's consumer, the candidate is never selected, no name is created twice, and the
// operator's status lists the candidate as retired and cleanup deletes it. On main the hold is
// never reached: main creates the fixed name, which is no fresh name.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnatsinprocess.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds a create at that hook's hold point (Hooks.Hold at APIWorker).
func TestForcedOrderACreateNobodyAnsweredIsRetiredAndNeverSelected(t *testing.T) {
	server, url := testnats.StartInProcess(t)
	hooks := testnatsinprocess.Hook(t)
	js := inProcessJetStream(t, url)
	stream, _ := identifiedStream(t, js)
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	logs := &lockedBuffer{}
	spec := freshSpec(t, logs, js)
	wake := WakeConsumerName(spec.Project)
	calls := watchConsumerCalls(t, js.Conn())
	createPrefix := "$JS.API.CONSUMER.CREATE." + notificationStream + "." + wake + "~"

	held := hooks.Hold(testnatsinprocess.APIWorker, testnatsinprocess.OnServer(server),
		testnatsinprocess.Where("the create of a fresh name of "+wake, func(e testnatsinprocess.Event) bool { return strings.HasPrefix(e.Subject, createPrefix) }))
	paused, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() {
		_, err := OpenConsumers(paused, js, testpg.ForProject(pool), spec)
		stopped <- err
	}()
	parked := held.Reached(t)
	cancel()
	if err := testwait.Receive(t, "the paused boot to stop", stopped); err == nil {
		t.Fatal("the boot whose create was held opened, want it stopped with no answer")
	} else {
		t.Logf("the paused boot stopped: %v", err)
	}
	candidate := strings.Split(strings.TrimPrefix(parked.Subject, "$JS.API.CONSUMER.CREATE."+notificationStream+"."), ".")[0]
	if op := selectionOf(t, pool, wake).Op; op == nil || op.Kind != consumernames.OpCreate || op.Candidate != candidate {
		t.Fatalf("the stopped boot left %+v, want the create of %s open", op, candidate)
	}
	// The create was published on the candidate's own connection, named for its generation, which a
	// grant held to the daemon's projects admits that one consumer on.
	published := hooks.Events(testnatsinprocess.ClientPublish, testnatsinprocess.Subject(parked.Subject))
	if len(published) == 0 {
		t.Fatalf("no publish of %s was reported", parked.Subject)
	}
	for _, event := range published {
		if event.Client != GenerationConnection(candidate) {
			t.Fatalf("the create of %s was published on the connection %q, want %q", candidate, event.Client, GenerationConnection(candidate))
		}
	}

	openIntake(t, js, pool, spec)
	settled := selectionOf(t, pool, wake)
	if settled.Current == candidate || !isFresh(wake, settled.Current) || !slices.Contains(settled.Retired, candidate) {
		t.Fatalf("the next boot left %+v, want %s retired and another fresh name selected", settled, candidate)
	}
	held.Release()
	testwait.Eventually(t, "the held create of "+candidate+" served", func() bool {
		_, err := stream.Consumer(context.Background(), candidate)
		return err == nil
	})

	openIntake(t, js, pool, spec)
	if again := selectionOf(t, pool, wake).Current; again != settled.Current {
		t.Fatalf("the third boot selected %s, want %s kept: the late candidate is never selected", again, settled.Current)
	}
	calls.noNameCreatedTwice(t, spec.Project)

	listed, err := storeOf(t, rigFamily(), pool).List(context.Background())
	if err != nil {
		t.Fatalf("status: list the daemon's records: %v", err)
	}
	if !slices.Contains(listed[wake].Retired, candidate) {
		t.Fatalf("status lists %s as %+v, want %s retired", wake, listed[wake], candidate)
	}
	if err := consumernames.CheckFamily(rigFamily(), wake, listed[wake]); err != nil {
		t.Fatalf("status judges the record of %s by its family's naming: %v, want it served", wake, err)
	}
	if deleted, err := operatorCleanup(t, pool, stream, wake); err != nil || deleted != 1 {
		t.Fatalf("cleanup = %d, %v; want the late candidate deleted", deleted, err)
	}
	if _, err := stream.Consumer(context.Background(), candidate); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Fatalf("%s after cleanup: %v, want it gone", candidate, err)
	}
}
