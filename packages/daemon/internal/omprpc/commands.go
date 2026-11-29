package omprpc

import (
	"context"
	"encoding/json"
	"fmt"
)

// GetState answers get_state: the session's model, id and tools among the rest (State).
func (c *Client) GetState(ctx context.Context) (State, error) {
	resp, err := c.Call(ctx, "get_state", nil)
	if err != nil {
		return State{}, err
	}
	var state State
	if err := json.Unmarshal(resp.Data, &state); err != nil {
		return State{}, fmt.Errorf("omprpc: get_state's answer does not decode: %w", err)
	}
	return state, nil
}

// SetHostTools gives the session tools, the host tools it offers from now on in place of any it
// offered before, and answers the names Oh My Pi took. Oh My Pi refuses a name that clashes with a
// tool it already has.
func (c *Client) SetHostTools(ctx context.Context, tools []HostTool) ([]string, error) {
	resp, err := c.Call(ctx, "set_host_tools", struct {
		Tools []HostTool `json:"tools"`
	}{tools})
	if err != nil {
		return nil, err
	}
	var data struct {
		ToolNames []string `json:"toolNames"`
	}
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		return nil, fmt.Errorf("omprpc: set_host_tools's answer does not decode: %w", err)
	}
	return data.ToolNames, nil
}

// SetEventFilter has Oh My Pi write only the session events events names; every frame that is no
// session event (a host tool call, a prompt's result, an extension's UI request) is written
// whatever the filter says.
func (c *Client) SetEventFilter(ctx context.Context, events []string) error {
	_, err := c.Call(ctx, "set_event_filter", struct {
		Events []string `json:"events"`
	}{events})
	return err
}

// Prompt sends message as one prompt and answers the prompt's id once Oh My Pi accepted it, which
// the prompt_result that ends its work carries.
func (c *Client) Prompt(ctx context.Context, message string) (string, error) {
	resp, err := c.Call(ctx, "prompt", struct {
		Message string `json:"message"`
	}{message})
	if err != nil {
		return "", err
	}
	return resp.ID, nil
}

// Abort stops the running turn and withdraws every host tool call still pending, each answered to
// the model as aborted.
func (c *Client) Abort(ctx context.Context) error {
	_, err := c.Call(ctx, "abort", nil)
	return err
}

// GetMessages answers get_messages: every message of the session's current branch.
func (c *Client) GetMessages(ctx context.Context) ([]Message, error) {
	resp, err := c.Call(ctx, "get_messages", nil)
	if err != nil {
		return nil, err
	}
	var data struct {
		Messages []Message `json:"messages"`
	}
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		return nil, fmt.Errorf("omprpc: get_messages's answer does not decode: %w", err)
	}
	return data.Messages, nil
}

// HostToolResult completes the host tool call id with text, as an error when isError: Oh My Pi
// gives the model the text as the tool's result, an error result's as the error's message.
func (c *Client) HostToolResult(id, text string, isError bool) error {
	type content struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	return c.Send(struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		Result struct {
			Content []content `json:"content"`
		} `json:"result"`
		IsError bool `json:"isError,omitempty"`
	}{Type: "host_tool_result", ID: id, Result: struct {
		Content []content `json:"content"`
	}{Content: []content{{Type: "text", Text: text}}}, IsError: isError})
}

// CancelUIRequest answers the extension UI request id as cancelled, which is how a host with no
// one to ask declines a dialog.
func (c *Client) CancelUIRequest(id string) error {
	return c.Send(struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		Cancelled bool   `json:"cancelled"`
	}{Type: "extension_ui_response", ID: id, Cancelled: true})
}
