// packages/envoy/internal/cipher/proxy/follow.go
// What becomes of a call that is already open when another policy generation activates. Every open
// call - one the proxy carries (carriedCall), and a tunnel or a plain-HTTP forward it does not read
// (unreadCall) - is held under the policy it was last decided under. While one is, the proxy asks
// the committed head whether it still admits that policy, and once it does not, decides each of the
// policy's calls again at once. One the new policy refuses, or that is not decided in time, ends.
//
// A call is decided again by the new policy's rules, the grant's own record, the hold of its person
// and whether a release of the grant is still allowed (GrantSource.AirlockCheck): who may have the
// secret, its tier, the approvals, the profile's fingerprint. No value is read for that: the call's
// request has left with the value it has, so a provider that is slow or down neither ends a call nor
// holds up the end of one. A check that is not answered in time leaves the call undecided. What only
// the grant's values say is asked after the decision: whether the store and the minter still give them,
// whether they fill the call's name and slot, and which channels a Limited name may post to. The next
// read of each grant's own watch reads them, at most watchInterval after the commit where no read of its
// values still runs, so a switch adds no read to the one a grant has in each interval but the decision's.
// A refusal ends the grant's calls as it answers. A read that fails ends none, and decides none under the
// new policy; the grant itself is read on the grid meanwhile (watchGrant), so a revoked one ends its calls
// all the same.
//
// The broker promises that a call the new policy refuses is closed 15 seconds after the commit, by any
// of the checks above but the ones that need the grant's values. The time runs from the last answer of
// the head that admitted the old policy, which is before the commit: such a call carries no byte later
// than decideWithin after that answer, and its sockets are closed closeWithin later, 14 seconds in all.
// That rests on no notification and on no beat of the process. It rests on the head:
//
//   - With up to three failed checks in a row the promise holds: the fourth answers at most 14
//     seconds after the last that admitted the policy, and the call is closed at 15.
//   - While the head cannot be read for longer it does not hold. The process cannot know then that a
//     policy passed, and to end every open call at each database failover would break callers for
//     nothing, so the calls go on. The first check to find the head readable again begins within
//     policyCheckInterval of that moment and answers within policyCheckBound. A call whose time is
//     over by then ends there undecided and is closed closeWithin later, so 6 seconds after the head
//     can be read again.
package proxy

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

const (
	// policyCheckInterval is how often the head is asked about each policy an open call is held
	// under: one read of one row, for all of the policy's calls. policyCheckBound is how long one
	// such read may take. What the two leave of decideWithin, 8 seconds, is what the slowest
	// decision has.
	policyCheckInterval = 3 * time.Second
	policyCheckBound    = 2 * time.Second
	// decideWithin is how long after the last answer that admitted a policy each call held under it
	// is decided again or ended.
	decideWithin = 13 * time.Second
	// decideRetry is the pause before a decision's read that failed is made again: a process that is
	// still switching answers policy.ErrPolicyStale, and that alone ends no call.
	decideRetry = 500 * time.Millisecond
	// closeWithin bounds the close of a connection whose command reads nothing (endJoined, and
	// commandSide.stop for every other call on HTTP/1.1).
	closeWithin = time.Second
)

const (
	// policyCheckFailedMessage is logged, at WARN, for the first of a run of failed reads of the head,
	// with the error.
	policyCheckFailedMessage = "airlock proxy: whether the committed head still admits the policy of the open calls could not be read"
	// policyPassedMessage is logged, at INFO, as the open calls of a policy are decided again, with how
	// many are carried and how many are unread, and the moment the last of them ends if undecided.
	policyPassedMessage = "airlock proxy: the policy changed, so its open calls are decided again"
	// unreadEndedMessage is logged, at INFO, for each tunnel or plain-HTTP forward a policy ends, with
	// the fields a dial of it logs (dialFields), the reason, and the process and number of its place
	// among the completion lines (answer.PolicyCompletions.EndFields). A tunnel's completion line is
	// written as the tunnel opens, so this line alone says that a policy ended one.
	unreadEndedMessage = "airlock proxy: a tunnel or plain request the policy no longer carries"
)

// undecidedInTime ends a call that was not decided under the new policy by its deadline.
var undecidedInTime = &cutCall{http.StatusServiceUnavailable, codePolicyStale,
	"the broker's policy changed while this call was open, and the broker could not decide it under the new one in time; make the call again"}

// carriedPolicy is one policy that open calls are held under. Its fields are read and written under
// carriedCalls.mu, but for decided and key, which never change, and failing, which its goroutine
// alone uses.
type carriedPolicy struct {
	decided requests.AirlockPolicy
	key     policyKey
	calls   map[*carriedCall]struct{}
	unread  map[*unreadCall]struct{}
	answers map[*grantWatch]*connectionAnswer

	// confirmed is a moment the head is known to have admitted the policy at or after: the start of
	// the last read that said so, or of the read the first call was decided by.
	confirmed time.Time
	// timer is armed at due, the next moment of the policy's grid of checks.
	timer clock.Timer
	due   time.Time
	// stop ends the policy's goroutine and its reads, once no call is held under it.
	stop    context.CancelFunc
	failing bool
}

// policyKey is what the committed head admits a policy by.
type policyKey struct {
	generation          int64
	file, configuration string
}

func policyKeyOf(decided requests.AirlockPolicy) policyKey {
	return policyKey{decided.Head.ProfileGeneration, decided.Head.ProfileFileDigest, decided.Head.ConfigurationDigest}
}

// unreadCall is a tunnel or a plain-HTTP forward: a call the proxy carries unread because no name of
// its session bound its host. What a policy can change of it is that, and nothing else: it carries
// no value, and it outlives its grant.
type unreadCall struct {
	grant       requests.AirlockConnection
	placeholder string
	// rec is the answer the call is carried in, nil for none, which notes why a policy ended it. A
	// tunnel's is its CONNECT's, whose completion line is written as the tunnel opens.
	rec *answerWriter
	// host and port are what the call was decided by (sessionBinds).
	host string
	port uint16
	// bound ends the call under a policy that binds its host, and end is how it is ended.
	bound *cutCall
	end   func(*cutCall)

	policy *carriedPolicy
	// over is set once the call was ended or has returned.
	over bool
	why  *cutCall
}

// followLocked is the entry of the policy decided, made with its goroutine where no open call is held
// under it. confirmed is a moment the head is known to have admitted it at or after.
func (s *Server) followLocked(confirmed time.Time, decided requests.AirlockPolicy) *carriedPolicy {
	w := s.carried
	key := policyKeyOf(decided)
	if p, followed := w.policies[key]; followed {
		return p
	}
	ctx, stop := context.WithCancel(context.Background())
	p := &carriedPolicy{
		decided:   decided,
		key:       key,
		calls:     map[*carriedCall]struct{}{},
		unread:    map[*unreadCall]struct{}{},
		confirmed: confirmed,
		due:       confirmed.Add(policyCheckInterval),
		stop:      stop,
	}
	p.timer = s.clock.NewTimerAt(p.due)
	w.policies[key] = p
	go s.followPolicy(ctx, p)
	return p
}

// unfollowLocked takes p out once no call is held under it.
func (w *carriedCalls) unfollowLocked(p *carriedPolicy) {
	if len(p.calls)+len(p.unread) > 0 {
		return
	}
	p.timer.Stop()
	p.stop()
	if w.policies[p.key] == p {
		delete(w.policies, p.key)
	}
}

// holdCallLocked holds call under the policy of a reading that decided it. A reading of the policy
// the call is held under already moves nothing: where the head has moved past that one, the reading
// began before the move. A call whose request still waits for its connection moves as any other: its last
// check came before the activation (beforeSend).
func (s *Server) holdCallLocked(call *carriedCall, reading *connectionAnswer) {
	if call.why != nil || call.left || reading.grant.Policy.Head.ProfileGeneration < call.policy.key.generation || policyKeyOf(reading.grant.Policy) == call.policy.key {
		return
	}
	held := call.policy
	call.policy = s.followLocked(reading.start, reading.grant.Policy)
	call.policy.calls[call] = struct{}{}
	delete(held.calls, call)
	s.carried.unfollowLocked(held)
}

// watchUnread holds an unread call under the policy it was decided under, from now until the function
// it answers is called. confirmed is a moment before the head last admitted that policy.
func (s *Server) watchUnread(confirmed time.Time, call *carriedCall, u *unreadCall) (leave func()) {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	u.policy = s.followLocked(confirmed, u.grant.Policy)
	u.policy.unread[u] = struct{}{}
	call.unread = u
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.leaveUnreadLocked(u)
	}
}

func (w *carriedCalls) leaveUnreadLocked(u *unreadCall) {
	u.over = true
	delete(u.policy.unread, u)
	w.unfollowLocked(u.policy)
}

// holdUnread is holdCallLocked for an unread call, which decided leaves as it is; at is a moment
// before the read that answered decided.
func (s *Server) holdUnread(u *unreadCall, at time.Time, decided requests.AirlockPolicy) {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if u.over || policyKeyOf(decided) == u.policy.key {
		return
	}
	held := u.policy
	u.policy = s.followLocked(at, decided)
	u.policy.unread[u] = struct{}{}
	delete(held.unread, u)
	w.unfollowLocked(held)
}

// followPolicy is the goroutine of one policy's entry, until no call is held under it: it asks the
// head about the policy at each moment of its grid, and has the policy's calls decided again once the
// head has moved past it, at once where the process learns of that by another way (Passed).
func (s *Server) followPolicy(ctx context.Context, p *carriedPolicy) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.decided.Passed:
		case <-p.timer.C():
			if !s.policyPassed(ctx, p) {
				continue
			}
		}
		s.decideAgain(ctx, p)
		return
	}
}

// policyPassed asks the committed head about p once, and arms its next check where the head still
// admits it or could not be read. A failed read says nothing of the policy, so confirmed stays where
// it was.
func (s *Server) policyPassed(ctx context.Context, p *carriedPolicy) bool {
	began := s.clock.Now()
	check, endCheck := s.clock.WithTimeout(ctx, policyCheckBound)
	holds, err := s.grants.HoldsPolicy(check, p.decided)
	endCheck()
	if err == nil && !holds {
		return true
	}
	if ctx.Err() == nil && err != nil && !p.failing {
		s.log.Warn(policyCheckFailedMessage, "generation", p.key.generation, "error", err)
	}
	p.failing = err != nil
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	if err == nil {
		p.confirmed = began
	}
	p.due = nextWatch(p.due, now, policyCheckInterval)
	p.timer.ResetAt(p.due)
	return false
}

// decideAgain has every call held under p decided under the policy the head moved to, all at once,
// and ends the ones that are still p's when p's time is over. A call decided leaves p for the policy
// it was decided under (holdCallLocked), and the last one's leaving ends ctx.
func (s *Server) decideAgain(ctx context.Context, p *carriedPolicy) {
	w := s.carried
	w.mu.Lock()
	// A call decided under this policy from here on has an entry of its own, with a time of its own.
	if w.policies[p.key] == p {
		delete(w.policies, p.key)
	}
	by := p.confirmed.Add(decideWithin)
	grants := map[*grantWatch]struct{}{}
	for call := range p.calls {
		grants[call.presented], grants[call.handled] = struct{}{}, struct{}{}
	}
	calls, unread := len(p.calls), slices.Collect(maps.Keys(p.unread))
	w.mu.Unlock()
	s.log.Info(policyPassedMessage, "generation", p.key.generation, "calls", calls, "unread", len(unread), "by", by.UTC().Format(time.RFC3339Nano))

	deciding, end := s.clock.WithDeadline(ctx, by)
	defer end()
	for g := range grants {
		go s.decideGrantAgain(deciding, p, g)
	}
	if len(unread) > 0 {
		go s.decideUnreadAgain(deciding, unread)
	}
	<-deciding.Done()

	// The calls that are still p's are marked as ended under the lock a decision moves a call under
	// (holdCallLocked, holdUnread), so none is ended that was decided by then.
	var lateUnread []*unreadCall
	w.mu.Lock()
	for call := range p.calls {
		s.cutLocked(call.handled, call, undecidedInTime)
	}
	for u := range p.unread {
		if s.endUnreadLocked(u, undecidedInTime) {
			lateUnread = append(lateUnread, u)
		}
	}
	w.mu.Unlock()
	for _, u := range lateUnread {
		s.closeUnread(u, undecidedInTime)
	}
}

// decideGrantAgain checks one grant under the activated policy without reading a secret.
func (s *Server) decideGrantAgain(ctx context.Context, p *carriedPolicy, g *grantWatch) {
	w := s.carried
	for ctx.Err() == nil {
		w.mu.Lock()
		needed, releases := false, false
		for call := range p.calls {
			if call.why == nil && (call.presented == g || call.handled == g) {
				needed = true
				releases = releases || call.handled == g && call.info.takesValue()
			}
		}
		w.mu.Unlock()
		if !needed {
			return
		}
		read := w.begin(s.clock.Now())
		grant, refused := s.readGrant(ctx, g, read, nil)
		if refused == nil || pausedRead(grant, refused.err) {
			s.checkSwitchedGrant(ctx, p, g, read, grant, releases)
		}
		if s.clock.Sleep(ctx, decideRetry) != nil {
			return
		}
	}
}

func (s *Server) checkSwitchedGrant(ctx context.Context, p *carriedPolicy, g *grantWatch, read reading, grant requests.AirlockConnection, releases bool) {
	served, holdCut := s.carryHold(ctx, heldAs(grant))
	if holdCut != nil {
		s.refuseHold(g, read, policyKeyOf(grant.Policy), p, holdCut)
		return
	}
	if releases {
		version, err := s.grants.AirlockCheck(ctx, grant.GrantID)
		if err != nil {
			status, code, why := s.grantRefusal(ctx, "release", err)
			refused := &readRefusal{reading: read, err: err, cut: cutCall{status, code, why}}
			if grantOver(err) {
				s.endGrantCalls(g, nil, refused)
			} else if refused.cut.endsCalls() {
				s.refuseCarriers(g, read, &refused.cut)
			}
			return
		}
		if version != grant.Policy.ValuesVersion {
			return
		}
	}
	if !served {
		return
	}
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if g.closed || ctx.Err() != nil {
		return
	}
	if p.answers == nil {
		p.answers = make(map[*grantWatch]*connectionAnswer)
	}
	p.answers[g] = &connectionAnswer{reading: read, grant: grant}
	for call := range p.calls {
		presented, handled := p.answers[call.presented], p.answers[call.handled]
		if call.why != nil || call.info.decided.operation == nil || presented == nil || handled == nil ||
			presented.began <= call.joined || handled.began <= call.joined {
			continue
		}
		key := policyKeyOf(handled.grant.Policy)
		if key == p.key || key != policyKeyOf(presented.grant.Policy) {
			continue
		}
		name, held := handled.grant.Names[call.chosen.name]
		why := carriedNameRefusal(call, name, held, true)
		if why == nil {
			why = call.info.decided.refusedUnder(handled.grant.Policy.Rules)
		}
		if why != nil {
			s.cutLocked(call.handled, call, why)
			continue
		}
		if presented.began < handled.began {
			handled = presented
		}
		s.holdCallLocked(call, handled)
	}
}

// decideUnreadAgain decides unread calls under the policy at the head. One whose host no name of that
// policy binds goes on with nothing more read, which is nearly every tunnel at every switch.
func (s *Server) decideUnreadAgain(ctx context.Context, unread []*unreadCall) {
	at := s.clock.Now()
	head, err := s.grants.HeadPolicy(ctx)
	for err != nil {
		if s.clock.Sleep(ctx, decideRetry) != nil {
			return
		}
		at = s.clock.Now()
		head, err = s.grants.HeadPolicy(ctx)
	}
	for _, u := range unread {
		if len(boundEntries(head.Rules, u.host, u.port)) == 0 {
			s.holdUnread(u, at, head)
			continue
		}
		go s.decideBoundUnread(ctx, u)
	}
}

// decideBoundUnread decides one unread call to a host the new policy binds for some name, as its
// CONNECT or its request would be decided now: it ends where a name of its session binds the host,
// and where its grant opens no connection any more, since nothing then says the session's names
// leave the host alone.
func (s *Server) decideBoundUnread(ctx context.Context, u *unreadCall) {
	for {
		at := s.clock.Now()
		grant, _, err := s.readConnection(ctx, u.placeholder)
		bound := false
		if err == nil {
			bound, err = s.sessionBinds(ctx, grant.Policy.Rules, grant, u.host, u.port)
		}
		switch {
		case err == nil && bound:
			s.endUnread(u, u.bound)
			return
		case err == nil:
			s.holdUnread(u, at, grant.Policy)
			return
		}
		if status, code, why := s.grantRefusal(ctx, "connection", err); (cutCall{status, code, why}).endsCalls() {
			s.endUnread(u, &cutCall{status, code, why})
			return
		}
		if s.clock.Sleep(ctx, decideRetry) != nil {
			return
		}
	}
}

// endUnread ends u with why, once.
func (s *Server) endUnread(u *unreadCall, why *cutCall) {
	w := s.carried
	w.mu.Lock()
	ends := s.endUnreadLocked(u, why)
	w.mu.Unlock()
	if ends {
		s.closeUnread(u, why)
	}
}

// endUnreadLocked is cutLocked for an unread call. The line of the end is counted among
// the answers still under way from here on, while u is in its policy's entry, so the drain, which
// takes u out of that entry, waits for the line (endOpen).
func (s *Server) endUnreadLocked(u *unreadCall, why *cutCall) bool {
	if u.over {
		return false
	}
	u.over = true
	u.why = why
	u.rec.endedBy(why.code)
	s.answering.begin()
	return true
}

// closeUnread logs why u, which endUnreadLocked has just marked, ends, and closes it.
func (s *Server) closeUnread(u *unreadCall, why *cutCall) {
	go func() {
		fields := append(dialFields(u.grant, u.host, "", ""), "code", why.code, "reason", why.why)
		s.log.Info(unreadEndedMessage, append(answer.ClipFields(fields), s.completions.EndFields()...)...)
		s.answering.end()
		u.end(why)
	}()
}
