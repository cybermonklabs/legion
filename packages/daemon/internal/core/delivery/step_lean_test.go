package delivery_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/delivery/leancopy"
)

// The seeds of the ci depth. The deep run on main takes fresh ones.
var seeds = []uint64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}

// The copy of delivery.Step agrees with the Go on generated sequences: the whole state and the
// whole effect list after each event.
func TestStepAgreesWithLean(t *testing.T) {
	linked(t)
	l := leancopy.CompareLimits()
	for _, seed := range seeds {
		events := leancopy.Generate(120, seed)
		if err := leancopy.Compare(delivery.Step, l, delivery.State{}, events); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
	// R7: the expiry of a result bound after a turn ends, and of a restart's doubt, owe a started
	// task again, so each opens its deliver obligation (step.go:217-228). A seed run that reaches
	// neither expiry shows nothing about them.
	for rule, reached := range expiriesReached(l) {
		if !reached {
			t.Errorf("no seed reaches the %s, so the comparison shows nothing about what it opens", rule)
		}
	}
}

// expiriesReached runs the seeds through the Go step and says, for each expiry of a started task,
// whether one came: at a deadline the task leaves its running or doubting phase for the queue, where
// the expiry owes it again.
func expiriesReached(l delivery.Limits) map[string]bool {
	reached := map[string]bool{"expiry of a started task's result bound": false, "expiry of a started task's doubt": false}
	for _, seed := range seeds {
		s := delivery.State{}
		for _, e := range leancopy.Generate(120, seed) {
			next, _ := delivery.Step(l, s, e)
			for _, u := range s.Tasks {
				v, found := taskOfSeq(next.Tasks, u.Seq)
				if !found || v.Phase != delivery.TaskQueued || u.Phase == delivery.TaskQueued {
					continue
				}
				if u.Doubt {
					reached["expiry of a started task's doubt"] = true
				} else if u.Phase == delivery.TaskRunning {
					reached["expiry of a started task's result bound"] = true
				}
			}
			s = next
		}
	}
	return reached
}

func taskOfSeq(tasks []delivery.Task, seq int64) (delivery.Task, bool) {
	for _, u := range tasks {
		if u.Seq == seq {
			return u, true
		}
	}
	return delivery.Task{}, false
}

// The deep run fuzzes the same comparison: each seed is another sequence of the same world.
func FuzzStepAgreesWithLean(f *testing.F) {
	for _, seed := range seeds {
		f.Add(seed)
	}
	l := leancopy.CompareLimits()
	f.Fuzz(func(t *testing.T, seed uint64) {
		linked(t)
		if err := leancopy.Compare(delivery.Step, l, delivery.State{}, leancopy.Generate(120, seed)); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	})
}

// The claims of one issue, each named <issue>/<role> as the daemon names a claim's agent.
const (
	issueArchitect   = "INFRA-1/architect"
	issueImplementer = "INFRA-1/implementer"
	issueReviewer    = "INFRA-1/reviewer"
)

// adoptionClaims is the history both tests of the planted fault start from: the architect, the
// implementer and the reviewer of one issue up and sendable on launch 1, the architect in a turn,
// and then a phase task for the implementer.
func adoptionClaims(t *testing.T) *history {
	h := newHistory(t)
	for _, agent := range []string{issueArchitect, issueImplementer, issueReviewer} {
		_, role, _ := strings.Cut(agent, "/")
		h.add(delivery.NewUp(1000, delivery.Up{Agent: agent, Launch: 1}))
		h.add(delivery.NewFacts(1000, agent, delivery.Facts{Launch: 1, Ready: true, Sendable: true, Recipient: true,
			Owner: issueArchitect, Owners: []string{issueArchitect}, Role: role}))
	}
	h.add(delivery.NewTurnStarted(2000, delivery.Turn{Agent: issueArchitect, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}}))
	h.add(delivery.NewTaskReady(3000, delivery.TaskReady{Task: "T1", Agent: issueImplementer, Run: "R1",
		Role: "implementer", Entry: 1, Assignment: delivery.Assignment{Phase: "implement"}}))
	return h
}

// A faulted step the comparison must reject, and the unchanged step it must pass in the same run.
// The fault is today's rule of L14 (adoptionHeld). After adoptionClaims, a task of no phase comes for
// the reviewer while the implementer's render is in flight, and is sent; the reviewer starts a turn,
// and the render comes back: the reviewer's turn and send hold the prompt of the implementer's phase
// task at event 10. The comparison must name that event and a held send in its effects, not a
// difference the fault makes elsewhere.
func TestStepAgreesWithLean_PlantedFault(t *testing.T) {
	linked(t)
	h := adoptionClaims(t)
	render := h.effect(delivery.EffectRender, issueImplementer)
	h.add(delivery.NewTaskReady(4000, delivery.TaskReady{Task: "T2", Agent: issueReviewer, Run: "R1",
		Role: "reviewer", Entry: 1}))
	h.add(delivery.NewTurnStarted(5000, delivery.Turn{Agent: issueReviewer, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}}))
	h.add(delivery.NewRendered(6000, delivery.Rendered{Effect: render, Digest: "d1"}))
	err := h.compare(adoptionHeld)
	if err == nil {
		t.Fatal("the comparison passed a step that holds a phase task's send behind another claim of its issue")
	}
	d, ok := err.(*leancopy.Difference)
	if !ok {
		t.Fatalf("the comparison failed as %v, want a difference at an event", err)
	}
	if !strings.HasPrefix(d.Field, "Effects") {
		t.Fatalf("the faulted step first differs at event %d, %s, in %s, want a held send in the effects",
			d.Index, d.Event.Kind, d.Field)
	}
	var before, unchangedBefore delivery.State
	for _, e := range h.events[:d.Index] {
		before, _ = adoptionHeld(h.l, before, e)
		unchangedBefore, _ = delivery.Step(h.l, unchangedBefore, e)
	}
	if !reflect.DeepEqual(before, unchangedBefore) {
		t.Fatalf("before event %d the faulted step's state differs from the unchanged step's", d.Index)
	}
	next, unchanged := delivery.Step(h.l, before, d.Event)
	faultedNext, faulted := adoptionHeld(h.l, before, d.Event)
	for i := range next.Sessions {
		if !reflect.DeepEqual(faultedNext.Sessions[i].Facts, next.Sessions[i].Facts) {
			t.Fatalf("at event %d the faulted step leaves %s's facts %+v, want %+v", d.Index,
				next.Sessions[i].Agent, faultedNext.Sessions[i].Facts, next.Sessions[i].Facts)
		}
	}
	var send delivery.Effect
	for _, x := range unchanged {
		if agent, _ := sendOf(x); agent != "" && !slices.ContainsFunc(faulted, func(y delivery.Effect) bool {
			other, _ := sendOf(y)
			return other == agent
		}) {
			send = x
			break
		}
	}
	agent, task := sendOf(send)
	if agent == "" {
		t.Fatalf("at event %d the faulted step holds no send of the unchanged step\n unchanged: %+v\n faulted:   %+v",
			d.Index, unchanged, faulted)
	}
	if agent != issueImplementer || task != "T1" || !phaseTask(next, agent, task) {
		t.Fatalf("at event %d the faulted step holds the %s of %s's task %s, want the implementer's phase task T1",
			d.Index, send.Kind, agent, task)
	}
	if !slices.ContainsFunc(before.Sessions, func(x delivery.Session) bool {
		return x.Agent == issueReviewer && x.Activity == delivery.ActivityTurn
	}) {
		t.Fatalf("at event %d the faulted step holds the %s of the implementer's phase task, but the reviewer of its issue was in no turn: %+v",
			d.Index, send.Kind, before.Sessions)
	}
	if d.Index != 10 || d.Event.Kind != delivery.EventRendered {
		t.Fatalf("the faulted step first differs at event %d, %s, want event 10, rendered", d.Index, d.Event.Kind)
	}
	t.Logf("the faulted step first differs at event %d, %s, in %s: it holds the %s of %s's phase task %s",
		d.Index, d.Event.Kind, d.Field, send.Kind, agent, task)
	if err := h.compare(delivery.Step); err != nil {
		t.Fatalf("the unchanged step failed in the same run: %v", err)
	}
}

// An architect's live turn holds no adoption (ClaimView.TurnIn of the old supervise package): with
// only the architect of the issue in a turn, the faulted step sends the implementer's phase task, its
// render and then its prompt, as the unchanged step does.
func TestStepAgreesWithLean_PlantedFaultIgnoresArchitectTurn(t *testing.T) {
	h := adoptionClaims(t)
	h.add(delivery.NewRendered(4000, delivery.Rendered{Effect: h.effect(delivery.EffectRender, issueImplementer), Digest: "d1"}))
	var s delivery.State
	sends := 0
	for i, e := range h.events {
		next, effects := delivery.Step(h.l, s, e)
		faultedNext, faulted := adoptionHeld(h.l, s, e)
		if !reflect.DeepEqual(faultedNext, next) || !reflect.DeepEqual(faulted, effects) {
			t.Fatalf("at event %d, %s, the faulted step differs from the unchanged step\n unchanged: %+v\n faulted:   %+v",
				i, e.Kind, effects, faulted)
		}
		var inTurn []string
		for _, x := range s.Sessions {
			if x.Activity == delivery.ActivityTurn {
				inTurn = append(inTurn, x.Agent)
			}
		}
		for _, x := range effects {
			if agent, task := sendOf(x); agent == issueImplementer && phaseTask(next, agent, task) &&
				slices.Equal(inTurn, []string{issueArchitect}) {
				sends++
			}
		}
		s = next
	}
	if sends != 2 {
		t.Fatalf("the implementer's phase task was sent %d times while only the architect was in a turn, want its render and its prompt", sends)
	}
}

// The comparison names the field that differs (R10, v-live-compare): a step that writes a provider
// error's Note with another separator, and changes nothing else, first differs from the copy in that
// task's Note, and the difference says so. The first seed whose sequence reaches such a Note is used.
func TestStepAgreesWithLean_NamesTheField(t *testing.T) {
	linked(t)
	l := leancopy.CompareLimits()
	note := func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
		next, effects := delivery.Step(l, s, e)
		for i := range next.Tasks {
			next.Tasks[i].Note = strings.Replace(next.Tasks[i].Note, ":", "/", 1)
		}
		return next, effects
	}
	for _, seed := range seeds {
		events := leancopy.Generate(120, seed)
		err := leancopy.Compare(note, l, delivery.State{}, events)
		if err == nil {
			continue
		}
		d, ok := err.(*leancopy.Difference)
		if !ok {
			t.Fatalf("seed %d: the comparison failed as %v, want a difference at an event", seed, err)
		}
		if !strings.Contains(d.Field, "Tasks[") || !strings.Contains(d.Field, "Note") {
			t.Errorf("seed %d: the difference at event %d (%s) names %q, want the path of the task's Note",
				seed, d.Index, d.Event.Kind, d.Field)
		}
		if err := leancopy.Compare(delivery.Step, l, delivery.State{}, events); err != nil {
			t.Fatalf("seed %d: the unchanged step failed in the same run: %v", seed, err)
		}
		return
	}
	t.Fatal("no seed's sequence reaches a provider error's Note, so the comparison passed a step that writes another")
}

// adoptionHeld is delivery.Step with today's rule of L14 put back: adoptionHeld of
// supervise/adoption_background.go before 9b74e457 (ClaimView.TurnIn, Machine.AdoptionTurn,
// Machine.AdoptionClaim). The send of a phase task waits while another claim of its issue is in a
// turn and is no architect, holds a task past the queue, or reports a background job, and while the
// adopting agent reports one itself. The state it returns differs from the unchanged step's only by
// the held sends and what follows from them.
func adoptionHeld(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
	next, effects := delivery.Step(l, s, e)
	sent := map[string]string{}
	for _, x := range effects {
		if agent, task := sendOf(x); agent != "" {
			sent[agent] = task
		}
	}
	// The dispatch makes each send in its first round, in the sessions' key order, or makes none, and
	// a send needs all of its agent's tasks in the queue. Nothing after the event changes a turn or a
	// report or puts a task back in the queue. So the sessions taken in that order, from the tasks
	// past the queue before the first send, meet each send in the state it is made in.
	inFlight := pastQueue(next)
	for agent := range sent {
		delete(inFlight, agent)
	}
	held := map[string]bool{}
	for _, x := range next.Sessions {
		task, ok := sent[x.Agent]
		if !ok {
			continue
		}
		if phaseTask(next, x.Agent, task) && adoptionCause(next, x.Agent, inFlight) {
			held[x.Agent] = true
		} else {
			inFlight[x.Agent] = true
		}
	}
	if len(held) == 0 {
		return next, effects
	}
	// Only send reads Facts.Sendable, so clearing it for the held agents holds their sends and nothing
	// else; a facts event writes it, so the event's copy is cleared too.
	masked := s
	masked.Sessions = slices.Clone(s.Sessions)
	for i := range masked.Sessions {
		if held[masked.Sessions[i].Agent] {
			masked.Sessions[i].Facts.Sendable = false
		}
	}
	if e.Kind == delivery.EventFacts && held[e.Facts.Agent] {
		e.Facts.Facts.Sendable = false
	}
	out, effects := delivery.Step(l, masked, e)
	for i := range out.Sessions {
		out.Sessions[i].Facts.Sendable = next.Sessions[i].Facts.Sendable
	}
	return out, effects
}

// adoptionCause says whether today's rule holds a phase task's send to agent in s: another claim of
// its issue in a turn and no architect, with a task in inFlight, or reporting a background job, or
// agent's own session reporting one.
func adoptionCause(s delivery.State, agent string, inFlight map[string]bool) bool {
	issue, _, _ := strings.Cut(agent, "/")
	return slices.ContainsFunc(s.Sessions, func(x delivery.Session) bool {
		if x.Agent == agent {
			return x.Background
		}
		other, role, _ := strings.Cut(x.Agent, "/")
		return other == issue && ((x.Activity == delivery.ActivityTurn && role != "architect") || inFlight[x.Agent] || x.Background)
	})
}

// pastQueue is the set of agents that hold a task past the queue: a send in flight, or the turn it
// asked for.
func pastQueue(s delivery.State) map[string]bool {
	agents := map[string]bool{}
	for _, u := range s.Tasks {
		if u.Phase != delivery.TaskQueued {
			agents[u.Agent] = true
		}
	}
	return agents
}

// phaseTask says whether agent's task id in s is a phase task, whose send adopts a working copy.
func phaseTask(s delivery.State, agent, id string) bool {
	return slices.ContainsFunc(s.Tasks, func(u delivery.Task) bool {
		return u.Agent == agent && u.ID == id && u.Assignment.Phase != ""
	})
}

// sendOf is the agent and the task a render, prepare or prompt effect sends, "" for any other effect.
func sendOf(x delivery.Effect) (string, string) {
	switch x.Kind {
	case delivery.EffectRender:
		return x.Render.Agent, x.Render.Task
	case delivery.EffectPrepare:
		return x.Prepare.Agent, x.Prepare.Task
	case delivery.EffectPrompt:
		return x.Prompt.Agent, x.Prompt.Task
	}
	return "", ""
}

// carrier is the session whose turn shows a notice: the show records it, and this launch's turn end
// carries it (notices.go carryShown).
func carrier(agent string, launch int64) delivery.Session {
	return delivery.Session{Agent: agent, Known: true, Up: true, Launch: launch, Activity: delivery.ActivityTurn,
		Facts: delivery.Facts{Launch: launch, Ready: true, Recipient: true}}
}

// The comparison must distinguish both the former notice close and removing all matching rows.
func TestStepAgreesWithLean_NoticeCarriage(t *testing.T) {
	linked(t)
	l := delivery.Defaults()
	s := delivery.State{
		Sessions: []delivery.Session{carrier("worker", 1)},
		Notices: []delivery.Notice{{
			ID: "N1", To: "owner", Phase: delivery.NoticeAccepted,
			Attempt: delivery.Attempt{N: 1, Recipient: "worker", Launch: 1},
		}},
		Owed: []delivery.Owed{
			{Kind: delivery.KindNotice, Subject: "delivery:owner/N1", Episode: 1},
			{Kind: delivery.KindNotice, Subject: "delivery:owner/N1", Episode: 2},
			{Kind: delivery.KindNotice, Subject: "delivery:other/N1", Episode: 3},
		},
	}
	events := []delivery.Event{
		delivery.NewNoticeShown(2000, delivery.NoticeShown{Agent: "worker", Launch: 1, Notice: "N1", Attempt: 1}),
		delivery.NewNoticeShown(2100, delivery.NoticeShown{Agent: "worker", Launch: 1, Notice: "N1", Attempt: 1}),
		delivery.NewTurnEnded(2200, delivery.Turn{Agent: "worker", Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}}),
	}
	removeAll := func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
		next, effects := delivery.Step(l, s, e)
		if e.Kind == delivery.EventTurnEnded {
			kept := make([]delivery.Owed, 0, len(next.Owed))
			for _, o := range next.Owed {
				if o.Kind != delivery.KindNotice || o.Subject != "delivery:owner/N1" {
					kept = append(kept, o)
				}
			}
			next.Owed = kept
		}
		return next, effects
	}
	if err := leancopy.Compare(removeAll, l, s, events); err == nil {
		t.Fatal("the comparison accepted a step that removes every matching owed row")
	}
	withClose := func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
		next, effects := delivery.Step(l, s, e)
		for _, effect := range effects {
			if effect.Kind == delivery.EffectNoticeCarried {
				effects = append(effects, delivery.Effect{Kind: delivery.EffectClose, Close: core.Close{
					Kind: delivery.KindNotice, Subject: effect.NoticeCarried.Subject, Episode: 1,
					Outcome: core.Outcome("carried"),
				}})
				break
			}
		}
		return next, effects
	}
	if err := leancopy.Compare(withClose, l, s, events); err == nil {
		t.Fatal("the comparison accepted a notice Close on carriage")
	}
	if err := leancopy.Compare(delivery.Step, l, s, events); err != nil {
		t.Fatalf("notice carriage differs: %v", err)
	}
}

func TestStepAgreesWithLean_QualifiedNoticeCarriage(t *testing.T) {
	linked(t)
	for _, tc := range []struct {
		name    string
		telling bool
		owed    []delivery.Owed
		subject string
		episode int64
	}{
		{"rerouted", false, []delivery.Owed{{Kind: delivery.KindNotice, Subject: "delivery:owner/N1", Episode: 7}}, "delivery:owner/N1", 7},
		{"telling", true, nil, "", 0},
		{"other producer", true, []delivery.Owed{{Kind: delivery.KindNotice, Subject: "delivery:other/N1", Episode: 9}}, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := delivery.State{
				Sessions: []delivery.Session{carrier("controller", 3)},
				Notices: []delivery.Notice{{ID: "N1", To: "owner", Telling: tc.telling,
					Phase: delivery.NoticeAccepted, Attempt: delivery.Attempt{N: 1, Recipient: "controller", Launch: 3}}},
				Owed: tc.owed,
			}
			events := []delivery.Event{
				delivery.NewNoticeShown(2000, delivery.NoticeShown{Agent: "controller", Launch: 3, Notice: "N1", Attempt: 1}),
				delivery.NewTurnEnded(2100, delivery.Turn{Agent: "controller", Launch: 3, Obs: delivery.Obs{Conn: 1, Frame: 1}}),
			}
			next := s
			var carried []delivery.NoticeCarried
			for _, e := range events {
				var effects []delivery.Effect
				next, effects = delivery.Step(delivery.Defaults(), next, e)
				for _, effect := range effects {
					if effect.Kind == delivery.EffectNoticeCarried {
						carried = append(carried, effect.NoticeCarried)
					}
				}
			}
			want := delivery.NoticeCarried{Notice: "N1", Agent: "controller", Launch: 3, Subject: tc.subject, Episode: tc.episode}
			if len(carried) != 1 || carried[0] != want {
				t.Fatalf("carried = %v, want %v", carried, want)
			}
			if err := leancopy.Compare(delivery.Step, delivery.Defaults(), s, events); err != nil {
				t.Fatal(err)
			}
		})
	}
}
