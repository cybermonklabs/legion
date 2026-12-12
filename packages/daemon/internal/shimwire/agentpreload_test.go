package shimwire

import (
	"slices"
	"testing"
)

// The agent's environment loads the preload a microVM pod's launcher names, and only there: the
// module goes after the options BUN_OPTIONS already holds, or alone where it holds none or holds
// blanks, and the shim's pid replaces whatever parent the environment named. With no module named,
// as in a gVisor pod or a tmux pane, the environment is answered as it was, a BUN_OPTIONS or a
// stray parent of its own kept as it was. A provider env file comes after the shim's own
// environment and wins for every name, BUN_OPTIONS among them, but names neither the module nor the
// parent: only the launcher names the module, and only the shim the parent.
func TestTheAgentLoadsThePreloadOnlyWhereTheLauncherNamesIt(t *testing.T) {
	const module = "/opt/legion/pi-legion/preload/not-dumpable.ts"
	named := AgentPreloadVariable + "=" + module
	for _, tc := range []struct {
		name          string
		own, provider []string
		want          []string
	}{
		{"options of the pod's own", []string{"PATH=/bin", named, BunOptionsVariable + "=--smol --silent", NotDumpableParentVariable + "=1"}, nil,
			[]string{"PATH=/bin", named, BunOptionsVariable + "=--smol --silent --preload=" + module, NotDumpableParentVariable + "=4242"}},
		{"no options", []string{"PATH=/bin", named}, nil,
			[]string{"PATH=/bin", named, BunOptionsVariable + "=--preload=" + module, NotDumpableParentVariable + "=4242"}},
		{"blank options", []string{named, BunOptionsVariable + "=  "}, nil,
			[]string{named, BunOptionsVariable + "=--preload=" + module, NotDumpableParentVariable + "=4242"}},
		{"options named twice, the last of which exec reads", []string{BunOptionsVariable + "=--hot", named, BunOptionsVariable + "=--smol"}, nil,
			[]string{named, BunOptionsVariable + "=--smol --preload=" + module, NotDumpableParentVariable + "=4242"}},
		{"no module", []string{"PATH=/bin", BunOptionsVariable + "=--smol", NotDumpableParentVariable + "=1"}, nil,
			[]string{"PATH=/bin", BunOptionsVariable + "=--smol", NotDumpableParentVariable + "=1"}},
		{"an empty module", []string{"PATH=/bin", AgentPreloadVariable + "="}, nil, []string{"PATH=/bin", AgentPreloadVariable + "="}},
		{"a provider's options, which win over the pod's", []string{named, BunOptionsVariable + "=--smol"},
			[]string{"API_KEY=k", BunOptionsVariable + "=--hot"},
			[]string{named, "API_KEY=k", BunOptionsVariable + "=--hot --preload=" + module, NotDumpableParentVariable + "=4242"}},
		{"a provider that names a module and a parent where the launcher names none", []string{"PATH=/bin", BunOptionsVariable + "=--smol"},
			[]string{"API_KEY=k", AgentPreloadVariable + "=/elsewhere/preload.ts", NotDumpableParentVariable + "=1"},
			[]string{"PATH=/bin", BunOptionsVariable + "=--smol", "API_KEY=k"}},
		{"a provider that names a module and a parent where the launcher names its own", []string{named},
			[]string{AgentPreloadVariable + "=/elsewhere/preload.ts", NotDumpableParentVariable + "=1"},
			[]string{named, BunOptionsVariable + "=--preload=" + module, NotDumpableParentVariable + "=4242"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			own, provider := slices.Clone(tc.own), slices.Clone(tc.provider)
			if got := PreloadedAgentEnv(own, provider, 4242); !slices.Equal(got, tc.want) {
				t.Errorf("PreloadedAgentEnv(%q, %q) = %q, want %q", tc.own, tc.provider, got, tc.want)
			}
			if !slices.Equal(own, tc.own) || !slices.Equal(provider, tc.provider) {
				t.Errorf("PreloadedAgentEnv changed the environments it was given to %q and %q", own, provider)
			}
		})
	}
}
