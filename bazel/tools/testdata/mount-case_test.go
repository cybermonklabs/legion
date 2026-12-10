//go:build linux

package mountcase_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// This proof creates a user/mount namespace. Run it only on an authorized namespace-capable
// worker, with the actual old script, repaired script and compiled renamer supplied by path.
func TestSameDeviceBindMountRenameOnly(t *testing.T) {
	if os.Getenv("CHECKOUT_MOUNT_CHILD") != "1" {
		for _, variable := range []string{"CHECKOUT_OLD_SCRIPT", "WITH_TOOLS_SCRIPT", "LEGION_RENAME_ONLY"} {
			path := os.Getenv(variable)
			if !filepath.IsAbs(path) {
				t.Fatalf("%s must name an absolute path", variable)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			digest := sha256.New()
			_, copyErr := io.Copy(digest, file)
			closeErr := file.Close()
			if copyErr != nil || closeErr != nil {
				t.Fatalf("hash %s: %v", path, errors.Join(copyErr, closeErr))
			}
			t.Logf("%s=%s sha256=%x", variable, path, digest.Sum(nil))
		}
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, "-test.v", "-test.run=^TestSameDeviceBindMountRenameOnly$")
		cmd.Env = append(os.Environ(), "CHECKOUT_MOUNT_CHILD=1")
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
			UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
			GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
			GidMappingsEnableSetgroups: false,
		}
		output, err := cmd.CombinedOutput()
		t.Logf("namespace proof output:\n%s", output)
		if err != nil {
			t.Fatalf("namespace proof: %v", err)
		}
		return
	}
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		t.Fatalf("make namespace mounts private: %v", err)
	}
	for _, version := range []string{"old", "repaired"} {
		t.Run(version, func(t *testing.T) { mountCase(t, version) })
	}
}

func mountCase(t *testing.T, version string) {
	t.Helper()
	work := t.TempDir()
	root, deps, runfiles := filepath.Join(work, "checkout"), filepath.Join(work, "deps"), filepath.Join(work, "runfiles")
	for path, text := range map[string]string{
		filepath.Join(root, ".bazelrc"):                           "",
		filepath.Join(deps, "install_fields.json"):                "{}\n",
		filepath.Join(deps, "workspaces.txt"):                     "",
		filepath.Join(deps, "node_modules/.bun/package/index.js"): "store\n",
		filepath.Join(deps, "node_modules/package/index.js"):      "complete package\n",
		filepath.Join(deps, "node_modules/.hidden"):               "hidden\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if version == "repaired" {
		archive := exec.Command("tar", "-cf", filepath.Join(deps, "install.tar"), "-C", deps,
			"install_fields.json", "workspaces.txt", "node_modules")
		if out, err := archive.CombinedOutput(); err != nil {
			t.Fatalf("archive fixture install: %v\n%s", err, out)
		}
		for _, path := range []string{"node_modules", "workspaces.txt"} {
			if err := os.RemoveAll(filepath.Join(deps, path)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.Mkdir(runfiles, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"_main": root, "deps": deps, "rename-only": os.Getenv("LEGION_RENAME_ONLY")} {
		if err := os.Symlink(path, filepath.Join(runfiles, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mount(root, root, "", syscall.MS_BIND, ""); err != nil {
		t.Fatalf("bind checkout: %v", err)
	}
	defer func() {
		if err := syscall.Unmount(root, 0); err != nil {
			t.Errorf("unmount owned checkout: %v", err)
		}
	}()
	var parentStat, rootStat syscall.Stat_t
	if err := syscall.Stat(work, &parentStat); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Stat(root, &rootStat); err != nil {
		t.Fatal(err)
	}
	if parentStat.Dev != rootStat.Dev {
		t.Fatalf("bind mount changed device: parent=%d checkout=%d", parentStat.Dev, rootStat.Dev)
	}
	mountinfo, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, line := range strings.Split(string(mountinfo), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 4 && fields[4] == root {
			t.Logf("bind mount: %s", line)
			found = true
		}
	}
	if !found {
		t.Fatal("checkout bind mount missing from mountinfo")
	}
	t.Logf("same-device boundary: parent st_dev=%d checkout st_dev=%d", parentStat.Dev, rootStat.Dev)
	probe := filepath.Join(work, "rename-probe")
	if err := os.Mkdir(probe, 0o755); err != nil {
		t.Fatal(err)
	}
	probeDestination := filepath.Join(root, "rename-probe")
	if err := os.Rename(probe, probeDestination); !errors.Is(err, syscall.EXDEV) {
		t.Fatalf("real rename across bind mount = %v, want EXDEV", err)
	}
	if _, err := os.Lstat(probeDestination); !os.IsNotExist(err) {
		t.Fatalf("rename probe created destination: %v", err)
	}
	script := os.Getenv("CHECKOUT_OLD_SCRIPT")
	if version == "repaired" {
		script = os.Getenv("WITH_TOOLS_SCRIPT")
	}
	cmd := exec.Command("bash", script, "true")
	cmd.Dir = work
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(key, "LEGION_TOOL_") || key == "LEGION_BUN_CHECKOUT_INSTALL" || key == "LEGION_RENAME_ONLY" || key == "TEST_SRCDIR" || key == "RUNFILES_DIR" || key == "BASH_ENV" {
			continue
		}
		cmd.Env = append(cmd.Env, pair)
	}
	cmd.Env = append(cmd.Env, "TEST_SRCDIR="+runfiles, "LEGION_TOOL_FILES=LEGION_BUN_CHECKOUT_INSTALL LEGION_RENAME_ONLY", "LEGION_BUN_CHECKOUT_INSTALL=deps/install_fields.json", "LEGION_RENAME_ONLY=rename-only")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	t.Logf("cwd: %s\ncommand: bash %s true\nstatus: %v\nstdout:\n%s\nstderr:\n%s", work, script, err, &stdout, &stderr)
	destination := filepath.Join(root, "node_modules")
	if version == "old" {
		if err != nil {
			t.Fatalf("old script did not demonstrate copy fallback: %v", err)
		}
		for path, want := range map[string]string{"package/index.js": "complete package\n", ".hidden": "hidden\n"} {
			got, err := os.ReadFile(filepath.Join(destination, path))
			if err != nil || string(got) != want {
				t.Fatalf("old copy %s = %q: %v", path, got, err)
			}
		}
		t.Log("old script violated refusal: a complete destination appeared across the real EXDEV boundary")
		return
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() == 0 {
		t.Fatalf("repaired script did not refuse publication: %v", err)
	}
	if !strings.Contains(stderr.String(), syscall.EXDEV.Error()) {
		t.Fatalf("repaired refusal was not the actual rename's EXDEV: %s", &stderr)
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("repaired refusal left a destination: %v", err)
	}
	stages, err := filepath.Glob(filepath.Join(work, ".node_modules.*"))
	if err != nil || len(stages) != 0 {
		t.Fatalf("unpublished stages remain: %v: %v", stages, err)
	}
	t.Logf("repaired publication refused EXDEV with no destination: %s", destination)
}
