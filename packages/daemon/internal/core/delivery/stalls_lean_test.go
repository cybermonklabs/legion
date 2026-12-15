package delivery_test

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/delivery/leancopy"
)

// The fixed cases of the code-fault rows L32 to L35 of INFRA-6532's spec ("The stalls"), each built
// from its row's recorded history. A case checks the rule its row broke on what the step makes of
// that history, and compares the step with the copy at each event. Each planted fault wraps the
// step to put the old behaviour back: the rule check rejects it and the comparison names the first
// event at which it leaves the copy, while the unchanged step passes both in the same run.

// history is a sequence of events built against a state of its own, so an event can name the
// effect the step emitted before it.
type history struct {
	t      *testing.T
	l      delivery.Limits
	start  delivery.State
	s      delivery.State
	events []delivery.Event
	conn   map[string]int64
	frame  map[string]int64
}

func newHistory(t *testing.T) *history {
	return &history{t: t, l: delivery.Defaults(), conn: map[string]int64{}, frame: map[string]int64{}}
}

func (h *history) fork() *history {
	return &history{t: h.t, l: h.l, start: h.s, s: h.s, conn: maps.Clone(h.conn), frame: maps.Clone(h.frame)}
}

func (h *history) add(e delivery.Event) int {
	h.t.Helper()
	h.events = append(h.events, e)
	h.s, _ = delivery.Step(h.l, h.s, e)
	return len(h.events) - 1
}

// at is the time of a recorded log line, "15:04:05.000" of its day, in the runner's milliseconds.
func (h *history) at(clock string) core.Time {
	h.t.Helper()
	c, err := time.Parse("15:04:05.000", clock)
	if err != nil {
		h.t.Fatal(err)
	}
	return core.Time(c.Sub(time.Date(0, time.January, 1, 0, 0, 0, 0, time.UTC)).Milliseconds())
}

func (h *history) obs(agent string) delivery.Obs {
	h.conn[agent] = max(h.conn[agent], 1)
	h.frame[agent]++
	return delivery.Obs{Conn: h.conn[agent], Frame: h.frame[agent]}
}

func (h *history) connect(agent string) int64 {
	h.conn[agent] = max(h.conn[agent], 1) + 1
	h.frame[agent] = 0
	return h.conn[agent]
}

func (h *history) awaited(kind delivery.EffectKind, agent string) (core.EffectID, bool) {
	ids := map[core.EffectID]bool{}
	for _, u := range h.s.Tasks {
		if u.Agent == agent && u.Effect != 0 {
			ids[u.Effect] = true
		}
	}
	for _, x := range h.s.Sessions {
		if x.Agent == agent && x.Asked != 0 {
			ids[x.Asked] = true
		}
	}
	for _, p := range h.s.Pending {
		if p.Kind == kind && ids[p.ID] {
			return p.ID, true
		}
	}
	return 0, false
}

func (h *history) effect(kind delivery.EffectKind, agent string) core.EffectID {
	h.t.Helper()
	id, ok := h.awaited(kind, agent)
	if !ok {
		h.t.Fatalf("the step waits for no %s of %s; pending %+v, tasks %+v", kind, agent, h.s.Pending, h.s.Tasks)
	}
	return id
}

func (h *history) compare(step leancopy.Step) error {
	return leancopy.Compare(step, h.l, h.start, h.events)
}

type run struct {
	events  []delivery.Event
	states  []delivery.State
	effects [][]delivery.Effect
}

func replay(step leancopy.Step, h *history) run {
	r := run{events: h.events}
	s := h.start
	for _, e := range h.events {
		var effects []delivery.Effect
		s, effects = step(h.l, s, e)
		r.states = append(r.states, s)
		r.effects = append(r.effects, effects)
	}
	return r
}

type stall struct {
	h    *history
	rule func(run) error
}

func (c stall) holds(t *testing.T) {
	t.Helper()
	if err := c.rule(replay(delivery.Step, c.h)); err != nil {
		t.Fatal(err)
	}
	if !leancopy.Linked() {
		return
	}
	if err := c.h.compare(delivery.Step); err != nil {
		t.Fatalf("the copy differs on this case: %v", err)
	}
}

func (c stall) rejects(t *testing.T, fault leancopy.Step) {
	t.Helper()
	err := c.rule(replay(fault, c.h))
	if err == nil {
		t.Fatal("the rule check passed the faulted step")
	}
	t.Logf("the rule check rejects the faulted step: %v", err)
	if err := c.rule(replay(delivery.Step, c.h)); err != nil {
		t.Fatalf("the rule check failed the unchanged step in the same run: %v", err)
	}
	if !leancopy.Linked() {
		return
	}
	d, ok := c.h.compare(fault).(*leancopy.Difference)
	if !ok {
		t.Fatal("the comparison found no event at which the faulted step leaves the copy")
	}
	t.Logf("the faulted step first leaves the copy at event %d, %s, in the %s", d.Index, d.Event.Kind, d.Field)
	if err := c.h.compare(delivery.Step); err != nil {
		t.Fatalf("the unchanged step differs from the copy in the same run: %v", err)
	}
}

func taskOf(s delivery.State, agent, id string) (delivery.Task, bool) {
	for _, u := range s.Tasks {
		if u.Agent == agent && u.ID == id {
			return u, true
		}
	}
	return delivery.Task{}, false
}

func turnBy(s delivery.State, agent string) string {
	for _, x := range s.Sessions {
		if x.Agent == agent {
			return x.TurnBy
		}
	}
	return ""
}

func carried(s delivery.State, agent, id string) bool {
	return slices.ContainsFunc(s.Owed, func(o delivery.Owed) bool {
		return o.Kind == delivery.KindDeliver && o.Carrier == agent+"/"+id
	})
}

func promptsOf(effects []delivery.Effect, agent, id string) []delivery.Effect {
	var out []delivery.Effect
	for _, f := range effects {
		if f.Kind == delivery.EffectPrompt && f.Prompt.Agent == agent && f.Prompt.Task == id {
			out = append(out, f)
		}
	}
	return out
}

func startedIn(effects []delivery.Effect, agent, id string) bool {
	return slices.ContainsFunc(effects, func(f delivery.Effect) bool {
		return f.Kind == delivery.EffectTaskStarted && f.Task.Agent == agent && f.Task.Task == id
	})
}

func endedIn(effects []delivery.Effect, agent, id string) bool {
	return slices.ContainsFunc(effects, func(f delivery.Effect) bool {
		return f.Kind == delivery.EffectTaskEnded && f.TaskEnded.Agent == agent && f.TaskEnded.Task == id
	})
}

func newerObs(s delivery.State, agent string, o delivery.Obs) bool {
	for _, x := range s.Sessions {
		if x.Agent == agent {
			return o.Conn > x.Seen.Conn || (o.Conn == x.Seen.Conn && o.Frame > x.Seen.Frame)
		}
	}
	return false
}

// L32: run ev/rl-main-1 of dispatch://INFRA-6532/artifact/relaunch-no-task-md, at origin/main
// 47db6179 (dispatch://INFRA-6532/artifact/relaunch-no-task-runs-tar-gz, the implementer's lines
// of logs/daemon.log and logs/acc_claim_snapshots.jsonl). The implementer's phase task ran a turn
// and its result retired it, the pane was killed, and the same daemon relaunched the agent with
// its session resumed; at its ready it held nothing, and nothing was sent to it for six minutes.
// The artifact's table holds the same observation in seven runs of its driver at four revisions of
// the old Go; its cause is not established.
func l32(t *testing.T) stall {
	const agent, task, owner = "CC608127-1/implementer", "outbox:49", "CC608127-1/architect"
	h := newHistory(t)
	facts := func(launch int64, ready bool) delivery.Facts {
		return delivery.Facts{Launch: launch, Ready: ready, Sendable: ready, Recipient: ready, Owner: owner,
			Owners: []string{owner}, Role: "implementer"}
	}
	h.add(delivery.NewTaskReady(h.at("04:22:27.416"), delivery.TaskReady{Task: task, Agent: agent, Run: "CC608127-1:1",
		Role: "implementer", Entry: 1, Assignment: delivery.Assignment{Phase: "implementing", PhaseAssignment: true, Adopts: true}}))
	h.add(delivery.NewUp(h.at("04:22:30.026"), delivery.Up{Agent: agent, Launch: 1}))
	h.add(delivery.NewFacts(h.at("04:22:30.026"), agent, facts(1, true)))
	h.add(delivery.NewRendered(h.at("04:22:30.056"), delivery.Rendered{Effect: h.effect(delivery.EffectRender, agent), Digest: "d1"}))
	h.add(delivery.NewPrepared(h.at("04:22:30.262"), delivery.Prepared{Effect: h.effect(delivery.EffectPrepare, agent),
		Obs: h.obs(agent), Outcome: delivery.PrepareOK}))
	h.add(delivery.NewPromptAnswer(h.at("04:22:30.264"), delivery.PromptAnswer{Effect: h.effect(delivery.EffectPrompt, agent),
		Obs: h.obs(agent), Outcome: delivery.AnswerAccepted}))
	h.add(delivery.NewTurnStarted(h.at("04:22:30.264"), delivery.Turn{Agent: agent, Launch: 1, Obs: h.obs(agent)}))
	h.add(delivery.NewTurnEnded(h.at("04:22:33.712"), delivery.Turn{Agent: agent, Launch: 1, Obs: h.obs(agent)}))
	h.add(delivery.NewTurnOutcome(h.at("04:22:33.718"), delivery.TurnOutcome{Agent: agent, Launch: 1, Obs: h.obs(agent)}))
	h.add(delivery.NewPromptResult(h.at("04:22:33.718"), delivery.PromptResult{Agent: agent, Launch: 1, Obs: h.obs(agent),
		Task: task, Send: 1, AgentInvoked: true}))
	h.add(delivery.NewDown(h.at("04:22:34.534"), delivery.Down{Agent: agent, Launch: 1, Cause: "died", Cut: true}))
	h.add(delivery.NewFacts(h.at("04:22:34.534"), agent, facts(1, false)))
	h.add(delivery.NewFacts(h.at("04:22:37.548"), agent, facts(2, false)))
	h.add(delivery.NewUp(h.at("04:22:38.372"), delivery.Up{Agent: agent, Launch: 2}))
	ready := h.add(delivery.NewFacts(h.at("04:22:38.372"), agent, facts(2, true)))
	rendered := h.add(delivery.NewRendered(h.at("04:22:38.372"), delivery.Rendered{Effect: h.effect(delivery.EffectRender, agent),
		Digest: "d2"}))
	return stall{h: h, rule: sentAtReady(agent, ready, rendered, "died")}
}

// sentAtReady: at its ready (event ready) the relaunched agent is sent a task an open deliver
// obligation carries, and that task's prompt, after its render (event rendered), tells the new
// session how the last one ended.
func sentAtReady(agent string, ready, rendered int, cause string) func(run) error {
	return func(r run) error {
		task := ""
		for _, f := range r.effects[ready] {
			if f.Kind == delivery.EffectRender && f.Render.Agent == agent {
				task = f.Render.Task
			}
		}
		if task == "" {
			return fmt.Errorf("at its ready (event %d) the relaunched %s was sent nothing: effects %+v, tasks %+v",
				ready, agent, r.effects[ready], r.states[ready].Tasks)
		}
		if !carried(r.states[ready], agent, task) {
			return fmt.Errorf("at its ready (event %d) %s was sent %s, which no open deliver obligation carries: owed %+v",
				ready, agent, task, r.states[ready].Owed)
		}
		if sent := promptsOf(r.effects[rendered], agent, task); len(sent) != 1 || sent[0].Prompt.EndToTell != cause {
			return fmt.Errorf("after its render (event %d) the prompts of %s are %+v, want one telling the session its last launch %s",
				rendered, task, sent, cause)
		}
		return nil
	}
}

func TestL32_ARelaunchedWorkerIsSentItsOwedTaskAtReady(t *testing.T) {
	c := l32(t)
	t.Run("the recorded relaunch", c.holds)
	// The old Go gave the relaunched worker nothing at its ready. Here the relaunch forgets how
	// the last launch ended, so the step owes the new session no record of it.
	t.Run("planted fault: the relaunch forgets how the last launch ended", func(t *testing.T) {
		c.rejects(t, func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
			if e.Kind == delivery.EventUp {
				s.Sessions = slices.Clone(s.Sessions)
				for i := range s.Sessions {
					if s.Sessions[i].Agent == e.Up.Agent {
						s.Sessions[i].EndToTell = ""
					}
				}
			}
			return delivery.Step(l, s, e)
		})
	})
}

// L33: run ev/r5-faults of dispatch://INFRA-6532/artifact/confirmed-resend-md, section 1, at
// 91199ea5 (dispatch://INFRA-6532/artifact/r5-faults-run-tar-gz, the planner's lines of
// logs/daemon.log and logs/acc_worker_sub.log). The phase task's first send was acknowledged and
// then refused, which took it back; the daemon died at the next send's prompt call, and again with
// its retry's frame held, whose refusal the shim replayed; the next send's 5-second wait ran out,
// Oh My Pi answered that frame late, a turn started naming no delivery, its result confirmed the
// task, and the task's send that the turn's end had started was written 272 ms later, and the shim
// answered it from its record. Reproduced on the old Go: the two tests of c76a5b369ee9 fail at
// dcea789ac993, its parent.
func l33(t *testing.T) stall {
	const agent, task, owner = "CC196934-1/planner", "outbox:38", "CC196934-1/architect"
	h := newHistory(t)
	h.add(delivery.NewUp(h.at("12:49:57.162"), delivery.Up{Agent: agent, Launch: 1}))
	h.add(delivery.NewFacts(h.at("12:49:57.162"), agent, delivery.Facts{Launch: 1, Ready: true, Sendable: true,
		Recipient: true, Owner: owner, Owners: []string{owner}, Role: "planner"}))
	h.add(delivery.NewTaskReady(h.at("12:49:57.162"), delivery.TaskReady{Task: task, Agent: agent, Run: "CC196934-1:1",
		Role: "planner", Entry: 1, Assignment: delivery.Assignment{Phase: "planning", PhaseAssignment: true, Adopts: true}}))
	h.add(delivery.NewRendered(h.at("12:49:57.266"), delivery.Rendered{Effect: h.effect(delivery.EffectRender, agent), Digest: "d1"}))
	h.add(delivery.NewPrepared(h.at("12:49:57.842"), delivery.Prepared{Effect: h.effect(delivery.EffectPrepare, agent),
		Obs: h.obs(agent), Outcome: delivery.PrepareOK}))
	h.add(delivery.NewPromptAnswer(h.at("12:49:57.844"), delivery.PromptAnswer{Effect: h.effect(delivery.EffectPrompt, agent),
		Obs: h.obs(agent), Outcome: delivery.AnswerAccepted}))
	h.add(delivery.NewLateRefusal(h.at("12:49:58.845"), delivery.LateRefusal{Agent: agent, Launch: 1, Obs: h.obs(agent),
		Task: task, Send: 1}))

	h.add(delivery.NewRendered(h.at("12:50:06.311"), delivery.Rendered{Effect: h.effect(delivery.EffectRender, agent), Digest: "d1"}))
	h.add(delivery.NewPrepared(h.at("12:50:06.576"), delivery.Prepared{Effect: h.effect(delivery.EffectPrepare, agent),
		Obs: h.obs(agent), Outcome: delivery.PrepareOK}))
	// The runner's lane tries a begun effect again after a restart, which was send IYRY, so the
	// shim's replayed refusal of that held frame answers this one effect.
	held := h.effect(delivery.EffectPrompt, agent)
	h.add(delivery.NewBegin(h.at("12:50:06.576"), held))
	h.add(delivery.NewRestart(h.at("12:50:15.482")))
	h.add(delivery.NewConnected(h.at("12:50:18.886"), delivery.Connected{Agent: agent, Launch: 1, Conn: h.connect(agent)}))
	h.add(delivery.NewAgentState(h.at("12:50:18.886"), delivery.AgentState{Effect: h.effect(delivery.EffectAskState, agent),
		Obs: h.obs(agent)}))
	h.add(delivery.NewRestart(h.at("12:50:28.237")))
	h.add(delivery.NewConnected(h.at("12:50:30.428"), delivery.Connected{Agent: agent, Launch: 1, Conn: h.connect(agent)}))
	h.add(delivery.NewPromptAnswer(h.at("12:50:30.428"), delivery.PromptAnswer{Effect: held, Obs: h.obs(agent),
		Outcome: delivery.AnswerRefused}))
	h.add(delivery.NewAgentState(h.at("12:50:31.607"), delivery.AgentState{Effect: h.effect(delivery.EffectAskState, agent),
		Obs: h.obs(agent)}))

	h.add(delivery.NewRendered(h.at("12:50:31.607"), delivery.Rendered{Effect: h.effect(delivery.EffectRender, agent), Digest: "d1"}))
	h.add(delivery.NewPrepared(h.at("12:50:31.867"), delivery.Prepared{Effect: h.effect(delivery.EffectPrepare, agent),
		Obs: h.obs(agent), Outcome: delivery.PrepareOK}))
	lost := h.effect(delivery.EffectPrompt, agent)
	u, _ := taskOf(h.s, agent, task)
	h.add(delivery.NewBegin(h.at("12:50:31.867"), lost))
	h.add(delivery.NewPromptAnswer(h.at("12:50:36.871"), delivery.PromptAnswer{Effect: lost, Outcome: delivery.AnswerLost}))
	h.add(delivery.NewPromptAnswer(h.at("12:50:39.911"), delivery.PromptAnswer{Effect: lost, Obs: h.obs(agent),
		Outcome: delivery.AnswerAccepted}))
	start := h.add(delivery.NewTurnStarted(h.at("12:50:39.917"), delivery.Turn{Agent: agent, Launch: 1, Obs: h.obs(agent)}))
	// The ask the lost answer made was written behind the held frame, so the agent answers it in
	// the turn that frame started.
	h.add(delivery.NewAgentState(h.at("12:50:39.917"), delivery.AgentState{Effect: h.effect(delivery.EffectAskState, agent),
		Obs: h.obs(agent), Streaming: true}))
	h.add(delivery.NewTurnOutcome(h.at("12:50:41.906"), delivery.TurnOutcome{Agent: agent, Launch: 1, Obs: h.obs(agent)}))
	h.add(delivery.NewTurnEnded(h.at("12:50:45.330"), delivery.Turn{Agent: agent, Launch: 1, Obs: h.obs(agent)}))
	resend := h.effect(delivery.EffectPrompt, agent)
	result := h.add(delivery.NewPromptResult(h.at("12:50:45.345"), delivery.PromptResult{Agent: agent, Launch: 1,
		Obs: h.obs(agent), Task: task, Send: u.Inv.LastSend, AgentInvoked: true}))
	h.add(delivery.NewTurnOutcome(h.at("12:50:45.356"), delivery.TurnOutcome{Agent: agent, Launch: 1, Obs: h.obs(agent)}))
	h.add(delivery.NewBegin(h.at("12:50:45.617"), resend))
	h.add(delivery.NewTurnStarted(h.at("12:50:45.619"), delivery.Turn{Agent: agent, Launch: 1, Obs: h.obs(agent),
		Replay: true, Task: task}))
	h.add(delivery.NewPromptAnswer(h.at("12:50:45.620"), delivery.PromptAnswer{Effect: resend, Obs: h.obs(agent),
		Outcome: delivery.AnswerAccepted}))

	rule := noSendAfterConfirmation(agent, task, result)
	return stall{h: h, rule: func(r run) error {
		if by := turnBy(r.states[start], agent); by != "" {
			return fmt.Errorf("the late turn's start (event %d) named %q, want no delivery, as the record has it", start, by)
		}
		return rule(r)
	}}
}

// noSendAfterConfirmation: the result of event result confirms the task and ends it, and from that
// event on no prompt of the task goes out and none of its prompts stays for an executor to claim.
func noSendAfterConfirmation(agent, task string, result int) func(run) error {
	return func(r run) error {
		confirmed := false
		for i := 0; i <= result; i++ {
			confirmed = confirmed || startedIn(r.effects[i], agent, task)
		}
		if !confirmed {
			return fmt.Errorf("by its result (event %d) %s was never confirmed: the result's effects are %+v",
				result, task, r.effects[result])
		}
		prompts := map[core.EffectID]bool{}
		for _, effects := range r.effects {
			for _, f := range promptsOf(effects, agent, task) {
				prompts[f.ID] = true
			}
		}
		for i := result; i < len(r.states); i++ {
			if sent := promptsOf(r.effects[i], agent, task); len(sent) > 0 {
				return fmt.Errorf("event %d (%s) sent %s again (send %d) after its result confirmed it at event %d",
					i, r.events[i].Kind, task, sent[0].Prompt.Send, result)
			}
			for _, p := range r.states[i].Pending {
				if prompts[p.ID] {
					return fmt.Errorf("after event %d (%s) prompt %d of %s is still pending (begun %t), though its result confirmed it at event %d: an executor can still write it",
						i, r.events[i].Kind, p.ID, task, p.Begun, result)
				}
			}
		}
		if _, held := taskOf(r.states[result], agent, task); held || !endedIn(r.effects[result], agent, task) {
			return fmt.Errorf("the result (event %d) did not end %s: effects %+v, tasks %+v",
				result, task, r.effects[result], r.states[result].Tasks)
		}
		return nil
	}
}

func TestL33_NoSendOfADeliveryAfterItsConfirmation(t *testing.T) {
	c := l33(t)
	t.Run("the recorded history", c.holds)
	// The old Go's send, decided at the turn's end, wrote its prompt after the result confirmed
	// and retired the task (c76a5b369ee9). Here the result leaves that send's prompt pending, so
	// its executor's claim, at the moment the old Go wrote it, still finds it.
	t.Run("planted fault: the result leaves the turn end's send pending", func(t *testing.T) {
		c.rejects(t, func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
			next, effects := delivery.Step(l, s, e)
			if e.Kind != delivery.EventPromptResult {
				return next, effects
			}
			for _, p := range s.Pending {
				if p.Kind == delivery.EffectPrompt && !slices.ContainsFunc(next.Pending, func(q delivery.Pending) bool { return q.ID == p.ID }) {
					next.Pending = append(slices.Clone(next.Pending), p)
				}
			}
			slices.SortFunc(next.Pending, func(a, b delivery.Pending) int { return cmp.Compare(a.ID, b.ID) })
			return next, effects
		})
	})
	// The old Go's promptResulted confirmed the task from the result and, the claim still working,
	// sent it again. Here the result confirms the task and keeps it queued.
	t.Run("planted fault: the result confirms the task and keeps it", func(t *testing.T) {
		c.rejects(t, func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
			next, effects := delivery.Step(l, s, e)
			if e.Kind != delivery.EventPromptResult {
				return next, effects
			}
			u, held := taskOf(s, e.PromptResult.Agent, e.PromptResult.Task)
			if _, kept := taskOf(next, u.Agent, u.ID); !held || kept {
				return next, effects
			}
			u.Phase, u.Effect, u.Started = delivery.TaskQueued, 0, true
			i, _ := slices.BinarySearchFunc(next.Tasks, u, func(a, b delivery.Task) int {
				return cmp.Or(cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.Seq, b.Seq))
			})
			next.Tasks = slices.Insert(next.Tasks, i, u)
			return next, effects
		})
	})
	t.Run("planted fault: the result reads as a prompt that ran no turn", func(t *testing.T) {
		c.rejects(t, func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
			if e.Kind == delivery.EventPromptResult {
				e.PromptResult.AgentInvoked = false
			}
			return delivery.Step(l, s, e)
		})
	})
}

// L34: dispatch://INFRA-6532/artifact/confirmed-resend-md, section 2. A turn's start was taken for
// the task's prompt, and an answer then took the prompt back: the turn is not the task's, and its
// end named the task all the same. Each path is one dcea789ac993 fixed in the old Go, driven as its
// own test there drives it (supervise's busyturn_test.go and laterefusal_test.go). Reproduced on
// the old Go: the three tests of dcea789ac993 fail at d5fbe6ea0b30, its parent.
const l34Agent, l34Task = "LEGION-801/reviewer", "T1"

// l34Sent is the reviewer, ready, with the task's prompt sent and not yet answered.
func l34Sent(t *testing.T) *history {
	h := newHistory(t)
	h.add(delivery.NewUp(1000, delivery.Up{Agent: l34Agent, Launch: 1}))
	h.add(delivery.NewFacts(1000, l34Agent, delivery.Facts{Launch: 1, Ready: true, Sendable: true, Recipient: true,
		Owner: "ctl", Owners: []string{"ctl"}, Role: "reviewer"}))
	h.add(delivery.NewTaskReady(2000, delivery.TaskReady{Task: l34Task, Agent: l34Agent, Run: "R1", Role: "reviewer", Entry: 1}))
	h.add(delivery.NewRendered(3000, delivery.Rendered{Effect: h.effect(delivery.EffectRender, l34Agent), Digest: "d"}))
	return h
}

func (h *history) l34Accepted(at core.Time) {
	h.add(delivery.NewPromptAnswer(at, delivery.PromptAnswer{Effect: h.effect(delivery.EffectPrompt, l34Agent),
		Obs: h.obs(l34Agent), Outcome: delivery.AnswerAccepted}))
}

func (h *history) l34Turn(at core.Time, ended bool) int {
	turn := delivery.Turn{Agent: l34Agent, Launch: 1, Obs: h.obs(l34Agent)}
	if ended {
		return h.add(delivery.NewTurnEnded(at, turn))
	}
	return h.add(delivery.NewTurnStarted(at, turn))
}

// turnNamesNoTask: the turn's start (event start) was taken for the task, and from the answer that
// took the task back (event correction) on, the session's turn names no task.
func turnNamesNoTask(start, correction int) func(run) error {
	return func(r run) error {
		if by := turnBy(r.states[start], l34Agent); by != l34Task {
			return fmt.Errorf("the turn's start (event %d) named %q, want %s: the case reaches no turn taken for the task",
				start, by, l34Task)
		}
		for i := correction; i < len(r.states); i++ {
			if by := turnBy(r.states[i], l34Agent); by != "" {
				return fmt.Errorf("after event %d (%s) the session's turn names %q, though the %s of event %d took %s back",
					i, r.events[i].Kind, by, r.events[correction].Kind, correction, l34Task)
			}
		}
		return nil
	}
}

// keepTurnBy is the old Go's correction path: at an event when picks, the session keeps the task
// its turn named.
func keepTurnBy(when func(delivery.State, delivery.Event) bool) leancopy.Step {
	return func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
		next, effects := delivery.Step(l, s, e)
		if !when(s, e) {
			return next, effects
		}
		for i := range next.Sessions {
			if by := turnBy(s, next.Sessions[i].Agent); by != "" && next.Sessions[i].TurnBy == "" {
				next.Sessions[i].TurnBy = by
			}
		}
		return next, effects
	}
}

func TestL34_ACorrectionLeavesTheTurnNamingNoTask(t *testing.T) {
	for _, path := range []struct {
		name  string
		build func(*testing.T) stall
		fault string
		when  func(delivery.State, delivery.Event) bool
	}{{
		// lateRefused: the acknowledged prompt, whose turn's start confirmed the task, is refused
		// late with the agent's busy code.
		name: "lateRefused, a busy late refusal",
		build: func(t *testing.T) stall {
			h := l34Sent(t)
			h.l34Accepted(4000)
			start := h.l34Turn(5000, false)
			correction := h.add(delivery.NewLateRefusal(6000, delivery.LateRefusal{Agent: l34Agent, Launch: 1,
				Obs: h.obs(l34Agent), Task: l34Task, Send: 1, Code: "session_busy"}))
			h.l34Turn(7000, true)
			return stall{h: h, rule: turnNamesNoTask(start, correction)}
		},
		fault: "a late refusal on the live connection leaves the turn's task",
		when: func(s delivery.State, e delivery.Event) bool {
			return e.Kind == delivery.EventLateRefusal && newerObs(s, e.LateRefusal.Agent, e.LateRefusal.Obs)
		},
	}, {
		// refusedElsewhere: a turn not the task's confirmed it, the shim connected again, and it
		// replayed the busy refusal of the prompt from the earlier connection.
		name: "refusedElsewhere, a busy refusal replayed from the earlier connection",
		build: func(t *testing.T) stall {
			h := l34Sent(t)
			h.l34Accepted(4000)
			start := h.l34Turn(5000, false)
			replayed := h.obs(l34Agent)
			h.add(delivery.NewConnected(5500, delivery.Connected{Agent: l34Agent, Launch: 1, Conn: h.connect(l34Agent)}))
			correction := h.add(delivery.NewLateRefusal(6000, delivery.LateRefusal{Agent: l34Agent, Launch: 1,
				Obs: replayed, Task: l34Task, Send: 1, Code: "session_busy"}))
			h.add(delivery.NewAgentState(6100, delivery.AgentState{Effect: h.effect(delivery.EffectAskState, l34Agent),
				Obs: h.obs(l34Agent), Streaming: true}))
			h.l34Turn(7000, true)
			return stall{h: h, rule: turnNamesNoTask(start, correction)}
		},
		fault: "a refusal replayed from an earlier connection leaves the turn's task",
		when: func(s delivery.State, e delivery.Event) bool {
			return e.Kind == delivery.EventLateRefusal && !newerObs(s, e.LateRefusal.Agent, e.LateRefusal.Obs)
		},
	}, {
		// waitedOutAnswer: the acknowledged prompt's wait for its turn ran out and the task went
		// again, a turn's start was taken for it, and the waited-out prompt's result answered busy.
		name: "waitedOutAnswer, the busy result of a prompt whose turn wait ran out",
		build: func(t *testing.T) stall {
			h := l34Sent(t)
			h.l34Accepted(4000)
			h.add(delivery.NewTick(4000 + h.l.TurnBound))
			at := 5000 + h.l.TurnBound
			start := h.l34Turn(at, false)
			correction := h.add(delivery.NewPromptResult(at+1000, delivery.PromptResult{Agent: l34Agent, Launch: 1,
				Obs: h.obs(l34Agent), Task: l34Task, Send: 1, Code: "session_busy"}))
			h.l34Turn(at+2000, true)
			return stall{h: h, rule: turnNamesNoTask(start, correction)}
		},
		fault: "the busy result of a waited-out prompt leaves the turn's task",
		when: func(s delivery.State, e delivery.Event) bool {
			if e.Kind != delivery.EventPromptResult {
				return false
			}
			u, ok := taskOf(s, e.PromptResult.Agent, e.PromptResult.Task)
			return ok && e.PromptResult.Send < u.Inv.LastSend
		},
	}, {
		// refused: a turn started while the prompt was out, and the prompt's own answer was busy.
		name: "refused, the prompt's busy answer",
		build: func(t *testing.T) stall {
			h := l34Sent(t)
			prompt := h.effect(delivery.EffectPrompt, l34Agent)
			start := h.l34Turn(4000, false)
			correction := h.add(delivery.NewPromptAnswer(5000, delivery.PromptAnswer{Effect: prompt, Obs: h.obs(l34Agent),
				Outcome: delivery.AnswerBusy}))
			h.l34Turn(6000, true)
			return stall{h: h, rule: turnNamesNoTask(start, correction)}
		},
		fault: "a busy answer leaves the turn's task",
		when: func(_ delivery.State, e delivery.Event) bool {
			return e.Kind == delivery.EventPromptAnswer && e.PromptAnswer.Outcome == delivery.AnswerBusy
		},
	}} {
		t.Run(path.name, func(t *testing.T) {
			c := path.build(t)
			t.Run("the step", c.holds)
			t.Run("planted fault: "+path.fault, func(t *testing.T) { c.rejects(t, keepTurnBy(path.when)) })
		})
	}
}

// L35: dispatch://INFRA-6532/artifact/sim-speed-md, "The stall the 200-step run found". At
// 398b70c6, seed 20 of TestTheNewsRecordHoldsToWhatTheHolderWasReallyTold fails at 104 steps (the
// run did not quiesce) and passes at 103; d5fbe6ea0b30 then found the model never fired the bound
// a running daemon's clock fires. Its steps are seed20Steps, as its trace
// (LEGION_NEWS_MODEL_TRACE=1) names them.
var seed20Steps = strings.Fields(`
	approve-ask-only sweep approve-ask-only handover root-task approve-ask-only turn-start result
	root-task-result reconcile close-and-reopen tester-provider-error handover turn-start reenter
	root-task approve-changed approve-changed result fail-writes reconcile approve-changed turn-start
	root-task-result hello supersede readmit approve-ask-only approve-ask-only reconcile fail-writes
	approve-ask-only approve-ask-only result turn-start result restart approve-ask-only starts
	approve-ask-only readmit hello turn-start approve-ask-only root-task sweep reconcile
	approve-ask-only approve-ask-only result approve-changed starts reconcile approve-changed
	approve-changed readmit fail-writes approve-ask-only reconcile approve-changed sweep
	approve-ask-only approve-changed approve-ask-only reconcile turn-start close-and-reopen
	approve-ask-only approve-changed reconcile supersede approve-ask-only approve-ask-only
	approve-ask-only approve-changed fail-writes approve-changed reconcile close-and-reopen reconcile
	result turn-start approve-ask-only reconcile hello approve-changed reconcile provider-error sweep
	ladder reconcile turn-start root-task-result result close-and-reopen reconcile starts turn-start
	provider-error ladder turn-start fail-writes provider-error restart`)

const (
	newsReviewer  = "LEGION-801/reviewer"
	newsTester    = "LEGION-801/tester"
	newsArchitect = "LEGION-800/architect"
)

// seed20Gives is the task each step gives an agent, by the id the trace first shows it under: the
// old Go moved a task to a new id at each provider error's take-back, and the core keeps one id.
var seed20Gives = map[int]map[string]string{
	4:  {newsTester: "outbox:30", newsReviewer: "outbox:39"},
	5:  {newsArchitect: "5GT4DUENIXB7MVINEFNHX56ZB6"},
	13: {newsTester: "outbox:76", newsReviewer: "outbox:85"},
	15: {newsReviewer: "outbox:113"},
	16: {newsArchitect: "M4XWIT3O3GVH45HOTX4SH7O7DT"},
	26: {newsReviewer: "model:26"},
	39: {newsReviewer: "outbox:185"},
	45: {newsArchitect: "6KV2G4HHYMCNC4QRE2SK2S5OCU"},
	52: {newsReviewer: "outbox:244"},
	71: {newsReviewer: "model:71"},
	97: {newsReviewer: "outbox:368"},
}

// seed20Reviewer is what the trace says the reviewer's claim holds after each step from..to: the
// task it holds, and whether that task was not sent yet (queued), sent and not started (accepted),
// or confirmed by its turn (running). Every other step leaves it holding nothing.
var seed20Reviewer = []struct {
	from, to int
	task     string
	phase    delivery.TaskPhase
}{
	{4, 6, "outbox:39", delivery.TaskAccepted}, {7, 7, "outbox:39", delivery.TaskRunning},
	{13, 13, "outbox:85", delivery.TaskAccepted}, {14, 14, "outbox:85", delivery.TaskRunning},
	{15, 18, "outbox:113", delivery.TaskQueued}, {19, 22, "outbox:113", delivery.TaskAccepted},
	{23, 25, "outbox:113", delivery.TaskRunning}, {26, 33, "model:26", delivery.TaskQueued},
	{34, 34, "model:26", delivery.TaskAccepted}, {35, 35, "model:26", delivery.TaskRunning},
	{39, 42, "outbox:185", delivery.TaskAccepted}, {43, 49, "outbox:185", delivery.TaskRunning},
	{52, 65, "outbox:244", delivery.TaskAccepted}, {66, 70, "outbox:244", delivery.TaskRunning},
	{71, 80, "model:71", delivery.TaskQueued}, {81, 81, "model:71", delivery.TaskAccepted},
	{82, 87, "model:71", delivery.TaskRunning}, {88, 89, "model:71", delivery.TaskQueued},
	{90, 91, "model:71", delivery.TaskAccepted}, {92, 93, "model:71", delivery.TaskRunning},
	{97, 97, "outbox:368", delivery.TaskAccepted}, {98, 98, "outbox:368", delivery.TaskRunning},
	{99, 99, "outbox:368", delivery.TaskQueued}, {100, 100, "outbox:368", delivery.TaskAccepted},
	{101, 102, "outbox:368", delivery.TaskRunning},
}

// news is the delivery core's side of the news model's run: the sessions and tasks of its three
// agents. The model's steps on the design record (approvals, reconciles, sweeps, re-admissions)
// give no agent a task, and a refusal of claim writes (fail-writes) shows only if a restart comes
// before the write lands, which step 104 is.
type news struct {
	h      *history
	now    core.Time
	up     map[string]bool
	inTurn map[string]bool
	turn   map[string]string
	run    int
	entry  map[string]int64
}

func (m *news) connect(agent, role, owner string) {
	m.up[agent] = true
	m.h.add(delivery.NewUp(m.now, delivery.Up{Agent: agent, Launch: 1}))
	f := delivery.Facts{Launch: 1, Ready: true, Sendable: true, Recipient: true, Owner: owner, Role: role}
	if owner != "operator" {
		f.Owners = []string{owner}
	}
	m.h.add(delivery.NewFacts(m.now, agent, f))
}

func (m *news) ready(agent, id, role string) {
	m.entry[agent]++
	m.h.add(delivery.NewTaskReady(m.now, delivery.TaskReady{Task: id, Agent: agent, Run: fmt.Sprintf("run-%d", m.run),
		Role: role, Entry: m.entry[agent]}))
}

// sent answers the step's send to agent as the model's fake connection does: each prompt taken at
// once.
func (m *news) sent(agent string) {
	if id, ok := m.h.awaited(delivery.EffectRender, agent); ok {
		m.h.add(delivery.NewRendered(m.now, delivery.Rendered{Effect: id, Digest: "d"}))
	}
	if id, ok := m.h.awaited(delivery.EffectPrompt, agent); ok {
		m.h.add(delivery.NewPromptAnswer(m.now, delivery.PromptAnswer{Effect: id, Obs: m.h.obs(agent),
			Outcome: delivery.AnswerAccepted}))
	}
}

func (m *news) withdraw(agent string) {
	for _, u := range m.h.s.Tasks {
		if u.Agent == agent && u.Withdrawn == "" {
			m.h.add(delivery.NewTaskWithdrawn(m.now, agent, u.ID, "the model's next task replaces it"))
		}
	}
}

func (m *news) start(agent string) {
	m.turn[agent] = ""
	for _, u := range m.h.s.Tasks {
		if u.Agent == agent && u.Phase == delivery.TaskAccepted {
			m.turn[agent] = u.ID
		}
	}
	m.inTurn[agent] = true
	m.h.add(delivery.NewTurnStarted(m.now, delivery.Turn{Agent: agent, Launch: 1, Obs: m.h.obs(agent)}))
}

func (m *news) end(agent string, overloaded bool) {
	id := m.turn[agent]
	u, _ := taskOf(m.h.s, agent, id)
	m.h.add(delivery.NewTurnEnded(m.now, delivery.Turn{Agent: agent, Launch: 1, Obs: m.h.obs(agent)}))
	if id != "" {
		r := delivery.PromptResult{Agent: agent, Launch: 1, Obs: m.h.obs(agent), Task: id, Send: u.Inv.LastSend, AgentInvoked: true}
		if overloaded {
			r.Failed, r.HTTPStatus, r.Code = true, 529, "overloaded_error"
		}
		m.h.add(delivery.NewPromptResult(m.now, r))
	}
	m.turn[agent], m.inTurn[agent] = "", false
	m.sent(agent)
}

// hello is a new connection of agent's session, and the answer to the step's ask of its activity.
func (m *news) hello(agent string) {
	m.h.add(delivery.NewConnected(m.now, delivery.Connected{Agent: agent, Launch: 1, Conn: m.h.connect(agent)}))
	m.h.add(delivery.NewAgentState(m.now, delivery.AgentState{Effect: m.h.effect(delivery.EffectAskState, agent),
		Obs: m.h.obs(agent), Streaming: m.inTurn[agent]}))
}

func (m *news) restart() int {
	at := m.h.add(delivery.NewRestart(m.now))
	for _, agent := range []string{newsReviewer, newsTester, newsArchitect} {
		if m.up[agent] {
			m.hello(agent)
		}
	}
	return at
}

func (m *news) step(k int, name string) {
	m.now += 1000
	gives := seed20Gives[k]
	switch name {
	case "handover":
		m.run++
		m.withdraw(newsTester)
		m.ready(newsTester, gives[newsTester], "tester")
		if !m.up[newsTester] {
			m.connect(newsTester, "tester", newsArchitect)
		}
		m.sent(newsTester)
		m.start(newsTester)
		m.ready(newsReviewer, gives[newsReviewer], "reviewer")
		m.sent(newsReviewer)
	case "reenter":
		m.run++
		m.withdraw(newsReviewer)
		m.ready(newsReviewer, gives[newsReviewer], "reviewer")
	case "supersede":
		m.withdraw(newsReviewer)
		m.h.add(delivery.NewTaskReady(m.now, delivery.TaskReady{Task: gives[newsReviewer], Agent: newsReviewer,
			Run: fmt.Sprintf("run-%d", m.run), Role: "reviewer"}))
	case "starts":
		m.ready(newsReviewer, gives[newsReviewer], "reviewer")
		m.sent(newsReviewer)
	case "root-task":
		if m.up[newsArchitect] {
			m.start(newsArchitect)
		}
		m.ready(newsArchitect, gives[newsArchitect], "architect")
		if m.up[newsArchitect] {
			m.end(newsArchitect, false)
		} else {
			m.connect(newsArchitect, "architect", "operator")
			m.sent(newsArchitect)
		}
		m.start(newsArchitect)
	case "root-task-result":
		m.end(newsArchitect, false)
	case "turn-start":
		m.start(newsReviewer)
	case "result":
		m.end(newsReviewer, false)
	case "provider-error":
		m.end(newsReviewer, true)
	case "tester-provider-error":
		m.end(newsTester, true)
	case "ladder":
		for _, u := range m.h.s.Tasks {
			if u.Agent == newsReviewer && u.Phase == delivery.TaskQueued {
				m.now = max(m.now, u.SendAt)
			}
		}
		m.h.add(delivery.NewTick(m.now))
		m.sent(newsReviewer)
	case "hello":
		m.hello(newsReviewer)
	case "restart":
		m.restart()
	}
}

// reviewerHolds is the reviewer's newest task not withdrawn, as the old Go's claim held one.
func reviewerHolds(s delivery.State) (string, delivery.TaskPhase) {
	id, phase := "", delivery.TaskPhase("")
	for _, u := range s.Tasks {
		if u.Agent == newsReviewer && u.Withdrawn == "" {
			id, phase = u.ID, u.Phase
		}
	}
	return id, phase
}

// l35 is seed20Steps through step 102. Step 103's provider error is its own fork, since the
// store refused its writes (fail-writes, step 102): step 104's restart reads the state the last
// landed write left, while the agent's turn did end. Then the core's alarm, which a running
// daemon's clock fires by itself.
func l35(t *testing.T) (c stall, refused *history, restart int) {
	m := &news{h: newHistory(t), up: map[string]bool{}, inTurn: map[string]bool{}, turn: map[string]string{},
		entry: map[string]int64{}}
	m.connect(newsReviewer, "reviewer", newsArchitect)
	for k := 1; k <= 102; k++ {
		m.step(k, seed20Steps[k-1])
		wantTask, wantPhase := "", delivery.TaskPhase("")
		for _, r := range seed20Reviewer {
			if r.from <= k && k <= r.to {
				wantTask, wantPhase = r.task, r.phase
			}
		}
		if task, phase := reviewerHolds(m.h.s); task != wantTask || phase != wantPhase {
			t.Fatalf("after step %d (%s) the reviewer holds %q %s, want %q %s as the trace has it; tasks %+v",
				k, seed20Steps[k-1], task, phase, wantTask, wantPhase, m.h.s.Tasks)
		}
	}
	f := *m
	f.h, f.inTurn, f.turn = m.h.fork(), maps.Clone(m.inTurn), maps.Clone(m.turn)
	f.step(103, seed20Steps[102])
	m.now, m.inTurn, m.turn = f.now+1000, f.inTurn, f.turn
	restart = m.restart()
	m.h.add(delivery.NewTick(m.h.s.Alarm))
	return stall{h: m.h, rule: sentAgainAfterRestart(newsReviewer, seed20Gives[97][newsReviewer], restart)}, f.h, restart
}

// sentAgainAfterRestart: before the restart (event restart) agent holds the task confirmed and
// running, and after it the step keeps the task and sends it again.
func sentAgainAfterRestart(agent, task string, restart int) func(run) error {
	return func(r run) error {
		if u, ok := taskOf(r.states[restart-1], agent, task); !ok || !u.Started || u.Phase != delivery.TaskRunning {
			return fmt.Errorf("before the restart (event %d) %s holds %+v, want %s confirmed and running, as the trace has it",
				restart, agent, u, task)
		}
		for i := restart; i < len(r.states); i++ {
			if _, ok := taskOf(r.states[i], agent, task); !ok {
				return fmt.Errorf("event %d (%s) dropped %s after the restart (event %d)", i, r.events[i].Kind, task, restart)
			}
			if len(promptsOf(r.effects[i], agent, task)) > 0 {
				return nil
			}
		}
		u, _ := taskOf(r.states[len(r.states)-1], agent, task)
		return fmt.Errorf("after the restart (event %d) %s was never sent again: it ends %s, doubt %t, deadline %d, at %d",
			restart, task, u.Phase, u.Doubt, u.Deadline, r.states[len(r.states)-1].Now)
	}
}

// owedAgainAfterRestart: once the task leaves its turn's confirmation after the restart (event
// restart), an open deliver obligation carries it.
func owedAgainAfterRestart(agent, task string, restart int) func(run) error {
	return func(r run) error {
		for i := restart; i < len(r.states); i++ {
			u, ok := taskOf(r.states[i], agent, task)
			if !ok || u.Phase == delivery.TaskRunning {
				continue
			}
			if !carried(r.states[i], agent, task) {
				return fmt.Errorf("at event %d (%s), after the restart (event %d), %s is %s again and no open deliver obligation carries it: owed %+v",
					i, r.events[i].Kind, restart, task, u.Phase, r.states[i].Owed)
			}
			return nil
		}
		return fmt.Errorf("after the restart (event %d) %s never left its turn's confirmation", restart, task)
	}
}

func TestL35_AConfirmedTaskIsOwedAgainAfterTheRestart(t *testing.T) {
	c, refused, restart := l35(t)
	t.Run("the seed prefix: the task is sent again", func(t *testing.T) {
		c.holds(t)
		if !leancopy.Linked() {
			return
		}
		if err := refused.compare(delivery.Step); err != nil {
			t.Fatalf("the copy differs on step 103, whose writes the store refused: %v", err)
		}
	})
	t.Run("the seed prefix: the task is owed again", func(t *testing.T) {
		if err := owedAgainAfterRestart(newsReviewer, seed20Gives[97][newsReviewer], restart)(replay(delivery.Step, c.h)); err != nil {
			t.Fatal(err)
		}
	})
	// The old Go's restored machine held the confirmed task a provider error had taken back, the
	// take-back's write refused, with no timer that ended the wait. Here the restart leaves such a
	// task in flight undoubted, with no deadline.
	t.Run("planted fault: the restart arms no bound on a confirmed task", func(t *testing.T) {
		c.rejects(t, func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
			next, effects := delivery.Step(l, s, e)
			if e.Kind == delivery.EventRestart {
				for i := range next.Tasks {
					if next.Tasks[i].Doubt && next.Tasks[i].ProviderErrors > 0 {
						next.Tasks[i].Doubt, next.Tasks[i].Deadline = false, 0
					}
				}
			}
			return next, effects
		})
	})
}
