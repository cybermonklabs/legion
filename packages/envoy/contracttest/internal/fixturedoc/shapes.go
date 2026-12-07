package fixturedoc

import "github.com/swaggest/jsonschema-go"

// Thing is an open answer: its object takes a member it does not declare.
type Thing struct {
	ID string `json:"id" required:"true"`
	// Count is a bounded integer: an int64 whose maximum a TypeScript number holds exactly.
	Count int64      `json:"count" required:"true" maximum:"9007199254740991"`
	State ThingState `json:"state" required:"true"`
	Label Label      `json:"label"`
}

// Receipt is a closed answer: its object takes no member it does not declare.
type Receipt struct {
	_     struct{} `additionalProperties:"false"`
	ID    string   `json:"id" required:"true"`
	Label Label    `json:"label" required:"true"`
}

// NewThing is the request body of a create.
type NewThing struct {
	_     struct{} `additionalProperties:"false"`
	Label Label    `json:"label" required:"true"`
}

// Label is the component a request and an answer share: closed, as the request reads it.
type Label struct {
	_     struct{} `additionalProperties:"false"`
	Key   string   `json:"key" required:"true"`
	Value string   `json:"value"`
}

// ThingState is an open set: a reader takes a value the list does not name yet.
type ThingState string

// PrepareJSONSchema writes the set as x-extensible-enum, so a value outside it is no error.
func (ThingState) PrepareJSONSchema(schema *jsonschema.Schema) error {
	schema.WithExtraPropertiesItem("x-extensible-enum", []string{"new", "done"})
	return nil
}
