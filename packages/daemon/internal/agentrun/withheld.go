package agentrun

import (
	"encoding/json"
	"slices"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/cybermonklabs/legion/packages/daemon/internal/acphub"
	"github.com/cybermonklabs/legion/packages/envoy/acpclient"
)

func commandIn(blocks []acp.ContentBlock) string {
	if len(blocks) == 0 || blocks[0].Text == nil {
		return ""
	}
	command, found := strings.CutPrefix(strings.TrimSpace(blocks[0].Text.Text), "/")
	words := strings.Fields(command)
	if !found || len(words) == 0 {
		return ""
	}
	return strings.ToLower(words[0])
}

func (r *runner) refuses(m acphub.Message) *acp.RequestError {
	reason := r.program.Withholds()[commandIn(m.Blocks)]
	if reason == "" {
		return nil
	}
	return r.refuse(m, reason)
}

func (r *runner) refuse(m acphub.Message, reason string) *acp.RequestError {
	r.hub.Refused(m, reason)
	return acp.NewInvalidRequest(map[string]string{"reason": reason})
}

func (r *runner) offered(update acpclient.Update) json.RawMessage {
	if update.Typed == nil || update.Typed.Update.AvailableCommandsUpdate == nil {
		return update.Raw
	}
	sent, commands := *update.Typed, *update.Typed.Update.AvailableCommandsUpdate
	names := make(map[string]bool)
	for _, command := range commands.AvailableCommands {
		names[strings.ToLower(command.Name)] = true
	}
	r.mu.Lock()
	if r.conversation == "" || string(update.SessionID) == r.conversation {
		r.commands = names
	}
	r.mu.Unlock()
	held := r.program.Withholds()
	if len(held) == 0 {
		return update.Raw
	}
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
