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

const (
	seedingSearchStep = "search"
	lookStep          = "look"
	modelStep         = "model"
	pacerStep         = "pacer"
)

const (
	endedAnswered     = "answered"
	endedFault        = "fault"
	endedReadFault    = "read fault"
	endedWriterFailed = "writer failed"
)

type runEnding struct {
	how, code string
}

const answerCallRoom = contracts.GoingModelCallMax

const answerStepRoom = answerCallRoom + contracts.GoingSearchMax

type answerStep struct {
	name                string
	start, end          time.Duration
	askedAgain, noReply bool
	drawn               int
}

type callCharge struct {
	drawn, spent int
}

type answerSteps struct {
	mu                   sync.Mutex
	started              time.Time
	steps                []answerStep
	mark                 time.Duration
	charges              []callCharge
	called, stepped      int
	out                  bool
	askAgain, askedAgain bool
}

func (s *answerSteps) add(step answerStep) {
	s.steps = append(s.steps, step)
	s.mark = step.end
}

func (s *answerSteps) seedingSearch(begun, ended time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.add(answerStep{name: seedingSearchStep, start: begun.Sub(s.started), end: ended.Sub(s.started)})
}

// looked records how long the card waited, after its search, for its typed look at the words.
func (s *answerSteps) looked(ended time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.add(answerStep{name: lookStep, start: s.mark, end: ended.Sub(s.started)})
}

func (s *answerSteps) paced(held time.Duration, ended time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.add(answerStep{name: pacerStep, start: ended.Add(-held).Sub(s.started), end: ended.Sub(s.started)})
	s.out = true
}

func (s *answerSteps) modelCall(ended time.Time) *answerStep {
	s.add(answerStep{name: modelStep, start: s.mark, end: ended.Sub(s.started), askedAgain: s.askAgain})
	s.askAgain, s.out = false, false
	s.called++
	return &s.steps[len(s.steps)-1]
}

func (s *answerSteps) callEnds(ended time.Time) {
	if s.called == s.stepped {
		s.modelCall(ended)
	}
}

func (s *answerSteps) beginAttempt() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.called, s.stepped, s.out = 0, 0, true
}

func (s *answerSteps) stepGiven(ended time.Time, more bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.callEnds(ended)
	s.stepped++
	s.out = s.out || more
}

func (s *answerSteps) settled(charge callCharge) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.charges = append(s.charges, charge)
}

func (s *answerSteps) refused() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.askAgain, s.askedAgain, s.out = true, true, true
}

func (s *answerSteps) askedAgainInRun() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.askedAgain
}

func (s *answerSteps) callsMade() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.called
}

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

func (s *answerSteps) log(ending runEnding, pacer *modelpace.Caller) {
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
	attrs := []any{"steps", string(line), "total_ms", total, "calls", calls,
		"drew", drawn, "spent", spent}
	if pacer != nil {
		attrs = append(attrs, "pacer_tokens_a_minute", pacer.PerMinute())
	}
	attrs = append(attrs, "asked_again", s.askedAgain, "ended", ending.how, "code", ending.code)
	slog.Info("going: the short answer's steps", attrs...)
}
