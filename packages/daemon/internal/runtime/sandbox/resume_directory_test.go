package sandbox

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/rolestart"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

var resumeInCWDContracts = Contracts{
	Daemon: api.DaemonAPIVersion(), Floor: api.DaemonAPIFloor(), FirstFloor: api.DaemonAPIFirstFloor,
	ResumeInCWD: api.DaemonAPITaskBranchAdoption(),
}

func keptPodRecordedAt(t *testing.T, recorded, image string) (*rig, *Runtime, runtime.Locator) {
	t.Helper()
	return keptPodOf(t, workerSpec(t), recorded, image)
}

func keptPodOf(t *testing.T, spec runtime.SpawnSpec, recorded, image string) (*rig, *Runtime, runtime.Locator) {
	t.Helper()
	g := newRig(t, nil)
	loc := g.spawn(spec)
	r2 := restartedOver(t, g, loc, func(o *Options) {
		o.Contracts = resumeInCWDContracts
		if image != "" {
			o.Image = image
		}
	})
	holdContract(t, g, r2, loc.Sandbox.Name, recorded)
	if _, drifted := imageDrift(r2.storedPod(loc.Sandbox.Name), r2.image); drifted != (image != "") {
		t.Fatalf("the pod's image drifted %t, want %t, or the case proves nothing of the image", drifted, image != "")
	}
	return g, r2, loc
}

func startsTo(g *rig, token claim.Token) int {
	n := 0
	for _, frame := range g.sent(token) {
		if _, ok := frame.(shimwire.LauncherStart); ok {
			n++
		}
	}
	return n
}

func resumedFromFile(spec runtime.SpawnSpec) runtime.SpawnSpec {
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-"+string(spec.Claim)+"-g2", resumeSession
	return spec
}

func TestAnOhMyPiResumeIntoAPodThatCannotShowResumeInCWDStartsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, recorded string
		spec           func(*testing.T) runtime.SpawnSpec
		token          claim.Token
	}{
		{"recorded below the task-branch entry, by the file", strconv.Itoa(resumeInCWDContracts.ResumeInCWD - 1), func(t *testing.T) runtime.SpawnSpec { return resumedFromFile(workerSpec(t)) }, workerToken},
		{"recorded below the task-branch entry, by the id", strconv.Itoa(resumeInCWDContracts.ResumeInCWD - 1), byIDSpec, workerToken},
		{"recording no maker, by the file", "", func(t *testing.T) runtime.SpawnSpec { return resumedFromFile(workerSpec(t)) }, workerToken},
		{"recording no maker, by the id", "", byIDSpec, workerToken},
		{"a record that is no number, by the file", "not-a-number", func(t *testing.T) runtime.SpawnSpec { return resumedFromFile(workerSpec(t)) }, workerToken},
		{"a reviewer in a pod below the task-branch entry, alive at rollout below the floor", strconv.Itoa(resumeInCWDContracts.ResumeInCWD - 1), func(t *testing.T) runtime.SpawnSpec {
			return resumedFromFile(testSpec(t, otherToken, claim.RoleReviewer, testTree))
		}, otherToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g, r2, loc := keptPodRecordedAt(t, tc.recorded, nextImage)
			var prev *runtime.Locator
			if tc.token == workerToken {
				prev = &loc
			} else {
				g.launcher(tc.token)
			}
			before := startsTo(g, tc.token)
			g.clearActions()

			_, err := r2.Resume(g.ctx, prev, tc.spec(t))

			if !errors.Is(err, runtime.ErrResumeDirectoryUnknown) || !strings.Contains(err.Error(), loc.Sandbox.PodUID) {
				t.Fatalf("Resume into pod %s recorded at %q on another image = %v, want runtime.ErrResumeDirectoryUnknown naming the pod", loc.Sandbox.PodUID, tc.recorded, err)
			}
			if writes := g.writes(); len(writes) > 0 {
				t.Errorf("the refused resume wrote %+v, want nothing of the pod touched", writes)
			}
			if after := startsTo(g, tc.token); after != before {
				t.Errorf("the refused resume sent %d start commands, want none", after-before)
			}
		})
	}
}

// The launcher of so old a pod does not run Oh My Pi itself. If this regresses, supervision drops the claim's
// conversation for a new one before that launcher refuses the start.
func TestAnOhMyPiResumeOverACPIntoAnOldPodIsRefusedAndKeepsItsConversation(t *testing.T) {
	t.Parallel()
	g, r2, loc := keptPodOf(t, childSpec(t), strconv.Itoa(resumeInCWDContracts.ResumeInCWD-1), nextImage)
	spec := ohMyPiAgentSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSession = 2, "boot-implementer-g2", resumeSessionID
	before := startsTo(g, spec.Claim)

	_, err := r2.Resume(g.ctx, &loc, spec)

	if !errors.Is(err, runtime.ErrProgramMissing) || errors.Is(err, runtime.ErrResumeDirectoryUnknown) || errors.Is(err, runtime.ErrSessionFileMissing) ||
		!strings.Contains(err.Error(), "takes no run of "+shimwire.AgentProgramOhMyPi) {
		t.Errorf("the resume into the old pod = %v, want the refusal of a launcher that does not run %s, which drops no conversation", err, shimwire.AgentProgramOhMyPi)
	}
	if after := startsTo(g, spec.Claim); after != before {
		t.Errorf("the refused resume sent %d start commands, want none", after-before)
	}
}

func TestAResumeIntoAPodThatShowsResumeInCWDOrOfClaudeCodeStarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, recorded, image string
		spec                  func(*testing.T) runtime.SpawnSpec
		flagged               bool
	}{
		{"recorded at the task-branch entry, on another image", strconv.Itoa(resumeInCWDContracts.ResumeInCWD), nextImage, func(t *testing.T) runtime.SpawnSpec { return resumedFromFile(workerSpec(t)) }, true},
		{"recorded above the task-branch entry, below this release, on another image", strconv.Itoa(resumeInCWDContracts.ResumeInCWD + 1), nextImage, func(t *testing.T) runtime.SpawnSpec { return resumedFromFile(workerSpec(t)) }, true},
		{"recorded at the floor, on another image", strconv.Itoa(resumeInCWDContracts.Floor), nextImage, func(t *testing.T) runtime.SpawnSpec { return resumedFromFile(workerSpec(t)) }, true},
		{"recorded below the task-branch entry, on the configured image", strconv.Itoa(resumeInCWDContracts.ResumeInCWD - 1), "", func(t *testing.T) runtime.SpawnSpec { return resumedFromFile(workerSpec(t)) }, true},
		{"a Claude Code resume below the task-branch entry, on another image", strconv.Itoa(resumeInCWDContracts.ResumeInCWD - 1), nextImage, claudeResumeSpec, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g, r2, loc := keptPodRecordedAt(t, tc.recorded, tc.image)

			resumed, err := r2.Resume(g.ctx, &loc, tc.spec(t))

			if err != nil || resumed.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("Resume into pod %s recorded at %q = %+v, %v; want it started in that pod", loc.Sandbox.PodUID, tc.recorded, resumed, err)
			}
			argv := startSent(t, g, 2).Argv
			at := slices.IndexFunc(argv, func(word string) bool { return strings.HasPrefix(word, "--resume=") })
			flagged := slices.Contains(argv, "--resume-in-cwd")
			if flagged != tc.flagged || (tc.flagged && (at < 0 || at+1 >= len(argv) || argv[at+1] != "--resume-in-cwd")) {
				t.Errorf("the resumed start's command is %q; want --resume-in-cwd right after the session it resumes %t", argv, tc.flagged)
			}
		})
	}
}

func TestASpawnInPlaceOfARefusedResumeInstallsThePairIntoTheKeptPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		inPlace    bool
		installing bool
	}{
		{"in place of a refused resume", true, true},
		{"a plain Spawn", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g, r2, loc := keptPodRecordedAt(t, strconv.Itoa(resumeInCWDContracts.ResumeInCWD-1), nextImage)
			spec := workerSpec(t)
			spec.Generation, spec.BootToken = 2, "boot-tester-g2"
			spec.Plugins, spec.InPlaceOfResume = testPlugins(), tc.inPlace

			started, err := r2.Spawn(g.ctx, spec)

			if err != nil || started.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("Spawn into pod %s = %+v, %v; want it started in the kept pod", loc.Sandbox.PodUID, started, err)
			}
			argv := startSent(t, g, 2).Argv
			agent := argv[slices.Index(argv, "--")+1:]
			envoy, legion := pluginRoots(rolestart.PluginGenDir(launcher.RoleStateHome(string(claim.RoleTester)), 2))
			installed := agent[0] == "/bin/sh" && slices.Contains(agent, envoy) && slices.Contains(agent, legion)
			if installed != tc.installing {
				t.Errorf("the Spawn's agent command is %q; want the install of the pair %t", agent, tc.installing)
			}
			if !tc.installing && (!slices.Contains(agent, envoyPlugin) || !slices.Contains(agent, legionPlugin)) {
				t.Errorf("the plain Spawn's agent command %q names no image root", agent)
			}
		})
	}
}

func TestBelowResumeInCWDReadsThePodsRecordAgainstTheEntry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		contracts Contracts
		pod       PodContract
		below     bool
	}{
		{"one below the entry", resumeInCWDContracts, PodContract{Present: true, Recorded: strconv.Itoa(resumeInCWDContracts.ResumeInCWD - 1)}, true},
		{"at the entry", resumeInCWDContracts, PodContract{Present: true, Recorded: strconv.Itoa(resumeInCWDContracts.ResumeInCWD)}, false},
		{"above the entry", resumeInCWDContracts, PodContract{Present: true, Recorded: strconv.Itoa(resumeInCWDContracts.ResumeInCWD + 1)}, false},
		{"no record", resumeInCWDContracts, PodContract{}, true},
		{"a record that is no number", resumeInCWDContracts, PodContract{Present: true, Recorded: "not-a-number"}, true},
		{"no record under a zero entry", Contracts{Daemon: 240, Floor: 230, FirstFloor: 219}, PodContract{}, false},
		{"a record below under a zero entry", Contracts{Daemon: 240, Floor: 230, FirstFloor: 219}, PodContract{Present: true, Recorded: "1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.contracts.BelowResumeInCWD(tc.pod); got != tc.below {
				t.Errorf("Contracts%+v.BelowResumeInCWD(%+v) = %t, want %t", tc.contracts, tc.pod, got, tc.below)
			}
		})
	}
}
