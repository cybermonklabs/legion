package hooks

import (
	"context"

	"github.com/sjawhar/envoy/agenthost/hooks/dispatchsettings"
)

func init() {
	register(Duty{
		Name:  "no-native-ask",
		Short: "Deny AskUserQuestion where Dispatch is on (PreToolUse)",
		Hosts: []Host{Claude},
		Run:   runNoNativeAsk,
	})
}

var noNativeAskInputSchema = []zodField{
	{Key: "tool_name"},
	{Key: "session_id", Optional: true},
	{Key: "cwd", Optional: true},
}

const noNativeAskDeny = "{\"hookSpecificOutput\":{\"hookEventName\":\"PreToolUse\",\"permissionDecision\":\"deny\",\"permissionDecisionReason\":\"AskUserQuestion is off because Dispatch is on in this directory: ask the person with `dispatch ask` instead. If `dispatch ask` says Dispatch is off, ask the person in your reply.\"}}"

func runNoNativeAsk(ctx context.Context, run *Invocation) int {
	value, err := run.ParseInput()
	if err != nil {
		return run.Crash(err)
	}
	input, err := parseZodObject(value, noNativeAskInputSchema)
	if err != nil {
		return run.Crash(err)
	}
	if tool, _ := optionalString(input, "tool_name"); tool != "AskUserQuestion" {
		return 0
	}
	session, _ := optionalString(input, "session_id")
	var cwd *string
	if text, ok := optionalString(input, "cwd"); ok {
		cwd = &text
	}
	shellValues := map[string]string{"DISPATCH_HOST": "claude"}
	if chosen := dispatchsettings.SessionConfigFile(string(run.Host), run.SettingsEnv()); chosen.Error == "" {
		shellValues["ENVOY_CONFIG_FILE"] = chosen.Path
	}
	shell := run.SettingsEnv().With(shellValues)
	file, handed := dispatchsettings.HandedConfigFile(shell)
	if !handed {
		file = dispatchsettings.SessionConfigFile(string(run.Host), shell)
	}
	result := dispatchsettings.Resolve(ctx, file, shell, dispatchsettings.Options{
		Cwd:        run.cwdOr(cwd),
		Session:    session,
		TokenFiles: true,
		Held:       &run.Held,
		Stderr:     run.Held.Writer(run.Stderr),
	})
	if result.Dispatch.Enabled {
		run.Out(noNativeAskDeny)
	}
	return 0
}
