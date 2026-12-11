package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testlaunch"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// launchAdapterRig is a driver's half of the launch adapter (testdata/launch-adapter/main.go): it
// makes, on this host, the pod root each role of a pod runs in, and writes the mapping the adapter
// reads (testlaunch.Mapping). A driver makes one, names the adapter as the runtime's Tools.Legion
// through idleWakeRig.launchTools, and calls record from the record callback of
// idleRigPods.podReady, which runs for each role before that role's launcher.Run starts, so a
// role's entry is in the mapping before its first launch; a replaced pod's roles are recorded the
// same way when the new pod is Ready.
//
// A pod root is one role's view of its pod, as `legion launcher role-init`'s namespaces give each
// role of a real pod one: a directory of its own whose var/run/legion/private links to the private
// directory of that role's launcher, beside links every root of the pod shares. Its legion links to
// the issue's volume, made once for the issue and kept across a replacement of its pod, as the
// issue's volume is: scratch and go, directories of the run's own, and the workspace the launch
// names under workspaces, a link to the rig's jj workspace. Its opt/legion/pi-envoy and
// opt/legion/pi-legion link to the packed plugin builds of the pod's image, and its
// usr/local/bin/bun to the run's bun.
type launchAdapterRig struct {
	mapping string
	base    string
	bun     string

	// mu guards what record writes: the mapping as it is held, each issue's volume and the
	// counter the roots and volumes are numbered by. record runs on the Kubernetes stand-in's
	// goroutine, for each role of each pod.
	mu      sync.Mutex
	held    testlaunch.Mapping
	volumes map[string]string
	next    int
}

// launchAdapterPod is a pod as the driver knows it when podReady records its roles.
type launchAdapterPod struct {
	// issue is the issue the pod runs, the LEGION_ISSUE of its launches.
	issue string
	// image is the directory of the packed plugin builds of the pod's image, which holds the
	// installed package roots pi-envoy and pi-legion, as the worker image holds them under
	// /opt/legion.
	image string
	// workspace is the workspace its launches name (LEGION_WORKSPACE), under
	// /legion/workspaces/, and workspaceDir the rig's jj workspace that path is linked to.
	workspace, workspaceDir string
}

// newLaunchAdapterRig makes the directory the pod roots are made in, writes a mapping that holds no
// pod yet, naming legion as the real `legion` every launch is handed to and diffs as the directory
// each launch's diff is written into, and names that mapping in testlaunch.MapVariable for the rest
// of the test, which the in-process launchers hand every role they start: the test that calls it is
// not parallel (t.Setenv). bun is the run's bun, which every root links at /usr/local/bin/bun.
//
// The roots' directory comes from testtmp.Dir, told the longest path a role reaches through a root,
// a generation's session socket under its private directory, since a socket path through a root
// counts every byte of the root. It, and the test's own temporary directory, are refused where
// either is a pod path: the adapter would move the mapping's path in every launch's environment, and
// the run's other files, such as the agent and the packed plugins a launch names, so a driver runs
// where TMPDIR is outside /legion, /opt/legion and /var/run/legion, as on a GitHub-hosted runner.
func newLaunchAdapterRig(t *testing.T, legion, diffs, bun string) *launchAdapterRig {
	t.Helper()
	if testlaunch.PrivateDir != sandbox.LauncherPrivateDir {
		t.Fatalf("the launch adapter links %s to a role's private directory, and the runtime names %s", testlaunch.PrivateDir, sandbox.LauncherPrivateDir)
	}
	if err := os.MkdirAll(diffs, 0o755); err != nil {
		t.Fatalf("make the launch adapter's diff directory: %v", err)
	}
	base := testtmp.Dir(t, filepath.Join("r999", testlaunch.PrivateDir, shimwire.GenerationDir(999), ompsessions.SocketName))
	for _, dir := range []string{base, t.TempDir()} {
		if testlaunch.PodPath(dir + "/") {
			t.Fatalf("the launch adapter's roots and the test's files would be in %s, a pod path the adapter moves in every launch; run the driver where TMPDIR is outside /legion, /opt/legion and /var/run/legion", dir)
		}
	}
	a := &launchAdapterRig{
		mapping: filepath.Join(base, "launch-adapter.json"), base: base, bun: bun,
		held: testlaunch.Mapping{Legion: legion, Diffs: diffs, Pods: []testlaunch.Pod{}}, volumes: map[string]string{},
	}
	if err := testlaunch.WriteMapping(a.mapping, a.held); err != nil {
		t.Fatalf("write the launch adapter's mapping: %v", err)
	}
	t.Setenv(testlaunch.MapVariable, a.mapping)
	return a
}

// record makes the pod root role of pod runs in, its launcher writing into private, and writes the
// mapping's entry of pod's issue and role, in place of the entry of a pod that came before. It
// answers an error rather than failing the test, since it runs on the Kubernetes stand-in's
// goroutine, where a t.Fatal would stop that goroutine alone.
func (a *launchAdapterRig) record(pod launchAdapterPod, role, private string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, name := range []string{"pi-envoy", "pi-legion"} {
		if info, err := os.Stat(filepath.Join(pod.image, name)); err != nil || !info.IsDir() {
			return fmt.Errorf("the image directory %s of issue %s holds no package root %s: %v", pod.image, pod.issue, name, err)
		}
	}
	volume, err := a.volume(pod)
	if err != nil {
		return err
	}
	a.next++
	root := filepath.Join(a.base, "r"+strconv.Itoa(a.next))
	for path, target := range map[string]string{
		"legion":               volume,
		"opt/legion/pi-envoy":  filepath.Join(pod.image, "pi-envoy"),
		"opt/legion/pi-legion": filepath.Join(pod.image, "pi-legion"),
		"usr/local/bin/bun":    a.bun,
		testlaunch.PrivateDir:  private,
	} {
		if err := launchAdapterLink(filepath.Join(root, path), target); err != nil {
			return fmt.Errorf("make the pod root of issue %s role %s: %w", pod.issue, role, err)
		}
	}
	a.held.Put(testlaunch.Pod{Issue: pod.issue, Role: role, Root: root, Private: private})
	return testlaunch.WriteMapping(a.mapping, a.held)
}

// volume is the issue's volume of pod, made at its first pod: scratch and go, and the link at the
// workspace pod's launches name. A later pod of the issue keeps the volume, and links its own
// workspace where the volume holds no link there yet.
func (a *launchAdapterRig) volume(pod launchAdapterPod) (string, error) {
	rest, ok := strings.CutPrefix(pod.workspace, sandbox.TreeRoot+"/")
	if !ok || !strings.HasPrefix(rest, "workspaces/") || filepath.Clean(pod.workspace) != pod.workspace {
		return "", fmt.Errorf("the workspace %q of issue %s is no clean path under %s/workspaces", pod.workspace, pod.issue, sandbox.TreeRoot)
	}
	volume, made := a.volumes[pod.issue]
	if !made {
		a.next++
		volume = filepath.Join(a.base, "v"+strconv.Itoa(a.next))
		for _, dir := range []string{"scratch", "go"} {
			if err := os.MkdirAll(filepath.Join(volume, dir), 0o755); err != nil {
				return "", fmt.Errorf("make the volume of issue %s: %w", pod.issue, err)
			}
		}
		a.volumes[pod.issue] = volume
	}
	at := filepath.Join(volume, rest)
	if held, err := os.Readlink(at); err == nil {
		if held != pod.workspaceDir {
			return "", fmt.Errorf("the volume of issue %s links %s to %s, and a pod of it names %s", pod.issue, pod.workspace, held, pod.workspaceDir)
		}
		return volume, nil
	}
	if err := launchAdapterLink(at, pod.workspaceDir); err != nil {
		return "", fmt.Errorf("link the workspace of issue %s: %w", pod.issue, err)
	}
	return volume, nil
}

// launchAdapterLink makes path a symbolic link to target, with the directories above it.
func launchAdapterLink(path, target string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.Symlink(target, path)
}
