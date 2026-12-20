package going

import (
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

// The names of a run's steps that are no tool call: a tool call's step is named by its tool
// (answerStep).
const (
	seedingSearchStep = "search"
	modelStep         = "model"
	pacerStep         = "pacer"
)

// How a run ended, as its log line says it (answerSteps.log): through the filter, on a fault, on a
// store read that failed, or on the stream writer's failure, which Run hands back.
const (
	endedAnswered     = "answered"
	endedFault        = "fault"
	endedReadFault    = "read fault"
	endedWriterFailed = "writer failed"
)

// runEnding is how a run ended, one of the endings above, with the code the reader was told where
// that is a fault or a store read that failed. It is the one record of the ending, which
// Run keeps (answerRun.ended) and the run's log line says.
type runEnding struct {
	how, code string
}

// answerCallRoom is how many of a run's model calls leave a step at most, each settled once as it
// ends (answerRun.settle): contracts.GoingModelCallMax, which both of the run's attempts share
// (Run).
const answerCallRoom = contracts.GoingModelCallMax

// answerStepRoom is how many steps a run keeps before its slice grows: its model calls, its
// searches and its reads.
const answerStepRoom = answerCallRoom + contracts.GoingSearchMax + readMax

// answerStep is one step of a run, with its start and end from the run's start: the seeding
// search, a model call, a tool call by its tool's name, or the pacer's wait before an HTTP
// attempt.
type answerStep struct {
	name       string
	start, end time.Duration
	// askedAgain marks the model call that carries check's sentence, and noReply one that left
	// no step: the attempt ended while it was out, or its service refused it.
	askedAgain, noReply bool
	// drawn is what the pacer drew for a model call that left no step, whose reservations settle
	// never settles, so they keep their charge.
	drawn int
}

// callCharge is what the pacer drew for one model call's HTTP attempts and what the call spent
// (answerRun.settle).
type callCharge struct {
	drawn, spent int
}

// answerSteps is a run's steps as its one log line says them as Run returns (log): each step as it
// ended, the charge of each model call that left a step, and whether check asked again. agentloop
// calls the tools, OnStep and the pacer from goroutines of its own, so every field but started is
// read and written under mu.
type answerSteps struct {
	mu sync.Mutex
	// started is when the run began, from which every step's times are counted.
	started time.Time
	// steps is each step of the run as it ended, and mark the end of the last of them, where the
	// next model call starts.
	steps []answerStep
	mark  time.Duration
	// charges is, for each model call that left a step, what the pacer drew for it and what it
	// spent, in the order they were settled (settled).
	charges []callCharge
	// called counts the model calls of the attempt in flight among steps, and stepped the steps
	// OnStep was given.
	called, stepped int
	// out says a model call of the attempt is out: from the attempt's start, the end of a tool
	// call that returned while the run's calls go on, the pacer's hold of one of its HTTP
	// attempts, or check's refusal, which the next call answers, to the end of that call
	// (modelCall).
	out bool
	// askAgain says check refused the last reply, so the next model call carries its sentence,
	// and askedAgain that check did so in this run, which Run reads too (askedAgainInRun).
	askAgain, askedAgain bool
}

// add appends step under mu and moves the mark to its end.
func (s *answerSteps) add(step answerStep) {
	s.steps = append(s.steps, step)
	s.mark = step.end
}

// seedingSearch adds the run's own seeding search, from begun to ended.
func (s *answerSteps) seedingSearch(begun, ended time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.add(answerStep{name: seedingSearchStep, start: begun.Sub(s.started), end: ended.Sub(s.started)})
}

// toolCall adds the call of the tool named name, from begun to ended. One that returned while the
// run's calls go on is followed by the attempt's next model call; one that returned once they had
// ended (stopped) is followed by none.
func (s *answerSteps) toolCall(name string, begun, ended time.Time, stopped bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.add(answerStep{name: name, start: begun.Sub(s.started), end: ended.Sub(s.started)})
	s.out = !stopped
}

// paced adds the pacer's hold of an HTTP attempt of the model call that is out, held long and
// ending at ended, so that call starts after it.
func (s *answerSteps) paced(held time.Duration, ended time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.add(answerStep{name: pacerStep, start: ended.Add(-held).Sub(s.started), end: ended.Sub(s.started)})
	s.out = true
}

// modelCall adds, under mu, the attempt's next model call, from the mark to ended: the end of what
// came before it, the run's seeding search, a tool call, the pacer's wait or the call before it.
// It is the call that asks again where check refused the reply before it. It answers the step it
// added, which a call that left no step marks so (attemptEnded).
func (s *answerSteps) modelCall(ended time.Time) *answerStep {
	s.add(answerStep{name: modelStep, start: s.mark, end: ended.Sub(s.started), askedAgain: s.askAgain})
	s.askAgain, s.out = false, false
	s.called++
	return &s.steps[len(s.steps)-1]
}

// callEnds adds, under mu, the model call of the step agentloop is on, ending at ended, unless it
// is among steps already.
func (s *answerSteps) callEnds(ended time.Time) {
	if s.called == s.stepped {
		s.modelCall(ended)
	}
}

// beginAttempt starts the counts of an attempt's model calls (called), whose first call is out
// from here.
func (s *answerSteps) beginAttempt() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.called, s.stepped, s.out = 0, 0, true
}

// toolBegins answers when a tool call begins, which ends the model call whose step called it:
// agentloop runs a step's tool calls once its reply has streamed whole, and gives OnStep the step
// only once they have returned.
func (s *answerSteps) toolBegins() time.Time {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.callEnds(now)
	return now
}

// stepGiven is OnStep given a model call's step at ended, which ends that call where no tool call
// of its step ended it first (toolBegins).
func (s *answerSteps) stepGiven(ended time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.callEnds(ended)
	s.stepped++
}

// settled keeps the charge of a model call that left a step, in the order the calls were settled
// (answerRun.settle).
func (s *answerSteps) settled(charge callCharge) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.charges = append(s.charges, charge)
}

// refused marks the next model call as the one that asks again, after check refused the reply
// before it: agentloop calls Check only where it can ask again, so that call is out from here.
func (s *answerSteps) refused() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.askAgain, s.askedAgain, s.out = true, true, true
}

// askedAgainInRun reports, under mu, whether check refused a reply of this run, so the model was
// asked again (refused).
func (s *answerSteps) askedAgainInRun() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.askedAgain
}

// callsMade reports, under mu, the model calls the attempt that ended made (attemptEnded): those
// that left a step and the call still out as it ended short of an answer, such as a structured
// request the service refused with a 400, which leaves no step.
func (s *answerSteps) callsMade() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.called
}

// attemptEnded ends, at ended, as agentloop returns, each model call of the attempt whose step
// OnStep was not given, and the call still out where the attempt ended short of an answer with
// one, which left no step and keeps drawn, what the pacer drew for it. An attempt that spent its
// calls ended on a tool call, with no call after it.
func (s *answerSteps) attemptEnded(result agentloop.Result, err error, ended time.Time, drawn int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.called < len(result.Steps) {
		s.modelCall(ended)
	}
	if !s.out || (err == nil && result.Fault == "") || result.Fault == agentloop.FaultCalls {
		return
	}
	call := s.modelCall(ended)
	call.noReply, call.drawn = true, drawn
}

// log says the run's steps in one line as Run returns, however it ended: each step in order, with
// its start and end in milliseconds from the run's start, each model call with what the pacer drew
// for it and, where it left a step, what it spent, and the model call that asks again and one that
// left no step marked; the run's total; its model calls and reads, the reads its tools made;
// what the pacer drew and the calls spent in all, and the share of tokens a minute of pacer, nil
// where the run is not paced; whether it asked again; and how it ended (ending). A tool call is
// named by its tool alone, so the line carries no credential, none of the question's or the
// answer's words, and no tool's arguments, which may quote the question. The model calls that
// left a step are settled in the order they ended (answerRun.settle), so the n-th of them is
// given the n-th charge.
func (s *answerSteps) log(ending runEnding, reads int, pacer *modelpace.Caller) {
	total := time.Since(s.started).Milliseconds()
	s.mu.Lock()
	defer s.mu.Unlock()
	line := make([]byte, 0, 40*len(s.steps))
	calls, settled, drawn, spent := 0, 0, 0, 0
	for i, step := range s.steps {
		if i > 0 {
			line = append(line, "; "...)
		}
		line = append(line, step.name...)
		line = append(line, ' ')
		line = strconv.AppendInt(line, step.start.Milliseconds(), 10)
		line = append(line, '-')
		line = strconv.AppendInt(line, step.end.Milliseconds(), 10)
		switch {
		case step.name != modelStep:
		case step.noReply:
			line = append(line, " drew "...)
			line = strconv.AppendInt(line, int64(step.drawn), 10)
			drawn += step.drawn
		case settled < len(s.charges):
			charged := s.charges[settled]
			settled++
			line = append(line, " drew "...)
			line = strconv.AppendInt(line, int64(charged.drawn), 10)
			line = append(line, " spent "...)
			line = strconv.AppendInt(line, int64(charged.spent), 10)
			drawn, spent = drawn+charged.drawn, spent+charged.spent
		}
		if step.askedAgain {
			line = append(line, " asked again"...)
		}
		if step.noReply {
			line = append(line, " no reply"...)
		}
		if step.name == modelStep {
			calls++
		}
	}
	attrs := []any{"steps", string(line), "total_ms", total, "calls", calls, "reads", reads,
		"drew", drawn, "spent", spent}
	if pacer != nil {
		attrs = append(attrs, "pacer_tokens_a_minute", pacer.PerMinute())
	}
	attrs = append(attrs, "asked_again", s.askedAgain, "ended", ending.how, "code", ending.code)
	slog.Info("going: the short answer's steps", attrs...)
}
