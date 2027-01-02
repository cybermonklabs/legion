package fault

import (
	"cmp"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault/faultcore"
)

// A classified failure's types live in package faultcore, with the policy for process calls, so
// the programs that start once per tool call classify those calls without linking the service
// clients this package's other policies import.
type (
	Class      = faultcore.Class
	Boundary   = faultcore.Boundary
	Op         = faultcore.Op
	Error      = faultcore.Error
	Recipient  = faultcore.Recipient
	KnownError = faultcore.KnownError
	Operation  = faultcore.Operation
)

const (
	Transient   = faultcore.Transient
	Permanent   = faultcore.Permanent
	CallerFault = faultcore.CallerFault
	Gone        = faultcore.Gone
)

const UnknownCode = faultcore.UnknownCode

func Unknown(boundary Boundary, op Op, err error) *Error {
	return faultcore.Unknown(boundary, op, err)
}

const BackoffMost = time.Second << backoffDoublings

const backoffDoublings = 6

func Backoff(attempt int) time.Duration {
	return time.Second << min(max(attempt, 0), backoffDoublings)
}

func BackoffUpTo(attempt int, most time.Duration) time.Duration {
	return min(time.Second<<min(max(attempt, 0), 32), most)
}

const (
	Architect  = faultcore.Architect
	Controller = faultcore.Controller
	Log        = faultcore.Log
)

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
	return Error{Boundary: boundary, Op: op, Class: r.class, Code: code, Err: err}
}

func ruleOperations[T any](boundary Boundary, rows []ruleRow[T]) []Operation {
	ops := make([]Operation, len(rows))
	for i, row := range rows {
		known := make([]KnownError, 0, len(row.rules))
		for _, r := range row.rules {
			if r.class != 0 {
				known = append(known, KnownError{Input: r.input, Class: r.class})
			}
		}
		ops[i] = Operation{Boundary: boundary, Op: row.op, Recipient: row.recipient, Known: known}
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
