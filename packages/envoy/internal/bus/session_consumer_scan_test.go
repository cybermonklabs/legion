package bus

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

// The run of other sessions' messages is longer than the number of distinct
// subjects in the block, the shape in which older NATS servers skipped a filter.
const otherSessionsTraffic = 24

// A released session's replacement consumer scans stored messages. An active
// session's consumer has already reached the end and waits for new messages.
// Both must deliver the session's own messages in both subject forms, in stream
// order, without delivering another session's traffic.
func TestASessionConsumerHandsOverItsOwnMessagesInBothFormsBehindOtherSessionsTraffic(t *testing.T) {
	t.Parallel()
	t.Run("stored while the session was released", func(t *testing.T) {
		owner, consumers := scanConsumers(t)
		pull, own := releasedAndRegisteredAgain(t, owner, consumers)
		requireHandedOver(t, owner, pull, own)
	})
	t.Run("sent while the pull waits", func(t *testing.T) {
		owner, consumers := scanConsumers(t)
		consumers.pullExpires = pastTheDeadline(t)
		consumers.SetBeforeNextPull(func(string) {
			t.Fatal("the pending pull ended before the messages were delivered")
		})
		publishOthers(t, owner, 2)
		pull := registerScanConsumer(t, consumers)
		// Wait for the server to hold the pull request with nothing delivered,
		// so the following publishes exercise a waiting pull, not a new scan.
		waitUntil(t, "the server to hold the empty session pull", func() (bool, string) {
			info := consumerInfo(t, consumers, scanSession)
			return info.NumWaiting > 0 && info.NumAckPending == 0,
				fmt.Sprintf("%d waiting requests, %d messages awaiting ack", info.NumWaiting, info.NumAckPending)
		})
		publishOthers(t, owner, otherSessionsTraffic)
		requireHandedOver(t, owner, pull, publishOwn(t, owner, scanSession))
	})
}

// The listener calls ConnectSessionConsumers at startup. Prove that the
// constructor refuses a connection after a successful handshake that reports
// an old version, not because the handshake failed or the version went unread.
func TestSessionConsumersRefuseAServerThatSkipsAFilter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		version string
		refused bool
	}{
		{"2.10.29", true},
		{"2.15.4", false},
	} {
		t.Run(row.version, func(t *testing.T) {
			uri := serverReportingVersion(t, row.version)
			consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, scanConnectOptions(t)...)
			if consumers != nil {
				defer consumers.Close()
			}
			if !row.refused {
				if err != nil || consumers == nil {
					t.Fatalf("connect to server version %s: consumers %v, error %v; want a connection", row.version, consumers != nil, err)
				}
				return
			}
			if _, refused := errors.AsType[sessionConsumerServerRefusal](err); consumers != nil || !refused || errors.Is(err, natsversion.ErrNotConnected) {
				t.Fatalf("connect to server version %s: consumers %v, error %v; want a server version refusal", row.version, consumers != nil, err)
			}
		})
	}
}

// serverReportingVersion implements the NATS handshake. The version reported
// in INFO is the only difference between the two connections.
func serverReportingVersion(t *testing.T, version string) string {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		stop := context.AfterFunc(t.Context(), func() { _ = conn.Close() })
		defer stop()
		if _, err := fmt.Fprintf(conn, `INFO {"server_id":"fake","version":%q,"proto":1,"headers":true,"max_payload":1048576}`+"\r\n", version); err != nil {
			return
		}
		lines := bufio.NewScanner(conn)
		for lines.Scan() {
			if lines.Text() == "PING" {
				if _, err := fmt.Fprint(conn, "PONG\r\n"); err != nil {
					return
				}
			}
		}
	}()
	return "nats://" + listener.Addr().String()
}

// scanSession is the session every case of this file follows its own messages for.
const scanSession = "ses_scan"

// scanSubjects is what scanSession registers: its own agent subject in the old form, as a plugin
// does on every heartbeat.
var scanSubjects = []string{contracts.LegacyAgentSubject(scanSession)}

// Release the first consumer before publishing the session's messages, so
// that the replacement must read them from storage.
func releasedAndRegisteredAgain(t *testing.T, owner *Client, consumers *SessionConsumers) (*SessionPull, []ownMessage) {
	t.Helper()
	ctx := testwait.Context(t)
	publishOthers(t, owner, 2)
	registerScanConsumer(t, consumers).Stop()
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Delete(ctx, scanSession, nil)
		return err
	}); err != nil {
		t.Fatalf("delete the consumer of %s at its release: %v", scanSession, err)
	}
	publishOthers(t, owner, otherSessionsTraffic)
	own := publishOwn(t, owner, scanSession)
	publishOthers(t, owner, 4)
	return registerScanConsumer(t, consumers), own
}

func registerScanConsumer(t *testing.T, consumers *SessionConsumers) *SessionPull {
	t.Helper()
	ctx := testwait.Context(t)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, scanSession, scanSubjects, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure the consumer of %s: %v", scanSession, err)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.RestartAtFloor(ctx, scanSession, scanSubjects)
		return err
	}); err != nil {
		t.Fatalf("restart the consumer of %s at its floor: %v", scanSession, err)
	}
	return pullSession(t, consumers, scanSession)
}

func scanConnectOptions(t *testing.T) []ConnectOption {
	t.Helper()
	return answered(t, WithEnvironment(func(string) (string, bool) { return "", false }))
}

func scanConsumers(t *testing.T) (*Client, *SessionConsumers) {
	t.Helper()
	_, uri := testnats.Start(t)
	opts := scanConnectOptions(t)
	owner, err := ConnectOwningStream([]string{uri}, opts...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, opts...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	return owner, consumers
}

// publishOthers stores n messages on two other sessions' agent subjects, in the old form, in turn.
func publishOthers(t *testing.T, owner *Client, n int) {
	t.Helper()
	for i := range n {
		publishStored(t, owner, contracts.LegacyAgentSubject(fmt.Sprintf("ses_other_%d", i%2)), "another session's message")
	}
}

// ownMessage is one message stored for the session: its stream sequence and subject.
type ownMessage struct {
	seq     uint64
	subject string
}

// publishOwn stores one message on session's agent subject in each form, the old form first, and
// returns them in stream order.
func publishOwn(t *testing.T, owner *Client, session string) []ownMessage {
	t.Helper()
	var own []ownMessage
	for _, subject := range []string{contracts.LegacyAgentSubject(session), contracts.AgentSubject("INFRA", session)} {
		own = append(own, ownMessage{seq: publishStored(t, owner, subject, "the session's own message"), subject: subject})
	}
	return own
}

// A marker stored after all the test traffic must be next after the two
// expected messages. An extra delivery would appear before it.
func requireHandedOver(t *testing.T, owner *Client, pull *SessionPull, want []ownMessage) {
	t.Helper()
	for _, message := range want {
		got := next(t, pull)
		if got.StreamSeq != message.seq || got.Subject != message.subject {
			t.Fatalf("handed over %d on %s, want %d on %s", got.StreamSeq, got.Subject, message.seq, message.subject)
		}
		if err := got.Ack(); err != nil {
			t.Fatalf("ack %d: %v", got.StreamSeq, err)
		}
	}
	requireMarkerNext(t, owner, pull, contracts.LegacyAgentSubject(scanSession))
}
