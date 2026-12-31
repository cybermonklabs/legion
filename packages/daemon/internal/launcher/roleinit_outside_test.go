//go:build linux

package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	outsideRunnerEnv   = "LEGION_LAUNCHER_TEST_OUTSIDE_RUNNER"
	outsideProbeRecord = "outside-probe-record"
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
	Holds     bool
}

func outsideProbe(record string) {
	reading := outsideReading{TokenFile: os.Getenv("LEGION_PROVISIONING_TOKEN_FILE")}
	token, _ := os.ReadFile(reading.TokenFile)
	reading.Holds = string(token) == outsideToken
	if info, err := os.Stat(filepath.Dir(reading.TokenFile)); err == nil {
		reading.Mode = info.Mode().Perm()
	}
	if line, err := json.Marshal(reading); err == nil {
		_ = os.WriteFile(record, line, 0o600)
	}
	os.Exit(1)
}

type outsideRunnerPlan struct{ State, Workspace, Bin, Home, TempDir string }

func TestAnOutsideRepositorysTokenStaysOffTheRolesScratch(t *testing.T) {
	t.Parallel()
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
		Home: filepath.Join(root, "gh"), TempDir: filepath.Join(root, "tmp")}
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
	output, err := helper.CombinedOutput()
	if err != nil {
		t.Fatalf("the helper: %v\n%s", err, output)
	}
	recorded, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var reading outsideReading
	if err := json.Unmarshal(recorded, &reading); err != nil {
		t.Fatalf("role-init ran no git for the outside repository: %v\n%s", err, output)
	}
	if !reading.Holds {
		t.Fatalf("git was told the token file %q, which does not hold the role's token:\n%s", reading.TokenFile, output)
	}
	if !strings.HasPrefix(reading.TokenFile, "/dev/shm/") || reading.Mode != 0o700 {
		t.Errorf("the token lay in %s, a directory of mode %o, want a directory of mode 700 in /dev/shm", reading.TokenFile, reading.Mode)
	}
	if !strings.Contains(string(output), "helper left=0\n") {
		t.Errorf("a failed git left something of the credential behind:\n%s", output)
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
	if err := mountTmpfs("/dev/shm", "size=1m"); err != nil {
		fail(err)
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
	fmt.Println("helper role-init:", roleWorkspace(context.Background()))
	left := 0
	for _, dir := range []string{"/dev/shm", plan.TempDir} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			fail(err)
		}
		left += len(entries)
	}
	fmt.Printf("helper left=%d\n", left)
	os.Exit(0)
}
