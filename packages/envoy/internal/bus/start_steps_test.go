package bus

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// startTries is what a server's settled record of its connections (testnats.Server.Connections)
// holds of the tries of a client's start, open and closed: taken is every connection the server
// took under the client's name; sent is those of them that sent it a message (ConnInfo.InMsgs), as
// a try's ensure sends the stream's requests, which a try does only once its handshake has
// connected; after is those it took under the name after the first that sent one (ConnInfo.Cid,
// which the server numbers in the order it takes connections).
type startTries struct {
	taken, sent, after int
}

// startTriesOf reads startTries for the client named name from server's settled record of its
// connections. A try whose handshake failed once its CONNECT had reached the server, at nats.go's
// connect timeout (connectTimeout, 5 s, on the real clock) among other ways, is taken under the
// name and sent nothing; so such a try that a loaded machine failed adds to taken alone. A start
// ends right after it closes its last try's connection, and one read of the server's listing at
// that moment can find that connection on neither its list of open connections nor its list of
// closed ones, and so miss a try; Connections reads until that record has settled.
func startTriesOf(t *testing.T, server *testnats.Server, name string) startTries {
	t.Helper()
	var tries startTries
	connections := server.Connections(t)
	var firstSent uint64
	for _, connection := range connections {
		if connection.Name != name {
			continue
		}
		tries.taken++
		if connection.InMsgs > 0 {
			if tries.sent == 0 || connection.Cid < firstSent {
				firstSent = connection.Cid
			}
			tries.sent++
		}
	}
	if tries.sent > 0 {
		for _, connection := range connections {
			if connection.Name == name && connection.Cid > firstSent {
				tries.after++
			}
		}
	}
	return tries
}

// A start that waits out refusals of its credential (WithCredentialWait) ends at once on an ensure
// of the stream that failed for any other reason, as a start without the wait does: here a single
// server refusing three copies of the stream, as the deployment's ENVOY_NATS_REPLICAS=3 is refused
// by a hub that is no cluster. Trying again cannot change that answer, and the start's hang guard
// (startHangGuard), the other way an ensure fails, has already waited out its whole bound. So
// exactly one connection of the start sends the server the ensure's requests, the server takes no
// connection of the start after that one, the start reports no refusal to its caller, and its error
// names the ensure's own failure and not the credential wait. The start once tried such an ensure
// again a second later, ten times, and ended saying the credential wait ran out. The row counts the
// connections that sent the server a request, not every connection of the start: a try before the
// ensure's whose handshake a loaded machine failed at nats.go's connect timeout (connectTimeout,
// 5 s, on the real clock) once its CONNECT had reached the server is still taken under the client's
// name, and the start rightly tries again after it (startTriesOf).
func TestAnEnsureThatFailsForAnotherReasonEndsTheStartAtItsFirstTry(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	name := "ensure-fails-" + t.Name()
	var refused atomic.Int32
	started := testwait.Now()
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithName(name), WithReplicas(3),
		WithCredentialWait(UntilGiveUp(t), func(error) { refused.Add(1) }, nil))...)
	took := testwait.Now().Sub(started)
	if client != nil {
		client.Close()
		t.Fatalf("a start whose ensure the server refused for its replica count started, after %s", took)
	}
	tries := startTriesOf(t, server, name)
	t.Logf("the start ended %s after it began; the server took %d connections of it, %d of which sent it a request: %v", took, tries.taken, tries.sent, err)
	if err == nil || !strings.Contains(err.Error(), "ENVOY_NATS_REPLICAS=3") {
		t.Fatalf("the start ended with %v, want the ensure's own failure, naming ENVOY_NATS_REPLICAS=3", err)
	}
	if strings.Contains(err.Error(), "credential wait") || credentialRefusal(err) {
		t.Fatalf("the start ended with %q, which names the credential wait or reads as a refusal of the credential, though nothing refused it", err)
	}
	if tries.sent != 1 {
		t.Fatalf("%d connections of the start sent the server a request, want 1: the ensure's failure ends the start at its first try that connected", tries.sent)
	}
	if tries.after != 0 {
		t.Fatalf("the server took %d connections of the start after the one that sent the ensure's requests, want none: the ensure's failure ends the start at that try", tries.after)
	}
	if n := refused.Load(); n != 0 {
		t.Fatalf("the start reported %d refusals of its credential, want none", n)
	}
}

// A start that met no refusal of its credential ends after main's ten tries in a row, whatever its
// bound, and where main's connect ends, a second after the tenth (connectTrying), with its last
// try's own error, naming the step that failed, and not with words of the credential wait it never
// needed.
func TestACredentialWaitThatMetNoRefusalEndsWithItsLastTrysOwnError(t *testing.T) {
	t.Parallel()
	other := errors.New("nats: no servers available for connection")
	clock := &fakeStartClock{at: time.Date(2026, 11, 22, 0, 3, 50, 0, time.UTC)}
	tries := 0
	_, err := waitOutCredentialRefusals(3*time.Second, nil, clock, func() (*Client, error) {
		tries++
		return nil, other
	})
	if tries != connectTries {
		t.Errorf("the start made %d tries, want main's %d, a second apart, its bound of 3 s notwithstanding", tries, connectTries)
	}
	if want := slices.Repeat([]time.Duration{connectRetryWait}, connectTries); !slices.Equal(clock.slept, want) {
		t.Errorf("the start waited %v, want main's %v, a wait after each try, the tenth too", clock.slept, want)
	}
	if !errors.Is(err, other) {
		t.Fatalf("the start ended with %v, want its last try's error", err)
	}
	if strings.Contains(err.Error(), "credential") || strings.Contains(err.Error(), "refus") {
		t.Fatalf("the start ended with %q, which names a credential wait or a refusal it never met", err)
	}
}
