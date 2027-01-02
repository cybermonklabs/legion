package ohmypi

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

const longestTimeout = float64(time.Hour / time.Second)

const longestTitle = 4000

var (
	waiting = []string{"eval", "task", "wait"}
	timed   = []string{"bash", "debug", "eval", "lsp"}
)

// Call gives the tool of a call and the time limit in its input, in seconds. Oh My Pi tells both when the call
// starts, and not again. It lowers a longer limit to an hour, and a limit of zero means none.
//
// A call of task or wait lasts as long as the subagent, the job or the message that it waits for. So can one of eval:
// its time limit stands still while the code waits for a subagent or for another tool. A command that starts a
// service waits until the service is ready, for which the input has a limit of its own.
func (o *OhMyPi) Call(update acpclient.Update) agentrun.ToolCall {
	var params struct {
		Update struct {
			Tool  string `json:"name"`
			Input struct {
				Timeout float64 `json:"timeout"`
				Ready   struct {
					Timeout float64 `json:"timeout"`
				} `json:"ready"`
			} `json:"rawInput"`
		} `json:"update"`
	}
	_ = json.Unmarshal(update.Raw, &params)
	tool, input := params.Update.Tool, params.Update.Input
	read := agentrun.ToolCall{Name: tool, Waits: slices.Contains(waiting, tool)}
	if slices.Contains(timed, tool) {
		seconds := max(0, min(max(input.Timeout, input.Ready.Timeout), longestTimeout))
		read.Deadline = time.Duration(seconds * float64(time.Second))
	}
	return read
}

// Unanswered reads them in the conversation, because Oh My Pi leaves each call without a result out of what it sends
// again. A later message begins another turn.
func (o *OhMyPi) Unanswered(id string) ([]journal.Call, error) {
	var open []journal.Call
	err := o.scan(id, []string{`"type":"toolCall"`, `"role":"toolResult"`, `"role":"user"`}, lookup, func(line row) bool {
		switch {
		case line.Message.Role == "user":
			open = nil
		case line.Message.Role == "toolResult":
			open = slices.DeleteFunc(open, func(call journal.Call) bool { return call.ID == line.Message.Call })
		case line.answers():
			for _, part := range line.Message.Content {
				if part.Type == "toolCall" {
					open = append(open, journal.Call{ID: part.ID, Title: title(part.Tool, part.Input)})
				}
			}
		}
		return true
	})
	return open, err
}

// title is the one that Oh My Pi gives a call when it starts.
func title(tool string, arguments json.RawMessage) string {
	var input struct {
		Command string `json:"command"`
		Intent  string `json:"i"`
		Path    string `json:"path"`
	}
	_ = json.Unmarshal(arguments, &input)
	text := tool
	switch {
	case tool == "bash" && input.Command != "":
		text = "$ " + input.Command
	case input.Intent != "":
		text = input.Intent
	case input.Path != "":
		text = tool + ": " + input.Path
	}
	if len(text) > longestTitle {
		text = strings.ToValidUTF8(text[:longestTitle], "") + "…"
	}
	return text
}
