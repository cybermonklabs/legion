package sandbox

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// withSetup is a deployment that names testSetup and whose runtime.kubernetes.sandbox is block's.
func withSetup(block func(*Options)) func(*Options) {
	return func(o *Options) {
		block(o)
		o.Setup = testSetup
	}
}

// startScriptOf is the script of the start wrapper an Oh My Pi start's agent argv runs in: the
// argv after the shim's `--`, `/bin/sh -c <script> legion-start <n> …`.
func startScriptOf(t *testing.T, start shimwire.LauncherStart) string {
	t.Helper()
	agent := start.Argv[slices.Index(start.Argv, "--")+1:]
	if len(agent) < 5 || agent[0] != "/bin/sh" || agent[1] != "-c" || agent[3] != startName {
		t.Fatalf("the agent command is %q, want /bin/sh -c <script> %s <n> <setup…> <agent…>", agent, startName)
	}
	return agent[2]
}

// A role started in a pod that runs in a microVM runs its start wrapper's work, here the
// deployment's setup command, in a user namespace nested under the shim's, and a role started in a
// gVisor pod runs it in the shim's own. The microVM start's script is exactly
// shimwire.StartScript("", true), which internal/launcher's case for the start wrapper runs
// (TestAMicroVMStartWrappersSetupLeavesNoProcessThatCanActAsTheAgent), so that case runs the text
// this runtime sends.
func TestAMicroVMPodsStartWrapperNestsItsWorkAndAGVisorPodsDoesNot(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		block  func(*Options)
		nested bool
	}{
		"a gVisor pod":  {sandboxBlock(SandboxGVisor), false},
		"a microVM pod": {sandboxBlock(SandboxMicroVM), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(withSetup(tc.block)))
			g.spawn(workerSpec(t))
			if got, want := startScriptOf(t, lastStart(t, g, workerToken)), shimwire.StartScript("", tc.nested); got != want {
				t.Errorf("the start wrapper's script is\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// A role started in a pod that a launch keeps after its issue's sandbox moved is started as that
// pod was built, its start wrapper included: a microVM pod kept after its issue moved to gVisor
// still runs its role's setup command in a nested user namespace, since the guest under it still
// has no Yama, and a gVisor pod kept after its issue moved to a microVM is sent a gVisor pod's
// wrapper. Each sandbox move drains, so the launch keeps the pod.
func TestAKeptPodsStartWrapperNestsAsThePodWasBuilt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		built, now func(*Options)
		nested     bool
	}{
		"a microVM pod kept after its issue moved to gVisor":   {sandboxBlock(SandboxMicroVM), sandboxBlock(SandboxGVisor), true},
		"a gVisor pod kept after its issue moved to a microVM": {sandboxBlock(SandboxGVisor), sandboxBlock(SandboxMicroVM), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(withSetup(tc.built)))
			spec := workerSpec(t)
			loc := g.spawn(spec)
			r2 := restartedOver(t, g, loc, withSetup(tc.now))
			if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
				t.Fatalf("the pod has drifted from nothing, so this case proves nothing")
			}
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
			kept, err := r2.Resume(g.ctx, &loc, spec)
			if err != nil {
				t.Fatalf("Resume: %v", err)
			}
			if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("Resume replaced the pod; this case is about the pod a launch keeps")
			}
			if got, want := startScriptOf(t, startSent(t, g, 2)), shimwire.StartScript("", tc.nested); got != want {
				t.Errorf("the start wrapper's script is\n%s\nwant\n%s", got, want)
			}
		})
	}
}
