package leancopy

import (
	"math/rand/v2"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

// The small world a generated sequence works in: two workers and a controller of one issue, three
// task ids, two notices and two roles. The generator follows a state of its own, so each event it
// makes fits what the core waits for: an effect's result names an effect in Pending, a stream
// frame names the session's launch, and a work point names an open obligation. Every few events it
// makes one that does not fit, so the guards are exercised too.
var (
	workers = []string{"worker-a", "worker-b"}
	agents  = []string{"worker-a", "worker-b", "ctl"}
	taskIDs = []string{"T1", "T2", "T3"}
	notices = []string{"N1", "N2"}
	roles   = []string{"implementer", "reviewer"}
	runs    = []string{"R1", "R2"}
	causes  = []string{"", "died", "out of memory"}
	codes   = []string{"", "session_busy", "cyber_policy", "bad_request"}

	statuses = []int64{0, 400, 403, 429, 500}
	blocks   = []string{"", "", "", "", "", "backlog", "paused", "task_stopped"}
)

type generator struct {
	r      *rand.Rand
	l      delivery.Limits
	s      delivery.State
	out    []delivery.Event
	at     core.Time
	launch map[string]int64
	conn   map[string]int64
	frame  map[string]int64
	// accepted counts accepted prompts; every second is followed at once by a restart.
	accepted int
}

// CompareLimits is the Limits a comparison runs: Defaults, which holds no stall bound, with one for
// the implementer behind one for a role no session of the world has. So an implementer's lookup
// passes a miss before its match, a reviewer's finds none, and a turn that shows no step expires.
func CompareLimits() delivery.Limits {
	l := delivery.Defaults()
	l.StallBounds = []delivery.RoleBound{{Role: "architect", Bound: 60_000}, {Role: "implementer", Bound: 120_000}}
	return l
}

// Generate is a sequence of n events from seed, each at a time that never goes back, made to fit
// the state the core reaches under CompareLimits. It uses the package's exported New<Kind>
// constructors only.
func Generate(n int, seed uint64) []delivery.Event {
	g := &generator{r: rand.New(rand.NewPCG(seed, seed+1)), l: CompareLimits(), at: 1000,
		launch: map[string]int64{}, conn: map[string]int64{}, frame: map[string]int64{}}
	for len(g.out) < n {
		g.at += core.Time(g.r.IntN(5) * 20_000)
		// The runner wakes at each alarm that comes before the next event, but now and then the
		// event comes first, so a deadline is also met after its time.
		for a := g.s.Alarm; a != 0 && a <= g.at && !g.chance(4); a = g.s.Alarm {
			g.add(delivery.NewTick(a))
		}
		g.next()
	}
	return g.out[:n]
}

func (g *generator) add(e delivery.Event) {
	g.out = append(g.out, e)
	g.s, _ = delivery.Step(g.l, g.s, e)
}

func (g *generator) pick(xs []string) string { return xs[g.r.IntN(len(xs))] }

func (g *generator) chance(n int) bool { return g.r.IntN(n) == 0 }

// session is the agent's session as the core holds it.
func (g *generator) session(agent string) (delivery.Session, bool) {
	for _, x := range g.s.Sessions {
		if x.Agent == agent {
			return x, true
		}
	}
	return delivery.Session{}, false
}

// obs is the next frame of the agent's connection; an old one every eighth frame.
func (g *generator) obs(agent string) delivery.Obs {
	g.frame[agent]++
	conn := max(g.conn[agent], 1)
	if g.chance(8) {
		return delivery.Obs{Conn: conn, Frame: 1}
	}
	return delivery.Obs{Conn: conn, Frame: g.frame[agent]}
}

// launchOf is the agent's launch, a stale one every sixth event, so the launch fences are reached.
func (g *generator) launchOf(agent string) int64 {
	if g.chance(6) {
		return g.launch[agent] - 1
	}
	return g.launch[agent]
}

// facts tells the core what the sessions core sees of the agent now.
func (g *generator) facts(agent string) {
	g.add(delivery.NewFacts(g.at, agent, delivery.Facts{
		Launch: g.launch[agent], Ready: !g.chance(8), Sendable: !g.chance(8), Recipient: !g.chance(8),
		Blocked: g.pick(blocks), Frozen: g.chance(8), Controller: agent == "ctl", Owner: "ctl",
		Owners: []string{"ctl"}, Waiting: g.chance(8), Role: g.pick(roles),
	}))
}

// up starts a launch of the agent and tells the core its facts, so a task of it can be sent.
func (g *generator) up(agent string) {
	g.launch[agent]++
	g.conn[agent]++
	g.frame[agent] = 0
	g.add(delivery.NewUp(g.at, delivery.Up{Agent: agent, Launch: g.launch[agent]}))
	g.facts(agent)
}

// pending is an effect of kind the core waits for, 0 for none.
func (g *generator) pending(kind delivery.EffectKind) core.EffectID {
	var ids []core.EffectID
	for _, p := range g.s.Pending {
		if p.Kind == kind {
			ids = append(ids, p.ID)
		}
	}
	if len(ids) == 0 || g.chance(8) {
		return core.EffectID(g.r.IntN(8) + 1)
	}
	return ids[g.r.IntN(len(ids))]
}

// openTask is a task whose invocation is open, for a result that names its send.
func (g *generator) openTask() (delivery.Task, bool) {
	var open []delivery.Task
	for _, u := range g.s.Tasks {
		if u.Inv.ID != 0 {
			open = append(open, u)
		}
	}
	if len(open) == 0 {
		return delivery.Task{}, false
	}
	return open[g.r.IntN(len(open))], true
}

func (g *generator) taskReady(agent string) {
	g.add(delivery.NewTaskReady(g.at, delivery.TaskReady{Task: g.pick(taskIDs), Agent: agent,
		Run: g.pick(runs), Role: g.pick(roles), Entry: int64(g.r.IntN(3)), Resend: g.chance(5),
		NewsOnly:   g.chance(5),
		Assignment: delivery.Assignment{StartAt: g.chance(3), Adopts: g.chance(3)}}))
}

// result answers an open invocation: a turn that ran, one that ran none, a busy agent or a
// provider error.
func (g *generator) result() {
	u, ok := g.openTask()
	if !ok {
		g.taskReady(g.pick(workers))
		return
	}
	send := u.Inv.LastSend
	if g.chance(6) {
		send = u.Inv.LastSend + 1
	}
	failed := g.chance(2)
	status := statuses[g.r.IntN(len(statuses))]
	code := g.pick(codes)
	if failed && g.chance(2) {
		status, code = 400, ""
	}
	g.add(delivery.NewPromptResult(g.at, delivery.PromptResult{Agent: u.Agent, Launch: u.Inv.Launch,
		Obs: g.obs(u.Agent), Task: u.ID, Send: send, AgentInvoked: true, Failed: failed,
		Completed: g.chance(2), HTTPStatus: status, Code: code}))
}

// turnAgent is a session a turn may start in: the one whose prompt is open, so its turn confirms
// the task, or any agent on its own launch.
func (g *generator) turnAgent(agent string) (string, int64) {
	if u, ok := g.openTask(); ok && !g.chance(3) {
		return u.Agent, u.Inv.Launch
	}
	return agent, g.launchOf(agent)
}

// runningAgent is an agent whose task runs, so the end of its launch interrupts work.
func (g *generator) runningAgent(agent string) string {
	for _, u := range g.s.Tasks {
		if u.Phase == delivery.TaskRunning && !g.chance(3) {
			return u.Agent
		}
	}
	return agent
}

// refuseBurst refuses the open prompt until the session's prompt budget asks for a replacement.
func (g *generator) refuseBurst() {
	for range 8 {
		var id core.EffectID
		for _, p := range g.s.Pending {
			if p.Kind == delivery.EffectPrompt {
				id = p.ID
				break
			}
		}
		if id == 0 {
			return
		}
		g.add(delivery.NewPromptAnswer(g.at, delivery.PromptAnswer{Effect: id,
			Outcome: delivery.AnswerRefused}))
	}
}

// compactIdle asks a ready, idle session with nothing in flight to compact its conversation.
func (g *generator) compactIdle(agent string) {
	for _, x := range g.s.Sessions {
		if x.Up && x.Facts.Ready && x.Activity == delivery.ActivityIdle {
			agent = x.Agent
			break
		}
	}
	g.add(delivery.NewCompactAsked(g.at, delivery.CompactAsked{Agent: agent, Request: "c1", By: "ctl"}))
}

// cutRunning ends the launch of a session whose task runs, so its work is invalidated.
func (g *generator) cutRunning(agent string) {
	launch := g.launchOf(agent)
	for _, u := range g.s.Tasks {
		if u.Phase == delivery.TaskRunning {
			agent, launch = u.Agent, g.launch[u.Agent]
			break
		}
	}
	g.add(delivery.NewDown(g.at, delivery.Down{Agent: agent, Launch: launch, Cause: g.pick(causes),
		OOM: g.chance(4), Cut: true}))
}

// drive takes the next step of a task on its way to a turn, so a sequence reaches the states that
// need the whole chain: a prompt answered, a turn that confirms the task, and its result. A prepare
// it answers is now and then refused, so the task waits out its SendAt.
func (g *generator) drive(agent string) {
	for _, u := range g.s.Tasks {
		switch u.Phase {
		case delivery.TaskRendering:
			g.add(delivery.NewRendered(g.at, delivery.Rendered{Effect: u.Effect, Digest: "d"}))
		case delivery.TaskPreparing:
			outcome := delivery.PrepareOK
			if g.chance(3) {
				outcome = delivery.PrepareRefused
			}
			g.add(delivery.NewPrepared(g.at, delivery.Prepared{Effect: u.Effect, Obs: g.obs(u.Agent),
				Outcome: outcome}))
		case delivery.TaskPrompting:
			g.add(delivery.NewPromptAnswer(g.at, delivery.PromptAnswer{Effect: u.Effect,
				Obs: g.obs(u.Agent), Outcome: delivery.AnswerAccepted}))
		case delivery.TaskAccepted:
			g.add(delivery.NewTurnStarted(g.at, delivery.Turn{Agent: u.Agent, Launch: u.Inv.Launch,
				Obs: g.obs(u.Agent)}))
		case delivery.TaskRunning:
			if g.chance(4) {
				g.add(delivery.NewDown(g.at, delivery.Down{Agent: u.Agent, Launch: u.Inv.Launch,
					Cause: g.pick(causes), Cut: true}))
				return
			}
			if g.chance(2) {
				g.add(delivery.NewTurnEnded(g.at, delivery.Turn{Agent: u.Agent, Launch: u.Inv.Launch,
					Obs: g.obs(u.Agent)}))
				return
			}
			failed := g.chance(3)
			status := statuses[g.r.IntN(len(statuses))]
			if failed && g.chance(2) {
				status = 400
			}
			g.add(delivery.NewPromptResult(g.at, delivery.PromptResult{Agent: u.Agent,
				Launch: u.Inv.Launch, Obs: g.obs(u.Agent), Task: u.ID, Send: u.Inv.LastSend,
				AgentInvoked: true, Failed: failed, Completed: g.chance(2),
				HTTPStatus: status, Code: g.pick(codes)}))
		default:
			continue
		}
		return
	}
	g.facts(agent)
}

func (g *generator) next() {
	agent := g.pick(agents)
	worker := g.pick(workers)
	switch g.r.IntN(44) {
	case 36, 37:
		g.tick()
	case 38, 39:
		g.agentState(agent)
	case 40, 41:
		g.report(agent)
	case 29, 30, 31, 32, 33, 34, 35:
		g.drive(agent)
	case 0, 1:
		g.up(worker)
	case 2:
		g.up("ctl")
	case 3:
		g.facts(agent)
	case 4:
		down := g.runningAgent(agent)
		g.add(delivery.NewDown(g.at, delivery.Down{Agent: down, Launch: g.launchOf(down),
			Cause: g.pick(causes), OOM: g.chance(4), Cut: !g.chance(3)}))
	case 26:
		g.cutRunning(agent)
	case 27:
		g.refuseBurst()
	case 28:
		g.compactIdle(agent)
	case 5, 6, 7:
		g.taskReady(worker)
	case 8:
		withdrawer := worker
		if g.chance(6) {
			withdrawer = "" // a task_withdrawn naming no agent changes nothing
		}
		g.add(delivery.NewTaskWithdrawn(g.at, withdrawer, g.pick(taskIDs), "the plan changed"))
	case 9, 10:
		g.add(delivery.NewNoticeReady(g.at, delivery.NoticeReady{Notice: g.pick(notices), To: agent,
			Issue: "INFRA-1", Cause: "overdue", Telling: g.chance(3)}))
	case 11:
		g.add(delivery.NewNoticeWithdrawn(g.at, g.pick(notices), "its work ended"))
	case 12, 13:
		turning, launch := g.turnAgent(agent)
		g.add(delivery.NewTurnStarted(g.at, delivery.Turn{Agent: turning, Launch: launch,
			Obs: g.obs(turning)}))
	case 14:
		g.add(delivery.NewTurnEnded(g.at, delivery.Turn{Agent: agent, Launch: g.launchOf(agent),
			Obs: g.obs(agent)}))
	case 24:
		g.add(delivery.NewStepSeen(g.at, delivery.Turn{Agent: agent, Launch: g.launchOf(agent),
			Obs: g.obs(agent)}))
	case 15:
		if u, ok := g.openTask(); ok {
			g.add(delivery.NewTurnStarted(g.at, delivery.Turn{Agent: u.Agent, Launch: u.Inv.Launch,
				Obs: g.obs(u.Agent), Replay: true, Task: u.ID}))
			return
		}
		g.taskReady(worker)
	case 16, 17:
		outcomes := []string{delivery.AnswerAccepted, delivery.AnswerAccepted, delivery.AnswerBusy,
			delivery.AnswerRefused, delivery.AnswerLost}
		outcome := outcomes[g.r.IntN(len(outcomes))]
		g.add(delivery.NewPromptAnswer(g.at, delivery.PromptAnswer{Effect: g.pending(delivery.EffectPrompt),
			Obs: g.obs(agent), Outcome: outcome}))
		// A restart while the task is started leaves it in doubt, whose expiry owes it again (R7).
		// The result bound is short, so the restart comes at once or the bound ends the task first.
		// It follows a fixed share of the acceptances and draws no number, so the rest of the
		// sequence still reaches the result bound's own expiry.
		if outcome == delivery.AnswerAccepted {
			g.accepted++
		}
		if outcome == delivery.AnswerAccepted && g.accepted%2 == 0 && slices.ContainsFunc(g.s.Tasks, func(u delivery.Task) bool {
			return u.Phase == delivery.TaskRunning || u.Phase == delivery.TaskAccepted
		}) {
			g.add(delivery.NewRestart(g.at))
		}
	case 18, 19:
		g.result()
	case 20:
		if u, ok := g.openTask(); ok {
			g.add(delivery.NewLateRefusal(g.at, delivery.LateRefusal{Agent: u.Agent, Launch: u.Inv.Launch,
				Obs: g.obs(u.Agent), Task: u.ID, Send: u.Inv.LastSend, Code: g.pick(codes)}))
			return
		}
		g.result()
	case 21:
		g.add(delivery.NewRendered(g.at, delivery.Rendered{Effect: g.pending(delivery.EffectRender),
			Nothing: g.chance(6), Digest: "d"}))
	case 22:
		outcomes := []string{delivery.PrepareOK, delivery.PrepareOK, delivery.PrepareBusy, delivery.PrepareRefused}
		g.add(delivery.NewPrepared(g.at, delivery.Prepared{Effect: g.pending(delivery.EffectPrepare),
			Obs: g.obs(agent), Outcome: outcomes[g.r.IntN(len(outcomes))]}))
	case 23, 42, 43:
		g.publishStep(agent)
	default:
		g.other(agent)
	}
}

// publishStep answers a publish, reports the turn that showed the notice it was accepted for, or
// ends that turn, which carries the notice (notices.go carryShown).
func (g *generator) publishStep(agent string) {
	for _, n := range g.s.Notices {
		if n.Attempt.Shown && !g.chance(4) {
			g.add(delivery.NewTurnEnded(g.at, delivery.Turn{Agent: n.Attempt.Recipient, Launch: n.Attempt.Launch,
				Obs: g.obs(n.Attempt.Recipient)}))
			return
		}
		if n.Phase == delivery.NoticeAccepted && !g.chance(4) {
			g.add(delivery.NewNoticeShown(g.at, delivery.NoticeShown{Agent: n.Attempt.Recipient,
				Launch: n.Attempt.Launch, Notice: n.ID, Attempt: n.Attempt.N}))
			return
		}
	}
	outcomes := []string{delivery.PublishAccepted, delivery.PublishAccepted, delivery.PublishNoHolder,
		delivery.PublishFailed}
	g.add(delivery.NewPublished(g.at, g.pending(delivery.EffectPublish), outcomes[g.r.IntN(len(outcomes))]))
}

// tick is the runner's wake at the alarm though no event comes before it, or a millisecond early,
// so a deadline is also met just before it comes. With no alarm it is a wake that finds nothing due.
func (g *generator) tick() {
	if g.s.Alarm != 0 {
		g.at = g.s.Alarm
		if g.chance(5) {
			g.at--
		}
	}
	g.add(delivery.NewTick(g.at))
}

// agentState answers the core's ask of whether a session is in a turn. With no ask open it connects
// an up session again, so the core asks, or now and then answers an ask that is not open.
func (g *generator) agentState(agent string) {
	var asked, up []delivery.Session
	for _, x := range g.s.Sessions {
		switch {
		case x.Asked != 0:
			asked = append(asked, x)
		case x.Up:
			up = append(up, x)
		}
	}
	switch {
	case len(asked) > 0 && !g.chance(8):
		x := asked[g.r.IntN(len(asked))]
		g.add(delivery.NewAgentState(g.at, delivery.AgentState{Effect: x.Asked, Obs: g.obs(x.Agent),
			Streaming: g.chance(2)}))
	case len(up) > 0 && !g.chance(8):
		x := up[g.r.IntN(len(up))]
		g.connect(x.Agent, x.Launch)
	default:
		g.add(delivery.NewAgentState(g.at, delivery.AgentState{Effect: g.pending(delivery.EffectAskState),
			Obs: g.obs(agent), Streaming: g.chance(2)}))
	}
}

// connect is a new connection to the agent's launch, after which the core does not know whether
// the session is in a turn.
func (g *generator) connect(agent string, launch int64) {
	g.conn[agent]++
	g.frame[agent] = 0
	g.add(delivery.NewConnected(g.at, delivery.Connected{Agent: agent, Launch: launch, Conn: g.conn[agent]}))
}

// report is the agent's report of whether a background job of its launch runs.
func (g *generator) report(agent string) {
	g.add(delivery.NewActivityReported(g.at, delivery.Background{Agent: agent,
		Launch: g.launchOf(agent), Running: g.chance(2)}))
}

// other makes the events that need no open work: a restart, a begun effect, a work point, an
// activity report, a compaction, a connection or a refused turn.
func (g *generator) other(agent string) {
	switch g.r.IntN(8) {
	case 0:
		g.add(delivery.NewRestart(g.at))
	case 1:
		if len(g.s.Pending) > 0 {
			g.add(delivery.NewBegin(g.at, g.s.Pending[g.r.IntN(len(g.s.Pending))].ID))
			return
		}
		g.add(delivery.NewBegin(g.at, core.EffectID(g.r.IntN(8)+1)))
	case 2, 3:
		if len(g.s.Owed) > 0 {
			o := g.s.Owed[g.r.IntN(len(g.s.Owed))]
			g.add(delivery.NewWorkPoint(g.at, o.Kind, o.Subject, o.Episode))
			return
		}
		g.add(delivery.NewWorkPoint(g.at, delivery.KindDeliver, g.pick(taskIDs), 1))
	case 4:
		g.report(agent)
	case 5:
		g.add(delivery.NewCompactAsked(g.at, delivery.CompactAsked{Agent: agent, Request: "c1", By: "ctl"}))
	case 6:
		g.add(delivery.NewCompactEnded(g.at, g.pending(delivery.EffectCompact), g.chance(2)))
	default:
		if x, ok := g.session(agent); ok && g.chance(2) {
			g.connect(agent, x.Launch)
			return
		}
		g.add(delivery.NewTurnOutcome(g.at, delivery.TurnOutcome{Agent: agent, Launch: g.launchOf(agent),
			Obs: g.obs(agent), Refused: g.chance(2), HTTPStatus: statuses[g.r.IntN(len(statuses))],
			Code: g.pick(codes)}))
	}
}
