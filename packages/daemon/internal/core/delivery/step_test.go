package delivery

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// stepper is Step, or Step wrapped to plant a fault.
type stepper func(Limits, State, Event) (State, []Effect)

// step is one event of a sequence and the whole state and effect list Step answers it with.
type step struct {
	event   Event
	state   State
	effects []Effect
}

// sequence is one table case: control names the fault planted in Step that the case fails on.
type sequence struct {
	name    string
	control string
	start   State
	steps   []step
}

// table is a group of cases and the fault its control test plants by wrapping Step: at least one
// case of the table must tell the wrapped Step from Step.
type table struct {
	name   string
	cases  func() []sequence
	plants string
	fault  func(stepper) stepper
}

func tables() []table {
	return []table{
		{name: "sends", cases: sends, plants: "a resend opens a new invocation", fault: resendInNewInvocation},
		{name: "turns", cases: turns, plants: "restart is applied as a tick", fault: restartIgnored},
		{name: "requeues", cases: requeues, plants: "a down never cuts the turn it ends", fault: downNeverCuts},
		{name: "withdrawals", cases: withdrawals, plants: "every moot effect is dropped", fault: dropMoots},
		{name: "obligations", cases: obligations, plants: "every open effect is emitted twice", fault: openTwice},
		{name: "work points", cases: workPoints, plants: "a work point is applied as a tick", fault: workPointIgnored},
		{name: "notices", cases: notices, plants: "every need effect is dropped", fault: dropNeeds},
		{name: "activity", cases: activity, plants: "every replace effect is dropped", fault: dropReplaces},
	}
}

func TestStep(t *testing.T) {
	t.Parallel()
	for _, tb := range tables() {
		for _, c := range tb.cases() {
			t.Run(tb.name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				if d := firstDifference(Step, c); d != "" {
					t.Errorf("%s\nthis case catches: %s", d, c.control)
				}
			})
		}
	}
}

func TestEachTableCatchesTheFaultItsControlPlants(t *testing.T) {
	t.Parallel()
	for _, tb := range tables() {
		t.Run(tb.name, func(t *testing.T) {
			t.Parallel()
			planted := tb.fault(Step)
			for _, c := range tb.cases() {
				if firstDifference(planted, c) != "" {
					return
				}
			}
			t.Errorf("no case of table %s tells Step from Step with the fault: %s", tb.name, tb.plants)
		})
	}
}

// firstDifference runs c's events through step and returns the first difference from c's states
// and effects, or "" when there is none. It also fails a step that changed the state it was given.
func firstDifference(step stepper, c sequence) string {
	s := c.start
	for i, st := range c.steps {
		given := clone(s)
		got, effects := step(limits(), s, st.event)
		if !reflect.DeepEqual(s, given) {
			return fmt.Sprintf("event %d (%s) changed the state Step was given", i+1, st.event.Kind)
		}
		if !reflect.DeepEqual(got, st.state) {
			return fmt.Sprintf("after event %d (%s) the state is\n%s\nwant\n%s", i+1, st.event.Kind, encoded(got), encoded(st.state))
		}
		if !reflect.DeepEqual(effects, st.effects) {
			return fmt.Sprintf("event %d (%s) emitted\n%s\nwant\n%s", i+1, st.event.Kind, encoded(effects), encoded(st.effects))
		}
		s = st.state
	}
	return ""
}

func resendInNewInvocation(step stepper) stepper {
	return func(l Limits, s State, e Event) (State, []Effect) {
		next, effects := step(l, s, e)
		for i, eff := range effects {
			if eff.Kind == EffectPrompt && eff.Prompt.Send > eff.Prompt.Invocation {
				effects[i].Prompt.Invocation = eff.Prompt.Send
			}
		}
		return next, effects
	}
}

const (
	hour = 60 * minute

	agentA = "LEG-7/implementer"
	agentB = "LEG-7/tester"
	owner  = "LEG-1/architect"
	ctl    = "controller"
	taskA  = "outbox-delivery:41"
	taskB  = "outbox-delivery:42"
	runA   = "run-1"
)

func limits() Limits {
	l := Defaults()
	l.StallBounds = []RoleBound{{Role: "implementer", Bound: hour}}
	return l
}

func clone(s State) State {
	data, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	var c State
	if err := json.Unmarshal(data, &c); err != nil {
		panic(err)
	}
	return c
}

func encoded(v any) string {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err)
	}
	return string(data)
}

func with(s State, change func(*State)) State {
	c := clone(s)
	change(&c)
	return c
}

func readyFacts(role string, launch int64) Facts {
	return Facts{Launch: launch, Ready: true, Sendable: true, Recipient: true, Owner: owner, Owners: []string{owner}, Role: role}
}

// idle is agent's session up on launch, idle, with its facts known: ready and sendable.
func idle(agent, role string, launch int64) Session {
	return Session{Agent: agent, Known: true, Facts: readyFacts(role, launch), Launch: launch, Up: true, Activity: ActivityIdle,
		Told: Work{Quiet: true}}
}

func assignment() Assignment {
	return Assignment{Phase: "implementing", Generation: 3, Entry: 1}
}

func readyA() TaskReady {
	return TaskReady{Task: taskA, Agent: agentA, Run: runA, Role: "implementer", Entry: 1, Assignment: assignment()}
}

// queuedA is taskA as task_ready adds it, the first task the state holds.
func queuedA() Task {
	return Task{ID: taskA, Agent: agentA, Seq: 1, Run: runA, Role: "implementer", Entry: 1, Assignment: assignment(), Phase: TaskQueued}
}

// idleA is agentA up on launch 1 and idle, holding nothing.
func idleA() State {
	return State{Now: 1000, Sessions: []Session{idle(agentA, "implementer", 1)}}
}

// renderingA is idleA once taskA came at 2000: its deliver obligation opened (effect 1, episode
// 1), its first invocation rendering (effect 2), and agentA's work told (effect 3).
func renderingA() State {
	return with(idleA(), func(s *State) {
		s.Now = 2000
		s.LastEffect, s.LastSeq, s.LastEpisode = 3, 1, 1
		s.Sessions[0].Entries = []RoleEntry{{Role: "implementer", Given: 1}}
		s.Sessions[0].Told = Work{Busy: true, Owes: true}
		u := queuedA()
		u.Phase, u.Inv, u.Effect = TaskRendering, Invocation{ID: 1, Launch: 1}, 2
		s.Tasks = []Task{u}
		s.Owed = []Owed{owedDeliver(taskA, 1, taskA)}
		s.Pending = []Pending{{ID: 2, Kind: EffectRender}}
	})
}

func readiedA() []Effect {
	return []Effect{openDeliver(1, taskA, 1, core.DeliverBound), render(2, agentA, taskA, 1),
		work(3, agentA, Work{Busy: true, Owes: true})}
}

// promptingA is renderingA once its render answered digest d1 at 2200: send 1 of invocation 1 in
// flight (effect 4).
func promptingA() State {
	return with(renderingA(), func(s *State) {
		s.Now, s.LastEffect = 2200, 4
		u := &s.Tasks[0]
		u.Phase, u.Sends, u.Effect = TaskPrompting, 1, 4
		u.Inv.Rendered, u.Inv.Digest, u.Inv.LastSend = true, "d1", 1
		s.Pending = []Pending{{ID: 4, Kind: EffectPrompt}}
	})
}

func promptA(id core.EffectID, launch, invocation, send int64, digest string) Effect {
	return Effect{ID: id, Kind: EffectPrompt, Prompt: Prompt{Agent: agentA, Launch: launch, Task: taskA, Invocation: invocation,
		Send: send, Digest: digest}}
}

// openDeliver, closeDeliver and owedDeliver name a deliver record of agentA's task, the agent every
// table's deliver records belong to.
func openDeliver(id core.EffectID, task string, episode int64, b core.Bound) Effect {
	return Effect{ID: id, Kind: EffectOpen, Open: core.Open{Kind: KindDeliver, Subject: deliverSubject(agentA, task), Episode: episode,
		Owner: owner, WorkLimit: b}}
}

func closeDeliver(id core.EffectID, task string, episode int64) Effect {
	return Effect{ID: id, Kind: EffectClose, Close: core.Close{Kind: KindDeliver, Subject: deliverSubject(agentA, task), Episode: episode,
		Outcome: "started"}}
}

// owedDeliver is the record of agentA's task, carried by agentA's task carrier.
func owedDeliver(task string, episode int64, carrier string) Owed {
	return Owed{Kind: KindDeliver, Subject: deliverSubject(agentA, task), Episode: episode, Carrier: deliverSubject(agentA, carrier)}
}

func render(id core.EffectID, agent, task string, invocation int64) Effect {
	return Effect{ID: id, Kind: EffectRender, Render: TaskInvocation{Agent: agent, Task: task, Invocation: invocation}}
}

func started(id core.EffectID, agent, task string, invocation int64) Effect {
	return Effect{ID: id, Kind: EffectTaskStarted, Task: TaskInvocation{Agent: agent, Task: task, Invocation: invocation}}
}

func ended(id core.EffectID, agent, task string, invocation int64, completed bool, a Assignment) Effect {
	return Effect{ID: id, Kind: EffectTaskEnded, TaskEnded: TaskEnded{Agent: agent, Task: task, Invocation: invocation, Completed: completed, Assignment: a}}
}

func work(id core.EffectID, agent string, w Work) Effect {
	return Effect{ID: id, Kind: EffectWork, Agent: agent, Work: w}
}

func alarm(id core.EffectID, at core.Time) Effect {
	return Effect{ID: id, Kind: EffectAlarm, At: at}
}

func ran(send int64, obs Obs) PromptResult {
	return PromptResult{Agent: agentA, Launch: 1, Obs: obs, Task: taskA, Send: send, AgentInvoked: true, Completed: true}
}

// acceptedA is promptingA once send 1 was accepted at 2300, at frame 5 of connection 1: the turn
// wait runs to 2300 + TurnBound, the alarm armed there (effect 5).
func acceptedA() State {
	return with(promptingA(), func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2300, 5, 2300+2*minute
		s.Sessions[0].Seen = Obs{Conn: 1, Frame: 5}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Deadline, u.Inv.Accepted = TaskAccepted, 0, 2300+2*minute, true
		s.Pending = nil
	})
}

// resentA is acceptedA once its turn wait ran out at 2300 + TurnBound with no turn: the prompt
// failure charged, and send 2 of the same invocation in flight (effect 6).
func resentA() State {
	return with(acceptedA(), func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2300+2*minute, 7, 0
		s.Sessions[0].PromptFailures = 1
		u := &s.Tasks[0]
		u.Phase, u.Sends, u.Effect, u.Inv.LastSend = TaskPrompting, 2, 6, 2
		s.Pending = []Pending{{ID: 6, Kind: EffectPrompt}}
	})
}

func sends() []sequence {
	acceptedA := acceptedA()
	resent := resentA()
	reaccepted := with(resent, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 3000+2*minute, 8, 3000+4*minute
		s.Sessions[0].Seen = Obs{Conn: 1, Frame: 7}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Deadline = TaskAccepted, 0, 3000+4*minute
		s.Pending = nil
	})
	done := with(reaccepted, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 4000+2*minute, 13, 0
		s.Sessions[0].Seen = Obs{Conn: 1, Frame: 8}
		s.Sessions[0].Entries = []RoleEntry{{Role: "implementer", Given: 1, Served: 1}}
		s.Sessions[0].Told = Work{Quiet: true}
		s.Tasks, s.Owed = nil, nil
	})

	// busyB is agentB of the same issue in a turn of its own, with nothing of its own owed.
	busyB := func(s *State) {
		b := idle(agentB, "tester", 1)
		b.Activity, b.Turn, b.TurnAt, b.LastStep = ActivityTurn, 1, 500, 500
		b.Told = Work{Busy: true, Owes: true}
		s.Sessions = append(s.Sessions, b)
	}

	return []sequence{
		{
			name: "a resend after the turn wait runs out keeps the task id and invocation, and the task starts and ends once",
			control: "expiry 6 closes the invocation, so the resend renders again under invocation 3; or the late result " +
				"of send 1 is judged stale by its send number alone",
			start: idleA(),
			steps: []step{
				{NewTaskReady(2000, readyA()), renderingA(), readiedA()},
				{NewRendered(2200, Rendered{Effect: 2, Digest: "d1"}), promptingA(), []Effect{promptA(4, 1, 1, 1, "d1")}},
				{NewPromptAnswer(2300, PromptAnswer{Effect: 4, Obs: Obs{Conn: 1, Frame: 5}, Outcome: AnswerAccepted}), acceptedA,
					[]Effect{alarm(5, 2300+2*minute)}},
				{NewTick(2300 + 2*minute), resent, []Effect{promptA(6, 1, 1, 2, "d1"), alarm(7, 0)}},
				{NewPromptAnswer(3000+2*minute, PromptAnswer{Effect: 6, Obs: Obs{Conn: 1, Frame: 7}, Outcome: AnswerAccepted}), reaccepted,
					[]Effect{alarm(8, 3000+4*minute)}},
				{NewPromptResult(4000+2*minute, ran(1, Obs{Conn: 1, Frame: 8})), done, []Effect{
					closeDeliver(9, taskA, 1), started(10, agentA, taskA, 1), ended(11, agentA, taskA, 1, true, assignment()),
					work(12, agentA, Work{Quiet: true}), alarm(13, 0)}},
				{NewPromptResult(5000+2*minute, ran(2, Obs{Conn: 1, Frame: 9})), with(done, func(s *State) { s.Now = 5000 + 2*minute }), nil},
			},
		},
		{
			name:    "a ready task goes to its idle agent at once while another agent of the issue is in a turn",
			control: "a send waits while any session of the project is in a turn",
			start:   with(idleA(), busyB),
			steps: []step{
				{NewTaskReady(2000, readyA()), with(renderingA(), busyB), readiedA()},
				{NewRendered(2200, Rendered{Effect: 2, Digest: "d1"}), with(promptingA(), busyB), []Effect{promptA(4, 1, 1, 1, "d1")}},
			},
		},
	}
}
