//go:build unix

package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

var (
	operatorProgram   = program{kind: config.NATSOperator, user: "service", inbox: natsgrant.OperatorInbox}
	stoppablePrograms = []program{
		{kind: config.NATSRoleService, user: "role-service", inbox: natsgrant.RoleServiceInbox},
		{kind: config.NATSRoleStorage, user: "role-storage", inbox: natsgrant.RoleStorageInbox},
	}
)

// stopOf is the stop of one set, as its operator sets and ends it through the routes of the auth service.
type stopOf struct {
	*setsStand
	*holdrecord.Client
	url, series, table string
}

func (s *setsStand) stops(t *testing.T, key ed25519.PrivateKey) (today, native stopOf) {
	t.Helper()
	of := func(set signedrecord.Set, url, series, table string) stopOf {
		client, err := holdrecord.New(holdrecord.Config{
			BrokerURL: "http://" + s.brokers[0].Addr, SigningKey: key, VerifyKeys: []ed25519.PublicKey{key.Public().(ed25519.PublicKey)}, Set: set,
			Token: func(context.Context) (string, error) {
				return s.platformToken(t, programAccount(config.NATSOperator)), nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return stopOf{setsStand: s, Client: client, url: url, series: series, table: table}
	}
	return of("", s.hub, "", "nats_hold"), of(signedrecord.Native, s.native.url(), onNewServersLabel, "nats_hold_native")
}

func (s stopOf) moveTo(t *testing.T, holdID string, phases ...natsgrant.OperatorPhase) {
	t.Helper()
	for _, phase := range phases {
		row, err := s.Row(t.Context())
		if err == nil {
			_, err = s.MoveRow(t.Context(), row.Gen, phase, holdID, "example")
		}
		if err != nil {
			t.Fatalf("move %s to %s: %v", s.table, phase, err)
		}
	}
}

func (s stopOf) write(t *testing.T, statement string) {
	t.Helper()
	if _, err := connectTo(t, s.databaseURL).Exec(t.Context(), statement); err != nil {
		t.Fatal(err)
	}
}

func (s stopOf) requireAllIn(t *testing.T, when string) {
	t.Helper()
	for _, p := range append([]program{operatorProgram}, stoppablePrograms...) {
		conn, err := s.signIn(t, s.url, p)
		if err != nil {
			t.Errorf("%s is refused at %s %s: %v", p, s.url, when, err)
			continue
		}
		conn.Close()
	}
	if unknown := s.scrape(t, "broker_nats_callout_hold_unknown", s.series); unknown != 0 {
		t.Errorf("the auth service cannot read %s %s", s.table, when)
	}
}

func (s stopOf) requireTheOperatorAlone(t *testing.T, when, reason string, unknown float64) {
	t.Helper()
	conn, err := s.signIn(t, s.url, operatorProgram)
	if err != nil {
		t.Errorf("the operator is refused at %s %s: %v", s.url, when, err)
	} else {
		conn.Close()
	}
	for _, p := range stoppablePrograms {
		s.requireRefused(t, s.url, s.series, p, reason, "at "+s.url+" "+when)
	}
	if got := s.scrape(t, "broker_nats_callout_hold_unknown", s.series); got != unknown {
		t.Errorf("the gauge of an unread %s is %v %s, want %v", s.table, got, when, unknown)
	}
}

func TestAStopOfOneSetStopsNobodyOnTheOther(t *testing.T) {
	t.Parallel()
	s := newSetsStand(t)
	s.native.start(t)
	key, text := holdKeyText(t)
	s.begin(t, append(s.onBothSets(), "BROKER_NATS_HOLD_READ=true", "BROKER_NATIVE_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS="+text)...)
	today, native := s.stops(t, key)
	if err := today.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.awaitIn(t, s.native.url(), operatorProgram)

	when := "while the new servers have no row"
	native.requireTheOperatorAlone(t, when, "hold_unknown", 1)
	today.requireAllIn(t, when)
	if err := native.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ stopped, other stopOf }{{native, today}, {today, native}} {
		row.stopped.requireAllIn(t, "before its stop")
		row.stopped.moveTo(t, "h-1", natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld)
		when = "while " + row.stopped.table + " is held"
		row.stopped.requireTheOperatorAlone(t, when, "held", 0)
		row.other.requireAllIn(t, when)
		row.stopped.write(t, `update `+row.stopped.table+` set phase = 'released'`)
		when = "while " + row.stopped.table + " holds a row that does not verify"
		row.stopped.requireTheOperatorAlone(t, when, "hold_unknown", 1)
		row.other.requireAllIn(t, when)
		row.stopped.write(t, `update `+row.stopped.table+` set phase = 'held'`)
		row.stopped.moveTo(t, "h-1", natsgrant.OperatorPhaseReleased)
		row.stopped.requireAllIn(t, "after its stop")
	}
}

func TestSignInsOnTheTwoSetsShareNoReadOfAStop(t *testing.T) {
	t.Parallel()
	s := newSetsStand(t)
	s.native.start(t)
	key, text := holdKeyText(t)
	reads := &databaseReads{}
	s.begin(t, append(s.onBothSets(), "BROKER_NATS_HOLD_READ=true", "BROKER_NATIVE_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS="+text,
		"BROKER_NATS_HOLD_POOL_SIZE=1", config.NATSLoginDatabaseVariable+"="+reads.relay(t, storetest.DatabaseURL(t), 0))...)
	today, native := s.stops(t, key)
	for _, stop := range []stopOf{today, native} {
		if err := stop.Bootstrap(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	native.moveTo(t, "h-1", natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld)
	s.awaitIn(t, native.url, operatorProgram)

	signIn := func(url string) error {
		conn, err := s.signIn(t, url, stoppablePrograms[0])
		if err == nil {
			conn.Close()
		}
		return err
	}
	stopped := func() float64 {
		return scrapeMetric(t, s.brokers[0].MetricsAddr(t), "broker_nats_callout_decisions_total")[onNewServersLabel+`,kind="service",outcome="refused",reason="held"`]
	}
	testwait.Until(t, "the stop of the new servers to refuse a program while the read of today's stop hangs", func() (string, bool) {
		before, held, ended := stopped(), reads.hold(`"`+today.table+`"`), make(chan error, 1)
		go func() { ended <- signIn(today.url) }()
		testwait.Receive(t, "the read of today's stop to hang", held.process)
		onNew := signIn(native.url)
		meanwhile := len(ended) == 0
		close(held.goOn)
		onToday := testwait.Receive(t, "the end of the sign-in on today's servers", ended)
		counted := stopped() - before
		return fmt.Sprintf("the new servers answered %v, before today's: %t, and counted %v refusals for their stop; today's answered %v", onNew, meanwhile, counted, onToday),
			errors.Is(onNew, nats.ErrAuthorization) && meanwhile && counted >= 1 && onToday == nil
	})
}

func TestTheNewServersNeedNoRowWhileTheirSwitchIsOff(t *testing.T) {
	t.Parallel()
	s := newSetsStand(t)
	s.native.start(t)
	key, text := holdKeyText(t)
	s.begin(t, append(s.onBothSets(), "BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS="+text)...)
	today, native := s.stops(t, key)
	s.awaitIn(t, s.native.url(), operatorProgram)
	today.requireTheOperatorAlone(t, "without a row", "hold_unknown", 1)
	for _, p := range stoppablePrograms {
		s.requireIn(t, native.url, p)
	}
	if unknown := s.scrape(t, "broker_nats_callout_hold_unknown", onNewServersLabel); unknown != 0 {
		t.Errorf("the gauge of an unread stop of the new servers is %v while nothing reads it", unknown)
	}
}
