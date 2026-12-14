package daemon_test

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
	sessionscopy "github.com/sjawhar/legion/daemon/internal/core/sessions/leancopy"
)

// The fixed seeds of the composed comparison, each composedLength events long.
var composedSeeds = []uint64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}

const composedLength = 400

type composedRun struct {
	seed   uint64
	limits daemon.SessionsLimits
	start  daemon.SessionsState
	events []daemon.SessionsEvent
}

func fixedComposedSequences() []composedRun {
	var runs []composedRun
	for _, seed := range composedSeeds {
		l, start, evs := composedSequence(seed)
		runs = append(runs, composedRun{seed: seed, limits: l, start: start, events: evs})
	}
	return append(runs, outageEndsRun())
}

// outageEndsRun is the run, seed 0, in which an outage item opens and ends: a worker declares a
// wait and stops being wanted, so its wait's work point wakes no one; the wait's obligation joins
// the project's outage item at its outage point; then the worker is wanted again, its due wait is
// woken, and the end of that obligation, the item's only one, ends the item.
func outageEndsRun() composedRun {
	l := daemon.DefaultSessionsLimits()
	l.Delivery.Table = daemon.Limits{Runner: 1_000, Turn: 6_000, Start: 60_000, WorkStart: 20_000, WorkDeliver: 20_000,
		WorkNotice: 20_000}
	var s daemon.SessionsState
	var evs []daemon.SessionsEvent
	var asks []daemon.TableEffect
	add := func(e daemon.SessionsEvent) {
		evs = append(evs, e)
		var effects []daemon.SessionsEffect
		s, effects = daemon.StepSessions(l, s, e)
		for _, f := range effects {
			if f.Core == "table" && f.Table.Kind == daemon.AskPoint {
				asks = append(asks, f.Table)
			}
		}
	}
	launch := func(agent string) int64 {
		for _, a := range s.Sessions.Agents {
			if a.Key == agent {
				return a.Launch
			}
		}
		return 0
	}
	worker := func(at core.Time, wants []sessions.Want) daemon.SessionsEvent {
		return daemon.NewSessionsCoreEvent(sessions.NewDesired(at, sessions.Desired{Agent: "a1", Issue: "I1", Role: "implementer",
			Backend: "codex", NoPlugin: true, Wants: wants}))
	}
	add(daemon.NewSessionsCoreEvent(sessions.NewIssueFacts(1_000, sessions.IssueFacts{Issue: "I1", Status: sessions.Workflow,
		Rank: 1, Owners: []string{"ctl"}, Pod: "p1"})))
	add(daemon.NewSessionsCoreEvent(sessions.NewAdmitted(2_000, "I1", 1)))
	add(daemon.NewSessionsCoreEvent(sessions.NewDesired(3_000, sessions.Desired{Agent: "ctl", Role: "controller",
		Backend: "codex", NoPlugin: true, Wants: []sessions.Want{{Reason: sessions.ReasonController, Ref: "c"}}})))
	add(worker(3_000, []sessions.Want{{Reason: sessions.ReasonStep, Ref: "T1"}}))
	for _, a := range []string{"ctl", "a1"} {
		add(daemon.NewSessionsCoreEvent(sessions.NewRegistered(4_000, sessions.Registered{Agent: a, Launch: launch(a),
			Session: "s-" + a})))
		add(daemon.NewSessionsCoreEvent(sessions.NewReady(4_000, a, launch(a))))
	}
	add(daemon.NewSessionsCoreEvent(sessions.NewWaitDeclared(5_000, sessions.WaitDeclared{Wait: "w1", Agent: "a1",
		Run: "R1", For: 10_000})))
	add(worker(6_000, nil))
	// Every point the table asked for, in time order, each at its time.
	for len(asks) > 0 {
		slices.SortStableFunc(asks, func(a, b daemon.TableEffect) int { return cmp.Compare(a.At, b.At) })
		a := asks[0]
		asks = asks[1:]
		if a.Ref.Kind == sessions.KindWait && a.Point == daemon.PointOutage {
			add(daemon.NewSessionsPointEvent(a.At, a.Ref, a.Point))
			add(worker(a.At+1_000, []sessions.Want{{Reason: sessions.ReasonStep, Ref: "T1"}}))
			break
		}
		add(daemon.NewSessionsPointEvent(a.At, a.Ref, a.Point))
	}
	return composedRun{seed: 0, limits: l, events: evs}
}

// Each branch of the composed routing, as composedCopy names it. Each is named where its own rule
// acts: a request's branch when the request is applied, a work point's ends or leaves the wait when
// the sessions core's step on it returns, an owner check's when the table hears it.
var everyComposedBranch = []string{
	"sessions open to the table", "sessions close to the table", "sessions moot to the table",
	"sessions close woken to the table", "sessions effect passes out",
	"sessions request up applied to the delivery core", "sessions request down applied to the delivery core",
	"sessions request facts applied to the delivery core", "sessions request notice_ready applied to the delivery core",
	"sessions request task_ready applied to the delivery core",
	"delivery need applied to the sessions core", "delivery no_need applied to the sessions core",
	"delivery replace applied to the sessions core", "delivery fail applied to the sessions core",
	"delivery progress applied to the sessions core", "delivery work applied to the sessions core",
	"delivery wait_ended applied to the sessions core",
	"delivery place effect delivery passes out", "delivery place effect table passes out",
	"request made by a request", "step refused: its requests pass the limit",
	"deliver work point to the delivery core", "notice work point to the delivery core", "wait work point to the sessions core",
	"wait work point ends the wait", "wait work point leaves the wait open", "work point of another core passes out",
	"owner check after its core acted", "owner check event of another core's obligation",
	"owner check of another core's obligation", "owner check event of a core of the step is ignored",
	"owner notice telling", "controller notice telling", "delivery restart to its place", "delivery agent_state answers its ask",
	"point event that is no point", "event of no kind", "point the table ignores",
	"table effect ask_point passes out", "table effect outage_join passes out", "table effect outage_end passes out",
}

// composedBranches are the branches of everyComposedBranch that no event of runs takes, and how many
// times each branch is taken.
func composedBranches(runs []composedRun) ([]string, map[string]int) {
	counts := map[string]int{}
	step := composedCopy("", func(b string) { counts[b]++ })
	for _, run := range runs {
		s := run.start
		for _, e := range run.events {
			s, _ = step(run.limits, s, e)
		}
	}
	var missing []string
	for _, b := range everyComposedBranch {
		if counts[b] == 0 {
			missing = append(missing, b)
		}
	}
	return missing, counts
}

// The fixed composed sequences reach every branch of the routing, each request of both cores among
// them; a generator that stopped drawing one fails here, before the comparison could pass without it.
func TestComposedSeedsReachEveryBranch(t *testing.T) {
	t.Parallel()
	seqs := fixedComposedSequences()
	missing, counts := composedBranches(seqs)
	for _, b := range missing {
		t.Errorf("no fixed composed sequence reaches %q", b)
	}
	var names []string
	for b := range counts {
		names = append(names, b)
	}
	slices.Sort(names)
	for _, b := range names {
		t.Logf("%6d %s", counts[b], b)
	}
	// The control: the same sequences with every event of the sessions core taken out make no request
	// of it, and the witness says so.
	var deliveryOnly []composedRun
	for _, run := range seqs {
		run.events = slices.DeleteFunc(slices.Clone(run.events), func(e daemon.SessionsEvent) bool {
			return e.Kind == daemon.SessionsCoreEvent
		})
		deliveryOnly = append(deliveryOnly, run)
	}
	if missing, _ := composedBranches(deliveryOnly); !slices.Contains(missing, "sessions request task_ready applied to the delivery core") {
		t.Error("the witness sees a wake in sequences that hold no event of the sessions core")
	}
	// Under DefaultSessionsRequests no step of the fixed sequences is refused, and the most requests
	// one step applies for each unit of its budget (each agent of either core, and the step) stays
	// far below it.
	most := 0.0
	for _, run := range seqs {
		if run.limits.Requests != daemon.DefaultSessionsRequests {
			continue
		}
		s := run.start
		for i, e := range run.events {
			next, effects, trace := composedTraced("", nil)(run.limits, s, e)
			if slices.ContainsFunc(effects, func(f daemon.SessionsEffect) bool { return f.Core == "step" }) {
				t.Errorf("seed %d, event %d: a step under the default limit is refused", run.seed, i)
			}
			applied := 0
			for _, x := range trace {
				if x.act == "applied" {
					applied++
				}
			}
			most = max(most, float64(applied)/float64(1+len(s.Sessions.Agents)+len(s.Delivery.Delivery.Sessions)))
			s = next
		}
	}
	t.Logf("the most requests one step applies for each unit of its budget under the default: %.2f of %d", most,
		daemon.DefaultSessionsRequests)
}

// The delivery events' world is the sessions generator's: its controller and its four workers.
var (
	composedAgents  = []string{"ctl", "a1", "a2", "a3", "a4"}
	composedWorkers = []string{"a1", "a2", "a3", "a4"}
	composedTasks   = []string{"T1", "T2", "T3"}
	composedNotices = []string{"N1", "N2"}
	composedRoles   = []string{"implementer", "reviewer"}
	composedRuns    = []string{"R1", "R2"}
	composedCodes   = []string{"", "session_busy", "cyber_policy", "bad_request"}
	composedStatus  = []int64{0, 400, 403, 429, 500}
)

// composedSequence is the limits, the start and the events of seed. Each event is one of: an event
// of the sessions core that sessionscopy.Gen draws for the composed state's sessions core (its
// follow-ups answer the launches, stops and operations that state waits on); an event of the
// delivery core a producer, the stream or an executor sends, drawn for the composed state's
// delivery core over the sessions generator's agents (a task or a notice made ready or withdrawn; a
// turn, a step, a prompt's answer and result of the launch the delivery core holds; the answers to
// the render, prepare, prompt and publish it waits on; a carried notice); before each, the point
// events the table asked for whose time came, sometimes early, late or twice; and now and then a
// restart of either core, a point event that is no point, or an event of no kind. Odd seeds use short
// table limits, so the controller and outage points come within the sequence. Every fourth seed may
// apply no request in a step and every fourth from the second three, so steps are refused; the others
// apply up to DefaultSessionsRequests. Every third seed starts from a table that holds an obligation
// of a core this step does not hold, so its work point passes out and the runner's owner check of it
// follows. Runner time goes back only where the sessions generator draws a late event on purpose.
func composedSequence(seed uint64) (daemon.SessionsLimits, daemon.SessionsState, []daemon.SessionsEvent) {
	r := rand.New(rand.NewPCG(seed, seed^0x6534))
	l := daemon.DefaultSessionsLimits()
	if seed%2 == 1 {
		work := func() core.Time { return 12_000 + core.Time(r.Int64N(18_001)) }
		l.Delivery.Table = daemon.Limits{Runner: 1_000, Turn: 6_000, Start: 60_000, WorkStart: work(), WorkDeliver: work(),
			WorkNotice: work()}
	}
	switch seed % 4 {
	case 0:
		l.Requests = 0
	case 2:
		l.Requests = 1
	}
	g := &composedGen{r: r, l: l, sg: sessionscopy.NewGen(seed), frame: map[string]int64{}}
	if seed%3 == 0 {
		g.otherCoreAtStart()
	}
	start := g.s
	for len(g.out) < composedLength {
		next := g.at + core.Time(r.IntN(5)*20_000)
		g.points(next)
		g.answers(next)
		switch n := r.IntN(100); {
		case n < 25:
			e := g.sg.Next(g.s.Sessions)
			if e.At < g.at && r.IntN(10) != 0 {
				e.At = g.at
			}
			g.add(daemon.NewSessionsCoreEvent(e))
		case n < 45:
			g.at = max(g.at, next)
			g.drive()
		case n < 95:
			g.at = max(g.at, next)
			g.delivery()
		case n < 97:
			g.add(daemon.NewSessionsCoreEvent(sessions.NewRestart(g.between(next))))
		case n < 99:
			g.add(daemon.NewSessionsDeliveryEvent(delivery.NewRestart(g.between(next))))
		default:
			switch r.IntN(3) {
			case 0:
				g.add(daemon.NewSessionsOwnerCheck(g.between(next), g.someRef()))
			case 1:
				g.add(daemon.SessionsEvent{Kind: daemon.SessionsPointEvent, Point: daemon.RestartEvent(g.between(next))})
			default:
				g.add(daemon.SessionsEvent{Kind: "an event no rule names", Point: daemon.PointEvent(g.between(next), g.someRef(), daemon.PointWork)})
			}
		}
	}
	g.flush()
	return g.l, start, g.out
}

// otherCoreAtStart starts from a table that holds a workflow step's obligation, which no core of this
// step opened.
func (g *composedGen) otherCoreAtStart() {
	g.at = 500
	o := core.Open{Kind: "step", Subject: "I1/", Episode: 1, Owner: "ctl", WorkLimit: core.StartBound}
	t, effects := daemon.StepTable(g.l.Delivery.Table, daemon.Table{}, daemon.OpenEvent(g.at, o))
	g.s.Delivery.Table = t
	g.asks = append(g.asks, effects...)
}

// The issues and wants the drive gives the sessions generator's agents.
var (
	composedIssues = map[string]string{"a1": "I1", "a2": "I1", "a3": "I2", "a4": "I3"}
	composedOwners = map[string][]string{"I1": {"a1"}, "I2": {"a3", "a1"}, "I3": {"ctl"}}
	composedWaits  = []string{"w1", "w2"}
	composedFor    = []core.Time{1_000, 20_000, 60_000, 300_000}
)

// drive adds an event of the sessions core that moves its agents toward work: an issue in the
// workflow and admitted, an agent wanted for a step, a notice or the controller (now and then with
// its task stopped), the next answer of a launch under way, a declared wait of a ready agent, and,
// now and then, a pause, a resume or a move to backlog, which withdraw waits and open them again.
func (g *composedGen) drive() {
	at := g.at
	for _, a := range g.s.Sessions.Agents {
		if g.chance(2) {
			continue
		}
		switch a.Proc {
		case sessions.ProcLaunching:
			g.add(daemon.NewSessionsCoreEvent(sessions.NewSpawned(at, sessions.Spawned{Effect: a.Effect, Pod: a.Pod, PodUID: "u1"})))
			return
		case sessions.ProcBooting:
			g.add(daemon.NewSessionsCoreEvent(sessions.NewRegistered(at, sessions.Registered{Agent: a.Key, Launch: a.Launch,
				Session: "s-" + a.Key, Born: at})))
			return
		case sessions.ProcRegistered:
			g.add(daemon.NewSessionsCoreEvent(sessions.NewReady(at, a.Key, a.Launch)))
			return
		}
	}
	agent := g.pick(composedAgents)
	issue := composedIssues[agent]
	switch g.r.IntN(12) {
	case 0, 1:
		iss := g.pick([]string{"I1", "I2", "I3"})
		g.add(daemon.NewSessionsCoreEvent(sessions.NewIssueFacts(at, sessions.IssueFacts{Issue: iss, Status: sessions.Workflow,
			Rank: int64(g.r.IntN(3)), Owners: composedOwners[iss], Pod: "p1"})))
	case 2:
		g.add(daemon.NewSessionsCoreEvent(sessions.NewAdmitted(at, g.pick([]string{"I1", "I2", "I3"}), int64(1+g.r.IntN(3)))))
	case 3, 4:
		want := sessions.Want{Reason: g.pick([]string{sessions.ReasonStep, sessions.ReasonArchitect, sessions.ReasonNotice}),
			Ref: g.pick(composedTasks)}
		if issue == "" {
			want.Reason = sessions.ReasonController
		}
		g.add(daemon.NewSessionsCoreEvent(sessions.NewDesired(at, sessions.Desired{Agent: agent, Issue: issue,
			Role: g.pick(composedRoles), Backend: "codex", NoPlugin: true, Wants: []sessions.Want{want},
			TaskStopped: g.chance(8)})))
	case 5, 6, 7:
		g.add(daemon.NewSessionsCoreEvent(sessions.NewWaitDeclared(at, sessions.WaitDeclared{Wait: g.pick(composedWaits),
			Agent: agent, Run: g.pick(composedRuns), For: composedFor[g.r.IntN(len(composedFor))]})))
	case 8:
		g.add(daemon.NewSessionsCoreEvent(sessions.NewPauseSet(at, g.chance(2))))
	case 9:
		iss := g.pick([]string{"I1", "I2", "I3"})
		g.add(daemon.NewSessionsCoreEvent(sessions.NewIssueFacts(at, sessions.IssueFacts{Issue: iss, Status: sessions.Backlog,
			Rank: 1, Owners: composedOwners[iss], Pod: "p1"})))
	case 10:
		// Most often the agent whose wait sits in an outage item, so its end can end the item.
		for _, en := range g.s.Delivery.Table.Entries {
			if en.ID.Kind == sessions.KindWait && en.Outage != 0 && !g.chance(3) {
				agent = en.ID.Subject[:strings.LastIndex(en.ID.Subject, "/")]
				break
			}
		}
		g.add(daemon.NewSessionsCoreEvent(sessions.NewWaitEnded(at, sessions.WaitEnded{Agent: agent,
			Cause: g.pick([]string{sessions.WaitEndedNews, sessions.WaitEndedFresh, sessions.WaitEndedRunEnd})})))
	default:
		g.add(daemon.NewSessionsCoreEvent(sessions.NewTick(at)))
	}
}

type composedGen struct {
	r     *rand.Rand
	l     daemon.SessionsLimits
	s     daemon.SessionsState
	sg    *sessionscopy.Gen
	at    core.Time
	asks  []daemon.TableEffect
	frame map[string]int64
	out   []daemon.SessionsEvent
}

func composedAt(e daemon.SessionsEvent) core.Time {
	return max(e.Sessions.At, e.Delivery.At, e.Point.At)
}

// add applies e to the composed state and keeps each point the table asks for.
func (g *composedGen) add(e daemon.SessionsEvent) {
	g.out = append(g.out, e)
	g.at = max(g.at, composedAt(e))
	var effects []daemon.SessionsEffect
	g.s, effects = daemon.StepSessions(g.l, g.s, e)
	for _, f := range effects {
		if f.Core == "table" && f.Table.Kind == daemon.AskPoint {
			g.asks = append(g.asks, f.Table)
		}
	}
}

func (g *composedGen) addDelivery(e delivery.Event) { g.add(daemon.NewSessionsDeliveryEvent(e)) }

func (g *composedGen) pick(xs []string) string { return xs[g.r.IntN(len(xs))] }

func (g *composedGen) chance(n int) bool { return g.r.IntN(n) == 0 }

// between is a runner time from the last event's to next.
func (g *composedGen) between(next core.Time) core.Time {
	if next <= g.at {
		return g.at
	}
	return g.at + core.Time(g.r.Int64N(int64(next-g.at)+1))
}

// someRef is an entry of the table, or an obligation it never held.
func (g *composedGen) someRef() daemon.ID {
	if es := g.s.Delivery.Table.Entries; len(es) > 0 && g.r.IntN(4) != 0 {
		return es[g.r.IntN(len(es))].ID
	}
	return daemon.ID{Kind: sessions.KindWait, Subject: "a1/w9", Episode: 1}
}

// points gives the table each point it asked for whose time came by next, in time order.
func (g *composedGen) points(next core.Time) {
	asks := g.asks
	g.asks = nil
	slices.SortStableFunc(asks, func(a, b daemon.TableEffect) int { return cmp.Compare(a.At, b.At) })
	var kept []daemon.TableEffect
	for _, a := range asks {
		switch {
		case a.At > next:
			if g.chance(10) {
				g.add(daemon.NewSessionsPointEvent(g.between(next), a.Ref, a.Point))
			}
			kept = append(kept, a)
		case g.chance(5):
			kept = append(kept, a)
		default:
			at := max(g.at, a.At)
			if g.chance(3) {
				at = max(at, g.between(next))
			}
			g.add(daemon.NewSessionsPointEvent(at, a.Ref, a.Point))
			if g.chance(6) {
				g.add(daemon.NewSessionsPointEvent(g.between(next), a.Ref, a.Point))
			}
			// The runner gives another core's obligation its owner check once that core acted.
			if a.Point == daemon.PointWork && a.Ref.Kind == "step" && !g.chance(4) {
				g.add(daemon.NewSessionsOwnerCheck(g.between(next), a.Ref))
			}
		}
	}
	g.asks = append(kept, g.asks...)
}

// flush gives the table the points still asked for after the last event.
func (g *composedGen) flush() {
	for range 6 {
		if len(g.asks) == 0 {
			return
		}
		last := slices.MaxFunc(g.asks, func(a, b daemon.TableEffect) int { return cmp.Compare(a.At, b.At) }).At
		next := max(last, g.at) + 60_000
		g.points(next)
		g.answers(next)
	}
}

// pending is an effect of kind the delivery core waits for, now and then one it does not.
func (g *composedGen) pending(kind delivery.EffectKind) core.EffectID {
	var ids []core.EffectID
	for _, p := range g.s.Delivery.Delivery.Pending {
		if p.Kind == kind {
			ids = append(ids, p.ID)
		}
	}
	if len(ids) == 0 || g.chance(8) {
		return core.EffectID(g.r.IntN(8) + 1)
	}
	return ids[g.r.IntN(len(ids))]
}

// launchOf is the launch the delivery core holds for agent, a stale one now and then.
func (g *composedGen) launchOf(agent string) int64 {
	for _, x := range g.s.Delivery.Delivery.Sessions {
		if x.Agent == agent {
			if g.chance(6) {
				return x.Launch - 1
			}
			return x.Launch
		}
	}
	return 1
}

// obs is the next frame of the agent's stream; an old one every eighth frame.
func (g *composedGen) obs(agent string) delivery.Obs {
	g.frame[agent]++
	if g.chance(8) {
		return delivery.Obs{Conn: 1, Frame: 1}
	}
	return delivery.Obs{Conn: 1, Frame: g.frame[agent]}
}

func (g *composedGen) openTask() (delivery.Task, bool) {
	var open []delivery.Task
	for _, u := range g.s.Delivery.Delivery.Tasks {
		if u.Inv.ID != 0 {
			open = append(open, u)
		}
	}
	if len(open) == 0 {
		return delivery.Task{}, false
	}
	return open[g.r.IntN(len(open))], true
}

// answers answers, each now and then, the render, prepare and prompt of each task, the publish of each
// notice and the ask of an agent's state the delivery core waits on (a restart asks it), starts and
// ends the turn of an accepted task, and reports the turn that carried an accepted notice.
func (g *composedGen) answers(next core.Time) {
	for _, p := range slices.Clone(g.s.Delivery.Delivery.Pending) {
		if p.Kind != delivery.EffectAskState || g.chance(2) {
			continue
		}
		g.addDelivery(delivery.NewAgentState(g.between(next), delivery.AgentState{Effect: p.ID, Obs: delivery.Obs{Conn: 1,
			Frame: g.frame["ctl"] + 1000}, Streaming: g.chance(3)}))
	}
	for _, u := range slices.Clone(g.s.Delivery.Delivery.Tasks) {
		if g.chance(2) {
			continue
		}
		at := g.between(next)
		switch u.Phase {
		case delivery.TaskRendering:
			g.addDelivery(delivery.NewRendered(at, delivery.Rendered{Effect: u.Effect, Nothing: g.chance(12), Digest: "d"}))
		case delivery.TaskPreparing:
			g.addDelivery(delivery.NewPrepared(at, delivery.Prepared{Effect: u.Effect, Obs: g.obs(u.Agent),
				Outcome: delivery.PrepareOK}))
		case delivery.TaskPrompting:
			g.addDelivery(delivery.NewPromptAnswer(at, delivery.PromptAnswer{Effect: u.Effect, Obs: g.obs(u.Agent),
				Outcome: delivery.AnswerAccepted}))
		case delivery.TaskAccepted:
			g.addDelivery(delivery.NewTurnStarted(at, delivery.Turn{Agent: u.Agent, Launch: u.Inv.Launch, Obs: g.obs(u.Agent)}))
		case delivery.TaskRunning:
			if g.chance(2) {
				g.addDelivery(delivery.NewTurnEnded(at, delivery.Turn{Agent: u.Agent, Launch: u.Inv.Launch, Obs: g.obs(u.Agent)}))
			} else {
				g.addDelivery(delivery.NewPromptResult(at, delivery.PromptResult{Agent: u.Agent, Launch: u.Inv.Launch,
					Obs: g.obs(u.Agent), Task: u.ID, Send: u.Inv.LastSend, AgentInvoked: true, Completed: g.chance(2)}))
			}
		}
	}
	for _, n := range slices.Clone(g.s.Delivery.Delivery.Notices) {
		if g.chance(2) {
			continue
		}
		at := g.between(next)
		switch n.Phase {
		case delivery.NoticePublishing:
			outcome := delivery.PublishAccepted
			if g.chance(4) {
				outcome = delivery.PublishFailed
			}
			g.addDelivery(delivery.NewPublished(at, n.Attempt.Effect, outcome))
		case delivery.NoticeAccepted:
			g.addDelivery(delivery.NewNoticeShown(at, delivery.NoticeShown{Agent: n.Attempt.Recipient, Launch: n.Attempt.Launch,
				Notice: n.ID, Attempt: n.Attempt.N}))
		}
	}
}

// delivery adds one event of the delivery core that a producer, the stream or an executor sends.
func (g *composedGen) delivery() {
	at := g.at
	agent := g.pick(composedAgents)
	worker := g.pick(composedWorkers)
	switch g.r.IntN(26) {
	case 0, 1, 2, 3:
		g.addDelivery(delivery.NewTaskReady(at, delivery.TaskReady{Task: g.pick(composedTasks), Agent: worker,
			Run: g.pick(composedRuns), Role: g.pick(composedRoles), Entry: int64(g.r.IntN(3)), Resend: g.chance(5),
			NewsOnly: g.chance(5), Assignment: delivery.Assignment{StartAt: g.chance(3), Adopts: g.chance(3)}}))
	case 4:
		withdrawer := worker
		if g.chance(6) {
			withdrawer = ""
		}
		g.addDelivery(delivery.NewTaskWithdrawn(at, withdrawer, g.pick(composedTasks), "the plan changed"))
	case 5, 6:
		g.addDelivery(delivery.NewNoticeReady(at, delivery.NoticeReady{Notice: g.pick(composedNotices), To: agent,
			Issue: "I1", Cause: "overdue", Telling: g.chance(6)}))
	case 7:
		g.addDelivery(delivery.NewNoticeWithdrawn(at, g.pick(composedNotices), "its work ended"))
	case 8, 9:
		g.addDelivery(delivery.NewTurnStarted(at, delivery.Turn{Agent: agent, Launch: g.launchOf(agent), Obs: g.obs(agent)}))
	case 10:
		g.addDelivery(delivery.NewTurnEnded(at, delivery.Turn{Agent: agent, Launch: g.launchOf(agent), Obs: g.obs(agent)}))
	case 11:
		g.addDelivery(delivery.NewStepSeen(at, delivery.Turn{Agent: agent, Launch: g.launchOf(agent), Obs: g.obs(agent)}))
	case 12:
		if u, ok := g.openTask(); ok {
			g.addDelivery(delivery.NewTurnStarted(at, delivery.Turn{Agent: u.Agent, Launch: u.Inv.Launch, Obs: g.obs(u.Agent),
				Replay: true, Task: u.ID}))
			return
		}
		g.addDelivery(delivery.NewActivityReported(at, delivery.Background{Agent: agent, Launch: g.launchOf(agent),
			Running: g.chance(2)}))
	case 13, 14:
		outcomes := []string{delivery.AnswerAccepted, delivery.AnswerBusy, delivery.AnswerRefused, delivery.AnswerLost}
		g.addDelivery(delivery.NewPromptAnswer(at, delivery.PromptAnswer{Effect: g.pending(delivery.EffectPrompt),
			Obs: g.obs(agent), Outcome: outcomes[g.r.IntN(len(outcomes))]}))
	case 15, 16:
		u, ok := g.openTask()
		if !ok {
			return
		}
		failed := g.chance(2)
		g.addDelivery(delivery.NewPromptResult(at, delivery.PromptResult{Agent: u.Agent, Launch: u.Inv.Launch,
			Obs: g.obs(u.Agent), Task: u.ID, Send: u.Inv.LastSend, AgentInvoked: true, Failed: failed,
			Completed: g.chance(2), HTTPStatus: composedStatus[g.r.IntN(len(composedStatus))], Code: g.pick(composedCodes)}))
	case 17:
		if u, ok := g.openTask(); ok {
			g.addDelivery(delivery.NewLateRefusal(at, delivery.LateRefusal{Agent: u.Agent, Launch: u.Inv.Launch,
				Obs: g.obs(u.Agent), Task: u.ID, Send: u.Inv.LastSend, Code: g.pick(composedCodes)}))
		}
	case 18:
		outcomes := []string{delivery.PrepareOK, delivery.PrepareBusy, delivery.PrepareRefused}
		g.addDelivery(delivery.NewPrepared(at, delivery.Prepared{Effect: g.pending(delivery.EffectPrepare), Obs: g.obs(agent),
			Outcome: outcomes[g.r.IntN(len(outcomes))]}))
	case 19:
		outcomes := []string{delivery.PublishAccepted, delivery.PublishNoHolder, delivery.PublishFailed}
		g.addDelivery(delivery.NewPublished(at, g.pending(delivery.EffectPublish), outcomes[g.r.IntN(len(outcomes))]))
	case 20:
		g.addDelivery(delivery.NewTurnOutcome(at, delivery.TurnOutcome{Agent: agent, Launch: g.launchOf(agent),
			Obs: g.obs(agent), Refused: g.chance(2), HTTPStatus: composedStatus[g.r.IntN(len(composedStatus))],
			Code: g.pick(composedCodes)}))
	case 21:
		g.addDelivery(delivery.NewCompactAsked(at, delivery.CompactAsked{Agent: agent, Request: "c1", By: "ctl"}))
	case 22:
		g.addDelivery(delivery.NewCompactEnded(at, g.pending(delivery.EffectCompact), g.chance(2)))
	case 23:
		// A burst of refusals of the open prompt, until the session's prompt budget asks for a
		// replacement.
		for range 8 {
			var id core.EffectID
			for _, p := range g.s.Delivery.Delivery.Pending {
				if p.Kind == delivery.EffectPrompt {
					id = p.ID
					break
				}
			}
			if id == 0 {
				return
			}
			g.addDelivery(delivery.NewPromptAnswer(at, delivery.PromptAnswer{Effect: id, Outcome: delivery.AnswerRefused}))
		}
	default:
		if len(g.s.Delivery.Delivery.Pending) > 0 {
			g.addDelivery(delivery.NewBegin(at, g.s.Delivery.Delivery.Pending[g.r.IntN(len(g.s.Delivery.Delivery.Pending))].ID))
			return
		}
		g.addDelivery(delivery.NewConnected(at, delivery.Connected{Agent: agent, Launch: g.launchOf(agent), Conn: 1}))
	}
}
