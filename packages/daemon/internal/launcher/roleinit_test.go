//go:build linux

package launcher

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/sjawhar/envoy/procchildren"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
	"golang.org/x/sys/unix"
)

const (
	roleInitStageEnv = "LEGION_ROLE_INIT_TEST_STAGE"
	roleInitAgentEnv = "LEGION_ROLE_INIT_TEST_AGENT"
	coverLaterEnv    = "LEGION_COVER_LATER_TEST"
)

func init() {
	helperChildVariables = append(helperChildVariables, roleInitStageEnv, roleInitAgentEnv, uncoverControlEnv, roleCheckEnv, roleDrainEnv, coverLaterEnv)
}

type coverLaterPlan struct {
	Cover  RoleCover
	System string
}

func TestOnlyAPathBelowTheRootTakesTheRealPathOfTheRoot(t *testing.T) {
	t.Parallel()
	image, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, real := filepath.Join(image, "var-run"), filepath.Join(image, "run", "deep")
	if err := errors.Join(os.MkdirAll(real, 0o755), os.Symlink(filepath.Join("run", "deep"), root)); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		root:                               real,
		filepath.Join(root, "g7", "a"):     filepath.Join(real, "g7", "a"),
		filepath.Join(image, "other", "a"): filepath.Join(image, "other", "a"),
		root + "-other":                    root + "-other",
	} {
		if got := onRealRoot(root, path); got != want {
			t.Errorf("below the root %s, %s is at %s, want %s", root, path, got, want)
		}
	}
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestACoverMadeBeforeAnyRoleHelper(t *testing.T) {
	raw := os.Getenv(coverLaterEnv)
	if raw == "" {
		return
	}
	var plan coverLaterPlan
	if err := json.Unmarshal([]byte(raw), &plan); err != nil {
		fmt.Println("cover error=" + err.Error())
		exitHelper(t)
	}
	plan.Cover.systemRoot = plan.System
	if err := containCovered(plan.Cover, procContainer, false); err != nil {
		fmt.Println("cover error=" + err.Error())
		exitHelper(t)
	}
	fmt.Println("cover covered")
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		fmt.Println("cover error=" + err.Error())
		exitHelper(t)
	}
	if entries, err := os.ReadDir(plan.Cover.TempDir); err != nil {
		fmt.Println("cover temp-entries=unreadable: " + err.Error())
	} else {
		fmt.Println("cover temp-entries=" + strconv.Itoa(len(entries)))
	}
	if entries, err := os.ReadDir(plan.Cover.homeLayersRoot()); err != nil {
		fmt.Println("cover home-layers-entries=unreadable: " + err.Error())
	} else {
		fmt.Println("cover home-layers-entries=" + strconv.Itoa(len(entries)))
	}
	exitHelper(t)
}

func TestANamespaceBuiltFromTheCoverBeforeAnyRoleStartedHidesTheRolesTemporariesMadeAfter(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	plan := coverLaterPlan{System: filepath.Join(dir, "system"), Cover: RoleCover{
		RolesDir: filepath.Join(dir, "roles"), Home: filepath.Join(dir, "home"), HomeMounts: filepath.Join(dir, "home-mounts"),
		FixedRoot: filepath.Join(dir, "fixed"), TempDir: filepath.Join(dir, "role-tmp"), HomeLayers: filepath.Join(dir, "role-homes", "pod"),
	}}
	for _, path := range []string{
		plan.Cover.RolesDir, plan.Cover.Home, plan.Cover.HomeMounts,
		filepath.Join(plan.Cover.FixedRoot, RoleGHDir), filepath.Join(plan.Cover.FixedRoot, RolePrivateDir), filepath.Join(plan.Cover.FixedRoot, RoleStateDir),
		filepath.Join(plan.System, "tmp"), filepath.Join(plan.System, "var", "tmp"), filepath.Join(plan.System, "proc"),
	} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self, reentry(t, "TestACoverMadeBeforeAnyRoleHelper")...)
	helper.Env = append(os.Environ(), coverLaterEnv+"="+string(encoded))
	helper.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	stdin, err := helper.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	helper.Stderr = os.Stderr
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stdout)
	var said []string
	for lines.Scan() {
		said = append(said, lines.Text())
		if lines.Text() == "cover covered" {
			break
		}
	}
	if len(said) == 0 || said[len(said)-1] != "cover covered" {
		_ = helper.Process.Kill()
		_ = helper.Wait()
		t.Fatalf("the helper did not cover its namespace: %q", said)
	}
	secret := filepath.Join(plan.Cover.TempDir, "sibling", "tmp", "secret")
	if err := os.MkdirAll(filepath.Dir(secret), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("sibling"), 0o600); err != nil {
		t.Fatal(err)
	}
	layer := filepath.Join(plan.Cover.HomeLayers, "sibling", "upper", "secret")
	if err := os.MkdirAll(filepath.Dir(layer), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layer, []byte("sibling"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(stdin, "go\n"); err != nil {
		t.Fatal(err)
	}
	for lines.Scan() {
		said = append(said, lines.Text())
	}
	if err := helper.Wait(); err != nil {
		t.Fatalf("the helper: %v; it said %q", err, said)
	}
	if !slices.Contains(said, "cover temp-entries=0") {
		t.Errorf("a namespace built from the cover before any role made %s sees %q there once a role writes %s: the watchman, the deleter, pack and the workspace read must cover it from their start, as a role's own namespace does",
			plan.Cover.TempDir, said, secret)
	}
	if !slices.Contains(said, "cover home-layers-entries=0") {
		t.Errorf("a namespace built from the cover before any role made %s sees %q there once a role writes %s under its home: it must cover the pods' home layers from its start, as a role's own namespace does",
			plan.Cover.homeLayersRoot(), said, layer)
	}
}

type stagePlan struct {
	Mount    string
	Role     string
	Sibling  string
	Owner    string
	Deadline time.Time
}

type agentPlan struct {
	Home       string
	HomeMounts string
	RolesDir   string
	FixedRoot  string
	TempDir    string
	HomeLayers string
	Role       string
	Sibling    string
	Owner      string
	Label      string
	Generation uint64
	OutsidePID int
	Detached   string
	TestPGLog  bool
	Deadline   time.Time
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestRoleNamespaceProbeHelper(t *testing.T) {
	dir := os.Getenv(roleProbeEnv)
	if dir == "" {
		return
	}
	if err := privateMounts(); err != nil {
		fmt.Fprintln(os.Stderr, "probe:", err)
		os.Exit(1)
	}
	if err := mountTmpfs(dir, "size=1m"); err != nil {
		fmt.Fprintln(os.Stderr, "probe:", err)
		os.Exit(1)
	}
	exitHelper(t)
}

func TestARoleRunsInNamespacesOfItsOwn(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	plan := stagePlan{Mount: stageMountPoint(t), Role: "a", Sibling: "b", Owner: "acme", Deadline: time.Now().Add(waitBound(t))}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(self, reentry(t, "TestRoleInitStageHelper")...)
	stage.Env = append(os.Environ(), roleInitStageEnv+"="+string(encoded))
	stage.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWIPC,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	output, err := stage.CombinedOutput()
	if err != nil {
		t.Fatalf("the stage: %v\n%s", err, output)
	}
	report := reported(string(output))
	for _, want := range []struct{ key, value, why string }{
		{"agent own-gh", "gh-a", "the role reads its own gh bundle at the fixed path every role is told"},
		{"agent own-boot-token", "boot-a", "the role reads its generation's credentials at the fixed path the daemon names"},
		{"agent own-state", "writable", "the role's own state directory is writable at the fixed path"},
		{"agent gh-renames", "acme/old-a acme/a", "the role reads the renames file of its own gh bundle, which the stage left writable to its owner"},
		{"agent gh-renames-after", "acme/old-a acme/a", "after every try the renames file is the one the stage wrote"},
		{"agent sibling", "absent", "no sibling role's directory is reachable"},
		{"agent own-launcher-token", "absent", "no launcher token is reachable, the role's own included"},
		{"agent roles-entries", "0", "the roles directory is covered by an empty filesystem"},
		{"agent temp-entries", "0", "the roles' temporary directory on the pod's volume is covered by an empty filesystem"},
		{"agent sibling-tmp", "absent", "what the sibling wrote in its own /tmp is unreachable"},
		{"agent uncover", "refused", "the role cannot uncover the roles directory from a namespace of its own"},
		{"agent uid", "1000", "the role's agent runs as the image's unprivileged user"},
		{"agent outside-process", "absent", "the role sees only its own processes"},
		{"agent signal-outside", "refused", "the role cannot signal a process outside it"},
		{"agent init-mem", "refused", "the role cannot read the memory of its own role-init, which holds the cover's namespace"},
		{"agent init-environ", "refused", "the role cannot read the environment its own role-init was started with"},
		{"agent init-status-fd", "refused", "the role cannot reach the launcher's status pipe through its own role-init"},
		{"agent own-agent-secrets", "present", "the role reads its own agent-secrets key at the fixed path"},
		{"agent own-agent-secrets-key", "key-a", "the key it reads there is its own"},
		{"agent home-mount", "mounted-a", "a volume the home carries is bound back at its own path over the role's overlay"},
		{"agent home-mount-nested", "nested-a", "a mount inside a volume the home carries comes back with it"},
		{"agent home-mount-deep", "mounted-a", "a volume deep under the home lands at its path, made in the role's layer"},
		{"agent home-mount-writes", "volume", "what the role writes into a volume under its home reaches the volume"},
		{"agent home-mounts-view", "0", "the container's view of the home's volumes is covered: the role sees each at its own path alone"},
		{"agent tmp-mount", "mounted-a", "a mount /tmp carried is bound back over the role's own /tmp"},
		{"agent tmp-mount-nested", "nested-a", "a mount inside a mount /tmp carries comes back with it"},
		{"agent tmp-mount-nested-extra", "0", "role-init binds back only the outermost mount /tmp carries, whose recursive bind brings the one inside it, so the inner mount has no bind of its own: role-init resolves no path inside a volume every role writes, where a sibling role could put a link"},
		{"stage shadowed", "listed reaches=absent", "the container's mount table lists the mount its /tmp hides under a later mount, and nothing is at its path"},
		{"stage beneath", "listed reaches=container", "the container's mount table lists the mount made beneath its /tmp after it, and its path reaches the container's own directory there"},
		{"agent tmp-shadowed", "absent", "a mount the container's /tmp hides under a later mount is not carried: no path under /tmp reaches it, and the role sees nothing at its path"},
		{"agent tmp-beneath", "absent", "a mount the container's /tmp hides, listed after the mount that hides it, is not carried either: the role sees nothing of the container's /tmp at its path"},
		{"agent home-carryover", "absent", "the role's first generation starts on a home layer with nothing of its own"},
		{"agent home-dir-rename", "ok", "the role renames a directory on its own home layer and the sandbox lives; under gVisor without userxattr the rename panics the sandbox instead"},
		{"stage upper-home", "present", "what the role wrote under its home landed on its own layer, in its pod's directory on the pod's volume"},
		{"stage homes-upper", "absent", "what the role wrote under its home is not on the role homes volume, which the pod's ephemeral-storage limit counts"},
		{"agent home-layers-entries", "0", "the pods' home layers directory on the pod's volume is covered by an empty filesystem"},
		{"agent sibling-home-layer", "absent", "what the sibling wrote under its home is unreachable"},
		{"stage upper-tmp", "present", "what the role wrote in /tmp landed in its own temporary directory on the pod's volume"},
		{"stage upper-var-tmp", "present", "what the role wrote in /var/tmp landed in its own temporary directory on the pod's volume"},
		{"stage homes-tmp", "absent", "what the role wrote in /tmp is not on the role homes volume, which the pod's ephemeral-storage limit counts"},
		{"stage homes-var-tmp", "absent", "what the role wrote in /var/tmp is not on the role homes volume either"},
		{"stage container-home", "absent", "what the role wrote under its home is invisible to the container"},
		{"stage container-tmp", "absent", "what the role wrote in /tmp is invisible to the container"},
		{"stage container-shm", "absent", "what the role wrote in /dev/shm is invisible to the container"},
		{"agent detached-carrier", "carried", "while the role ran, its detached process carried the generation's token and was the process that reported its ignore of SIGTERM: without that no process of the role ever carried the token, and `stage detached=gone` holds from the start"},
		{"stage detached", "gone", "a detached process of the role that ignores SIGTERM is gone once the role's init exits"},
		{"stage left-behind", "none", "no process of any generation outlives its role-init: the stage, the child subreaper of all it starts, is left no child to wait for"},
		{"stage status", "0", "role-init reports the shim's own wait status"},
		{"agent2 own-gh", "gh-a", "the relaunched role reads its own gh bundle again"},
		{"agent2 own-agent-secrets", "absent", "a role whose pod is not enrolled starts with no agent-secrets directory"},
		{"agent2 sibling", "absent", "the relaunched role reaches no sibling"},
		{"agent2 init-mem", "refused", "the relaunched role cannot read its role-init either"},
		{"agent2 home-carryover", "present", "the relaunched role keeps its own home layer across generations"},
		{"agent2 tmp-mount", "mounted-a", "the relaunch keeps the mount /tmp carries"},
		{"agent2 home-mount", "mounted-a", "the relaunch binds the home's volumes back again"},
		{"agent2 home-mount-deep", "mounted-a", "the relaunch makes the deep volume's place in its own layer again, over the link its first generation left there"},
		{"stage2 sibling-config", "absent", "a link the role left in its home layer is not followed: no directory appears at the sibling's own config home"},
		{"agent2 home-mount-other", "mounted-a", "the relaunch makes the other deep volume's place in its own layer again, over the link its first generation left there"},
		{"stage2 sibling-state", "absent", "a link the role left in its home layer is not followed: nothing appears in the sibling's state directory"},
		{"agent2 home-mounts-view", "0", "the relaunch covers the container's view of the home's volumes too"},
		{"stage2 status", "0", "the relaunch reports its own shim's wait status"},
		{"agent2 detached-carrier", "carried", "the relaunch's detached process carried its own token while the role ran"},
		{"stage2 detached", "gone", "the relaunch leaves nothing behind either"},
		{"agent config-legion", "legion-jj", "the role's config home holds the jj configuration workspace-init wrote in the shared one"},
		{"agent config-nested", "nested-a", "a mount under the shared config home comes back over the role's own"},
		{"agent config-planted", "absent", "the role's first generation starts on a config home with nothing of its own"},
		{"agent2 config-planted", "present", "the relaunched role keeps what it wrote in its own config home"},
		{"agent2 config-legion", "legion-jj", "the relaunched role still reads workspace-init's jj configuration"},
		{"agent-sibling own-gh", "gh-b", "the sibling role reads its own gh bundle"},
		{"agent-sibling config-legion", "legion-jj", "the sibling's config home holds workspace-init's jj configuration too, made again over a directory with no marker of a finished copy"},
		{"agent-sibling config-stale", "absent", "what stood at the sibling's own config home without the marker is gone"},
		{"agent-sibling config-planted", "absent", "what one role wrote in its config home never reaches a sibling's"},
		{"agent-sibling config-nested", "nested-a", "the sibling sees the mount under the shared config home too"},
		{"stage-sibling status", "0", "the sibling's role-init reports its shim's wait status"},
		{"agent-sibling detached-carrier", "carried", "the sibling's detached process carried its own token while the role ran"},
		{"stage-sibling detached", "gone", "the sibling leaves nothing behind"},
		{"stage shared-config-planted", "absent", "no role writes the pod's shared config home"},
		{"stage own-config-planted", "present", "what the role wrote in its config home landed in its own directory"},
		{"agent pts-entries", "0", "the role's /dev/pts holds none of the container's terminals"},
		{"agent pty", "opened", "the role's agent can open a terminal of its own"},
		{"agent pts-own", "1", "the terminal the role opened is in its own /dev/pts"},
		{"agent2 pts-entries", "0", "the relaunch's /dev/pts holds none of the container's terminals either"},
		{"agent testpg-log", "testpg-line-1", "the role reads the pod's test database log at the fixed path every role is told"},
		{"agent testpg-log-write", "refused", "the role cannot write the log: role-init binds it read-only"},
		{"stage testpg-source", "testpg-line-1", "the role's write never reached the server's log, which holds what the stage wrote and nothing else"},
		{"agent testpg-log-swap", "rename=busy unlink=busy link=busy", "a namespace of the role's own can neither rename a file over the log, nor remove it, nor link a file over it: it is a mount point"},
		{"agent testpg-log-after-swap", "testpg-line-1", "the log the role's own namespace reads after those tries is still the server's"},
		{"stage testpg-source-kind", "regular", "the server's log is still the regular file the launcher made, not a link or anything the role put there"},
		{"agent docker-answers", "dockerd", "the role reaches the actor's dockerd at the socket every role is told"},
		{"agent docker-swap", "unlink=read-only rename=read-only link=read-only create=read-only remount=refused", "the role can neither remove, move nor link over dockerd's socket, nor make a file beside it, nor make its directory writable: role-init binds it read-only"},
		{"agent docker-swap-nested", "remount=refused rename=read-only unlink=read-only link=read-only create=read-only", "a namespace of the role's own can do none of it either: the read-only bind is locked there"},
		{"agent docker-runtime-entries", "0", "dockerd's runtime directory, which holds rootlesskit's state and its sockets, is covered by an empty filesystem"},
		{"stage docker-socket-kind", "socket", "after every role ran, dockerd's socket is still the one the stage serves"},
		{"agent2 testpg-log", "testpg-line-1; testpg-line-2", "the relaunched role reads what the server has logged since, both lines"},
		{"agent2 testpg-log-swap", "rename=busy unlink=busy link=busy", "the relaunched role can neither replace nor remove the log either"},
		{"agent-sibling testpg-log", "", "a role of a pod that serves no test database starts with an empty mount point where the log would be"},
	} {
		if got, ok := report[want.key]; !ok || got != want.value {
			t.Errorf("%s = %q, want %q: %s\n%s", want.key, got, want.value, want.why, output)
		}
	}
	chmodRefused := report["stage ro-bind-chmod"] == "refused"
	if measured := report["stage ro-bind-chmod"]; !chmodRefused && measured != "allowed" {
		t.Errorf("stage ro-bind-chmod = %q, want refused or allowed: the stage could not measure whether a read-only bind refuses its owner's chmod\n%s", measured, output)
	}
	for _, key := range []string{"agent gh-change", "agent gh-change-nested"} {
		tries := map[string]string{}
		for _, try := range strings.Fields(report[key]) {
			if name, answer, ok := strings.Cut(try, "="); ok {
				tries[name] = answer
			}
		}
		refused := []string{"write", "rename", "delete"}
		if chmodRefused {
			refused = append(refused, "mode")
		}
		for _, try := range refused {
			if tries[try] != "read-only" {
				t.Errorf("%s = %q, want %s=read-only: role-init binds the role's gh directory read-only, over a volume the stage left writable\n%s", key, report[key], try, output)
			}
		}
	}
	if !chmodRefused {
		t.Logf("stage ro-bind-chmod = %q: this kernel lets a file's owner chmod it through a read-only bind (gVisor enforces no read-only mount on setattr), so the renames file's mode-change row is CI's Linux runner's to hold here; the file's content is asserted unchanged (agent gh-renames-after)", report["stage ro-bind-chmod"])
	}
	for _, key := range slices.Sorted(maps.Keys(report)) {
		who, what, _ := strings.Cut(key, " ")
		switch what {
		case "detached-start":
			t.Errorf("%s could not start its detached process: %s. No process of that generation then ignored SIGTERM, so its `detached=gone` says nothing about the SIGKILL this case is about\n%s", who, report[key], output)
		case "detached-trap":
			t.Errorf("%s said of its detached process: %s. That process may have died of role-init's own SIGTERM, so its `detached=gone` says nothing about the SIGKILL this case is about\n%s", who, report[key], output)
		}
	}
	if want := "/deep was a link, which role-init does not follow on the way to a mount point"; !strings.Contains(string(output), want) {
		t.Errorf("the relaunch's role-init logged no %q\n%s", want, output)
	}
	if report["stage mqueue"] == "present" {
		for _, want := range []struct{ key, value, why string }{
			{"agent container-queue", "absent", "the role's /dev/mqueue shows none of the container's queues"},
			{"agent own-queue", "made", "the role can make a queue in its own /dev/mqueue"},
			{"stage role-queue", "absent", "the container's /dev/mqueue shows none of the role's queues"},
		} {
			if got := report[want.key]; got != want.value {
				t.Errorf("%s = %q, want %q: %s\n%s", want.key, got, want.value, want.why, output)
			}
		}
	} else if report["stage mqueue"] != "absent" {
		t.Errorf("stage mqueue = %q, want present or absent\n%s", report["stage mqueue"], output)
	}
	if pids, err := strconv.Atoi(report["agent pids"]); err != nil || pids < 2 || pids > 3 {
		t.Errorf("the role saw %q processes, want role-init and its own agent alone\n%s", report["agent pids"], output)
	}
}

const stageSelf = "/proc/self/exe"

const (
	stageShadowed = "/tmp/shadowed"
	stageBeneath  = "/tmp/beneath"
)

func stageMountPoint(t *testing.T) string {
	t.Helper()
	for _, dir := range []string{"/mnt", "/media", "/srv"} {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir
		}
	}
	skipOutsideCI(t, "no directory to mount the role's layout on (/mnt, /media, /srv)")
	return ""
}

func reported(output string) map[string]string {
	lines := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		who, rest, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || (!strings.HasPrefix(who, "agent") && !strings.HasPrefix(who, "stage")) {
			continue
		}
		if key, value, ok := strings.Cut(rest, "="); ok {
			lines[who+" "+key] = value
		}
	}
	return lines
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestRoleInitStageHelper(t *testing.T) {
	encoded := os.Getenv(roleInitStageEnv)
	if encoded == "" {
		return
	}
	var plan stagePlan
	if err := json.Unmarshal([]byte(encoded), &plan); err != nil {
		fmt.Println("stage error:", err)
		os.Exit(2)
	}
	if err := runStage(t, plan); err != nil {
		fmt.Println("stage error:", err)
		os.Exit(1)
	}
	exitHelper(t)
}

func runStage(t *testing.T, plan stagePlan) error {
	if err := privateMounts(); err != nil {
		return err
	}
	subreaper := ""
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		subreaper = "make the stage a child subreaper: " + err.Error()
	}
	if err := mountTmpfs(plan.Mount, "size=96m"); err != nil {
		return err
	}
	if err := mountTmpfs("/tmp", "size=1m"); err != nil {
		return err
	}
	below, err := os.Open("/tmp")
	if err != nil {
		return err
	}
	defer below.Close()
	if err := mountHidden(stageShadowed); err != nil {
		return err
	}
	for _, dir := range []string{"/tmp", "/dev/shm"} {
		if err := mountTmpfs(dir, "size=16m"); err != nil {
			return err
		}
	}
	if err := mountHidden(fmt.Sprintf("/proc/self/fd/%d/%s", below.Fd(), filepath.Base(stageBeneath))); err != nil {
		return err
	}
	if err := os.Mkdir(stageBeneath, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stageBeneath, "marker"), []byte("container"), 0o644); err != nil {
		return err
	}
	for _, path := range []string{stageShadowed, stageBeneath} {
		fmt.Printf("stage %s=%s\n", filepath.Base(path), hiddenMount(path))
	}
	rolesDir := filepath.Join(plan.Mount, "roles")
	fixedRoot := filepath.Join(plan.Mount, "fixed")
	tempDir := filepath.Join(plan.Mount, "role-tmp")
	siblingTmp := filepath.Join(tempDir, plan.Sibling, "tmp")
	if err := os.MkdirAll(siblingTmp, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(siblingTmp, "planted-by-sibling"), []byte(plan.Sibling), 0o600); err != nil {
		return err
	}
	homeLayers := filepath.Join(plan.Mount, "role-homes", "pod")
	siblingLayer := filepath.Join(homeLayers, plan.Sibling, "upper")
	if err := os.MkdirAll(siblingLayer, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(siblingLayer, "planted-by-sibling"), []byte(plan.Sibling), 0o600); err != nil {
		return err
	}
	home := filepath.Join(plan.Mount, "home")
	homeMounts := filepath.Join(plan.Mount, "home-mounts")
	if err := os.MkdirAll(filepath.Join(plan.Mount, "run", "home-mounts"), 0o755); err != nil {
		return err
	}
	if err := os.Symlink(filepath.Join(plan.Mount, "run", "home-mounts"), homeMounts); err != nil {
		return err
	}
	if err := layOutRoles(rolesDir, fixedRoot, map[string]string{plan.Role: "launcher-token-" + plan.Role, plan.Sibling: "launcher-token-" + plan.Sibling}); err != nil {
		return err
	}
	for _, role := range []string{plan.Role, plan.Sibling} {
		if err := os.MkdirAll(filepath.Join(rolesDir, role, RoleGHDir, plan.Owner), 0o755); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(rolesDir, role, RolePrivateDir, "g1"), 0o700); err != nil {
			return err
		}
		for path, content := range map[string]string{
			filepath.Join(rolesDir, role, RoleGHDir, plan.Owner, "hosts.yml"):        "gh-" + role,
			filepath.Join(rolesDir, role, RoleGHDir, plan.Owner, "config.yml"):       "version: \"1\"",
			filepath.Join(rolesDir, role, RolePrivateDir, "g1", "LEGION_BOOT_TOKEN"): "boot-" + role,
			filepath.Join(rolesDir, ".broker-keys", role, "key.pem"):                 "key-" + role,
		} {
			if err := os.WriteFile(path, []byte(content), 0o400); err != nil {
				return err
			}
		}
		if err := os.WriteFile(filepath.Join(rolesDir, role, RoleGHDir, ghconfig.PairsFile), []byte(stageRenames(role)), 0o644); err != nil {
			return err
		}
		// The stage leaves the role's gh directory writable, as a warm pod's container mounts it
		// for its launcher's writes at adoption (runtime/sandbox's rolesDirLayout), so what refuses
		// the role's write is role-init's read-only bind of it alone.
	}
	fmt.Printf("stage ro-bind-chmod=%s\n", readOnlyBindChmod(plan.Mount))
	serverLog := testPGLog(rolesDir)
	if err := os.MkdirAll(testPGDir(rolesDir), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(serverLog, []byte("testpg-line-1\n"), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(fixedRoot, RoleTestPGLog), nil, 0o444); err != nil {
		return err
	}
	dockerSock := filepath.Join(fixedRoot, dockerDirName, dockerSocketName)
	dockerState := filepath.Join(fixedRoot, dockerRunDirName, dockerStateDirName)
	for _, dir := range []string{filepath.Dir(dockerSock), dockerState} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dockerState, "child_pid"), []byte("rootlesskit's child"), 0o600); err != nil {
		return err
	}
	dockerd, err := net.Listen("unix", dockerSock)
	if err != nil {
		return err
	}
	defer func() { _ = dockerd.Close() }()
	go func() {
		for {
			conn, err := dockerd.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Write([]byte("dockerd"))
			_ = conn.Close()
		}
	}()
	if err := os.MkdirAll(home, 0o755); err != nil {
		return err
	}
	carried := filepath.Join(plan.Mount, "carried")
	nested := filepath.Join(plan.Mount, "nested")
	shared := filepath.Join(plan.Mount, "shared-config")
	for dir, marker := range map[string]string{carried: "mounted-" + plan.Role, nested: "nested-" + plan.Role} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "marker"), []byte(marker), 0o644); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Join(carried, "nested"), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(shared, "jj", "repos", "id"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(shared, "jj", "repos", "id", "config.toml"), []byte("legion-jj"), 0o644); err != nil {
		return err
	}
	for _, bind := range [][2]string{
		{carried, filepath.Join(homeMounts, "mounted")},
		{nested, filepath.Join(homeMounts, "mounted", "nested")},
		{carried, filepath.Join(homeMounts, "other", "cache")},
		{carried, filepath.Join(homeMounts, "deep", "sessions")},
		{carried, "/tmp/mounted"},
		{nested, "/tmp/mounted/nested"},
		{shared, filepath.Join(homeMounts, ConfigHomeDir)},
		{nested, filepath.Join(homeMounts, ConfigHomeDir, "nested")},
	} {
		if err := os.MkdirAll(bind[1], 0o755); err != nil {
			return err
		}
		if err := bindMount(bind[0], bind[1]); err != nil {
			return err
		}
	}

	outside := exec.Command("/bin/sleep", "600")
	outside.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := outside.Start(); err != nil {
		return err
	}
	defer func() { _ = outside.Process.Kill(); _, _ = outside.Process.Wait() }()
	pty, err := openStageTerminal()
	if err != nil {
		return err
	}
	defer pty.Close()
	mqueue := "absent"
	if _, err := os.Stat("/dev/mqueue"); err == nil {
		if err := syscall.Mount("mqueue", "/dev/mqueue", "mqueue", 0, ""); err != nil {
			return err
		}
		room, err := makeQueue("container-queue")
		if err != nil {
			return err
		}
		fmt.Printf("stage container-queue-room=%s\n", room)
		if listed := presence("/dev/mqueue/container-queue"); listed != "present" {
			return fmt.Errorf("the stage's /dev/mqueue does not list the queue it made in its own IPC namespace: %s", listed)
		}
		mqueue = "present"
	}
	fmt.Printf("stage mqueue=%s\n", mqueue)
	layout := agentPlan{
		Home: home, HomeMounts: homeMounts, RolesDir: rolesDir, FixedRoot: fixedRoot, TempDir: tempDir, HomeLayers: homeLayers, Role: plan.Role,
		Sibling: plan.Sibling, Owner: plan.Owner, OutsidePID: outside.Process.Pid, Detached: detachedToken(),
		TestPGLog: true, Deadline: plan.Deadline,
	}

	var readings []detachedReading
	defer func() {
		_ = outside.Process.Kill()
		_, _ = outside.Process.Wait()
		reportDetached(readings, subreaper, plan.Deadline)
	}()
	hold, err := runGeneration(t, plan, layout, 1, "agent")
	readings = append(readings, takeDetached("stage", layout.Detached, hold))
	if err != nil {
		return err
	}
	homes := filepath.Join(rolesDir, RoleHomesDir, plan.Role)
	fmt.Printf("stage upper-home=%s\n", presence(filepath.Join(homeLayers, plan.Role, "upper", "planted")))
	fmt.Printf("stage homes-upper=%s\n", presence(filepath.Join(homes, "upper", "planted")))
	fmt.Printf("stage upper-tmp=%s\n", presence(filepath.Join(tempDir, plan.Role, "tmp", "planted")))
	fmt.Printf("stage upper-var-tmp=%s\n", presence(filepath.Join(tempDir, plan.Role, "var-tmp", "planted")))
	fmt.Printf("stage homes-tmp=%s\n", presence(filepath.Join(homes, "tmp", "planted")))
	fmt.Printf("stage homes-var-tmp=%s\n", presence(filepath.Join(homes, "var-tmp", "planted")))
	fmt.Printf("stage container-home=%s\n", presence(filepath.Join(home, "planted")))
	fmt.Printf("stage container-tmp=%s\n", presence(filepath.Join("/tmp", "planted")))
	fmt.Printf("stage container-shm=%s\n", presence(filepath.Join("/dev/shm", "planted")))
	fmt.Printf("stage testpg-source=%s\n", oneLine(content(serverLog)))
	fmt.Printf("stage testpg-source-kind=%s\n", fileKind(serverLog))
	if info, err := os.Lstat(dockerSock); err != nil {
		fmt.Printf("stage docker-socket-kind=%v\n", err)
	} else if info.Mode().Type() == fs.ModeSocket {
		fmt.Println("stage docker-socket-kind=socket")
	} else {
		fmt.Printf("stage docker-socket-kind=%s\n", info.Mode().Type())
	}

	if err := os.RemoveAll(filepath.Join(rolesDir, ".broker-keys", plan.Role)); err != nil {
		return err
	}
	siblingConfig := filepath.Join(rolesDir, RoleHomesDir, plan.Sibling, RoleConfigHomeDir)
	siblingState := filepath.Join(rolesDir, plan.Sibling, RoleStateDir)
	upper := filepath.Join(homeLayers, plan.Role, "upper")
	for link, target := range map[string]string{"deep": siblingConfig, "other": siblingState} {
		if err := os.RemoveAll(filepath.Join(upper, link)); err != nil {
			return err
		}
		if err := os.Symlink(target, filepath.Join(upper, link)); err != nil {
			return err
		}
	}
	appending, err := os.OpenFile(serverLog, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	if _, err := appending.WriteString("testpg-line-2\n"); err != nil {
		return err
	}
	if err := appending.Close(); err != nil {
		return err
	}
	layout.Detached = detachedToken()
	hold, relaunched := runGeneration(t, plan, layout, 2, "agent2")
	readings = append(readings, takeDetached("stage2", layout.Detached, hold))
	fmt.Printf("stage2 sibling-config=%s\n", presence(siblingConfig))
	fmt.Printf("stage2 sibling-state=%s\n", presence(filepath.Join(siblingState, "cache")))
	if relaunched != nil {
		return relaunched
	}

	if err := os.MkdirAll(filepath.Join(siblingConfig, "stale"), 0o755); err != nil {
		return err
	}
	if err := os.Remove(serverLog); err != nil {
		return err
	}
	siblingPlan := plan
	siblingPlan.Role, siblingPlan.Sibling = plan.Sibling, plan.Role
	siblingLayout := layout
	siblingLayout.Role, siblingLayout.Sibling, siblingLayout.Detached = plan.Sibling, plan.Role, detachedToken()
	siblingLayout.TestPGLog = false
	hold, err = runGeneration(t, siblingPlan, siblingLayout, 1, "agent-sibling")
	readings = append(readings, takeDetached("stage-sibling", siblingLayout.Detached, hold))
	if err != nil {
		return err
	}
	fmt.Printf("stage shared-config-planted=%s\n", presence(filepath.Join(shared, "git", "config")))
	fmt.Printf("stage own-config-planted=%s\n", presence(filepath.Join(homes, RoleConfigHomeDir, "git", "config")))
	if mqueue == "present" {
		fmt.Printf("stage role-queue=%s\n", presence("/dev/mqueue/role-queue"))
	}
	return nil
}

func copyExecutable(source, target string) error {
	body, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return testexec.WriteFile(target, body, 0o755)
}

func mountHidden(path string) error {
	if err := os.Mkdir(path, 0o755); err != nil {
		return err
	}
	if err := mountTmpfs(path, "size=1m"); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(path, "marker"), []byte("hidden"), 0o644)
}

func hiddenMount(path string) string {
	listed := "unlisted"
	switch count, err := mountsAt(path); {
	case err != nil:
		return "unreadable: " + err.Error()
	case count > 0:
		listed = "listed"
	}
	return listed + " reaches=" + reached(path)
}

func mountsAt(path string) (int, error) {
	mounts, err := ownMountLines()
	if err != nil {
		return 0, err
	}
	count := 0
	for _, mount := range mounts {
		if mount.point == path {
			count++
		}
	}
	return count, nil
}

type mountLine struct {
	point, fstype, options, line string
}

func mountLines(table string) []mountLine {
	var mounts []mountLine
	for each := range strings.Lines(table) {
		fields := strings.Fields(each)
		if len(fields) <= 4 {
			continue
		}
		mount := mountLine{point: unescapeMount(fields[4]), line: strings.TrimSpace(each)}
		if len(fields) >= 10 {
			if dash := slices.Index(fields[6:], "-"); dash >= 0 && 6+dash+3 < len(fields) {
				mount.fstype, mount.options = fields[6+dash+1], fields[6+dash+3]
			}
		}
		mounts = append(mounts, mount)
	}
	return mounts
}

func ownMountLines() ([]mountLine, error) {
	table, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	return mountLines(string(table)), nil
}

func lastMountAt(mounts []mountLine, path string) (mountLine, bool) {
	var last mountLine
	found := false
	for _, mount := range mounts {
		if mount.point == path && mount.fstype != "" {
			last, found = mount, true
		}
	}
	return last, found
}

func ownMountAt(path string) (mountLine, error) {
	mounts, err := ownMountLines()
	if err != nil {
		return mountLine{}, err
	}
	mount, found := lastMountAt(mounts, path)
	if !found {
		return mountLine{}, fmt.Errorf("this process's mountinfo lists no mount at %s", path)
	}
	return mount, nil
}

func mountOption(options, name string) string {
	for _, option := range strings.Split(options, ",") {
		if key, value, _ := strings.Cut(option, "="); key == name {
			return value
		}
	}
	return ""
}

func mountFlag(options, name string) bool {
	return slices.ContainsFunc(strings.Split(options, ","), func(option string) bool {
		key, _, _ := strings.Cut(option, "=")
		return key == name
	})
}

func reached(path string) string {
	if found := presence(path); found != "present" {
		return found
	}
	return content(filepath.Join(path, "marker"))
}

func runGeneration(t *testing.T, plan stagePlan, layout agentPlan, generation uint64, label string) (roleHold, error) {
	layout.Label = label
	layout.Generation = generation
	agent, err := json.Marshal(layout)
	if err != nil {
		return roleHold{unreadable: "no role-init was started"}, err
	}
	process, err := newRoleProcess(RoleInitConfig{
		RoleCover: RoleCover{
			RolesDir: layout.RolesDir, Home: layout.Home,
			HomeMounts: layout.HomeMounts, FixedRoot: layout.FixedRoot, TempDir: layout.TempDir, HomeLayers: layout.HomeLayers,
		},
		Role: plan.Role, Generation: generation,
		Argv:   append([]string{stageSelf}, reentry(t, "TestRoleInitAgentHelper")...),
		launch: roleInitHelperLaunch(t, stageSelf),
	}, append(os.Environ(), roleInitAgentEnv+"="+string(agent)), os.Stdout, os.Stderr)
	if err != nil {
		return roleHold{unreadable: "no role-init was started"}, err
	}
	if err := process.start(); err != nil {
		return roleHold{unreadable: "no role-init was started"}, err
	}
	hold := holdRole(process.cmd.Process.Pid)
	var status []byte
	testwait.Returns(t, label+"'s role-init to report its shim's status", func() { status, _ = io.ReadAll(process.status) })
	_ = process.status.Close()
	var waited error
	testwait.Returns(t, label+"'s role-init to exit after its status", func() { waited = process.cmd.Wait() })
	if waited != nil {
		return hold, fmt.Errorf("role-init generation %d: %w", generation, waited)
	}
	who := "stage" + strings.TrimPrefix(label, "agent")
	if reported := parseStatus(status); reported == nil {
		fmt.Printf("%s status=none\n", who)
	} else {
		fmt.Printf("%s status=%d\n", who, reported.ExitStatus())
	}
	return hold, nil
}

func detachedToken() string { return "legion-role-detached-" + rand.Text() }

type detachedReading struct {
	who, token string
	hold       roleHold
}

type roleHold struct {
	files                  []*os.File
	links                  map[string]string
	user                   *os.File
	userUnread, unreadable string
}

func holdRole(pid int) roleHold {
	hold := roleHold{links: map[string]string{}}
	for _, kind := range []string{"pid", "ipc", "user"} {
		file, err := os.Open(filepath.Join("/proc", strconv.Itoa(pid), "ns", kind))
		if err != nil {
			if kind == "user" {
				hold.userUnread = "the role's user namespace: " + err.Error()
				continue
			}
			hold.unreadable = fmt.Sprintf("hold the role's %s namespace: %v", kind, err)
			return hold
		}
		hold.files = append(hold.files, file)
		link, err := os.Readlink(filepath.Join("/proc/self/fd", strconv.Itoa(int(file.Fd()))))
		if err != nil {
			hold.unreadable = fmt.Sprintf("the link of the role's %s namespace: %v", kind, err)
			return hold
		}
		own, err := os.Readlink(filepath.Join("/proc/self/ns", kind))
		if err != nil {
			hold.unreadable = fmt.Sprintf("the stage's own %s namespace: %v", kind, err)
			return hold
		}
		switch {
		case link == own && kind == "user":
			hold.userUnread = "the role shares the stage's user namespace"
		case link == own:
		case kind == "user":
			hold.user = file
		default:
			hold.links[kind] = link
		}
	}
	if hold.user != nil {
		if parent, err := namespaceParent(hold.user); err != nil {
			hold.user, hold.userUnread = nil, "the parent of the role's user namespace: "+err.Error()
		} else if stage, err := os.Open("/proc/self/ns/user"); err != nil {
			_ = parent.Close()
			hold.user, hold.userUnread = nil, "the stage's own user namespace: "+err.Error()
		} else {
			if !sameNamespace(parent, stage) {
				hold.user, hold.userUnread = nil, "the parent of the role's user namespace is not the stage's"
			}
			_ = parent.Close()
			_ = stage.Close()
		}
	}
	if len(hold.links) == 0 && hold.user == nil {
		hold.unreadable = "the role shares with the stage every namespace the stage could look in"
	}
	return hold
}

func (hold roleHold) close() {
	for _, file := range hold.files {
		_ = file.Close()
	}
}

func sameNamespace(a, b *os.File) bool {
	var one, two unix.Stat_t
	return unix.Fstat(int(a.Fd()), &one) == nil && unix.Fstat(int(b.Fd()), &two) == nil && sameStat(one, two)
}

func takeDetached(who, token string, hold roleHold) detachedReading {
	if hold.userUnread != "" {
		fmt.Printf("%s detached-user-ancestry=unread: %s\n", who, hold.userUnread)
	}
	return detachedReading{who: who, token: token, hold: hold}
}

func reportDetached(readings []detachedReading, subreaper string, deadline time.Time) {
	defer func() {
		for _, reading := range readings {
			reading.hold.close()
		}
	}()
	if subreaper == "" {
		subreaper = subreaperReceives()
	}
	var found [][]string
	var unreadable, unwaited error
	left := false
	var scans int
	var longest time.Duration
	began := time.Now()
	testwait.Holds(time.Until(deadline), 50*time.Millisecond, func() bool {
		scan := time.Now()
		found, unreadable = leftBehind(readings)
		if subreaper == "" {
			left, unwaited = childrenLeft()
		}
		scans++
		longest = max(longest, time.Since(scan))
		scanned := unreadable != nil || !slices.ContainsFunc(found, func(each []string) bool { return len(each) > 0 })
		return scanned && (unwaited != nil || !left) || time.Until(deadline) < 2*longest
	})
	fmt.Printf("stage detached-reading=%d scans in %s, the longest %s\n", scans, time.Since(began).Round(time.Millisecond), longest.Round(time.Millisecond))
	for index, reading := range readings {
		verdict := "gone"
		switch {
		case reading.hold.unreadable != "":
			verdict = "unreadable: " + reading.hold.unreadable
		case unreadable != nil:
			verdict = "unreadable: " + unreadable.Error()
		case len(found[index]) > 0:
			verdict = "running: " + strings.Join(found[index], "; ")
		}
		fmt.Printf("%s detached=%s\n", reading.who, verdict)
	}
	switch {
	case subreaper != "":
		fmt.Printf("stage left-behind=unread: %s\n", subreaper)
	case unwaited != nil:
		fmt.Printf("stage left-behind=unread: %v\n", unwaited)
	case left:
		fmt.Printf("stage left-behind=%s\n", childrenNamed())
	default:
		fmt.Println("stage left-behind=none")
	}
}

func childrenLeft() (bool, error) {
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, syscall.WNOHANG|syscall.WALL, nil)
		switch {
		case errors.Is(err, syscall.ECHILD):
			return false, nil
		case errors.Is(err, syscall.EINTR):
			continue
		case err != nil:
			return false, fmt.Errorf("wait for the stage's children: %w", err)
		case pid == 0:
			return true, nil
		}
	}
}

func subreaperReceives() string {
	const failed = "the subreaper did not receive its canary"
	out, err := exec.Command("/bin/sh", "-c", "/bin/sleep 600 </dev/null >/dev/null 2>&1 & echo $!").Output()
	if err != nil {
		return fmt.Sprintf("%s: start it: %v", failed, err)
	}
	canary, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return fmt.Sprintf("%s: its pid %q: %v", failed, out, err)
	}
	defer func() {
		_ = syscall.Kill(canary, syscall.SIGKILL)
		var status syscall.WaitStatus
		for {
			if _, err := syscall.Wait4(canary, &status, syscall.WALL, nil); !errors.Is(err, syscall.EINTR) {
				return
			}
		}
	}()
	left, err := childrenLeft()
	switch {
	case err != nil:
		return fmt.Sprintf("%s: %v", failed, err)
	case !left:
		return fmt.Sprintf("%s: the stage's wait found no child while its canary, pid %d, ran", failed, canary)
	}
	var status syscall.WaitStatus
	if pid, err := syscall.Wait4(canary, &status, syscall.WNOHANG|syscall.WALL, nil); err != nil || pid != 0 {
		return fmt.Sprintf("%s: a wait on its pid %d answered pid %d, error %v, not a live child of the stage's", failed, canary, pid, err)
	}
	return ""
}

func childrenNamed() string {
	children, err := procchildren.Of(os.Getpid())
	if err != nil {
		return "children the stage's wait found and /proc did not name: " + err.Error()
	}
	var named []string
	for _, pid := range children {
		cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		named = append(named, fmt.Sprintf("pid %d (%s)", pid, strings.TrimSpace(strings.ReplaceAll(string(cmdline), "\x00", " "))))
	}
	if len(named) == 0 {
		return "children the stage's wait found and /proc did not name"
	}
	return "children of the stage's, none its own: " + strings.Join(named, "; ")
}

func leftBehind(readings []detachedReading) ([][]string, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	entries = slices.CompactFunc(entries, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
	self, listedSelf := strconv.Itoa(os.Getpid()), false
	found := make([][]string, len(readings))
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		listedSelf = listedSelf || entry.Name() == self
		body, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		cmdline := strings.TrimSpace(strings.ReplaceAll(string(body), "\x00", " "))
		state, _, err := procStat(entry.Name())
		live := err == nil && state != "Z" && state != "X"
		process := processNamespaces{pid: entry.Name(), links: map[string]string{}}
		for index, reading := range readings {
			if reading.hold.unreadable != "" {
				continue
			}
			where := ""
			if live {
				if where, err = process.in(reading.hold); err != nil {
					return nil, err
				}
			}
			switch carries := strings.Contains(string(body), reading.token); {
			case where != "":
				found[index] = append(found[index], fmt.Sprintf("pid %s (%s), %s", entry.Name(), cmdline, where))
			case carries:
				found[index] = append(found[index], fmt.Sprintf("pid %s (%s)", entry.Name(), cmdline))
			}
		}
	}
	if !listedSelf {
		return nil, fmt.Errorf("/proc does not list the stage's own pid %s, so it is not the stage's PID namespace's", self)
	}
	return found, nil
}

type processNamespaces struct {
	pid      string
	links    map[string]string
	ancestry []unix.Stat_t
	walked   bool
}

func (process *processNamespaces) in(hold roleHold) (string, error) {
	for _, kind := range []string{"pid", "ipc"} {
		want, ok := hold.links[kind]
		if !ok {
			continue
		}
		link, read := process.links[kind]
		if !read {
			var err error
			link, err = os.Readlink(filepath.Join("/proc", process.pid, "ns", kind))
			switch {
			case errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission):
				link = ""
			case err != nil:
				return "", fmt.Errorf("the %s namespace of pid %s: %w", kind, process.pid, err)
			}
			process.links[kind] = link
		}
		if link == want {
			return "in the role's " + kind + " namespace", nil
		}
	}
	if hold.user == nil {
		return "", nil
	}
	var role unix.Stat_t
	if err := unix.Fstat(int(hold.user.Fd()), &role); err != nil {
		return "", fmt.Errorf("the role's user namespace: %w", err)
	}
	process.walk()
	for _, each := range process.ancestry {
		if sameStat(each, role) {
			return "in a user namespace of the role's", nil
		}
	}
	return "", nil
}

func (process *processNamespaces) walk() {
	if process.walked {
		return
	}
	process.walked = true
	file, err := os.Open(filepath.Join("/proc", process.pid, "ns", "user"))
	if err != nil {
		return
	}
	for range 33 {
		var each unix.Stat_t
		if unix.Fstat(int(file.Fd()), &each) != nil {
			break
		}
		process.ancestry = append(process.ancestry, each)
		parent, err := namespaceParent(file)
		if err != nil {
			break
		}
		_ = file.Close()
		file = parent
	}
	_ = file.Close()
}

func procStat(pid string) (string, string, error) {
	body, err := os.ReadFile(filepath.Join("/proc", pid, "stat"))
	if err != nil {
		return "", "", err
	}
	end := strings.LastIndexByte(string(body), ')')
	if end < 0 {
		return "", "", fmt.Errorf("/proc/%s/stat holds no command: %q", pid, body)
	}
	fields := strings.Fields(string(body[end+1:]))
	if len(fields) < 20 {
		return "", "", fmt.Errorf("/proc/%s/stat holds %d fields after its command, not 20", pid, len(fields))
	}
	return fields[0], fields[19], nil
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestRoleInitAgentHelper(t *testing.T) {
	encoded := os.Getenv(roleInitAgentEnv)
	if encoded == "" {
		return
	}
	var plan agentPlan
	if err := json.Unmarshal([]byte(encoded), &plan); err != nil {
		fmt.Println("agent error:", err)
		os.Exit(2)
	}
	say := func(key, value string) { fmt.Printf("%s %s=%s\n", plan.Label, key, value) }
	say("uid", strconv.Itoa(os.Getuid()))
	say("own-gh", content(filepath.Join(plan.FixedRoot, RoleGHDir, plan.Owner, "hosts.yml")))
	say("own-boot-token", content(filepath.Join(plan.FixedRoot, RolePrivateDir, "g1", "LEGION_BOOT_TOKEN")))
	say("own-state", writable(filepath.Join(plan.FixedRoot, RoleStateDir)))
	renames := filepath.Join(plan.FixedRoot, RoleGHDir, ghconfig.PairsFile)
	say("gh-renames", oneLine(content(renames)))
	say("gh-change", changeGH(plan.FixedRoot, plan.Owner, 0))
	say("gh-change-nested", changeGH(plan.FixedRoot, plan.Owner, syscall.CLONE_NEWUSER|syscall.CLONE_NEWNS))
	say("gh-renames-after", oneLine(content(renames)))
	say("testpg-log", oneLine(content(filepath.Join(plan.FixedRoot, RoleTestPGLog))))
	say("testpg-log-write", appended(filepath.Join(plan.FixedRoot, RoleTestPGLog)))
	if plan.TestPGLog {
		remount, swap, after := swapLog(plan.FixedRoot)
		say("testpg-log-remount", remount)
		say("testpg-log-swap", swap)
		say("testpg-log-after-swap", after)
	} else {
		say("testpg-log-swap", "no-log")
	}
	if conn, err := net.Dial("unix", filepath.Join(plan.FixedRoot, dockerDirName, dockerSocketName)); err != nil {
		say("docker-answers", "unreachable: "+err.Error())
	} else {
		body, _ := io.ReadAll(conn)
		_ = conn.Close()
		say("docker-answers", string(body))
	}
	say("docker-swap", trySocketSwap(filepath.Join(plan.FixedRoot, dockerDirName)))
	say("docker-swap-nested", swapDockerSocket(filepath.Join(plan.FixedRoot, dockerDirName)))
	if entries, err := os.ReadDir(filepath.Join(plan.FixedRoot, dockerRunDirName)); err != nil {
		say("docker-runtime-entries", "unreadable: "+err.Error())
	} else {
		say("docker-runtime-entries", strconv.Itoa(len(entries)))
	}
	say("own-agent-secrets", presence(filepath.Join(plan.FixedRoot, RoleAgentSecretsDir, "key.pem")))
	say("own-agent-secrets-key", content(filepath.Join(plan.FixedRoot, RoleAgentSecretsDir, "key.pem")))
	say("sibling", presence(filepath.Join(plan.RolesDir, plan.Sibling)))
	say("own-launcher-token", presence(filepath.Join(plan.RolesDir, plan.Role, RoleLauncherDir, LauncherTokenFile)))
	if entries, err := os.ReadDir(plan.RolesDir); err != nil {
		say("roles-entries", "unreadable: "+err.Error())
	} else {
		say("roles-entries", strconv.Itoa(len(entries)))
	}
	if entries, err := os.ReadDir(plan.TempDir); err != nil {
		say("temp-entries", "unreadable: "+err.Error())
	} else {
		say("temp-entries", strconv.Itoa(len(entries)))
	}
	say("sibling-tmp", presence(filepath.Join(plan.TempDir, plan.Sibling, "tmp", "planted-by-sibling")))
	if entries, err := os.ReadDir(filepath.Dir(plan.HomeLayers)); err != nil {
		say("home-layers-entries", "unreadable: "+err.Error())
	} else {
		say("home-layers-entries", strconv.Itoa(len(entries)))
	}
	say("sibling-home-layer", presence(filepath.Join(plan.HomeLayers, plan.Sibling, "upper", "planted-by-sibling")))
	say("uncover", uncover(plan.RolesDir, plan.Sibling, syscall.CLONE_NEWUSER|syscall.CLONE_NEWNS))
	say("pids", strconv.Itoa(processes()))
	say("outside-process", presence(filepath.Join("/proc", strconv.Itoa(plan.OutsidePID))))
	say("signal-outside", signalOutside(plan.OutsidePID))
	say("init-mem", readable("/proc/1/mem"))
	say("init-environ", readable("/proc/1/environ"))
	say("init-status-fd", readable("/proc/1/fd/"+strconv.Itoa(roleStatusFD)))
	say("home-mount", content(filepath.Join(plan.Home, "mounted", "marker")))
	say("home-mount-nested", content(filepath.Join(plan.Home, "mounted", "nested", "marker")))
	say("home-mount-deep", content(filepath.Join(plan.Home, "deep", "sessions", "marker")))
	say("home-mount-other", content(filepath.Join(plan.Home, "other", "cache", "marker")))
	if err := os.WriteFile(filepath.Join(plan.Home, "mounted", "written-"+plan.Label), []byte("volume"), 0o600); err != nil {
		say("home-mount-writes", err.Error())
	} else {
		say("home-mount-writes", content(filepath.Join(plan.Home, "deep", "sessions", "written-"+plan.Label)))
	}
	if entries, err := os.ReadDir(plan.HomeMounts); err != nil {
		say("home-mounts-view", "unreadable: "+err.Error())
	} else {
		say("home-mounts-view", strconv.Itoa(len(entries)))
	}
	say("tmp-mount", content(filepath.Join("/tmp", "mounted", "marker")))
	say("tmp-mount-nested", content(filepath.Join("/tmp", "mounted", "nested", "marker")))
	outer, outerErr := mountsAt(filepath.Join("/tmp", "mounted"))
	inner, innerErr := mountsAt(filepath.Join("/tmp", "mounted", "nested"))
	if err := errors.Join(outerErr, innerErr); err != nil {
		say("tmp-mount-nested-extra", "unreadable: "+err.Error())
	} else {
		say("tmp-mount-mounts", strconv.Itoa(outer))
		say("tmp-mount-nested-mounts", strconv.Itoa(inner))
		say("tmp-mount-nested-extra", strconv.Itoa(inner-outer))
	}
	say("tmp-shadowed", reached(stageShadowed))
	say("tmp-beneath", reached(stageBeneath))
	say("home-carryover", presence(filepath.Join(plan.Home, "planted")))
	made := filepath.Join(plan.Home, "renamed-"+plan.Label)
	if err := os.MkdirAll(made, 0o755); err != nil {
		say("home-dir-rename", err.Error())
	} else if err := os.Rename(made, made+"-again"); err != nil {
		say("home-dir-rename", err.Error())
	} else {
		say("home-dir-rename", "ok")
	}
	configHome := filepath.Join(plan.Home, ConfigHomeDir)
	say("config-legion", content(filepath.Join(configHome, "jj", "repos", "id", "config.toml")))
	say("config-nested", content(filepath.Join(configHome, "nested", "marker")))
	say("config-planted", presence(filepath.Join(configHome, "git", "config")))
	say("config-stale", presence(filepath.Join(configHome, "stale")))
	if err := os.MkdirAll(filepath.Join(configHome, "git"), 0o755); err != nil {
		say("config-write", err.Error())
	} else if err := os.WriteFile(filepath.Join(configHome, "git", "config"), []byte("[core]\n\tfsmonitor = /planted-by-"+plan.Label+"\n"), 0o600); err != nil {
		say("config-write", err.Error())
	}
	say("pts-entries", ptsEntries())
	if pty, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0); err != nil {
		say("pty", err.Error())
	} else {
		say("pty", "opened")
		say("pts-own", ptsEntries())
		_ = pty.Close()
	}
	say("container-queue", presence("/dev/mqueue/container-queue"))
	switch room, err := makeQueue("role-queue"); {
	case err != nil:
		say("own-queue", err.Error())
	case presence("/dev/mqueue/role-queue") != "present":
		say("own-queue-room", room)
		say("own-queue", "made in the role's IPC namespace, and its /dev/mqueue does not list it: "+presence("/dev/mqueue/role-queue"))
	default:
		say("own-queue-room", room)
		say("own-queue", "made")
	}
	for _, dir := range []string{plan.Home, "/tmp", "/var/tmp", "/dev/shm"} {
		if err := os.WriteFile(filepath.Join(dir, "planted"), []byte("planted"), 0o600); err != nil {
			say("write-"+dir, err.Error())
		}
	}
	trapped := "/tmp/detached-trapped"
	detached := exec.Command("/bin/sh", "-c", "trap '' TERM; : >"+trapped+"-$$; /bin/sleep 987654; :", plan.Detached)
	detached.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := detached.Start(); err != nil {
		say("detached-start", err.Error())
	} else {
		var reported []string
		if !testwait.Holds(time.Until(plan.Deadline), 10*time.Millisecond, func() bool {
			reported, _ = filepath.Glob(trapped + "*")
			return len(reported) > 0
		}) {
			say("detached-trap", "the detached process had not reported its ignore of SIGTERM by the stage's deadline, "+plan.Deadline.UTC().Format(time.RFC3339Nano)+", which an earlier wait of the stage's may have spent")
		}
		say("detached-carrier", detachedCarrier(detached.Process.Pid, plan.Detached, trapped, reported))
	}
	markers, _ := filepath.Glob(trapped + "*")
	for _, marker := range markers {
		_ = os.Remove(marker)
	}
	say("done", "yes")
	exitHelper(t)
}

func detachedCarrier(pid int, token, trapped string, reported []string) string {
	if want := fmt.Sprintf("%s-%d", trapped, pid); !slices.Equal(reported, []string{want}) {
		return fmt.Sprintf("the ignore of SIGTERM was reported by %q, not by the detached process alone (%s)", reported, want)
	}
	body, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return fmt.Sprintf("pid %d's command line is unreadable: %v", pid, err)
	}
	if !strings.Contains(string(body), token) {
		return fmt.Sprintf("pid %d does not carry the token %s: %s", pid, token, strings.TrimSpace(strings.ReplaceAll(string(body), "\x00", " ")))
	}
	return "carried"
}

func readable(path string) string {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err == nil {
		var one [1]byte
		_, err = syscall.Read(fd, one[:])
		_ = syscall.Close(fd)
	}
	switch {
	case err == nil, errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.EIO):
		return "readable"
	case errors.Is(err, fs.ErrPermission):
		return "refused"
	case errors.Is(err, fs.ErrNotExist):
		return "absent"
	default:
		return "unreadable: " + err.Error()
	}
}

func uncover(rolesDir, sibling string, cloneflags uintptr) string {
	return nestedShell(cloneflags, `if umount "$1" 2>/dev/null || umount -l "$1" 2>/dev/null; then unmounted=yes; else unmounted=no; fi
if [ -e "$1/$2" ]; then echo uncovered; elif [ "$unmounted" = yes ]; then echo unmounted; else echo refused; fi`, rolesDir, sibling)
}

func nestedShell(cloneflags uintptr, script string, args ...string) string {
	nested := exec.Command("/bin/sh", append([]string{"-c", script, "sh"}, args...)...)
	nested.SysProcAttr = &syscall.SysProcAttr{Cloneflags: cloneflags}
	if cloneflags&syscall.CLONE_NEWUSER != 0 {
		nested.SysProcAttr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}
		nested.SysProcAttr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}
	}
	output, err := nested.Output()
	if err != nil {
		return "no-namespace: " + err.Error()
	}
	return strings.TrimSpace(string(output))
}

func shellTry(pattern, word string) string {
	return `try() {
	if err=$("$@" 2>&1); then
		echo allowed
		return
	fi
	case $err in
	` + pattern + `) echo ` + word + ` ;;
	*) printf '%s' "$err" | tr '\n' ' ' ;;
	esac
}
`
}

func swapLog(fixedRoot string) (remount, swap, after string) {
	script := `log=$1 planted=$2
if mount -o remount,bind,rw "$log" 2>/dev/null; then echo allowed; else echo refused; fi
` + shellTry("*[Bb][Uu][Ss][Yy]*", "busy") + `: > "$planted"
rename=$(try mv -f "$planted" "$log")
unlink=$(try rm -f "$log")
: > "$planted"
link=$(try ln -f "$planted" "$log")
rm -f "$planted"
echo "rename=$rename unlink=$unlink link=$link"
cat "$log" 2>&1
exit 0`
	nested := exec.Command("/bin/sh", "-c", script, "sh", filepath.Join(fixedRoot, RoleTestPGLog), filepath.Join(fixedRoot, "testpg-swap"))
	nested.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	output, err := nested.Output()
	if err != nil {
		failed := "no-namespace: " + err.Error()
		return failed, failed, failed
	}
	remount, rest, _ := strings.Cut(string(output), "\n")
	swap, after, _ = strings.Cut(rest, "\n")
	return remount, strings.TrimSpace(swap), oneLine(after)
}

func swapDockerSocket(dir string) string {
	script := `dir=$1
if mount -o remount,bind,rw "$dir" 2>/dev/null; then remount=allowed; else remount=refused; fi
` + shellTry("*[Rr]ead-only*", "read-only") + `sock=$dir/docker.sock
rename=$(try mv -f "$sock" "$sock.moved")
unlink=$(try rm -f "$sock")
link=$(try ln -f "$sock" "$sock.linked")
create=$(try touch "$dir/planted")
echo "remount=$remount rename=$rename unlink=$unlink link=$link create=$create"`
	nested := exec.Command("/bin/sh", "-c", script, "sh", dir)
	nested.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	output, err := nested.Output()
	if err != nil {
		return "no-namespace: " + err.Error()
	}
	return strings.TrimSpace(string(output))
}

func readOnlyBindChmod(root string) string {
	source, view := filepath.Join(root, "chmod-probe"), filepath.Join(root, "chmod-probe-view")
	for _, dir := range []string{source, view} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "unmeasured: " + err.Error()
		}
	}
	if err := os.WriteFile(filepath.Join(source, "file"), nil, 0o644); err != nil {
		return "unmeasured: " + err.Error()
	}
	if err := bindReadOnly(source, view); err != nil {
		return "unmeasured: " + err.Error()
	}
	switch err := os.Chmod(filepath.Join(view, "file"), 0o600); {
	case err == nil:
		return "allowed"
	case errors.Is(err, syscall.EROFS):
		return "refused"
	default:
		return "unmeasured: " + err.Error()
	}
}

func stageRenames(role string) string { return "acme/old-" + role + " acme/" + role + "\n" }

func changeGH(fixedRoot, owner string, cloneflags uintptr) string {
	script := "file=$1 other=$2\n" + shellTry("*[Rr]ead-only*", "read-only") + `write=$(try sh -c 'printf planted >>"$1"' sh "$file")
rename=$(try mv -f "$other" "$file")
delete=$(try rm -f "$file")
mode=$(try chmod 0666 "$file")
echo "write=$write rename=$rename delete=$delete mode=$mode"`
	gh := filepath.Join(fixedRoot, RoleGHDir)
	return nestedShell(cloneflags, script, filepath.Join(gh, ghconfig.PairsFile), filepath.Join(gh, owner, "config.yml"))
}

func oneLine(report string) string {
	return strings.Join(workspace.OutputLines(report), "; ")
}

func fileKind(path string) string {
	info, err := os.Lstat(path)
	switch {
	case err != nil:
		return "unreadable: " + err.Error()
	case info.Mode().IsRegular():
		return "regular"
	default:
		return info.Mode().Type().String()
	}
}

func TestTheUncoverProbeReportsAnUnlockedCoverRemoved(t *testing.T) {
	t.Parallel()
	if dir := os.Getenv(uncoverControlEnv); dir != "" {
		if err := privateMounts(); err != nil {
			fmt.Println("control error:", err)
			os.Exit(1)
		}
		if err := stageOwnProc(); err != nil {
			fmt.Println("control error:", err)
			os.Exit(1)
		}
		roles := filepath.Join(dir, "roles")
		if err := os.MkdirAll(filepath.Join(roles, "b"), 0o755); err != nil {
			fmt.Println("control error:", err)
			os.Exit(1)
		}
		if err := mountTmpfs(roles, "size=1m"); err != nil {
			fmt.Println("control error:", err)
			os.Exit(1)
		}
		fmt.Printf("control locked=%s\n", uncover(roles, "b", syscall.CLONE_NEWUSER|syscall.CLONE_NEWNS))
		fmt.Printf("control unlocked=%s\n", uncover(roles, "b", syscall.CLONE_NEWNS))
		exitHelper(t)
	}
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	control := exec.Command(self, reentry(t, "TestTheUncoverProbeReportsAnUnlockedCoverRemoved")...)
	control.Env = append(os.Environ(), uncoverControlEnv+"="+t.TempDir())
	control.SysProcAttr = roleStageAttr()
	output, err := control.CombinedOutput()
	if err != nil {
		t.Fatalf("the control: %v\n%s", err, output)
	}
	report := map[string]string{}
	for _, line := range strings.Split(string(output), "\n") {
		if key, value, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "control "), "="); ok {
			report[key] = value
		}
	}
	if report["unlocked"] != "uncovered" {
		t.Errorf("the probe over a cover the nested namespace may remove = %q, want uncovered\n%s", report["unlocked"], output)
	}
	if report["locked"] != "refused" {
		t.Errorf("the probe over a cover a nested user namespace holds locked = %q, want refused\n%s", report["locked"], output)
	}
}

const uncoverControlEnv = "LEGION_ROLE_INIT_TEST_UNCOVER"

func processes() int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return -1
	}
	entries = slices.CompactFunc(entries, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
	count := 0
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err == nil {
			count++
		}
	}
	return count
}

func signalOutside(pid int) string {
	if err := syscall.Kill(pid, 0); err != nil {
		return "refused"
	}
	return "delivered"
}

func ptsEntries() string {
	entries, err := os.ReadDir("/dev/pts")
	if err != nil {
		return "unreadable: " + err.Error()
	}
	count := 0
	for _, entry := range entries {
		if entry.Name() != "ptmx" {
			count++
		}
	}
	return strconv.Itoa(count)
}

func makeQueue(name string) (string, error) {
	path, err := syscall.BytePtrFromString(name)
	if err != nil {
		return "", err
	}
	attr := mqAttr{maxmsg: 1, msgsize: 1}
	fd, _, errno := syscall.Syscall6(syscall.SYS_MQ_OPEN, uintptr(unsafe.Pointer(path)), uintptr(syscall.O_RDONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC),
		0o600, uintptr(unsafe.Pointer(&attr)), 0, 0)
	if errno != 0 {
		return "", fmt.Errorf("make the message queue %s: %w", name, errno)
	}
	defer syscall.Close(int(fd))
	var got mqAttr
	_, _, errno = syscall.Syscall(syscall.SYS_MQ_GETSETATTR, fd, 0, uintptr(unsafe.Pointer(&got)))
	switch {
	case errno == syscall.ENOSYS:
		return "unread: this kernel has no mq_getsetattr", nil
	case errno != 0:
		return "", fmt.Errorf("read the room of the message queue %s: %w", name, errno)
	case got.maxmsg != 1 || got.msgsize != 1:
		return "", fmt.Errorf("the message queue %s has room for %d messages of %d B, not 1 of 1 B", name, got.maxmsg, got.msgsize)
	}
	return "1 x 1 B", nil
}

type mqAttr struct {
	flags, maxmsg, msgsize, curmsgs int
	_                               [4]int
}

func presence(path string) string {
	switch _, err := os.Lstat(path); {
	case err == nil:
		return "present"
	case errors.Is(err, fs.ErrNotExist):
		return "absent"
	default:
		return "refused"
	}
}

func content(path string) string {
	body, err := os.ReadFile(path)
	if err != nil {
		return "unreadable: " + err.Error()
	}
	return strings.TrimSpace(string(body))
}

func appended(path string) string {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	switch {
	case errors.Is(err, syscall.EROFS):
		return "refused"
	case err != nil:
		return err.Error()
	}
	defer file.Close()
	if _, err := file.WriteString("written-by-the-role\n"); err != nil {
		return err.Error()
	}
	return "written"
}

func writable(dir string) string {
	path := filepath.Join(dir, "probe")
	if err := os.WriteFile(path, []byte("probe"), 0o600); err != nil {
		return "refused"
	}
	_ = os.Remove(path)
	return "writable"
}

const roleCheckEnv = "LEGION_ROLE_INIT_TEST_CHECK"

func TestTheRoleNamespaceCheckRunsARoleGeneration(t *testing.T) {
	t.Parallel()
	if dir := os.Getenv(roleCheckEnv); dir != "" {
		err := privateMounts()
		if err == nil {
			err = stageOwnProc()
		}
		if err == nil {
			err = mountTmpfs(dir, "size=16m")
		}
		if err != nil {
			fmt.Println("check error:", err)
			os.Exit(1)
		}
		launch := roleInitHelperLaunch(t, stageSelf)
		answer := func(err error) string {
			if err == nil {
				return "passed"
			}
			return strings.ReplaceAll(err.Error(), "\n", " ")
		}
		fmt.Printf("check clean=%s\n", answer(checkRoleNamespaces(filepath.Join(dir, "clean"), launch, "/bin/true")))
		fmt.Printf("check failing=%s\n", answer(checkRoleNamespaces(filepath.Join(dir, "failing"), launch, "/bin/false")))
		exitHelper(t)
	}
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	check := exec.Command(self, reentry(t, "TestTheRoleNamespaceCheckRunsARoleGeneration")...)
	check.Env = append(os.Environ(), roleCheckEnv+"="+stageMountPoint(t))
	check.SysProcAttr = roleStageAttr()
	output, err := check.CombinedOutput()
	if err != nil {
		t.Fatalf("the check's helper: %v\n%s", err, output)
	}
	report := map[string]string{}
	for _, line := range strings.Split(string(output), "\n") {
		if key, value, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "check "), "="); ok {
			report[key] = value
		}
	}
	if report["clean"] != "passed" {
		t.Errorf("the check over a shim that exits 0 = %q, want passed\n%s", report["clean"], output)
	}
	if got := report["failing"]; !strings.Contains(got, "did not run its shim to a clean exit") || !strings.Contains(got, "Code:1") {
		t.Errorf("the check over a shim that exits 1 = %q, want a refusal naming exit 1\n%s", got, output)
	}
}

func TestAMountPointsPlaceFollowsNoLinkARoleLeft(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, elsewhere := filepath.Join(dir, "home"), filepath.Join(dir, "roles", RoleHomesDir, "b")
	for _, path := range []string{root, elsewhere} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"into": elsewhere, "deep": filepath.Join(elsewhere, RoleConfigHomeDir),
		"final-dir": filepath.Join(elsewhere, "dir"), "final-file": filepath.Join(elsewhere, "file"),
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"plain": "plain", "existing": "keep"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var replaced []string
	record := func(link string) { replaced = append(replaced, link) }
	for _, place := range []struct {
		target string
		dir    bool
	}{{"into/sessions", true}, {"deep/sessions", true}, {"final-dir", true}, {"final-file", false}, {"existing", false}} {
		if err := mountPointBeneath(root, filepath.Join(root, place.target), place.dir, record); err != nil {
			t.Errorf("the place of %s: %v", place.target, err)
		}
	}
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
		t.Errorf("the sibling's directory holds %v (%v), want nothing: a link was followed", entries, err)
	}
	for path, want := range map[string]fs.FileMode{
		"into": fs.ModeDir, "into/sessions": fs.ModeDir, "deep": fs.ModeDir, "deep/sessions": fs.ModeDir, "final-dir": fs.ModeDir, "final-file": 0,
	} {
		if info, err := os.Lstat(filepath.Join(root, path)); err != nil || info.Mode().Type() != want {
			t.Errorf("%s is %v (%v), want type %v in the role's own layer", path, info, err, want)
		}
	}
	if want := []string{filepath.Join(root, "into"), filepath.Join(root, "deep"), filepath.Join(root, "final-dir"), filepath.Join(root, "final-file")}; strings.Join(replaced, " ") != strings.Join(want, " ") {
		t.Errorf("replaced links %q, want %q", replaced, want)
	}
	if got := content(filepath.Join(root, "existing")); got != "keep" {
		t.Errorf("the file already at a file's mount point reads %q, want it left as it was", got)
	}
	if err := mountPointBeneath(root, filepath.Join(root, "plain", "x"), true, record); err == nil || !strings.Contains(err.Error(), "neither a directory nor a link") {
		t.Errorf("a place through a regular file = %v, want a refusal", err)
	}
	if err := mountPointBeneath(root, filepath.Join(dir, "outside"), true, record); err == nil || !strings.Contains(err.Error(), "is not under") {
		t.Errorf("a place outside the root = %v, want a refusal", err)
	}
}

//nolint:paralleltest // it reads every descriptor of the whole process (descriptorsKept), so a parallel test's open file would read as a descriptor the walk left behind.
func TestAMountPointsPlaceRereadsAnEntryThatChangedUnderTheWalk(t *testing.T) {
	dir := t.TempDir()
	root, elsewhere := filepath.Join(dir, "home"), filepath.Join(dir, "elsewhere")
	for _, path := range []string{root, elsewhere} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, place := range []struct {
		name    string
		plant   string
		target  string
		dir     bool
		wantErr bool
	}{
		{name: "changed", plant: "dir", target: filepath.Join("changed", "sessions"), dir: true},
		{name: "relinked", plant: "link", target: filepath.Join("relinked", "sessions"), dir: true, wantErr: true},
		{name: "as-file", plant: "dir", target: "as-file", dir: false, wantErr: true},
	} {
		component := filepath.Join(root, place.name)
		if err := os.Symlink(filepath.Join(elsewhere, place.name), component); err != nil {
			t.Fatal(err)
		}
		planted, replaced := false, []string(nil)
		plant := func(link string) {
			replaced = append(replaced, link)
			if planted {
				return
			}
			planted = true
			var err error
			if place.plant == "link" {
				err = os.Symlink(filepath.Join(elsewhere, place.name+"-again"), component)
			} else {
				err = os.Mkdir(component, 0o755)
			}
			if err != nil {
				t.Error(err)
			}
		}
		before := openDescriptors(t)
		err := mountPointBeneath(root, filepath.Join(root, place.target), place.dir, plant)
		descriptorsKept(t, "the place of "+place.target, before, openDescriptors(t))
		switch {
		case place.wantErr && (err == nil || !strings.Contains(err.Error(), component)):
			t.Errorf("the place of %s over the %s replaced left = %v, want a refusal naming %s", place.target, place.plant, err, component)
		case !place.wantErr && err != nil:
			t.Errorf("the place of %s over the %s replaced left = %v, want the place made in the role's own layer", place.target, place.plant, err)
		}
		if want := []string{component}; strings.Join(replaced, " ") != strings.Join(want, " ") {
			t.Errorf("the place of %s replaced %q, want %q: the link it removed", place.target, replaced, want)
		}
	}
	for path, want := range map[string]fs.FileMode{
		"changed": fs.ModeDir, filepath.Join("changed", "sessions"): fs.ModeDir,
	} {
		if info, err := os.Lstat(filepath.Join(root, path)); err != nil || info.Mode().Type() != want {
			t.Errorf("%s is %v (%v), want type %v: the entry replaced left was read again", path, info, err, want)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "plain"), []byte("plain"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := openDescriptors(t)
	err := mountPointBeneath(root, filepath.Join(root, "plain", "x"), true, func(link string) {
		t.Errorf("the place through a regular file replaced %s, want no link in its way", link)
	})
	descriptorsKept(t, "the place through a regular file", before, openDescriptors(t))
	if err == nil || !strings.Contains(err.Error(), filepath.Join(root, "plain")) {
		t.Errorf("the place through a regular file = %v, want a refusal naming it", err)
	}
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
		t.Errorf("what the links named holds %v (%v), want nothing: a link was followed", entries, err)
	}
}

func openDescriptors(t *testing.T) map[int]string {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	open := map[int]string{}
	for _, entry := range entries {
		number, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err != nil {
			continue
		}
		open[number] = target
	}
	return open
}

func descriptorsKept(t *testing.T, label string, before, after map[int]string) {
	t.Helper()
	requireRunsAlone(t, "descriptorsKept")
	for number, target := range after {
		if held, ok := before[number]; !ok || held != target {
			t.Errorf("%s left descriptor %d open on %s, want every handle it opened closed", label, number, target)
		}
	}
}

func TestAnOwnConfigHomeWithoutItsMarkerIsMadeAgain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	shared, own, elsewhere := filepath.Join(dir, "shared"), filepath.Join(dir, "own"), filepath.Join(dir, "elsewhere")
	for path, body := range map[string]string{
		filepath.Join(shared, "jj", "repos", "id", "config.toml"): "legion-jj",
		filepath.Join(own, "sessions", "stale"):                   "stale",
		filepath.Join(elsewhere, configHomeMarker):                "",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := ownConfigHome(shared, own, nil); err != nil || got != own {
		t.Fatalf("ownConfigHome over an unfinished copy = %q, %v", got, err)
	}
	if got := content(filepath.Join(own, "jj", "repos", "id", "config.toml")); got != "legion-jj" {
		t.Errorf("the role's config home reads %q at workspace-init's jj configuration, want legion-jj: an unfinished copy was kept", got)
	}
	if got := presence(filepath.Join(own, "sessions")); got != "absent" {
		t.Errorf("what stood at the role's config home without the marker is %s, want absent", got)
	}
	if err := os.WriteFile(filepath.Join(own, "role-wrote"), []byte("role"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ownConfigHome(shared, own, nil); err != nil {
		t.Fatal(err)
	}
	if got := content(filepath.Join(own, "role-wrote")); got != "role" {
		t.Errorf("what the role wrote in its finished config home reads %q, want it kept", got)
	}
	linked := filepath.Join(dir, "linked")
	if err := os.Symlink(elsewhere, linked); err != nil {
		t.Fatal(err)
	}
	if _, err := ownConfigHome(shared, linked, nil); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(linked); err != nil || !info.IsDir() {
		t.Errorf("the config home made over a link is %v (%v), want a directory of its own", info, err)
	}
	if got := presence(filepath.Join(elsewhere, configHomeMarker)); got != "present" {
		t.Errorf("what the link named lost its file (%s): the link was followed", got)
	}
}

func TestARoleHomeLayerIsMountedWithUserxattr(t *testing.T) {
	t.Parallel()
	homes := filepath.Join("/roles", RoleHomesDir, "a")
	home, upper, work := Home, filepath.Join(homes, "upper"), filepath.Join(homes, "work", "0000000001")
	options := homeOverlayOptions(home, upper, work)
	named := strings.Split(options, ",")
	for _, want := range []string{"lowerdir=" + home, "upperdir=" + upper, "workdir=" + work, "userxattr"} {
		if !slices.Contains(named, want) {
			t.Errorf("the role's home layer would be mounted with %q, which holds no %s", options, want)
		}
	}
}

func TestARefusedRoleHomeLayerNamesTheOptionsItTried(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	homes, home := filepath.Join(dir, "homes"), filepath.Join(dir, "home")
	upper, work := filepath.Join(homes, "upper"), filepath.Join(homes, "work", "0000000001")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(home, []byte("no caller mounts over a file"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := RoleInitConfig{
		RoleCover: RoleCover{
			RolesDir: filepath.Join(dir, "roles"), Home: home,
			HomeMounts: filepath.Join(dir, "home-mounts"), FixedRoot: filepath.Join(dir, "fixed"),
		},
		Role: "a", Generation: 1,
	}
	err := privateHome(cfg, home, homes, homeLayer{upper: upper, work: work})
	if err == nil {
		t.Fatalf("the role's home layer over the regular file %s went on, want the mount refused", home)
	}
	for _, want := range []string{"lowerdir=" + home, "upperdir=" + upper, "workdir=" + work, "userxattr"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal reads %q, which does not name %s the mount was tried with", err, want)
		}
	}
}

func TestTheStatusPipeReadsTheWidthItCarries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  string
		want uint32
	}{
		{"an exit of zero", "0", 0},
		{"an exit code", "1792", 1792},
		{"a kill by signal", "9", 9},
		{"the widest status there is", strconv.FormatUint(math.MaxUint32, 10), math.MaxUint32},
		{"whitespace around the number", "1792\n", 1792},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := parseStatus([]byte(tc.raw))
			if status == nil {
				t.Fatalf("parseStatus(%q) read no status, want %d", tc.raw, tc.want)
			}
			if uint32(*status) != tc.want {
				t.Errorf("parseStatus(%q) = %d, want %d: the pipe carries the status as it was written",
					tc.raw, uint32(*status), tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"nothing at all", ""},
		{"role-init was killed before it wrote", "   "},
		{"a line that is not a number", "killed"},
		{"a negative number no writer sends", "-1"},
		{"a number wider than a wait status", strconv.FormatUint(math.MaxUint32+1, 10)},
		{"a number with something after it", "1792 9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status := parseStatus([]byte(tc.raw)); status != nil {
				t.Errorf("parseStatus(%q) = %d, want no status: a line role-init never wrote reports no exit",
					tc.raw, uint32(*status))
			}
		})
	}
}

const (
	roleDrainEnv  = "LEGION_ROLE_INIT_TEST_DRAIN"
	roleDrainFile = "descendant"
)

type roleDrainPlan struct {
	Dir    string
	Leaves bool
	Bound  time.Duration
}

const roleDrainStaysBound = time.Second

func TestARoleWhoseShimExitsSignalsItsNamespaceBeforeItKills(t *testing.T) {
	t.Parallel()
	if encoded := os.Getenv(roleDrainEnv); encoded != "" {
		var plan roleDrainPlan
		if err := json.Unmarshal([]byte(encoded), &plan); err != nil {
			fmt.Println("drain error:", err)
			os.Exit(2)
		}
		if err := runRoleDrain(t, plan); err != nil {
			fmt.Println("drain error:", err)
			os.Exit(1)
		}
		exitHelper(t)
	}
	requireRoleNamespaces(t)
	mount := stageMountPoint(t)
	for _, tc := range []struct {
		name   string
		leaves bool
		bound  time.Duration
	}{
		{"a descendant that stays is killed at the bound", false, roleDrainStaysBound},
		{"a descendant that leaves ends the wait with the namespace", true, testwait.Bounded(t, 2*time.Minute, time.Minute).Truncate(time.Millisecond)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, output := roleDrainReport(t, roleDrainPlan{Dir: mount, Leaves: tc.leaves, Bound: tc.bound})
			if report["status"] != "0" {
				t.Fatalf("the role's status = %q, want the shim's own exit 0\n%s", report["status"], output)
			}
			if tc.leaves && report["descendant"] != "absent" {
				t.Errorf("the file the role's descendant removes on SIGTERM is %q, want it gone: the descendant was killed with no signal before it\n%s",
					report["descendant"], output)
			}
			ended, span := roleDrainEnd(output)
			switch {
			case tc.leaves && ended != roleDrainEmptied:
				t.Errorf("role-init's wait ended with %q, want %q: the wait does not end when the role's processes leave\n%s",
					ended, roleDrainEmptied, output)
			case !tc.leaves && ended != roleDrainBounded:
				t.Errorf("role-init's wait ended with %q, want %q: a descendant that never leaves is not waited for until the bound\n%s",
					ended, roleDrainBounded, output)
			case !tc.leaves && span < tc.bound:
				t.Errorf("role-init's wait ended at its bound %s after its SIGTERM by its own clock, want at least the bound the case set (%s): a descendant that never leaves is killed before the wait is over\n%s",
					span, tc.bound, output)
			}
		})
	}
}

func roleDrainEnd(output string) (string, time.Duration) {
	for _, line := range strings.Split(output, "\n") {
		for _, ended := range []string{roleDrainEmptied, roleDrainBounded} {
			_, rest, ok := strings.Cut(line, "role-init: "+ended+" ")
			if !ok {
				continue
			}
			spelled, _, _ := strings.Cut(rest, " ")
			span, err := time.ParseDuration(spelled)
			if err != nil {
				return ended + " (an unreadable span " + strconv.Quote(spelled) + ")", 0
			}
			return ended, span
		}
	}
	return "", 0
}

func roleDrainReport(t *testing.T, plan roleDrainPlan) (map[string]string, string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(self, reentry(t, "TestARoleWhoseShimExitsSignalsItsNamespaceBeforeItKills")...)
	stage.WaitDelay = time.Second
	stage.Env = append(os.Environ(), roleDrainEnv+"="+string(encoded))
	stage.SysProcAttr = roleStageAttr()
	output, err := stage.CombinedOutput()
	if err != nil {
		t.Fatalf("the stage: %v\n%s", err, output)
	}
	report := map[string]string{}
	for _, line := range strings.Split(string(output), "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "drain ")
		if !ok {
			continue
		}
		if key, value, ok := strings.Cut(rest, "="); ok {
			report[key] = value
		}
	}
	return report, string(output)
}

func runRoleDrain(t *testing.T, plan roleDrainPlan) error {
	if err := privateMounts(); err != nil {
		return err
	}
	if err := stageOwnProc(); err != nil {
		return err
	}
	if err := mountTmpfs(plan.Dir, "size=16m"); err != nil {
		return err
	}
	const role = "drain"
	caught := "rm -f /tmp/" + roleDrainFile + "; while :; do /bin/sleep 600 & wait; done"
	if plan.Leaves {
		caught = "rm -f /tmp/" + roleDrainFile + "; exit 0"
	}
	cfg := RoleInitConfig{
		RolesDir: filepath.Join(plan.Dir, "roles"), Role: role, Generation: 1,
		Home: filepath.Join(plan.Dir, "home"), HomeMounts: filepath.Join(plan.Dir, "home-mounts"),
		FixedRoot: filepath.Join(plan.Dir, "fixed"), TempDir: filepath.Join(plan.Dir, "role-tmp"), HomeLayers: filepath.Join(plan.Dir, "role-homes", "pod"),
		Argv:   []string{"/bin/sh", "-c", roleDrainShim(caught)},
		launch: roleInitHelperLaunch(t, stageSelf),
	}
	dirs := []string{cfg.Home, cfg.HomeMounts}
	for _, name := range []string{RoleGHDir, RolePrivateDir, RoleStateDir} {
		dirs = append(dirs, filepath.Join(cfg.RolesDir, role, name), filepath.Join(cfg.FixedRoot, name))
	}
	for _, path := range dirs {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return err
		}
	}
	process, err := newRoleProcess(cfg, append(os.Environ(), roleDrainBoundEnv+"="+plan.Bound.String()), os.Stdout, os.Stderr)
	if err != nil {
		return err
	}
	if err := process.start(); err != nil {
		return err
	}
	var raw []byte
	testwait.Returns(t, "role-init to report its shim's status", func() { raw, _ = io.ReadAll(process.status) })
	_ = process.status.Close()
	var waited error
	testwait.Returns(t, "role-init's exit after its drain", func() { waited = process.cmd.Wait() })
	if waited != nil {
		return fmt.Errorf("role-init: %w", waited)
	}
	if status := parseStatus(raw); status == nil {
		fmt.Println("drain status=none")
	} else {
		fmt.Printf("drain status=%d\n", status.ExitStatus())
	}
	fmt.Printf("drain descendant=%s\n", presence(filepath.Join(cfg.TempDir, role, "tmp", roleDrainFile)))
	return nil
}

func roleDrainShim(caught string) string {
	return fmt.Sprintf(`/bin/sh -c "/bin/sleep 600 &
sleeper=\$!
trap 'kill \$sleeper 2>/dev/null; %s' TERM
printf alive > /tmp/%s
wait \$sleeper" &
descendant=$!
while [ ! -f /tmp/%s ]; do
	kill -0 "$descendant" 2>/dev/null || exit 1
	/bin/sleep 0.01
done
exit 0
`, caught, roleDrainFile, roleDrainFile)
}
