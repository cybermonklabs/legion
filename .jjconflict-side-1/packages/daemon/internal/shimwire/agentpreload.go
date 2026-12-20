package shimwire

import (
	"slices"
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

// PreloadedAgentEnv is the agent's environment as the shim starts it: own, the shim's own
// environment, which its launcher built, with provider, the overlay of the provider env files
// (internal/shim's Config.ProviderEnv), after it, so a provider's value of any name wins, BUN_OPTIONS
// included, but for AgentPreloadVariable and NotDumpableParentVariable, which only the launcher and
// the shim set and which are taken out of provider first. Where own names a module
// (AgentPreloadVariable, which a microVM pod's launcher sets), the module is added for the agent to
// load: `--preload=<module>` after the options BUN_OPTIONS then holds, joined by a space, or alone
// where it holds none, and NotDumpableParentVariable set to shim, the shim's own pid, by which the
// module knows the agent, the shim's direct child. The option is written with `=`, the one form
// under which `bun build`, `bun install` and `bun test` still read their own command. Where own
// names no module (a gVisor pod's generation, the controller's single-role form, a tmux pane),
// nothing is added. A name held more than once is read by its last value, as exec reads it.
func PreloadedAgentEnv(own, provider []string, shim int) []string {
	env := append(slices.Clone(own), WithoutEnv(provider, AgentPreloadVariable, NotDumpableParentVariable)...)
	module := EnvValue(own, AgentPreloadVariable)
	if module == "" {
		return env
	}
	options := "--preload=" + module
	if kept := EnvValue(env, BunOptionsVariable); strings.TrimSpace(kept) != "" {
		options = kept + " " + options
	}
	return append(WithoutEnv(env, BunOptionsVariable, NotDumpableParentVariable),
		BunOptionsVariable+"="+options, NotDumpableParentVariable+"="+strconv.Itoa(shim))
}
