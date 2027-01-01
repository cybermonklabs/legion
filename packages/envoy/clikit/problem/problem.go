// Package problem is the RFC 9457 problem that Envoy's commands print and its tool servers
// return. It imports no command framework, so a server that links no cobra can use it.
package problem

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"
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
	// CodeCancelled identifies a call whose caller cancelled it, or whose deadline passed, before the
	// server answered. It is the caller's choice, not a fault of the server, so it is not retryable.
	CodeCancelled = "CANCELLED"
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

// Complete is problem with the members that every printed problem has: the code FAILED when it
// has none, a type built from the code, the title "Command failed" when it has none, and the
// title as its detail when it has none.
func Complete(problem Problem) Problem {
	if problem.Code == "" {
		problem.Code = "FAILED"
	}
	if problem.Type == "" {
		problem.Type = "urn:legion:cli:problem:" + url.PathEscape(problem.Code)
	}
	if problem.Title == "" {
		problem.Title = "Command failed"
	}
	if problem.Detail == "" {
		problem.Detail = problem.Title
	}
	return problem
}

// Write reports one problem, completed: with machine set, as one JSON object on one line, else as
// text. The text of a usage refusal writes "- " before each problem and before each line of its
// hint, except an indented hint line, which continues the line before it.
func Write(w io.Writer, machine bool, problem Problem) error {
	problem = Complete(problem)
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
		hint := problem.Hint
		if problem.Code == CodeUsage {
			lines := strings.Split(hint, "\n")
			for i, line := range lines {
				if line != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
					lines[i] = "- " + line
				}
			}
			hint = strings.Join(lines, "\n")
		}
		fmt.Fprintln(&text, hint)
	}
	_, err := io.WriteString(w, text.String())
	return err
}
