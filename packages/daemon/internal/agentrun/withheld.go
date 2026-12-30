package agentrun

import (
	"encoding/json"
	"slices"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/acphub"
)

func (r *runner) refuses(m acphub.Message) *acp.RequestError {
	if len(m.Blocks) == 0 || m.Blocks[0].Text == nil {
		return nil
	}
	command, found := strings.CutPrefix(strings.TrimSpace(m.Blocks[0].Text.Text), "/")
	words := strings.Fields(command)
	if !found || len(words) == 0 {
		return nil
	}
	reason := r.program.Withholds()[strings.ToLower(words[0])]
	if reason == "" {
		return nil
	}
	r.hub.Refused(m, reason)
	return acp.NewInvalidRequest(map[string]string{"reason": reason})
}

func (r *runner) offered(update acpclient.Update) json.RawMessage {
	held := r.program.Withholds()
	if len(held) == 0 || update.Typed == nil || update.Typed.Update.AvailableCommandsUpdate == nil {
		return update.Raw
	}
	sent, commands := *update.Typed, *update.Typed.Update.AvailableCommandsUpdate
	commands.AvailableCommands = slices.DeleteFunc(slices.Clone(commands.AvailableCommands), func(command acp.AvailableCommand) bool {
		return held[strings.ToLower(command.Name)] != ""
	})
	sent.Update.AvailableCommandsUpdate = &commands
	raw, err := json.Marshal(sent)
	if err != nil {
		r.log.Error("the clients do not get the program's commands", "error", err)
		return nil
	}
	return raw
}
