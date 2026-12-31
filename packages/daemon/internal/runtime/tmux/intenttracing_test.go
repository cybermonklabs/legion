package tmux

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAnOmpPaneTracesIntentsUnlessTheOperatorSaysOtherwise(t *testing.T) {
	t.Parallel()
	pane := func(spec runtime.SpawnSpec, operator map[string]string) []string {
		pairs := panePairs(spec, PaneInputs{StateDir: "/state", OperatorEnv: operator}, nil)
		return slices.DeleteFunc(pairs, func(pair string) bool {
			return !strings.HasPrefix(pair, runtime.IntentTracingVariable+"=")
		})
	}
	role := testSpec()
	controller := controllerSpec(t, "omp")
	claude := testSpec()
	claude.Backend = runtime.BackendClaude
	off := map[string]string{runtime.IntentTracingVariable: "0"}
	for name, tc := range map[string]struct {
		spec     runtime.SpawnSpec
		operator map[string]string
		want     []string
	}{
		"a role":                          {role, nil, []string{"PI_INTENT_TRACING=1"}},
		"the controller":                  {controller, nil, []string{"PI_INTENT_TRACING=1"}},
		"a role, switched off":            {role, off, []string{"PI_INTENT_TRACING=0"}},
		"a role on Claude Code":           {claude, nil, nil},
		"a role on Claude Code, with off": {claude, off, nil},
	} {
		if got := pane(tc.spec, tc.operator); !slices.Equal(got, tc.want) {
			t.Errorf("%s is told %q, want %q", name, got, tc.want)
		}
	}
	if err := refusedPaneVariables(off, nil); err != nil {
		t.Errorf("pane_env may not switch intents off: %v", err)
	}
}
