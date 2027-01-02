package hooks

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/clikit"
)

var hookForms = map[Host]map[string]string{
	Claude: {
		"session-hook open-asks":       "session-start",
		"session-hook dispatch-first":  "dispatch-first",
		"session-hook answers":         "answers",
		"session-hook no-native-ask":   "no-native-ask",
		"session-hook stop-open-asks":  "stop-open-asks",
		"session-hook answers-refresh": "answers-refresh",
		"session-title-hook":           "title",
		"prompt-notice-hook":           "prompt-notice",
	},
	Codex: {
		"codex-hook session-start":     "session-start",
		"codex-hook session-end":       "session-end",
		"codex-prompt-hook":            "prompt",
		"codex-tool-hook":              "tool",
		"session-hook dispatch-first":  "dispatch-first",
		"session-hook answers":         "answers",
		"session-hook no-native-ask":   "no-native-ask",
		"session-hook stop-open-asks":  "stop-open-asks",
		"session-hook answers-refresh": "answers-refresh",
	},
}

var exitProcess = os.Exit

// Run runs one hook for `agent-host hook <args> --host <host>`. args name the hook in the form the
// plugins' hooks.json gives the Bun script and its mode (for example "session-hook answers" or
// "codex-tool-hook"), or by the hook's own name, and the words after the name are the hook's
// arguments. A hook that exits with a code other than 0 ends the process with that code and writes
// nothing more, as the Bun hook does.
func Run(ctx context.Context, args []string, host agentsession.Harness, lookup agentsession.Lookup, in io.Reader, out, errOut io.Writer, _ func(context.Context, string, string, string) (string, error)) error {
	name, rest, ok := dutyOf(Host(host), args)
	if !ok {
		return clikit.Usage(fmt.Sprintf("Unknown %s hook arguments %q.", host, args))
	}
	process := &Process{Stdin: in, Stdout: out, Stderr: errOut}
	if lookup != nil {
		process.Lookup = lookup
	}
	code, err := runDuty(ctx, process, duties[name], string(host), rest)
	if err != nil {
		return clikit.Usage(err.Error())
	}
	if code != 0 {
		exitProcess(code)
	}
	return nil
}

func dutyOf(host Host, args []string) (string, []string, bool) {
	if len(args) == 0 {
		return "", nil, false
	}
	forms := hookForms[host]
	if len(args) > 1 {
		if name, ok := forms[args[0]+" "+args[1]]; ok {
			return name, args[2:], true
		}
	}
	if name, ok := forms[args[0]]; ok {
		return name, args[1:], true
	}
	if _, ok := duties[args[0]]; ok {
		return args[0], args[1:], true
	}
	return "", nil, false
}
