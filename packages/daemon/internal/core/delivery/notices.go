package delivery

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func (st *stepping) noticeReady(ev NoticeReady) {
	st.addNotice(ev.Notice, ev.To, ev.Issue, ev.Cause, ev.Telling)
}

// addNotice owes the notice id to to, unless a notice of that id is owed already. Its wait opens,
// except for a telling notice: the composed step made that one to tell an owner of a wait it holds.
func (st *stepping) addNotice(id, to, issue, cause string, telling bool) {
	if _, ok := st.noticeIndex(id); ok {
		return
	}
	st.s.LastSeq++
	st.s.Notices = append(st.s.Notices, Notice{ID: id, To: to, Issue: issue, Seq: st.s.LastSeq, Phase: NoticeWaiting,
		Telling: telling, Cause: cause})
	if telling {
		return
	}
	st.s.LastEpisode++
	subject := core.DeliveryNoticeSubject(to, id)
	st.emit(Effect{Kind: EffectOpen, Open: core.Open{Kind: KindNotice, Subject: subject, Episode: st.s.LastEpisode, Owner: to,
		WorkLimit: core.NoticeBound}})
	st.owe(Owed{Kind: KindNotice, Subject: subject, Episode: st.s.LastEpisode})
}

func (st *stepping) noticeWithdrawn(ev Withdrawn) {
	ni, ok := st.noticeIndex(ev.ID)
	if !ok {
		return
	}
	n := st.s.Notices[ni]
	st.unneed(n)
	st.endOwed(noticeWait(n), mooting(core.TaskWithdrawn))
	if n.Phase == NoticePublishing {
		st.cancel(n.Attempt.Effect)
	}
	st.s.Notices = without(st.s.Notices, ni)
}

// published applies a publish's result. An attempt a turn showed reached its recipient, whatever the
// executor says, so any result leaves it accepted: only the end of its launch clears the show.
func (st *stepping) published(ev Published) {
	if !st.takePending(ev.Effect) {
		return
	}
	for ni := range st.s.Notices {
		n := &st.s.Notices[ni]
		if n.Attempt.Effect != ev.Effect {
			continue
		}
		n.Attempt.Effect = 0
		if ev.Outcome == PublishAccepted || n.Attempt.Shown {
			n.Phase, n.Attempt.AcceptedAt = NoticeAccepted, st.s.Now
			return
		}
		n.Phase, n.Attempt, n.RetryAt = NoticeWaiting, Attempt{}, st.s.Now+st.l.PublishRetry
		return
	}
}

// noticeShown is the recipient's report that a turn of its launch showed the notice's attempt: it
// records the show, and only the turn_ended of that launch carries the notice (carryShown). It may
// come before the publish's result.
func (st *stepping) noticeShown(ev NoticeShown) {
	si, ok := st.session(ev.Agent)
	if !ok || !st.s.Sessions[si].Up || st.s.Sessions[si].Launch != ev.Launch {
		return
	}
	ni, ok := st.noticeIndex(ev.Notice)
	if !ok {
		return
	}
	n := &st.s.Notices[ni]
	if n.Phase == NoticeWaiting || n.Attempt.N != ev.Attempt || n.Attempt.Recipient != ev.Agent || n.Attempt.Launch != ev.Launch {
		return
	}
	n.Attempt.Shown = true
}

// carryShown carries, in Seq order, each notice whose attempt a turn of agent's launch showed: the
// turn_ended of that launch ends its obligation. A carried notice whose publish is still in flight
// leaves the publish's result to find no notice, so that result only leaves Pending.
func (st *stepping) carryShown(agent string, launch int64) {
	for ni := 0; ni < len(st.s.Notices); {
		n := st.s.Notices[ni]
		if !n.Attempt.Shown || n.Attempt.Recipient != agent || n.Attempt.Launch != launch {
			ni++
			continue
		}
		st.unneed(n)
		carried := NoticeCarried{Notice: n.ID, Agent: agent, Launch: launch}
		if oi := st.owedIndex(KindNotice, core.DeliveryNoticeSubject(n.To, n.ID)); oi >= 0 {
			carried.Subject, carried.Episode = st.s.Owed[oi].Subject, st.s.Owed[oi].Episode
			st.s.Owed = without(st.s.Owed, oi)
		}
		st.emit(Effect{Kind: EffectNoticeCarried, NoticeCarried: carried})
		st.s.Notices = without(st.s.Notices, ni)
	}
}

func noticeWait(n Notice) func(Owed) bool {
	subject := core.DeliveryNoticeSubject(n.To, n.ID)
	return func(o Owed) bool { return o.Kind == KindNotice && o.Subject == subject }
}

// downNotices voids each attempt of a notice to the launch that ended: the notice goes again. A begun
// publish waits for its result, and loses its show, so no late turn_ended of that launch carries it.
func (st *stepping) downNotices(agent string, launch int64) {
	for ni := range st.s.Notices {
		n := &st.s.Notices[ni]
		if n.Attempt.Recipient != agent || n.Attempt.Launch != launch {
			continue
		}
		switch n.Phase {
		case NoticePublishing:
			if st.cancel(n.Attempt.Effect) {
				n.Phase, n.Attempt = NoticeWaiting, Attempt{}
			} else {
				n.Attempt.Shown = false
			}
		case NoticeAccepted:
			n.Phase, n.Attempt = NoticeWaiting, Attempt{}
		}
	}
}

// dispatchNotice takes the next step of the notice at ni: its route, the attempt its recipient no
// longer takes, its publish, or the need of its route's session. It says whether it changed anything.
// An attempt a turn showed is kept through a block or a lost Recipient: that turn's end carries it.
func (st *stepping) dispatchNotice(ni int) bool {
	changed := false
	n := &st.s.Notices[ni]
	if n.Phase == NoticeWaiting {
		if r := st.route(n.To); r != n.Route {
			st.unneed(*n)
			n.Route = r
			changed = true
		}
	}
	r := n.Attempt.Recipient
	keep := n.Attempt.Shown || (!st.blocked(r) && st.recipient(r))
	switch n.Phase {
	case NoticePublishing:
		if keep {
			break
		}
		if pi := st.pendingIndex(n.Attempt.Effect); pi >= 0 && st.s.Pending[pi].Cancel {
			break
		}
		changed = true
		if st.cancel(n.Attempt.Effect) {
			n.Phase, n.Attempt = NoticeWaiting, Attempt{}
		}
	case NoticeAccepted:
		if !keep || st.launchOf(r) != n.Attempt.Launch {
			n.Phase, n.Attempt = NoticeWaiting, Attempt{}
			changed = true
		}
	}
	if n.Phase != NoticeWaiting || n.Route == operator {
		return changed
	}
	for _, m := range st.s.Notices[:ni] {
		if m.Route == n.Route && (m.Phase == NoticeWaiting || m.Phase == NoticePublishing) {
			return changed
		}
	}
	if n.RetryAt != 0 && n.RetryAt > st.s.Now {
		return changed
	}
	if st.reachable(n.Route) {
		n.Attempts++
		n.Attempt = Attempt{N: n.Attempts, Recipient: n.Route, Launch: st.launchOf(n.Route)}
		n.Attempt.Effect = st.emitAwaited(Effect{Kind: EffectPublish, Publish: Publish{Notice: n.ID, Attempt: n.Attempt.N,
			Recipient: n.Route, Launch: n.Attempt.Launch, Telling: n.Telling, Cause: n.Cause}})
		n.Phase = NoticePublishing
		return true
	}
	if st.recipient(n.Route) && !st.needs(n.Route, n.ID) {
		si, _ := st.session(n.Route)
		needs := st.s.Sessions[si].Needs
		i, _ := slices.BinarySearch(needs, n.ID)
		st.s.Sessions[si].Needs = slices.Insert(needs, i, n.ID)
		st.emit(Effect{Kind: EffectNeed, Need: Need{Agent: n.Route, Ref: n.ID}})
		return true
	}
	return changed
}

// operator is the route of a notice for a person, the word the sessions core gives as the owner of
// what no agent owns. A notice routed there is never published or needed, even where an agent has
// that key: it waits for the composed step to take it to a person.
const operator = "operator"

// route is the agent a notice to to goes to: operator for a notice to operator; the controller where
// to is blocked or unknown; else the first of to and its owners that takes notices, else the
// controller.
func (st *stepping) route(to string) string {
	if to == operator {
		return operator
	}
	f, known := st.knownFacts(to)
	if !known || f.Blocked != "" {
		return st.controllerKey()
	}
	for _, c := range append([]string{to}, f.Owners...) {
		if st.recipient(c) {
			return c
		}
	}
	return st.controllerKey()
}

// controllerKey is the project's controller agent; operator where no known session says
// Controller, or where the controller itself is blocked: a blocked controller takes no notice, so
// a notice routed to it would be published and cancelled again in every dispatch round.
func (st *stepping) controllerKey() string {
	for _, sess := range st.s.Sessions {
		if sess.Known && sess.Facts.Controller {
			if sess.Facts.Blocked != "" {
				return operator
			}
			return sess.Agent
		}
	}
	return operator
}

func (st *stepping) knownFacts(agent string) (Facts, bool) {
	si, ok := st.session(agent)
	if !ok || !st.s.Sessions[si].Known {
		return Facts{}, false
	}
	return st.s.Sessions[si].Facts, true
}

func (st *stepping) blocked(agent string) bool {
	f, ok := st.knownFacts(agent)
	return ok && f.Blocked != ""
}

func (st *stepping) recipient(agent string) bool {
	f, ok := st.knownFacts(agent)
	return ok && f.Recipient
}

func (st *stepping) launchOf(agent string) int64 {
	f, _ := st.knownFacts(agent)
	return f.Launch
}

// reachable says whether a publish to agent reaches a session that takes notices now: one the core
// saw come up, on the launch its facts name, ready, and not blocked.
func (st *stepping) reachable(agent string) bool {
	si, ok := st.session(agent)
	if !ok {
		return false
	}
	sess := st.s.Sessions[si]
	return sess.Known && sess.Up && sess.Launch == sess.Facts.Launch && sess.Facts.Ready && sess.Facts.Recipient &&
		sess.Facts.Blocked == ""
}

// needs says whether the sessions core was told that agent's session is needed for the notice id.
func (st *stepping) needs(agent, id string) bool {
	si, ok := st.session(agent)
	if !ok {
		return false
	}
	_, found := slices.BinarySearch(st.s.Sessions[si].Needs, id)
	return found
}

// unneed takes back the need the notice's route was told of, where there is one.
func (st *stepping) unneed(n Notice) {
	if !st.needs(n.Route, n.ID) {
		return
	}
	si, _ := st.session(n.Route)
	needs := st.s.Sessions[si].Needs
	i, _ := slices.BinarySearch(needs, n.ID)
	st.s.Sessions[si].Needs = without(needs, i)
	st.emit(Effect{Kind: EffectNoNeed, Need: Need{Agent: n.Route, Ref: n.ID}})
}

func (st *stepping) noticeIndex(id string) (int, bool) {
	for i, n := range st.s.Notices {
		if n.ID == id {
			return i, true
		}
	}
	return 0, false
}
