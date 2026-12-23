package workspace

import (
	"fmt"
	"regexp"
	"strconv"
	"time"
)

// Steps is the step clock of one provision: it splits the provision's run into named steps, one
// open at a time, so the log says where the time went and, while the provision still runs, which
// step it is in (the step after the last one logged). workspace-init's provision keeps one
// (cmd/legion's workspaceInit), from its start to its end, and hands it to Provision
// (Request.Steps), which hands it to the issue pod's fill (remote, CacheStream); each place that
// starts a step begins it by a name fixed where it opens, so a name says what runs in that step
// on every path that reaches it.
//
// Three clocks answer it: the timed one, which logs each step as it ends (NewSteps); the
// forwarder, which reports each step's name to the process the steps belong to and times nothing
// (NewStepsReportedTo); and the one that does nothing, which a caller that keeps no step clock
// gets (StepsOf of nothing), as the tmux runtime does, whose provision's log gains no step line.
//
// One provision's steps run one after another, on its one goroutine; a step clock is not for use
// from two at once.
type Steps interface {
	Begin(name string)
	Fail()
	End()
}

// StepsOf is steps, and the clock that does nothing where a caller named none: a request or a
// stream whose Steps is nil is timed by nobody and logs no step line.
func StepsOf(steps Steps) Steps {
	if steps == nil {
		return untimedSteps{}
	}
	return steps
}

const firstStep = "inputs"

var stepName = regexp.MustCompile(`^[a-z]+(?:-[a-z]+)*$`)

// IsStepName is whether name is a step's name. A caller that takes a step's name from outside its
// own process — the daemon, reading the steps a provision running as another user began — reads
// the name with this and refuses what it answers false for, since Begin panics on anything else.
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

// NewSteps is a step clock on clock, whose lines go to log, with its first step, inputs, open at
// clock's now.
func NewSteps(clock Clock, log func(string)) Steps {
	now := clock.Now()
	return &timedSteps{clock: clock, log: log, name: firstStep, opened: now, started: now}
}

// Begin logs `step <the open step's name> took <seconds>s` and opens name.
func (s *timedSteps) Begin(name string) {
	mustBeStepName(name)
	if s.ended {
		return
	}
	now := s.clock.Now()
	s.log("step " + s.name + " took " + seconds(now.Sub(s.opened)))
	s.name, s.opened = name, now
}

// Fail logs `step <its name> failed after <seconds>s`. The caller's error, which it writes after,
// stays the log's last line.
func (s *timedSteps) Fail() {
	if s.ended {
		return
	}
	s.ended = true
	s.log("step " + s.name + " failed after " + seconds(s.clock.Now().Sub(s.opened)))
}

// End logs `step <its name> took <seconds>s`, and then the run of every step, `steps took
// <seconds>s`.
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

// NewStepsReportedTo is a step clock whose steps are reported to begun by name, as each begins. A
// daemon whose panes run as a Unix user of their own runs the provision in that user's helper
// (`legion worker-shim host workspace`), which carries one of these and sends each name to the
// daemon, where the request's own step clock begins the step on the daemon's clock. End and Fail
// close such a clock as they close any other, and report nothing: the step the act ended in is the
// last name the daemon was sent, and the act's own answer says whether it failed.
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
