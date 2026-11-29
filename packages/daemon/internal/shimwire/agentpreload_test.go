package shimwire

import (
	"slices"
	"testing"
)

// The agent's environment loads the preload a microVM pod's launcher names, and only there: the
// module goes after the options BUN_OPTIONS already holds, or alone where it holds none or holds
// blanks, and the shim's pid replaces whatever parent the environment named. With no module named,
// as in a gVisor pod or a tmux pane, the environment is answered as it was, a BUN_OPTIONS or a
// stray parent of its own kept as it was.
func TestTheAgentLoadsThePreloadOnlyWhereTheLauncherNamesIt(t *testing.T) {
	const module = "/opt/legion/pi-legion/preload/not-dumpable.ts"
	named := AgentPreloadVariable + "=" + module
	for _, tc := range []struct {
		name string
		env  []string
		want []string
	}{
		{"options of the pod's own", []string{"PATH=/bin", named, BunOptionsVariable + "=--smol --silent", NotDumpableParentVariable + "=1"},
			[]string{"PATH=/bin", named, BunOptionsVariable + "=--smol --silent --preload=" + module, NotDumpableParentVariable + "=4242"}},
		{"no options", []string{"PATH=/bin", named},
			[]string{"PATH=/bin", named, BunOptionsVariable + "=--preload=" + module, NotDumpableParentVariable + "=4242"}},
		{"blank options", []string{named, BunOptionsVariable + "=  "},
			[]string{named, BunOptionsVariable + "=--preload=" + module, NotDumpableParentVariable + "=4242"}},
		{"options named twice, the last of which exec reads", []string{BunOptionsVariable + "=--hot", named, BunOptionsVariable + "=--smol"},
			[]string{named, BunOptionsVariable + "=--smol --preload=" + module, NotDumpableParentVariable + "=4242"}},
		{"no module", []string{"PATH=/bin", BunOptionsVariable + "=--smol", NotDumpableParentVariable + "=1"},
			[]string{"PATH=/bin", BunOptionsVariable + "=--smol", NotDumpableParentVariable + "=1"}},
		{"an empty module", []string{"PATH=/bin", AgentPreloadVariable + "="}, []string{"PATH=/bin", AgentPreloadVariable + "="}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			given := slices.Clone(tc.env)
			if got := PreloadedAgentEnv(given, 4242); !slices.Equal(got, tc.want) {
				t.Errorf("PreloadedAgentEnv(%q) = %q, want %q", tc.env, got, tc.want)
			}
			if !slices.Equal(given, tc.env) {
				t.Errorf("PreloadedAgentEnv changed the environment it was given to %q", given)
			}
		})
	}
}
