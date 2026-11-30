// Package fault sorts failures of outside systems by the operation that met them.
// It does not retry, record or deliver a failure. Those acts belong to the caller.
package fault

import (
	"fmt"
	"slices"
	"time"
)

// Class is what the caller can do about a failure.
type Class uint8

const (
	// NoFault means the boundary accepted the answer or there was no error.
	NoFault Class = iota
	// Transient can clear without changing the operation.
	Transient
	// Permanent stops the operation and names a reason for its recipient.
	Permanent
	// CallerFault is a refusal the caller must correct.
	CallerFault
	// Gone means the resource the operation needs is absent.
	Gone
)

// String returns the recorded spelling of the class, or an empty string for NoFault or an invalid class.
func (c Class) String() string {
	switch c {
	case Transient:
		return "transient"
	case Permanent:
		return "permanent"
	case CallerFault:
		return "caller_fault"
	case Gone:
		return "gone"
	}
	return ""
}

func accepted(status int) bool { return status/100 == 2 }

// Boundary identifies the outside system that answered the operation.
type Boundary string

// Op identifies one operation of a boundary's policy.
type Op string

// Error records the boundary, operation, class and code without hiding the original error.
type Error struct {
	Boundary Boundary
	Op       Op
	Class    Class
	Code     string
	Err      error
}

// Label names the boundary, operation, class and code.
func (e *Error) Label() string {
	return fmt.Sprintf("%s/%s: %s (%s)", e.Boundary, e.Op, e.Class, e.Code)
}

// Error names the classification followed by the original error.
func (e *Error) Error() string {
	return fmt.Sprintf("%s: %v", e.Label(), e.Err)
}

// Unwrap returns the original error.
func (e *Error) Unwrap() error { return e.Err }

// RecognizedTransient distinguishes a named retry condition from the unknown
// default, for callers that retry only a specific answer in place.
func (e Error) RecognizedTransient() bool { return e.Class == Transient && e.Code != UnknownCode }

// UnknownCode is the recorded code for a failure no policy knows.
const UnknownCode = "unknown"

// Unknown preserves an unrecognized failure as transient, with code unknown.
func Unknown(boundary Boundary, op Op, err error) *Error {
	return &Error{Boundary: boundary, Op: op, Class: Transient, Code: UnknownCode, Err: err}
}

// BackoffMost is the longest wait Backoff gives: attempt six's and every later attempt's.
const BackoffMost = time.Second << backoffDoublings

// backoffDoublings is how often Backoff's one second doubles before it reaches BackoffMost.
const backoffDoublings = 6

// Backoff is the delay after a failed run. Attempt zero waits one second, and
// each subsequent attempt doubles the delay to a cap of BackoffMost. Negative
// attempts count as zero. There is no jitter.
func Backoff(attempt int) time.Duration {
	return time.Second << min(max(attempt, 0), backoffDoublings)
}

// Recipient names who receives a permanent failure of an operation.
type Recipient string

const (
	// Architect receives an issue's failure.
	Architect Recipient = "architect"
	// Controller receives a project's failure.
	Controller Recipient = "controller"
	// Log receives a startup or local failure when no record or bus is available.
	Log Recipient = "log"
)

// KnownError names an input or input family that a policy recognizes and its class.
type KnownError struct {
	Input string
	Class Class
}

// Operation is one policy's operation, its recipient, and the failures it recognizes.
type Operation struct {
	Boundary  Boundary
	Op        Op
	Recipient Recipient
	Known     []KnownError
}

var operations = slices.Concat(
	postgresOperations(),
	procOperations(),
	providerOperations(),
	kubernetesOperations(),
	natsOperations(),
	envoyOperations(),
	dispatchOperations(),
	githubOperations(),
	brokerOperations(),
	bucketOperations(),
	daemonAPIOperations(),
)

// Operations lists the operations of every boundary. The returned slices belong to the caller.
func Operations() []Operation {
	listed := slices.Clone(operations)
	for i := range listed {
		listed[i].Known = slices.Clone(listed[i].Known)
	}
	return listed
}

// RecipientOf returns the destination for a permanent failure of an operation.
// An unlisted operation has no recipient.
func RecipientOf(boundary Boundary, op Op) Recipient {
	for _, row := range operations {
		if row.Boundary == boundary && row.Op == op {
			return row.Recipient
		}
	}
	return ""
}

type rule struct {
	code    string
	class   Class
	matches func(error) bool
}

type ruleRow struct {
	op        Op
	recipient Recipient
	rules     []rule
}

func classifyRules(boundary Boundary, op Op, err error, rows []ruleRow) Error {
	if err == nil {
		return Error{Boundary: boundary, Op: op}
	}
	for i := range rows {
		row := &rows[i]
		if row.op != op {
			continue
		}
		for _, rule := range row.rules {
			if rule.matches(err) {
				return Error{Boundary: boundary, Op: op, Class: rule.class, Code: rule.code, Err: err}
			}
		}
		break
	}
	return *Unknown(boundary, op, err)
}

func ruleOperations(boundary Boundary, rows []ruleRow) []Operation {
	ops := make([]Operation, 0, len(rows))
	for i := range rows {
		row := &rows[i]
		known := make([]KnownError, 0, len(row.rules))
		for _, rule := range row.rules {
			known = append(known, KnownError{rule.code, rule.class})
		}
		ops = append(ops, Operation{boundary, row.op, row.recipient, known})
	}
	return ops
}
