package sandbox

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAnOmpLaunchTracesIntentsUnlessTheOperatorSaysOtherwise(t *testing.T) {
	t.Parallel()
	claude := workerSpec(t)
	claude.Backend = runtime.BackendClaude
	for name, tc := range map[string]struct {
		spec     runtime.SpawnSpec
		operator map[string]string
		want     string
	}{
		"a role":                {workerSpec(t), nil, "1"},
		"the controller":        {controllerSpec(t), nil, "1"},
		"a role, switched off":  {workerSpec(t), map[string]string{runtime.IntentTracingVariable: "0"}, "0"},
		"a role on Claude Code": {claude, nil, ""},
	} {
		opts := testOptions()
		opts.Pod = operatorPod()
		opts.Pod.Env = tc.operator
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		l := launchOf(t, r, tc.spec)
		if got := startEnv(launcherCommand(l, r))[runtime.IntentTracingVariable]; got != tc.want {
			t.Errorf("%s starts with %s = %q, want %q", name, runtime.IntentTracingVariable, got, tc.want)
		}
		if got, set := envOf(containerNamed(t, r.podTemplate(l).Spec, l.kind.container()))[runtime.IntentTracingVariable]; set {
			t.Errorf("%s has %q in its pod manifest, want it in the launch alone: it would replace every running pod", name, got)
		}
	}
}
