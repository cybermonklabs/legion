//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testlaunch"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type launchAdapterRig struct {
	mapping   string
	base      string
	bun       string
	workspace string

	mu      sync.Mutex
	held    testlaunch.Mapping
	volumes map[string]string
	next    int
}

type launchAdapterPod struct {
	issue     string
	image     string
	workspace string
}

func newLaunchAdapterRig(t *testing.T, legion, diffs, bun string) *launchAdapterRig {
	t.Helper()
	if testlaunch.PrivateDir != sandbox.LauncherPrivateDir {
		t.Fatalf("the launch adapter links %s to a role's private directory, and the runtime names %s", testlaunch.PrivateDir, sandbox.LauncherPrivateDir)
	}
	if err := os.MkdirAll(diffs, 0o755); err != nil {
		t.Fatalf("make the launch adapter's diff directory: %v", err)
	}
	base := testtmp.Dir(t, filepath.Join("r999", testlaunch.PrivateDir, shimwire.GenerationDir(999), ompsessions.SocketName))
	work := t.TempDir()
	for _, dir := range []string{base, work} {
		if testlaunch.PodPath(dir + "/") {
			t.Fatalf("the launch adapter's roots and the test's files would be in %s, a pod path the adapter moves in every launch; run the driver where TMPDIR is outside /legion, /opt/legion and /var/run/legion", dir)
		}
	}
	clone, shared := filepath.Join(work, "clone"), filepath.Join(work, "legion-208")
	jj := fixturegit.Isolated(t, t.TempDir())
	jj.Ctx = testwait.Context(t)
	jj.Run(work, fixturegit.JJInit(clone, true)...)
	jj.Run(clone, "jj", "workspace", "add", shared, "--name", "legion-208", "-R", clone)
	a := &launchAdapterRig{
		mapping: filepath.Join(base, "launch-adapter.json"), base: base, bun: bun, workspace: shared,
		held: testlaunch.Mapping{Legion: legion, Diffs: diffs, Pods: []testlaunch.Pod{}}, volumes: map[string]string{},
	}
	if err := testlaunch.WriteMapping(a.mapping, a.held); err != nil {
		t.Fatalf("write the launch adapter's mapping: %v", err)
	}
	t.Setenv(testlaunch.MapVariable, a.mapping)
	return a
}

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
	links := map[string]string{
		"legion":               volume,
		"opt/legion/pi-envoy":  filepath.Join(pod.image, "pi-envoy"),
		"opt/legion/pi-legion": filepath.Join(pod.image, "pi-legion"),
		testlaunch.PrivateDir:  private,
	}
	if a.bun != "" {
		links["usr/local/bin/bun"] = a.bun
	}
	for path, target := range links {
		if err := launchAdapterLink(filepath.Join(root, path), target); err != nil {
			return fmt.Errorf("make the pod root of issue %s role %s: %w", pod.issue, role, err)
		}
	}
	a.held.Put(testlaunch.Pod{Issue: pod.issue, Role: role, Root: root, Private: private})
	return testlaunch.WriteMapping(a.mapping, a.held)
}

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
		if held != a.workspace {
			return "", fmt.Errorf("the volume of issue %s links %s to %s, want %s", pod.issue, pod.workspace, held, a.workspace)
		}
		return volume, nil
	}
	if err := launchAdapterLink(at, a.workspace); err != nil {
		return "", fmt.Errorf("link the workspace of issue %s: %w", pod.issue, err)
	}
	return volume, nil
}

func launchAdapterLink(path, target string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.Symlink(target, path)
}

func buildLaunchAdapter(t *testing.T, root, work string) string {
	t.Helper()
	binary := buildTestdataMain(t, root, "launch-adapter", filepath.Join(work, "adapter", "legion"))
	linkRoleTools(t, filepath.Dir(binary))
	return binary
}

var roleImageDirs = []string{"/opt/legion/bin", "/opt/omp/bin", "/opt/codegraph/bin", "/usr/local/bin", "/usr/bin", "/bin"}

func linkRoleTools(t *testing.T, dir string) {
	t.Helper()
tools:
	for _, tool := range []string{"node", "jj"} {
		for _, image := range roleImageDirs {
			if _, err := os.Stat(filepath.Join(image, tool)); err == nil {
				continue tools
			}
		}
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatalf("no %s in %s, nor on PATH, and a role's PATH finds the image's %s there: %v", tool, strings.Join(roleImageDirs, ", "), tool, err)
		}
		if err := os.Symlink(path, filepath.Join(dir, tool)); err != nil {
			t.Fatalf("link the run's %s %s into %s: %v", tool, path, dir, err)
		}
		fmt.Printf("   linked the run's %s %s into %s, the directory that leads every role's PATH\n", tool, path, dir)
	}
}

func buildTestdataMain(t *testing.T, root, dir, binary string) string {
	t.Helper()
	build := exec.Command("go", "build", "-o", binary, "./internal/daemon/testdata/"+dir+"/")
	build.Dir = filepath.Join(root, "packages", "daemon")
	build.Env = append(os.Environ(), "GOFLAGS=")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build testdata/%s from %s: %v\n%s", dir, build.Dir, err, out)
	}
	return binary
}

func launchAdapterEvidence(t *testing.T, work string) string {
	t.Helper()
	dir := filepath.Join(work, "evidence")
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		dir = filepath.Dir(log)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func (r *idleWakeRig) natsVersion() string {
	r.t.Helper()
	conn, err := nats.Connect(r.natsURL)
	if err != nil {
		r.t.Fatalf("connect to the rig's nats-server: %v", err)
	}
	defer conn.Close()
	return conn.ConnectedServerVersion()
}
