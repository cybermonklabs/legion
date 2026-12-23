package apicode

// code.go is a Code and how a declaration makes one: codes.go and the *_code.go files declare every
// code (All).

import (
	"fmt"
	"net/http"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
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
	// (AnswerNotKept): its statuses are 0, and writeErrorAt writes it. title is its problem's
	// title (Title), "" for every other code.
	fromCall bool
	title    string
	// kind is what a code no API version answers is (serverKind, frameKind, relayedKind), and
	// apiKind, the zero kind, for every other code, the zero Code among them. Such a code names
	// itself in otherName and otherStatus (0 for a frame), and its name, status, v1Name and
	// v1Status are empty, so InV1 and InV2 are false for it.
	kind        codeKind
	otherName   string
	otherStatus int
}

// codeKind is the kind of a Code.
type codeKind uint8

const (
	apiKind codeKind = iota
	serverKind
	frameKind
	relayedKind
)

// maxCodeBytes is the longest wire name IsValidCodeShape accepts.
const maxCodeBytes = 64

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

// Title is the title of the RFC 9457 problem that answers the code on /api/v2: the title its
// constructor gives the code whose status is the call's (statusFromCall), since a title read from
// that status would change from call to call, and the text of its /api/v2 status for every other
// code; "" for a code /api/v2 does not answer.
func (c Code) Title() string {
	if c.title != "" || !c.InV2() {
		return c.title
	}
	return http.StatusText(c.status)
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

// all is every code the package declares, in the order Go initializes the files that declare
// them, which no reader may depend on, and sites is where each is declared, at the same index: a
// list of its own rather than a field of Code, which IsZero compares with ==.
var (
	all   []Code
	sites []site
)

// site is the declaration of a code: the base name of its file and its line, where ProblemTypes
// reads the code's doc comment.
type site struct {
	file string
	line int
}

// sortedCodes is all sorted by String. It sorts on the first read, after every file's
// declarations ran.
var sortedCodes = sync.OnceValue(func() []Code {
	return slices.SortedFunc(slices.Values(all), func(a, b Code) int { return strings.Compare(a.String(), b.String()) })
})

// All is the codes the API can answer, sorted by String.
func All() []Code { return slices.Clone(sortedCodes()) }

// declare adds c to all and its declaration to sites. skip is the number of frames between
// declare and the declaration: a constructor passes 1.
func declare(skip int, c Code) Code {
	_, file, line, ok := runtime.Caller(1 + skip)
	if !ok {
		panic("apicode: cannot find the declaration of " + c.String())
	}
	all = append(all, c)
	sites = append(sites, site{file: path.Base(file), line: line})
	return c
}

// both is a code both versions answer with one name and one status.
func both(name string, status int) Code {
	return declare(1, Code{name: name, status: status, v1Name: name, v1Status: status})
}

// renamed is a code /api/v2 answers under another name than /api/v1 does, at one status.
func renamed(v1Name string, status int, name string) Code {
	return declare(1, Code{name: name, status: status, v1Name: v1Name, v1Status: status})
}

// v2Only is a code only /api/v2 answers.
func v2Only(name string, status int) Code {
	return declare(1, Code{name: name, status: status})
}

// v1Only is a code only /api/v1 answers.
func v1Only(name string, status int) Code {
	return declare(1, Code{v1Name: name, v1Status: status})
}

// statusFromCall is a code both versions answer by one name, with the status its call names, and
// the title of its problem.
func statusFromCall(name, title string) Code {
	return declare(1, Code{name: name, v1Name: name, fromCall: true, title: title})
}

// server is a code answered off the API under one name and one status whatever the version
// (ServerName, ServerStatus), such as a refusal of the router's /auth routes, its dashboard files
// or its dev sign-in, one of the GitHub proxy's own, whose every other answer is GitHub's, passed
// through, or one of a test hook's beside TestHookFailed and StreamUnavailable, which both versions
// answer. No API version answers a server code, so InV1 and InV2 are false for each, and the v1
// list, the v2 code list and the OpenAPI document do not hold it.
func server(name string, status int) Code {
	return declare(1, Code{kind: serverKind, otherName: name, otherStatus: status})
}

// frame is the name a live socket's error frame carries. A frame has no status, and no HTTP writer
// answers one (InV1 and InV2 are false, and a writer given a frame code answers 500 INTERNAL).
func frame(name string) Code {
	return declare(1, Code{kind: frameKind, otherName: name})
}

// Relayed is the code of a refusal another system answered and Dispatch passes on, with the name
// and status that system gave it. It is no declared code: it is made at the call that relays,
// from text this package never saw, so it is not in All and no list of names holds it, and a
// writer answers it only when name has a code's shape (IsValidCodeShape) and status is an HTTP
// status.
func Relayed(name string, status int) Code {
	return Code{kind: relayedKind, otherName: name, otherStatus: status}
}

// ByName is the code /api/v2 answers under name, and false where it answers none: of the codes
// that share a name, which answer at one status (TestAV2NameHasOneStatus) and carry no title of
// their own, the first that All lists.
func ByName(name string) (Code, bool) {
	code, found := byName[name]
	return code, found
}

// byName is ByName's map, built once every code is declared.
var byName = map[string]Code{}

func init() {
	for _, code := range All() {
		if _, named := byName[code.Name()]; code.InV2() && !named {
			byName[code.Name()] = code
		}
	}
}
