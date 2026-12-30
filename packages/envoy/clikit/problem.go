package clikit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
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
	CodeUsage = "USAGE"
	// CodeTransport identifies a transport failure.
	CodeTransport = "TRANSPORT"
	// CodeNotSignedIn identifies a missing credential.
	CodeNotSignedIn = "NOT_SIGNED_IN"
	// CodeServerLacksOperation identifies an operation the server does not offer.
	CodeServerLacksOperation = "SERVER_LACKS_OPERATION"
	// CodeServerRefusedFlag identifies an option the server refused.
	CodeServerRefusedFlag = "SERVER_REFUSED_FLAG"
)

// Applied records whether a write took effect.
type Applied string

const (
	// AppliedYes means the write took effect.
	AppliedYes Applied = "yes"
	// AppliedNo means the write did not take effect.
	AppliedNo Applied = "no"
	// AppliedUnknown means the write may have taken effect.
	AppliedUnknown Applied = "unknown"
	// AppliedAnswerLost means the write took effect and its answer was lost.
	AppliedAnswerLost Applied = "answer_lost"
	// AppliedConflict means a key was already used for a different request.
	AppliedConflict Applied = "conflict"
)

// Step records the outcome of one write in a command that performs multiple writes.
type Step struct {
	Step    string  `json:"step"`
	Applied Applied `json:"applied"`
	Key     string  `json:"key"`
}

// Problem is a single RFC 9457 error. Supply text that is safe to print in public logs.
type Problem struct {
	Type           string   `json:"type"`
	Title          string   `json:"title"`
	Detail         string   `json:"detail"`
	Status         int      `json:"status,omitempty"`
	Code           string   `json:"code"`
	Applied        Applied  `json:"applied,omitempty"`
	Retryable      *bool    `json:"retryable,omitempty"`
	IdempotencyKey string   `json:"idempotency_key,omitempty"`
	InvocationID   string   `json:"invocation_id,omitempty"`
	RequestID      string   `json:"request_id,omitempty"`
	Hint           string   `json:"hint,omitempty"`
	Problems       []string `json:"problems,omitempty"`
	Steps          []Step   `json:"steps,omitempty"`
}

// CommandError carries an exit status and one problem.
type CommandError struct {
	Exit    int
	Problem Problem
}

// Error implements error.
func (e *CommandError) Error() string { return e.Problem.Detail }

// Usage refuses invalid command syntax. Each issue should name the input that needs to change.
func Usage(problems ...string) *CommandError {
	return &CommandError{Exit: BadUsage, Problem: Problem{Code: CodeUsage, Applied: AppliedNo, Problems: problems}}
}

// Failure reports a command that could not complete.
func Failure(problem Problem) *CommandError { return &CommandError{Exit: Failed, Problem: problem} }

// UnknownOutcome reports a write with an unknown outcome. Supply the key or invocation ID when the request has one.
func UnknownOutcome(exit int, problem Problem) *CommandError {
	problem.Applied = AppliedUnknown
	return &CommandError{Exit: exit, Problem: problem}
}

func problemFor(err error) CommandError {
	var failure *CommandError
	if errors.As(err, &failure) {
		return *failure
	}
	return *Failure(Problem{Code: "FAILED", Detail: "The command could not complete."})
}

// WriteProblem reports one problem on the caller's stderr using the selected format.
func WriteProblem(w io.Writer, machine bool, problem Problem) error {
	if problem.Code == "" {
		problem.Code = "FAILED"
	}
	if problem.Type == "" && !machine {
		problem.Type = "urn:legion:cli:problem:" + url.PathEscape(problem.Code)
	}
	if problem.Title == "" {
		problem.Title = "Command failed"
	}
	if problem.Detail == "" {
		problem.Detail = problem.Title
	}
	if machine {
		return json.NewEncoder(w).Encode(problem)
	}
	var text strings.Builder
	if problem.Code == CodeUsage {
		fmt.Fprintln(&text, problem.Detail)
	} else {
		fmt.Fprintf(&text, "%s: %s\n", problem.Code, problem.Detail)
	}
	for _, p := range problem.Problems {
		fmt.Fprintf(&text, "- %s\n", p)
	}
	if problem.Status != 0 {
		fmt.Fprintf(&text, "HTTP status: %d\n", problem.Status)
	}
	if problem.Applied != "" && problem.Code != CodeUsage {
		fmt.Fprintf(&text, "Applied: %s\n", problem.Applied)
	}
	if problem.Retryable != nil {
		fmt.Fprintf(&text, "Retryable: %t\n", *problem.Retryable)
	}
	for _, entry := range []struct{ name, value string }{
		{"Idempotency key", problem.IdempotencyKey}, {"Invocation ID", problem.InvocationID}, {"Request ID", problem.RequestID},
	} {
		if entry.value != "" {
			fmt.Fprintf(&text, "%s: %s\n", entry.name, entry.value)
		}
	}
	for _, step := range problem.Steps {
		fmt.Fprintf(&text, "Step %s: applied %s (key %s)\n", step.Step, step.Applied, step.Key)
	}
	if problem.Hint != "" {
		fmt.Fprintln(&text, problem.Hint)
	}
	_, err := io.WriteString(w, text.String())
	return err
}
