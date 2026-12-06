//go:build linux

package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// reviewRunnerEnv carries TestReviewRunnerHelper's plan, and reviewProbeEnv marks a copy of this
// test binary that stands for the git and jj of the reviewer's clone's provisioning: TestMain runs
// it as reviewProbe and nothing else, and it writes its user map and its effective capabilities,
// and on a second line whether it could write a file in its TMPDIR, to the file the variable names.
// reviewPeerEnv, where it is not empty, names another review role's clone the probe tries to reach.
const (
	reviewRunnerEnv = "LEGION_LAUNCHER_TEST_REVIEW_RUNNER"
	reviewProbeEnv  = "LEGION_LAUNCHER_TEST_REVIEW_PROBE"
	reviewPeerEnv   = "LEGION_TEST_REVIEW_PEER"
)

func init() {
	helperChildVariables = append(helperChildVariables, reviewRunnerEnv)
	mainHelpers[reviewProbeEnv] = reviewProbe
}

// reviewProbe is the copy that stands for git and jj: it records where it runs, and on a second
// line whether it could write a file in its TMPDIR, and fails, so the provisioning that started it
// stops there. Where reviewPeerEnv names a peer's clone, a third line records what reviewPeerProbe
// could do with that clone: `peer <list> <read> <write>`. The file it writes has a name of its own
// (os.CreateTemp) and is the one it removes: with no TMPDIR in the plan, its TMPDIR is the
// machine's shared /tmp, where a fixed name could be another process's.
func reviewProbe() {
	uidMap, _ := os.ReadFile("/proc/self/uid_map")
	status, _ := os.ReadFile("/proc/self/status")
	capabilities := ""
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "CapEff:") {
			capabilities = strings.TrimSpace(strings.TrimPrefix(line, "CapEff:"))
		}
	}
	tmp := "writable"
	if file, err := os.CreateTemp("", "probe-*"); err != nil {
		tmp = strings.ReplaceAll(err.Error(), "\n", " ")
	} else {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}
	record := strings.Join(strings.Fields(string(uidMap)), " ") + " " + capabilities + "\ntmpdir " + tmp + "\n"
	if peer := os.Getenv(reviewPeerEnv); peer != "" {
		listed, read, written := reviewPeerProbe(filepath.Base(os.Getenv(reviewProbeEnv)), peer)
		record += fmt.Sprintf("peer %s %s %s\n", listed, read, written)
	}
	if file, err := os.OpenFile(os.Getenv(reviewProbeEnv), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = file.WriteString(record)
		_ = file.Close()
	}
	os.Exit(1)
}

// reviewRunnerPlan is the helper's input: the reviewer's clone it provisions, the directory that
// holds the probe as git and jj, and the files the probe records to, first under the reviewer's
// role-init and then, where Plain names one, under a runner with no namespace. A TempDir that is
// not empty is the TMPDIR the helper's role-init is told, in place of the test's own, and a Peer
// that is not empty is the other review role's clone the probe tries to reach (reviewPeerEnv).
type reviewRunnerPlan struct {
	Workspace, Issue, Bin, Record, Plain, TempDir, Peer string
}

// runReviewRunner runs TestReviewRunnerHelper over a plan of the row's own and returns the plan
// and the helper's output: one copy of this test binary as both git and jj under the row's
// directory, the reviewer's clone of ACME-1 in a state directory there, and the probe's record
// beside them. shape sets the rest of the plan from the row's directory and the state directory.
// The helper runs in a user namespace of its own where it is uid 0, as role-init is.
func runReviewRunner(t *testing.T, shape func(root, state string, plan *reviewRunnerPlan)) (reviewRunnerPlan, []byte) {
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
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// The probe reads neither its argv nor its own file, so jj is the same file as git.
	if err := execfile.Write(filepath.Join(bin, "git"), body, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(bin, "git"), filepath.Join(bin, "jj")); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "state")
	review, err := workspace.ReviewLocation(state, ghrepo.MustParse("acme/widgets"), "ACME-1", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	plan := reviewRunnerPlan{Workspace: review, Issue: "ACME-1", Bin: bin, Record: filepath.Join(root, "role")}
	shape(root, state, &plan)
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
	return plan, output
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
	plan, output := runReviewRunner(t, func(root, _ string, plan *reviewRunnerPlan) { plan.Plain = filepath.Join(root, "plain") })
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

// A reviewer can be the first role the daemon starts in a new issue pod, on a volume where no
// role's shim has yet made the scratch the runtime tells every role to write in, and its own
// clone's provisioning makes a jj home under TMPDIR before the shim starts. So the reviewer's
// role-init makes that scratch first, as the shim would (podsafety.EnsureScratch). The row runs
// roleWorkspace for a reviewer, in a user namespace of its own where it is uid 0 as role-init is,
// told a TMPDIR on the volume as the runtime tells it (sandbox.roleEnvironment's scratch) that
// nothing has made, with the probe first on PATH as git and jj. The provisioning gets past its jj
// home to its first git, and that git, which runs as the role's unprivileged user as the shim does,
// can write in the TMPDIR role-init made. The helper first reads that the TMPDIR is not there, so
// the row cannot pass on a directory something else made.
func TestAReviewerFirstOnANewVolumeMakesItsScratchBeforeItsClone(t *testing.T) {
	plan, output := runReviewRunner(t, func(_, state string, plan *reviewRunnerPlan) { plan.TempDir = filepath.Join(state, "scratch", "tmp") })
	if !strings.Contains(string(output), "helper tmpdir-before=absent\n") {
		t.Fatalf("the helper did not read the TMPDIR %s as absent before role-init, so the row proves nothing about who made it:\n%s", plan.TempDir, output)
	}
	recorded, err := os.ReadFile(plan.Record)
	if err != nil {
		t.Fatalf("the probe recorded nothing (%v): the reviewer's role-init stopped before its clone's first git, told a TMPDIR nothing had made:\n%s", err, output)
	}
	if lines := strings.Split(string(recorded), "\n"); len(lines) < 2 || lines[1] != "tmpdir writable" {
		t.Errorf("the provisioning's first git, as the role's unprivileged user, recorded %q, want %q: the TMPDIR role-init made is the role's to write\n%s", recorded, "tmpdir writable", output)
	}
}

// TestReviewRunnerHelper is the reviewer's role-init as far as its clone's provisioning, in a user
// namespace where it is uid 0: roleWorkspace for the reviewer, whose first git is the probe, then,
// where the plan names a record for it, the probe under a runner with no namespace. It reports
// roleWorkspace's error and exits.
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
	if err := privateMounts(); err != nil {
		fmt.Println("helper error:", err)
		os.Exit(2)
	}
	// The reviewer's role-init makes the scratch its environment names (podsafety.EnsureScratch),
	// so the helper is told the plan's and none of this process's own, which are the machine's:
	// role-init would make those directories and clear the set-group-ID bit of its TMPDIR.
	for _, name := range podsafety.ScratchVariables {
		if err := os.Unsetenv(name); err != nil {
			fmt.Println("helper error:", err)
			os.Exit(2)
		}
	}
	told := map[string]string{
		"PATH": plan.Bin + string(os.PathListSeparator) + os.Getenv("PATH"), "LEGION_WORKSPACE": plan.Workspace,
		"LEGION_ISSUE": plan.Issue, "LEGION_ROLE": string(claim.RoleReviewer), "LEGION_DEFAULT_BRANCH": "main", reviewProbeEnv: plan.Record,
		reviewPeerEnv: plan.Peer,
	}
	if plan.TempDir != "" {
		told["TMPDIR"] = plan.TempDir
		fmt.Printf("helper tmpdir-before=%s\n", presence(plan.TempDir))
	}
	for name, value := range told {
		if err := os.Setenv(name, value); err != nil {
			fmt.Println("helper error:", err)
			os.Exit(2)
		}
	}
	_ = os.Unsetenv(workspace.ReviewHeadEnv)
	err := roleWorkspace(context.Background())
	fmt.Println("helper role-init:", err)
	if plan.Plain != "" {
		if err := os.Setenv(reviewProbeEnv, plan.Plain); err != nil {
			fmt.Println("helper error:", err)
			os.Exit(2)
		}
		_, err = workspace.NewRunner(procgroup.NoReaper, time.Minute, map[string]string{"git": filepath.Join(plan.Bin, "git")}).Run(context.Background(),
			workspace.Command{Argv: []string{"git", "status"}, Dir: filepath.Dir(plan.Bin), Timeout: time.Minute})
		fmt.Println("helper plain:", err)
	}
	os.Exit(0)
}

// A provisioning command must not reach peers even before the shim starts. Exercise both the
// first clone's staging directory and an existing clone's refresh path. The same probe under a
// plain runner is the negative control: it can reach and change the synthetic peer.
func TestReviewProvisioningHidesPeersBeforeItsFirstCommand(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing bool
	}{{"new clone", false}, {"existing clone", true}} {
		t.Run(tc.name, func(t *testing.T) {
			plan, output := runReviewRunner(t, func(root, state string, plan *reviewRunnerPlan) {
				var err error
				plan.Peer, err = workspace.ReviewLocation(state, ghrepo.MustParse("acme/widgets"), "ACME-1", "critic")
				if err != nil {
					t.Fatal(err)
				}
				configDir := filepath.Join(plan.Peer, ".git")
				if err := os.MkdirAll(configDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(configDir, "config"), []byte("[legion-test]\n\tsentinel = peer\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if tc.existing {
					for _, name := range []string{".git", ".jj"} {
						if err := os.MkdirAll(filepath.Join(plan.Workspace, name), 0o755); err != nil {
							t.Fatal(err)
						}
					}
				}
				plan.Plain = filepath.Join(root, "plain")
			})
			for _, want := range []struct{ path, outcome string }{
				{plan.Record, "peer refused refused refused"},
				{plan.Plain, "peer listed read written"},
			} {
				record, err := os.ReadFile(want.path)
				if err != nil {
					t.Fatalf("no probe record at %s: %v\n%s", want.path, err, output)
				}
				if !slices.Contains(strings.Split(string(record), "\n"), want.outcome) {
					t.Errorf("%s recorded %q, want %q\n%s", want.path, record, want.outcome, output)
				}
			}
			config, err := os.ReadFile(filepath.Join(plan.Peer, ".git", "config"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(config), reviewPlantedMark+"role") || presence(filepath.Join(plan.Peer, reviewPlantedMark+"role")) != "absent" {
				t.Errorf("the isolated provisioning probe modified its peer: %s", config)
			}
			if !strings.Contains(string(config), reviewPlantedMark+"plain") {
				t.Errorf("negative control did not modify the fixture configuration: %s", config)
			}
		})
	}
}
