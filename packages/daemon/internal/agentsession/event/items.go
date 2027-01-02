package event

import (
	"bytes"
	"encoding/json"
	"slices"
)

// OpenResponsesVersion is the version of Open Responses whose items the bodies hold.
const OpenResponsesVersion = "2026-04-24"

// Item is one Open Responses item: a message, a function call, a function call's output, a
// reasoning item or a compaction item. A provider's own item keeps its slug-prefixed type, such as
// "anthropic:thinking", in the same fields. Opaque provider data that has no field here stays in
// the model reply's raw output, which is replayed only to the same API kind and model.
type Item struct {
	Type             ItemType      `json:"type"`
	ID               string        `json:"id,omitempty"`
	Status           string        `json:"status,omitempty"`
	Role             Role          `json:"role,omitempty"`
	Phase            string        `json:"phase,omitempty"`
	Content          Parts         `json:"content,omitempty"`
	CallID           string        `json:"call_id,omitempty"`
	Name             string        `json:"name,omitempty"`
	Arguments        string        `json:"arguments,omitempty"`
	Output           Parts         `json:"output,omitempty"`
	Summary          Parts         `json:"summary,omitempty"`
	EncryptedContent string        `json:"encrypted_content,omitempty"`
	ReplayFor        *ReplayTarget `json:"replay_for,omitempty"`
	Tools            *[]string     `json:"tools,omitempty"`
}

// ItemType is an item's type.
type ItemType string

const (
	ItemMessage            ItemType = "message"
	ItemFunctionCall       ItemType = "function_call"
	ItemFunctionCallOutput ItemType = "function_call_output"
	ItemReasoning          ItemType = "reasoning"
	ItemCompaction         ItemType = "compaction"
	ItemToolsAllowed       ItemType = "legion:tools_allowed"
)

// ReplayTarget names the provider, API and model to which a copied opaque item may be replayed.
type ReplayTarget struct {
	Provider string `json:"provider"`
	API      string `json:"api"`
	Model    string `json:"model"`
	Scope    string `json:"scope,omitempty"`
	Head     string `json:"head,omitempty"`
}

// ToolsAllowed records a tool withdrawal; an empty list withdraws every tool.
func ToolsAllowed(names []string) Item {
	tools := slices.Clone(names)
	if tools == nil {
		tools = []string{}
	}
	return Item{Type: ItemToolsAllowed, Tools: &tools}
}

func (i Item) AllowedTools() (names []string, ok bool) {
	if i.Type != ItemToolsAllowed || i.Tools == nil {
		return nil, false
	}
	return *i.Tools, true
}

// Workspace notice IDs are local projection markers, never sent as provider item IDs.
const (
	WorkspaceAttachedItem = "legion-workspace-attached"
	WorkspaceDetachedItem = "legion-workspace-detached"
)

// Role is a message's role.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleSystem    Role = "system"
	RoleDeveloper Role = "developer"
)

// Part is one content part of an item: input_text, output_text, summary_text, reasoning_text,
// refusal or input_image.
type Part struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Refusal  string `json:"refusal,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// Parts is an item's content, output or summary. Open Responses also allows a plain string for a
// message's content and a call's output; such a string reads as one input_text part.
type Parts []Part

func (p *Parts) UnmarshalJSON(data []byte) error {
	if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return err
		}
		*p = Parts{{Type: "input_text", Text: text}}
		return nil
	}
	return json.Unmarshal(data, (*[]Part)(p))
}

// Text is a user or developer message of one input_text part.
func Text(role Role, text string) Item {
	return Item{Type: ItemMessage, Role: role, Content: Parts{{Type: "input_text", Text: text}}}
}

// HarnessNotice labels synthetic text for the model. The label is not proof of authorship.
func HarnessNotice(text string) string {
	return "[Harness notice: " + text + "]"
}

// CallToolResult is MCP's tool result (schema 2026-07-28), the one result shape of every tool.
type CallToolResult struct {
	Content           []Content       `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
	Meta              json.RawMessage `json:"_meta,omitempty"`
}

// Content is one MCP content block: text, image, audio, resource_link or resource.
type Content struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	Data     string          `json:"data,omitempty"`
	MimeType string          `json:"mimeType,omitempty"`
	URI      string          `json:"uri,omitempty"`
	Name     string          `json:"name,omitempty"`
	Resource json.RawMessage `json:"resource,omitempty"`
}

// TextResult is a result of one text block.
func TextResult(text string, isError bool) CallToolResult {
	return CallToolResult{Content: []Content{{Type: "text", Text: text}}, IsError: isError}
}
