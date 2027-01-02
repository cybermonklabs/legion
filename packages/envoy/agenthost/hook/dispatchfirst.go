package hook

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/agenthost/dispatchsettings"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func init() {
	register(Duty{
		Name:  "dispatch-first",
		Short: "Load the dispatch-first skill into a session that has Dispatch (SessionStart, SubagentStart)",
		Hosts: []Host{Claude, Codex},
		Run:   runDispatchFirst,
	})
}

var dispatchFirstInputSchema = []zodField{
	{Key: "hook_event_name", Enum: []string{"SessionStart", "SubagentStart"}},
	{Key: "session_id", Optional: true},
	{Key: "cwd", Optional: true},
}

var dispatchFirstFrontMatter = regexp.MustCompile(`\A---\n(?s:.*?)\n---\n`)

func runDispatchFirst(ctx context.Context, run *Run) int {
	value, err := run.ParseInput()
	if err != nil {
		return run.Crash(err)
	}
	input, err := parseZodObject(value, dispatchFirstInputSchema)
	if err != nil {
		return run.Crash(err)
	}
	event, _ := optionalString(input, "hook_event_name")
	session, _ := optionalString(input, "session_id")
	var cwd *string
	if text, ok := optionalString(input, "cwd"); ok {
		cwd = &text
	}
	chosen := dispatchsettings.SessionConfigFile(string(run.Host), run.SettingsEnv())
	result := dispatchsettings.Resolve(ctx, chosen, run.SettingsEnv(), dispatchsettings.Options{
		Cwd:     run.projectDirectory(run.cwdOr(cwd)),
		Session: session,
		Held:    &run.Held,
		Stderr:  run.Held.Writer(run.Stderr),
	})
	if !result.Dispatch.Enabled {
		return 0
	}
	root, ok := run.ConfiguredEnv("CLAUDE_PLUGIN_ROOT")
	if !ok {
		return run.Crash(errors.New("CLAUDE_PLUGIN_ROOT is unset; Claude Code sets it for every plugin hook"))
	}
	additional, err := readDispatchFirstContext(filepath.Join(root, "skills", "dispatch-first", "SKILL.md"))
	if err != nil {
		return run.Crash(err)
	}
	run.Out(hookkit.StringifyValue(hookkit.Object{{Key: "hookSpecificOutput", Value: hookkit.Object{
		{Key: "hookEventName", Value: event},
		{Key: "additionalContext", Value: additional},
	}}}))
	return 0
}

func readDispatchFirstContext(file string) (string, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		call, path := "open", file
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) && pathErr.Op == "read" {
			call, path = "read", ""
		}
		return "", errors.New("the dispatch-first skill " + file + " could not be read: " + hookkit.MessageFor(hookkit.NodeError(err, call, path, "")))
	}
	skill := hookkit.DecodeUTF8(raw)
	if match := dispatchFirstFrontMatter.FindStringIndex(skill); match != nil {
		skill = skill[match[1]:]
	}
	return strings.Join([]string{
		"<dispatch-first-skill>",
		"This session has Dispatch, so the dispatch-first skill is loaded for it. Follow it.",
		"",
		hookkit.TrimJS(skill),
		"</dispatch-first-skill>",
	}, "\n"), nil
}
