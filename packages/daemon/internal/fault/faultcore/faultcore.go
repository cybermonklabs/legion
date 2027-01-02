// Package faultcore holds a classified failure's types and the policy for process calls: the
// part of package fault that a program which must start fast links without the service
// clients. The tool supervisor and the tool wrapper start once per tool call, and package
// fault's Postgres, NATS, Kubernetes and Envoy policies would run those clients' package
// initializers at every start. Package fault aliases these types, so a failure classified here
// is the same value there.
package faultcore

import (
	"cmp"
	"fmt"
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
	input   string
	class   Class
	matches func(T) bool
	code    string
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
	r := matchRule(op, rows, input)
	switch {
	case r == nil:
		return Unknown(boundary, op, err)
	case r.class == 0:
		return nil
	}
	return &Error{Boundary: boundary, Op: op, Class: r.class, Code: cmp.Or(r.code, r.input), Err: err}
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
