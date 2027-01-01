//go:build unix

package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Without the cut, as production runs the copies (natsConnectionCut "false" in agent-infra's broker stack), a
// legacy move still ends each token that the legacy account holds under the moved name, and no copy cuts a
// connection of one. Each such connection acts as the session until the hub ends its login, a login's life
// after it signed in. The person's pod tries to sign in from the moment it takes the name, and the hub refuses
// it until the legacy account's list is over, a reserve after that login: the two never act as the session at
// once. The ended token signs in nowhere, and the legacy account's other name and an unrelated login keep
// working.
func TestWithoutTheCutTheMovedLegacyConnectionsActUntilTheirLoginsEndAndThePodComesInAfter(t *testing.T) {
	t.Parallel()
	const (
		movedName     = "01910000-0000-7000-8000-00000000b001"
		besideName    = "01910000-0000-7000-8000-00000000b002"
		unrelatedName = "01910000-0000-7000-8000-00000000b003"
	)
	s := newLegacyMoveStand(t, legacyMoveCopies{build: frozenBuild(), uncut: true})

	beside := s.legacyEnters(t, besideName)
	unrelated := s.login(t, "unrelated", "unrelated-machine").enters(t, unrelatedName)
	movingPod := s.personPod(t, movedName)
	moved, token := s.legacyName(t, movedName)
	legacy := []legacyConn{
		{rightSession: s.enterAt(t, moved, token, s.hubs[0], false), hub: s.hubs[0]},
		{rightSession: s.enterAt(t, moved, token, s.hubs[1], true), hub: s.hubs[1]},
	}
	over := s.listIsOver(t, moved.name)
	for i := range legacy {
		cid, err := legacy[i].conn.GetClientID()
		if err != nil {
			t.Fatal(err)
		}
		legacy[i].cid, legacy[i].mail = cid, s.connMail(t, legacy[i].rightSession)
	}

	t.Log("the person's attested pod takes the name, and from that moment tries to sign in as the session")
	destination := pathSession{pathStand: s.pathStand, name: moved.name, proof: proofKey(t)}
	refusedBefore := s.refusals(t)
	moverToken, _, _ := destination.tokenFor(t, s.brokers[1], personForm(movingPod, moved.name))
	took := time.Now()
	tries := s.triesUntilIn(destination, s.hubs[2].URL(), moverToken, over.Add(otherListIsInWithin))

	t.Log("the take ends the legacy token at every copy and writes down its end, and no copy cuts it")
	s.requireHolder(t, moved.name, movePersonHolder)
	for _, other := range append(slices.Clone(s.brokers), s.apart) {
		s.requireActive(t, other, token, false, "the legacy token of "+moved.name)
	}
	for _, other := range s.unmoving {
		s.requireActive(t, other.brokerProcess, token, false, "the legacy token of "+moved.name+" at the copy "+other.name)
	}
	record := s.recordOf(t, "token", token)
	s.requireEndedUncut(t, record)

	t.Log("each legacy connection sends and gets mail as the session until the hub ends its login")
	var lastEnd time.Time
	for _, c := range legacy {
		closed := c.hub.Closed(t, c.cid)
		ended, lasted := *closed.Stop, closed.Stop.Sub(closed.Start)
		t.Logf("the hub ended the legacy connection at %s %s after it began and %s after the take: %s", c.url,
			lasted.Round(time.Millisecond), ended.Sub(took).Round(time.Millisecond), closed.Reason)
		if life := s.cutStand.login; closed.Reason != "Authentication Expired" || lasted < life-2*time.Second || lasted > life+2*time.Second {
			t.Errorf("the hub ended the legacy connection at %s %s after it began, for %q; want its login of %s to end it, for %q",
				c.url, lasted, closed.Reason, life, "Authentication Expired")
		}
		for what, heard := range c.mail.last() {
			if heard.Before(ended.Add(-2 * time.Second)) {
				t.Errorf("the last mail %s the legacy connection at %s got through %s before the hub ended its login, want mail until then",
					what, c.url, ended.Sub(heard))
			}
		}
		if ended.After(lastEnd) {
			lastEnd = ended
		}
	}

	pod := testwait.Receive(t, "the person's pod to sign in as "+moved.name, tries)
	if pod.err != nil {
		t.Fatal(pod.err)
	}
	t.Cleanup(pod.in.Close)
	t.Logf("the person's pod is in %s after the take, %s after the last legacy login ended and %s after the legacy list was over, after %d refusals",
		pod.at.Sub(took).Round(time.Millisecond), pod.at.Sub(lastEnd).Round(time.Millisecond), pod.at.Sub(over).Round(time.Millisecond), pod.refused)

	t.Log("the hub refused the pod for the legacy list alone, until that list was over after the last legacy login")
	if refused := s.refusalsSince(t, refusedBefore); !maps.Equal(refused, map[string]float64{"path_another_list": float64(pod.refused)}) {
		t.Errorf("the copies refused %v since the take, want the pod's %d refusals path_another_list alone", refused, pod.refused)
	}
	if pod.refused == 0 || !pod.began.After(lastEnd) || pod.at.Before(over) {
		t.Errorf("the pod's try that the hub let in began at %s after %d refusals, the last legacy login ended at %s, and the legacy list was over at %s; want it refused until after both",
			pod.began, pod.refused, lastEnd, over)
	}
	if late := pod.began.Sub(over); late > aRefusedProgramsPause+2*time.Second {
		t.Errorf("the pod's try that the hub let in began %s after the legacy list was over, want within %s", late, aRefusedProgramsPause+2*time.Second)
	}
	if look := s.lookOf(t, moved.name); look != nil {
		t.Errorf("a look %+v was stored for %s, want none without the cut", look, moved.name)
	}

	t.Log("neither legacy connection sends or gets mail once the pod can act as the session")
	for _, c := range legacy {
		for what, heard := range c.mail.last() {
			if !heard.Before(pod.began) {
				t.Errorf("mail %s the legacy connection at %s got through at %s, once the pod's try that the hub let in began at %s", what, c.url, heard, pod.began)
			}
		}
		if err := c.conn.Publish("example.after-the-move", nil); !c.conn.IsClosed() || err == nil {
			t.Errorf("the legacy connection at %s is closed %t and its send ends with %v once the pod is in, want closed and a failed send", c.url, c.conn.IsClosed(), err)
		}
	}

	t.Log("the legacy token signs in at no server on either transport, since it is no longer live, and its end stands uncut")
	refusedBefore = s.refusals(t)
	for _, url := range []string{s.hubs[0].URL(), s.hubs[1].WebSocketURL()} {
		if conn, err := moved.signInAt(url, token); err == nil {
			conn.Close()
			t.Errorf("the hub let the legacy token of %s in at %s after the move", moved.name, url)
		} else if !s.wasRefused(err) {
			t.Errorf("the legacy token's sign-in at %s ended with %v, want the hub's refusal", url, err)
		}
	}
	var notLive map[string]float64
	if !testwait.Holds(5*time.Second, 50*time.Millisecond, func() bool {
		notLive = s.refusalsSince(t, refusedBefore)
		return notLive["token_not_live"] >= 2
	}) {
		t.Errorf("the copies refused the legacy token's two sign-ins %v, want token_not_live both times", notLive)
	}
	s.requireEndedUncut(t, record)

	t.Log("mail flows to and from the person's pod")
	s.requireMail(t, destination, pod.in)

	t.Log("a copy that moves nothing, as a rolled-back stack runs, keeps the name with the person's pod")
	for _, other := range s.unmoving {
		s.requireActive(t, other.brokerProcess, moverToken, true, "the person's pod's token of "+moved.name+" at the copy "+other.name)
		status, answer := newLiveBroker(other.Addr, moved.proof).exchange(t, s.legacyForm(t, moved.name))
		requireHandoverRefusal(t, status, answer)
	}
	s.requireHolder(t, moved.name, movePersonHolder)

	t.Log("the legacy account's other name and an unrelated login keep their tokens and sign in again")
	for _, other := range append(slices.Clone(s.brokers), s.apart) {
		s.requireActive(t, other, beside.token, true, "the legacy token of "+beside.name)
	}
	for _, other := range s.unmoving {
		s.requireActive(t, other.brokerProcess, beside.token, true, "the legacy token of "+beside.name+" at the copy "+other.name)
	}
	if ends := s.endsOf(t, beside.name); ends != 0 {
		t.Errorf("%d ended rights or cuts name a token of %s, which did not move; want none", ends, beside.name)
	}
	for _, kept := range []rightSession{beside, unrelated} {
		s.requireMail(t, kept.pathSession, s.in(t, kept.pathSession, kept.url, kept.token))
	}
}

// legacyConn is a connection of the legacy token under the moved name, the server of the hub that it is on and
// its id there, and the mail that it sends and gets.
type legacyConn struct {
	rightSession
	hub  *testnats.HubProcess
	cid  uint64
	mail *connMail
}

// connMail is mail to and from one connection of a name, sent every 20 ms from its start, and when the last of
// each got through.
type connMail struct{ to, from atomic.Pointer[time.Time] }

func (m *connMail) last() map[string]time.Time {
	return map[string]time.Time{"to": *m.to.Load(), "from": *m.from.Load()}
}

// connMail starts mail to and from the connection at. Each connection of a name gets the mail to the name,
// and all send to one subject, so the mail names the connection it is for or from.
func (s *legacyMoveStand) connMail(t *testing.T, at rightSession) *connMail {
	t.Helper()
	to, from := s.subjectsOf(t, at.pathSession, at.conn)
	m := &connMail{}
	heard := func(last *atomic.Pointer[time.Time]) nats.MsgHandler {
		return func(msg *nats.Msg) {
			if string(msg.Data) == at.url {
				now := time.Now()
				last.Store(&now)
			}
		}
	}
	if _, err := at.conn.Subscribe(to, heard(&m.to)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.outsider.Subscribe(from, heard(&m.from)); err != nil {
		t.Fatal(err)
	}
	for _, conn := range []*nats.Conn{at.conn, s.outsider} {
		if err := conn.FlushTimeout(5 * time.Second); err != nil {
			t.Fatal(err)
		}
	}
	stop := make(chan struct{})
	var sending sync.WaitGroup
	sending.Go(func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				_ = s.outsider.Publish(to, []byte(at.url))
				_ = at.conn.Publish(from, []byte(at.url))
			}
		}
	})
	t.Cleanup(func() {
		close(stop)
		sending.Wait()
	})
	testwait.Until(t, "the first mail to and from "+at.name+" at "+at.url, func() (struct{}, bool) {
		return struct{}{}, m.to.Load() != nil && m.from.Load() != nil
	})
	return m
}

// podTries is how the tries of the person's pod to sign in ended: in, let in at at by the try that began at
// began, after refused refusals; or err.
type podTries struct {
	in        *nats.Conn
	began, at time.Time
	refused   int
	err       error
}

// triesUntilIn has p sign in with token at url as a program does, at once and again a refused program's pause
// after each refusal, until the hub lets it in or until has passed.
func (s *legacyMoveStand) triesUntilIn(p pathSession, url, token string, until time.Time) <-chan podTries {
	ended := make(chan podTries, 1)
	go func() {
		var tries podTries
		for {
			tries.began = time.Now()
			conn, err := p.signInAt(url, token)
			switch {
			case err == nil:
				tries.in, tries.at = conn, time.Now()
			case !s.wasRefused(err):
				tries.err = fmt.Errorf("a sign-in of %s ended with %w, want in or refused", p.name, err)
			case time.Now().After(until):
				tries.err = fmt.Errorf("the hub refused %s %d times, the last at %s", p.name, tries.refused+1, tries.began)
			default:
				tries.refused++
				testwait.Pause(aRefusedProgramsPause)
				continue
			}
			ended <- tries
			return
		}
	}()
	return ended
}

// requireEndedUncut is the end of the token whose request is record without the cut: the move's ended right
// stands, since only a copy that cuts deletes it, and no cut names the token.
func (s *legacyMoveStand) requireEndedUncut(t *testing.T, record string) {
	t.Helper()
	ended := valueOf[int64](t, s.cutStand, `select count(*) from ended_rights where kind = 'token' and record = $1 and cause = 'session_moved'`, record)
	cuts := valueOf[int64](t, s.cutStand, `select count(*) from nats_cuts where record = $1`, record)
	if ended != 1 || cuts != 0 {
		t.Errorf("the token of request %s has %d ended rights of the move and %d cuts, want one and none", record, ended, cuts)
	}
}

var refusalReason = regexp.MustCompile(`reason="([^"]*)"`)

// refusals counts the sign-ins that the copies that answer the hub refused, by reason.
func (s *legacyMoveStand) refusals(t *testing.T) map[string]float64 {
	t.Helper()
	counts := map[string]float64{}
	for _, broker := range s.brokers {
		for labels, n := range scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_decisions_total") {
			if reason := refusalReason.FindStringSubmatch(labels); reason != nil && strings.Contains(labels, `outcome="refused"`) {
				counts[reason[1]] += n
			}
		}
	}
	return counts
}

// refusalsSince counts the refusals since the count before, by reason, and names no reason without one.
func (s *legacyMoveStand) refusalsSince(t *testing.T, before map[string]float64) map[string]float64 {
	t.Helper()
	since := map[string]float64{}
	for reason, n := range s.refusals(t) {
		if n > before[reason] {
			since[reason] = n - before[reason]
		}
	}
	return since
}
