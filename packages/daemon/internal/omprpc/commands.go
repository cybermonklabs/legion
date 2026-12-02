package omprpc

import (
	"context"
	"encoding/json"
	"errors"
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
// the model as aborted. Once an abort has succeeded, Close sends none of its own. Oh My Pi writes
// what the abort ended before its answer to it, such as the message_end of the model call it cut
// short, with that call's tokens so far, so the client puts a frame of TypeAbortAnswered into
// Events where the answer came, and a reader that reads Events to that frame has read them all.
func (c *Client) Abort(ctx context.Context) error {
	if _, err := c.Call(ctx, "abort", nil); err != nil {
		return err
	}
	c.aborted.Store(true)
	return nil
}

// messagesPage is how many messages each get_messages_page asks for: the most a page holds
// (MAX_RPC_MESSAGE_PAGE_LIMIT, modes/rpc/rpc-messages.ts at the pin), which Oh My Pi cuts short
// where the page would pass 768 KiB, under the 1 MiB frame bound.
const messagesPage = 256

// EachMessage hands each message of the session's current branch to each, in order, read a page
// at a time with get_messages_page, and stops at the first error each answers. get_messages
// answers in one frame, which a session past the 1 MiB frame bound overflows (Oh My Pi then
// answers it with an error), so a session of any length is read by pages. Oh My Pi refuses a page
// while the session streams or compacts (session_busy), and a page of a session that changed
// since the first (stale_cursor): each is the call's error here.
func (c *Client) EachMessage(ctx context.Context, each func(Message) error) error {
	cursor, read := "", 0
	for {
		resp, err := c.Call(ctx, "get_messages_page", struct {
			Cursor string `json:"cursor,omitempty"`
			Limit  int    `json:"limit"`
		}{cursor, messagesPage})
		if err != nil {
			return err
		}
		var page struct {
			Messages      []Message `json:"messages"`
			NextCursor    string    `json:"nextCursor"`
			TotalMessages int       `json:"totalMessages"`
		}
		if err := json.Unmarshal(resp.Data, &page); err != nil {
			return fmt.Errorf("omprpc: get_messages_page's answer does not decode: %w", err)
		}
		for _, message := range page.Messages {
			if err := each(message); err != nil {
				return err
			}
		}
		read += len(page.Messages)
		switch {
		case page.NextCursor == "" && read != page.TotalMessages:
			return fmt.Errorf("omprpc: get_messages_page gave %d messages of the %d it counts", read, page.TotalMessages)
		case page.NextCursor == "":
			return nil
		case len(page.Messages) == 0 || page.NextCursor == cursor:
			return errors.New("omprpc: get_messages_page gave a page that moves no further")
		}
		cursor = page.NextCursor
	}
}

// GetMessages answers every message of the session's current branch (EachMessage).
func (c *Client) GetMessages(ctx context.Context) ([]Message, error) {
	var messages []Message
	err := c.EachMessage(ctx, func(message Message) error {
		messages = append(messages, message)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return messages, nil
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
