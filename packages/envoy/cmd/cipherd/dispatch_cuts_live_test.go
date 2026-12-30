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
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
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

type fleetBoxes struct {
	*signedStand
	google *oidctest.Issuer
	key    *oidctest.Key
}

func (s *signedStand) withFleet(t *testing.T) fleetBoxes {
	t.Helper()
	google := oidctest.New(t)
	s.env = append(s.env, "BROKER_GOOGLE_OIDC_ISSUER="+google.URL(), "BROKER_GOOGLE_OIDC_AUDIENCE="+machineAudience,
		"BROKER_VM_SERVICES="+poolFleetService+"="+poolFleetAccount)
	return fleetBoxes{s, google, google.PublishKey(t, "google-key")}
}

func (f fleetBoxes) ofNobody(t *testing.T, session string) pathSession {
	t.Helper()
	return pathSession{pathStand: f.pathStand, name: session, proof: proofKey(t)}
}

func (f fleetBoxes) enrolledBy(t *testing.T, launcher personMachine, session string) pathSession {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&launcher.proof.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	credential := valueOf[string](t, f.cutStand, `select id::text from launcher_credentials where key_thumbprint = $1`, thumbprint)
	addr := f.brokers[0].Addr
	enrolled := carryRig{t: t, addr: addr, base: "http://" + addr}.enrol(launcher.proof, credential, "session-"+session, session)
	return pathSession{pathStand: f.pathStand, name: session, proof: enrolled.key}
}

func (f fleetBoxes) tokenOf(t *testing.T, box pathSession) string {
	t.Helper()
	form := with(machineForm(mintMachineToken(t, f.google, f.key, poolFleetAccount, machineAudience, true, "", ""), box.name), oauthwire.FormPaths, "legacy native")
	form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	token, path, problem := box.tokenFor(t, f.brokers[0], form)
	if path != "native" || problem != "" {
		t.Fatalf("a token of the fleet's machine for %s names the path %q and the problem %q, want native and none", box.name, path, problem)
	}
	return token
}

func (f fleetBoxes) requireNamesNoPerson(t *testing.T, boxes []standing) {
	t.Helper()
	for _, one := range boxes {
		if labels := labelsAt(t, one.hub.MonitorURL(), one.conn); labels["envoy-service"] == "" || labels["envoy-person"] != "" {
			t.Fatalf("%s has the labels %v, want one of its service and none of a person", one.whose, labels)
		}
	}
}

func TestHeldPersonCutsWithoutAnotherTokenRequest(t *testing.T) {
	// Not parallel: it holds the end of connections to ten seconds of the wall clock.
	s := newSignedStand(t)
	fleet := s.withFleet(t)
	open := accesswire.List{Projects: []accesswire.Project{
		{Key: project, State: accesswire.Private, Named: []string{person}}, {Key: "QQ", State: accesswire.Public},
	}}
	s.source.setList(t, 10, open)
	s.startCopies(t, true, true)
	s.awaitList(t, 10)
	own, machine := s.session(t, "ses_held_person"), s.machineOf(t, person)
	named, nobodys := fleet.enrolledBy(t, machine, "ses_held_name"), fleet.ofNobody(t, "ses_name_of_nobody")
	underTheirName := s.onBothTransports(t, "a fleet's machine under the held person's session name", named, fleet.tokenOf(t, named))
	underNobodys := s.onBothTransports(t, "a fleet's machine under a name of nobody", nobodys, fleet.tokenOf(t, nobodys))
	fleet.requireNamesNoPerson(t, slices.Concat(underTheirName, underNobodys))
	lost := slices.Concat(s.onBothTransports(t, "the held person", own, s.nativeToken(t, own)),
		s.onMachine(t, machine, "the machine of the held person", "ses_held_machine", "QQ"), underTheirName)
	stay := s.staying(t, s.onMachine(t, s.machineOf(t, keepsP), "somebody who is not held", "ses_not_held", "QQ"), underNobodys)
	s.awaitCuts(t, "list_reconciled")
	requireStay(t, stay, "before the hold")

	held := open
	held.OnHold = []string{person}
	s.requireCut(t, lost, 11, held, "person_held")
	requireStay(t, stay, "with the held person's")
	renewed := map[string]string{own.name: s.nativeToken(t, own), "ses_held_machine": machine.nativeTokenFor(t, "ses_held_machine", "QQ"), named.name: fleet.tokenOf(t, named)}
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
		{Key: "RR", State: accesswire.Private, Named: []string{keepsP, losesP}}, {Key: "SS", State: accesswire.Public, Revision: 8},
	}})
	s.startCopies(t, true, true)
	s.awaitList(t, 10)
	machine := s.machineOf(t, losesP)
	lost := slices.Concat(s.onMachine(t, machine, "the session that loses PP", session, "PP QQ"),
		s.onMachine(t, machine, "the session whose person RR names no more", "ses_named_no_more", "RR QQ"),
		s.onMachine(t, machine, "the session that loses SS, private by an older revision in a restored Dispatch,", "ses_older_revision", "SS QQ"))
	stay := s.staying(t, s.onMachine(t, s.machineOf(t, keepsP), "somebody named for PP, RR and SS", "ses_named", "PP QQ RR SS"))
	s.awaitCuts(t, "list_reconciled")
	requireStay(t, stay, "before the loss")

	s.requireCut(t, lost, 11, accesswire.List{Projects: []accesswire.Project{
		{Key: "PP", State: accesswire.Private, Named: []string{keepsP}}, {Key: "QQ", State: accesswire.Public},
		{Key: "RR", State: accesswire.Private, Named: []string{keepsP}}, {Key: "SS", State: accesswire.Private, Revision: 5, Named: []string{keepsP}},
	}}, "project_lost")
	requireStay(t, stay, "with the sessions that lost PP, RR and SS")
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
