//go:build linux

package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const fullVolumeEnv = "LEGION_LAUNCHER_TEST_FULL_VOLUME"

func init() {
	helperChildVariables = append(helperChildVariables, fullVolumeEnv)
}

func TestALaunchersStartRemovesWhatOtherPodsLeftInTheHomeLayersAndKeepsItsOwn(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	cover := coverUnder(t, namespaceScratch(t, ""))
	root := cover.homeLayersRoot()
	earlier := filepath.Join(root, "earlier-pod")
	own := filepath.Join(cover.homeLayerOf("tester"), "upper", "notes.md")
	for _, path := range []string{own, filepath.Join(earlier, "tester", "upper", ".cache", "big")} {
		mkdirFixture(t, filepath.Dir(path))
		if err := os.WriteFile(path, []byte("written"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// What a role and its overlay leave behind: a read-only directory, as Go's module cache makes,
	// and an overlay work directory of mode 0.
	lockedDirHolding(t, filepath.Join(earlier, "tester", "upper", "go", "pkg", "mod", "example.com", "m@v1.0.0"), "go.mod")
	work := filepath.Join(earlier, "tester", "work", "0000000001", "work")
	mkdirFixture(t, work)
	if err := os.Chmod(work, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(work, 0o700) })
	// A link where a pod's directory belongs is removed as a link: what it names stays.
	target := filepath.Join(namespaceScratch(t, ""), "kept")
	mkdirFixture(t, target)
	if err := os.WriteFile(filepath.Join(target, "notes.md"), []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "linked-pod")); err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	clearOtherPods(context.Background(), cover, cover.HomeLayers, "home layers", false, &pidGuard{}, useContainedDeleter(t), (&roleLog{stdout: log, stderr: log}).linef)
	for _, gone := range []string{earlier, filepath.Join(root, "linked-pod")} {
		if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s, which another pod left, is still there after the launcher's start (%v); its log:\n%s", gone, err, log.String())
		}
	}
	if body, err := os.ReadFile(own); err != nil || string(body) != "written" {
		t.Errorf("this pod's own home layer file %s reads %q, %v after the launcher's start, want it kept; its log:\n%s", own, body, err, log.String())
	}
	if body, err := os.ReadFile(filepath.Join(target, "notes.md")); err != nil || string(body) != "kept" {
		t.Errorf("the directory %s that a link in the home layers named reads %q, %v, want it untouched: the removal followed the link", target, body, err)
	}
	if want := "launcher: home layers: removed the directory " + earlier + " that another pod left"; !strings.Contains(log.String(), want) {
		t.Errorf("the launcher's log does not say %q; it reads:\n%s", want, log.String())
	}
}

func TestAControllersStartRemovesTheTemporaryFilesOfItsEarlierPods(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	for name, c := range map[string]struct {
		roles   []string
		own     string
		removed bool
	}{
		"the controller's pod": {roles: []string{"controller"}, own: "pod/controller/tmp/notes.md", removed: true},
		"an issue's pod":       {roles: []string{"implementer", "tester"}, own: "implementer/tmp/notes.md"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cover := coverUnder(t, namespaceScratch(t, ""))
			deleter, launched := useContainedDeleter(t), false
			cfg := Config{
				RolesDir: cover.RolesDir, Roles: c.roles, PodUID: filepath.Base(cover.HomeLayers),
				trimDeleteLaunch: func(cover RoleCover, microVM bool) ([]string, []string, error) {
					launched = true
					return deleter(cover, microVM)
				},
				roleHome: cover.Home, roleHomeMounts: cover.HomeMounts, roleFixedRoot: cover.FixedRoot, roleTempDir: cover.TempDir, roleHomeLayers: cover.homeLayersRoot(),
			}
			own, earlier := filepath.Join(cover.TempDir, c.own), filepath.Join(cover.TempDir, "earlier-pod", "controller", "var-tmp", "big")
			beside := filepath.Join(filepath.Dir(cover.TempDir), "workspaces", "notes.md")
			for _, path := range []string{own, earlier, beside} {
				mkdirFixture(t, filepath.Dir(path))
				if err := os.WriteFile(path, []byte("written"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if in := cfg.cover().roleTemp(c.roles[0]); in != filepath.Dir(filepath.Dir(own)) {
				t.Fatalf("the role's temporary files are under %s, want %s there", in, own)
			}
			if hides := pathsReplaced(cfg.cover().replaced()); !slices.Contains(hides, cover.TempDir) {
				t.Errorf("a role's namespace hides %q, want all of %s, where an earlier pod's files are", hides, cover.TempDir)
			}
			log := &lockedBuffer{}
			testwait.Receive(t, "the end of the removal", serveHomeLayersClear(context.Background(), cfg, &pidGuard{}, (&roleLog{stdout: log, stderr: log}).linef))
			if _, err := os.Lstat(filepath.Join(cover.TempDir, "earlier-pod")); errors.Is(err, os.ErrNotExist) != c.removed {
				t.Errorf("the directory of the earlier pod reads %v, want it removed = %t; the log:\n%s", err, c.removed, log.String())
			}
			if launched != c.removed {
				t.Errorf("a deleter ran = %t, want %t; the log:\n%s", launched, c.removed, log.String())
			}
			for _, kept := range []string{own, beside} {
				if body, err := os.ReadFile(kept); err != nil || string(body) != "written" {
					t.Errorf("the file %s reads %q, %v, want it kept; the log:\n%s", kept, body, err, log.String())
				}
			}
		})
	}
}

func TestAHomeLayersClearMakesNothingOnAVolumeNoPodLeftLayersOn(t *testing.T) {
	t.Parallel()
	cover := coverUnder(t, namespaceScratch(t, ""))
	root := cover.homeLayersRoot()
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	started := false
	launch := func(RoleCover, bool) ([]string, []string, error) {
		started = true
		return nil, nil, errors.New("no deleter is wanted when nothing is there to remove")
	}
	clearOtherPods(context.Background(), cover, cover.HomeLayers, "home layers", false, &pidGuard{}, launch, (&roleLog{stdout: log, stderr: log}).linef)
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the clear left %s (%v), want nothing made on the volume; its log:\n%s", root, err, log.String())
	}
	if started || log.String() != "" {
		t.Errorf("the clear started a deleter (%t) or logged %q, want neither for a home layers directory that is not there", started, log.String())
	}
}

func TestAHomeLayersClearRunsBesideTheRolesAndEndsWithItsContextWhileItsDeleterHangs(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	cover := coverUnder(t, namespaceScratch(t, ""))
	stale := filepath.Join(cover.homeLayersRoot(), "earlier-pod")
	mkdirFixture(t, filepath.Join(stale, "tester", "upper"))
	hung := func(RoleCover, bool) ([]string, []string, error) { return []string{"/bin/sleep", "300"}, nil, nil }
	cfg := Config{
		RolesDir: cover.RolesDir, PodUID: filepath.Base(cover.HomeLayers),
		roleHomeLayers: cover.homeLayersRoot(), trimDeleteLaunch: hung,
	}
	guard := &pidGuard{}
	held := func() int {
		guard.mu.Lock()
		defer guard.mu.Unlock()
		return len(guard.held())
	}
	log := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := serveHomeLayersClear(ctx, cfg, guard, (&roleLog{stdout: log, stderr: log}).linef)
	testwait.Eventually(t, "the clear's deleter, which never answers, to be started", func() bool { return held() == 1 })
	select {
	case <-done:
		t.Fatalf("the clear ended while its deleter had not answered and its context had not ended; its log:\n%s", log.String())
	default:
	}
	cancel()
	testwait.Receive(t, "the clear's end once its context ended, with its deleter still not answering", done)
	if n := held(); n != 0 {
		t.Errorf("the guard holds %d processes after the clear ended, want none: its deleter was not ended and waited for", n)
	}
	if _, err := os.Lstat(stale); err != nil {
		t.Errorf("the entry the killed deleter never removed reads %v, want it left for the next launcher", err)
	}
}

type fullVolumePlan struct {
	Dir string `json:"dir"`
}

// TestTheDeleterFreesAFullVolumeThatHasNoHomeLayersDirectory is a kept volume a worker image from
// before the home layers' move filled: it has the roles' temporary directory and a reclaimable
// cache, no pods' home layers directory, and no room for one. The deleter still removes the cache
// entry, makes nothing, and a role's home layer can be made once it has.
func TestTheDeleterFreesAFullVolumeThatHasNoHomeLayersDirectory(t *testing.T) {
	t.Parallel()
	if raw := os.Getenv(fullVolumeEnv); raw != "" {
		var plan fullVolumePlan
		if err := json.Unmarshal([]byte(raw), &plan); err != nil {
			fmt.Println("full error=" + err.Error())
			os.Exit(2)
		}
		if err := runFullVolume(t, plan); err != nil {
			fmt.Println("full error=" + err.Error())
			os.Exit(1)
		}
		exitHelper(t)
	}
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(fullVolumePlan{Dir: stageMountPoint(t)})
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(self, reentry(t, "TestTheDeleterFreesAFullVolumeThatHasNoHomeLayersDirectory")...)
	stage.Env = append(os.Environ(), fullVolumeEnv+"="+string(encoded))
	stage.SysProcAttr = roleStageAttr()
	output, err := stage.CombinedOutput()
	if err != nil {
		t.Fatalf("the stage: %v\n%s", err, output)
	}
	report := reportedAs(string(output), "full ")
	for key, want := range map[string]string{
		"refused":        "no space",
		"removed":        "yes",
		"entry":          "absent",
		"role-homes":     "absent",
		"layer-made-now": "yes",
	} {
		if report[key] != want {
			t.Errorf("the stage reports %s=%q, want %q; it printed:\n%s", key, report[key], want, output)
		}
	}
}

// A microVM role's home layer is in memory, so a full volume that has the role's own /tmp and
// /var/tmp directories and no pods' home layers directory, as a kept volume of a worker image from
// before the home layers' move can be, still starts it.
func TestAMicroVMRoleStartsOnAFullVolumeThatHasNoHomeLayersDirectory(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	_, output := microVMStageReport(t, microVMPlan{Case: "full-volume"})
	report := reportedAs(output, "full ")
	for key, want := range map[string]string{
		"refused":    "no space",
		"status":     "0",
		"role-homes": "absent",
	} {
		if report[key] != want {
			t.Errorf("the stage reports %s=%q, want %q; it printed:\n%s", key, report[key], want, output)
		}
	}
}

// ownVolume puts the roles' temporary directory and the pods' home layers directory on a small
// filesystem of their own, as they are on the pod's volume, apart from the role homes.
func (s *microVMStage) ownVolume() error {
	volume := filepath.Join(s.plan.Mount, "volume")
	if err := os.Mkdir(volume, 0o755); err != nil {
		return err
	}
	if err := mountTmpfs(volume, "size=1m,nr_inodes=64"); err != nil {
		return err
	}
	s.cover.TempDir, s.cover.HomeLayers = filepath.Join(volume, "role-tmp"), filepath.Join(volume, "role-homes", "pod-1")
	return nil
}

func (s *microVMStage) fullVolume() error {
	volume := filepath.Dir(s.cover.TempDir)
	if err := os.Remove(s.cover.homeLayersRoot()); err != nil {
		return err
	}
	role, homes := filepath.Join(s.cover.RolesDir, "a"), filepath.Join(s.cover.RolesDir, RoleHomesDir, "a")
	for _, replaced := range s.cover.replaced() {
		if replaced.temporary {
			if err := os.MkdirAll(filepath.Join(s.cover.TempDir, "a", filepath.Base(replaced.from(role, homes))), 0o755); err != nil {
				return err
			}
		}
	}
	if err := fillVolume(volume); err != nil {
		return err
	}
	switch err := os.Mkdir(filepath.Join(volume, "probe"), 0o755); {
	case errors.Is(err, syscall.ENOSPC):
		fmt.Println("full refused=no space")
	default:
		fmt.Printf("full refused=%v\n", err)
	}
	process, err := s.startShim("a", 1, []string{"/bin/true"}, nil)
	if err != nil {
		return err
	}
	running(s.t, "full", process).finish()
	fmt.Println("full role-homes=" + presence(s.cover.homeLayersRoot()))
	return nil
}

func reportedAs(output, prefix string) map[string]string {
	report := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), prefix)
		if !ok {
			continue
		}
		if key, value, ok := strings.Cut(rest, "="); ok {
			report[key] = value
		}
	}
	return report
}

func runFullVolume(t *testing.T, plan fullVolumePlan) error {
	if err := privateMounts(); err != nil {
		return err
	}
	if err := stageOwnProc(); err != nil {
		return err
	}
	if err := mountTmpfs(plan.Dir, "size=1m,nr_inodes=48"); err != nil {
		return err
	}
	d := plan.Dir
	cover := RoleCover{
		RolesDir: filepath.Join(d, "roles"), Home: filepath.Join(d, "home"), HomeMounts: filepath.Join(d, "home-mounts"),
		FixedRoot: filepath.Join(d, "fixed"), TempDir: filepath.Join(d, "role-tmp"), HomeLayers: filepath.Join(d, "role-homes", "pod"),
	}
	dirs := []string{cover.RolesDir, cover.Home, cover.HomeMounts, cover.TempDir}
	for _, name := range []string{RoleGHDir, RolePrivateDir, RoleStateDir} {
		dirs = append(dirs, filepath.Join(cover.FixedRoot, name))
	}
	entry := filepath.Join(d, "cache", "entry")
	dirs = append(dirs, entry)
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	for i := range 8 {
		if err := os.WriteFile(filepath.Join(entry, fmt.Sprintf("part-%d", i)), make([]byte, 16<<10), 0o644); err != nil {
			return err
		}
	}
	if err := fillVolume(d); err != nil {
		return err
	}
	switch err := os.Mkdir(filepath.Join(d, "probe"), 0o755); {
	case errors.Is(err, syscall.ENOSPC):
		fmt.Println("full refused=no space")
	default:
		fmt.Printf("full refused=%v\n", err)
	}
	handle, err := openVolumeDir(filepath.Join(d, "cache"))
	if err != nil {
		return err
	}
	defer func() { _ = handle.Close() }()
	listed := &sweepDir{root: ReclaimableRoot{Path: filepath.Join(d, "cache")}, handle: handle}
	remover, err := startContainedRemover(&pidGuard{}, false, launchTestDeleterFrom(t, stageSelf, trimDeleteHelperPlan{}), cover, []*sweepDir{listed})
	if err != nil {
		return err
	}
	if err := remover.removeAll(listed, "entry"); err != nil {
		fmt.Printf("full removed=%v\n", err)
	} else {
		fmt.Println("full removed=yes")
	}
	remover.close()
	fmt.Println("full entry=" + presence(entry))
	fmt.Println("full role-homes=" + presence(cover.homeLayersRoot()))
	if err := makeUnlinked(cover.homeLayersRoot(), "pod", "tester", "upper"); err != nil {
		fmt.Printf("full layer-made-now=%v\n", err)
	} else {
		fmt.Println("full layer-made-now=yes")
	}
	return nil
}

// fillVolume takes every block and every inode left on the filesystem at dir.
func fillVolume(dir string) error {
	filler, err := os.Create(filepath.Join(dir, "filler"))
	if err != nil {
		return err
	}
	chunk := make([]byte, 4<<10)
	for {
		if _, err := filler.Write(chunk); err != nil {
			if !errors.Is(err, syscall.ENOSPC) {
				_ = filler.Close()
				return err
			}
			break
		}
	}
	if err := filler.Close(); err != nil && !errors.Is(err, syscall.ENOSPC) {
		return err
	}
	for i := 0; ; i++ {
		f, err := os.Create(filepath.Join(dir, fmt.Sprintf("inode-%d", i)))
		if errors.Is(err, syscall.ENOSPC) {
			return nil
		}
		if err != nil {
			return err
		}
		_ = f.Close()
	}
}
