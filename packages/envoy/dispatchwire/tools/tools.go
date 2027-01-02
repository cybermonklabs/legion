// Package tools holds the declarations of Dispatch's tool specs: for each tool, the command paths
// that run it, its going entry, its ordered steps with the route of each, its guards and the right
// that its commands need. The dispatch command, the server's going catalogue and the catalogue test
// read the same declarations. It imports the standard library alone, so a client links no package
// of the server by reading them.
package tools

import "encoding/json"

// Document names the OpenAPI document that lists a route. Each route is compared with the document
// that lists it, and only with that one.
type Document string

const (
	// Public is the document of GET /api/v2/openapi, which lists each /api/v2 route.
	Public Document = "/api/v2/openapi"
	// Internal is the document of GET /api/internal/openapi, which lists each /api/internal route.
	Internal Document = "/api/internal/openapi"
	// Unlisted marks an /api/v1 route. The client's route check reads no document for it and sends
	// it unchecked; the declaration test finds it in the /api/v1 document that a server of the same
	// tree renders.
	Unlisted Document = "unlisted"
)

// Route is one HTTP operation as its document lists it. Path is the template with {name}
// parameters, such as /api/v2/issues/{key}. QueryKeys are the query keys that the client may send
// on it, and BodyMembers are the top-level members of the request body that the client sends. The
// skew check compares each of them with Document before the first send.
type Route struct {
	Method      string   `json:"method"`
	Path        string   `json:"path"`
	Document    Document `json:"document"`
	QueryKeys   []string `json:"query_keys,omitempty"`
	BodyMembers []string `json:"body_members,omitempty"`
}

// Role says why a step runs: Main for the command's own act, Support for a step that serves it.
type Role string

const (
	// Main is the step that does what the command is for.
	Main Role = "main"
	// Support is a read or write that serves the main step.
	Support Role = "support"
)

// Step is one request of a command, in the order that the executor sends it. Name is fixed and
// unique in its declaration; the key of a write step in an invocation derives from the invocation id
// and this name. Route is the route that production serves today, and the client sends it. Final
// holds the routes of INFRA-2946's route table, version 23, that take the place of Route, declared as
// the step's alternative: one route, or more where the table gives the act to several; it is empty
// when Route is already final. The client sends them only after a change moves the step to them.
// Writes is true for a step whose method is not GET or HEAD, and only for such a step: the write
// mode and the guards apply to it. Keyless marks a write step whose route takes no key (no
// Idempotency-Key header), and the client sends none on it. Recipients marks a write step on
// which the client asks for the write's recipients with the Prefer value RecipientPreference of
// package dispatchwire, as TypeScript asks on the same write; the server then names them in an
// answer that is no JSON object too.
// Condition says in words when the step runs, and is empty for a step that always runs. BuiltFrom
// names the earlier read step whose answer builds this step's request; when that answer changed
// since the first run, the step does not run and the command stops with conflict.
type Step struct {
	Name       string  `json:"name"`
	Role       Role    `json:"role"`
	Route      Route   `json:"route"`
	Final      []Route `json:"final,omitempty"`
	Writes     bool    `json:"writes"`
	Keyless    bool    `json:"keyless,omitempty"`
	Recipients bool    `json:"recipients,omitempty"`
	Condition  string  `json:"condition,omitempty"`
	BuiltFrom  string  `json:"built_from,omitempty"`
}

// Guard is a client check that runs before the step named Step, only when the command made that
// step's key itself. ServerTwin names the server check that repeats it. Notice is the line that the
// command prints when the caller's own key skips a guard that has no server twin. Each guard sets
// ServerTwin or Notice.
type Guard struct {
	Step        string `json:"step"`
	Description string `json:"description"`
	ServerTwin  string `json:"server_twin,omitempty"`
	Notice      string `json:"notice,omitempty"`
}

// Operand binds one positional operand of a command path to the tool argument named Binding.
type Operand struct {
	Name     string `json:"name"`
	Binding  string `json:"binding"`
	Required bool   `json:"required"`
}

// Command is one path of the dispatch tree that runs a tool. Path holds its words, such as
// ["issue", "view"]. Operands bind its positional operands, and Fixed sets the tool arguments that
// the path implies, each value as JSON. Targets are the flags, written with their dashes, that send
// a call of a path that several tools share to this tool, such as --session for the agent post of
// comment create; they are empty for the one tool that takes a shared path's other calls. Examples
// are whole command lines, each starting with dispatch and the path. Right is the right that this
// path needs where it differs from its declaration's Right, such as RightNone for setting view of a
// declaration whose other paths write settings, and empty where the declaration's Right holds.
type Command struct {
	Path     []string                   `json:"path"`
	Operands []Operand                  `json:"operands,omitempty"`
	Fixed    map[string]json.RawMessage `json:"fixed,omitempty"`
	Targets  []string                   `json:"targets,omitempty"`
	Examples []string                   `json:"examples"`
	Right    string                     `json:"right,omitempty"`
}

// RightOf returns the right that the command needs: its own Right, or the declaration's Right when
// the command names none.
func (d Declaration) RightOf(c Command) string {
	if c.Right != "" {
		return c.Right
	}
	return d.Right
}

// Going is a tool's entry in the server's going catalogue. Excluded holds the reason that the
// catalogue leaves the tool out, and is empty for a tool that it holds.
type Going struct {
	Excluded string `json:"excluded,omitempty"`
}

// The rights that a command can need: the scopes that Dispatch reports for a credential
// (model.Scope* of the server), or RightNone.
const (
	// RightNone declares that the command needs no right beyond a credential that Dispatch takes.
	RightNone = "none"
	// RightPerson is the right to act as the credential's person.
	RightPerson = "person"
	// RightApprove is the right to settle what a person settles: an approval, an ask's answer.
	RightApprove = "approve"
	// RightSettings is the right to write Dispatch settings.
	RightSettings = "settings"
)

// Rights lists each right that a declaration may name.
func Rights() []string { return []string{RightNone, RightPerson, RightApprove, RightSettings} }

// Declaration is the declaration of one tool spec. Tool is the spec's name, such as dispatch_read.
// Commands are the paths that run it; a tool that rows v8 merges into another command's path lists
// that path with its targets. Policy names the tool arguments that a permission rule of the server
// reads, such as priority or status. Raw is true for the one tool that sends the caller's own method
// and path, dispatch_api, which declares no step. Right is the right that its commands need, or
// RightNone.
type Declaration struct {
	Tool     string    `json:"tool"`
	Commands []Command `json:"commands"`
	Going    Going     `json:"going"`
	Policy   []string  `json:"policy,omitempty"`
	Raw      bool      `json:"raw,omitempty"`
	Steps    []Step    `json:"steps"`
	Guards   []Guard   `json:"guards,omitempty"`
	Right    string    `json:"right"`
}
