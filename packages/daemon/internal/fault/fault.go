// Package fault sorts failures of outside systems by the operation that met them.
// It does not retry, record or deliver a failure. Those acts belong to the caller.
package fault

import (
	"errors"
	"fmt"
	"time"
)

// Class is what the caller can do about a failure. Zero is not a class.
type Class uint8

const (
	// Transient can clear without changing the operation.
	Transient Class = iota + 1
	// Permanent stops the operation and names a reason for its recipient.
	Permanent
	// CallerFault is a refusal the caller must correct.
	CallerFault
	// Gone means the resource the operation needs is absent.
	Gone
)

// String returns the recorded spelling of the class, or an empty string for an invalid class.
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

// Error names the classification followed by the original error, if any.
func (e *Error) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("%s/%s: %s (%s)", e.Boundary, e.Op, e.Class, e.Code)
	}
	return fmt.Sprintf("%s/%s: %s (%s): %v", e.Boundary, e.Op, e.Class, e.Code, e.Err)
}

// Unwrap returns the original error.
func (e *Error) Unwrap() error { return e.Err }

// As returns the first fault error in err's chain, or nil.
func As(err error) *Error {
	var classified *Error
	errors.As(err, &classified)
	return classified
}

// ClassOf returns the first fault error's class, or zero if err carries none.
func ClassOf(err error) Class {
	if classified := As(err); classified != nil {
		return classified.Class
	}
	return 0
}

// UnknownCode is the recorded code for a failure no policy knows.
const UnknownCode = "unknown"

// Unknown preserves an unrecognized failure as transient, with code unknown.
func Unknown(boundary Boundary, op Op, err error) *Error {
	return &Error{Boundary: boundary, Op: op, Class: Transient, Code: UnknownCode, Err: err}
}

// BackoffMost is the longest wait Backoff gives: attempt six's and every later attempt's.
const BackoffMost = 64 * time.Second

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

// Operations lists the operations of every boundary. The returned slices belong to the caller.
func Operations() []Operation {
	return append(append(postgresOperations(), procOperations()...), providerOperations()...)
}
