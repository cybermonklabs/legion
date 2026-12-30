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

	"github.com/sjawhar/envoy/testnatsinprocess"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type collisionOrder struct {
	name        string
	predecessor testnatsinprocess.Point
	replacement testnatsinprocess.Point
	control     controlOutcome
	controlR3   controlOutcome
}

type controlOutcome int

const (
	loses controlOutcome = iota
	refuses
	delivers
	losesOrDelivers
)

var collisionOrders = []collisionOrder{
	{name: "the predecessor's write held before its IO, released after the replacement's create", predecessor: testnatsinprocess.WritePreIO, control: loses, controlR3: losesOrDelivers},
	{name: "the predecessor's write held before its rename, released after the replacement's create", predecessor: testnatsinprocess.WritePreRename, control: delivers, controlR3: delivers},
	{name: "the predecessor's write released before the replacement loads its state", predecessor: testnatsinprocess.WritePreIO, replacement: testnatsinprocess.StoreCreate, control: loses, controlR3: loses},
	{name: "the create-error order: the predecessor's write released while the replacement's waits to rename", predecessor: testnatsinprocess.WritePreIO, replacement: testnatsinprocess.WritePreRename, control: refuses, controlR3: delivers},
}

type collision struct {
	boot      error
	delivered []uint64
}

const writeDone testnatsinprocess.Point = "write.done"

func ackFloorOf(floor uint64) testnatsinprocess.Match {
	return testnatsinprocess.Where(fmt.Sprintf("ack floor %d", floor), func(e testnatsinprocess.Event) bool {
		return e.State != nil && e.State.AckFloor.Stream == floor
	})
}

func storeGeneration(gen uint64) testnatsinprocess.Match {
	return testnatsinprocess.Where(fmt.Sprintf("store generation %d", gen), func(e testnatsinprocess.Event) bool { return e.Gen == gen })
}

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

type topology struct {
	name     string
	servers  int
	replicas int
}

var topologies = []topology{{name: "one copy"}, {name: "an R1 cluster", servers: 3, replicas: 1}, {name: "R3", servers: 3, replicas: 3}}

func collide(t *testing.T, where topology, order collisionOrder) collision {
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
		cluster *testnatsinprocess.Cluster
	)
	if where.servers == 0 {
		server, serverURL := testnats.StartInProcess(t)
		url, servers = serverURL, []*testnatsinprocess.Server{server}
		restart = func() { server.Stop(t); server.Start(t) }
	} else {
		cluster = testnatsinprocess.StartCluster(t, where.servers)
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
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}, Replicas: max(where.replicas, 1)})
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	wake := wakeConsumerName(spec.Project)
	ctx := context.Background()

	clustered := where.servers > 0
	bootAs(t, "the first boot", js, stream, pool, spec)
	awaitGroups(t, "after the first boot", stream, clustered, where.replicas)
	publishWakes(t, js, 30)
	predecessor := wake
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
				return e.Consumer == wake && e.Gen > parked.Gen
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
	selected := wake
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
		cluster.AwaitPullsReach(t, notificationStream, selected, target.Name(), func() (string, error) { return consumerLeader(after, selected) })
	} else if clustered {
		cluster.AwaitPullsReach(t, notificationStream, selected, copyOf(t, servers, after, selected, where.replicas).Name(), nil)
	}
	result.delivered = fetchSeqs(t, after, selected)
	return result
}

func bootAs(t *testing.T, label string, js jetstream.JetStream, stream jetstream.Stream, pool *pgxpool.Pool, spec ConsumerSpec) {
	t.Helper()
	if _, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec); err != nil {
		t.Fatalf("%s: OpenConsumers: %v; the consumers' groups: %s", label, err, describeGroups(stream))
	}
}

func awaitGroups(t *testing.T, when string, stream jetstream.Stream, clustered bool, replicas int) {
	t.Helper()
	if !clustered {
		return
	}
	var why string
	if !testwait.Holds(testwait.Bounded(t, time.Minute, time.Second), testwait.Poll, func() bool {
		why = groupsNotReady(stream, replicas)
		return why == ""
	}) {
		t.Fatalf("%s, the consumers' replica groups did not form within a minute: %s", when, why)
	}
}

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

func leadOn(t *testing.T, conn *nats.Conn, stream jetstream.Stream, name, server string) {
	t.Helper()
	subject := "$JS.API.CONSUMER.LEADER.STEPDOWN." + notificationStream + "." + name
	body := []byte(`{"placement":{"preferred":"` + server + `"}}`)
	testwait.Eventually(t, name+" led by "+server, func() bool {
		leader, err := consumerLeader(stream, name)
		if err != nil {
			return false
		}
		if leader == server {
			return true
		}
		_, _ = conn.Request(subject, body, 2*time.Second)
		return false
	})
}

func consumerLeader(stream jetstream.Stream, name string) (string, error) {
	consumer, err := stream.Consumer(context.Background(), name)
	if err != nil {
		return "", err
	}
	if info := consumer.CachedInfo(); info.Cluster != nil {
		return info.Cluster.Leader, nil
	}
	return "", nil
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // The server hook holds process-wide consumer state writes.
func TestForcedOrderAFixedConsumerKeepsTheServersLateWriteOutcome(t *testing.T) {
	row := -1
	orders := len(collisionOrders)
	if total := os.Getenv("TEST_TOTAL_SHARDS"); total != "" && total != "1" {
		count := len(topologies) * orders
		if total != strconv.Itoa(count) {
			t.Fatalf("forced-order matrix has %d rows, but Bazel configured %s shards", count, total)
		}
		shard, err := strconv.Atoi(os.Getenv("TEST_SHARD_INDEX"))
		if err != nil || shard < 0 || shard >= count {
			t.Fatalf("invalid forced-order matrix shard %q for %d rows", os.Getenv("TEST_SHARD_INDEX"), count)
		}
		row = shard
	}
	for i, where := range topologies {
		if row >= 0 && row/orders != i {
			continue
		}
		t.Run(where.name, func(t *testing.T) {
			for j, order := range collisionOrders {
				if row >= 0 && row%orders != j {
					continue
				}
				t.Run(order.name, func(t *testing.T) {
					got := collide(t, where, order)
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
			}
		})
	}
}

func heldInfo(t testing.TB, stream jetstream.Stream, name string) *jetstream.ConsumerInfo {
	t.Helper()
	consumer, err := stream.Consumer(context.Background(), name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("read consumer %s: %v", name, err)
	}
	return consumer.CachedInfo()
}

func fetchSeqs(t testing.TB, stream jetstream.Stream, name string) []uint64 {
	t.Helper()
	consumer, err := stream.Consumer(context.Background(), name)
	if err != nil {
		t.Fatalf("bind %s: %v", name, err)
	}
	var seqs []uint64
	for {
		batch, err := consumer.Fetch(10, jetstream.FetchMaxWait(time.Second))
		if err != nil {
			t.Fatalf("fetch from %s: %v", name, err)
		}
		n := 0
		for msg := range batch.Messages() {
			n++
			metadata, err := msg.Metadata()
			if err != nil {
				t.Fatalf("read a message's metadata: %v", err)
			}
			seqs = append(seqs, metadata.Sequence.Stream)
			if err := msg.DoubleAck(context.Background()); err != nil {
				t.Fatalf("ack stream sequence %d: %v", metadata.Sequence.Stream, err)
			}
		}
		if err := batch.Error(); err != nil {
			t.Fatalf("fetch from %s: %v", name, err)
		}
		if n == 0 {
			return seqs
		}
	}
}

func seqRange(from, through uint64) []uint64 {
	var seqs []uint64
	for seq := from; seq <= through; seq++ {
		seqs = append(seqs, seq)
	}
	return seqs
}

func publishWakes(t testing.TB, js jetstream.JetStream, n int) []uint64 {
	t.Helper()
	var seqs []uint64
	for i := range n {
		ack, err := js.Publish(context.Background(), legionWakeSubject, fmt.Appendf(nil, `{"kind":"message","role":"r","session":"s-%d","at":1}`, i))
		if err != nil {
			t.Fatalf("publish wake %d: %v", i, err)
		}
		seqs = append(seqs, ack.Sequence)
	}
	return seqs
}
