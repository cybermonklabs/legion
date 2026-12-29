package redial

import (
	"errors"
	"fmt"
	"net"
	"syscall"
	"testing"
	"time"
)

var start = time.Date(2026, 12, 19, 15, 10, 20, 0, time.UTC)

type step struct {
	at       time.Duration
	err      error
	want     Line
	failures int
}

func run(t *testing.T, l *Log, steps []step) {
	t.Helper()
	for _, s := range steps {
		if got := l.Failed(start.Add(s.at), s.err); got != s.want || l.Failures() != s.failures {
			t.Fatalf("Failed at %s with %q answered %v with %d failures counted, want %v with %d", s.at, s.err, got, l.Failures(), s.want, s.failures)
		}
	}
}

var refused = errors.New("dial 10.0.0.1:7000: dial tcp 10.0.0.1:7000: connect: connection refused")

func TestTheFirstFailureIsLoggedThenTheSameOneOnceAMinute(t *testing.T) {
	var l Log
	run(t, &l, []step{
		{0, refused, Failure, 1},
		{time.Second, refused, Quiet, 2},
		{59 * time.Second, refused, Quiet, 3},
		{60 * time.Second, refused, Still, 4},
		{119 * time.Second, refused, Quiet, 5},
		{120 * time.Second, refused, Still, 6},
	})
	if !l.Since().Equal(start) {
		t.Errorf("Since is %s, want the first failure's %s", l.Since(), start)
	}
}

func TestAFailureOfAnotherTextIsLoggedAtOnceAndTheMinuteCountsFromIt(t *testing.T) {
	var l Log
	closed := errors.New("hello acknowledgement: EOF")
	run(t, &l, []step{
		{0, refused, Failure, 1},
		{10 * time.Second, closed, Failure, 2},
		{65 * time.Second, closed, Quiet, 3},
		{70 * time.Second, closed, Still, 4},
		{71 * time.Second, refused, Failure, 5},
	})
	if !l.Since().Equal(start) {
		t.Errorf("Since is %s, want the first failure's %s", l.Since(), start)
	}
}

func TestAConnectionStartsTheCountAgain(t *testing.T) {
	var l Log
	run(t, &l, []step{
		{0, refused, Failure, 1},
		{time.Second, refused, Quiet, 2},
	})
	l.Connected()
	if l.Failures() != 0 {
		t.Fatalf("Failures is %d after a connection, want 0", l.Failures())
	}
	run(t, &l, []step{{2 * time.Second, refused, Failure, 1}})
	if want := start.Add(2 * time.Second); !l.Since().Equal(want) {
		t.Errorf("Since is %s, want the first failure since the connection, %s", l.Since(), want)
	}
}

func TestTwoSocketsResetAlikeReadAsOneFailure(t *testing.T) {
	reset := func(localPort, port int) error {
		return fmt.Errorf("hello acknowledgement: %w", &net.OpError{Op: "read", Net: "tcp",
			Source: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 2), Port: localPort},
			Addr:   &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: port}, Err: syscall.ECONNRESET})
	}
	var l Log
	run(t, &l, []step{
		{0, reset(40001, 7000), Failure, 1},
		{time.Second, reset(40002, 7000), Quiet, 2},
		{2 * time.Second, reset(40003, 7001), Failure, 3},
	})
}

func TestDNSTimeoutsIgnoreTheResolverSocketsLocalPort(t *testing.T) {
	for _, operation := range []string{"read udp", "write udp", "read tcp", "write tcp"} {
		t.Run(operation, func(t *testing.T) {
			timeout := func(local, server, cause string) error {
				return &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{
					Name: "daemon.example", Server: server, IsTimeout: true,
					Err: fmt.Sprintf("%s %s->%s: %s", operation, local, server, cause),
				}}
			}
			var l Log
			run(t, &l, []step{
				{0, timeout("10.0.0.2:40001", "10.0.0.53:53", "i/o timeout"), Failure, 1},
				{time.Second, timeout("10.0.0.2:40002", "10.0.0.53:53", "i/o timeout"), Quiet, 2},
				{2 * time.Second, timeout("[2001:db8::2]:40003", "10.0.0.53:53", "i/o timeout"), Failure, 3},
				{3 * time.Second, timeout("[2001:db8::2]:40004", "10.0.0.53:53", "i/o timeout"), Quiet, 4},
				{4 * time.Second, timeout("[2001:db8::2]:40005", "10.0.0.54:53", "i/o timeout"), Failure, 5},
				{5 * time.Second, timeout("[2001:db8::2]:40006", "10.0.0.54:53", "network unreachable"), Failure, 6},
			})
		})
	}
}
