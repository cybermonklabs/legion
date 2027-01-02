//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

type tapStream struct {
	sent     []byte
	withheld []byte
}

type natsTap struct {
	listener net.Listener
	target   string
	url      string

	mu        sync.Mutex
	streams   []*tapStream
	freezeOn  []byte
	freezeGen uint64
	frozen    bool
}

func startNATSTap(t *testing.T, target string) *natsTap {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q the tap relays to: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the NATS tap: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	tapped := *server
	tapped.Host = listener.Addr().String()
	tap := &natsTap{listener: listener, target: server.Host, url: tapped.String()}
	go tap.serve()
	return tap
}

func (tap *natsTap) freezeAt(subject string) {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	tap.freezeOn = []byte(subject)
	tap.freezeGen++
	tap.frozen = false
}

func (tap *natsTap) serve() {
	for {
		client, err := tap.listener.Accept()
		if err != nil {
			return
		}
		go tap.relay(client)
	}
}

func (tap *natsTap) relay(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", tap.target)
	if err != nil {
		return
	}
	defer server.Close()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	stream := tap.newStream()
	buf := make([]byte, 32*1024)
	var (
		seenGen  uint64
		tail     []byte
		boundary []byte
	)
	for {
		n, readErr := client.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if tap.recordAndForward(stream, chunk, &seenGen, &tail, &boundary) {
				if _, writeErr := server.Write(chunk); writeErr != nil {
					return
				}
			}
		}
		if readErr != nil {
			return
		}
	}
}

func (tap *natsTap) newStream() *tapStream {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	stream := &tapStream{}
	tap.streams = append(tap.streams, stream)
	return stream
}

func (tap *natsTap) recordAndForward(stream *tapStream, chunk []byte, seenGen *uint64, tail, boundary *[]byte) bool {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	stream.sent = append(stream.sent, chunk...)
	if tap.frozen {
		stream.withheld = append(stream.withheld, chunk...)
		return false
	}
	if len(tap.freezeOn) == 0 {
		return true
	}
	if *seenGen != tap.freezeGen {
		*seenGen = tap.freezeGen
		*tail = (*tail)[:0]
	}
	keep := len(tap.freezeOn) - 1
	matched := bytes.Contains(chunk, tap.freezeOn)
	if !matched && len(*tail) > 0 {
		prefix := chunk
		if len(prefix) > keep {
			prefix = prefix[:keep]
		}
		*boundary = append((*boundary)[:0], *tail...)
		*boundary = append(*boundary, prefix...)
		matched = bytes.Contains(*boundary, tap.freezeOn)
	}
	if matched {
		tap.frozen = true
		stream.withheld = append(stream.withheld, chunk...)
		*tail = (*tail)[:0]
		return false
	}
	if keep > 0 {
		if len(chunk) >= keep {
			*tail = append((*tail)[:0], chunk[len(chunk)-keep:]...)
		} else {
			if drop := len(*tail) + len(chunk) - keep; drop > 0 {
				copy(*tail, (*tail)[drop:])
				*tail = (*tail)[:len(*tail)-drop]
			}
			*tail = append(*tail, chunk...)
		}
	}
	return true
}

func (tap *natsTap) hasSent(text string) bool {
	sent, _ := tap.envelopeStatus(text)
	return sent
}

func (tap *natsTap) envelopeStatus(text string) (sent, withheld bool) {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	needle := []byte(text)
	for _, stream := range tap.streams {
		if bytes.Contains(stream.sent, needle) {
			sent = true
			if tap.frozen && bytes.Contains(stream.withheld, needle) {
				return true, true
			}
		}
	}
	return sent, false
}

func TestNATSTapFindsAnEnvelopeAcrossInterleavedConnections(t *testing.T) {
	t.Parallel()
	startBackend := func(t *testing.T) (string, <-chan net.Conn) {
		t.Helper()
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatalf("listen for the tap backend: %v", err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		accepted := make(chan net.Conn, 4)
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				accepted <- conn
			}
		}()
		return "nats://" + listener.Addr().String(), accepted
	}
	dialTap := func(t *testing.T, tap *natsTap, accepted <-chan net.Conn) (client, server net.Conn) {
		t.Helper()
		addr := tap.listener.Addr().String()
		client, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatalf("dial the tap at %s: %v", addr, err)
		}
		t.Cleanup(func() { _ = client.Close() })
		server = testwait.Receive(t, "the tap dialing the backend", accepted)
		t.Cleanup(func() { _ = server.Close() })
		return client, server
	}
	sendAndDrain := func(t *testing.T, client, server net.Conn, chunk string) {
		t.Helper()
		if deadline, ok := testwait.GiveUpAt(t); ok {
			if err := client.SetWriteDeadline(deadline); err != nil {
				t.Fatalf("set client write deadline: %v", err)
			}
			if err := server.SetReadDeadline(deadline); err != nil {
				t.Fatalf("set server read deadline: %v", err)
			}
		}
		if _, err := io.WriteString(client, chunk); err != nil {
			t.Fatalf("write %q to tap: %v", chunk, err)
		}
		got := make([]byte, len(chunk))
		if _, err := io.ReadFull(server, got); err != nil {
			t.Fatalf("read %q from tap backend: %v", chunk, err)
		}
		if string(got) != chunk {
			t.Fatalf("backend read %q, want %q", string(got), chunk)
		}
	}

	t.Run("A prefix B PING A suffix finds A envelope", func(t *testing.T) {
		backendURL, accepted := startBackend(t)
		tap := startNATSTap(t, backendURL)
		clientA, serverA := dialTap(t, tap, accepted)
		clientB, serverB := dialTap(t, tap, accepted)

		const (
			prefix   = `PUB notifications.dispatch.issue.KMB.KMB-1.comment.created 26` + "\r\n" + `{"event_id":`
			suffix   = `"dispatch-1"}` + "\r\n"
			envelope = `"event_id":"dispatch-1"`
		)
		sendAndDrain(t, clientA, serverA, prefix)
		sendAndDrain(t, clientB, serverB, "PING\r\n")
		sendAndDrain(t, clientA, serverA, suffix)

		if !tap.hasSent(envelope) {
			t.Fatalf("tap.hasSent(%q) = false after A-prefix, B-PING, A-suffix; want true", envelope)
		}
	})

	t.Run("A prefix plus B suffix does not create an envelope", func(t *testing.T) {
		backendURL, accepted := startBackend(t)
		tap := startNATSTap(t, backendURL)
		clientA, serverA := dialTap(t, tap, accepted)
		clientB, serverB := dialTap(t, tap, accepted)

		const (
			prefix   = `{"event_id":`
			suffix   = `"dispatch-2"}`
			envelope = `"event_id":"dispatch-2"`
		)
		sendAndDrain(t, clientA, serverA, prefix)
		sendAndDrain(t, clientB, serverB, suffix)

		if tap.hasSent(envelope) {
			t.Fatalf("tap.hasSent(%q) = true across connection A prefix and connection B suffix; want false", envelope)
		}
	})
}

// If this test fails because it is brittle, delete it.
//
// It runs one pair on a hub with no kept-notices stream, as production runs until the topology Job
// of a release that declares the stream makes it, and one on a hub that holds it: the expiry pass
// must not hold up the handover in either.
func TestAPublisherCutFromNATSHandsOverWithin10Seconds(t *testing.T) {
	t.Parallel()
	for _, kept := range []bool{false, true} {
		t.Run(fmt.Sprintf("kept-notices stream %t", kept), func(t *testing.T) {
			t.Parallel()
			dispatchSlots.reserve(t, 2)
			pair := startOutboxPairOn(t, newKeptNoticesPair(t, kept))
			scene := newOutboxScene(t, pair, 3, 1, 1)
			t.Run("cut", func(t *testing.T) {
				publisher, _ := waitForPublisher(t, pair)
				proxy := pair.proxy(publisher)
				defer proxy.Restore()
				scene.handOver(t, publisher, "its NATS connection was cut", proxy.Cut)
			})
			if t.Failed() {
				return
			}
			t.Run("silent cut", func(t *testing.T) {
				publisher, _ := waitForPublisher(t, pair)
				standby := pair.other(publisher)
				reading := testwait.ReadingContext(t)
				testwait.Until(t, "the standby reconnecting to NATS", func() (string, bool) {
					return standby.natsReading(reading)
				})
				proxy := pair.proxy(publisher)
				defer proxy.Restore()
				scene.handOver(t, publisher, "its NATS connection went silent", proxy.Freeze)
			})
		})
	}
}

func (s *outboxScene) handOver(t *testing.T, publisher *dispatchProcess, what string, cut func()) {
	t.Helper()
	before := s.deliveredCount()
	stop := s.writeAtRate(t, 4, s.pair.a, s.pair.b)
	defer stop()
	testwait.Until(t, "the publisher publishing comments", func() (int, bool) {
		delivered := s.deliveredCount()
		return delivered, delivered >= before+4
	})

	at := time.Now()
	cut()
	s.requireTakeOver(t, s.pair.other(publisher), at, what)
	released := publisher.waitForOutboxLine(t, releasedHold, at)
	if released.reason != "NATS lost" {
		t.Errorf("the publisher released the hold for %q after %s, want NATS lost: %s", released.reason, what, released.text)
	}
	s.deliverEightMore(t, stop)
	s.requireOnceAndInOrder(t)
}

func (s *outboxScene) deliverEightMore(t *testing.T, stop func()) {
	t.Helper()
	written := s.writtenCount()
	testwait.Until(t, "eight more comments written", func() (int, bool) {
		count := s.writtenCount()
		return count, count >= written+8
	})
	stop()
	s.waitDelivered(t)
}

// If this test fails because it is brittle, delete it.
func TestAFrozenPublisherSendsNothingWhenItResumes(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startOutboxPair(t)
	scene := newOutboxScene(t, pair, 3, 1, 1)
	publisher, _ := waitForPublisher(t, pair)
	standby := pair.other(publisher)
	for index := range 4 {
		if err := scene.write(standby, scene.issues[index%len(scene.issues)], fmt.Sprintf("Before the stop %d.", index)); err != nil {
			t.Fatalf("write a comment: %v", err)
		}
	}
	scene.waitDelivered(t)

	stopped, unfinished := scene.stopInsideAWrite(t, publisher, scene.issues[0])
	stop := scene.writeAtRate(t, 4, standby)
	defer stop()
	scene.requireTakeOver(t, standby, stopped, "the publisher was stopped")
	scene.deliverEightMore(t, stop)

	tries := recordHoldTries(t, pair.database, outboxPublisherHold)
	resumed := publisher.signal(t, syscall.SIGCONT)
	lost := publisher.waitForOutboxLine(t, lostHold, resumed)
	t.Logf("the resumed process logged that it lost the hold %v after it resumed", lost.at.Sub(resumed).Round(time.Millisecond))
	if write := testwait.Receive(t, "the write that was open when the process stopped to answer", unfinished); write.err == nil {
		t.Errorf("the write that was open when the process stopped stored comment %s after the resume, though the take-over ended its session", write.commentID)
	}
	testwait.Until(t, "the resumed process to try for the publisher hold again", func() (int, bool) {
		made := tries(lost.instance)
		return made, made > 0
	})
	reading := testwait.Context(t)
	for process, want := range map[*dispatchProcess]bool{publisher: false, standby: true} {
		report, err := process.readHealthReport(reading)
		if err != nil || report.publishing() != want {
			t.Errorf("process %s's /healthz reads %v (%v), want outbox_publisher %v", pair.name(process), report, err, want)
		}
	}
	// The resumed process still writes, on database sessions of its own that it opened after the take-over.
	last := migrateRead[int64](t, pair.database, `select max(id) from events`)
	if err := scene.write(publisher, scene.issues[0], "After the resume."); err != nil {
		t.Fatalf("write a comment through the resumed process: %v", err)
	}
	scene.waitDelivered(t)
	publisher.Terminate(t)
	publisher.WaitExit(t, "its SIGTERM")
	testwait.UntilPolling(t, 100*time.Millisecond, "NATS to finish the resumed process's outbox connection, which leaves one open, the standby's", func() (int, bool) {
		open := 0
		for _, connection := range pair.natsServer.Connections(t) {
			if connection.Name == "dispatch-outbox" && connection.Stop == nil {
				open++
			}
		}
		return open, open == 1
	})
	for _, session := range scene.sessions() {
		session.receiveAllSent(t)
	}

	for session, frames := range scene.framesSince(resumed) {
		for _, frame := range frames {
			if frame.eventRow(t) > last {
				continue
			}
			t.Errorf("session %s received %s's event %s (%s) %v after the stopped publisher resumed, with nothing left to send but what the resumed process sent",
				session.id, frame.owner, frame.event, frame.kind, frame.at.Sub(resumed).Round(time.Millisecond))
		}
	}
	for _, line := range publisher.outboxLines(t) {
		switch {
		case line.message == sentBatch && line.started.After(stopped):
			t.Errorf("the stopped publisher logged a batch started after it was stopped: %s", line.text)
		case (line.message == tookHold || line.message == releasedHold) && !line.at.Before(resumed.Truncate(time.Millisecond)):
			t.Errorf("the resumed process logged %q: %s", line.message, line.text)
		}
	}
	scene.requireOnceAndInOrder(t)
}

func (s *outboxScene) stopInsideAWrite(t *testing.T, p *dispatchProcess, issue string) (stopped time.Time, unfinished <-chan commentWrite) {
	t.Helper()
	ctx, database, process := context.Background(), s.pair.database, roleProcessID(t, p)
	row, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the issue's row: %v", err)
	}
	defer func() { _ = row.Rollback(ctx) }()
	if _, err := row.Exec(ctx, `select from issues where key = $1 for update`, issue); err != nil {
		t.Fatalf("hold the row of %s: %v", issue, err)
	}
	answered := make(chan commentWrite, 1)
	go func() { answered <- s.rig.postComment(p, issue, "Open when the process stops.") }()

	awaitWriter := func(what, state string, arg int32) int32 {
		t.Helper()
		return testwait.Until(t, what, func() (int32, bool) {
			var pid int32
			if err := database.Pool.QueryRow(ctx, `
				select coalesce(min(a.pid), 0) from pg_stat_activity a join pg_locks l on l.pid = a.pid
				where a.datname = current_database() and right(a.application_name, 36) = $1
				  and l.locktype = 'advisory' and l.granted and l.mode = 'ExclusiveLock'
				  and l.classid::bigint = $2 and l.objid = (hashtext($3)::bigint & 4294967295)::oid
				  and `+state, process, store.OwnerLockNamespace, store.IssueOwner(issue).LockKey(), arg).Scan(&pid); err != nil {
				t.Fatalf("read the process's session that holds the lock of %s: %v", issue, err)
			}
			return pid, pid != 0
		})
	}
	writer := awaitWriter("the process's write to hold the issue's lock and wait for its row",
		`$4::integer = any(pg_blocking_pids(a.pid))`, int32(store.ConnForTest(row).PgConn().PID()))
	stopped = p.signal(t, syscall.SIGSTOP)
	waitFrozen(t, p, 10*time.Second)
	if err := row.Rollback(ctx); err != nil {
		t.Fatalf("let the row of %s go: %v", issue, err)
	}
	awaitWriter("the stopped process's transaction to sit open with the issue's lock",
		`a.pid = $4::integer and a.state = 'idle in transaction'`, writer)
	return stopped, answered
}
