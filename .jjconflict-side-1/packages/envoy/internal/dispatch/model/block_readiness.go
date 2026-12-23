package model

import "encoding/json"

// BlockReadiness is what a page needs to draw one block's decision before its document is placed,
// read from one tree of the live document (docs.Service.BlockReadiness): the block's node, its
// ask as the text routes serve it, the content version of that tree, and what the document socket
// would admit the page to.
type BlockReadiness struct {
	Node BlockNode `json:"node"`
	// Ask is the block's entry of the text routes' asks member (TextAsk), nil for a block that
	// is no ask.
	Ask *TextAsk `json:"ask"`
	// Document is "sha256:" and the lowercase hex SHA-256 of the JSON of the whole tree the node
	// was read from, server-owned attributes included, so two answers of one tree carry one value
	// and an answer read after settlement marked a block carries another.
	Document  string         `json:"document"`
	Admission BlockAdmission `json:"admission"`
}

// BlockAdmission is a reading, not a grant: the page's socket is decided again when it opens.
// Retirement refuses the room without deciding independent question actions, so Otherwise keeps
// the issue, fleet, page and document disposition separate from that refusal.
type BlockAdmission struct {
	State     string `json:"state" enum:"writable,read_only,refused"`
	Code      string `json:"code,omitempty" enum:"DOCUMENT_RETIRED"`
	Otherwise string `json:"otherwise,omitempty" enum:"writable,read_only"`
}

// The states of BlockAdmission.
const (
	AdmissionWritable = "writable"
	AdmissionReadOnly = "read_only"
	AdmissionRefused  = "refused"
)

// JSONSchemaBytes keeps the refusal's required members in its arm: optional Go fields alone
// would also admit a refusal with no code or otherwise, and either member on an admitted state.
func (BlockAdmission) JSONSchemaBytes() ([]byte, error) {
	states := []string{AdmissionWritable, AdmissionReadOnly, AdmissionRefused}
	properties := map[string]any{
		"state":     map[string]any{"type": "string", "enum": states},
		"code":      map[string]any{"type": "string", "enum": []string{"DOCUMENT_RETIRED"}},
		"otherwise": map[string]any{"type": "string", "enum": []string{AdmissionWritable, AdmissionReadOnly}},
	}
	arms := make([]any, 0, len(states))
	for _, state := range states {
		members := map[string]any{"state": map[string]any{"type": "string", "enum": []string{state}}}
		required := []string{"state"}
		if state == AdmissionRefused {
			members["code"] = properties["code"]
			members["otherwise"] = properties["otherwise"]
			required = append(required, "code", "otherwise")
		}
		arms = append(arms, map[string]any{
			"type":                 "object",
			"properties":           members,
			"required":             required,
			"additionalProperties": false,
		})
	}
	return json.Marshal(map[string]any{
		"type":                 "object",
		"properties":           properties,
		"required":             []string{"state"},
		"additionalProperties": false,
		"oneOf":                arms,
	})
}

// BlockNode is one block of a live document as ProseMirror's JSON writes a node, with every
// attribute the tree holds, server-owned ones included, held as the bytes the document service
// wrote.
type BlockNode json.RawMessage

func (n BlockNode) MarshalJSON() ([]byte, error) {
	return json.RawMessage(n).MarshalJSON()
}

func (n *BlockNode) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(n).UnmarshalJSON(data)
}

// JSONSchemaBytes is the schema the OpenAPI emitter writes for the node, which jsonschema-go asks a
// type that describes itself for (its RawExposer).
func (BlockNode) JSONSchemaBytes() ([]byte, error) {
	return json.Marshal(map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"type": map[string]any{"type": "string"}},
		"required":             []any{"type"},
		"additionalProperties": true,
		"description": "one block of the live document as ProseMirror's JSON writes a node: its `type`, " +
			"its `attrs` with every attribute the document holds, server-owned ones such as an ask's " +
			"`invalid` included, and its `content`",
	})
}

// InlineJSONSchema marks the schema to be written where the node stands (jsonschema-go's
// SchemaInliner).
func (BlockNode) InlineJSONSchema() {}
