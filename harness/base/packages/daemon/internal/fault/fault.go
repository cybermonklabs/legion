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

type rule[T any] struct {
	input    string
	class    Class
	matches  func(T) bool
	code     string
	codeFrom func(T) string
}

type ruleRow[T any] struct {
	op        Op
	recipient Recipient
	rules     []rule[T]
}

func matchRule[T any](op Op, rows []ruleRow[T], input T) *rule[T] {
	for i := range rows {
		if rows[i].op != op {
			continue
		}
		rules := rows[i].rules
		for j := range rules {
			r := &rules[j]
			if r.matches == nil || r.matches(input) {
				return r
			}
		}
		break
	}
	return nil
}

func classifyRules[T any](boundary Boundary, op Op, err error, rows []ruleRow[T], input T) *Error {
	failure := classifyRuleValue(boundary, op, err, matchRule(op, rows, input), input)
	if failure.Class == 0 {
		return nil
	}
	return &failure
}

func classifyErrorValue[T any](boundary Boundary, op Op, err error, rows []ruleRow[T], input T) Error {
	if err == nil {
		return Error{Boundary: boundary, Op: op}
	}
	return classifyRuleValue(boundary, op, err, matchRule(op, rows, input), input)
}

func classifyRuleValue[T any](boundary Boundary, op Op, err error, r *rule[T], input T) Error {
	if r == nil {
		return *Unknown(boundary, op, err)
	}
	if r.class == 0 {
		return Error{Boundary: boundary, Op: op}
	}
	code := cmp.Or(r.code, r.input)
	if r.codeFrom != nil {
		code = cmp.Or(r.codeFrom(input), UnknownCode)
	}
	return Error{boundary, op, r.class, code, err}
}

func ruleOperations[T any](boundary Boundary, rows []ruleRow[T]) []Operation {
	ops := make([]Operation, len(rows))
	for i, row := range rows {
		known := make([]KnownError, 0, len(row.rules))
		for _, r := range row.rules {
			if r.class != 0 {
				known = append(known, KnownError{r.input, r.class})
			}
		}
		ops[i] = Operation{boundary, row.op, row.recipient, known}
	}
	return ops
}

func Operations() []Operation {
	return slices.Concat(
		postgresOperations(),
		procOperations(),
		providerOperations(),
		kubernetesOperations(),
		natsOperations(),
		envoyOperations(),
	)
}
