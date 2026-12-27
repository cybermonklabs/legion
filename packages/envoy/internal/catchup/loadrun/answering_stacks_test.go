//go:build catchupload

package loadrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldDialer struct {
	release <-chan struct{}
}

func (d heldDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	if err != nil {
		return nil, err
	}
	return heldRead{Conn: conn, release: d.release}, nil
}

type heldRead struct {
	net.Conn
	release <-chan struct{}
}

func (c heldRead) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil {
		<-c.release
	}
	return n, err
}

func answeringOptions(opts ...natsgo.Option) []natsgo.Option {
	return append([]natsgo.Option{
		natsgo.Name(catchup.ServiceName + "-answer"),
		natsgo.ReconnectWait(time.Millisecond),
		func(o *natsgo.Options) error { o.AllowReconnect = true; return nil },
	}, opts...)
}

func connectHeld(t *testing.T, url string) (conn *natsgo.Conn, free func()) {
	t.Helper()
	release := make(chan struct{})
	free = sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	conn = testnats.Connect(t, url, answeringOptions(natsgo.SetCustomDialer(heldDialer{release: release}))...)
	t.Cleanup(conn.Close)
	return conn, free
}

func forceReconnect(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect %s: %v", conn.Opts.Name, err)
	}
}

func awaitOutcomes(t *testing.T, stacks *answeringStacks, reconnects int) AnsweringStacks {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d answering reconnects to have an outcome", reconnects), func() (AnsweringStacks, bool) {
		seen := stacks.report()
		return seen, outcomes(seen) >= reconnects
	})
}

func outcomes(seen AnsweringStacks) int {
	count := seen.FastExits + seen.LeftBeforeDump + seen.MissedDumps
	for _, dump := range seen.DumpFiles {
		count += len(dump.ReadLoops)
	}
	return count
}

func TestOnlyAReadLoopThatStandsPast200msLeavesItsStacks(t *testing.T) {
	dialed := make(chan *natsgo.Conn, 1)
	load := newLoad(t, Run{
		Name: t.Name(), Replicas: 1, Duration: time.Second,
		Offers: []Offer{{Kind: "session", PerSecond: 1, Contexts: 1}},
	}, options{configureReplica: func(config *catchup.Config) {
		catchup.SetLoadClientDialed(config, func(client *bus.Client) {
			if conn := client.Connection(); conn.Opts.Name == catchup.ServiceName+"-answer" {
				dialed <- conn
			}
		})
	}})
	answering := testwait.Receive(t, "the replica's answering connection to be dialed", dialed)
	if seen := load.answering.report(); seen.Watched != 1 || seen.Reconnects != 0 {
		t.Fatalf("one replica's start gave %+v, want its answering connection alone watched and no reconnect", seen)
	}

	forceReconnect(t, answering)
	routine := awaitOutcomes(t, load.answering, 1)
	if routine.FastExits != 1 || routine.Captures != 0 || routine.MissedDumps != 0 {
		t.Fatalf("a routine reconnect gave %+v, want one fast exit and no stacks read", routine)
	}

	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	handled := make(chan error, 2)
	held := load.cluster.Connect(t, 0, load.cluster.Operator, answeringOptions(
		natsgo.SetCustomDialer(heldDialer{release: release}),
		natsgo.DisconnectErrHandler(func(_ *natsgo.Conn, err error) { handled <- err }),
	)...)
	load.answering.watch(7, held)
	connected := held.StatusChanged(natsgo.CONNECTED)
	forceReconnect(t, held)
	stood := awaitOutcomes(t, load.answering, 2)
	if stood.FastExits != 1 || stood.Dumps != 1 || stood.MissedDumps != 0 {
		t.Fatalf("a standing read loop after a routine reconnect gave %+v, want one fast exit, one dump and none missed", stood)
	}
	if len(handled) != 0 {
		t.Fatal("the connection's own disconnect handler ran while its read loop stood")
	}
	free()
	testwait.Receive(t, "the held connection's own disconnect handler to run", handled)
	testwait.Receive(t, "the held connection to connect again", connected)

	for _, dir := range []string{t.TempDir(), t.TempDir()} {
		if err := load.Artifact(dir); err != nil {
			t.Fatal(err)
		}
		var artifact Report
		if err := json.Unmarshal(must(os.ReadFile(filepath.Join(dir, artifactName(t.Name())))), &artifact); err != nil {
			t.Fatal(err)
		}
		seen := artifact.AnsweringStacks
		if seen.Reconnects != 2 || seen.FastExits != 1 || seen.Dumps != 1 || seen.MissedDumps != 0 || len(seen.DumpFiles) != 1 {
			t.Fatalf("the report holds %+v, want two reconnects, one fast exit and one dump", seen)
		}
		dump := seen.DumpFiles[0]
		if dump.Truncated || len(dump.ReadLoops) != 1 {
			t.Fatalf("the report names the dump %+v, want a whole one of one read loop", dump)
		}
		loop := dump.ReadLoops[0]
		if loop.Replica != 7 || loop.StoodSeconds < .2 || !dump.Started.After(loop.ReconnectingAt) {
			t.Errorf("the dump of %s names the read loop %+v, want replica 7's, at least 200 ms after its change", dump.Started, loop)
		}
		_, after, found := strings.Cut(string(must(os.ReadFile(filepath.Join(dir, dump.File)))), loop.Goroutine+":\n")
		stack, _, _ := strings.Cut(after, "\n\n")
		if !found || !strings.Contains(stack, "heldRead.Read(") || !strings.Contains(stack, "readLoop("+loop.Connection) {
			t.Errorf("%s holds no stack of the held read of connection %s under %q:\n%s", dump.File, loop.Connection, loop.Goroutine, stack)
		}
	}
}

func TestAReconnectThatOutlastsItsReadLoopLeavesNoStacks(t *testing.T) {
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	stacks := startAnsweringStacks(t, t.Name())
	conn := testnats.Connect(t, hold.URL(), answeringOptions()...)
	t.Cleanup(conn.Close)
	t.Cleanup(hold.Release)
	stacks.watch(0, conn)
	hold.HoldReconnectUntilEnded(t, conn)
	if seen := awaitOutcomes(t, stacks, 1); seen.Reconnects != 1 || seen.FastExits != 1 || seen.Captures != 0 || seen.MissedDumps != 0 {
		t.Errorf("a reconnect held in its handshake gave %+v, want one fast exit and no stacks read", seen)
	}
	hold.AnswersWithinAttempt(t, conn, "the watcher's stop", func() error {
		stacks.stop()
		return nil
	})
}

func TestAReadLoopThatStandsAfterItsConnectionClosesLeavesItsStacks(t *testing.T) {
	_, url := testnats.Start(t)
	stacks := startAnsweringStacks(t, t.Name())
	conn, _ := connectHeld(t, url)
	stacks.watch(0, conn)
	forceReconnect(t, conn)
	conn.Close()
	if seen := awaitOutcomes(t, stacks, 1); seen.Dumps != 1 || seen.FastExits != 0 {
		t.Errorf("a read loop that stood on a closed connection gave %+v, want one dump", seen)
	}
}

func TestADumpNamesEachStandingReadLoopItShowsAndNoOther(t *testing.T) {
	_, url := testnats.Start(t)
	stacks := startAnsweringStacks(t, t.Name())
	handed := func(replica int, address string, reported ...natsgo.Status) *answeringConn {
		c := &answeringConn{
			replica: replica, address: address, reconnectingAt: time.Now(),
			statuses: make(chan natsgo.Status, len(reported)), settled: make(chan bool, 1),
		}
		for _, status := range reported {
			c.statuses <- status
		}
		return c
	}
	want := make(map[string]int)
	var standing []*answeringConn
	for replica := range 3 {
		conn, _ := connectHeld(t, url)
		forceReconnect(t, conn)
		want[fmt.Sprintf("%p", conn)] = replica
		standing = append(standing, handed(replica, fmt.Sprintf("%p", conn)))
	}
	connected, _ := connectHeld(t, url)
	again := handed(3, fmt.Sprintf("%p", connected), natsgo.CONNECTED)
	gone := handed(4, "0x0")
	stacks.capture(append(standing, again, gone), 1)

	if <-again.settled {
		t.Error("the new read loop of a connection that had connected again was judged as the old one")
	}
	seen := stacks.report()
	if seen.Captures != 1 || seen.Dumps != 1 || seen.LeftBeforeDump != 1 || seen.MissedDumps != 0 {
		t.Fatalf("three standing read loops and one that had gone gave %+v, want one dump and one gone before it", seen)
	}
	dump := seen.DumpFiles[0]
	text := string(must(os.ReadFile(filepath.Join(stacks.dir, dump.File))))
	got := make(map[string]int)
	for _, loop := range dump.ReadLoops {
		got[loop.Connection] = loop.Replica
		if !strings.Contains(text, "readLoop("+loop.Connection) {
			t.Errorf("%s does not hold the read loop %+v that the report names in it", dump.File, loop)
		}
	}
	if len(dump.ReadLoops) != 3 || !maps.Equal(got, want) {
		t.Errorf("the dump names the read loops %+v, want connections and replicas %v", dump.ReadLoops, want)
	}
}

func TestTheEleventhStandingReadLoopIsMissed(t *testing.T) {
	_, url := testnats.Start(t)
	stacks := startAnsweringStacks(t, t.Name())
	var seen AnsweringStacks
	for replica := range 11 {
		conn, free := connectHeld(t, url)
		stacks.watch(replica, conn)
		forceReconnect(t, conn)
		seen = awaitOutcomes(t, stacks, replica+1)
		free()
	}
	files := must(os.ReadDir(stacks.dir))
	if seen.Captures != 10 || seen.Dumps != 10 || seen.MissedDumps != 1 || len(files) != 10 {
		t.Errorf("eleven standing read loops left %d files and gave %+v, want 10 dumps and one missed", len(files), seen)
	}
}

func TestStoppingAccountsForAReadLoopThatStillStands(t *testing.T) {
	_, url := testnats.Start(t)
	stacks := startAnsweringStacks(t, t.Name())
	conn, _ := connectHeld(t, url)
	stacks.watch(0, conn)
	forceReconnect(t, conn)
	stacks.stop()
	if seen := stacks.report(); seen.Reconnects != 1 || seen.FastExits != 0 || seen.LeftBeforeDump != 0 || outcomes(seen) != 1 {
		t.Errorf("a stop while a read loop stood gave %+v, want its reconnect dumped or missed", seen)
	}
}

type heldPingDialer struct {
	armed   *atomic.Bool
	release <-chan struct{}
}

func (d heldPingDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	if err != nil {
		return nil, err
	}
	return heldPingRead{Conn: conn, armed: d.armed, release: d.release}, nil
}

type heldPingRead struct {
	net.Conn
	armed   *atomic.Bool
	release <-chan struct{}
}

func (c heldPingRead) Read(b []byte) (int, error) {
	if c.armed.Load() {
		<-c.release
	}
	n, err := c.Conn.Read(b)
	if c.armed.Load() {
		<-c.release
	}
	return n, err
}

func TestAMissedPingLossRecordsEveryGoroutinesWait(t *testing.T) {
	_, url := testnats.Start(t)
	stacks := startAnsweringStacks(t, t.Name())
	var armed atomic.Bool
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	handled := make(chan error, 2)
	conn := testnats.Connect(t, url, answeringOptions(
		natsgo.PingInterval(150*time.Millisecond),
		natsgo.MaxPingsOutstanding(2),
		natsgo.SetCustomDialer(heldPingDialer{armed: &armed, release: release}),
		natsgo.DisconnectErrHandler(func(_ *natsgo.Conn, err error) { handled <- err }),
	)...)
	t.Cleanup(conn.Close)
	stacks.watch(3, conn)
	connected := conn.StatusChanged(natsgo.CONNECTED)
	t.Cleanup(func() { conn.RemoveStatusListener(connected) })
	armed.Store(true)

	seen := awaitOutcomes(t, stacks, 1)
	if seen.Reconnects != 1 || seen.FastExits != 0 || seen.Dumps != 1 || seen.MissedDumps != 0 || len(seen.DumpFiles) != 1 {
		t.Fatalf("a missed-ping loss gave %+v, want one reconnect, one dump and none missed", seen)
	}
	if len(handled) != 0 {
		t.Fatal("the disconnect handler ran while the stale connection's read loop still stood")
	}
	dump := seen.DumpFiles[0]
	if dump.Truncated || len(dump.ReadLoops) != 1 {
		t.Fatalf("the missed-ping dump is %+v, want a whole dump of one read loop", dump)
	}
	loop := dump.ReadLoops[0]
	if loop.Replica != 3 || loop.StoodSeconds < .2 {
		t.Errorf("the missed-ping dump names %+v, want replica 3 standing at least 200 ms", loop)
	}
	body := string(must(os.ReadFile(filepath.Join(stacks.dir, dump.File))))
	for _, want := range []string{loop.Goroutine + ":\n", "heldPingRead.Read(", "readLoop(" + loop.Connection, "(*Conn).doReconnect("} {
		if !strings.Contains(body, want) {
			t.Errorf("%s lacks %q", dump.File, want)
		}
	}
	free()
	err := testwait.Receive(t, "the stale-connection disconnect handler to run", handled)
	if !errors.Is(err, natsgo.ErrStaleConnection) {
		t.Errorf("disconnect error = %v, want %v", err, natsgo.ErrStaleConnection)
	}
	testwait.Receive(t, "the stale connection to connect again", connected)
}
