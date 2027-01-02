package apicode

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// Code is one refusal code. Its zero value is no code at all: the API's writers answer it 500
// INTERNAL and log where it was written.
type Code struct {
	name        string
	status      int
	v1Name      string
	v1Status    int
	fromCall    bool
	title       string
	kind        codeKind
	otherName   string
	otherStatus int
	meaning     string
	internal    bool
	ordinal     int
	partner     *Code
}

type codeKind uint8

const (
	apiKind codeKind = iota
	serverKind
	frameKind
	relayedKind
)

const maxCodeBytes = 64

// Name is the code that /api/v2 and the calls under /api/internal answer, and "" for a code that neither
// ever answers.
func (c Code) Name() string { return c.name }

// Status is the status that /api/v2 and the calls under /api/internal answer the code with, and 0 for a
// code that neither ever answers or one whose status is the call's.
func (c Code) Status() int { return c.status }

// V1Name is the code /api/v1 answers, and "" for a code /api/v1 never answers.
func (c Code) V1Name() string { return c.v1Name }

// V1Status is the status /api/v1 answers the code with, and 0 for a code /api/v1 never answers or
// one whose status is the call's.
func (c Code) V1Status() int { return c.v1Status }

// InV1 reports whether /api/v1 answers the code.
func (c Code) InV1() bool { return c.v1Name != "" }

// InV2 reports whether the code has a name in the form of an answer of /api/v2, which the calls under
// /api/internal share. OnlyInternal tells the codes that only those calls answer.
func (c Code) InV2() bool { return c.name != "" }

// OnlyInternal reports whether only a call under /api/internal answers the code. InV2 holds for it too.
func (c Code) OnlyInternal() bool { return c.internal }

// StatusFromCall reports whether the code takes its status from the call that writes it.
func (c Code) StatusFromCall() bool { return c.fromCall }

// Title is the title of an RFC 9457 problem for the code: the title its constructor gives a code
// whose status is the call's (StatusFromCall), since a title read from that status would change
// from call to call, and the text of its /api/v2 status for every other code; "" for a code /api/v2
// does not answer.
func (c Code) Title() string {
	if c.title != "" || !c.InV2() {
		return c.title
	}
	return http.StatusText(c.status)
}

// Meaning is what a refusal under a code /api/v2 answers means, as its declaration states it. For a
// code of All it is its part of its name's entry in ProblemTypes. It is "" for a code /api/v2 does
// not answer.
func (c Code) Meaning() string { return c.meaning }

// Partner is the code of a case that many routes meet (Condition) which a route that follows the cases
// answers in place of c (refusalform.V2Cases), and false where c has none and goes out as it is.
func (c Code) Partner() (Code, bool) {
	if c.partner == nil {
		return Code{}, false
	}
	return *c.partner, true
}

// IsServer reports whether the code is a server code: one answered off the API under one name
// and one status whatever the version (ServerName, ServerStatus).
func (c Code) IsServer() bool { return c.kind == serverKind }

// ServerName is the name a server code answers under, and "" for any other code.
func (c Code) ServerName() string {
	if c.kind != serverKind {
		return ""
	}
	return c.otherName
}

// ServerStatus is the status a server code answers with, and 0 for any other code.
func (c Code) ServerStatus() int {
	if c.kind != serverKind {
		return 0
	}
	return c.otherStatus
}

// IsFrame reports whether the code is a frame code: the name of a live-socket frame, which no
// HTTP writer answers.
func (c Code) IsFrame() bool { return c.kind == frameKind }

// FrameName is the name a frame code carries, and "" for any other code.
func (c Code) FrameName() string {
	if c.kind != frameKind {
		return ""
	}
	return c.otherName
}

// IsRelayed reports whether the code is a relayed code (Relayed).
func (c Code) IsRelayed() bool { return c.kind == relayedKind }

// RelayedName is the name a relayed code carries, as the other system wrote it, and "" for any
// other code. It is not known to be a code's shape (IsValidCodeShape).
func (c Code) RelayedName() string {
	if c.kind != relayedKind {
		return ""
	}
	return c.otherName
}

// RelayedStatus is the status a relayed code carries, as the other system answered it, and 0 for
// any other code.
func (c Code) RelayedStatus() int {
	if c.kind != relayedKind {
		return 0
	}
	return c.otherStatus
}

// IsValidCodeShape reports whether name has the shape of a code's name: upper-case ASCII letters,
// digits and underscores, a letter first, at most 64 bytes. A relayed code's name comes from
// another system, so its writer answers it only when it has this shape.
func IsValidCodeShape(name string) bool {
	if name == "" || len(name) > maxCodeBytes {
		return false
	}
	for i := range len(name) {
		switch c := name[i]; {
		case 'A' <= c && c <= 'Z':
		case i > 0 && ('0' <= c && c <= '9' || c == '_'):
		default:
			return false
		}
	}
	return true
}

// IsZero reports whether c is the zero Code, which names no code.
func (c Code) IsZero() bool { return c == Code{} }

// String names the code by both of its pairs, for a test's or a log's message. A server code is
// named by its name and status, a frame code by its name, and a relayed code by its status and its
// name where that has a code's shape: the name came from another system, and a message that holds
// it must not hold what is no code's name.
func (c Code) String() string {
	switch c.kind {
	case serverKind:
		return fmt.Sprintf("server %s %d", c.otherName, c.otherStatus)
	case frameKind:
		return "frame " + c.otherName
	case relayedKind:
		name := c.otherName
		if !IsValidCodeShape(name) {
			name = "(not a code's shape)"
		}
		return fmt.Sprintf("relayed %s %d", name, c.otherStatus)
	}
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

var sortedCodes = sync.OnceValue(func() []Code {
	return slices.SortedFunc(slices.Values(all), func(a, b Code) int { return strings.Compare(a.String(), b.String()) })
})

// All is the codes the API can answer, sorted by String.
func All() []Code { return slices.Clone(sortedCodes()) }

var ordinals int

func numbered(c Code) Code {
	ordinals++
	c.ordinal = ordinals
	return c
}

func declare(c Code) Code {
	c = numbered(c)
	all = append(all, c)
	return c
}

func both(name string, status int, meaning string) Code {
	return declare(sameInBoth(name, status, meaning))
}

func paired(partner Code, name string, status int, meaning string) Code {
	code := sameInBoth(name, status, meaning)
	code.partner = &partner
	return declare(code)
}

func pairedInV2Only(partner Code, name string, status int, meaning string) Code {
	return declare(Code{name: name, status: status, meaning: meaning, partner: &partner})
}

func sameInBoth(name string, status int, meaning string) Code {
	return Code{name: name, status: status, v1Name: name, v1Status: status, meaning: meaning}
}

func renamed(v1Name string, status int, name, meaning string) Code {
	return declare(Code{name: name, status: status, v1Name: v1Name, v1Status: status, meaning: meaning})
}

func restatused(name string, v1Status, status int, meaning string) Code {
	return declare(Code{name: name, status: status, v1Name: name, v1Status: v1Status, meaning: meaning})
}

func v2Only(name string, status int, meaning string) Code {
	return declare(Code{name: name, status: status, meaning: meaning})
}

func internalOnly(name string, status int, meaning string) Code {
	return declare(Code{name: name, status: status, meaning: meaning, internal: true})
}

func v1Only(name string, status int) Code {
	return declare(Code{v1Name: name, v1Status: status})
}

func statusFromCall(name, title, meaning string) Code {
	return declare(Code{name: name, v1Name: name, fromCall: true, title: title, meaning: meaning})
}

func v2OnlyStatusFromCall(name, title, meaning string) Code {
	return declare(Code{name: name, fromCall: true, title: title, meaning: meaning})
}

func server(name string, status int) Code {
	return declare(Code{kind: serverKind, otherName: name, otherStatus: status})
}

func frame(name string) Code {
	return declare(Code{kind: frameKind, otherName: name})
}

// Relayed is the code named name that another system answered with status and Dispatch passes
// on; it is in no list of this package, so a writer judges its shape (IsValidCodeShape).
func Relayed(name string, status int) Code {
	return Code{kind: relayedKind, otherName: name, otherStatus: status}
}

// ByName is the code /api/v2 answers under name, and false where it answers none. Where several
// codes share that name, it is the first of them in All's order (by String).
func ByName(name string) (Code, bool) {
	code, found := byName[name]
	return code, found
}

var byName = map[string]Code{}

func init() {
	for _, code := range All() {
		if _, named := byName[code.Name()]; code.InV2() && !named {
			byName[code.Name()] = code
		}
	}
}
