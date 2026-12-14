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
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// reviewRunnerEnv carries TestReviewRunnerHelper's plan. reviewProbeRecord is the file beside a
// copy of this test binary named git that makes the copy the probe (reviewProbe): the preparation
// starts its git with an environment of its own, so no variable can mark the copy, and the file it
// records to is the marker.
const (
	reviewRunnerEnv   = "LEGION_LAUNCHER_TEST_REVIEW_RUNNER"
	reviewProbeRecord = "review-probe-record"
)

func init() {
	helperChildVariables = append(helperChildVariables, reviewRunnerEnv)
	if exe, err := os.Executable(); err == nil && filepath.Base(exe) == "git" {
		if record := filepath.Join(filepath.Dir(exe), reviewProbeRecord); fileExists(record) {
			reviewProbe(record)
		}
	}
}

// fileExists is whether a regular file is at path.
func fileExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// reviewProbe is the copy that stands for git: it appends to record the user map and the
// effective capabilities it runs with, one line per run, and fails, so the preparation that
// started it stops at its first git.
func reviewProbe(record string) {
	uidMap, _ := os.ReadFile("/proc/self/uid_map")
	status, _ := os.ReadFile("/proc/self/status")
	capabilities := ""
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "CapEff:") {
			capabilities = strings.TrimSpace(strings.TrimPrefix(line, "CapEff:"))
		}
	}
	line := strings.Join(strings.Fields(string(uidMap)), " ") + " " + capabilities + "\n"
	if file, err := os.OpenFile(record, os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		_, _ = file.WriteString(line)
		_ = file.Close()
	}
	os.Exit(1)
}

// reviewRunnerPlan is the helper's input: the issue workspace whose shared object store the
// reviewer's preparation reads, the directory that holds the probe as git, and whether the helper
// runs the probe again under a runner with no namespace (Plain). A TempDir that is not empty is
// the TMPDIR the helper's role-init is told, in place of the test's own.
type reviewRunnerPlan struct {
	Workspace, Bin, TempDir string
	Plain                   bool
}

// runReviewRunner runs TestReviewRunnerHelper over a plan of the row's own and returns the plan,
// the probe's record and the helper's output: a copy of this test binary as git under the row's
// directory, and the issue workspace of ACME-1 and its shared clone in a state directory there, as
// the layout names them. shape sets the rest of the plan from the state directory. The helper runs
// in user and mount namespaces of its own where it is uid 0, as role-init is.
func runReviewRunner(t *testing.T, shape func(state string, plan *reviewRunnerPlan)) (reviewRunnerPlan, string, []byte) {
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
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(filepath.Join(bin, "git"), body, 0o755); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(bin, reviewProbeRecord)
	if err := os.WriteFile(record, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The issue workspace and its shared clone, as the layout names them: an object store the
	// preparation opens, and nothing a real git would need, since the probe stands for every git.
	state := filepath.Join(root, "state")
	located, err := workspace.Location(state, ghrepo.MustParse("acme/widgets"), "ACME-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{located.Dir, filepath.Join(located.Clone, ".git", "objects")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	plan := reviewRunnerPlan{Workspace: located.Dir, Bin: bin}
	shape(state, &plan)
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self, "-test.run=^TestReviewRunnerHelper$")
	helper.Env = append(os.Environ(), reviewRunnerEnv+"="+string(encoded))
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
	return plan, string(recorded), output
}

// Every git of a reviewer's launch-commit preparation (prepareReviewObjects,
// workspace.PreparePodReviewObjects) starts in the role's own unprivileged user namespace, as the
// role's shim does: the image's unprivileged user, mapped to role-init's own uid, with no
// capability, so a git that the shared object store's content could exploit cannot unmount or
// remount a cover role-init made. The row runs roleWorkspace itself for a reviewer told a recorded
// head, in user and mount namespaces of its own where it is uid 0 as role-init is, with a copy of
// this test binary first on PATH as the compiled git, which records how it runs and fails, so the
// preparation stops at its first git. The control is the same probe under a runner with no
// namespace, which runs in the helper's own user namespace: it reads a map of its parent's, not the
// role's, so the row can tell the two apart.
func TestTheReviewersLaunchCommitGitRunsInTheRolesOwnUserNamespace(t *testing.T) {
	_, recorded, output := runReviewRunner(t, func(_ string, plan *reviewRunnerPlan) { plan.Plain = true })
	// One line for the preparation's first git, which stops it, then one for the control.
	lines := strings.Split(strings.TrimSuffix(recorded, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("the probe recorded %q, want one run under the reviewer's role-init and one under the plain runner:\n%s", lines, output)
	}
	role, plain := strings.Fields(lines[0]), strings.Fields(lines[1])
	if len(plain) > 0 && plain[0] == strconv.Itoa(roleUID) {
		t.Fatalf("control: the probe under a runner with no namespace reads its user map as %q, as the role's would: the row cannot tell the role's namespace apart", plain)
	}
	if len(role) < 4 || role[0] != strconv.Itoa(roleUID) || role[1] != "0" || role[2] != "1" {
		t.Fatalf("the first git of the reviewer's launch-commit preparation reads its user map as %q, want %d mapped to role-init's uid 0 alone:\n%s", role, roleUID, output)
	}
	if capabilities := role[len(role)-1]; strings.Trim(capabilities, "0") != "" {
		t.Errorf("the first git of the reviewer's launch-commit preparation holds the capabilities %s, want none", capabilities)
	}
}

// A reviewer can be the first role the daemon starts in a new issue pod, on a volume where no
// role's shim has yet made the scratch the runtime tells every role to write in
// (podsafety.EnsureScratch), and its role-init prepares the launch commits before the shim starts.
// The preparation makes its own Git directory under the role's own /tmp, never under TMPDIR, so it
// needs no scratch made first. The row runs roleWorkspace for a reviewer told a recorded head and
// a TMPDIR on the volume, as the runtime tells it (sandbox.roleEnvironment's scratch), that nothing
// has made, with the probe first on PATH as git: the preparation reaches its first git, which runs
// in the role's own namespace, and makes no TMPDIR on the way. The helper first reads that the
// TMPDIR is not there, so the row cannot pass on a directory something else made.
func TestAReviewerFirstOnANewVolumeReachesItsLaunchCommitGitWithNoScratch(t *testing.T) {
	plan, recorded, output := runReviewRunner(t, func(state string, plan *reviewRunnerPlan) {
		plan.TempDir = filepath.Join(state, "scratch", "tmp")
	})
	if !strings.Contains(string(output), "helper tmpdir-before=absent\n") {
		t.Fatalf("the helper did not read the TMPDIR %s as absent before role-init, so the row proves nothing:\n%s", plan.TempDir, output)
	}
	lines := strings.Split(strings.TrimSuffix(recorded, "\n"), "\n")
	if role := strings.Fields(lines[0]); len(lines) != 1 || len(role) < 1 || role[0] != strconv.Itoa(roleUID) {
		t.Fatalf("the probe recorded %q, want one run of the preparation's first git in the role's own namespace: the reviewer's role-init stopped before it, told a TMPDIR nothing had made:\n%s", lines, output)
	}
	if got := presence(plan.TempDir); got != "absent" {
		t.Errorf("the reviewer's role-init left the TMPDIR %s %s, want it absent: the preparation needs no scratch of the roles'", plan.TempDir, got)
	}
}

// A reviewer told a recorded head but no repository to fetch it from is refused, naming
// workspace.ReviewRepositoryEnv, before it looks for a git: the daemon tells that repository with
// every head, and no other repository holds the commits of another repository's pull request. PATH
// holds no git, so a preparation that went on past the variable would be refused for the git
// instead, naming no variable.
func TestAReviewerToldNoReviewRepositoryIsRefusedNamingIt(t *testing.T) {
	// Not parallel: it sets the reviewer's launch variables and PATH in the whole process's environment (t.Setenv).
	t.Setenv(workspace.ReviewHeadEnv, strings.Repeat("1", 40))
	t.Setenv(workspace.ReviewBaseEnv, strings.Repeat("2", 40))
	t.Setenv(workspace.ReviewRepositoryEnv, "")
	t.Setenv("PATH", t.TempDir())
	if err := prepareReviewObjects(t.Context(), t.TempDir()); err == nil || !strings.Contains(err.Error(), workspace.ReviewRepositoryEnv) {
		t.Fatalf("the preparation of a reviewer told no repository = %v, want a refusal naming %s", err, workspace.ReviewRepositoryEnv)
	}
}

// TestReviewRunnerHelper is the reviewer's role-init as far as its launch-commit preparation, in
// user and mount namespaces where it is uid 0: roleWorkspace for a reviewer told a recorded head,
// whose first git is the probe, then, where the plan asks for it, the probe under a runner with no
// namespace. It reports roleWorkspace's error and exits.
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
	// The cover role-init puts over the reviews directory stays in this namespace.
	if err := privateMounts(); err != nil {
		fmt.Println("helper error:", err)
		os.Exit(2)
	}
	// The host's root is unmapped in this helper. Give the private mount namespace
	// a /tmp owned by its mapped root, as role-init has in the worker.
	if err := mountTmpfs("/tmp", "size=1m,mode=0700"); err != nil {
		t.Fatalf("mount the helper's /tmp: %v", err)
	}
	told := map[string]string{
		"PATH": plan.Bin + string(os.PathListSeparator) + os.Getenv("PATH"), "LEGION_WORKSPACE": plan.Workspace,
		workspace.ReviewHeadEnv: strings.Repeat("1", 40), workspace.ReviewBaseEnv: strings.Repeat("2", 40), workspace.ReviewRepositoryEnv: "acme/widgets",
	}
	if plan.TempDir != "" {
		// The helper is told the plan's scratch and none of this process's own, which are the
		// machine's.
		for _, name := range podsafety.ScratchVariables {
			if err := os.Unsetenv(name); err != nil {
				fmt.Println("helper error:", err)
				os.Exit(2)
			}
		}
		told["TMPDIR"] = plan.TempDir
		fmt.Printf("helper tmpdir-before=%s\n", presence(plan.TempDir))
	}
	for name, value := range told {
		if err := os.Setenv(name, value); err != nil {
			fmt.Println("helper error:", err)
			os.Exit(2)
		}
	}
	err := roleWorkspace(context.Background(), RoleInitConfig{Role: string(claim.RoleReviewer)})
	fmt.Println("helper role-init:", err)
	if plan.Plain {
		_, err = workspace.NewRunner(procgroup.NoReaper, time.Minute, map[string]string{"git": filepath.Join(plan.Bin, "git")}).Run(context.Background(),
			workspace.Command{Argv: []string{"git", "status"}, Dir: filepath.Dir(plan.Bin), Timeout: time.Minute})
		fmt.Println("helper plain:", err)
	}
	os.Exit(0)
}
