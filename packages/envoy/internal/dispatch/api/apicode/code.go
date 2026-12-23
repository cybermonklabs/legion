package apicode

// code.go is a Code and how codes.go declares one: the catalogue in codes.go lists every code, in
// the order All answers them.

import (
	"fmt"
	"slices"
)

// Code is one refusal code. Its zero value is no code at all: the API's writers answer it 500
// INTERNAL and log where it was written.
type Code struct {
	// name and status are what /api/v2 answers; name is empty for a code /api/v2 never answers.
	name   string
	status int
	// v1Name and v1Status are what /api/v1 answers; v1Name is empty for a code /api/v1 never
	// answers.
	v1Name   string
	v1Status int
	// fromCall marks the code whose status is the call's rather than the code's
	// (AnswerNotKept): its statuses are 0, and writeErrorAt writes it.
	fromCall bool
}

// Name is the code /api/v2 answers, and "" for a code /api/v2 never answers.
func (c Code) Name() string { return c.name }

// Status is the status /api/v2 answers the code with, and 0 for a code /api/v2 never answers or
// one whose status is the call's.
func (c Code) Status() int { return c.status }

// V1Name is the code /api/v1 answers, and "" for a code /api/v1 never answers.
func (c Code) V1Name() string { return c.v1Name }

// V1Status is the status /api/v1 answers the code with, and 0 for a code /api/v1 never answers or
// one whose status is the call's.
func (c Code) V1Status() int { return c.v1Status }

// InV1 reports whether /api/v1 answers the code.
func (c Code) InV1() bool { return c.v1Name != "" }

// InV2 reports whether /api/v2 answers the code.
func (c Code) InV2() bool { return c.name != "" }

// StatusFromCall reports whether the code takes its status from the call that writes it.
func (c Code) StatusFromCall() bool { return c.fromCall }

// IsZero reports whether c is the zero Code, which names no code.
func (c Code) IsZero() bool { return c == Code{} }

// String names the code by both of its pairs, for a test's or a log's message.
func (c Code) String() string {
	if c.IsZero() {
		return "no code"
	}
	pair := func(name string, status int) string {
		switch {
		case name == "":
			return "none"
		case c.fromCall:
			return name + " *"
		}
		return fmt.Sprintf("%s %d", name, status)
	}
	return fmt.Sprintf("v2 %s, v1 %s", pair(c.name, c.status), pair(c.v1Name, c.v1Status))
}

// all is the codes codes.go declares, in declaration order.
var all []Code

// All is the codes codes.go declares, in declaration order: each code the API's error writers
// render. The test hooks' TEST_HOOK_TIMEOUT and TEST_HOOK_UNAVAILABLE, a broker refusal that
// /api/v1 relays as the broker wrote it, and the router's own codes are not among them.
func All() []Code { return slices.Clone(all) }

func declare(c Code) Code {
	all = append(all, c)
	return c
}

// both is a code both versions answer with one name and one status.
func both(name string, status int) Code {
	return declare(Code{name: name, status: status, v1Name: name, v1Status: status})
}

// renamed is a code /api/v2 answers under another name than /api/v1 does, at one status.
func renamed(v1Name string, status int, name string) Code {
	return declare(Code{name: name, status: status, v1Name: v1Name, v1Status: status})
}

// v2Only is a code only /api/v2 answers.
func v2Only(name string, status int) Code {
	return declare(Code{name: name, status: status})
}

// v1Only is a code only /api/v1 answers.
func v1Only(name string, status int) Code {
	return declare(Code{v1Name: name, v1Status: status})
}

// statusFromCall is a code both versions answer by one name, with the status its call names.
func statusFromCall(name string) Code {
	return declare(Code{name: name, v1Name: name, fromCall: true})
}
