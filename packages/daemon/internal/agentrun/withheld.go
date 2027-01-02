package agentrun

import (
	"encoding/json"
	"slices"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/acphub"
)

const planMode = "plan"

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

func (r *runner) withoutPlan(options []acp.SessionConfigOption) []acp.SessionConfigOption {
	offered := slices.Clone(options)
	for i, option := range options {
		if option.Select == nil || option.Select.Id != r.program.PlanSetting() {
			continue
		}
		setting := *option.Select
		if all := setting.Options.Ungrouped; all != nil {
			setting.Options.Ungrouped = new(withoutPlanIn(*all))
		}
		if all := setting.Options.Grouped; all != nil {
			groups := slices.Clone(*all)
			for k := range groups {
				groups[k].Options = withoutPlanIn(groups[k].Options)
			}
			setting.Options.Grouped = &groups
		}
		offered[i].Select = &setting
	}
	return offered
}

func withoutPlanIn[Options ~[]acp.SessionConfigSelectOption](options Options) Options {
	return slices.DeleteFunc(slices.Clone(options), func(option acp.SessionConfigSelectOption) bool { return option.Value == planMode })
}

func withoutPlanMode(modes []acp.SessionMode) []acp.SessionMode {
	return slices.DeleteFunc(slices.Clone(modes), func(mode acp.SessionMode) bool { return mode.Id == planMode })
}

// repeated says whether the update is a warning that the agent program gave before in the same session, since the
// launcher started. Codex gives the same warning at each turn, and a person reads it once.
func (r *runner) repeated(update acpclient.Update) bool {
	if update.Typed == nil || update.Typed.Update.Notice == nil || update.Typed.Update.Notice.Severity != acp.NoticeSeverityWarning {
		return false
	}
	warning := string(update.SessionID) + "\n" + update.Typed.Update.Notice.Title
	if text := update.Typed.Update.Notice.Description; text != nil {
		warning += "\n" + *text
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.warned[warning] {
		return true
	}
	r.warned[warning] = true
	return false
}

func (r *runner) offered(update acpclient.Update) json.RawMessage {
	switch {
	case update.Typed == nil:
		return update.Raw
	case update.Typed.Update.ConfigOptionUpdate != nil:
		sent, settings := *update.Typed, *update.Typed.Update.ConfigOptionUpdate
		settings.ConfigOptions = r.withoutPlan(settings.ConfigOptions)
		sent.Update.ConfigOptionUpdate = &settings
		return r.encoded(sent)
	case update.Typed.Update.AvailableCommandsUpdate == nil:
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
	return r.encoded(sent)
}

func (r *runner) encoded(sent acp.SessionNotification) json.RawMessage {
	raw, err := json.Marshal(sent)
	if err != nil {
		r.log.Error("the clients do not get an update of the program", "error", err)
		return nil
	}
	return raw
}
