//go:build unix

package main

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (s *pathStand) movePathTables(t *testing.T, away bool) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), s.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if err := pgx.BeginFunc(t.Context(), conn, func(tx pgx.Tx) error {
		for _, table := range pathTables {
			from, to := table, "away_"+table
			if !away {
				from, to = to, from
			}
			if _, err := tx.Exec(t.Context(), `alter table `+from+` rename to `+to); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (p pathSession) releasedProgram(t *testing.T, held *atomic.Pointer[string], options ...nats.Option) *nats.Conn {
	t.Helper()
	token := func() string { return *held.Load() }
	sign := func(nonce []byte) ([]byte, error) {
		proof, err := cipherclient.ConnectionProof(p.proof, token(), string(nonce))
		return []byte(proof), err
	}
	options = append(options, nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.TokenHandler(token),
		nats.IgnoreAuthErrorAbort(), nats.MaxReconnects(-1), nats.ReconnectWait(time.Second), nats.Timeout(10*time.Second))
	conn := p.letIn(t, func() (*nats.Conn, error) { return nats.Connect(p.hub, options...) })
	p.presents(conn, func() (string, error) { return p.contextOf(token()) })
	return conn
}

func countRefusals() (nats.Option, *atomic.Int64) {
	var refusals atomic.Int64
	return nats.ReconnectErrHandler(func(_ *nats.Conn, err error) {
		if errors.Is(err, nats.ErrAuthorization) {
			refusals.Add(1)
		}
	}), &refusals
}

func awaitRefusals(t *testing.T, what string, refusals *atomic.Int64, want int64) {
	t.Helper()
	testwait.Until(t, what, func() (int64, bool) {
		got := refusals.Load()
		return got, got >= want
	})
}

func (s *pathStand) requireNoPathCanBeTold(t *testing.T, p pathSession, before string) {
	t.Helper()
	p.refused(t, before, "with its token from before the outage")
	for process, broker := range s.brokers {
		token, told, problem := p.token(t, broker)
		if told != "" || problem != "try_again" {
			t.Errorf("during the outage process %d gives %s a token with the path %q and the problem %q, want none and try_again", process, p.name, told, problem)
		}
		p.refused(t, token, "with a token from the outage")
		if got, want := s.storedPathOf(t, broker, before), (storedPathAnswer{path: "unknown", problem: "try_again"}); got != want {
			t.Errorf("during the outage process %d answers the listener %+v for %s, want %+v", process, got, p.name, want)
		}
	}
}

func requireHeldToken(t *testing.T, client *cipherclient.Client, when, path, problem string) {
	t.Helper()
	token, err := client.Token(t.Context())
	if err != nil {
		t.Fatalf("%s the program has no token: %v", when, err)
	}
	if token.Path != path || token.PathProblem != problem {
		t.Errorf("%s the program holds a token with the path %q and the problem %q, want %q and %q", when, token.Path, token.PathProblem, path, problem)
	}
}

func TestAProgramIsBackOnItsPathByItselfAfterThePathsCouldNotBeRead(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative, startsOnNative}, []string{offersNative})
	native, released, fresh := s.session(t, "ses_on_native"), s.session(t, "ses_of_a_released_program"), s.session(t, "ses_new")
	native.requireAdmittedOn(t, "native")
	countNative, nativeRefused := countRefusals()
	countReleased, releasedRefused := countRefusals()
	var skipped atomic.Int64
	native.now = func() time.Time { return time.Now().Add(time.Duration(skipped.Load())) }
	client := native.client(t, s.brokers[1])
	program := native.program(t, client, countNative)
	var held atomic.Pointer[string]
	held.Store(new(released.releasedToken(t, s.brokers[0])))
	releasedProgram := released.releasedProgram(t, &held, countReleased)
	for _, begun := range []struct {
		conn    *nats.Conn
		session pathSession
		want    string
	}{{program, native, "native"}, {releasedProgram, released, "legacy"}} {
		if got, err := begun.session.pathOf(begun.conn); err != nil || got != begun.want {
			t.Fatalf("before the outage %s has the rights of %q (%v), want %s", begun.session.name, got, err, begun.want)
		}
	}
	before, _, _ := fresh.token(t, s.brokers[0])

	s.movePathTables(t, true)
	s.requireNoPathCanBeTold(t, fresh, before)
	held.Store(new(released.releasedToken(t, s.brokers[0])))
	awaitRefusals(t, "the hub to refuse the released program's token from the outage", releasedRefused, releasedRefused.Load()+2)
	awaitRefusals(t, "the hub to refuse the program's token from before the outage twice, and then its token from the outage", nativeRefused, 3)
	requireHeldToken(t, client, "during the outage", "", "try_again")
	s.movePathTables(t, false)
	back := native.now()
	skipped.Store(int64(cipherclient.PathAskEvery))

	if got := s.stored(t, fresh.name); got != "none" {
		t.Errorf("after the outage %s has the stored path %s, want none: nobody was admitted", fresh.name, got)
	}
	released.awaitBackOn(t, releasedProgram, "legacy")
	native.awaitBackOn(t, program, "native")
	if took := native.now().Sub(back); took > time.Minute {
		t.Errorf("the programs were back on their paths %s after the outage, want one minute at most", took)
	}
	requireHeldToken(t, client, "after the outage", "native", "")
}

func TestATypeScriptHostIsBackOnItsPathByItselfAfterThePathsCouldNotBeRead(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative, startsOnNative}, []string{offersNative})
	session := s.session(t, "ses_host")
	session.requireAdmittedOn(t, "native")
	const clockRate = 5
	session.clockRate = clockRate
	host := session.startHost(t, s.brokers[1], false)
	t.Cleanup(func() { t.Logf("the host said:\n%s", host.Output.String()) })
	first, _ := host.admittedOn(t, "native", -1)

	s.movePathTables(t, true)
	refused, _ := host.await(t, "the hub to refuse the host's token from the outage", func(events []pathHostEvent) int {
		return slices.IndexFunc(events, func(e pathHostEvent) bool {
			return e.Event == "refused" && e.Path == "" && e.Trade > events[first].Trade
		})
	})
	s.movePathTables(t, false)
	back, known := time.Now(), len(pathHostEvents(t, host.Output.String()))
	admitted, events := host.admittedOn(t, "native", refused)
	asked := known + slices.IndexFunc(events[known:], func(e pathHostEvent) bool { return e.Trade > events[known-1].Trade })
	between := func(first, second pathHostEvent) time.Duration {
		return time.Duration((second.TradedAtMs - first.TradedAtMs) * float64(time.Millisecond))
	}
	if idle := between(events[known-1], events[asked]); idle > time.Minute {
		t.Errorf("the host asked for a token %s of its own time after its last one from the outage, want one minute at most", idle)
	}
	waited := between(events[asked], events[admitted])
	if took := time.Since(back) + waited - waited/clockRate; took > time.Minute {
		t.Errorf("the host was back on its path %s after the outage, want one minute at most", took)
	}
	host.end(t)
}
