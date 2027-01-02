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
// and this name. Route is the route that production serves today, and the client sends it. Final is
// the route of INFRA-2946's route table, version 23, declared as the step's alternative, and nil when
// Route is already that route; the client sends it only after a change moves the step to it. Writes
// is true for a write. Condition says in words when the step runs, and is empty for a step that
// always runs. BuiltFrom names the earlier read step whose answer builds this step's request; when
// that answer changed since the first run, the step does not run and the command stops with
// conflict.
type Step struct {
	Name      string `json:"name"`
	Role      Role   `json:"role"`
	Route     Route  `json:"route"`
	Final     *Route `json:"final,omitempty"`
	Writes    bool   `json:"writes"`
	Condition string `json:"condition,omitempty"`
	BuiltFrom string `json:"built_from,omitempty"`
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
// the path implies, each value as JSON.
type Command struct {
	Path     []string                   `json:"path"`
	Operands []Operand                  `json:"operands,omitempty"`
	Fixed    map[string]json.RawMessage `json:"fixed,omitempty"`
}

// Declaration is the declaration of one tool spec. Tool is the spec's name, such as dispatch_read.
// Right is the right that its commands need, or none. Going is the tool's entry in the going
// catalogue, or its exclusion from it, as JSON.
type Declaration struct {
	Tool     string          `json:"tool"`
	Commands []Command       `json:"commands"`
	Going    json.RawMessage `json:"going,omitempty"`
	Steps    []Step          `json:"steps"`
	Guards   []Guard         `json:"guards,omitempty"`
	Right    string          `json:"right"`
}
