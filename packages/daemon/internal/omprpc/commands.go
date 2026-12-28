package omprpc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
)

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

func (c *Client) SetEventFilter(ctx context.Context, events []string) error {
	_, err := c.Call(ctx, "set_event_filter", struct {
		Events []string `json:"events"`
	}{events})
	return err
}

func (c *Client) SetAutoCompaction(ctx context.Context, enabled bool) error {
	_, err := c.Call(ctx, "set_auto_compaction", struct {
		Enabled bool `json:"enabled"`
	}{enabled})
	return err
}

func (c *Client) Entries(ctx context.Context, since string) ([]Entry, error) {
	resp, err := c.Call(ctx, "get_entries", struct {
		Since string `json:"since,omitempty"`
	}{since})
	if err != nil {
		return nil, err
	}
	var data struct {
		Entries []Entry `json:"entries"`
	}
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		return nil, fmt.Errorf("omprpc: get_entries's answer does not decode: %w", err)
	}
	return data.Entries, nil
}

func (c *Client) Leaf(ctx context.Context) (string, error) {
	resp, err := c.Call(ctx, "get_messages_page", struct {
		Limit int `json:"limit"`
	}{1})
	if err != nil {
		return "", err
	}
	var page struct {
		NextCursor string `json:"nextCursor"`
	}
	if err := json.Unmarshal(resp.Data, &page); err != nil {
		return "", fmt.Errorf("omprpc: get_messages_page's answer does not decode: %w", err)
	}
	if page.NextCursor == "" {
		return "", nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(page.NextCursor)
	var cursor struct {
		Version int     `json:"version"`
		LeafID  *string `json:"leafId"`
	}
	if err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.Version != 1 {
		return "", fmt.Errorf("omprpc: get_messages_page's cursor is not the pin's version 1 of it: %q", page.NextCursor)
	}
	if cursor.LeafID == nil {
		return "", nil
	}
	return *cursor.LeafID, nil
}

func (c *Client) Prompt(ctx context.Context, message string) (string, error) {
	resp, err := c.Call(ctx, "prompt", struct {
		Message string `json:"message"`
	}{message})
	if err != nil {
		return "", err
	}
	return resp.ID, nil
}

func (c *Client) Abort(ctx context.Context) error {
	if _, err := c.Call(ctx, "abort", nil); err != nil {
		return err
	}
	c.aborted.Store(true)
	return nil
}

func (c *Client) NegotiateProtocol(ctx context.Context) error {
	_, err := c.Call(ctx, "negotiate_protocol", struct {
		ProtocolVersion int `json:"protocolVersion"`
	}{2})
	return err
}

const messagesPage = 256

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

func (c *Client) CancelUIRequest(id string) error {
	return c.Send(struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		Cancelled bool   `json:"cancelled"`
	}{Type: "extension_ui_response", ID: id, Cancelled: true})
}
