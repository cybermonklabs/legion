package shimwire

import (
	"slices"
	"strconv"
	"strings"
)

const (
	AgentPreloadVariable      = "LEGION_AGENT_PRELOAD"
	NotDumpableParentVariable = "LEGION_NOT_DUMPABLE_PARENT"
	BunOptionsVariable        = "BUN_OPTIONS"
)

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
