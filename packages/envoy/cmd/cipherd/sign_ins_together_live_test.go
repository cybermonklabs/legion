//go:build unix

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func answersAfter(wait time.Duration) func(ctx context.Context, client, server net.Conn) {
	return func(ctx context.Context, client, server net.Conn) {
		go func() {
			_, _ = io.Copy(server, client)
			_ = server.Close()
		}()
		answer := make([]byte, 64<<10)
		for {
			length, err := server.Read(answer)
			if err != nil || clock.Real().Sleep(ctx, wait) != nil {
				return
			}
			if _, err := client.Write(answer[:length]); err != nil {
				return
			}
		}
	}
}

type servicesStand struct {
	*pathStand
	metrics string
}

func newServicesStand(t *testing.T, cuts, readsTheStop bool, relay func(databaseURL string) string) servicesStand {
	t.Helper()
	s := servicesStand{pathStand: newPathStandOn(t, storetest.URL(t), deployedTimesBuild())}
	services := "BROKER_NATS_SERVICES=operator/-/*=" + pathOperator + " session-move/-/*=" + pathMover + " jsread/-/*=" + cutReader
	settings := []string{offersNative, config.NATSLoginDatabaseVariable + "=" + relay(storetest.DatabaseURL(t))}
	if cuts {
		services += " connection-cut/-/*=" + cutBroker
		settings = append(settings, "BROKER_NATS_SERVER_NAMES=example-hub-0",
			natscred.ServiceTokenFileEnvVar+"="+writeTempFile(t, "nats-token", []byte(s.platformToken(t, cutBroker)+"\n")))
	}
	holdKey, holdPublic := holdKeyText(t)
	if readsTheStop {
		settings = append(settings, "BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS="+holdPublic)
	}
	s.start(t, append(settings, services))
	if readsTheStop {
		s.holdWriters(t, holdKey)
	}
	s.metrics = s.brokers[0].MetricsAddr(t)
	return s
}

func (s servicesStand) signInTogether(t *testing.T, tokens []string) (refused int, longest time.Duration) {
	t.Helper()
	type signedIn struct {
		took time.Duration
		err  error
	}
	start, answers := make(chan struct{}), make(chan signedIn, len(tokens))
	for _, token := range tokens {
		go func() {
			<-start
			began := time.Now()
			conn, err := serviceAt(s.hub, token)
			answers <- signedIn{time.Since(began), err}
			if err == nil {
				conn.Close()
			}
		}()
	}
	close(start)
	for range tokens {
		got := testwait.Receive(t, "the hub's answer to a service", answers)
		longest = max(longest, got.took)
		if got.err != nil {
			refused++
		}
	}
	return refused, longest
}

func TestServicesThatSignInAtTheSameMomentAreAllLetIn(t *testing.T) {
	t.Parallel()
	const rounds, answerTakes = 5, 20 * time.Millisecond
	for name, row := range map[string]struct {
		services           int
		cuts, readsTheStop bool
	}{
		"40-that-ask-for-their-end": {40, true, false},
		"60-that-ask-for-the-stop":  {60, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServicesStand(t, row.cuts, row.readsTheStop, func(databaseURL string) string {
				address, _ := storetest.Relay(t, databaseURL, "disable", answersAfter(answerTakes))
				return address
			})
			for round := range rounds {
				var tokens []string
				for range row.services {
					tokens = append(tokens, s.podToken(t, uuid.NewString()))
				}
				refused, longest := s.signInTogether(t, tokens)
				t.Logf("round %d: the last of %d answers came after %s", round+1, len(tokens), longest.Round(time.Millisecond))
				if refused > 0 {
					t.Errorf("round %d: the hub refused %d of %d services that signed in at the same moment", round+1, refused, len(tokens))
				}
			}
			if t.Failed() {
				t.Logf("the decisions: %v", scrapeMetric(t, s.metrics, "broker_nats_callout_decisions_total"))
			}
		})
	}
}

func TestAReadThatHangsHoldsUpNoOtherService(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		cuts, readsTheStop bool
		table              string
	}{
		"of-an-end":   {true, false, "nats_ended"},
		"of-the-stop": {false, true, "nats_hold"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reads := &databaseReads{}
			s := newServicesStand(t, row.cuts, row.readsTheStop, func(databaseURL string) string { return reads.relay(t, databaseURL, 0) })
			testwait.Until(t, "a service to be let in while the read of another one hangs", func() (string, bool) {
				held := reads.hold(row.table)
				hangs := make(chan error, 1)
				token := s.podToken(t, uuid.NewString())
				go func() {
					conn, err := serviceAt(s.hub, token)
					if err == nil {
						conn.Close()
					}
					hangs <- err
				}()
				testwait.Receive(t, "the answer to the first service to hang", held.process)
				err := s.connectAccount(t, cutReader)
				inTime := len(hangs) == 0
				close(held.goOn)
				testwait.Receive(t, "the end of the service whose read hung", hangs)
				return fmt.Sprintf("the other service got %v, before the first one's end: %t", err, inTime), err == nil && inTime
			})
		})
	}
}
