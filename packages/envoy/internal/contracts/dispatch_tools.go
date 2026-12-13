package contracts

import "encoding/json"

// ToolFieldKind is what one argument of a dispatch tool holds.
type ToolFieldKind string

const (
	ToolFieldString  ToolFieldKind = "string"
	ToolFieldNumber  ToolFieldKind = "number"
	ToolFieldBoolean ToolFieldKind = "boolean"
	ToolFieldEnum    ToolFieldKind = "enum"
	ToolFieldArray   ToolFieldKind = "array"
	ToolFieldObject  ToolFieldKind = "object"
	// ToolFieldAny is an argument whose shape the route reads for itself, such as a typed
	// block's attributes.
	ToolFieldAny ToolFieldKind = "any"
)

// ToolFieldNarrowing is what an argument does to the rows its tool answers, as
// dispatch-tools.ts's DispatchToolSpec.narrows marks it.
type ToolFieldNarrowing string

const (
	// ToolFieldNarrowsFilter keeps only some of the rows its tool answers.
	ToolFieldNarrowsFilter ToolFieldNarrowing = "filter"
	// ToolFieldNarrowsPage picks one page of the rows its tool answers.
	ToolFieldNarrowsPage ToolFieldNarrowing = "page"
)

// ToolField is one argument a tool takes: an element of an array carries no name, and an
// object's own arguments hang from Fields. Min and Max are the bounds the spec states, nil for
// none: a text's length in UTF-16 units, a list's count of items, or a number's value.
// Narrows names how the argument narrows the answer, empty when it does not.
type ToolField struct {
	Name        string             `json:"name,omitempty"`
	Kind        ToolFieldKind      `json:"kind"`
	Required    bool               `json:"required,omitempty"`
	Nullable    bool               `json:"nullable,omitempty"`
	Description string             `json:"description,omitempty"`
	Values      []string           `json:"values,omitempty"`
	Min         *float64           `json:"min,omitempty"`
	Max         *float64           `json:"max,omitempty"`
	Narrows     ToolFieldNarrowing `json:"narrows,omitempty"`
	Item        *ToolField         `json:"item,omitempty"`
	Fields      []ToolField        `json:"fields,omitempty"`
}

// DispatchTool is a CLI or person-only tool as its spec declares it.
// Validation holds its cross-field rule's words, empty when no rule is declared.
// Routes holds route bindings, empty for a command implemented by hand.
// PrintsETag is the spec's printsETag: the ETag its route answers is told beside its answer,
// since a later conditional write names it, as dispatch_edit_comment's etag names the ETag of
// dispatch_read_comment_body.
type DispatchTool struct {
	Name        string          `json:"name"`
	Label       ToolLabel       `json:"label"`
	Description string          `json:"description"`
	Arguments   []ToolField     `json:"arguments"`
	Example     json.RawMessage `json:"example"`
	Validation  string          `json:"validation,omitempty"`
	Routes      []ToolRoute     `json:"routes,omitempty"`
	PrintsETag  bool            `json:"prints_etag,omitempty"`
}

// ToolLabel holds the words the command bar shows for a tool call.
// Templates name arguments as {name}, or {name|fallback} for optional arguments.
// Count is the result noun for a tool that answers a list.
type ToolLabel struct {
	Kind    string `json:"kind"`
	Verb    string `json:"verb"`
	Present string `json:"present"`
	Past    string `json:"past"`
	Count   string `json:"count,omitempty"`
}

// ToolRoute binds a tool's arguments to one HTTP route.
// Path maps placeholders to argument names. Query and Body use argument names as keys.
// Every method but GET sends a JSON body. The first route whose placeholders are filled runs.
type ToolRoute struct {
	Method  string            `json:"method"`
	Pattern string            `json:"pattern"`
	Path    map[string]string `json:"path,omitempty"`
	Query   []string          `json:"query,omitempty"`
	Body    []string          `json:"body,omitempty"`
}

// Each generated entry links to its successor instead of copying a shared tool list.
// Adding a tool changes its own file and its predecessor, not every later tool.
type dispatchToolEntry struct {
	next *dispatchToolEntry
	tool DispatchTool
}

func collectDispatchTools(first *dispatchToolEntry) []DispatchTool {
	count := 0
	for entry := first; entry != nil; entry = entry.next {
		count++
	}
	tools := make([]DispatchTool, count)
	for i, entry := 0, first; entry != nil; i, entry = i+1, entry.next {
		tools[i] = entry.tool
	}
	return tools
}
