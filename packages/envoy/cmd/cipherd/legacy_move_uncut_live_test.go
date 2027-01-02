//go:build unix

package main

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
)

// On a stack without the cut (no connection-cut entry in BROKER_NATS_SERVICES, no BROKER_NATS_SERVER_NAMES),
// a legacy move still ends each token that the legacy account holds under the moved name, and no copy cuts a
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
		legacy[i].cid, legacy[i].mail = cid, s.startConnMail(t, legacy[i].rightSession)
	}

	t.Log("the person's attested pod takes the name, and from that moment tries to sign in as the session")
	destination := pathSession{pathStand: s.pathStand, name: moved.name, proof: proofKey(t)}
	refusedBefore := s.refusals(t)
	moverToken, _, problem := destination.tokenFor(t, s.brokers[1], personForm(movingPod, moved.name))
	took := time.Now()
	tries := s.triesUntilIn(destination, s.hubs[2].URL(), moverToken, over.Add(otherListIsInWithin))
	if problem != "another_list" {
		t.Errorf("the person's pod's token of %s names the path problem %q, want another_list: the legacy account's list holds the name", moved.name, problem)
	}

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

	t.Log("while both legacy connections act, the legacy token signs in again at no server and takes the name back at no copy that moves")
	refusedMeanwhile := s.requireNotLive(t, moved, token, s.hubs[2].URL(), s.hubs[2].WebSocketURL())
	status, answer := newLiveBroker(s.brokers[0].Addr, moved.proof).exchange(t, s.legacyForm(t, moved.name))
	requireHandoverRefusal(t, status, answer)
	for _, c := range legacy {
		if c.conn.IsClosed() {
			t.Fatalf("the legacy connection at %s closed before the legacy token was tried again, want it tried while the connection acts", c.url)
		}
	}
	if now := s.listIsOver(t, moved.name); !now.Equal(over) {
		t.Errorf("the legacy list of %s is over at %s once the legacy token was tried again, want %s as before", moved.name, now, over)
	}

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
	refused := s.refusalsSince(t, refusedBefore)
	forTheList, tryAgain := refused[refusedForItsList], refused[refusedToTryAgain]
	delete(refused, refusedForItsList)
	delete(refused, refusedToTryAgain)
	if forTheList == 0 || forTheList+tryAgain != float64(pod.refused) || !maps.Equal(refused, map[string]float64{"token_not_live": refusedMeanwhile}) {
		t.Errorf("the copies refused %v sign-ins %s, %v %s and %v else since the take; want the pod's %d refusals %s, or %s after a slow read, and %v %s for the legacy token",
			forTheList, refusedForItsList, tryAgain, refusedToTryAgain, refused, pod.refused, refusedForItsList, refusedToTryAgain, refusedMeanwhile, "token_not_live")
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

	t.Log("once the pod is in, the legacy token is refused again over TCP at n1 and over WebSocket at n2, and its end stands uncut")
	s.requireNotLive(t, moved, token, s.hubs[0].URL(), s.hubs[1].WebSocketURL())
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

// podTokenLives is how long the tokens live that the copy gives at which the person's pod trades in the test
// below: much less than the pod waits, a login and a reserve after the legacy connection signed in.
const podTokenLives = 8 * time.Second

// On a stack without the cut the pod can wait longer than its token lives. Its program here is the Go client,
// natscred.Session over cipherclient.Client: it trades again by itself, as the client renews each token, and signs
// in once the legacy list is over with a token that is live. A program that keeps its first token is refused from
// that token's end on and never comes in. The legacy account gets the name back at no copy that moves, and its
// token still signs in nowhere.
func TestWithoutTheCutThePodsProgramTradesAgainWhenItWaitsLongerThanItsTokenLives(t *testing.T) {
	t.Parallel()
	const movedName = "01910000-0000-7000-8000-00000000b004"
	s := newLegacyMoveStand(t, legacyMoveCopies{build: frozenBuild(), uncut: true})
	shortLived := s.startWithoutAHub(t, offersNative, startsOnNative, namesPrograms,
		fmt.Sprintf("BROKER_ACCESS_TOKEN_SECONDS=%d", int(podTokenLives.Seconds())))
	movingPod := s.personPod(t, movedName)
	moved, token := s.legacyName(t, movedName)
	legacy := s.enterAt(t, moved, token, s.hubs[0], false)
	cid, err := legacy.conn.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	over := s.listIsOver(t, moved.name)

	t.Log("the first trade of the person's pod's program takes the name, at a copy whose tokens end before the legacy list")
	destination := pathSession{pathStand: s.pathStand, name: moved.name, proof: proofKey(t)}
	client := destination.clientOf(t, "http://"+shortLived.Addr, movingPod)
	refusedBefore := s.refusals(t)
	first, err := client.Token(t.Context())
	took := time.Now()
	if err != nil {
		t.Fatal(err)
	}
	if first.PathProblem != cipherclient.PathAnotherList || !first.Expiry.Before(over.Add(-aRefusedProgramsPause)) {
		t.Fatalf("UNKNOWN: the program's first token of %s names the path problem %q and ends at %s, and the legacy list is over at %s; want another_list and an end before the list's, or this run says nothing of a token that ends while the pod waits",
			moved.name, first.PathProblem, first.Expiry, over)
	}
	s.requireHolder(t, moved.name, movePersonHolder)
	kept := s.triesUntilIn(destination, s.hubs[1].URL(), first.AccessToken, over.Add(aRefusedProgramsPause+2*time.Second))
	program := destination.programAt(t, s.hubs[2].URL(), client, nats.RetryOnFailedConnect(true))
	var in time.Time
	testwait.WithinPolling(t, testwait.Bounded(t, time.Until(over)+otherListIsInWithin, time.Second), 10*time.Millisecond, "the pod's program to sign in as "+moved.name, func() bool {
		in = time.Now()
		return program.IsConnected()
	})
	closed := s.hubs[0].Closed(t, cid)
	t.Logf("the pod's program is in %s after the take, %s after its first token ended, %s after the legacy login ended and %s after the legacy list was over",
		in.Sub(took).Round(time.Millisecond), in.Sub(first.Expiry).Round(time.Millisecond), in.Sub(*closed.Stop).Round(time.Millisecond), in.Sub(over).Round(time.Millisecond))
	if !first.Expiry.Before(in) {
		t.Errorf("the program came in at %s, before its first token ended at %s; want in only after that end", in, first.Expiry)
	}
	if in.Before(over) || !closed.Stop.Before(in) || in.Sub(over) > aRefusedProgramsPause+2*time.Second {
		t.Errorf("the program came in at %s, the legacy login ended at %s for %q, and the legacy list was over at %s; want in after both, within %s of the list's end",
			in, closed.Stop, closed.Reason, over, aRefusedProgramsPause+2*time.Second)
	}

	t.Log("mail flows to and from the pod's program")
	s.nativeMail(t, destination, program).requireFlows(t, moved.name)

	t.Log("the same wait with the first token alone ends refused: the hub refuses that token from its end on")
	control := testwait.Receive(t, "the end of the tries with the program's first token alone", kept)
	if control.in != nil {
		control.in.Close()
		t.Errorf("a program that kept its first token of %s was let in at %s, so this run says nothing of the trade again", moved.name, control.at)
	} else if !control.began.After(over) {
		t.Errorf("the tries with the first token alone ended at %s (%v), before the legacy list was over at %s; want tries past its end", control.began, control.err, over)
	}
	refused := s.refusalsSince(t, refusedBefore)
	lapsed := refused["token_not_live"]
	for _, reason := range []string{refusedForItsList, refusedToTryAgain, "token_not_live"} {
		delete(refused, reason)
	}
	if lapsed == 0 || len(refused) > 0 {
		t.Errorf("the copies refused %v sign-ins token_not_live and %v else since the take; want the first token's tries after its end, and no other refusal than %s or %s",
			lapsed, refused, refusedForItsList, refusedToTryAgain)
	}

	t.Log("the legacy account gets the name back at no copy that moves, and its token signs in nowhere")
	for _, at := range []*brokerProcess{s.brokers[0], shortLived} {
		status, answer := newLiveBroker(at.Addr, moved.proof).exchange(t, s.legacyForm(t, moved.name))
		requireHandoverRefusal(t, status, answer)
	}
	s.requireHolder(t, moved.name, movePersonHolder)
	s.requireNotLive(t, moved, token, s.hubs[0].URL(), s.hubs[1].WebSocketURL())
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

// startConnMail starts mail to and from the connection at. Each connection of a name gets the mail to the
// name, and all send to one subject, so the mail names the connection it is for or from.
func (s *legacyMoveStand) startConnMail(t *testing.T, at rightSession) *connMail {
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

// requireNotLive has p sign in with token at each url, and requires the hub to refuse each sign-in and the
// copies to count each refusal token_not_live. It returns how many they counted.
func (s *legacyMoveStand) requireNotLive(t *testing.T, p pathSession, token string, urls ...string) float64 {
	t.Helper()
	before := s.refusals(t)
	for _, url := range urls {
		if conn, err := p.signInAt(url, token); err == nil {
			conn.Close()
			t.Errorf("the hub let the legacy token of %s in at %s after the move", p.name, url)
		} else if !s.wasRefused(err) {
			t.Errorf("the legacy token's sign-in at %s ended with %v, want the hub's refusal", url, err)
		}
	}
	var since map[string]float64
	if !testwait.Holds(5*time.Second, 50*time.Millisecond, func() bool {
		since = s.refusalsSince(t, before)
		return since["token_not_live"] >= float64(len(urls))
	}) || since["token_not_live"] != float64(len(urls)) {
		t.Errorf("the copies counted the refusals %v since the legacy token of %s was tried at %v, want %d %s", since, p.name, urls, len(urls), "token_not_live")
	}
	return since["token_not_live"]
}

// refusals counts the sign-ins that the copies that answer the hub refused, by reason.
func (s *legacyMoveStand) refusals(t *testing.T) map[string]float64 {
	t.Helper()
	counts := map[string]float64{}
	for _, byReason := range s.decisions(t) {
		for reason, n := range byReason {
			if reason != "" {
				counts[reason] += n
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
