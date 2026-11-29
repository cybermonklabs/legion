package shimwire

import (
	"strconv"
	"strings"
)

// The names of a microVM role's agent preload, which a process other than the shim writes or
// reads. A microVM pod's launcher names pi-legion's preload module to each generation it starts
// under role-init (AgentPreloadVariable, internal/launcher's agentPreloadEnv), and `legion
// worker-shim` hands that module to the agent's exec alone (PreloadedAgentEnv): Bun runs it in the
// agent's process before Oh My Pi's own code, and it makes the agent not dumpable before the
// agent's first connection to the generation's session socket, where the launcher's session peer
// check refuses an agent that is still dumpable. The module reads NotDumpableParentVariable under
// the same name (packages/pi-legion/preload/not-dumpable.ts, NOT_DUMPABLE_PARENT), so a rename on
// one side is a rename on the other.
const (
	// AgentPreloadVariable is the preload module's path, in the environment a microVM pod's
	// launcher starts a role's generation with, and in no other.
	AgentPreloadVariable = "LEGION_AGENT_PRELOAD"
	// NotDumpableParentVariable is the shim's own pid, in decimal: the module makes a process not
	// dumpable only where that pid is its parent, which only the agent's is.
	NotDumpableParentVariable = "LEGION_NOT_DUMPABLE_PARENT"
	// BunOptionsVariable is Bun's own: the options Bun reads as if its command line began with
	// them, which a compiled Bun program such as Oh My Pi reads too.
	BunOptionsVariable = "BUN_OPTIONS"
)

// PreloadedAgentEnv is env, the agent's environment as the shim builds it, with the preload
// module that AgentPreloadVariable names added for the agent to load: `--preload=<module>` after
// the options BUN_OPTIONS holds, joined by a space, or alone where it holds none, and
// NotDumpableParentVariable set to shim, the shim's own pid. The option is written with `=`, the
// one form under which `bun build`, `bun install` and `bun test` still read their own command.
// Where env names no module (a gVisor pod's generation, the controller's single-role form, a
// tmux pane) it answers env as it is. A name env holds more than once is read by its last value,
// as exec reads it.
func PreloadedAgentEnv(env []string, shim int) []string {
	module := lastValue(env, AgentPreloadVariable)
	if module == "" {
		return env
	}
	options := "--preload=" + module
	if kept := lastValue(env, BunOptionsVariable); strings.TrimSpace(kept) != "" {
		options = kept + " " + options
	}
	out := make([]string, 0, len(env)+2)
	for _, entry := range env {
		if !strings.HasPrefix(entry, BunOptionsVariable+"=") && !strings.HasPrefix(entry, NotDumpableParentVariable+"=") {
			out = append(out, entry)
		}
	}
	return append(out, BunOptionsVariable+"="+options, NotDumpableParentVariable+"="+strconv.Itoa(shim))
}

// lastValue is name's value in env, the last entry naming it, "" where none does.
func lastValue(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return value
		}
	}
	return ""
}
