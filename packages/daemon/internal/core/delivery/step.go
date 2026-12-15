package delivery

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// Step applies one event to the delivery state: the rules of the package documentation, in order.
func Step(l Limits, s State, e Event) (State, []Effect) {
	st := &stepping{l: l, s: cloneState(s)}
	st.s.Now = max(st.s.Now, e.At)
	st.expire()
	st.apply(e)
	st.dispatch()
	st.tellWork()
	st.updateAlarm()
	return st.s, st.effects
}

// stepping is one step under way: the state it writes and the effects it has emitted, each with the
// id it minted from the state.
type stepping struct {
	l       Limits
	s       State
	effects []Effect
}

func (st *stepping) emit(e Effect) core.EffectID {
	st.s.LastEffect++
	e.ID = st.s.LastEffect
	st.effects = append(st.effects, e)
	return e.ID
}

// emitAwaited emits e, whose result comes back as an event naming it, and keeps it in Pending.
func (st *stepping) emitAwaited(e Effect) core.EffectID {
	id := st.emit(e)
	st.s.Pending = append(st.s.Pending, Pending{ID: id, Kind: e.Kind})
	return id
}

// takePending removes the effect id from Pending and says whether it was there.
func (st *stepping) takePending(id core.EffectID) bool {
	for i, p := range st.s.Pending {
		if p.ID == id {
			st.s.Pending = without(st.s.Pending, i)
			return true
		}
	}
	return false
}

// cancel ends the core's want of effect id. One its executor has not begun leaves Pending, and the
// caller undoes it now; a begun one is marked, and its result is applied when it comes. It says
// whether the effect settled here.
func (st *stepping) cancel(id core.EffectID) bool {
	for i, p := range st.s.Pending {
		if p.ID != id {
			continue
		}
		if p.Begun {
			st.s.Pending[i].Cancel = true
			return false
		}
		st.s.Pending = without(st.s.Pending, i)
		return true
	}
	return true
}

func (st *stepping) pendingIndex(id core.EffectID) int {
	for i, p := range st.s.Pending {
		if p.ID == id {
			return i
		}
	}
	return -1
}

func (st *stepping) begin(id core.EffectID) {
	for i, p := range st.s.Pending {
		if p.ID == id {
			st.s.Pending[i].Begun = true
			return
		}
	}
}

func (st *stepping) apply(e Event) {
	switch e.Kind {
	case EventTaskReady:
		st.taskReady(e.TaskReady)
	case EventTaskWithdrawn:
		st.taskWithdrawn(e.Withdrawn)
	case EventNoticeReady:
		st.noticeReady(e.NoticeReady)
	case EventNoticeWithdrawn:
		st.noticeWithdrawn(e.Withdrawn)
	case EventCompactAsked:
		st.compactAsked(e.CompactAsked)
	case EventBegin:
		st.begin(e.Effect)
	case EventWorkPoint:
		st.workPoint(e.WorkPoint)
	case EventConnected:
		st.connected(e.Connected)
	case EventTurnStarted:
		st.turnStarted(e.Turn)
	case EventTurnEnded:
		st.turnEnded(e.Turn)
	case EventStepSeen:
		st.stepSeen(e.Turn)
	case EventActivityReported:
		st.activityReported(e.Background)
	case EventPromptResult:
		st.promptResult(e.PromptResult)
	case EventLateRefusal:
		st.lateRefusal(e.LateRefusal)
	case EventTurnOutcome:
		st.turnOutcome(e.TurnOutcome)
	case EventNoticeShown:
		st.noticeShown(e.NoticeShown)
	case EventRendered:
		st.rendered(e.Rendered)
	case EventPrepared:
		st.prepared(e.Prepared)
	case EventPromptAnswer:
		st.promptAnswer(e.PromptAnswer)
	case EventAgentState:
		st.agentState(e.AgentState)
	case EventPublished:
		st.published(e.Published)
	case EventCompactEnded:
		st.compactEnded(e.Effect, e.CompactOK)
	case EventUp:
		st.up(e.Up)
	case EventDown:
		st.down(e.Down)
	case EventFacts:
		st.facts(e.Facts)
	case EventRestart:
		st.restart()
	}
}

// due is one deadline of the state that has come, with its order in the expiry table and its row's
// key: a task by (agent, seq), a session by agent with seq 0.
type due struct {
	at    core.Time
	order int64
	agent string
	seq   int64
}

// The orders of the expiry table.
const (
	expireNoTurn         = 6
	expireNoResult       = 7
	expireDoubt          = 8
	expireStall          = 10
	expireControllerTurn = 11
)

func isDue(d, now core.Time) bool {
	return d != 0 && now >= d
}

// expire handles each deadline that has come, in ascending (time, order, key), each handler
// reading its row again.
func (st *stepping) expire() {
	var dues []due
	for _, u := range st.s.Tasks {
		for _, order := range []int64{expireNoTurn, expireNoResult, expireDoubt} {
			if d := (due{u.Deadline, order, u.Agent, u.Seq}); st.expiring(d) {
				dues = append(dues, d)
			}
		}
	}
	for _, sess := range st.s.Sessions {
		for _, order := range []int64{expireStall, expireControllerTurn} {
			if d := (due{st.sessionDeadline(sess, order), order, sess.Agent, 0}); st.expiring(d) {
				dues = append(dues, d)
			}
		}
	}
	slices.SortFunc(dues, func(a, b due) int {
		return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.order, b.order), cmp.Compare(a.agent, b.agent), cmp.Compare(a.seq, b.seq))
	})
	for _, d := range dues {
		if !st.expiring(d) {
			continue
		}
		switch d.order {
		case expireStall, expireControllerTurn:
			si, _ := st.session(d.agent)
			sess := &st.s.Sessions[si]
			reason := "its turn showed no step"
			if d.order == expireStall {
				sess.LastStep = st.s.Now
			} else {
				reason = "its turn stayed open past its bound"
				sess.TurnAt = st.s.Now
			}
			st.emit(Effect{Kind: EffectReplace, Replace: ReplaceAsked{Agent: sess.Agent, Launch: sess.Launch, When: "now", Reason: reason}})
			continue
		}
		ti, _ := st.taskOf(d.agent, d.seq)
		u := &st.s.Tasks[ti]
		switch d.order {
		case expireNoTurn:
			u.Phase = TaskQueued
			if !st.dropWithdrawn(ti) {
				st.chargePrompt(u.Agent)
			}
		case expireNoResult:
			// The worker's turn ended with the task still owed: it is owed again (R7), so the
			// deliver obligation opens, as a session's down opens it (requeued).
			u.Phase = TaskQueued
			if !st.dropWithdrawn(ti) {
				st.requeued(ti)
			}
		case expireDoubt:
			u.Doubt, u.Phase = false, TaskQueued
			if !st.dropWithdrawn(ti) {
				st.requeued(ti)
			}
		}
	}
}

// sessionDeadline is the session's deadline of order: the stall bound from its last step, or the
// controller's turn bound from its turn's start; 0 where the bound is off.
func (st *stepping) sessionDeadline(sess Session, order int64) core.Time {
	if order == expireStall {
		if b := stallBound(st.l, sess.Facts.Role); b > 0 {
			return sess.LastStep + b
		}
		return 0
	}
	if sess.Facts.Controller && st.l.ControllerTurnBound > 0 {
		return sess.TurnAt + st.l.ControllerTurnBound
	}
	return 0
}

// expiring says whether d's row still has d's deadline due and meets its order's condition.
func (st *stepping) expiring(d due) bool {
	if d.order == expireStall || d.order == expireControllerTurn {
		si, ok := st.session(d.agent)
		if !ok {
			return false
		}
		sess := st.s.Sessions[si]
		if at := st.sessionDeadline(sess, d.order); at != d.at || !isDue(at, st.s.Now) || sess.Activity != ActivityTurn {
			return false
		}
		return d.order == expireControllerTurn || !sess.Facts.Frozen
	}
	ti, ok := st.taskOf(d.agent, d.seq)
	if !ok {
		return false
	}
	u := st.s.Tasks[ti]
	if u.Deadline != d.at || !isDue(u.Deadline, st.s.Now) {
		return false
	}
	switch d.order {
	case expireNoTurn:
		return u.Phase == TaskAccepted && !u.Doubt
	case expireNoResult:
		si, _ := st.session(u.Agent)
		return u.Phase == TaskRunning && !u.Doubt && st.s.Sessions[si].Activity != ActivityTurn
	case expireDoubt:
		return u.Doubt
	}
	return false
}

// dispatch runs the sends to their fixpoint: rounds, each over every session, until a round
// changes nothing, at most a bound that the moves a round can make never reach.
func (st *stepping) dispatch() {
	rounds := 3*len(st.s.Sessions) + 3*len(st.s.Notices) + 2
	for range rounds {
		changed := false
		for i := range st.s.Sessions {
			if st.ask(i) {
				changed = true
			}
			if st.relaunchRecord(i) {
				changed = true
			}
			if st.send(i) {
				changed = true
			}
		}
		for i := range st.s.Notices {
			if st.dispatchNotice(i) {
				changed = true
			}
		}
		if !changed {
			return
		}
	}
}

// ask asks a ready session the core lost track of whether it is in a turn.
func (st *stepping) ask(si int) bool {
	sess := &st.s.Sessions[si]
	if !sess.Up || sess.Activity != ActivityUnknown || sess.Asked != 0 || !sess.Facts.Ready {
		return false
	}
	sess.Asked = st.emitAwaited(Effect{Kind: EffectAskState, AskState: AgentLaunch{Agent: sess.Agent, Launch: sess.Launch}})
	return true
}

// send takes the next step of the session's lowest queued task, when the session may be sent to.
func (st *stepping) send(si int) bool {
	sess := st.s.Sessions[si]
	if !sess.Facts.Sendable || !sess.Up || sess.Launch != sess.Facts.Launch || sess.Activity != ActivityIdle {
		return false
	}
	ui := -1
	for i, u := range st.s.Tasks {
		if u.Agent != sess.Agent {
			continue
		}
		if u.Phase != TaskQueued {
			return false
		}
		if ui < 0 && u.Withdrawn == "" && (u.SendAt == 0 || u.SendAt <= st.s.Now) {
			ui = i
		}
	}
	if ui < 0 {
		return false
	}
	u := &st.s.Tasks[ui]
	if u.Inv.ID == 0 {
		u.Inv = Invocation{ID: u.Sends + 1, LastSend: u.Sends, Launch: sess.Launch}
	}
	switch {
	case !u.Inv.Rendered:
		u.Effect = st.emitAwaited(Effect{Kind: EffectRender, Render: TaskInvocation{Agent: u.Agent, Task: u.ID, Invocation: u.Inv.ID}})
		u.Phase = TaskRendering
	case (u.Assignment.StartAt || u.Assignment.Adopts) && !u.Inv.Prepared:
		u.Effect = st.emitAwaited(Effect{Kind: EffectPrepare, Prepare: Prepare{Agent: u.Agent, Launch: sess.Launch, Task: u.ID,
			Invocation: u.Inv.ID}})
		u.Phase = TaskPreparing
	default:
		u.Sends++
		u.Inv.LastSend = u.Sends
		u.Effect = st.emitAwaited(Effect{Kind: EffectPrompt, Prompt: Prompt{Agent: u.Agent, Launch: sess.Launch, Task: u.ID,
			Invocation: u.Inv.ID, Send: u.Sends, Digest: u.Inv.Digest, Interrupted: u.Interrupted, Note: u.Note,
			EndToTell: sess.EndToTell, EndOOM: sess.EndOOM, Abandoned: sess.Abandoned}})
		u.Phase = TaskPrompting
		u.Doubt = false
	}
	return true
}

// workOf is what the sessions core is told of the agent of the session at si.
func (st *stepping) workOf(si int) Work {
	sess := st.s.Sessions[si]
	busy := sess.Activity == ActivityUnknown || sess.Activity == ActivityTurn || sess.Activity == ActivityCompacting
	owes := sess.Activity == ActivityTurn
	queued := false
	inFlight := sess.Compact != 0
	for _, u := range st.s.Tasks {
		if u.Agent != sess.Agent {
			continue
		}
		if u.Phase != TaskQueued {
			busy = true
		}
		if u.Withdrawn == "" {
			owes = true
			if u.Phase == TaskQueued && (u.SendAt == 0 || u.SendAt <= st.s.Now) {
				queued = true
			}
		}
		if u.Effect != 0 {
			inFlight = true
		}
	}
	return Work{Busy: busy, Owes: owes, Queued: queued, Quiet: !busy && !sess.Background && !inFlight}
}

// tellWork tells the sessions core each agent's work that changed since it was last told.
func (st *stepping) tellWork() {
	for i := range st.s.Sessions {
		w := st.workOf(i)
		if w != st.s.Sessions[i].Told {
			st.emit(Effect{Kind: EffectWork, Agent: st.s.Sessions[i].Agent, Work: w})
			st.s.Sessions[i].Told = w
		}
	}
}

// updateAlarm asks for an event at the least deadline of the state after Now, 0 for none, when it
// changed.
func (st *stepping) updateAlarm() {
	var next core.Time
	consider := func(t core.Time) {
		if t > st.s.Now && (next == 0 || t < next) {
			next = t
		}
	}
	for _, u := range st.s.Tasks {
		consider(u.Deadline)
		if u.Phase == TaskQueued {
			consider(u.SendAt)
		}
	}
	for _, n := range st.s.Notices {
		consider(n.RetryAt)
	}
	for _, sess := range st.s.Sessions {
		if sess.Activity == ActivityTurn {
			consider(st.sessionDeadline(sess, expireStall))
			consider(st.sessionDeadline(sess, expireControllerTurn))
		}
	}
	if next != st.s.Alarm {
		st.emit(Effect{Kind: EffectAlarm, At: next})
		st.s.Alarm = next
	}
}

// stallBound is how long a turn of role may go with no step, 0 for no bound.
func stallBound(l Limits, role string) core.Time {
	for _, b := range l.StallBounds {
		if b.Role == role {
			return b.Bound
		}
	}
	return 0
}

func (st *stepping) session(agent string) (int, bool) {
	return slices.BinarySearchFunc(st.s.Sessions, agent, func(x Session, a string) int { return cmp.Compare(x.Agent, a) })
}

// ensureSession is the index of agent's session, added unknown and down where there is none.
func (st *stepping) ensureSession(agent string) int {
	i, ok := st.session(agent)
	if !ok {
		st.s.Sessions = slices.Insert(st.s.Sessions, i, Session{Agent: agent, Activity: ActivityUnknown})
	}
	return i
}

func (st *stepping) taskOfID(agent, id string) (int, bool) {
	for i, u := range st.s.Tasks {
		if u.Agent == agent && u.ID == id {
			return i, true
		}
	}
	return 0, false
}

// carrierIndex is the index of the task a deliver record's Carrier names.
func (st *stepping) carrierIndex(carrier string) (int, bool) {
	for i, u := range st.s.Tasks {
		if deliverSubject(u.Agent, u.ID) == carrier {
			return i, true
		}
	}
	return 0, false
}

func (st *stepping) taskOf(agent string, seq int64) (int, bool) {
	for i, u := range st.s.Tasks {
		if u.Agent == agent && u.Seq == seq {
			return i, true
		}
	}
	return 0, false
}

func (st *stepping) taskByEffect(id core.EffectID) (int, bool) {
	for i, u := range st.s.Tasks {
		if u.Effect == id {
			return i, true
		}
	}
	return 0, false
}

func (st *stepping) addTask(u Task) {
	i, _ := slices.BinarySearchFunc(st.s.Tasks, u, compareTasks)
	st.s.Tasks = slices.Insert(st.s.Tasks, i, u)
}

func (st *stepping) removeTask(i int) {
	st.s.Tasks = without(st.s.Tasks, i)
}

func compareTasks(a, b Task) int {
	return cmp.Or(cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.Seq, b.Seq))
}

// deliverSubject names the deliver obligation of agent's task id, and is the Carrier of each record
// that task carries. Task ids come from the producers and from the relaunch record, so two agents'
// tasks may share one; the agent keeps one agent's task from ending another's record.
func deliverSubject(agent, task string) string { return agent + "/" + task }

// openDeliver opens a deliver obligation carried by the task at ti once the sessions core told of
// its agent, unless the agent is blocked or one of that subject is open.
func (st *stepping) openDeliver(ti int) {
	u := st.s.Tasks[ti]
	si, _ := st.session(u.Agent)
	sess := st.s.Sessions[si]
	subject := deliverSubject(u.Agent, u.ID)
	if !sess.Known || sess.Facts.Blocked != "" || st.owedIndex(KindDeliver, subject) >= 0 {
		return
	}
	limit := core.StartBound
	if sess.Up {
		limit = core.DeliverBound
	}
	st.s.LastEpisode++
	st.emit(Effect{Kind: EffectOpen, Open: core.Open{Kind: KindDeliver, Subject: subject, Episode: st.s.LastEpisode,
		Owner: sess.Facts.Owner, WorkLimit: limit}})
	st.owe(Owed{Kind: KindDeliver, Subject: subject, Episode: st.s.LastEpisode, Carrier: subject})
}

func (st *stepping) owedIndex(kind, subject string) int {
	for i, o := range st.s.Owed {
		if o.Kind == kind && o.Subject == subject {
			return i
		}
	}
	return -1
}

func (st *stepping) owe(o Owed) {
	i, _ := slices.BinarySearchFunc(st.s.Owed, o, func(a, b Owed) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Subject, b.Subject))
	})
	st.s.Owed = slices.Insert(st.s.Owed, i, o)
}

// endOwed ends each obligation match takes, in Owed's order, with the effect end makes of it.
func (st *stepping) endOwed(match func(Owed) bool, end func(Owed) Effect) {
	var kept []Owed
	for _, o := range st.s.Owed {
		if !match(o) {
			kept = append(kept, o)
			continue
		}
		st.emit(end(o))
	}
	st.s.Owed = kept
}

func closing(outcome core.Outcome) func(Owed) Effect {
	return func(o Owed) Effect {
		return Effect{Kind: EffectClose, Close: core.Close{Kind: o.Kind, Subject: o.Subject, Episode: o.Episode, Outcome: outcome}}
	}
}

func mooting(by core.Withdrawal) func(Owed) Effect {
	return func(o Owed) Effect {
		return Effect{Kind: EffectMoot, Moot: core.Moot{Kind: o.Kind, Subject: o.Subject, Episode: o.Episode, By: by}}
	}
}

func carriedBy(u Task) func(Owed) bool {
	carrier := deliverSubject(u.Agent, u.ID)
	return func(o Owed) bool { return o.Kind == KindDeliver && o.Carrier == carrier }
}

// closeCarried closes, with outcome, each deliver obligation the task carries.
func (st *stepping) closeCarried(u Task, outcome core.Outcome) {
	st.endOwed(carriedBy(u), closing(outcome))
}

// mootCarried moots, by the withdrawal by names, each deliver obligation the task carries.
func (st *stepping) mootCarried(u Task, by core.Withdrawal) {
	st.endOwed(carriedBy(u), mooting(by))
}

// mootAgent moots, by the withdrawal by names, each deliver obligation a task of agent carries.
func (st *stepping) mootAgent(agent string, by core.Withdrawal) {
	st.endOwed(func(o Owed) bool {
		ti, ok := st.carrierIndex(o.Carrier)
		return o.Kind == KindDeliver && ok && st.s.Tasks[ti].Agent == agent
	}, mooting(by))
}

// workPoint applies the work point of an open obligation: a deliver obligation's carrier that was
// accepted and never started is sent again in the same invocation, and a notice waiting out a
// failed publish goes at once. It ends no obligation.
func (st *stepping) workPoint(ev WorkPoint) {
	oi := st.owedIndex(ev.Kind, ev.Subject)
	if oi < 0 || st.s.Owed[oi].Episode != ev.Episode {
		return
	}
	switch ev.Kind {
	case KindDeliver:
		ti, ok := st.carrierIndex(st.s.Owed[oi].Carrier)
		if !ok {
			return
		}
		if u := &st.s.Tasks[ti]; (u.Phase == TaskAccepted || u.Phase == TaskRunning) && !u.Started {
			u.Phase, u.Doubt = TaskQueued, false
		}
	case KindNotice:
		ni := slices.IndexFunc(st.s.Notices, func(n Notice) bool {
			return core.DeliveryNoticeSubject(n.To, n.ID) == ev.Subject
		})
		if ni < 0 {
			return
		}
		if n := &st.s.Notices[ni]; n.Phase == NoticeWaiting && n.RetryAt > st.s.Now {
			n.RetryAt = 0
		}
	}
}

// obsAfter says whether stream observation a comes after b.
func obsAfter(a, b Obs) bool {
	return a.Conn > b.Conn || (a.Conn == b.Conn && a.Frame > b.Frame)
}

// observe records obs as the session's newest observation when it comes after the one recorded,
// and says whether it did: only a newer observation changes activity, clocks and turns.
func (st *stepping) observe(si int, obs Obs) bool {
	if !obsAfter(obs, st.s.Sessions[si].Seen) {
		return false
	}
	st.s.Sessions[si].Seen = obs
	return true
}

// without is list less its element i, nil when that empties it.
func without[T any](list []T, i int) []T {
	out := slices.Delete(list, i, i+1)
	if len(out) == 0 {
		return nil
	}
	return out
}

// cloneState copies every list of s at every depth, so the step writes nothing the caller holds.
func cloneState(s State) State {
	if s.Sessions != nil {
		sessions := make([]Session, len(s.Sessions))
		for i, x := range s.Sessions {
			x.Facts.Owners = slices.Clone(x.Facts.Owners)
			x.Entries = slices.Clone(x.Entries)
			x.Needs = slices.Clone(x.Needs)
			sessions[i] = x
		}
		s.Sessions = sessions
	}
	s.Tasks = slices.Clone(s.Tasks)
	s.Notices = slices.Clone(s.Notices)
	s.Owed = slices.Clone(s.Owed)
	s.Pending = slices.Clone(s.Pending)
	return s
}
