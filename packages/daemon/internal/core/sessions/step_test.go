package sessions

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const (
	issueKey = "LEG-7"
	impl     = "LEG-7/implementer"
	tester   = "LEG-7/tester"
	arch     = "LEG-1/architect"
	ctlKey   = "controller"
	podName  = "pod-7"
)

type stepFunc func(Limits, State, Event) (State, []Effect)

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
	limits  Limits
	start   State
	steps   []step
}

// link is one event and what it changes in the state the step before it answered: the step's
// state is that state with Now at the event's time, LastEffect at the last effect's id, Alarm at
// any alarm effect's time, and change applied.
type link struct {
	event   Event
	change  func(*State)
	effects []Effect
}

func chain(start State, links ...link) []step {
	s := start
	var steps []step
	for _, l := range links {
		next := with(s, func(n *State) {
			n.Now = l.event.At
			if len(l.effects) > 0 {
				n.LastEffect = l.effects[len(l.effects)-1].ID
			}
			for _, e := range l.effects {
				if e.Kind == EffectAlarm {
					n.Alarm = e.At
				}
			}
			if l.change != nil {
				l.change(n)
			}
		})
		steps = append(steps, step{event: l.event, state: next, effects: l.effects})
		s = next
	}
	return steps
}

func seq(name, control string, limits Limits, start State, links ...link) sequence {
	return sequence{name: name, control: control, limits: limits, start: start, steps: chain(start, links...)}
}

// firstDifference runs c's events through step from c's start and answers the first way an answer
// differs from c's, or "" where none does.
func firstDifference(run stepFunc, c sequence) string {
	s := c.start
	for i, st := range c.steps {
		given := copied(s)
		got, effects := run(c.limits, s, st.event)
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

type table struct {
	name  string
	cases []sequence
}

func tables() []table {
	return []table{
		{"lifecycle", lifecycleSequences()},
		{"line", lineSequences()},
		{"ops", opSequences()},
		{"waits", waitSequences()},
		{"work point", workPointSequences()},
	}
}

func TestStep(t *testing.T) {
	t.Parallel()
	for _, tb := range tables() {
		for _, c := range tb.cases {
			t.Run(tb.name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				if d := firstDifference(Step, c); d != "" {
					t.Errorf("%s\nthis case catches: %s", d, c.control)
				}
			})
		}
	}
}

// plant is Step with one fault planted, named by fault.
type plant struct {
	fault string
	run   stepFunc
}

// requireCaught fails for each plant that no case of cases tells apart from Step.
func requireCaught(t *testing.T, cases []sequence, plants []plant) {
	t.Helper()
	for _, p := range plants {
		caught := false
		for _, c := range cases {
			if firstDifference(p.run, c) != "" {
				caught = true
				break
			}
		}
		if !caught {
			t.Errorf("no case tells Step apart from a Step that %s", p.fault)
		}
	}
}

// dropping is Step with every effect of kind left out of its answer.
func dropping(kind EffectKind) plant {
	return plant{fault: "drops every " + string(kind) + " effect", run: func(l Limits, s State, e Event) (State, []Effect) {
		got, effects := Step(l, s, e)
		return got, slices.DeleteFunc(effects, func(x Effect) bool { return x.Kind == kind })
	}}
}

// opensWithoutLimit runs every table's events through run, each from its case's start, and answers
// how many opens run emitted and the ones whose WorkLimit is "" and whose Until is 0.
func opensWithoutLimit(run stepFunc) (int, []Effect) {
	opens := 0
	var bad []Effect
	for _, tb := range tables() {
		for _, c := range tb.cases {
			s := c.start
			for _, st := range c.steps {
				var effects []Effect
				s, effects = run(c.limits, s, st.event)
				for _, e := range effects {
					if e.Kind != EffectOpen {
						continue
					}
					opens++
					if e.Open.WorkLimit == "" && e.Open.Until == 0 {
						bad = append(bad, e)
					}
				}
			}
		}
	}
	return opens, bad
}

func TestNoOpenLacksBothAWorkLimitAndAnUntil(t *testing.T) {
	t.Parallel()
	opens, bad := opensWithoutLimit(Step)
	if opens == 0 {
		t.Fatal("the tables' events made Step emit no open at all, so this check read nothing")
	}
	for _, e := range bad {
		t.Errorf("open %s names neither a work limit nor an Until", encoded(e))
	}
	untimed := func(l Limits, s State, e Event) (State, []Effect) {
		got, effects := Step(l, s, e)
		for i := range effects {
			effects[i].Open.Until = 0
		}
		return got, effects
	}
	if _, planted := opensWithoutLimit(untimed); len(planted) == 0 {
		t.Error("the check finds nothing in a Step whose opens carry no Until")
	}
}

func copied(s State) State {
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
	c := copied(s)
	change(&c)
	return c
}

func agentIn(s *State, key string) *Agent {
	for i := range s.Agents {
		if s.Agents[i].Key == key {
			return &s.Agents[i]
		}
	}
	panic("no agent " + key)
}

func workflowIssue() Issue {
	return Issue{Key: issueKey, Status: Workflow, Admission: 5, Rank: 1, Owners: []string{arch}, Pod: podName,
		PodUID: "uid-1", Volume: "vol-1", Epoch: 1}
}

func podlessIssue() Issue {
	i := workflowIssue()
	i.Pod, i.PodUID, i.Volume = "", "", ""
	return i
}

func stepWant() []Want { return []Want{{Reason: ReasonStep, Ref: "a"}} }

func conv1() Conversation {
	return Conversation{Session: "s1", File: "f1", Profile: "p1", Born: 1500}
}

func target1() Target { return Target{Pod: podName, PodUID: "uid-1", Volume: "vol-1"} }

// target2 is the pod LEG-7's pod was made again as.
func target2() Target { return Target{Pod: podName, PodUID: "uid-2", Volume: "vol-2"} }

func manifest1() []SavedCopy { return []SavedCopy{{Ref: "refs/legion/LEG-7/2", Commit: "c1"}} }

func implAgent() Agent {
	return Agent{Key: impl, Issue: issueKey, Role: "implementer", Backend: "omp", Profile: "p1", Wants: stepWant(), Proc: ProcDown}
}

func controllerAgent() Agent {
	return Agent{Key: ctlKey, Role: "controller", Backend: "omp", Profile: "pc", Wants: []Want{{Reason: ReasonController}}, Proc: ProcDown}
}

// implFacts is the implementer's facts at launch: a recipient, owned by the issue's architect, not
// ready, with change applied.
func implFacts(launch int64, change func(*Facts)) Facts {
	f := Facts{Launch: launch, Recipient: true, Owner: arch, Owners: []string{arch}, Role: "implementer"}
	if change != nil {
		change(&f)
	}
	return f
}

func readyFacts(launch int64) Facts {
	return implFacts(launch, func(f *Facts) { f.Ready, f.Sendable = true, true })
}

func testerFacts(launch int64) Facts {
	return Facts{Launch: launch, Recipient: true, Owner: arch, Owners: []string{arch}, Role: "tester"}
}

func ctlFacts(launch int64, change func(*Facts)) Facts {
	f := Facts{Launch: launch, Recipient: true, Controller: true, Owner: "operator", Role: "controller"}
	if change != nil {
		change(&f)
	}
	return f
}

// launched is LEG-7 once its implementer, desired at 1000, was granted launch 1 of mode with the
// conversation conv: its start pending and the pod's starting hold its own.
func launched(conv Conversation, mode string) State {
	a := implAgent()
	a.Proc, a.Launch, a.Effect, a.Deadline, a.Mode, a.OwedSince = ProcLaunching, 1, 1, 361000, mode, 1000
	a.Conversation = conv
	a.Told = implFacts(1, nil)
	return State{Now: 1000, Alarm: 361000, LastEffect: 3, LastSeq: 1, Issues: []Issue{workflowIssue()}, Agents: []Agent{a},
		Holds:   []PodHold{{Pod: podName, Agent: impl, Launch: 1, Phase: HoldStarting}},
		Pending: []Pending{{ID: 1, Kind: EffectStartSession}}}
}

// readyImpl is LEG-7 with its implementer ready on launch 1, as the delivery core last told its
// work w.
func readyImpl(w Work) State {
	a := implAgent()
	a.Proc, a.Launch, a.Pod, a.Effect, a.Mode, a.Plugin = ProcReady, 1, podName, 1, ModeSpawn, 50
	a.Conversation, a.Work, a.Told = conv1(), w, readyFacts(1)
	return State{Now: 40000, LastEffect: 9, LastSeq: 1, Issues: []Issue{workflowIssue()}, Agents: []Agent{a}}
}

func desire(at core.Time, agent, role string, wants []Want) Event {
	return NewDesired(at, Desired{Agent: agent, Issue: issueKey, Role: role, Backend: "omp", Profile: "p1", Wants: wants})
}

func issueFacts(at core.Time, status Status) Event {
	return NewIssueFacts(at, IssueFacts{Issue: issueKey, Status: status, Rank: 1, Owners: []string{arch}, Pod: podName})
}

func refused(at core.Time, effect core.EffectID, fact, text string) Event {
	return NewStartRefused(at, StartRefused{Effect: effect, Fact: fact, Text: text})
}

func startEff(id core.EffectID, s StartSession) Effect {
	return Effect{ID: id, Kind: EffectStartSession, StartSession: s}
}

func implStart(id core.EffectID, launch int64, mode string, resume Conversation, freshWhy string) Effect {
	return startEff(id, StartSession{Agent: impl, Launch: launch, Issue: issueKey, Role: "implementer", Pod: podName,
		Mode: mode, Resume: resume, FreshWhy: freshWhy})
}

func ctlStart(id core.EffectID, launch int64) Effect {
	return startEff(id, StartSession{Agent: ctlKey, Launch: launch, Role: "controller", Mode: ModeSpawn})
}

func stopEff(id core.EffectID, agent string, launch int64, why string) Effect {
	return Effect{ID: id, Kind: EffectStopSession, StopSession: StopSession{Agent: agent, Launch: launch, Why: why}}
}

func podEff(id core.EffectID, kind EffectKind, epoch int64, final bool) Effect {
	return Effect{ID: id, Kind: kind, PodWork: PodWork{Issue: issueKey, Epoch: epoch, Target: target1(), Final: final}}
}

func targetEff(id core.EffectID, kind EffectKind, epoch int64, target Target) Effect {
	return Effect{ID: id, Kind: kind, PodWork: PodWork{Issue: issueKey, Epoch: epoch, Target: target}}
}

func savedEff(id core.EffectID, kind EffectKind, epoch int64) Effect {
	return Effect{ID: id, Kind: kind, SavedWork: SavedWork{Issue: issueKey, Epoch: epoch, Manifest: manifest1()}}
}

func slotEff(id core.EffectID, admission int64) Effect {
	return Effect{ID: id, Kind: EffectReturnSlot, ReturnSlot: Admitted{Issue: issueKey, Admission: admission}}
}

func readyEff(id core.EffectID, agent string, launch int64) Effect {
	return Effect{ID: id, Kind: EffectTellReady, Launch: AgentLaunch{Agent: agent, Launch: launch}}
}

func alarmEff(id core.EffectID, at core.Time) Effect {
	return Effect{ID: id, Kind: EffectAlarm, At: at}
}

func upEff(id core.EffectID, agent string, launch int64, abandoned string) Effect {
	return Effect{ID: id, Kind: EffectUp, Up: Up{Agent: agent, Launch: launch, Abandoned: abandoned}}
}

func downEff(id core.EffectID, agent string, launch int64, cause string, oom bool) Effect {
	return Effect{ID: id, Kind: EffectDown, Down: Down{Agent: agent, Launch: launch, Cause: cause, OOM: oom, Cut: true}}
}

func factsEff(id core.EffectID, agent string, f Facts) Effect {
	return Effect{ID: id, Kind: EffectFacts, Facts: AgentFacts{Agent: agent, Facts: f}}
}

func tellEff(id core.EffectID, notice, to, issue, cause string) Effect {
	return Effect{ID: id, Kind: EffectTell, Tell: Tell{Notice: notice, To: to, Issue: issue, Cause: cause}}
}

func wakeEff(id core.EffectID, task, agent, run, wait string) Effect {
	return Effect{ID: id, Kind: EffectWake, Wake: Wake{Task: task, Agent: agent, Run: run, Wait: wait}}
}

func openEff(id core.EffectID, subject string, episode int64, owner string, until core.Time) Effect {
	return Effect{ID: id, Kind: EffectOpen, Open: core.Open{Kind: KindWait, Subject: subject, Episode: episode, Owner: owner, Until: until}}
}

func closeEff(id core.EffectID, subject string, episode int64, outcome core.Outcome) Effect {
	return Effect{ID: id, Kind: EffectClose, Close: core.Close{Kind: KindWait, Subject: subject, Episode: episode, Outcome: outcome}}
}

func mootEff(id core.EffectID, subject string, episode int64, by core.Withdrawal) Effect {
	return Effect{ID: id, Kind: EffectMoot, Moot: core.Moot{Kind: KindWait, Subject: subject, Episode: episode, By: by}}
}
