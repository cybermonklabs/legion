//go:build unix

package main

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type standing struct {
	pathSession
	whose, token, address string
	hub                   *testnats.HubProcess
	conn                  *nats.Conn
}

func (s *signedStand) onBothTransports(t *testing.T, whose string, p pathSession, token string) []standing {
	t.Helper()
	tcp, webSocket := s.hubs[s.placed%len(s.hubs)], s.hubs[(s.placed+1)%len(s.hubs)]
	s.placed++
	at := func(hub *testnats.HubProcess, address string) standing {
		return standing{pathSession: p, whose: whose + " at " + address, token: token, address: address, hub: hub, conn: p.inAt(t, address, token)}
	}
	return []standing{at(tcp, tcp.URL()), at(webSocket, webSocket.WebSocketURL())}
}

func (s *signedStand) machineOf(t *testing.T, who string) personMachine {
	t.Helper()
	return s.personMachine(t, who, &s.asked)
}

func (s *signedStand) onMachine(t *testing.T, m personMachine, whose, session, projects string) []standing {
	t.Helper()
	return s.onBothTransports(t, whose, m.session(session), m.nativeTokenFor(t, session, projects))
}

func (m personMachine) nativeTokenFor(t *testing.T, session, projects string) string {
	t.Helper()
	token, err := m.token(testwait.Context(t), session, projects)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (s *signedStand) staying(t *testing.T, others ...[]standing) map[string]*nats.Conn {
	t.Helper()
	stay := map[string]*nats.Conn{}
	for _, one := range slices.Concat(others...) {
		stay[one.whose] = one.conn
	}
	for i, address := range []string{s.hubs[0].URL(), s.hubs[1].WebSocketURL()} {
		stay[fmt.Sprintf("a platform service, %d", i)] = requireServiceIn(t, address, s.platformToken(t, cutReader), "a platform service")
	}
	return stay
}

func (s *signedStand) requireCut(t *testing.T, lost []standing, number int64, list accesswire.List, cause string) {
	t.Helper()
	changed := time.Now()
	s.source.setList(t, number, list)
	for _, one := range lost {
		requireCutInTime(t, one.conn, changed, one.whose)
	}
	for _, one := range lost {
		s.requireLogged(t, "session/"+one.name, cause, one.hub.Name())
	}
	s.awaitList(t, number)
}

func (s *signedStand) requireRefusedByEachCopy(t *testing.T, one standing, token, reason, when string) {
	t.Helper()
	s.untilEachCopyDecides(t, refusedFor(reason), func() { one.outAt(t, one.address, token, when) })
}

func TestHeldPersonCutsWithoutAnotherTokenRequest(t *testing.T) {
	// Not parallel: it holds the end of connections to ten seconds of the wall clock.
	s := newSignedStand(t)
	open := accesswire.List{Projects: []accesswire.Project{
		{Key: project, State: accesswire.Private, Named: []string{person}}, {Key: "QQ", State: accesswire.Public},
	}}
	s.source.setList(t, 10, open)
	s.startCopies(t, true, true)
	s.awaitList(t, 10)
	own, machine := s.session(t, "ses_held_person"), s.machineOf(t, person)
	lost := slices.Concat(s.onBothTransports(t, "the held person", own, s.nativeToken(t, own)),
		s.onMachine(t, machine, "the machine of the held person", "ses_held_machine", "QQ"))
	stay := s.staying(t, s.onMachine(t, s.machineOf(t, keepsP), "somebody who is not held", "ses_not_held", "QQ"))
	s.awaitCuts(t, "list_reconciled")
	requireStay(t, stay, "before the hold")

	held := open
	held.OnHold = []string{person}
	s.requireCut(t, lost, 11, held, "person_held")
	requireStay(t, stay, "with the held person's")
	renewed := map[string]string{own.name: s.nativeToken(t, own), "ses_held_machine": machine.nativeTokenFor(t, "ses_held_machine", "QQ")}
	for _, one := range lost {
		s.requireRefusedByEachCopy(t, one, one.token, "membership_held", "by its old token while its person is held")
		s.requireRefusedByEachCopy(t, one, renewed[one.name], "membership_held", "by a new token while its person is held")
	}
	s.awaitCuts(t, "person_held")
	requireStay(t, stay, "before the hold's cut was finished")

	s.source.setList(t, 12, open)
	s.awaitList(t, 12)
	for _, one := range lost {
		for _, token := range []string{one.token, renewed[one.name]} {
			s.untilEachCopyDecides(t, admittedSession, func() { one.inAt(t, one.address, token).Close() })
		}
	}
}

func TestOneLostProjectGetsNewAuthority(t *testing.T) {
	// Not parallel: it holds the end of connections to ten seconds of the wall clock.
	const session = "ses_loses_one"
	s := newSignedStand(t)
	s.source.setList(t, 10, accesswire.List{Projects: []accesswire.Project{
		{Key: "PP", State: accesswire.Public}, {Key: "QQ", State: accesswire.Public},
		{Key: "RR", State: accesswire.Private, Named: []string{keepsP, losesP}},
	}})
	s.startCopies(t, true, true)
	s.awaitList(t, 10)
	machine := s.machineOf(t, losesP)
	lost := slices.Concat(s.onMachine(t, machine, "the session that loses PP", session, "PP QQ"),
		s.onMachine(t, machine, "the session whose person RR names no more", "ses_named_no_more", "RR QQ"))
	stay := s.staying(t, s.onMachine(t, s.machineOf(t, keepsP), "somebody named for PP and RR", "ses_named", "PP QQ RR"))
	s.awaitCuts(t, "list_reconciled")
	requireStay(t, stay, "before the loss")

	s.requireCut(t, lost, 11, accesswire.List{Projects: []accesswire.Project{
		{Key: "PP", State: accesswire.Private, Named: []string{keepsP}}, {Key: "QQ", State: accesswire.Public},
		{Key: "RR", State: accesswire.Private, Named: []string{keepsP}},
	}}, "project_lost")
	requireStay(t, stay, "with the sessions that lost PP and RR")
	for _, one := range lost {
		s.requireRefusedByEachCopy(t, one, one.token, "access_lost", "by its old token, which names the project that it lost")
	}

	asksForQAlone := machine.nativeTokenFor(t, session, "QQ")
	if named := s.listOfToken(t, asksForQAlone).Projects; !slices.Equal(named, []string{"QQ"}) {
		t.Fatalf("asks-for-q-alone: a renewed token that asks for QQ alone names %q, want QQ", named)
	}
	back := lost[0]
	conn := testwait.UntilPolling(t, pathAskEvery, "asks-for-q-alone: the session to be let in by a token that asks for QQ alone", func() (*nats.Conn, bool) {
		conn, err := back.signInAt(back.address, asksForQAlone)
		if err != nil && !errors.Is(err, nats.ErrAuthorization) {
			t.Fatal(err)
		}
		return conn, err == nil
	})
	t.Cleanup(conn.Close)
	if held := valueOf[[]string](t, s.cutStand, `select projects from session_lists where session = $1`, session); !slices.Equal(held, []string{"QQ"}) {
		t.Errorf("asks-for-q-alone: the session that asked for QQ alone is let in for %q, want QQ", held)
	}
	mail := s.nativeMail(t, back.pathSession, conn)
	stay["the session that asked for QQ alone"] = conn
	s.awaitCuts(t, "project_lost")
	requireStay(t, stay, "before the loss was finished")
	mail.requireFlows(t, "the session that asked for QQ alone")
}

func TestLimitedMemberLossCutsWithoutPrivateRowChange(t *testing.T) {
	// Not parallel: it holds the end of connections to ten seconds of the wall clock.
	const memberLabel = "envoy-member"
	s := newSignedStand(t)
	full := accesswire.List{Projects: []accesswire.Project{
		{Key: "PP", State: accesswire.Private, Named: []string{becomesLimited, keepsP}}, {Key: "QQ", State: accesswire.Public},
	}}
	s.source.setList(t, 10, full)
	s.startCopies(t, false)
	limited, other := s.machineOf(t, becomesLimited), s.machineOf(t, keepsP)
	unknown := s.onMachine(t, limited, "the limited person, without a stored kind,", "ses_limited_unknown", "QQ")
	otherUnknown := s.onMachine(t, other, "somebody else without a stored kind", "ses_other_unknown", "QQ")
	for _, one := range slices.Concat(unknown, otherUnknown) {
		if label := labelsAt(t, one.hub.MonitorURL(), one.conn)[memberLabel]; label != "" {
			t.Fatalf("%s has the label %q of a kind, want none from an auth process that knows no list", one.whose, label)
		}
	}

	s.startCopies(t, true, true)
	s.awaitList(t, 10)
	known := s.onMachine(t, limited, "the limited person", "ses_limited", "QQ")
	otherKnown := s.onMachine(t, other, "somebody else", "ses_other", "PP QQ")
	stay := s.staying(t, otherUnknown, otherKnown)
	s.awaitCuts(t, "list_reconciled")
	requireStay(t, stay, "before the change")
	for _, one := range slices.Concat(known, unknown) {
		if err := one.conn.FlushTimeout(5 * time.Second); err != nil {
			t.Fatalf("unknown-stays: the connection of %s ended with the first list: %v (%v)", one.whose, err, one.conn.LastError())
		}
	}

	limits := full
	limits.Limited = []string{becomesLimited}
	s.requireCut(t, slices.Concat(known, unknown), 11, limits, "member_limited")
	requireStay(t, stay, "with the limited person's")
	next := s.onMachine(t, limited, "the limited person in a project that names them", "ses_limited_next", "PP")
	fullLabel := labelsAt(t, otherKnown[0].hub.MonitorURL(), otherKnown[0].conn)[memberLabel]
	for _, one := range next {
		stay[one.whose] = one.conn
		if label := labelsAt(t, one.hub.MonitorURL(), one.conn)[memberLabel]; label == "" || label == fullLabel {
			t.Errorf("judged-as-limited: %s has the label %q of a kind, want one that is not a full member's %q", one.whose, label, fullLabel)
		}
	}
	if held := valueOf[string](t, s.cutStand, `select member from session_lists where session = $1`, "ses_limited_next"); held != string(rights.MemberLimited) {
		t.Errorf("judged-as-limited: the next session is held as %q, want %q", held, rights.MemberLimited)
	}
	for _, one := range known {
		s.requireRefusedByEachCopy(t, one, one.token, "access_lost", "in a public project that does not name its limited person")
	}
	s.awaitCuts(t, "member_limited")
	requireStay(t, stay, "before the change was finished")
}
