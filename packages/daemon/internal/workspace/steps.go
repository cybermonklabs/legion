package workspace

import (
	"fmt"
	"regexp"
	"strconv"
	"time"
)

type Steps interface {
	Begin(name string)
	Fail()
	End()
}

func StepsOf(steps Steps) Steps {
	if steps == nil {
		return untimedSteps{}
	}
	return steps
}

const firstStep = "inputs"

var stepName = regexp.MustCompile(`^[a-z]+(?:-[a-z]+)*$`)

func IsStepName(name string) bool { return stepName.MatchString(name) }

func mustBeStepName(name string) {
	if !IsStepName(name) {
		panic(fmt.Sprintf("workspace: the step name %q is not lower-case words joined by hyphens", name))
	}
}

type timedSteps struct {
	clock   Clock
	log     func(string)
	name    string
	opened  time.Time
	started time.Time
	ended   bool
}

func NewSteps(clock Clock, log func(string)) Steps {
	now := clock.Now()
	return &timedSteps{clock: clock, log: log, name: firstStep, opened: now, started: now}
}

func (s *timedSteps) Begin(name string) {
	mustBeStepName(name)
	if s.ended {
		return
	}
	now := s.clock.Now()
	s.log("step " + s.name + " took " + seconds(now.Sub(s.opened)))
	s.name, s.opened = name, now
}

func (s *timedSteps) Fail() {
	if s.ended {
		return
	}
	s.ended = true
	s.log("step " + s.name + " failed after " + seconds(s.clock.Now().Sub(s.opened)))
}

func (s *timedSteps) End() {
	if s.ended {
		return
	}
	s.ended = true
	now := s.clock.Now()
	s.log("step " + s.name + " took " + seconds(now.Sub(s.opened)))
	s.log("steps took " + seconds(now.Sub(s.started)))
}

type reportedSteps struct {
	begun func(name string)
	ended bool
}

func NewStepsReportedTo(begun func(name string)) Steps {
	return &reportedSteps{begun: begun}
}

func (s *reportedSteps) Begin(name string) {
	mustBeStepName(name)
	if s.ended {
		return
	}
	s.begun(name)
}

func (s *reportedSteps) Fail() { s.ended = true }

func (s *reportedSteps) End() { s.ended = true }

type untimedSteps struct{}

func (untimedSteps) Begin(name string) { mustBeStepName(name) }

func (untimedSteps) Fail() {}

func (untimedSteps) End() {}

func seconds(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) + "s"
}
