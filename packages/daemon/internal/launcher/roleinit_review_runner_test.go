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
// reviewPeerEnv, where it is not empty, is `<label>=<clone>`: the label the probe writes under, and
// another review role's clone the probe tries to reach, as reviewAgentEnv tells an agent its peers.
const (
	reviewRunnerEnv = "LEGION_LAUNCHER_TEST_REVIEW_RUNNER"
	reviewProbeEnv  = "LEGION_LAUNCHER_TEST_REVIEW_PROBE"
	reviewPeerEnv   = "LEGION_TEST_REVIEW_PEER"
)

// roleProbeLabel and plainProbeLabel are the labels TestReviewRunnerHelper tells the probe with its
// peer (reviewPeerEnv), under the reviewer's role-init and under the runner with no namespace: what
// the probe writes in the peer's clone begins reviewPlantedMark and its label.
const (
	roleProbeLabel  = "role"
	plainProbeLabel = "plain"
)

func init() {
	helperChildVariables = append(helperChildVariables, reviewRunnerEnv)
	mainHelpers[reviewProbeEnv] = reviewProbe
}

// reviewProbe is the copy that stands for git and jj: it records where it runs, and on a second
// line whether it could write a file in its TMPDIR, and fails, so the provisioning that started it
// stops there. Where reviewPeerEnv names a label and a peer's clone, a third line records what
// reviewPeerProbe could do with that clone under that label: `peer <list> <read> <write>`. The file
// it writes has a name of its own (os.CreateTemp) and is the one it removes: with no TMPDIR in the
// plan, its TMPDIR is the machine's shared /tmp, where a fixed name could be another process's.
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
		label, clone, _ := strings.Cut(peer, "=")
		listed, read, written := reviewPeerProbe(label, clone)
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
// With HideProc the helper puts an empty filesystem over its /proc before role-init, and a
// Sentinel that is not empty is a file whose presence the helper reports once role-init returns.
type reviewRunnerPlan struct {
	Workspace, Issue, Bin, Record, Plain, TempDir, Peer, Sentinel string
	HideProc                                                      bool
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

// TestReviewRunnerHelper runs the reviewer's clone provisioning in a user namespace where it is
// uid 0. HideProc first covers /proc. It runs roleWorkspace, whose first git is the probe, then
// reports the error and, when named, the sentinel's presence. Where the plan names a plain record,
// it also runs the probe without a namespace.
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
	peer := func(label string) string {
		if plan.Peer == "" {
			return ""
		}
		return label + "=" + plan.Peer
	}
	told := map[string]string{
		"PATH": plan.Bin + string(os.PathListSeparator) + os.Getenv("PATH"), "LEGION_WORKSPACE": plan.Workspace,
		"LEGION_ISSUE": plan.Issue, "LEGION_ROLE": string(claim.RoleReviewer), "LEGION_DEFAULT_BRANCH": "main", reviewProbeEnv: plan.Record,
		reviewPeerEnv: peer(roleProbeLabel),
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
	if plan.HideProc {
		if err := mountTmpfs("/proc", "size=1m"); err != nil {
			fmt.Println("helper error:", err)
			os.Exit(2)
		}
	}
	err := roleWorkspace(context.Background())
	fmt.Println("helper role-init:", err)
	if plan.Sentinel != "" {
		fmt.Printf("helper sentinel=%s\n", presence(plan.Sentinel))
	}
	if plan.Plain != "" {
		for name, value := range map[string]string{reviewProbeEnv: plan.Plain, reviewPeerEnv: peer(plainProbeLabel)} {
			if err := os.Setenv(name, value); err != nil {
				fmt.Println("helper error:", err)
				os.Exit(2)
			}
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
			if strings.Contains(string(config), reviewPlantedMark+roleProbeLabel) || presence(filepath.Join(plan.Peer, reviewPlantedMark+roleProbeLabel)) != "absent" {
				t.Errorf("the isolated provisioning probe modified its peer: %s", config)
			}
			if !strings.Contains(string(config), reviewPlantedMark+plainProbeLabel) {
				t.Errorf("negative control did not modify the fixture configuration: %s", config)
			}
		})
	}
}

// A provisioning command's mount view that role-init cannot finish once its cover is on comes off
// role-init's own view again, so role-init reads the volume's reviews directory again and its
// removal of the temporary sibling it made the new clone in reaches the volume. The row runs
// roleWorkspace for a reviewer with no clone yet, in a user namespace of its own where it is uid 0
// as role-init is, with an empty filesystem over its /proc: role-init binds each directory back
// under the cover through the descriptor's /proc/self/fd entry (descriptorPath), so that bind is
// the first step that fails, after the cover is on and before any command starts. The fault it
// catches is a cover left on role-init's view after such a failure (its control: coverReviewDirs
// with no take-off on an error), under which role-init no longer sees the file the row put in the
// reviews directory, and the temporary sibling stays on the volume.
func TestAProvisioningViewThatFailsUnderItsCoverComesOffRoleInitsView(t *testing.T) {
	plan, output := runReviewRunner(t, func(_, state string, plan *reviewRunnerPlan) {
		plan.HideProc = true
		plan.Sentinel = filepath.Join(workspace.ReviewRoot(state), "on-the-volume")
		if err := os.MkdirAll(filepath.Dir(plan.Sentinel), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(plan.Sentinel, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	})
	// The refusal names the temporary sibling in the command it ran, so the provisioning made it
	// and reached the start of its first command, which no probe record shows ran.
	if strings.Contains(string(output), "helper role-init: <nil>\n") || !strings.Contains(string(output), plan.Workspace+".review_") {
		t.Fatalf("the reviewer's role-init with no /proc refused no command of its new clone's provisioning:\n%s", output)
	}
	if presence(plan.Record) != "absent" {
		t.Fatalf("the probe ran under a view role-init could not finish:\n%s", output)
	}
	if !strings.Contains(string(output), "helper sentinel=present\n") {
		t.Errorf("after the failed view, role-init does not see %s, a file of the volume's reviews directory: the cover stayed on its view\n%s", plan.Sentinel, output)
	}
	staging, err := filepath.Glob(plan.Workspace + ".review_*")
	if err != nil {
		t.Fatal(err)
	}
	if len(staging) != 0 {
		t.Errorf("the temporary siblings %v of the failed provisioning are still on the volume\n%s", staging, output)
	}
}
