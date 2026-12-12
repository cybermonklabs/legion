package agent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/testtmp"
)

// claimServer is the server's side of agent/v1 for the claim call alone: it counts each claim,
// holds it until hold is closed or the claim's connection ends, and answers no run.
type claimServer struct {
	claims atomic.Int64
	// arrived takes a value for each claim the server takes, while it has room.
	arrived chan struct{}
	hold    chan struct{}
}

// newClaimServer is a claimServer on a socket of the test's own, and the agent's client of it.
// With held false it answers each claim at once.
func newClaimServer(t *testing.T, held bool) (*claimServer, agentwire.Client) {
	t.Helper()
	server := &claimServer{arrived: make(chan struct{}, 64), hold: make(chan struct{})}
	if !held {
		close(server.hold)
	}
	path := testtmp.Socket(t, "claims.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var serving sync.WaitGroup
	t.Cleanup(func() {
		_ = listener.Close()
		if held {
			close(server.hold)
		}
		serving.Wait()
	})
	serving.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			serving.Go(func() { server.serve(t, conn) })
		}
	})
	return server, agentwire.Client{Path: path, Secret: make([]byte, agentwire.SecretSize)}
}

// serve answers the one claim conn carries with no run, once hold is closed or conn ends.
func (s *claimServer) serve(t *testing.T, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	payload, err := agentwire.ReadFrame(conn, agentwire.MaxRequestLimit)
	if errors.Is(err, io.EOF) {
		return
	}
	if err != nil {
		t.Errorf("read the request: %v", err)
		return
	}
	var request agentwire.Request
	if err := json.Unmarshal(payload, &request); err != nil {
		t.Errorf("decode the request: %v", err)
		return
	}
	if request.Call != agentwire.CallClaim {
		t.Errorf("the agent made the call %q, where this server answers claims alone", request.Call)
		return
	}
	s.claims.Add(1)
	select {
	case s.arrived <- struct{}{}:
	default:
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = conn.Read(make([]byte, 1))
	}()
	select {
	case <-s.hold:
	case <-ended:
		return
	}
	body, _ := json.Marshal(agentwire.ClaimAnswer{})
	reply, _ := json.Marshal(agentwire.Answer{Body: body})
	header := make([]byte, 4)
	binary.BigEndian.PutUint32(header, uint32(len(reply)))
	_, _ = conn.Write(append(header, reply...))
}

// exitingAgent is an agent of client with every slot free.
func exitingAgent(client agentwire.Client) *agent {
	return &agent{client: client, config: Config{Slots: 8}, held: map[string]*worker{}, claimed: make(chan struct{}, 1), exit: make(chan struct{})}
}

// TestAnAgentThatMustExitClaimsNoMoreRuns: once the watchdog has counted stuckLimit goroutines
// stuck, the agent leaves its claim loop with errStuck and claims no run more. A run it claimed
// then would start under an agent that is leaving, and a claim the server holds keeps the agent
// from leaving for up to the server's claim wait (goingClaimWait, 25 s), so the server starts no
// other agent meanwhile, and the row "a tool and a model stream that ignore their context" of
// cmd/dispatch's agent tests (requireTheWatchdogEndsAStuckAgent), which waits 90 s for the next
// agent, can see none.
func TestAnAgentThatMustExitClaimsNoMoreRuns(t *testing.T) {
	t.Run("an exit signalled before the claim loop claims no run", func(t *testing.T) {
		// Go's select picks at random among the cases that are ready, so a loop that waits on the
		// exit beside a free slot claims in about half of its tries: 64 tries leave it no chance.
		server, client := newClaimServer(t, false)
		for try := 1; try <= 64; try++ {
			a := exitingAgent(client)
			a.exitOnce.Do(func() { close(a.exit) })
			if err := a.claim(t.Context()); !errors.Is(err, errStuck) {
				t.Fatalf("try %d: claim ended %v, want errStuck", try, err)
			}
		}
		if claims := server.claims.Load(); claims != 0 {
			t.Fatalf("64 agents whose watchdog had counted %d goroutines stuck made %d claims, want none: each claimed run would start under an agent that is leaving", stuckLimit, claims)
		}
	})
	t.Run("an exit signalled during a held claim ends the claim loop within 2 s", func(t *testing.T) {
		server, client := newClaimServer(t, true)
		a := exitingAgent(client)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ended := make(chan error, 1)
		go func() { ended <- a.claim(ctx) }()
		select {
		case <-server.arrived:
		case <-time.After(10 * time.Second):
			t.Fatal("the agent made no claim within 10 s")
		}
		a.exitOnce.Do(func() { close(a.exit) })
		select {
		case err := <-ended:
			if !errors.Is(err, errStuck) {
				t.Fatalf("claim ended %v, want errStuck", err)
			}
		case <-time.After(2 * time.Second):
			cancel()
			<-ended
			t.Fatal("the claim loop went on past its exit while the server held its claim: an agent that must exit waits out the server's claim wait")
		}
	})
}
