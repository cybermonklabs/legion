package sandbox

// Every Oh My Pi resume carries --resume-in-cwd (agentArgv), so the session runs in the issue
// workspace and not in the directory it was saved in. A launch keeps a live pod that may run an
// Oh My Pi without the flag only where that pod is on another image than the configured one and
// its record of its maker is below the task-branch-adoption entry, whose image already pins an
// Oh My Pi with the flag (Contracts.BelowResumeInCWD). Such a resume is refused before anything is
// touched (resumeDirectoryUnknown), and the claim's machine starts a fresh agent in its place,
// whose Spawn installs the current plugin pair into the kept pod (runtime.SpawnSpec.InPlaceOfResume).

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// resumeInCWDContracts reads pod records against the shipped task-branch-adoption entry: its
// image already pins an Oh My Pi that takes --resume-in-cwd, so pods alive at rollout at or above
// it can resume without losing their conversations.
var resumeInCWDContracts = Contracts{
	Daemon: api.DaemonAPIVersion(), Floor: api.DaemonAPIFloor(), FirstFloor: api.DaemonAPIFirstFloor,
	ResumeInCWD: api.DaemonAPITaskBranchAdoption(),
}

// keptPodRecordedAt is a rig over the tester's pod whose Sandbox records its maker at recorded
// ("" for no record), read by a daemon restarted under resumeInCWDContracts and configured with
// image, or with the pod's own image where image is "".
func keptPodRecordedAt(t *testing.T, recorded, image string) (*rig, *Runtime, runtime.Locator) {
	t.Helper()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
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

// startsTo are the start commands token's launcher was sent.
func startsTo(g *rig, token claim.Token) int {
	n := 0
	for _, frame := range g.sent(token) {
		if _, ok := frame.(shimwire.LauncherStart); ok {
			n++
		}
	}
	return n
}

// resumedFromFile is spec resumed at generation 2 on the recorded session file.
func resumedFromFile(spec runtime.SpawnSpec) runtime.SpawnSpec {
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-"+string(spec.Claim)+"-g2", resumeSession
	return spec
}

// An Oh My Pi resume into a kept pod on another image whose Sandbox records its maker below the
// task-branch-adoption entry, records no maker, or records what is no number, is refused with
// runtime.ErrResumeDirectoryUnknown, by the file and by the id alike, for the tester and reviewer:
// the refusal names the pod, nothing of the pod is written, and
// no start reaches the launcher, so neither the flag nor a resume without it is sent. Each such pod
// is below the floor, which stands above the task-branch entry, and a launch keeps it until its
// update round replaces it (the round's opening waits on its limits and a project's pause), so a
// resume reaches it in that window. A regression that resumed without the flag would run the
// session in its saved directory; one that sent the flag would stop an Oh My Pi that lacks it.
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
		{"a reviewer in a pod below the task-branch entry", strconv.Itoa(resumeInCWDContracts.ResumeInCWD - 1), func(t *testing.T) runtime.SpawnSpec {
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

// A kept pod that shows its Oh My Pi takes --resume-in-cwd is resumed with the flag after the
// session it names: a pod recorded at the floor, the oldest the daemon keeps past its update round,
// and pods recorded at or above the task-branch entry on another image, including one alive at
// rollout below this daemon's contract, and a pod recorded below it on the configured image, which
// this daemon's probe held to the flag. A Claude Code resume into a pod that cannot show it is
// never refused, and its command carries no Oh My Pi flag. A regression that refused these would
// drop the conversation of a role whose pod could resume it.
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

// A Spawn in place of a resume the runtime refused (spec.InPlaceOfResume) installs the plugin pair
// its spec carries into the kept pod, as a stale-plugin Resume does: its agent command is the
// install script around the agent, whose extension roots are the installed pair. A plain Spawn
// carrying the same pair installs nothing and starts on the image's roots. A regression that
// cleared the pair would start the fresh agent on the old image's plugin, whose stale registration
// raises a Resume the runtime refuses again; one that kept it on every Spawn would install where
// nothing asked for it.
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
			envoy, legion := pluginRoots(pluginGenDir(roleStateHome(claim.Agent(claim.RoleTester)), 2))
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

// BelowResumeInCWD reads a pod's record of its maker against the task-branch-adoption entry as
// every entry threshold does: below the entry, no record (counted as the first floor) and a record
// that is no number are below; at the entry and above it are not; a zero entry holds no pod below it.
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
