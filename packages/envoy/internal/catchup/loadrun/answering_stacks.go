//go:build catchupload

package loadrun

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/catchup"
)

const (
	standingAfter     = 200 * time.Millisecond
	stackDumpLimit    = 10
	stackBufferBytes  = 1 << 30
	standingLoopLimit = 64
)

// AnsweringStacks is what a load saw of its replicas' answering connections as they reconnected.
// Reconnects counts each change of a connected one to RECONNECTING. Once the load has ended, each
// has one outcome:
//
//   - FastExits: its read loop had ended when the load looked 200 ms after the change, or before.
//   - LeftBeforeDump: nothing showed by then that its read loop had ended, and the loop was gone
//     when the stacks were read.
//   - MissedDumps: its read loop may have stood, and no file shows it. MissedReasons says why.
//   - A StandingReadLoop of one of the DumpFiles.
//
// Captures counts the times that the load stopped its whole process to read every goroutine's
// stack, at most 10. Dumps counts those that showed a standing read loop, each of which left a file.
type AnsweringStacks struct {
	Watched                     int            `json:"watched_connections"`
	Reconnects                  int            `json:"reconnects"`
	FastExits                   int            `json:"fast_exits"`
	LeftBeforeDump              int            `json:"left_before_dump"`
	MissedDumps                 int            `json:"missed_dumps"`
	MissedReasons               map[string]int `json:"missed_reasons,omitempty"`
	Captures                    int            `json:"captures"`
	Dumps                       int            `json:"dumps"`
	InMsgsRoseAfterReconnecting int            `json:"in_msgs_rose_after_reconnecting,omitempty"`
	MaxInMsgsAfterReconnecting  uint64         `json:"max_in_msgs_after_reconnecting,omitempty"`
	DumpFiles                   []StackDump    `json:"dump_files,omitempty"`
}

// StackDump is one file that holds the stack of every goroutine of the load program, read between
// Started and Ended with the process stopped. File is its name beside the report. Truncated says
// that the stacks filled the load's buffer, so the file may lack some.
type StackDump struct {
	File      string             `json:"file"`
	Started   time.Time          `json:"started"`
	Ended     time.Time          `json:"ended"`
	Bytes     int                `json:"bytes"`
	Truncated bool               `json:"truncated"`
	ReadLoops []StandingReadLoop `json:"read_loops"`
}

// StandingReadLoop is a read loop that a dump shows after its answering connection changed to
// RECONNECTING at ReconnectingAt, StoodSeconds before the dump. Connection is the connection's
// address and Goroutine the head of the read loop's stack, which gives its state, both as the file
// has them.
type StandingReadLoop struct {
	Replica            int       `json:"replica"`
	Connection         string    `json:"connection"`
	ReconnectingAt     time.Time `json:"reconnecting_at"`
	StoodSeconds       float64   `json:"stood_seconds"`
	Goroutine          string    `json:"goroutine"`
	ReconnectingInMsgs uint64    `json:"reconnecting_in_msgs"`
	CaptureInMsgs      uint64    `json:"capture_in_msgs"`
}

type answeringStacks struct {
	run      string
	dir      string
	buffer   []byte
	standing chan *answeringConn
	stopping chan struct{}
	stop     func()
	watches  sync.WaitGroup
	mu       sync.Mutex
	stopped  bool
	seen     AnsweringStacks
}

type answeringConn struct {
	replica            int
	conn               *natsgo.Conn
	address            string
	statuses           chan natsgo.Status
	disconnected       chan struct{}
	disconnects        atomic.Int64
	disconnectedInMsgs atomic.Uint64
	settled            chan bool
	reconnects         int64
	reconnectingAt     time.Time
	reconnectingInMsgs uint64
	closed             bool
}

func startAnsweringStacks(t *testing.T, run string) *answeringStacks {
	t.Helper()
	s := &answeringStacks{
		run: run, dir: t.TempDir(),
		standing: make(chan *answeringConn, standingLoopLimit), stopping: make(chan struct{}),
	}
	var err error
	s.buffer, err = unix.Mmap(-1, 0, stackBufferBytes, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE|unix.MAP_NORESERVE)
	if err != nil {
		t.Fatalf("map the goroutine stack buffer: %v", err)
	}
	dumped := make(chan struct{})
	go func() {
		defer close(dumped)
		s.dump()
	}()
	s.stop = sync.OnceFunc(func() {
		s.mu.Lock()
		s.stopped = true
		s.mu.Unlock()
		close(s.stopping)
		s.watches.Wait()
		close(s.standing)
		<-dumped
		if err := unix.Munmap(s.buffer); err != nil {
			t.Errorf("unmap the goroutine stack buffer: %v", err)
		}
	})
	t.Cleanup(s.stop)
	return s
}

func (s *answeringStacks) watch(replica int, conn *natsgo.Conn) {
	if conn.Opts.Name != catchup.ServiceName+"-answer" {
		return
	}
	c := &answeringConn{
		replica: replica, conn: conn, address: fmt.Sprintf("%p", conn),
		statuses:     conn.StatusChanged(natsgo.CONNECTED, natsgo.RECONNECTING, natsgo.CLOSED),
		disconnected: make(chan struct{}, 1), settled: make(chan bool, 1),
	}
	report := conn.DisconnectErrHandler()
	conn.SetDisconnectErrHandler(func(nc *natsgo.Conn, err error) {
		c.disconnectedInMsgs.Store(inMsgsOf(nc))
		c.disconnects.Add(1)
		select {
		case c.disconnected <- struct{}{}:
		default:
		}
		if report != nil {
			report(nc, err)
		}
	})
	connected := conn.Status() == natsgo.CONNECTED
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	s.seen.Watched++
	s.watches.Go(func() { s.follow(c, connected) })
}

type loopWait int

const (
	notWaiting loopWait = iota
	withinBound
	pastBound
	handedOver
)

func (s *answeringStacks) follow(c *answeringConn, connected bool) {
	defer func() { go c.conn.RemoveStatusListener(c.statuses) }()
	timer := time.NewTimer(standingAfter)
	defer timer.Stop()
	timer.Stop()
	wait, stopping := notWaiting, false
	for {
		ended := false
		select {
		case <-s.stopping:
			stopping = true
		case <-c.disconnected:
		case <-timer.C:
			if wait == withinBound {
				wait = pastBound
			}
		case status := <-c.statuses:
			switch {
			case status == natsgo.CLOSED:
				c.closed = true
			case status == natsgo.RECONNECTING && connected:
				connected, wait = false, withinBound
				c.reconnects++
				c.reconnectingAt = time.Now()
				c.reconnectingInMsgs = inMsgsOf(c.conn)
				timer.Reset(standingAfter)
				s.note(func(seen *AnsweringStacks) { seen.Reconnects++ })
			default:
				connected, ended = status == natsgo.CONNECTED, true
			}
		}
		returned := c.disconnects.Load() >= c.reconnects
		if !ended && len(c.statuses) > 0 {
			continue
		}
		if wait != notWaiting && (ended || returned && !c.closed) {
			timer.Stop()
			var inMsgsDelta uint64
			if returned && !c.closed {
				if after := c.disconnectedInMsgs.Load(); after > c.reconnectingInMsgs {
					inMsgsDelta = after - c.reconnectingInMsgs
				}
			}
			s.note(func(seen *AnsweringStacks) {
				if wait == handedOver {
					seen.LeftBeforeDump++
				} else {
					seen.FastExits++
				}
				if inMsgsDelta > 0 {
					seen.InMsgsRoseAfterReconnecting++
					seen.MaxInMsgsAfterReconnecting = max(seen.MaxInMsgsAfterReconnecting, inMsgsDelta)
				}
			})
			wait = notWaiting
		}
		if wait == pastBound || wait == handedOver {
			wait = handedOver
			if !s.takeStacks(c) {
				timer.Reset(0)
				continue
			}
			wait = notWaiting
		}
		if stopping && wait == withinBound {
			s.miss(1, fmt.Sprintf("the load ended less than %s after the change", standingAfter))
		}
		if stopping || c.closed && wait == notWaiting {
			return
		}
	}
}

func (s *answeringStacks) takeStacks(c *answeringConn) (settled bool) {
	select {
	case s.standing <- c:
		return <-c.settled
	default:
		s.miss(1, fmt.Sprintf("%d read loops already waited for a dump", standingLoopLimit))
		return true
	}
}

func (s *answeringStacks) dump() {
	captures := 0
	standing := make([]*answeringConn, 0, standingLoopLimit+1)
	for first := range s.standing {
		standing = append(standing[:0], first)
		for len(s.standing) > 0 {
			standing = append(standing, <-s.standing)
		}
		standing = returnChanged(standing, func(c *answeringConn) bool {
			return len(c.statuses) > 0 || !c.closed && c.disconnects.Load() >= c.reconnects
		})
		switch {
		case len(standing) == 0:
		case captures == stackDumpLimit:
			s.miss(len(standing), fmt.Sprintf("the load had already read the stacks %d times", stackDumpLimit))
			for _, c := range standing {
				c.settled <- true
			}
		default:
			captures++
			s.capture(standing, captures)
		}
	}
}

func returnChanged(standing []*answeringConn, changed func(*answeringConn) bool) []*answeringConn {
	return slices.DeleteFunc(standing, func(c *answeringConn) bool {
		if !changed(c) {
			return false
		}
		c.settled <- false
		return true
	})
}

func (s *answeringStacks) capture(standing []*answeringConn, number int) {
	started := time.Now()
	n := runtime.Stack(s.buffer, true)
	ended := time.Now()
	standing = returnChanged(standing, func(c *answeringConn) bool { return len(c.statuses) > 0 })
	loops := make([]StandingReadLoop, 0, len(standing))
	for _, c := range standing {
		loops = append(loops, StandingReadLoop{
			Replica: c.replica, Connection: c.address, ReconnectingAt: c.reconnectingAt,
			StoodSeconds:       started.Sub(c.reconnectingAt).Seconds(),
			ReconnectingInMsgs: c.reconnectingInMsgs, CaptureInMsgs: inMsgsOf(c.conn),
		})
		c.settled <- true
	}
	stacks, truncated := s.buffer[:n], n == len(s.buffer)
	shown, left, cut := loops[:0], 0, 0
	for _, loop := range loops {
		loop.Goroutine = readLoopGoroutine(stacks, loop.Connection)
		switch {
		case loop.Goroutine != "":
			shown = append(shown, loop)
		case truncated:
			cut++
		default:
			left++
		}
	}
	file := fmt.Sprintf("%s-answering-stacks-%02d.txt", strings.TrimSuffix(artifactName(s.run), ".json"), number)
	var failed error
	if len(shown) > 0 {
		failed = os.WriteFile(filepath.Join(s.dir, file), stacks, 0o644)
	}
	_ = unix.Madvise(s.buffer, unix.MADV_DONTNEED)
	s.note(func(seen *AnsweringStacks) {
		seen.Captures++
		seen.LeftBeforeDump += left
		if len(shown) > 0 && failed == nil {
			seen.Dumps++
			seen.DumpFiles = append(seen.DumpFiles, StackDump{File: file, Started: started, Ended: ended, Bytes: n, Truncated: truncated, ReadLoops: shown})
		}
	})
	if cut > 0 {
		s.miss(cut, "the stacks filled the buffer and did not show the read loop")
	}
	if failed != nil {
		s.miss(len(shown), failed.Error())
	}
}

func inMsgsOf(conn *natsgo.Conn) uint64 {
	if conn == nil {
		return 0
	}
	return atomic.LoadUint64(&conn.InMsgs)
}

func readLoopGoroutine(stacks []byte, connection string) string {
	at := bytes.Index(stacks, []byte("(*Conn).readLoop("+connection))
	if at < 0 {
		return ""
	}
	stack := stacks[bytes.LastIndex(stacks[:at], []byte("\ngoroutine "))+1 : at]
	head, _, _ := bytes.Cut(stack, []byte(":\n"))
	return string(head)
}

func (s *answeringStacks) note(change func(*AnsweringStacks)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.seen)
}

func (s *answeringStacks) miss(loops int, reason string) {
	s.note(func(seen *AnsweringStacks) {
		if seen.MissedReasons == nil {
			seen.MissedReasons = make(map[string]int)
		}
		seen.MissedDumps += loops
		seen.MissedReasons[reason] += loops
	})
}

func (s *answeringStacks) report() AnsweringStacks {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := s.seen
	seen.MissedReasons = maps.Clone(seen.MissedReasons)
	seen.DumpFiles = slices.Clone(seen.DumpFiles)
	return seen
}

func (s *answeringStacks) saveTo(dir string) (AnsweringStacks, error) {
	seen := s.report()
	var failed error
	for _, dump := range seen.DumpFiles {
		failed = errors.Join(failed, copyFile(filepath.Join(dir, dump.File), filepath.Join(s.dir, dump.File)))
	}
	return seen, failed
}

func copyFile(to, from string) error {
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	target, err := os.Create(to)
	if err != nil {
		return err
	}
	_, err = io.Copy(target, source)
	return errors.Join(err, target.Close())
}
