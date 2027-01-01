package testnats

import (
	"flag"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const leakPoll = 50 * time.Millisecond

var leakMu sync.Mutex

var listingCleanupProbe = flag.String("testnats.listing_probe", "", "log the listing fixture's connection cleanup")

func probeListingCleanup(t testing.TB) bool {
	if t.Name() != "TestASameStatusListingThatMovesAChildWaitsForTheExclusiveTreePass/a_title-only_listing_of_a_child_in_its_live_tree_applies_on_the_admission_path" {
		return false
	}
	switch *listingCleanupProbe {
	case "":
		return false
	case "observe", "after-cutoff", "leave-open":
		return true
	default:
		t.Fatalf("unknown listing cleanup probe mode %q", *listingCleanupProbe)
		return false
	}
}

func fixtureOpenedNone(s *server) {
	leakMu.Lock()
	defer leakMu.Unlock()
	s.fixtureConns = nil
}

func fixtureOpened(s *server, conn *nats.Conn) {
	leakMu.Lock()
	defer leakMu.Unlock()
	s.fixtureConns = append(s.fixtureConns, conn)
}

func cids(open []Connection) map[uint64]bool {
	ids := make(map[uint64]bool, len(open))
	for _, c := range open {
		ids[c.CID] = true
	}
	return ids
}

func armLeakCheck(t testing.TB, s *server) {
	t.Helper()
	open, err := readConnections(s)
	if err != nil {
		t.Fatalf("read the NATS server's connections to arm the leak check: %v", err)
	}
	if !slices.ContainsFunc(open, func(c Connection) bool { return c.Name == t.Name() }) {
		t.Fatalf("the leak check cannot see its own client %q among the %d connections %v the NATS server reports: an empty answer at the end of %s would prove nothing about what it left open",
			t.Name(), len(open), open, t.Name())
	}
	armed := cids(open)
	t.Cleanup(func() { leakCheck(t, s, armed) })
}

func leakCheck(t testing.TB, s *server, armed map[uint64]bool) {
	read := func() ([]Connection, error) {
		connections, err := readConnections(s)
		if probeListingCleanup(t) {
			t.Logf("NATS listing server snapshot at=%s armed=%v connections=%v err=%v", time.Now().Format(time.RFC3339Nano), armed, connections, err)
		}
		return connections, err
	}
	left, err := settled(t, read, armed)
	if err != nil {
		t.Errorf("read the NATS server's connections at the end of %s: %v", t.Name(), err)
	}
	if len(left) > 0 {
		t.Errorf("%s left %d client connection(s) %v open on its NATS server. One this fixture opened it closes now, and no test after this one is failed for it; one the fixture did not open nothing here can close, and the next test of this binary to take the server is failed in this test's name. A test closes every client it opens, and testnats.Connect closes the caller's for it",
			t.Name(), len(left), left)
	}
	recordLeft(s, t.Name(), left)
	closeFixtureConnections(s)
	if err == nil && len(left) == 0 {
		recordLeft(s, t.Name(), nil)
		return
	}
	left, err = settled(t, read, armed)
	if err != nil {
		t.Errorf("read the NATS server's connections after closing %s's fixture clients: %v", t.Name(), err)
		return
	}
	recordLeft(s, t.Name(), left)
}

func closeFixtureConnections(s *server) {
	leakMu.Lock()
	ours := s.fixtureConns
	s.fixtureConns = nil
	leakMu.Unlock()
	for _, conn := range ours {
		conn.Close()
	}
}

func recordLeft(s *server, test string, left []Connection) {
	leakMu.Lock()
	defer leakMu.Unlock()
	if len(left) == 0 {
		s.leftOpen, s.leftOpenBy = nil, ""
		return
	}
	s.leftOpen, s.leftOpenBy = left, test
}

func leftByTheLastTest(s *server, found []Connection) (string, bool) {
	leakMu.Lock()
	defer leakMu.Unlock()
	if s.leftOpenBy == "" || len(found) == 0 {
		return s.leftOpenBy, false
	}
	recorded := cids(s.leftOpen)
	for _, c := range found {
		if !recorded[c.CID] {
			return s.leftOpenBy, false
		}
	}
	return s.leftOpenBy, true
}

func settled(t testing.TB, read func() ([]Connection, error), armed map[uint64]bool) ([]Connection, error) {
	end := testwait.Context(t)
	for {
		left, err := opened(read, armed)
		if (err == nil && len(left) == 0) || end.Err() != nil {
			return left, err
		}
		select {
		case <-end.Done():
		case <-time.After(leakPoll):
		}
	}
}

func opened(read func() ([]Connection, error), armed map[uint64]bool) ([]Connection, error) {
	open, err := read()
	if err != nil {
		return nil, err
	}
	var left []Connection
	for _, c := range open {
		if !armed[c.CID] {
			left = append(left, c)
		}
	}
	return left, nil
}

func armServerLeakCheck(t testing.TB, read func() ([]Connection, error)) {
	t.Helper()
	open, err := read()
	if err != nil {
		t.Fatalf("read the connections of %s's own NATS server to arm the leak check: %v", t.Name(), err)
	}
	armed := cids(open)
	t.Cleanup(func() {
		left, err := settled(t, read, armed)
		if err != nil {
			t.Errorf("read the connections of %s's own NATS server at its end: %v", t.Name(), err)
		}
		if len(left) > 0 {
			t.Errorf("%s left %d client connection(s) %v open on its own NATS server. A test closes every client it opens: one left open reconnects to the server's address after the server is gone",
				t.Name(), len(left), left)
		}
	})
}
