//go:build unix

package main

import (
	"context"
	"io"
	"net"
	"slices"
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

func (s *pathStand) signInTogether(t *testing.T, tokens []string) (refused int, longest time.Duration) {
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
		services         int
		cuts, readsStops bool
	}{
		"40-and-the-ended-pods": {40, true, false},
		"60-and-the-ended-pods": {60, true, false},
		"40-and-the-stop":       {40, false, true},
		"60-and-the-stop":       {60, false, true},
		"40-and-both":           {40, true, true},
		"40-and-neither":        {40, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			loginURL, _ := storetest.Relay(t, storetest.DatabaseURL(t), "disable", answersAfter(answerTakes))
			s := newPathStandOn(t, storetest.URL(t), deployedTimesBuild())
			services := "BROKER_NATS_SERVICES=operator/-/*=" + pathOperator + " session-move/-/*=" + pathMover + " jsread/-/*=" + cutReader
			settings := []string{offersNative, config.NATSLoginDatabaseVariable + "=" + loginURL}
			if row.cuts {
				services += " connection-cut/-/*=" + cutBroker
				settings = append(settings, "BROKER_NATS_SERVER_NAMES=example-hub-0",
					natscred.ServiceTokenFileEnvVar+"="+writeTempFile(t, "nats-token", []byte(s.platformToken(t, cutBroker)+"\n")))
			}
			holdKey, holdPublic := holdKeyText(t)
			if row.readsStops {
				settings = append(settings, "BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS="+holdPublic)
			}
			s.start(t, slices.Concat(settings, []string{services}))
			if row.readsStops {
				s.holdWriters(t, holdKey)
			}
			metrics := s.brokers[0].MetricsAddr(t)
			for round := range rounds {
				var tokens []string
				for range row.services {
					tokens = append(tokens, s.podToken(t, uuid.NewString()))
				}
				refused, longest := s.signInTogether(t, tokens)
				t.Logf("round %d: the hub refused %d of %d services, and the last answer came after %s", round+1, refused, len(tokens), longest.Round(time.Millisecond))
				if refused > 0 {
					t.Errorf("round %d: the hub refused %d of %d services that signed in at the same moment", round+1, refused, len(tokens))
				}
			}
			t.Logf("decisions: %v", scrapeMetric(t, metrics, "broker_nats_callout_decisions_total"))
			t.Logf("reads: %v", scrapeMetric(t, metrics, "broker_nats_callout_reads_total"))
		})
	}
}
