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

// ToolField is one argument a tool takes: an element of an array carries no name, and an
// object's own arguments hang from Fields. Min and Max are the bounds the spec states, nil for
// none: a text's length in UTF-16 units, a list's count of items, or a number's value.
type ToolField struct {
	Name        string        `json:"name,omitempty"`
	Kind        ToolFieldKind `json:"kind"`
	Required    bool          `json:"required,omitempty"`
	Nullable    bool          `json:"nullable,omitempty"`
	Description string        `json:"description,omitempty"`
	Values      []string      `json:"values,omitempty"`
	Min         *float64      `json:"min,omitempty"`
	Max         *float64      `json:"max,omitempty"`
	Item        *ToolField    `json:"item,omitempty"`
	Fields      []ToolField   `json:"fields,omitempty"`
}

// DispatchTool is one tool of the `dispatch` CLI as its spec states it: the name it is called
// by, the whole description a model chooses it on, the arguments it takes and a call those
// arguments accept.
type DispatchTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Arguments   []ToolField     `json:"arguments"`
	Example     json.RawMessage `json:"example"`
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
