//go:build linux

package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// reviewRunnerEnv carries TestReviewRunnerHelper's plan, and reviewProbeEnv marks a copy of this
// test binary that stands for the git and jj of the reviewer's clone's provisioning: TestMain runs
// it as reviewProbe and nothing else, and it writes its user map and its effective capabilities to
// the file the variable names.
const (
	reviewRunnerEnv = "LEGION_LAUNCHER_TEST_REVIEW_RUNNER"
	reviewProbeEnv  = "LEGION_LAUNCHER_TEST_REVIEW_PROBE"
)

func init() {
	helperChildVariables = append(helperChildVariables, reviewRunnerEnv)
	mainHelpers[reviewProbeEnv] = reviewProbe
}

// reviewProbe is the copy that stands for git and jj: it records where it runs and fails, so the
// provisioning that started it stops there.
func reviewProbe() {
	uidMap, _ := os.ReadFile("/proc/self/uid_map")
	status, _ := os.ReadFile("/proc/self/status")
	capabilities := ""
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "CapEff:") {
			capabilities = strings.TrimSpace(strings.TrimPrefix(line, "CapEff:"))
		}
	}
	record := strings.Join(strings.Fields(string(uidMap)), " ") + " " + capabilities + "\n"
	if file, err := os.OpenFile(os.Getenv(reviewProbeEnv), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = file.WriteString(record)
		_ = file.Close()
	}
	os.Exit(1)
}

// reviewRunnerPlan is the helper's input: the reviewer's clone it provisions, the directory that
// holds the probe as git and jj, and the files the probe records to, first under the reviewer's
// role-init and then under a runner with no namespace.
type reviewRunnerPlan struct {
	Workspace, Issue, Bin, Record, Plain string
}

// Every git and jj of the reviewer's own clone's provisioning starts in the role's own unprivileged
// user namespace, as the role's shim does: the reviewer's role-init (roleWorkspace) runs them there
// as the image's unprivileged user, mapped to role-init's own uid, with no capability, so a command
// the clone's configuration or the reviewer's home names cannot unmount or remount a cover role-init
// made. The row runs roleWorkspace itself for a reviewer, in a user namespace of its own where it
// is uid 0 as role-init is, with a copy of this test binary first on PATH as the compiled git and
// jj, which records where it runs and fails, so the provisioning stops at its first git. The
// control is the same probe under a runner with no namespace, which runs in the helper's own user
// namespace: it reads a map of its parent's, not the role's.
func TestTheReviewClonesCommandsRunInTheRolesOwnUserNamespace(t *testing.T) {
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"git", "jj"} {
		if err := execfile.Write(filepath.Join(bin, tool), body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	review, err := workspace.ReviewLocation(filepath.Join(root, "state"), ghrepo.MustParse("acme/widgets"), "ACME-1")
	if err != nil {
		t.Fatal(err)
	}
	plan := reviewRunnerPlan{Workspace: review, Issue: "ACME-1", Bin: bin, Record: filepath.Join(root, "role"), Plain: filepath.Join(root, "plain")}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self, "-test.run=^TestReviewRunnerHelper$")
	helper.Env = append(os.Environ(), reviewRunnerEnv+"="+string(encoded))
	helper.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	output, err := helper.CombinedOutput()
	if err != nil {
		t.Fatalf("the helper: %v\n%s", err, output)
	}
	read := func(file, what string) []string {
		t.Helper()
		recorded, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("%s: the probe recorded nothing (%v), so no git of it ran:\n%s", what, err, output)
		}
		return strings.Fields(strings.SplitN(string(recorded), "\n", 2)[0])
	}
	role := read(plan.Record, "the reviewer's role-init")
	if len(role) < 4 || role[0] != strconv.Itoa(roleUID) || role[1] != "0" || role[2] != "1" {
		t.Fatalf("the provisioning's first git under the reviewer's role-init reads its user map as %q, want %d mapped to role-init's uid 0 alone:\n%s", role, roleUID, output)
	}
	if capabilities := role[len(role)-1]; strings.Trim(capabilities, "0") != "" {
		t.Errorf("the provisioning's first git under the reviewer's role-init holds the capabilities %s, want none", capabilities)
	}
	if plain := read(plan.Plain, "control"); len(plain) > 0 && plain[0] == strconv.Itoa(roleUID) {
		t.Errorf("control: the probe under a runner with no namespace reads its user map as %q, want its parent's", plain)
	}
}

// TestReviewRunnerHelper is the reviewer's role-init as far as its clone's provisioning, in a user
// namespace where it is uid 0: roleWorkspace for the reviewer, whose first git is the probe, then
// the probe under a runner with no namespace. It reports roleWorkspace's error and exits.
func TestReviewRunnerHelper(t *testing.T) {
	encoded := os.Getenv(reviewRunnerEnv)
	if encoded == "" {
		return
	}
	var plan reviewRunnerPlan
	if err := json.Unmarshal([]byte(encoded), &plan); err != nil {
		fmt.Println("helper error:", err)
		os.Exit(2)
	}
	for name, value := range map[string]string{
		"PATH": plan.Bin + string(os.PathListSeparator) + os.Getenv("PATH"), "LEGION_WORKSPACE": plan.Workspace,
		"LEGION_ISSUE": plan.Issue, "LEGION_DEFAULT_BRANCH": "main", reviewProbeEnv: plan.Record,
	} {
		if err := os.Setenv(name, value); err != nil {
			fmt.Println("helper error:", err)
			os.Exit(2)
		}
	}
	_ = os.Unsetenv(workspace.ReviewHeadEnv)
	err := roleWorkspace(context.Background(), RoleInitConfig{Role: string(claim.RoleReviewer)})
	fmt.Println("helper role-init:", err)
	if err := os.Setenv(reviewProbeEnv, plan.Plain); err != nil {
		fmt.Println("helper error:", err)
		os.Exit(2)
	}
	_, err = workspace.NewRunner(procgroup.NoReaper, time.Minute, map[string]string{"git": filepath.Join(plan.Bin, "git")}).Run(context.Background(),
		workspace.Command{Argv: []string{"git", "status"}, Dir: filepath.Dir(plan.Bin), Timeout: time.Minute})
	fmt.Println("helper plain:", err)
	os.Exit(0)
}
