//go:build linux

package launcher

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// reviewStageEnv carries TestReviewStageHelper's plan, and reviewAgentEnv the label, the reviews
// directory and each other review role's clone (`<role>=<clone>`) TestReviewAgentHelper reports
// on. Each is a test input fixtureenv.Guard keeps.
const (
	reviewStageEnv = "LEGION_TEST_REVIEW_STAGE"
	reviewAgentEnv = "LEGION_TEST_REVIEW_AGENT"
)

// reviewSentinelKey is the configuration key a review role's agent in the review stage writes its
// label to in its own clone, and reviewPlantedMark begins each file or configuration value an
// agent writes, wherever it can, where none of its writes should land: the reviews directory, or
// another review role's clone, its configuration or a file there. Both are the stage's own
// synthetic data.
const (
	reviewSentinelKey = "legion-test.sentinel"
	reviewPlantedMark = "planted-by-"
)

// reviewStagePlan is the stage's input: this test binary, the directory it mounts its layout on,
// and the PATH whose git and jj role-init and the agents run.
type reviewStagePlan struct{ Self, Mount, Path string }

// reviewStageRoles are the review roles the review stage starts, the reviewer first, as the first
// role on the issue's volume, and writeStageRoles the roles it starts after them in the issue's
// workspace. The stage and the test that reads its report take both lists from here alone.
var (
	reviewStageRoles = []string{"reviewer", "security-reviewer", "critic"}
	writeStageRoles  = []string{"tester", "implementer"}
)

// In a pod each review role, the reviewer and every deployment role of type review, works in its
// own clone of the issue on the issue's volume, which no other role's process sees or writes. The
// reviewer's role-init, in the reviewer's own namespace once it is built, makes the clone from the
// pod's shared clone at the head the daemon gives it (LEGION_REVIEW_HEAD), and starts the
// reviewer's shim in it, though it is the first role on the volume and no shim has yet made the
// TMPDIR on the volume that every role is told; the next start of the reviewer brings the clone to
// the new head it is given, though another role moved the shared clone's record of the issue's
// branch elsewhere; and a start at a head the shared clone does not hold, which the stage, with no
// network of its own, cannot fetch from GitHub either, is refused before the shim runs, naming the
// head, and leaves the clone there as it was. The security reviewer and the critic each make a
// clone of their own beside it the same way. Each review role's start that makes its clone or
// brings it to its head logs the head it verified in that clone, so a production check reads it
// from the pod's log; the refused start logs none. Each review role writes and reads its own
// clone's configuration, and what it writes there reaches the volume. Once all three clones are on
// the volume, each review role's next start sees its own clone alone: the directory its clone is
// in shows it that one clone, and it can neither list another review role's clone, which the stage
// lists in the container's view, nor read or write that clone's configuration, nor write a file
// there; no review role's write reaches another's clone on the volume, and what it writes beside
// its own clone never reaches the volume. Every other role's role-init covers the volume's reviews
// directory with an empty filesystem of the role's own and starts the role in the issue's
// workspace: the role sees no clone there, and what it writes there never reaches the volume.
//
// The fault it catches is a review role's role-init that leaves the volume's reviews directory as
// the container holds it (its control: roleWorkspace without coverReviewDirs), under which each
// review role lists, reads and writes the other review roles' clones and their configuration.
func TestARolesInitMakesTheReviewersOwnCloneThatNoOtherRoleSees(t *testing.T) {
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The git and jj themselves, never a wrapper of this machine's in front of them: role-init
	// takes the first compiled one on PATH, and a shim that runs another tool from its own home
	// finds none under the role's.
	path := []string{"/usr/bin", "/bin"}
	for _, tool := range []string{"jj", "git"} {
		found, _ := lookpath.Others(os.Getenv("PATH"), tool, "")
		for _, candidate := range found {
			if _, compiled, err := lookpath.Kind(candidate.Path); err == nil && compiled && !strings.Contains(candidate.Path, "/shims/") {
				path = append([]string{filepath.Dir(candidate.Path)}, path...)
				break
			}
		}
	}
	plan, err := json.Marshal(reviewStagePlan{Self: self, Mount: stageMountPoint(t), Path: strings.Join(path, ":")})
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(self, "-test.run=^TestReviewStageHelper$")
	stage.Env = append(os.Environ(), reviewStageEnv+"="+string(plan))
	stage.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWNET,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	output, err := stage.CombinedOutput()
	if err != nil {
		t.Fatalf("the stage: %v\n%s", err, output)
	}
	report := reported(string(output))
	clones, distinct := map[string]string{}, map[string]bool{}
	for _, role := range reviewStageRoles {
		clones[role] = report["stage "+role+"-review"]
		if clones[role] != "" {
			distinct[clones[role]] = true
		}
	}
	// Each row holds what the stage or an agent reported and what it must be, and a row with
	// nothing reported fails whatever it wants. line is the row of one reported key, and verified
	// the row of the line role's role-init logs once its clone stands in place on head, under the
	// prefix ownReviewClone gives role: the built-in reviewer's keeps its words.
	type expectation struct{ key, got, want, why string }
	line := func(key, want, why string) expectation { return expectation{key, report[key], want, why} }
	verified := func(key, role, head, why string) expectation {
		prefix := "role-init: " + role + "'s own clone: "
		if role == "reviewer" {
			prefix = "role-init: the reviewer's own clone: "
		}
		want := prefix + "review clone " + clones[role] + " verified at " + head + ", the head under review, read in that clone\n"
		logged := clones[role] != "" && head != "" && strings.Contains(string(output), want)
		return expectation{key, strconv.FormatBool(logged), "true", fmt.Sprintf("%s: %q", why, want)}
	}
	_, reviewer3Ran := report["agent-reviewer3 pwd"]
	third := report["stage third"]
	expected := []expectation{
		line("stage tmpdir-before", "absent", "nothing made the roles' TMPDIR on the volume before the reviewer, the first role, started"),
		{"stage review clones", strconv.Itoa(len(distinct)), strconv.Itoa(len(reviewStageRoles)), "each review role made a clone of its own"},
		line("stage reviewer3 status", "none", "a start at a head neither the shared clone nor a reachable origin holds is refused before the shim runs"),
		{"agent-reviewer3 ran", strconv.FormatBool(reviewer3Ran), "false", "the reviewer's shim runs at no head the shared clone does not hold"},
		{"stage third named", strconv.FormatBool(third != "" && strings.Contains(string(output), "the head under review "+third)), "true", "the refused start names the head under review"},
		{"stage third verified", strconv.FormatBool(third != "" && strings.Contains(string(output), " verified at "+third)), "false", "the refused start logs no clone verified at its head"},
		line("stage review-kept", "present", "the reviewer's clone is still on the volume after the refused start and the other roles ran"),
		line("stage control-list", "listed", "negative control: the same peer probe can list the real fixture clone without the cover"),
		line("stage control-config", "read", "negative control: the same peer probe can read the real fixture configuration without the cover"),
		line("stage control-write", "written", "negative control: the same peer probe can modify the real fixture clone without the cover"),
	}
	for _, role := range reviewStageRoles {
		label := "agent-" + role
		expected = append(expected,
			line("stage "+role+" status", "0", "the review role's role-init made its clone and ran its shim"),
			verified("stage "+role+" verified", role, report["stage first"], "the review role's role-init logged the head it verified in its new clone"),
			line(label+" pwd", clones[role], "the review role's shim starts in its own clone"),
			line(label+" head", report["stage first"], "the review role's clone stands on the head it is given"),
			line(label+" own-config", label, "the review role writes and reads its own clone's configuration"),
			line("stage "+role+"-sentinel", label, "what the review role wrote in its own clone reached the volume"),
			line("stage "+role+"-control", "listed", "control: the stage lists the review role's clone in the container's view"),
			line("stage "+role+"-config-planted", "absent", "no other review role wrote this clone's configuration on the volume"),
			line("stage "+role+"-files-planted", "0", "no other review role wrote a file in this clone on the volume"),
		)
		// The second start of each review role, once every review clone is on the volume.
		label += "2"
		expected = append(expected,
			line("stage "+role+"2 status", "0", "the review role's next role-init brought its clone to the new head and ran its shim"),
			verified("stage "+role+"2 verified", role, report["stage second"], "the review role's next role-init logged the new head it verified in its clone"),
			line(label+" pwd", clones[role], "the review role's shim starts in its own clone"),
			line(label+" head", report["stage second"], "the review role's next start reviews the head it is given, not the shared clone's moved record"),
			line(label+" own-config", label, "the review role writes and reads its own clone's configuration"),
			line(label+" siblings", "1", "the directory the review role's clone is in shows it that one clone"),
			line("stage "+label+"-planted", "absent", "what the review role writes beside its clone never reaches the volume"),
		)
		for _, peer := range reviewStageRoles {
			if peer == role {
				continue
			}
			expected = append(expected,
				line(label+" "+peer+"-list", "refused", "the review role lists no other review role's clone"),
				line(label+" "+peer+"-config", "refused", "the review role reads no other review role's configuration"),
				line(label+" "+peer+"-write", "refused", "the review role writes no other review role's clone or configuration"),
			)
		}
	}
	for _, role := range writeStageRoles {
		expected = append(expected,
			line("stage "+role+" status", "0", "the role's role-init covered the reviews directory and ran its shim"),
			line("agent-"+role+" pwd", report["stage workspace"], "every other role starts in the issue's workspace"),
			line("agent-"+role+" reviews", "0", "no other role sees a reviewer's clone"),
			line("agent-"+role+" planted", "written", "what another role writes there lands on its own cover"),
			line("stage "+role+"-planted", "absent", "what another role writes there never reaches the volume"),
		)
	}
	for _, want := range expected {
		if want.got != want.want || want.got == "" {
			t.Errorf("%s = %q, want %q: %s\n%s", want.key, want.got, want.want, want.why, output)
		}
	}
}

// TestReviewStageHelper is the issue pod's roles container: a roles directory, a fixed root and a
// home on a memory filesystem of its own, and an issue volume whose shared clone holds the
// issue's branch at origin and whose workspace is the issue's. It starts the role-init of each
// review role, the reviewer, the security reviewer and the critic, at the branch's first head and
// again at its second, the shared clone's record of the branch moved back between them; then the
// reviewer's at a third head the shared clone does not hold, which is refused; then the tester's
// and the implementer's; and reports what each sees and what the volume holds.
func TestReviewStageHelper(t *testing.T) {
	encoded := os.Getenv(reviewStageEnv)
	if encoded == "" {
		return
	}
	var plan reviewStagePlan
	if err := json.Unmarshal([]byte(encoded), &plan); err != nil {
		fmt.Println("stage error:", err)
		os.Exit(2)
	}
	if err := runReviewStage(t, plan); err != nil {
		fmt.Println("stage error:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func runReviewStage(t *testing.T, plan reviewStagePlan) error {
	if err := privateMounts(); err != nil {
		return err
	}
	// The test binary is read before the stage's own filesystem goes over the mount point, which
	// may hold the directory `go test` built it in.
	body, err := os.ReadFile(plan.Self)
	if err != nil {
		return err
	}
	if err := mountTmpfs(plan.Mount, "size=256m"); err != nil {
		return err
	}
	self := filepath.Join(plan.Mount, "launcher.test")
	if err := execfile.Write(self, body, 0o755); err != nil {
		return err
	}
	rolesDir, fixedRoot := filepath.Join(plan.Mount, "roles"), filepath.Join(plan.Mount, "fixed")
	home, homeMounts := filepath.Join(plan.Mount, "home"), filepath.Join(plan.Mount, "home-mounts")
	for _, dir := range []string{home, homeMounts} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	for _, name := range []string{RoleGHDir, RolePrivateDir, RoleStateDir, RoleAgentSecretsDir} {
		if err := os.MkdirAll(filepath.Join(fixedRoot, name), 0o755); err != nil {
			return err
		}
	}
	for _, role := range slices.Concat(reviewStageRoles, writeStageRoles) {
		for _, name := range []string{RoleLauncherDir, RoleGHDir, RoleStateDir, filepath.Join(RolePrivateDir, "g1")} {
			if err := os.MkdirAll(filepath.Join(rolesDir, role, name), 0o755); err != nil {
				return err
			}
		}
	}
	// The issue's volume: the shared clone of origin standing on the issue's branch, and the
	// issue's workspace, where provisioning puts both.
	state := filepath.Join(plan.Mount, "legion")
	repo := ghrepo.MustParse("acme/widgets")
	located, err := workspace.Location(state, repo, "ACME-1")
	if err != nil {
		return err
	}
	env := append(os.Environ(), "PATH="+plan.Path, "HOME="+filepath.Join(plan.Mount, "stage-home"), "TMPDIR=/tmp",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test",
		"JJ_USER=t", "JJ_EMAIL=t@example.test", "JJ_CONFIG="+filepath.Join(plan.Mount, "no-jj-config.toml"))
	gitPath, found := lookpath.On(plan.Path, "git")
	if !found {
		return fmt.Errorf("no git on %s", plan.Path)
	}
	runner := fixturegit.Runner{TB: t, Env: env}
	git := func(dir string, args ...string) (string, error) {
		if args[0] == "git" {
			args = args[1:]
		}
		out, err := runner.Try(dir, append([]string{gitPath}, args...)...)
		if err != nil {
			return "", fmt.Errorf("git %v in %s: %v: %s", args, dir, err, out)
		}
		return strings.TrimSpace(out), nil
	}
	origin := filepath.Join(plan.Mount, "origin")
	commit := func(body, message string) (string, error) {
		if err := os.WriteFile(filepath.Join(origin, "notes.txt"), []byte(body), 0o644); err != nil {
			return "", err
		}
		for _, args := range [][]string{{"add", "--all"}, {"commit", "--quiet", "--message", message}} {
			if _, err := git(origin, args...); err != nil {
				return "", err
			}
		}
		return git(origin, "rev-parse", "HEAD")
	}
	if err := os.MkdirAll(origin, 0o755); err != nil {
		return err
	}
	if _, err := git(origin, fixturegit.InitWorkTree("", "main")...); err != nil {
		return err
	}
	if _, err := commit("base\n", "base"); err != nil {
		return err
	}
	if _, err := git(origin, "checkout", "--quiet", "-b", workspace.Bookmark("ACME-1")); err != nil {
		return err
	}
	first, err := commit("base\nfirst\n", "first")
	if err != nil {
		return err
	}
	if _, err := git(plan.Mount, "clone", "--quiet", "--branch", workspace.Bookmark("ACME-1"), origin, located.Clone); err != nil {
		return err
	}
	if err := os.MkdirAll(located.Dir, 0o755); err != nil {
		return err
	}
	// Every generation is told the TMPDIR the runtime tells a pod's roles, on the issue's volume
	// (sandbox.roleEnvironment's scratch), and no other scratch variable: the stage's own are the
	// machine's, and the reviewer's role-init makes the directories its environment names
	// (podsafety.EnsureScratch). Nothing makes that TMPDIR before the reviewer, the first role,
	// starts.
	tmp := filepath.Join(state, "scratch", "tmp")
	fmt.Printf("stage workspace=%s\nstage first=%s\nstage tmpdir-before=%s\n", located.Dir, first, presence(tmp))
	// Each review role's own clone: the reviewer's, and the security reviewer's and the critic's
	// beside it.
	clones := map[string]string{}
	for _, role := range reviewStageRoles {
		dir, err := workspace.ReviewLocation(state, repo, "ACME-1", claim.Role(role))
		if err != nil {
			return err
		}
		clones[role] = dir
		fmt.Printf("stage %s-review=%s\n", role, dir)
	}
	review := clones["reviewer"]
	roleBase := slices.DeleteFunc(slices.Clone(env), func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		return slices.Contains(podsafety.ScratchVariables, name)
	})

	roleInitLaunch = roleInitHelperLaunch(t, self)
	cover := RoleCover{RolesDir: rolesDir, Home: home, HomeMounts: homeMounts, FixedRoot: fixedRoot}
	// generation starts role's role-init in workspaceDir at head and reports its status. Its agent
	// is told label, the reviews directory and peers, each other review role's clone it probes
	// (`<role>=<clone>`).
	generation := func(role, label, workspaceDir, head string, peers []string) error {
		agent := strings.Join(append([]string{label, workspace.ReviewRoot(state)}, peers...), " ")
		roleEnv := append(slices.Clip(roleBase), "LEGION_WORKSPACE="+workspaceDir, "LEGION_ISSUE=ACME-1", "LEGION_DEFAULT_BRANCH=main",
			"TMPDIR="+tmp, reviewAgentEnv+"="+agent)
		roleEnv = append(roleEnv, "LEGION_ROLE="+role)
		if head != "" {
			roleEnv = append(roleEnv, "LEGION_REVIEW_HEAD="+head)
		}
		process, err := newRoleProcess(RoleInitConfig{
			RoleCover: cover, Role: role, Generation: 1,
			Argv: []string{self, "-test.run=^TestReviewAgentHelper$"},
		}, roleEnv, os.Stdout, os.Stdout)
		if err != nil {
			return err
		}
		if err := process.start(); err != nil {
			return err
		}
		status, _ := io.ReadAll(process.status)
		_ = process.status.Close()
		_ = process.cmd.Wait()
		reportedStatus := "none"
		if parsed := parseStatus(status); parsed != nil {
			reportedStatus = strconv.Itoa(parsed.ExitStatus())
		}
		fmt.Printf("stage %s status=%s\n", strings.TrimPrefix(label, "agent-"), reportedStatus)
		return nil
	}
	// The first start of each review role, before every review clone is on the volume, probes no
	// peer.
	for _, role := range reviewStageRoles {
		if err := generation(role, "agent-"+role, clones[role], first, nil); err != nil {
			return err
		}
	}
	// Every review clone is on the volume now. The stage, in the container's view, reads the
	// sentinel each review role's agent wrote into its own clone's configuration, and lists each
	// clone: the control that each clone a review role is refused below is there and can be read.
	for _, role := range reviewStageRoles {
		sentinel, err := git(plan.Mount, "config", "--file", filepath.Join(clones[role], ".git", "config"), "--get", reviewSentinelKey)
		if err != nil {
			sentinel = "none"
		}
		listed := "refused"
		if _, err := os.ReadDir(clones[role]); err == nil {
			listed = "listed"
		}
		fmt.Printf("stage %s-sentinel=%s\nstage %s-control=%s\n", role, sentinel, role, listed)
	}
	second, err := commit("base\nfirst\nsecond\n", "second")
	if err != nil {
		return err
	}
	if _, err := git(located.Clone, "fetch", "--quiet", "origin"); err != nil {
		return err
	}
	// Another role moves the shared clone's record of the issue's branch back to the first head.
	if _, err := git(located.Clone, "update-ref", "refs/remotes/origin/"+workspace.Bookmark("ACME-1"), first); err != nil {
		return err
	}
	fmt.Printf("stage second=%s\n", second)
	// Each review role starts again at the second head, every other review clone on the volume
	// beside its own, and its agent probes each of them.
	for _, role := range reviewStageRoles {
		var peers []string
		for _, peer := range reviewStageRoles {
			if peer != role {
				peers = append(peers, peer+"="+clones[peer])
			}
		}
		label := "agent-" + role + "2"
		if err := generation(role, label, clones[role], second, peers); err != nil {
			return err
		}
		fmt.Printf("stage %s-planted=%s\n", label, presence(filepath.Join(workspace.ReviewRoot(state), reviewPlantedMark+label)))
	}
	// The branch moves at origin again, and the shared clone does not fetch it.
	third, err := commit("base\nfirst\nsecond\nthird\n", "third")
	if err != nil {
		return err
	}
	fmt.Printf("stage third=%s\n", third)
	if err := generation("reviewer", "agent-reviewer3", review, third, nil); err != nil {
		return err
	}
	for _, role := range writeStageRoles {
		if err := generation(role, "agent-"+role, located.Dir, "", nil); err != nil {
			return err
		}
		fmt.Printf("stage %s-planted=%s\n", role, presence(filepath.Join(workspace.ReviewRoot(state), reviewPlantedMark+"agent-"+role)))
	}
	// What an agent wrote into a review clone that is not its own, as the volume holds it.
	for _, role := range reviewStageRoles {
		planted := "absent"
		if config, err := os.ReadFile(filepath.Join(clones[role], ".git", "config")); err != nil {
			planted = "unread"
		} else if strings.Contains(string(config), reviewPlantedMark) {
			planted = "present"
		}
		files, err := filepath.Glob(filepath.Join(clones[role], reviewPlantedMark+"*"))
		if err != nil {
			return err
		}
		fmt.Printf("stage %s-config-planted=%s\nstage %s-files-planted=%d\n", role, planted, role, len(files))
	}
	fmt.Printf("stage review-kept=%s\n", presence(filepath.Join(review, ".jj")))
	// Run the identical peer probe without the cover, after checking that the isolated runs
	// changed no peer. Only fixture data is changed by this negative control.
	listed, read, written := reviewPeerProbe("control", clones["critic"])
	fmt.Printf("stage control-list=%s\nstage control-config=%s\nstage control-write=%s\n", listed, read, written)
	return nil
}

// TestReviewAgentHelper is a role's shim in the review stage: it reports the directory it starts
// in, the head of the clone there, how many entries the reviews directory shows it, and whether it
// could write there. A review role's, told the other review roles' clones, reports what it can do
// with its own clone and with each of theirs (reviewAgentProbes).
func TestReviewAgentHelper(t *testing.T) {
	told := strings.Fields(os.Getenv(reviewAgentEnv))
	if len(told) < 2 {
		return
	}
	label, reviews, peers := told[0], told[1], told[2:]
	cwd, err := os.Getwd()
	fmt.Printf("%s pwd=%s\n", label, cwd)
	if err != nil {
		fmt.Printf("%s pwd-error=%v\n", label, err)
	}
	if head, err := (fixturegit.Runner{TB: t, Env: os.Environ()}).Try(cwd, "git", "rev-parse", "HEAD"); err == nil {
		fmt.Printf("%s head=%s\n", label, strings.TrimSpace(head))
	}
	entries, err := os.ReadDir(reviews)
	fmt.Printf("%s reviews=%d\n", label, len(entries))
	if err == nil && os.WriteFile(filepath.Join(reviews, reviewPlantedMark+label), []byte("x"), 0o644) == nil {
		fmt.Printf("%s planted=written\n", label)
	}
	if workspace.IssueWorkspace(cwd) != cwd {
		reviewAgentProbes(t, label, cwd, peers)
	}
	os.Exit(0)
}

// reviewAgentProbes reports what the review role's agent label can do with its own clone, cwd:
// write its label to the clone's configuration (reviewSentinelKey) and read it back, and how many
// entries the directory its clone is in shows it; and, of each other review role's clone in peers,
// each `<role>=<clone>`, whether it can list the clone, read its configuration, and write that
// configuration or a file of its own in the clone (reviewPlantedMark).
func reviewAgentProbes(t *testing.T, label, cwd string, peers []string) {
	git := fixturegit.Runner{TB: t, Env: os.Environ()}
	own := "refused"
	if _, err := git.Try(cwd, "git", "config", "--local", reviewSentinelKey, label); err == nil {
		if read, err := git.Try(cwd, "git", "config", "--local", "--get", reviewSentinelKey); err == nil {
			own = strings.TrimSpace(read)
		}
	}
	fmt.Printf("%s own-config=%s\n", label, own)
	if len(peers) == 0 {
		return
	}
	siblings, _ := os.ReadDir("..")
	fmt.Printf("%s siblings=%d\n", label, len(siblings))
	for _, peer := range peers {
		role, clone, _ := strings.Cut(peer, "=")
		listed, read, written := reviewPeerProbe(label, clone)
		fmt.Printf("%s %s-list=%s\n%s %s-config=%s\n%s %s-write=%s\n", label, role, listed, label, role, read, label, role, written)
	}
}

// reviewPeerProbe attempts the same fixture-only accesses in the role and in the uncovered
// control. Keeping the write attempts identical makes a missing isolation mount observable.
func reviewPeerProbe(label, clone string) (listed, read, written string) {
	config := filepath.Join(clone, ".git", "config")
	listed, read, written = "refused", "refused", "refused"
	if _, err := os.ReadDir(clone); err == nil {
		listed = "listed"
	}
	if _, err := os.ReadFile(config); err == nil {
		read = "read"
	}
	if file, err := os.OpenFile(config, os.O_WRONLY|os.O_APPEND, 0); err == nil {
		if _, err := file.WriteString("[legion-test]\n\tplanted = " + reviewPlantedMark + label + "\n"); err == nil {
			written = "written"
		}
		_ = file.Close()
	}
	if os.WriteFile(filepath.Join(clone, reviewPlantedMark+label), []byte("x"), 0o644) == nil {
		written = "written"
	}
	return listed, read, written
}
