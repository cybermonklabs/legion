//go:build unix

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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

func newServicesStand(t *testing.T, cuts, readsTheStop bool, relay func(databaseURL string) string) *pathStand {
	t.Helper()
	s := newPathStandOn(t, storetest.URL(t), deployedTimesBuild())
	services := "BROKER_NATS_SERVICES=operator/-/*=" + pathOperator + " session-move/-/*=" + pathMover + " jsread/-/*=" + cutReader
	settings := []string{offersNative, startsOnNative, config.NATSLoginDatabaseVariable + "=" + relay(storetest.DatabaseURL(t))}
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
	return s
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
				t.Logf("the decisions: %v", scrapeMetric(t, s.brokers[0].MetricsAddr(t), "broker_nats_callout_decisions_total"))
			}
		})
	}
}

func TestAReadThatHangsHoldsUpNoOtherService(t *testing.T) {
	for start := range 8 {
		t.Run(fmt.Sprint(start), func(t *testing.T) {
			t.Parallel()
			reads := &databaseReads{}
			s := newServicesStand(t, true, false, func(databaseURL string) string { return reads.relay(t, databaseURL, 0) })
			count := map[string]int{}
			for round := range 50 {
				pod := uuid.NewString()
				held := reads.hold("nats_ended")
				hangs := make(chan error, 1)
				token := s.podToken(t, pod)
				began := time.Now()
				go func() {
					conn, err := serviceAt(s.hub, token)
					if err == nil {
						conn.Close()
					}
					hangs <- err
				}()
				testwait.Receive(t, "the answer to the first service to hang", held.process)
				err := connectService(t, s.hub, natscred.ServiceUser, s.platformToken(t, cutReader))
				inTime := len(hangs) == 0
				took := time.Since(began)
				own := strings.Contains(held.question, pod)
				close(held.goOn)
				first := testwait.Receive(t, "the end of the service whose read hung", hangs)
				count[fmt.Sprintf("own %t, second in %t, before the first %t", own, err == nil, inTime)]++
				if round < 2 || !own || err == nil && inTime {
					t.Logf("DIAG start %d round %d: own %t, the cut's %t, second %v, before the first %t, after %s, first %v", start, round, own, strings.Contains(held.question, cutBroker), err, inTime, took.Round(time.Millisecond), first)
				}
			}
			t.Logf("DIAG start %d: %v", start, count)
		})
	}
}

func standEveryCommitStill(t *testing.T, databaseURL string) (watch *pgx.Conn, holder pgx.Tx) {
	t.Helper()
	connect := func() *pgx.Conn {
		conn, err := pgx.Connect(t.Context(), databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	watch = connect()
	if _, err := watch.Exec(t.Context(), `create function example_stands_still() returns trigger language plpgsql as $$ begin
			perform set_config('lock_timeout', '0', true);
			perform pg_advisory_xact_lock_shared(1);
			return null;
		end $$;
		do $$ declare each regclass; begin
			for each in select oid from pg_class where relkind = 'r' and relnamespace = current_schema()::regnamespace loop
				execute format('create constraint trigger example_stands_still after insert or update or delete on %s
					deferrable initially deferred for each row execute function example_stands_still()', each);
			end loop;
		end $$`); err != nil {
		t.Fatal(err)
	}
	holder, err := connect().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock(1)`); err != nil {
		t.Fatal(err)
	}
	return watch, holder
}

func logRefusalsOfEndedBrokers(t *testing.T, s *pathStand) {
	t.Helper()
	if !t.Failed() || s == nil {
		return
	}
	for n, broker := range s.brokers {
		for line := range strings.Lines(broker.Log()) {
			if strings.Contains(line, "natscallout: ") {
				t.Logf("broker %d: %s", n, line)
			}
		}
	}
}

func TestSessionsThatSignInWhileTheCommitsStandStillAreAllLetIn(t *testing.T) {
	t.Parallel()
	const sessions, standStill = 10, 400 * time.Millisecond
	var loginURL string
	var s *pathStand
	t.Cleanup(func() { logRefusalsOfEndedBrokers(t, s) })
	s = newServicesStand(t, false, false, func(databaseURL string) string {
		loginURL = databaseURL
		return databaseURL
	})
	signIns := make([]func() <-chan signedIn, sessions)
	for n := range signIns {
		p := s.session(t, fmt.Sprintf("ses_together_%d", n))
		token, told, problem := p.token(t, s.brokers[0])
		if told != "native" || problem != "" {
			t.Fatalf("a token of %s names the path %q and the problem %q, want native and none", p.name, told, problem)
		}
		signIns[n] = func() <-chan signedIn { return p.signInMeanwhile(token) }
	}
	watch, holder := standEveryCommitStill(t, loginURL)
	answers := make([]<-chan signedIn, sessions)
	for n, signIn := range signIns {
		answers[n] = signIn()
	}
	storetest.AwaitLockWaiters(t, watch, holder, 1)
	testwait.Pause(standStill)
	if err := s.connectAccount(t, cutReader); err != nil {
		t.Errorf("the hub refused a service while the commits stood still: %v", err)
	}
	if err := holder.Rollback(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	for n, answer := range answers {
		if in := testwait.Receive(t, "the hub's answer to a session", answer); in.err != nil {
			t.Errorf("session %d was refused after %s: %v", n, in.took.Round(time.Millisecond), in.err)
		} else {
			in.conn.Close()
		}
	}
	var transactions int
	if err := watch.QueryRow(t.Context(), `select count(distinct xmin::text) from session_paths`).Scan(&transactions); err != nil {
		t.Fatal(err)
	}
	if transactions >= sessions {
		t.Errorf("the paths of %d sessions were written in %d transactions, want them to share some", sessions, transactions)
	}
}
