package clikit

import (
	"errors"
	"io"

	"github.com/sjawhar/envoy/clikit/problem"
)

const (
	// Done is the exit status of a successful command.
	Done = 0
	// Failed is the exit status of a command that could not complete.
	Failed = 1
	// BadUsage is the exit status of a call refused before any request.
	BadUsage = 2
)

const (
	// CodeUsage identifies a call refused during validation.
	CodeUsage = problem.CodeUsage
	// CodeTransport identifies a transport failure.
	CodeTransport = problem.CodeTransport
	// CodeNotSignedIn identifies a missing credential.
	CodeNotSignedIn = problem.CodeNotSignedIn
	// CodeServerLacksOperation identifies an operation the server does not offer.
	CodeServerLacksOperation = problem.CodeServerLacksOperation
	// CodeServerRefusedFlag identifies an option the server refused.
	CodeServerRefusedFlag = problem.CodeServerRefusedFlag
	// CodeCancelled identifies a call whose caller cancelled it, or whose deadline passed, before the
	// server answered.
	CodeCancelled = problem.CodeCancelled
)

// Applied records whether a write took effect.
type Applied = problem.Applied

const (
	// AppliedYes means the write took effect.
	AppliedYes = problem.AppliedYes
	// AppliedNo means the write did not take effect.
	AppliedNo = problem.AppliedNo
	// AppliedUnknown means the write may have taken effect.
	AppliedUnknown = problem.AppliedUnknown
	// AppliedAnswerLost means the write took effect and its answer was lost.
	AppliedAnswerLost = problem.AppliedAnswerLost
	// AppliedConflict means a key was already used for a different request.
	AppliedConflict = problem.AppliedConflict
)

// Step records the outcome of one write in a command that performs multiple writes.
type Step = problem.Step

// Problem is a single RFC 9457 error. Supply text that is safe to print in public logs.
type Problem = problem.Problem

// CommandError carries an exit status and one problem. Bare keeps a usage refusal to its own
// problems: the program adds no list of allowed flags and no example to it.
type CommandError struct {
	Exit    int
	Problem Problem
	Bare    bool
}

// Error implements error.
func (e *CommandError) Error() string { return e.Problem.Detail }

// Usage refuses invalid command syntax. Each issue should name the input that needs to change.
func Usage(problems ...string) *CommandError {
	return &CommandError{Exit: BadUsage, Problem: Problem{Code: CodeUsage, Applied: AppliedNo, Problems: problems}}
}

// Failure reports a command that could not complete.
func Failure(p Problem) *CommandError { return &CommandError{Exit: Failed, Problem: p} }

// UnknownOutcome reports a write with an unknown outcome. Supply the key or invocation ID when the request has one.
func UnknownOutcome(exit int, p Problem) *CommandError {
	p.Applied = AppliedUnknown
	return &CommandError{Exit: exit, Problem: p}
}

func problemFor(err error) CommandError {
	var failure *CommandError
	if errors.As(err, &failure) {
		return *failure
	}
	return *Failure(Problem{Code: "FAILED", Detail: "The command could not complete."})
}

// WriteProblem reports one problem on the caller's stderr using the selected format.
func WriteProblem(w io.Writer, machine bool, p Problem) error { return problem.Write(w, machine, p) }
