package ohmypi

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/envoy/acpclient"
)

const longestTimeout = float64(time.Hour / time.Second)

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
