package omprpc

import (
	"context"
	"encoding/base64"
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

// SetAutoCompaction turns Oh My Pi's own compaction of the session on or off for this process
// alone (set_auto_compaction, rpc-mode.ts at the pin): an override of the setting
// compaction.enabled that outranks every configuration file and that Oh My Pi writes into no
// settings file and no session entry (SessionMaintenance.setAutoCompactionEnabled with persist
// false, session/session-maintenance.ts).
func (c *Client) SetAutoCompaction(ctx context.Context, enabled bool) error {
	_, err := c.Call(ctx, "set_auto_compaction", struct {
		Enabled bool `json:"enabled"`
	}{enabled})
	return err
}

// Entries answers get_entries: the entries of the session written after the entry since, or every
// entry where since is "" (Entry), in the order the session holds them (selectRpcEntries,
// modes/rpc/rpc-compat.ts at the pin). Oh My Pi answers an error for a since it does not hold.
// Every entry of a long session is a long answer, read whole under protocol 2 (NegotiateProtocol)
// up to the 64 MiB a reassembled frame may hold.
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

// Leaf answers the id of the session's leaf entry, the newest of its current branch, "" where the
// session holds at most one message. No command of the pin answers the leaf alone: get_entries and
// get_tree answer it beside every entry, and get_messages_page's answer holds it only inside the
// cursor of its next page, base64url JSON of {version: 1, sessionId, leafId, messageCount, offset}
// (encodeCursor in modes/rpc/rpc-messages.ts at the pin), which a page of one message carries
// wherever another message follows. So Leaf reads that page and that cursor.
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

// NegotiateProtocol asks Oh My Pi for RPC protocol 2 (negotiate_protocol, rpc-mode.ts at the pin),
// under which it writes a frame longer than one 1 MiB line as rpc_chunk lines, which the client
// reassembles (reassemble), up to 64 MiB, where under protocol 1 it answers a command whose answer
// is longer with an error in its place ("RPC response exceeded the transport limit", rpc-frame.ts).
// Oh My Pi writes every frame after its answer to this one under protocol 2.
func (c *Client) NegotiateProtocol(ctx context.Context) error {
	_, err := c.Call(ctx, "negotiate_protocol", struct {
		ProtocolVersion int `json:"protocolVersion"`
	}{2})
	return err
}

// messagesPage is how many messages each get_messages_page asks for: the most a page holds
// (MAX_RPC_MESSAGE_PAGE_LIMIT, modes/rpc/rpc-messages.ts at the pin), which Oh My Pi cuts short
// where the page would pass 768 KiB; a page holds its first message whatever that message's size.
const messagesPage = 256

// EachMessage hands each message of the session's current branch to each, in order, read a page
// at a time with get_messages_page, and stops at the first error each answers. get_messages
// answers in one frame, so a session is read by pages, which Oh My Pi keeps near 768 KiB; a page
// holds its first message whatever its size, so a session with a message past the 1 MiB line
// bound is read only under protocol 2 (NegotiateProtocol), and one past the 64 MiB a reassembled
// frame may hold not at all. Oh My Pi refuses a page while the session streams or compacts
// (session_busy), and a page of a session that changed since the first (stale_cursor): each is the
// call's error here.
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
