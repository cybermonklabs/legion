//go:build unix

package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/config"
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
	label := ""
	if s.series != "" {
		label = s.series + ","
	}
	for _, p := range stoppablePrograms {
		series := refusals(label, p, reason)
		count := func() float64 {
			return scrapeMetric(t, s.brokers[0].MetricsAddr(t), "broker_nats_callout_decisions_total")[series]
		}
		before := count()
		conn, err := s.signIn(t, s.url, p)
		if err == nil {
			conn.Close()
			t.Errorf("%s is let in at %s %s", p, s.url, when)
			continue
		}
		if !errors.Is(err, nats.ErrAuthorization) {
			t.Errorf("%s ends at %s %s with %v, want %v", p, s.url, when, err, nats.ErrAuthorization)
			continue
		}
		testwait.Until(t, "one more refusal under {"+series+"} "+when, func() (float64, bool) { after := count(); return after, after == before+1 })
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
