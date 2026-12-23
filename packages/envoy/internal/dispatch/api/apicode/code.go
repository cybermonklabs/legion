package apicode

import (
	"fmt"
	"slices"
)

type Code struct {
	name     string
	status   int
	v1Name   string
	v1Status int
	fromCall bool
}

func (c Code) Name() string { return c.name }

func (c Code) Status() int { return c.status }

func (c Code) V1Name() string { return c.v1Name }

func (c Code) V1Status() int { return c.v1Status }

func (c Code) InV1() bool { return c.v1Name != "" }

func (c Code) InV2() bool { return c.name != "" }

func (c Code) StatusFromCall() bool { return c.fromCall }

func (c Code) IsZero() bool { return c == Code{} }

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

var all []Code

func All() []Code { return slices.Clone(all) }

func declare(c Code) Code {
	all = append(all, c)
	return c
}

func both(name string, status int) Code {
	return declare(Code{name: name, status: status, v1Name: name, v1Status: status})
}

func renamed(v1Name string, status int, name string) Code {
	return declare(Code{name: name, status: status, v1Name: v1Name, v1Status: status})
}

func v2Only(name string, status int) Code {
	return declare(Code{name: name, status: status})
}

func v1Only(name string, status int) Code {
	return declare(Code{v1Name: name, v1Status: status})
}

func statusFromCall(name string) Code {
	return declare(Code{name: name, v1Name: name, fromCall: true})
}
