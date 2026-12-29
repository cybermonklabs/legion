package bus

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

const otherSessionsTraffic = 24

const scanSession = "ses_scan"

func TestASessionConsumerHandsOverItsOwnMessagesInBothFormsBehindOtherSessionsTraffic(t *testing.T) {
	t.Parallel()
	for _, released := range []bool{true, false} {
		name := "sent while the pull waits"
		if released {
			name = "stored while the session was released"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			consumers.pullExpires = pastTheDeadline(t)
			ctx := testwait.Context(t)
			subjects := [...]string{contracts.LegacyAgentSubject(scanSession), contracts.AgentSubject("INFRA", scanSession)}
			register := func() *SessionPull {
				t.Helper()
				if _, err := consumers.Ensure(ctx, scanSession, subjects[:1], 0); err != nil {
					t.Fatalf("ensure the scan consumer: %v", err)
				}
				if _, err := consumers.RestartAtFloor(ctx, scanSession, subjects[:1]); err != nil {
					t.Fatalf("restart the scan consumer at its floor: %v", err)
				}
				return pullSession(t, consumers, scanSession)
			}

			publishOtherSessions(t, owner, 2)
			pull := register()
			if released {
				pull.Stop()
				if _, err := consumers.Delete(ctx, scanSession, nil); err != nil {
					t.Fatalf("delete the released consumer: %v", err)
				}
			} else {
				waitUntil(t, "the server to hold the empty session pull", func() (bool, string) {
					info := consumerInfo(t, consumers, scanSession)
					return info.NumWaiting > 0 && info.NumAckPending == 0,
						fmt.Sprintf("%d requests waiting, %d messages awaiting ack", info.NumWaiting, info.NumAckPending)
				})
			}

			publishOtherSessions(t, owner, otherSessionsTraffic)
			var sequences [len(subjects)]uint64
			for i, subject := range subjects {
				sequences[i] = publishStored(t, owner, subject, "the session's own message")
			}
			if released {
				publishOtherSessions(t, owner, 4)
				pull = register()
			}
			for i, subject := range subjects {
				got := next(t, pull)
				if got.StreamSeq != sequences[i] || got.Subject != subject {
					t.Fatalf("handed over %d on %s, want %d on %s", got.StreamSeq, got.Subject, sequences[i], subject)
				}
				if err := got.Ack(); err != nil {
					t.Fatalf("ack %d: %v", got.StreamSeq, err)
				}
			}
			requireMarkerNext(t, owner, pull, subjects[0])
		})
	}
}

func publishOtherSessions(t *testing.T, owner *Client, count int) {
	t.Helper()
	for i := range count {
		publishStored(t, owner, contracts.LegacyAgentSubject(fmt.Sprintf("ses_other_%d", i%2)), "another session's message")
	}
}

func TestTheListenerRefusesAServerItsSessionConsumersCannotRunOn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		version string
		refused bool
	}{
		{"2.10.29", true},
		{"2.11.17", true},
		{"2.12.4", true},
		{"2.12.5", false},
		{"2.15.4", false},
	} {
		t.Run(row.version, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.StartAnnouncing(t, row.version)
			options := answered(t, WithEnvironment(testnats.SeedOnly("")))
			plain, err := Connect([]string{uri}, options...)
			if err != nil {
				t.Fatalf("control connection to %s: %v", row.version, err)
			}
			t.Cleanup(plain.Close)
			if got := plain.Connection().ConnectedServerVersion(); got != row.version {
				t.Fatalf("broker announced %q, want %q", got, row.version)
			}

			tapped, sent := tapClient(t, uri)
			lane, _, err := ConnectRoleLane([]string{tapped}, "test-machine", func(*nats.Msg) {}, options...)
			if lane != nil {
				t.Cleanup(lane.Close)
			}
			subscribed := strings.Contains(sent(), "SUB "+contracts.RoleTopicPrefix)
			if row.refused && (lane != nil || subscribed || err == nil || !strings.Contains(err.Error(), natsversion.ListenerReleases)) {
				t.Fatalf("the role lane on %s: connected %t, subscribed %t, error %v; want a version refusal, before it subscribes to a role message", row.version, lane != nil, subscribed, err)
			} else if !row.refused && (err != nil || lane == nil || !subscribed) {
				t.Fatalf("the role lane on %s: connected %t, subscribed %t, error %v; want a subscribed connection", row.version, lane != nil, subscribed, err)
			}

			consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, options...)
			if consumers != nil {
				t.Cleanup(consumers.Close)
			}
			if row.refused {
				if consumers != nil || errors.Unwrap(err) == nil || errors.Is(err, natsversion.ErrNotConnected) {
					t.Fatalf("connect session consumers to %s: connected %t, error %v; want a version refusal", row.version, consumers != nil, err)
				}
				if !strings.Contains(err.Error(), row.version) || !strings.Contains(err.Error(), natsversion.ListenerReleases) {
					t.Fatalf("version refusal = %v, want the rejected version %s and the releases the listener takes, %s", err, row.version, natsversion.ListenerReleases)
				}
			} else if err != nil || consumers == nil {
				t.Fatalf("connect session consumers to %s: connected %t, error %v; want a connection", row.version, consumers != nil, err)
			}
		})
	}
}

func tapClient(t *testing.T, target string) (tapped string, sent func() string) {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	address := server.Host
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	var (
		mu   sync.Mutex
		read bytes.Buffer
	)
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			upstream, err := net.Dial("tcp", address)
			if err != nil {
				_ = client.Close()
				return
			}
			go func() {
				defer func() { _ = client.Close() }()
				_, _ = io.Copy(client, upstream)
			}()
			go func() {
				defer func() { _ = upstream.Close() }()
				_, _ = io.Copy(upstream, io.TeeReader(client, writerFunc(func(p []byte) (int, error) {
					mu.Lock()
					defer mu.Unlock()
					return read.Write(p)
				})))
			}()
		}
	}()
	server.Host = listener.Addr().String()
	return server.String(), func() string {
		mu.Lock()
		defer mu.Unlock()
		return read.String()
	}
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
