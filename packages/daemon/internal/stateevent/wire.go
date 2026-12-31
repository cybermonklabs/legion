package stateevent

import (
	"encoding/json"

	"github.com/swaggest/jsonschema-go"
)

type Message struct {
	Project  string            `json:"project"`
	Run      string            `json:"run"`
	StateID  string            `json:"stateId"`
	FirstSeq int64             `json:"firstSeq"`
	Seq      int64             `json:"seq"`
	At       string            `json:"at" format:"date-time"`
	More     bool              `json:"more,omitempty"`
	Events   []json.RawMessage `json:"events"`
}

type Event struct {
	Seq           int64           `json:"seq"`
	Kind          string          `json:"kind"`
	Issue         string          `json:"issue,omitempty"`
	Changes       []FieldChange   `json:"changes,omitempty"`
	Admission     json.RawMessage `json:"admission,omitempty"`
	Settings      json.RawMessage `json:"settings,omitempty"`
	SchemaVersion *int64          `json:"schemaVersion,omitempty"`
}

func (e Event) MarshalJSON() ([]byte, error) {
	type wire Event
	if e.Kind != "change" {
		return json.Marshal(wire(e))
	}
	changes := e.Changes
	if changes == nil {
		changes = []FieldChange{}
	}
	return json.Marshal(struct {
		Seq     int64         `json:"seq"`
		Kind    string        `json:"kind"`
		Issue   string        `json:"issue"`
		Changes []FieldChange `json:"changes"`
	}{Seq: e.Seq, Kind: e.Kind, Issue: e.Issue, Changes: changes})
}

func (Event) PrepareJSONSchema(schema *jsonschema.Schema) error {
	schema.Properties["changes"].TypeObject.RemoveType(jsonschema.Null)
	return nil
}
