package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const canaryToken = "ghs_canary_the_tree_must_never_read"

const boundaryRepo = "sjawhar/legion-smoke"

type initRig struct {
	t                *testing.T
	r                *Runtime
	root, pods, tree string
	bin              string
	legion           string
	github           *gitHubStandIn
	cache            *httptest.Server
	network          []string
	cpus             []string
	pod              int
}

type rigPod struct {
	spec corev1.PodSpec
	dir  string
	disk string
}

func newMicroVMInitRig(t *testing.T, legion string, kind SandboxType, keep bool, canaries ...string) *initRig {
	t.Helper()
	opts := goldenOptions()
	block := testMicroVM()
	block.Metadata, block.KeepVolume = nil, keep
	opts.Sandbox = SandboxConfig{Type: kind, CanaryIssues: canaries, MicroVM: block}
	return newInitRigOf(t, legion, opts)
}

func newInitRigOf(t *testing.T, legion string, opts Options) *initRig {
	t.Helper()
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	rig := &initRig{
		t: t, r: r, root: root, pods: filepath.Join(root, "pods"), tree: filepath.Join(root, "tree"),
		bin: filepath.Join(root, "bin"), legion: legion,
	}
	for _, dir := range []string{rig.pods, rig.tree, rig.bin} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	rig.github = newGitHubStandIn(t, root)
	rig.cache = newCacheStandIn(t, rig.github.remote)
	rig.network = []string{
		"HTTPS_PROXY=" + rig.github.proxy.URL, "https_proxy=" + rig.github.proxy.URL,
		"NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost", "GIT_SSL_CAINFO=" + rig.github.caFile,
	}
	rig.cpus = podCPUs(opts.Resources.Issue.Limits[corev1.ResourceCPU])
	for _, name := range []string{"git", "jj"} {
		real, err := exec.LookPath(name)
		if err == nil {
			real, err = filepath.Abs(real)
		}
		if err != nil {
			t.Fatalf("the rig drives a real %s: %v", name, err)
		}
		if err := os.Symlink(real, filepath.Join(rig.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	realGit, err := filepath.EvalSymlinks(filepath.Join(rig.bin, "git"))
	if err != nil {
		t.Fatal(err)
	}
	slow := filepath.Join(root, "slowbin")
	if err := os.MkdirAll(slow, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(rig.bin, "jj"), filepath.Join(slow, "jj")); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nif ! " + realGit + " -c user.useConfigOnly=true var GIT_COMMITTER_IDENT >/dev/null 2>&1; then\n  echo \"$*\" >> " + filepath.Join(root, "derived.txt") + "\n  sleep 5\nfi\nexec " + realGit + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(slow, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return rig
}

func (pod *rigPod) workspace(issue string) string {
	return filepath.Join(pod.disk, "workspaces", "sjawhar", "legion-smoke", strings.ToLower(issue))
}

func (rig *initRig) launch(spec runtime.SpawnSpec) corev1.PodSpec {
	rig.t.Helper()
	l := launchOf(rig.t, rig.r, spec)
	return rig.r.podTemplate(l).Spec
}

func (rig *initRig) start(spec corev1.PodSpec) (*rigPod, error) {
	rig.t.Helper()
	pod, err := rig.create(spec)
	if err != nil {
		return pod, err
	}
	return pod, rig.initialize(pod)
}

func (rig *initRig) create(spec corev1.PodSpec) (*rigPod, error) {
	rig.t.Helper()
	rig.pod++
	pod := &rigPod{spec: spec, dir: filepath.Join(rig.pods, fmt.Sprintf("pod-%d", rig.pod))}
	at := slices.IndexFunc(spec.Volumes, func(volume corev1.Volume) bool { return volume.Name == issueVolume })
	if at < 0 {
		return pod, fmt.Errorf("the pod has no %s volume", issueVolume)
	}
	pod.disk = rig.volumeDir(pod, spec.Volumes[at])
	if err := os.MkdirAll(pod.disk, 0o700); err != nil {
		return pod, err
	}
	return pod, nil
}

func (rig *initRig) volumeDir(pod *rigPod, volume corev1.Volume) string {
	if volume.PersistentVolumeClaim != nil {
		return rig.tree
	}
	return filepath.Join(pod.dir, "volumes", volume.Name)
}

func (rig *initRig) delete(pod *rigPod) {
	rig.t.Helper()
	if err := os.RemoveAll(pod.dir); err != nil {
		rig.t.Fatal(err)
	}
}

func (rig *initRig) initialize(pod *rigPod) error {
	rig.t.Helper()
	for _, volume := range pod.spec.Volumes {
		if volume.Secret != nil && len(volume.Secret.Items) == 0 {
			rig.t.Fatalf("volume %s mounts every key of Secret %s, which the rig does not model", volume.Name, volume.Secret.SecretName)
		}
	}
	for _, c := range slices.Concat(pod.spec.InitContainers, pod.spec.Containers) {
		for _, v := range c.Env {
			if v.ValueFrom != nil && v.ValueFrom.SecretKeyRef != nil {
				rig.t.Fatalf("%s reads %s from a Secret, which the rig does not model", c.Name, v.Name)
			}
		}
		if slices.ContainsFunc(c.EnvFrom, func(from corev1.EnvFromSource) bool { return from.SecretRef != nil }) {
			rig.t.Fatalf("%s takes its environment from a Secret, which the rig does not model", c.Name)
		}
	}
	scratch := []string{filepath.Join(pod.dir, "containers")}
	defer func() {
		for _, dir := range scratch {
			_ = os.RemoveAll(dir)
		}
	}()
	volumes := map[string]string{}
	for _, volume := range pod.spec.Volumes {
		dir := rig.volumeDir(pod, volume)
		switch {
		case volume.PersistentVolumeClaim != nil:
		case volume.Ephemeral != nil:
		default:
			scratch = append(scratch, dir)
		}
		if dir != rig.tree {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
		}
		if volume.Secret != nil {
			if err := projectRigSecret(dir, volume.Secret.Items); err != nil {
				return err
			}
		}
		if volume.Projected != nil {
			for _, source := range volume.Projected.Sources {
				if source.Secret != nil {
					if len(source.Secret.Items) == 0 {
						return fmt.Errorf("volume %s projects every key of Secret %s", volume.Name, source.Secret.Name)
					}
					if err := projectRigSecret(dir, source.Secret.Items); err != nil {
						return err
					}
				}
			}
		}
		volumes[volume.Name] = dir
	}
	for _, c := range pod.spec.InitContainers {
		if err := rig.runContainer(pod.dir, volumes, c); err != nil {
			return err
		}
	}
	return nil
}

func projectRigSecret(dir string, items []corev1.KeyToPath) error {
	for _, item := range items {
		value := "not-the-provisioning-token"
		switch item.Key {
		case provisionTokenKey:
			value = canaryToken
		case cacheTokenKey:
			value = boundaryCacheToken
		}
		path := filepath.Join(dir, item.Path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (rig *initRig) runContainer(podDir string, volumes map[string]string, c corev1.Container) error {
	local := filepath.Join(podDir, "containers", c.Name)
	home, tmp := filepath.Join(local, "home"), filepath.Join(local, "tmp")
	for _, dir := range []string{home, tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	type move struct{ pod, host string }
	moves := []move{{podHome, home}}
	mounted := map[string]bool{local: true}
	var readOnly []string
	for _, mount := range c.VolumeMounts {
		host := filepath.Join(volumes[mount.Name], mount.SubPath)
		if mount.SubPath != "" {
			if err := os.MkdirAll(host, 0o700); err != nil {
				return err
			}
		}
		moves = append(moves, move{mount.MountPath, host})
		mounted[volumes[mount.Name]] = true
		if mount.ReadOnly {
			readOnly = append(readOnly, host)
		}
	}
	if !slices.ContainsFunc(moves, func(m move) bool { return m.pod == "/tmp" }) {
		moves = append(moves, move{"/tmp", tmp})
	}
	slices.SortFunc(moves, func(a, b move) int { return len(b.pod) - len(a.pod) })
	remap := func(value string) string {
		for _, m := range moves {
			if value == m.pod || strings.HasPrefix(value, m.pod+"/") {
				return m.host + value[len(m.pod):]
			}
		}
		return value
	}

	declared := map[string]string{}
	for _, v := range c.Env {
		declared[v.Name] = v.Value
	}
	env := []string{}
	for _, v := range c.Env {
		value := remap(kubeExpand(v.Value, declared))
		if v.Name == "LEGION_REPOSITORY_CACHE_URL" {
			value = rig.cache.URL
		}
		env = append(env, v.Name+"="+value)
	}
	if _, set := declared["TMPDIR"]; !set {
		env = append(env, "TMPDIR="+tmp)
	}
	env = append(env, "PATH="+filepath.Join(rig.root, "slowbin")+":/usr/bin:/bin", "HOME="+home)
	env = append(env, "GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion-test@example.invalid")
	env = append(env, rig.network...)
	env = append(env, podCPUs(c.Resources.Limits[corev1.ResourceCPU])...)
	argv := make([]string, len(c.Command))
	for i, arg := range c.Command {
		argv[i] = remap(kubeExpand(arg, declared))
	}
	if argv[0] != rig.r.tools.Legion {
		return fmt.Errorf("init container %s runs %s, not the Go legion", c.Name, argv[0])
	}
	argv[0] = rig.legion

	var hidden []string
	candidates := []string{rig.tree}
	for _, parent := range []string{filepath.Join(podDir, "volumes"), filepath.Join(podDir, "containers")} {
		entries, err := os.ReadDir(parent)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			candidates = append(candidates, filepath.Join(parent, entry.Name()))
		}
	}
	for _, dir := range candidates {
		if !mounted[dir] {
			if err := os.Chmod(dir, 0); err != nil {
				return err
			}
			hidden = append(hidden, dir)
		}
	}
	for _, dir := range readOnly {
		if err := chmodTree(dir, false); err != nil {
			return err
		}
	}
	defer func() {
		for _, dir := range hidden {
			_ = os.Chmod(dir, 0o700)
		}
		for _, dir := range readOnly {
			_ = chmodTree(dir, true)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Env = env
	command.Dir = remap(c.WorkingDir)
	output, err := command.CombinedOutput()
	derived, _ := os.ReadFile(filepath.Join(rig.root, "derived.txt"))
	rig.t.Logf("FORCING init container %s: %d git calls would derive the committer: %q", c.Name, strings.Count(string(derived), "\n"), derived)
	if err != nil {
		return fmt.Errorf("init container %s: %w\n%s", c.Name, err, output)
	}
	return nil
}

func podCPUs(limit resource.Quantity) []string {
	cpus, host := (limit.MilliValue()+999)/1000, int64(goruntime.NumCPU())
	return []string{"GOMAXPROCS=" + strconv.FormatInt(min(host, max(cpus, 2)), 10), "RAYON_NUM_THREADS=" + strconv.FormatInt(min(host, max(cpus, 1)), 10)}
}

func chmodTree(dir string, writable bool) error {
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		mode := info.Mode().Perm() &^ 0o222
		if writable {
			mode |= 0o200
		}
		return os.Chmod(path, mode)
	})
}

func (rig *initRig) agent() fixturegit.Runner {
	return fixturegit.Runner{TB: rig.t, Env: slices.Concat([]string{
		"PATH=" + rig.bin + ":" + os.Getenv("PATH"), "HOME=" + filepath.Join(rig.root, "home"),
		"XDG_CONFIG_HOME=" + filepath.Join(rig.root, "config"), "JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
	}, rig.network, rig.cpus)}
}

func fileHolds(path, want string) error {
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(body) != want {
		return fmt.Errorf("%s holds %q, not %q", path, body, want)
	}
	return nil
}

func buildLegion(t *testing.T) string {
	t.Helper()
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		legion, err := testbuild.Runfile(root, os.Getenv("LEGION_TEST_SANDBOX_LEGION"))
		if err != nil {
			t.Fatalf("LEGION_TEST_SANDBOX_LEGION: %v", err)
		}
		return legion
	}
	legion := filepath.Join(t.TempDir(), "legion")
	build := exec.Command("go", "build", "-o", legion, "github.com/sjawhar/legion/daemon/cmd/legion")
	build.Dir = testcheckout.Dir(t)
	if _, err := testgo.Output(build); err != nil {
		t.Fatalf("build the Go legion: %v", err)
	}
	return legion
}

func mountsClaim(t *testing.T, pod *rigPod, name string) {
	t.Helper()
	if source := podDiskSource(t, pod.spec); source.PersistentVolumeClaim == nil || source.PersistentVolumeClaim.ClaimName != name {
		t.Fatalf("the pod's disk is %+v, want the claim %s of the issue's kept volume", source, name)
	}
}

func TestAKeptVolumeCarriesAMicroVMIssuesWorkspaceToItsNextPod(t *testing.T) {
	t.Parallel()
	checkTheIssuesNextPod(t, SandboxMicroVM, true)
}

func TestAKeptVolumeCarriesAGVisorCanarysWorkspaceToItsNextPod(t *testing.T) {
	t.Parallel()
	checkTheIssuesNextPod(t, SandboxGVisor, true, testTree)
}

func TestAMicroVMProjectThatKeepsNoVolumeGivesTheIssuesNextPodAFreshDisk(t *testing.T) {
	t.Parallel()
	checkTheIssuesNextPod(t, SandboxMicroVM, false)
}

func checkTheIssuesNextPod(t *testing.T, kind SandboxType, keep bool, canaries ...string) {
	t.Helper()
	rig := newMicroVMInitRig(t, buildLegion(t), kind, keep, canaries...)
	first, err := rig.start(rig.launch(rootSpec(t)))
	if err != nil {
		t.Fatalf("the issue's first pod: %v", err)
	}
	if keep {
		mountsClaim(t, first, IssueClaimName(rootToken))
	} else if source := podDiskSource(t, first.spec); source.Ephemeral == nil {
		t.Fatalf("the first pod's disk is %+v, want an ephemeral volume of its own", source)
	}
	created, ok, err := workspace.Created(first.workspace(testTree))
	if err != nil || !ok {
		t.Fatalf("the first pod's workspace holds no creation record (%t, %v)", ok, err)
	}

	left := []struct {
		what string
		path func(pod *rigPod) string
		body string
	}{
		{"the commit's own file", func(pod *rigPod) string { return filepath.Join(pod.workspace(testTree), "work.txt") }, "work that no remote holds\n"},
		{"the file that .gitignore names", func(pod *rigPod) string { return filepath.Join(pod.workspace(testTree), "out", "build.log") }, "ignored output\n"},
		{"the file under scratch", func(pod *rigPod) string { return filepath.Join(pod.disk, "scratch", "notes.md") }, "scratch notes\n"},
		{"the file under go", func(pod *rigPod) string {
			return filepath.Join(pod.disk, "go", "pkg", "mod", "cache", "download", "kept.txt")
		}, "a module cache entry\n"},
	}
	agent, jj, ws := rig.agent(), filepath.Join(rig.bin, "jj"), first.workspace(testTree)
	writeFile(t, filepath.Join(ws, ".gitignore"), "/out/\n")
	writeFile(t, left[0].path(first), left[0].body)
	agent.Run(ws, jj, "commit", "-m", "Work that no remote holds")
	commit := strings.TrimSpace(agent.Out(ws, jj, "log", "--no-graph", "-r", "@-", "-T", "commit_id"))
	for _, file := range left[1:] {
		writeFile(t, file.path(first), file.body)
	}

	rig.delete(first)
	next, err := rig.start(rig.launch(workerSpec(t)))
	if err != nil {
		t.Fatalf("the issue's next pod: %v", err)
	}
	ws = next.workspace(testTree)
	held := strings.TrimSpace(agent.Out(ws, jj, "log", "--no-graph", "-r", "present("+commit+") & ::@", "-T", "commit_id"))
	recreated, ok, err := workspace.Created(ws)
	if err != nil || !ok {
		t.Fatalf("the next pod's workspace holds no creation record (%t, %v)", ok, err)
	}
	if !keep {
		if source := podDiskSource(t, next.spec); source.Ephemeral == nil {
			t.Fatalf("the next pod's disk is %+v, want an ephemeral volume of its own", source)
		}
		if held != "" {
			t.Errorf("the next pod's workspace holds in its history the commit %s that the first pod's agent made", commit)
		}
		for _, file := range left {
			if _, err := os.Lstat(file.path(next)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the next pod's disk holds %s at %s, which the first pod's agent wrote (%v)", file.what, file.path(next), err)
			}
		}
		if recreated.Equal(created) {
			t.Errorf("the next pod's workspace records the first pod's creation, %v, on a disk of its own", created)
		}
		return
	}
	mountsClaim(t, next, IssueClaimName(rootToken))
	if held != commit {
		t.Errorf("the next pod's workspace holds %q in its history, want the commit %s that no remote holds", held, commit)
	}
	for _, file := range left {
		if err := fileHolds(file.path(next), file.body); err != nil {
			t.Errorf("the next pod's disk does not hold %s as the first pod's agent left it: %v", file.what, err)
		}
	}
	if !recreated.Equal(created) {
		t.Errorf("the next pod's workspace records its creation at %v, want the first pod's %v", recreated, created)
	}
}

func TestATaskRestoreRefusalKeepsTheIssuesVolume(t *testing.T) {
	t.Parallel()
	const keptBranch = "legion/" + testTree + ".kept"
	const refusedBranch = "legion/" + testTree + ".refused"
	local := newMicroVMInitRig(t, buildLegion(t), SandboxMicroVM, true)
	agent := local.agent()
	git, jj := filepath.Join(local.bin, "git"), filepath.Join(local.bin, "jj")
	seed := filepath.Join(local.root, "seed")
	writeFile(t, filepath.Join(seed, "task.txt"), "published task file\n")
	agent.Run(seed, git, "add", "--", "task.txt")
	agent.Run(seed, git, "-c", "user.name=Legion test", "-c", "user.email=legion-test@example.invalid", "commit", "--quiet", "-m", "Published task")
	agent.Run(seed, git, "push", "--quiet", local.github.remote, "HEAD:refs/heads/"+keptBranch, "HEAD:refs/heads/"+refusedBranch)
	published := agent.Run(seed, git, "rev-parse", "HEAD")

	store := &replacementTaskStore{fakeStore: newFakeStore(), branches: []string{keptBranch}}
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)), withOptions(func(o *Options) { o.Store = store }))
	spec := workerSpec(t)
	original := g.spawn(spec)
	name, claimName := original.Sandbox.Name, IssueClaimName(spec.Claim)
	first, err := local.start(g.pod(name).Spec)
	if err != nil {
		t.Fatalf("initialize the issue's first pod: %v", err)
	}
	mountsClaim(t, first, claimName)
	issue := first.workspace(testTree)
	keptDir, refusedDir := issue+".kept", issue+".refused"
	parent := func(dir string) string {
		t.Helper()
		return strings.TrimSpace(agent.Out(dir, jj, "log", "-r", "@-", "--no-graph", "-T", "commit_id"))
	}
	if got := parent(keptDir); got != published {
		t.Fatalf("the kept task starts at %s, want the published commit %s", got, published)
	}
	const edit = "an unpushed edit in the other task\n"
	writeFile(t, filepath.Join(keptDir, "task.txt"), edit)
	agent.Run(keptDir, jj, "commit", "-m", "Unpushed task work")
	unpushed := parent(keptDir)
	if unpushed == "" || unpushed == published {
		t.Fatalf("the kept task did not record a new local commit: %q", unpushed)
	}

	location, err := workspace.Location(first.disk, spec.Repository, testTree)
	if err != nil {
		t.Fatal(err)
	}
	agent.Run(location.Clone, jj, "bookmark", "track", refusedBranch+"@origin", "--ignore-working-copy")
	agent.Run(location.Clone, jj, "bookmark", "delete", refusedBranch, "--ignore-working-copy")
	if _, err := os.Lstat(refusedDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the refused task must start without a working copy: stat error %v", err)
	}
	store.mu.Lock()
	store.branches = []string{keptBranch, refusedBranch}
	store.mu.Unlock()
	if err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &original}, stillDue); err != nil {
		t.Fatal(err)
	}
	local.delete(first)
	failed := g.spawn(nextGeneration(spec, 2))
	refusal, err := local.start(g.pod(name).Spec)
	mountsClaim(t, refusal, claimName)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() <= 0 || !strings.Contains(err.Error(), "Bookmark "+refusedBranch+" was deleted") {
		t.Fatalf("init must refuse the deleted task bookmark: %v", err)
	}
	if _, err := os.Lstat(refusedDir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the refused task acquired a working copy: stat error %v", err)
	}

	g.editPod(name, "the pod store to see the workspace init refusal", func(p *corev1.Pod) {
		p.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{{
			Name: initContainer, RestartCount: initRestartGrace + 1,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: int32(exit.ExitCode()), Reason: "Error"}},
		}}}
	})
	pod := g.r.storedPod(name)
	before := g.sandbox(name)
	if before == nil || !ownsKeptVolume(before) || !ownedBy(pod, before.UID) {
		t.Fatal("the failed pod must be owned by the Sandbox that owns the kept volume")
	}
	if reset := volumeReset(before, pod); reset != "" {
		t.Errorf("the task restore refusal asks to reset the kept volume: %s", reset)
	}

	next := g.spawn(nextGeneration(spec, 3))
	if next.Sandbox.PodUID == failed.Sandbox.PodUID {
		t.Error("the next launch reused the pod whose workspace init failed")
	}
	after := g.sandbox(name)
	if after == nil {
		t.Fatalf("the next launch left no Sandbox for the kept volume owned by %s", before.UID)
	}
	if after.UID != before.UID {
		t.Errorf("the next launch replaced Sandbox %s that owned the kept volume with %s", before.UID, after.UID)
	}
	kept, err := local.create(g.pod(name).Spec)
	if err != nil {
		t.Fatal(err)
	}
	mountsClaim(t, kept, claimName)
	dir := kept.workspace(testTree) + ".kept"
	if err := fileHolds(filepath.Join(dir, "task.txt"), edit); err != nil {
		t.Errorf("the other task's unpushed edit did not survive the refusal: %v", err)
	}
	if got := parent(dir); got != unpushed {
		t.Errorf("the other task's unpushed commit is %s after the refusal, want %s", got, unpushed)
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

type gitHubStandIn struct {
	proxy  *httptest.Server
	caFile string
	remote string
}

func newGitHubStandIn(t *testing.T, root string) *gitHubStandIn {
	t.Helper()
	projects := filepath.Join(root, "github")
	remote := filepath.Join(projects, boundaryRepo)
	seed := filepath.Join(root, "seed")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for _, argv := range [][]string{
		fixturegit.InitBare(remote, "main")[1:],
		fixturegit.InitWorkTree(seed, "main")[1:],
		{"-C", seed, "commit", "--quiet", "--allow-empty", "-m", "seed"},
		{"-C", seed, "push", "--quiet", remote, "HEAD:main"},
	} {
		fixturegit.Isolated(t, t.TempDir()).Run(root, append([]string{git}, argv...)...)
	}
	ca, caKey, caPEM := newCertificateAuthority(t)
	caFile := filepath.Join(root, "github-ca.pem")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	g := &gitHubStandIn{caFile: caFile, remote: remote}
	backend := &cgi.Handler{
		Path: git, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + projects, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"},
	}
	g.proxy = tlsTerminatingProxy(t, leafCertificate(t, ca, caKey), func(w http.ResponseWriter, r *http.Request) {
		if user, password, ok := r.BasicAuth(); !ok || user != "x-access-token" || password != canaryToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	})
	return g
}

const boundaryCacheToken = "the-repository-cache-token"

func newCacheStandIn(t *testing.T, remote string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.Header().Set(workspace.CacheRepositoryHeader, "sjawhar/legion-smoke")
			_, _ = w.Write([]byte(`{"ready":true,"defaultBranchOnly":true,"repo":"sjawhar/legion-smoke","bytes":1}`))
		case "/tar":
			if r.Header.Get("Authorization") != "Bearer "+boundaryCacheToken {
				http.Error(w, "the repository cache's token is required", http.StatusUnauthorized)
				return
			}
			body, err := cacheTar(remote)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set(workspace.CacheRepositoryHeader, "sjawhar/legion-smoke")
			_, _ = w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func cacheTar(remote string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "boundary-cache-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	clone := filepath.Join(dir, "clone.git")
	command := exec.Command("git", "clone", "--bare", "--single-branch", "--no-tags", "--quiet", "--no-local", remote, clone)
	command.Dir = dir
	command.Env = fixtureenv.Isolated(dir)
	if output, err := command.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("clone %s: %w\n%s", remote, err, output)
	}
	var stream bytes.Buffer
	archive := tar.NewWriter(&stream)
	err = filepath.WalkDir(clone, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == clone {
			return err
		}
		relative, err := filepath.Rel(clone, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		if !workspace.CacheEntry(name, entry.IsDir()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = name
		if entry.IsDir() {
			header.Name += "/"
			return archive.WriteHeader(header)
		}
		body, err := os.ReadFile(path)
		if err == nil {
			err = archive.WriteHeader(header)
		}
		if err == nil {
			_, err = archive.Write(body)
		}
		return err
	})
	if err == nil {
		err = archive.Close()
	}
	return stream.Bytes(), err
}

func tlsTerminatingProxy(t *testing.T, certificate tls.Certificate, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	tunnels := &tunnelListener{conns: make(chan net.Conn), done: make(chan struct{})}
	inner := &http.Server{Handler: handler, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = inner.Serve(tunnels) }()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		if _, err := conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
			_ = conn.Close()
			return
		}
		select {
		case tunnels.conns <- tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{certificate}}):
		case <-tunnels.done:
			_ = conn.Close()
		}
	}))
	t.Cleanup(func() {
		proxy.Close()
		_ = inner.Close()
	})
	return proxy
}

type tunnelListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *tunnelListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *tunnelListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *tunnelListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func newCertificateAuthority(t *testing.T) (*x509.Certificate, *ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Legion test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return ca, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func leafCertificate(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "github.com"}, DNSNames: []string{"github.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
