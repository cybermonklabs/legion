package bus

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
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
			// The pull's stall check (twice sessionPullHeartbeat) runs on this clock; held, it never
			// ends a read the server answers late.
			consumers.pullClock = clocktest.Held()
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

func TestTheListenerRefusesAServerThatSkipsAFilter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		version string
		refused bool
	}{
		{"2.10.29", true},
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

			consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, options...)
			if consumers != nil {
				t.Cleanup(consumers.Close)
			}
			if row.refused {
				if consumers != nil || errors.Unwrap(err) == nil || errors.Is(err, natsversion.ErrNotConnected) {
					t.Fatalf("connect session consumers to %s: connected %t, error %v; want a version refusal", row.version, consumers != nil, err)
				}
				if !strings.Contains(err.Error(), row.version) || !strings.Contains(err.Error(), natsversion.FixedReleases) {
					t.Fatalf("version refusal = %v, want the rejected version %s and fixed releases %s", err, row.version, natsversion.FixedReleases)
				}
			} else if err != nil || consumers == nil {
				t.Fatalf("connect session consumers to %s: connected %t, error %v; want a connection", row.version, consumers != nil, err)
			}
		})
	}
}
