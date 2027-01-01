package fault

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

type Class uint8

const (
	Transient Class = iota + 1
	Permanent
	CallerFault
	Gone
)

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

type Boundary string

type Op string

type Error struct {
	Boundary Boundary
	Op       Op
	Class    Class
	Code     string
	Err      error
}

func (e *Error) Label() string {
	return fmt.Sprintf("%s/%s: %s (%s)", e.Boundary, e.Op, e.Class, e.Code)
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: %v", e.Label(), e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

func (e Error) RecognizedTransient() bool { return e.Class == Transient && e.Code != UnknownCode }

const UnknownCode = "unknown"

func Unknown(boundary Boundary, op Op, err error) *Error {
	return &Error{Boundary: boundary, Op: op, Class: Transient, Code: UnknownCode, Err: err}
}

const BackoffMost = time.Second << backoffDoublings

const backoffDoublings = 6

func Backoff(attempt int) time.Duration {
	return time.Second << min(max(attempt, 0), backoffDoublings)
}

func BackoffUpTo(attempt int, most time.Duration) time.Duration {
	return min(time.Second<<min(max(attempt, 0), 32), most)
}

type Recipient string

const (
	Architect  Recipient = "architect"
	Controller Recipient = "controller"
	Log        Recipient = "log"
)

type KnownError struct {
	Input string
	Class Class
}

type Operation struct {
	Boundary  Boundary
	Op        Op
	Recipient Recipient
	Known     []KnownError
}

// Rule is one rule of a boundary's policy for an operation.
// A nil Matches takes every input, and a zero Class says the input is no failure.
// The failure's code is CodeFrom's answer (UnknownCode where it is empty) where CodeFrom is set, else Code, else Input.
type Rule[T any] struct {
	Input    string
	Class    Class
	Matches  func(T) bool
	Code     string
	CodeFrom func(T) string
}

// RuleRow is a boundary's policy for one operation: the first of its rules that matches decides.
type RuleRow[T any] struct {
	Op        Op
	Recipient Recipient
	Rules     []Rule[T]
}

func matchRule[T any](op Op, rows []RuleRow[T], input T) *Rule[T] {
	for i := range rows {
		if rows[i].Op != op {
			continue
		}
		rules := rows[i].Rules
		for j := range rules {
			r := &rules[j]
			if r.Matches == nil || r.Matches(input) {
				return r
			}
		}
		break
	}
	return nil
}

// ClassifyRules classifies err for op by the first matching rule of op's row.
// It returns nil where that rule has no class, and an Unknown error where no rule matches.
func ClassifyRules[T any](boundary Boundary, op Op, err error, rows []RuleRow[T], input T) *Error {
	failure := classifyRuleValue(boundary, op, err, matchRule(op, rows, input), input)
	if failure.Class == 0 {
		return nil
	}
	return &failure
}

func classifyErrorValue[T any](boundary Boundary, op Op, err error, rows []RuleRow[T], input T) Error {
	if err == nil {
		return Error{Boundary: boundary, Op: op}
	}
	return classifyRuleValue(boundary, op, err, matchRule(op, rows, input), input)
}

func classifyRuleValue[T any](boundary Boundary, op Op, err error, r *Rule[T], input T) Error {
	if r == nil {
		return *Unknown(boundary, op, err)
	}
	if r.Class == 0 {
		return Error{Boundary: boundary, Op: op}
	}
	code := cmp.Or(r.Code, r.Input)
	if r.CodeFrom != nil {
		code = cmp.Or(r.CodeFrom(input), UnknownCode)
	}
	return Error{boundary, op, r.Class, code, err}
}

// RuleOperations lists each row's operation with the inputs its rules classify.
func RuleOperations[T any](boundary Boundary, rows []RuleRow[T]) []Operation {
	ops := make([]Operation, len(rows))
	for i, row := range rows {
		known := make([]KnownError, 0, len(row.Rules))
		for _, r := range row.Rules {
			if r.Class != 0 {
				known = append(known, KnownError{r.Input, r.Class})
			}
		}
		ops[i] = Operation{boundary, row.Op, row.Recipient, known}
	}
	return ops
}

// Operations lists the operations of each boundary this package classifies; pgfault.Operations lists PostgreSQL's.
func Operations() []Operation {
	return slices.Concat(
		procOperations(),
		providerOperations(),
		kubernetesOperations(),
		natsOperations(),
		envoyOperations(),
	)
}
