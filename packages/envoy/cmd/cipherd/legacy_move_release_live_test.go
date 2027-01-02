//go:build unix

package main

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const deployedLegacyAccount = "system:serviceaccount:agent-sessions:agent-session"

// A legacy move on one release holds when the copies are upgraded to the next over the same database and
// hub (cmdtest.NextRelease), on a stack without the cut whose legacy account is the one production lists.
// On each release a legacy connection under a name that the person's pod takes there acts until the hub
// ends its login, a login after it signed in, also where the upgrade comes in between, and the legacy token
// signs in nowhere and takes the name back at no copy. The token of the name moved before the upgrade stays ended on the next release, and a token
// of the legacy account from before the upgrade signs in on the next release until its name moves there.
func TestALegacyMoveHoldsAcrossAnUpgradeWithoutTheCut(t *testing.T) {
	t.Parallel()
	const (
		beforeName = "01910000-0000-7000-8000-00000000c001"
		afterName  = "01910000-0000-7000-8000-00000000c002"
	)
	s := newLegacyMoveStand(t, legacyMoveCopies{build: frozenBuild(), uncut: true, account: deployedLegacyAccount})
	next := cmdtest.NextRelease(t, s.binary, frozenBuild(), "cmd/cipherd")
	beforePod, afterPod := s.personPod(t, beforeName), s.personPod(t, afterName)
	before, beforeToken := s.legacyName(t, beforeName)
	after, afterToken := s.legacyName(t, afterName)

	t.Log("before the upgrade, the person's pod takes the first name")
	beforeEnds := s.moveUncut(t, before, beforeToken, beforePod, s.hubs[0])

	t.Logf("the copies are replaced by %s (%s=%q) over the same database and hub", next, cmdtest.NextReleaseVariable, os.Getenv(cmdtest.NextReleaseVariable))
	began := time.Now()
	s.upgrade(t, next)
	upgraded := time.Now()
	t.Logf("the upgrade took %s", upgraded.Sub(began).Round(time.Millisecond))
	s.requireHolder(t, before.name, movePersonHolder)
	s.requireRefused(t, before, beforeToken)

	t.Log("after the upgrade, the legacy token from before signs in under the second name, and the person's pod takes that name")
	afterEnds := s.moveUncut(t, after, afterToken, afterPod, s.hubs[1])

	t.Log("the hub ends each legacy connection a login after it signed in, the first one while the next release serves")
	beforeEnds(t, upgraded)
	afterEnds(t, time.Time{})
	s.requireRefused(t, before, beforeToken)
	s.requireRefused(t, after, afterToken)
}

// moveUncut has the legacy token of p sign in at hub, and the person's pod of podToken take p's name at a copy.
// The token ends at once and signs in nowhere, while the connection acts as the session. The function it
// returns requires the hub to end the connection a login after it signed in, after the take and after served.
func (s *legacyMoveStand) moveUncut(t *testing.T, p pathSession, token, podToken string, hub *testnats.HubProcess) func(t *testing.T, served time.Time) {
	t.Helper()
	legacy := legacyConn{rightSession: s.enterAt(t, p, token, hub, false), hub: hub}
	cid, err := legacy.conn.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	legacy.cid, legacy.mail = cid, s.startConnMail(t, legacy.rightSession)
	destination := pathSession{pathStand: s.pathStand, name: p.name, proof: proofKey(t)}
	destination.tokenFor(t, s.brokers[1], personForm(podToken, p.name))
	took := time.Now()
	s.requireHolder(t, p.name, movePersonHolder)
	s.requireEndedUncut(t, s.recordOf(t, "token", token))
	s.requireRefused(t, p, token)
	if legacy.conn.IsClosed() {
		t.Fatalf("the legacy connection of %s at %s closed before its login ended, want it to act until then on a stack without the cut", p.name, legacy.url)
	}
	return func(t *testing.T, served time.Time) {
		t.Helper()
		closed := hub.Closed(t, cid)
		if closed.Stop.Before(took) || closed.Stop.Before(served) {
			t.Errorf("the hub ended the legacy connection of %s at %s, before the take at %s or before the copies that serve now were up at %s", p.name, closed.Stop, took, served)
		}
		lasted, afterTake := closed.Stop.Sub(closed.Start), closed.Stop.Sub(took)
		t.Logf("the hub ended the legacy connection of %s %s after it signed in and %s after the take: %s",
			p.name, lasted.Round(time.Millisecond), afterTake.Round(time.Millisecond), closed.Reason)
		if life := s.cutStand.login; closed.Reason != "Authentication Expired" || lasted < life-2*time.Second || lasted > life+2*time.Second || afterTake > life+2*time.Second {
			t.Errorf("the hub ended the legacy connection of %s %s after it signed in and %s after the take, for %q; want its login of %s to end it, for %q",
				p.name, lasted, afterTake, closed.Reason, life, "Authentication Expired")
		}
		for what, heard := range legacy.mail.last() {
			if heard.Before(closed.Stop.Add(-2 * time.Second)) {
				t.Errorf("the last mail %s the legacy connection of %s got through %s before the hub ended its login, want mail until then", what, p.name, closed.Stop.Sub(heard))
			}
		}
	}
}

// requireRefused is the end of the legacy token of p after p's name moved: every copy answers it inactive,
// the hub refuses its sign-in over TCP and WebSocket, and a copy that moves refuses it the name.
func (s *legacyMoveStand) requireRefused(t *testing.T, p pathSession, token string) {
	t.Helper()
	for _, other := range append(slices.Clone(s.brokers), s.apart) {
		s.requireActive(t, other, token, false, "the legacy token of "+p.name)
	}
	s.requireNotLive(t, p, token, s.hubs[2].URL(), s.hubs[2].WebSocketURL())
	status, answer := newLiveBroker(s.brokers[0].Addr, p.proof).exchange(t, s.legacyForm(t, p.name))
	requireHandoverRefusal(t, status, answer)
	s.requireHolder(t, p.name, movePersonHolder)
}

// upgrade replaces every copy of the stand with one of binary, over the same database and hub. The copies
// apart that move nothing stand for a rollback, which the upgrade leaves behind.
func (s *legacyMoveStand) upgrade(t *testing.T, binary string) {
	t.Helper()
	stopBroker(t, s.apart)
	for _, other := range s.unmoving {
		stopBroker(t, other.brokerProcess)
	}
	s.unmoving = nil
	s.binary = binary
	s.startCutting(t, []string{offersNative, startsOnNative}, []string{offersNative, startsOnNative})
	s.apart = s.startWithoutAHub(t, offersNative, startsOnNative, namesPrograms)
}
