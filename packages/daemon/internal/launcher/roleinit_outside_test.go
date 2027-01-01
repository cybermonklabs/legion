//go:build linux

package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const (
	outsideRunnerEnv   = "LEGION_LAUNCHER_TEST_OUTSIDE_RUNNER"
	outsideProbeRecord = "outside-probe-record"
	outsideProbeHold   = "outside-probe-hold"
	outsideToken       = "fixture-outside-repository-token"
)

func init() {
	helperChildVariables = append(helperChildVariables, outsideRunnerEnv)
	if exe, err := os.Executable(); err == nil && filepath.Base(exe) == "git" {
		if record := filepath.Join(filepath.Dir(exe), outsideProbeRecord); fileExists(record) {
			outsideProbe(record)
		}
	}
}

type outsideReading struct {
	TokenFile string
	Mode      os.FileMode
	FileMode  os.FileMode
	Holds     bool
}

func outsideProbe(record string) {
	reading := outsideReading{TokenFile: os.Getenv("LEGION_PROVISIONING_TOKEN_FILE")}
	token, _ := os.ReadFile(reading.TokenFile)
	reading.Holds = string(token) == outsideToken
	if info, err := os.Stat(filepath.Dir(reading.TokenFile)); err == nil {
		reading.Mode = info.Mode().Perm()
	}
	if info, err := os.Stat(reading.TokenFile); err == nil {
		reading.FileMode = info.Mode().Perm()
	}
	if line, err := json.Marshal(reading); err == nil {
		_ = os.WriteFile(record, line, 0o600)
	}
	if fileExists(filepath.Join(filepath.Dir(record), outsideProbeHold)) {
		time.Sleep(time.Minute)
	}
	os.Exit(1)
}

type outsideRunnerPlan struct {
	State, Workspace, Bin, Home, TempDir, Memory string
	Signalled                                    bool
}

const (
	memoryUsable   = "usable"
	memoryReadOnly = "read-only"
	memoryMissing  = "missing"
)

func runOutsideRunner(t *testing.T, memory string, signalled bool) (recorded []byte, output string) {
	t.Helper()
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	root := namespaceScratch(t, "")
	plan := outsideRunnerPlan{State: filepath.Join(root, "state"), Bin: filepath.Join(root, "bin"),
		Home: filepath.Join(root, "gh"), TempDir: filepath.Join(root, "tmp"), Memory: memory, Signalled: signalled}
	for _, dir := range []string{plan.State, plan.Bin, plan.Home, plan.TempDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"git", "jj"} {
		if err := execfile.Write(filepath.Join(plan.Bin, name), body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	record := filepath.Join(plan.Bin, outsideProbeRecord)
	if err := os.WriteFile(record, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if signalled {
		if err := os.WriteFile(filepath.Join(plan.Bin, outsideProbeHold), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(plan.Home, ghconfig.HostsFile), []byte(ghconfig.Hosts(outsideToken)), 0o600); err != nil {
		t.Fatal(err)
	}
	located, err := workspace.Location(plan.State, ghrepo.MustParse("acme/widgets"), "ACME-1")
	if err != nil {
		t.Fatal(err)
	}
	plan.Workspace = located.Dir
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self, reentry(t, "TestOutsideRunnerHelper")...)
	helper.WaitDelay = time.Second
	helper.Env = append(os.Environ(), outsideRunnerEnv+"="+string(encoded))
	helper.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	said, err := helper.CombinedOutput()
	if err != nil {
		t.Fatalf("the helper: %v\n%s", err, said)
	}
	if recorded, err = os.ReadFile(record); err != nil {
		t.Fatal(err)
	}
	return recorded, string(said)
}

func TestAnOutsideRepositorysTokenStaysOffTheRolesScratch(t *testing.T) {
	t.Parallel()
	recorded, output := runOutsideRunner(t, memoryUsable, false)
	var reading outsideReading
	if err := json.Unmarshal(recorded, &reading); err != nil {
		t.Fatalf("role-init ran no git for the outside repository: %v\n%s", err, output)
	}
	if !reading.Holds {
		t.Fatalf("git was told the token file %q, which does not hold the role's token:\n%s", reading.TokenFile, output)
	}
	if !strings.HasPrefix(reading.TokenFile, roleMemoryDir+"/") || reading.Mode != 0o700 || reading.FileMode != 0o600 {
		t.Errorf("the token lay in %s, mode %o in a directory of mode %o, want mode 600 in a directory of mode 700 in %s", reading.TokenFile, reading.FileMode, reading.Mode, roleMemoryDir)
	}
	if !strings.Contains(output, "helper left=0\n") {
		t.Errorf("a failed git left something of the credential behind:\n%s", output)
	}
}

func TestARoleThatSIGTERMEndsWhileItClonesAnOutsideRepositoryLeavesNoToken(t *testing.T) {
	t.Parallel()
	recorded, output := runOutsideRunner(t, memoryUsable, true)
	var reading outsideReading
	if err := json.Unmarshal(recorded, &reading); err != nil {
		t.Fatalf("role-init ran no git for the outside repository: %v\n%s", err, output)
	}
	if !reading.Holds || strings.Contains(output, "helper role-init: <nil>") {
		t.Fatalf("SIGTERM did not end role-init while git held the token (held: %t):\n%s", reading.Holds, output)
	}
	if !strings.Contains(output, "helper left=0\n") {
		t.Errorf("SIGTERM left something of the credential behind:\n%s", output)
	}
}

func TestARoleWithNoMemoryDirectoryStopsBeforeItWritesAnOutsideRepositorysToken(t *testing.T) {
	t.Parallel()
	for _, memory := range []string{memoryReadOnly, memoryMissing} {
		t.Run(memory, func(t *testing.T) {
			t.Parallel()
			recorded, output := runOutsideRunner(t, memory, false)
			if len(recorded) != 0 {
				t.Errorf("role-init ran git with a credential, %s, though /dev/shm is %s:\n%s", recorded, memory, output)
			}
			_, line, _ := strings.Cut(output, "helper role-init: ")
			line, _, _ = strings.Cut(line, "\n")
			if !strings.Contains(line, "prepare the task's original repository: ") || !strings.Contains(line, "/dev/shm") {
				t.Errorf("role-init said %q, want an error that names /dev/shm:\n%s", line, output)
			}
			if !strings.Contains(output, "helper left=0\n") {
				t.Errorf("role-init left something of the credential behind:\n%s", output)
			}
		})
	}
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestOutsideRunnerHelper(t *testing.T) {
	encoded := os.Getenv(outsideRunnerEnv)
	if encoded == "" {
		return
	}
	fail := func(err error) {
		fmt.Println("helper error:", err)
		os.Exit(2)
	}
	var plan outsideRunnerPlan
	if err := json.Unmarshal([]byte(encoded), &plan); err != nil {
		fail(err)
	}
	if err := privateMounts(); err != nil {
		fail(err)
	}
	covered, flags := roleMemoryDir, uintptr(0)
	switch plan.Memory {
	case memoryReadOnly:
		flags = unix.MS_RDONLY
	case memoryMissing:
		covered = filepath.Dir(roleMemoryDir)
	}
	if err := unix.Mount("tmpfs", covered, "tmpfs", flags, "size=1m"); err != nil {
		fail(err)
	}
	if plan.Memory == memoryMissing {
		if err := os.WriteFile(os.DevNull, nil, 0o600); err != nil {
			fail(err)
		}
	}
	virtualStateDir = plan.State
	for name, value := range map[string]string{
		"PATH": plan.Bin + string(os.PathListSeparator) + os.Getenv("PATH"), "TMPDIR": plan.TempDir,
		"GH_CONFIG_DIR": plan.Home, "LEGION_WORKSPACE": plan.Workspace, "LEGION_ISSUE": "ACME-1",
		workspace.TaskRepositoryVariable: "acme/widgets", workspace.TaskDefaultBranchVariable: "main",
	} {
		if err := os.Setenv(name, value); err != nil {
			fail(err)
		}
	}
	held := func() (count int) {
		for _, dir := range []string{covered, plan.TempDir} {
			entries, err := os.ReadDir(dir)
			if err != nil {
				fail(err)
			}
			count += len(entries)
		}
		return count
	}
	before := held()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	if plan.Signalled {
		go func() {
			testwait.Holds(30*time.Second, testwait.Poll, func() bool {
				info, err := os.Stat(filepath.Join(plan.Bin, outsideProbeRecord))
				return err == nil && info.Size() > 0
			})
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		}()
	}
	fmt.Println("helper role-init:", roleWorkspace(ctx))
	stop()
	fmt.Printf("helper left=%d\n", held()-before)
	os.Exit(0)
}
