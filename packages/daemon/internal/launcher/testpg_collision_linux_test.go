package launcher

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"golang.org/x/sys/unix"
)

const (
	pgCollisionStageEnv  = "LEGION_LAUNCHER_TEST_PG_COLLISION_STAGE"
	pgCollisionHolderEnv = "LEGION_LAUNCHER_TEST_PG_COLLISION_HOLDER"
	pgCollisionGateEnv   = "LEGION_LAUNCHER_TEST_PG_COLLISION_GATE"
)

func init() {
	mainHelpers[pgCollisionStageEnv] = pgCollisionStage
	mainHelpers[pgCollisionHolderEnv] = pgCollisionHolder
}

const (
	pgCollisionTrials       = 4
	pgCollisionSpacing      = 240
	pgCollisionFree         = pgCollisionSpacing / 4
	pgCollisionGrantSpacing = 640
	pgCollisionResetBound   = 4 * time.Second
	pgCollisionStartDelay   = 2 * time.Second
	pgCollisionResetSlack   = 750 * time.Millisecond
	pgCollisionBound        = 50 * time.Second
	pgCollisionCleanupBound = 57 * time.Second
)

var pgCollisionStarted = regexp.MustCompile(`(?m)\bstarted (\d+)$`)
var pgCollisionDescendant = regexp.MustCompile(`(?m)\bdescendant (\d+)$`)

var pgCollisionEnvLine = regexp.MustCompile(`(?m)\benv ([A-Z_]+)=(.*)$`)

var pgCollisionChildEnv = []string{TestPGVariable, testPGDirVariable, testPGLogVariable, testPGFreeVariable, testPGSizeVariable, testPGFloorVariable}

const pgCollisionUnset = "(unset)"

func pgCollisionStarter() string {
	var script strings.Builder
	script.WriteString("#!/bin/sh\necho \"started $$\"\n")
	for _, name := range pgCollisionChildEnv {
		fmt.Fprintf(&script, "printf 'env %%s=%%s\\n' %s \"${%s-%s}\"\n", name, name, pgCollisionUnset)
	}
	fmt.Fprintf(&script, "echo \"waiting $$\"\nread -r said < \"$%s\"\necho \"released $$ $said\"\n", pgCollisionGateEnv)
	script.WriteString(`if [ "$said" = stall ]; then
	sleep 8 &
	pid=$!
	echo "descendant $pid"
	wait "$pid"
fi
`)
	return script.String()
}

const pgCollisionPlant = `self=$1
shift
for target in "$@"; do
	p=0
	while [ "$p" -lt $((target - 1)) ]; do : & p=$!; wait "$p"; done
	"$self" &
done
wait`

const pgCollisionStep = `p=0
while [ "$p" -lt $(($1 - 1)) ]; do : & p=$!; wait "$p"; done
echo "$p"`

const pgCollisionPSQL = `#!/bin/sh
set -eu
take() {
` + pgCollisionStep + `
}
for arg; do
	[ "$arg" = "$PG_COLLISION_SQL" ] || continue
	[ ! -e "$PG_COLLISION_MARK" ] || break
	mark=$(wc -c < "$LEGION_TESTPG_LOG")
	positioned=0
	for target in $PG_COLLISION_PIDS; do
		[ "$target" -gt "$$" ] || continue
		take "$target" >/dev/null
		positioned=$target
		break
	done
	printf '%s %s\n' "$positioned" "$mark" > "$PG_COLLISION_MARK"
	break
done
exec "$PG_COLLISION_PSQL" "$@"
`

type pgCollisionPlan struct {
	Self, Script, Starter, Gates, RolesDir, PSQL string
	Env                                          []string
}

type pgCollisionReply struct {
	Error   string        `json:",omitempty"`
	Planted []int         `json:",omitempty"`
	Wrapped string        `json:",omitempty"`
	At      int           `json:",omitempty"`
	Backend int           `json:",omitempty"`
	Exit    int           `json:",omitempty"`
	Stderr  string        `json:",omitempty"`
	Started string        `json:",omitempty"`
	Log     string        `json:",omitempty"`
	Watched bool          `json:",omitempty"`
	Held    []int         `json:",omitempty"`
	Kept    []int         `json:",omitempty"`
	Alive   []int         `json:",omitempty"`
	Elapsed time.Duration `json:",omitempty"`
}

//nolint:paralleltest // its stage starts and ends 64,000 threads, and gVisor makes each under one lock of the whole sandbox (TaskSet.mu) that every fork also takes, so a parallel test's 5 s reset bound can run out while it runs.
func TestAPodProcessThatGVisorRefusesASessionOrAGroupIsStartedAgainFromAFreshOne(t *testing.T) {
	var uts unix.Utsname
	if err := unix.Uname(&uts); err != nil || !strings.Contains(unix.ByteSliceToString(uts.Release[:]), "gvisor") {
		t.Skipf("kernel %q: the refusal is gVisor's own, as Linux compares a process group's number with the caller's in one PID namespace", unix.ByteSliceToString(uts.Release[:]))
	}
	began := time.Now()
	cleanupAt := began.Add(pgCollisionCleanupBound)
	ctx, cancel := context.WithDeadline(context.Background(), began.Add(pgCollisionBound))
	t.Cleanup(cancel)
	requireRoleNamespacesBy(ctx, t)
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), testPGProgram)
	if err := os.Symlink(pgDiskScript(t), link); err != nil {
		t.Fatal(err)
	}
	env := requirePGDiskBy(ctx, t, link)
	root := testtmp.Dir(t, filepath.Join("roles", TestPGDirName, "sockets", ".s.PGSQL.65535.lock"))
	rolesDir := filepath.Join(root, "roles")
	dir, log := testPGDir(rolesDir), testPGLog(rolesDir)
	dsn := fmt.Sprintf("postgres://legion_test@/legion_test?host=%s&port=5432", url.QueryEscape(filepath.Join(dir, "sockets")))
	env = append(env, TestPGVariable+"="+dsn, testPGDirVariable+"="+dir, testPGLogVariable+"="+log)
	starter := filepath.Join(t.TempDir(), "starter")
	if err := testexec.WriteFile(starter, []byte(pgCollisionStarter()), 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(pgCollisionPlan{
		Self: self, Script: link, Starter: starter, Gates: t.TempDir(), RolesDir: rolesDir,
		PSQL: filepath.Join(pgDiskServerBin(t), "psql"), Env: env,
	})
	if err != nil {
		t.Fatal(err)
	}
	stage := exec.Command(self)
	stage.Env = append(os.Environ(), pgCollisionStageEnv+"="+string(encoded))
	stage.WaitDelay = time.Second
	stage.SysProcAttr = &syscall.SysProcAttr{
		Setsid:                     true,
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID | syscall.CLONE_NEWNS,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
		AmbientCaps:                []uintptr{unix.CAP_SYS_ADMIN},
	}
	stageLog := &lockedBuffer{}
	stage.Stderr = stageLog
	ask, err := stage.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	said, err := stage.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := stage.Start(); err != nil {
		t.Fatalf("start the stage: %v", err)
	}
	var killed pgKill
	if mnt, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/mnt", stage.Process.Pid)); err != nil {
		killed.unread = fmt.Sprintf("its mount namespace: %v", err)
	} else {
		killed.mnt = mnt
	}
	kill := func() string {
		if killed.ran {
			return ""
		}
		// Signal first: the namespace's processes all end with its leader, and a slow scan of
		// /proc must not spend the cleanup bound before the signal.
		if err := stage.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return fmt.Sprintf("; the kill failed: %v", err)
		}
		killed.ran = true
		killed.tree, killed.scan = pgProcessTree(stage.Process.Pid)
		return ""
	}
	var decoded <-chan struct{}
	t.Cleanup(func() {
		_ = ask.Close()
		_ = said.Close()
		if decoded != nil {
			select {
			case <-decoded:
			case <-time.After(time.Until(cleanupAt)):
				t.Error("the stage's reply reader did not stop after closing its pipe")
			}
		}
		ended := make(chan error, 1)
		go func() { ended <- stage.Wait() }()
		var err error
		select {
		case err = <-ended:
			if err != nil && !killed.ran && !t.Failed() {
				t.Errorf("the stage ended so: %v\n%s", err, stageLog)
			}
		case <-ctx.Done():
			failed := kill()
			select {
			case err = <-ended:
			case <-time.After(time.Until(cleanupAt)):
				t.Errorf("the stage, PID %d, was not reaped within the case's %s cleanup bound%s: %v\n%s", stage.Process.Pid, pgCollisionCleanupBound, failed, killed.tree, stageLog)
				return
			}
			t.Errorf("the stage had not stopped its server and ended %s after the case began%s; it ended so: %v\n%s", pgCollisionBound, failed, err, stageLog)
		}
		killed.confirmBefore(t, "the stage, which leads a PID namespace of its own,", cleanupAt)
	})
	replies := json.NewDecoder(said)
	read := func(t *testing.T, what string) pgCollisionReply {
		t.Helper()
		var reply pgCollisionReply
		readDone := make(chan struct{})
		decoded = readDone
		var decodeErr error
		go func() {
			defer close(readDone)
			decodeErr = replies.Decode(&reply)
		}()
		select {
		case <-readDone:
			decoded = nil
			if decodeErr != nil || reply.Error != "" {
				t.Fatalf("the stage, on %s: %v %s\n%s", what, decodeErr, reply.Error, stageLog)
			}
		case <-ctx.Done():
			failed := kill()
			t.Fatalf("the stage gave no answer on %s within %s, so the case killed it%s\n%s", what, pgCollisionBound, failed, stageLog)
		}
		return reply
	}
	ready := read(t, "starting the server, planting the role's groups and wrapping its PID numbers")
	t.Logf("the role's namespace holds process groups %v; the stage %s", ready.Planted, ready.Wrapped)
	free := func(pid, after int) bool { return pid > after && !slices.Contains(ready.Planted, pid) }

	grantTargets := ready.Planted[:pgCollisionTrials]
	t.Run("grant_during_reset", func(t *testing.T) {
		for trial := range pgCollisionTrials {
			if _, err := fmt.Fprintln(ask, "grant"); err != nil {
				t.Fatal(err)
			}
			reply := read(t, "resetting the server and forcing a refusal at the template1 grant")
			refused := fmt.Sprintf("[%d] FATAL:  setsid() failed: Operation not permitted", reply.At)
			if !strings.Contains(reply.Log, refused+"\n") {
				t.Logf("reset trial %d missed the planted grant PID %d: %s\n%s", trial+1, reply.At, reply.Started, reply.Log)
				continue
			}
			retries := strings.Count(reply.Log, "trying a fresh connection")
			if !slices.Contains(grantTargets, reply.At) || reply.Started != "" || retries != 1 {
				t.Fatalf("reset at grant PID %d returned %q and logged %d fresh connections, want exit 0 and one retry after %s\n%s",
					reply.At, reply.Started, retries, refused, reply.Log)
			}
			// The check's own connection is a new server process in the stage's wrapped namespace, so
			// gVisor can refuse it as well; the rig's psql helper runs it again only then.
			var answer, said strings.Builder
			err := runPGDiskPSQL(ctx, filepath.Join(pgDiskServerBin(t), "psql"), &answer, &said,
				"-X", "-w", "-tAq", "-c", "select current_database(), has_schema_privilege('legion_test', 'pg_toast', 'usage')", dsn)
			if err != nil || strings.TrimSpace(answer.String()) != "legion_test|t" {
				t.Fatalf("the database made from template1 answered %q, %v: %s, want legion_test|t", answer.String(), err, said.String())
			}
			t.Logf("reset exited 0 after %s and one fresh connection; the database made from template1 answered %s%s",
				refused, strings.TrimSpace(answer.String()), said.String())
			return
		}
		t.Fatalf("no grant reached a planted PID in %d resets; planted PIDs were %v", pgCollisionTrials, grantTargets)
	})
	if t.Failed() {
		return
	}

	trialTargets := ready.Planted[pgCollisionTrials : 3*pgCollisionTrials]
	deadlineTargets := ready.Planted[3*pgCollisionTrials:]

	connect := func(t *testing.T, n int) (reply pgCollisionReply, retries, refused []string) {
		t.Helper()
		if _, err := fmt.Fprintf(ask, "connect %d\n", n); err != nil {
			t.Fatal(err)
		}
		reply = read(t, fmt.Sprintf("connecting at PID %d", n))
		for line := range strings.Lines(reply.Stderr) {
			if strings.Contains(line, "trying a fresh connection") {
				retries = append(retries, strings.TrimSpace(line))
			}
		}
		for line := range strings.Lines(reply.Log) {
			if strings.Contains(line, "FATAL:  setsid() failed: Operation not permitted") {
				refused = append(refused, strings.TrimSpace(line))
			}
		}
		return reply, retries, refused
	}
	start := func(t *testing.T, verb string, n int) (at int, reply pgCollisionReply, children []int, retries []string) {
		t.Helper()
		if _, err := fmt.Fprintf(ask, "%s %d\n", verb, n); err != nil {
			t.Fatal(err)
		}
		reply = read(t, fmt.Sprintf("a group start after the PID numbers up to %d", n-1))
		children = pgCollisionPIDs(pgCollisionStarted, reply.Log)
		for line := range strings.Lines(reply.Log) {
			if strings.Contains(line, "starting a fresh child") {
				retries = append(retries, strings.TrimSpace(line))
			}
		}
		return reply.At, reply, children, retries
	}
	wantEnv := map[string]string{
		TestPGVariable:      TestPGDSN,
		testPGDirVariable:   dir,
		testPGLogVariable:   log,
		testPGFreeVariable:  strconv.FormatUint(pgDiskUnder, 10),
		testPGSizeVariable:  strconv.FormatUint(pgDiskSize, 10),
		testPGFloorVariable: strconv.FormatUint(testPGResetFloor, 10),
	}
	child := func(reply pgCollisionReply, children []int) string {
		var faults []string
		if !reply.Watched || len(children) != 1 || !slices.Equal(reply.Held, children) {
			faults = append(faults, fmt.Sprintf("the launcher's PID guard held %v while the child waited (the child said it waits: %v), want the child %v alone", reply.Held, reply.Watched, children))
		}
		if len(reply.Kept) != 0 {
			faults = append(faults, fmt.Sprintf("the guard still held %v after the run returned, want none", reply.Kept))
		}
		said := map[string]string{}
		for _, line := range pgCollisionEnvLine.FindAllStringSubmatch(reply.Log, -1) {
			said[line[1]] = line[2]
		}
		for _, name := range pgCollisionChildEnv {
			if said[name] != wantEnv[name] {
				faults = append(faults, fmt.Sprintf("the child's %s was %q, want %q", name, said[name], wantEnv[name]))
			}
		}
		return strings.Join(faults, "; ")
	}

	var connectionReached, startReached bool
	for trial := range pgCollisionTrials {
		g, h := trialTargets[2*trial], trialTargets[2*trial+1]
		if !connectionReached {
			reply, retries, refused := connect(t, g)
			if slices.ContainsFunc(refused, func(line string) bool { return strings.Contains(line, "["+strconv.Itoa(g)+"]") }) {
				connectionReached = true
				if reply.At != g || reply.Exit != 0 || !free(reply.Backend, g) || len(retries) != 1 || !strings.Contains(retries[0], "server closed the connection unexpectedly") {
					t.Errorf("the server process %d, whose number a role's process group holds, was refused a session (%q); the connection exited %d with the server process %d, want exit 0 from a fresh server process after %d that no role's group holds, after one retry line that names the closed connection\n%s",
						g, refused, reply.Exit, reply.Backend, g, reply.Stderr)
				} else {
					t.Logf("a connection refused at PID %d succeeded on backend %d after one retry", g, reply.Backend)
				}
			} else {
				t.Logf("trial %d: no server process got the planted number %d (the connection's was %d, exit %d, refused %q): a process the case did not start took a number in between", trial+1, g, reply.Backend, reply.Exit, refused)
			}
		}
		firstFree := g + pgCollisionFree
		reply, retries, refused := connect(t, firstFree)
		if reply.Exit != 0 || len(retries) != 0 || len(refused) != 0 || !free(reply.Backend, firstFree-1) {
			t.Errorf("a connection aimed at free PID %d exited %d with server process %d and refusals %q, want exit 0 from a fresh server process at or after %d that no role's group holds, with no retry and no refusal\n%s",
				firstFree, reply.Exit, reply.Backend, refused, firstFree, reply.Stderr)
		}

		if !startReached {
			at, reply, children, retries := start(t, "start", h)
			if len(retries) > 0 || strings.Contains(reply.Started, "operation not permitted") {
				startReached = true
				fault := child(reply, children)
				if reply.Started != "" || len(retries) != 1 || !strings.Contains(retries[0], "on attempt 1 of 3; starting a fresh child") ||
					len(children) != 1 || !free(children[0], h) || fault != "" {
					t.Errorf("a group start after the PID number %d, whose child was to get the number %d that a role's process group holds, returned %q with the children %v (%s) and logged:\n%s\nwant one retry line and one fresh child after %d that no role's group holds, which got the reset's environment and which the launcher's PID guard held while it ran and forgot once it ended",
						at, h, reply.Started, children, fault, reply.Log, h)
				}
			} else {
				t.Logf("trial %d: the group start's child did not get the planted number %d (log %q): a process the case did not start took a number in between", trial+1, h, reply.Log)
			}
		}
		at, reply, children, retries := start(t, "start", h+pgCollisionFree)
		if fault := child(reply, children); reply.Started != "" || len(retries) != 0 || len(children) != 1 || !free(children[0], at) || fault != "" {
			t.Errorf("a group start after the PID number %d, which no role's group holds, returned %q with the children %v (%s) and logged:\n%s\nwant one fresh child that no role's group holds, started with no retry, which got the reset's environment and which the launcher's PID guard held while it ran and forgot once it ended",
				at, reply.Started, children, fault, reply.Log)
		}
		if connectionReached && startReached {
			break
		}
	}
	if !connectionReached || !startReached {
		t.Fatalf("in %d trials, a server process reached a planted number: %v; a group start's child did: %v; the case never reached what it checks\n%s", pgCollisionTrials, connectionReached, startReached, stageLog)
	}

	t.Run("deadline_after_refused_reset_start", func(t *testing.T) {
		for trial, target := range deadlineTargets {
			at, reply, children, retries := start(t, "deadline", target)
			if len(retries) == 0 && !strings.Contains(reply.Started, "operation not permitted") {
				if !strings.Contains(reply.Started, "did not finish within "+pgCollisionResetBound.String()) {
					t.Fatalf("the deadline trial at PID %d, whose child stalls, returned %q, want its timeout\n%s", target, reply.Started, reply.Log)
				}
				t.Logf("deadline trial %d missed the planted PID %d after %d (child %v)", trial+1, target, at, children)
				continue
			}
			descendants := pgCollisionPIDs(pgCollisionDescendant, reply.Log)
			if len(retries) != 1 || len(children) != 1 || !free(children[0], target) || len(descendants) != 1 ||
				!strings.Contains(reply.Started, "did not finish within "+pgCollisionResetBound.String()) ||
				len(reply.Alive) != 0 || len(reply.Kept) != 0 {
				t.Fatalf("reset after refusal at PID %d returned %q with child %v, descendant %v, live PIDs %v and guard %v; want a timeout after one retry, both processes gone and an empty guard\n%s",
					target, reply.Started, children, descendants, reply.Alive, reply.Kept, reply.Log)
			}
			if difference := reply.Elapsed - pgCollisionResetBound; difference < 0 || difference > pgCollisionResetSlack {
				t.Fatalf("reset after a %s delay and refusal at PID %d returned after %s, want the original %s deadline with at most %s slack",
					pgCollisionStartDelay, target, reply.Elapsed, pgCollisionResetBound, pgCollisionResetSlack)
			}
			t.Logf("after a %s delay and refusal at PID %d, reset returned after %s (original deadline %s); child %d and descendant %d are gone and the guard is empty",
				pgCollisionStartDelay, target, reply.Elapsed, pgCollisionResetBound, children[0], descendants[0])
			return
		}
		t.Fatalf("no reset start reached a planted PID in %d trials; planted PIDs were %v", len(deadlineTargets), deadlineTargets)
	})
}

func pgCollisionThread() int {
	tid := make(chan int)
	go func() {
		runtime.LockOSThread()
		tid <- unix.Gettid()
	}()
	return <-tid
}

func pgCollisionPosition(n int) (int, error) {
	out, err := exec.Command("/bin/sh", "-c", pgCollisionStep, "step", strconv.Itoa(n)).Output()
	if err != nil {
		return 0, fmt.Errorf("take the PID numbers up to %d: %w", n-1, err)
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

func pgCollisionStage() {
	out := json.NewEncoder(os.Stdout)
	fail := func(format string, args ...any) {
		_ = out.Encode(pgCollisionReply{Error: fmt.Sprintf(format, args...)})
		os.Exit(1)
	}
	var plan pgCollisionPlan
	if err := json.Unmarshal([]byte(os.Getenv(pgCollisionStageEnv)), &plan); err != nil {
		fail("read the plan: %v", err)
	}
	if err := privateMounts(); err != nil {
		fail("make the stage's mounts private: %v", err)
	}
	if err := mountProc("/proc"); err != nil {
		fail("mount the stage's /proc: %v", err)
	}
	env := slices.DeleteFunc(os.Environ(), func(pair string) bool { return strings.HasPrefix(pair, pgCollisionStageEnv+"=") })
	pgEnv := mergeEnv(env, plan.Env)
	dsn := ""
	for _, pair := range pgEnv {
		if value, ok := strings.CutPrefix(pair, TestPGVariable+"="); ok {
			dsn = value
		}
	}
	script := func(command string) error {
		cmd := exec.Command(plan.Script, command)
		cmd.Env = pgEnv
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s %s: %w: %s", testPGProgram, command, err, output)
		}
		return nil
	}
	if err := script("ensure"); err != nil {
		fail("%v", err)
	}
	defer func() { _ = script("stop") }()
	said, err := exec.Command("/bin/sh", "-c", "echo $$").Output()
	if err != nil {
		fail("read the stage's next PID: %v", err)
	}
	next, err := strconv.Atoi(strings.TrimSpace(string(said)))
	if err != nil {
		fail("read the stage's next PID: %v", err)
	}
	base := next + 64
	var targets []string
	target := base
	for range pgCollisionTrials {
		target += pgCollisionGrantSpacing
		targets = append(targets, strconv.Itoa(target))
	}
	target += pgCollisionGrantSpacing
	for range 3 * pgCollisionTrials {
		targets = append(targets, strconv.Itoa(target))
		target += pgCollisionSpacing / 2
	}
	for beyond := target + pgCollisionSpacing; pgCollisionThread() < beyond; {
	}
	attr, err := roleNamespaceAttr(false)
	if err != nil {
		fail("%v", err)
	}
	attr.UidMappings, attr.GidMappings = nil, nil
	args := append([]string{"-c", pgCollisionPlant, "plant", plan.Self}, targets...)
	role := exec.Command("/bin/sh", args...)
	role.SysProcAttr = attr
	role.Env = append(slices.Clone(env), pgCollisionHolderEnv+"=1")
	role.Stderr = os.Stderr
	held, err := role.StdoutPipe()
	if err != nil {
		fail("%v", err)
	}
	if err := role.Start(); err != nil {
		fail("start the role's namespace: %v", err)
	}
	defer func() {
		_ = role.Process.Kill()
		_ = role.Wait()
	}()
	lines := bufio.NewScanner(held)
	var planted []int
	for len(planted) < len(targets) && lines.Scan() {
		var pid, group int
		if _, err := fmt.Sscanf(lines.Text(), "held %d %d", &pid, &group); err != nil || pid != group {
			fail("the role's namespace said %q, want a holder's PID and its own process group", lines.Text())
		}
		planted = append(planted, pid)
	}
	slices.Sort(planted)
	if len(planted) != len(targets) {
		fail("the role's namespace holds the process groups %v, want %d", planted, len(targets))
	}
	for i := 1; i < len(planted); i++ {
		if planted[i]-planted[i-1] <= pgCollisionFree {
			fail("the role's namespace holds the process groups %v, closer than %d apart", planted, pgCollisionFree+1)
		}
	}
	started, threads, highest, wrapped := time.Now(), 0, 0, false
	for {
		tid := pgCollisionThread()
		threads++
		highest = max(highest, tid)
		wrapped = wrapped || highest > 1<<16-4096 && tid < 4096
		if wrapped && tid >= base-pgCollisionSpacing/2 && tid < base {
			break
		}
		if threads > 1<<18 {
			fail("%d threads did not wrap the stage's PID numbers: the highest was %d", threads, highest)
		}
	}
	if err := out.Encode(pgCollisionReply{Planted: planted, Wrapped: fmt.Sprintf("wrapped its PID numbers in %d threads and %s", threads, time.Since(started).Round(time.Millisecond))}); err != nil {
		fail("%v", err)
	}
	commands := bufio.NewScanner(os.Stdin)
	for gate := 0; commands.Scan(); gate++ {
		verb, number, _ := strings.Cut(commands.Text(), " ")
		var reply pgCollisionReply
		if verb == "grant" {
			reply, err = pgCollisionGrant(plan, pgEnv, planted[:pgCollisionTrials], gate)
			if err != nil {
				fail("%v", err)
			}
		} else {
			n, err := strconv.Atoi(number)
			if err != nil {
				fail("the command %q", commands.Text())
			}
			switch verb {
			case "connect":
				reply, err = pgCollisionConnect(plan, dsn, n, gate)
				if err != nil {
					fail("connect at PID %d: %v", n, err)
				}
			case "start", "deadline":
				gatePath := filepath.Join(plan.Gates, strconv.Itoa(gate))
				start, err := pgCollisionStart(plan, gatePath, verb == "deadline")
				if err != nil {
					fail("%v", err)
				}
				at, err := pgCollisionPosition(n)
				if err != nil {
					fail("%v", err)
				}
				reply = start()
				reply.At = at
			default:
				fail("the command %q", commands.Text())
			}
		}
		if err := out.Encode(reply); err != nil {
			fail("%v", err)
		}
	}
}

func pgCollisionGrant(plan pgCollisionPlan, env []string, targets []int, trial int) (pgCollisionReply, error) {
	reset := resetRun(pgDiskUnder, pgDiskSize)
	vars, mark, err := pgCollisionWrap(plan, targets, trial, "grant usage on schema pg_toast to legion_test")
	if err != nil {
		return pgCollisionReply{}, err
	}
	path := ""
	for _, pair := range env {
		if value, ok := strings.CutPrefix(pair, "PATH="); ok {
			path = value
		}
	}
	cmd := exec.Command(plan.Script, reset.command)
	cmd.Env = mergeEnv(mergeEnv(env, reset.env), append(vars, "PATH="+plan.Gates+string(os.PathListSeparator)+path))
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	reply := pgCollisionReply{Stderr: stderr.String()}
	if exited := (*exec.ExitError)(nil); errors.As(err, &exited) {
		reply.Exit = exited.ExitCode()
		reply.Started = fmt.Sprintf("%v: %s%s", err, stdout.String(), reply.Stderr)
	} else if err != nil {
		return reply, err
	}
	return pgCollisionMarked(plan, mark, reply)
}

// pgCollisionConnect connects as the rig's own psql does, through runPGDiskPSQL. That helper runs its
// program in the stage's own environment, so env(1) hands the wrapper its parameters.
func pgCollisionConnect(plan pgCollisionPlan, dsn string, target, trial int) (pgCollisionReply, error) {
	const sql = "select pg_backend_pid()"
	vars, mark, err := pgCollisionWrap(plan, []int{target}, trial, sql)
	if err != nil {
		return pgCollisionReply{}, err
	}
	args := append(vars, testPGLogVariable+"="+testPGLog(plan.RolesDir), filepath.Join(plan.Gates, "psql"), "-X", "-w", "-tAq", "-c", sql, dsn)
	var stdout, stderr strings.Builder
	err = runPGDiskPSQL(context.Background(), "env", &stdout, &stderr, args...)
	reply := pgCollisionReply{Stderr: stderr.String()}
	if exited := (*exec.ExitError)(nil); errors.As(err, &exited) {
		reply.Exit = exited.ExitCode()
		reply.Started = fmt.Sprintf("%v: %s%s", err, stdout.String(), reply.Stderr)
	} else if err != nil {
		return reply, err
	} else if reply.Backend, err = strconv.Atoi(strings.TrimSpace(stdout.String())); err != nil {
		return reply, fmt.Errorf("read the backend PID from %q: %w", stdout.String(), err)
	}
	return pgCollisionMarked(plan, mark, reply)
}

// pgCollisionWrap writes the psql wrapper that positions the stage's next PID at the first target
// above its own, once per trial, and returns its parameters and the trial's mark file.
func pgCollisionWrap(plan pgCollisionPlan, targets []int, trial int, sql string) ([]string, string, error) {
	if err := testexec.WriteFile(filepath.Join(plan.Gates, "psql"), []byte(pgCollisionPSQL), 0o755); err != nil {
		return nil, "", err
	}
	mark := filepath.Join(plan.Gates, fmt.Sprintf("client-%d", trial))
	pids := make([]string, 0, len(targets))
	for _, target := range targets {
		pids = append(pids, strconv.Itoa(target))
	}
	return []string{
		"PG_COLLISION_PSQL=" + plan.PSQL,
		"PG_COLLISION_SQL=" + sql,
		"PG_COLLISION_PIDS=" + strings.Join(pids, " "),
		"PG_COLLISION_MARK=" + mark,
	}, mark, nil
}

func pgCollisionMarked(plan pgCollisionPlan, mark string, reply pgCollisionReply) (pgCollisionReply, error) {
	record, err := os.ReadFile(mark)
	if errors.Is(err, os.ErrNotExist) {
		return reply, nil
	}
	if err != nil {
		return reply, err
	}
	var offset int
	if _, err := fmt.Sscanf(string(record), "%d %d", &reply.At, &offset); err != nil {
		return reply, fmt.Errorf("read the client's target PID and server log offset from %q: %w", record, err)
	}
	written, err := os.ReadFile(testPGLog(plan.RolesDir))
	if err != nil {
		return reply, err
	}
	if offset < 0 || offset > len(written) {
		return reply, fmt.Errorf("the client's server log offset was %d, with %d bytes in the log", offset, len(written))
	}
	reply.Log = string(written[offset:])
	return reply, nil
}

func pgCollisionPIDs(pattern *regexp.Regexp, log string) []int {
	var pids []int
	for _, match := range pattern.FindAllStringSubmatch(log, -1) {
		pid, _ := strconv.Atoi(match[1])
		pids = append(pids, pid)
	}
	return pids
}

func pgCollisionStillPresent(pid int) bool {
	end := time.Now().Add(500 * time.Millisecond)
	for {
		_, _ = unix.Wait4(pid, nil, unix.WNOHANG, nil)
		if errors.Is(unix.Kill(pid, 0), unix.ESRCH) {
			return false
		}
		if !time.Now().Before(end) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type pgCollisionStartContext struct {
	context.Context
	pause func()
}

func (c pgCollisionStartContext) Deadline() (time.Time, bool) {
	c.pause()
	return c.Context.Deadline()
}

func pgCollisionStart(plan pgCollisionPlan, gate string, stall bool) (func() pgCollisionReply, error) {
	if err := unix.Mkfifo(gate, 0o600); err != nil {
		return nil, fmt.Errorf("make the gate %s: %w", gate, err)
	}
	release, err := os.OpenFile(gate, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open the gate %s: %w", gate, err)
	}
	cfg := Config{RolesDir: plan.RolesDir}
	cfg.testPG = testPGConfig{program: plan.Starter, env: []string{pgCollisionGateEnv + "=" + gate}}
	log, guard := &lockedBuffer{}, &pidGuard{}
	waiting, ended, watched := make(chan struct{}, 1), make(chan struct{}), make(chan []int, 1)
	bound := testPGBound
	var ctx = context.Background()
	if stall {
		bound = pgCollisionResetBound
		ctx = pgCollisionStartContext{Context: ctx, pause: sync.OnceFunc(func() { time.Sleep(pgCollisionStartDelay) })}
	}
	go func() {
		defer close(watched)
		select {
		case <-waiting:
			watched <- pgGuardHeld(guard)
			word := "go\n"
			if stall {
				word = "stall\n"
			}
			_, _ = release.WriteString(word)
		case <-ended:
		}
	}()
	return func() pgCollisionReply {
		var reply pgCollisionReply
		began := time.Now()
		run := resetRun(pgDiskUnder, pgDiskSize)
		run.bound = bound
		if err := runTestPG(ctx, cfg, &roleLog{stdout: pgCollisionChildLog{log: log, waiting: waiting}, stderr: log}, guard, run); err != nil {
			reply.Started = err.Error()
		}
		reply.Elapsed = time.Since(began)
		close(ended)
		reply.Held, reply.Watched = <-watched
		reply.Kept = pgGuardHeld(guard)
		reply.Log = log.String()
		if stall {
			pids := append(pgCollisionPIDs(pgCollisionStarted, reply.Log), pgCollisionPIDs(pgCollisionDescendant, reply.Log)...)
			for _, pid := range pids {
				if pgCollisionStillPresent(pid) {
					reply.Alive = append(reply.Alive, pid)
				}
			}
		}
		_ = release.Close()
		_ = os.Remove(gate)
		return reply
	}, nil
}

type pgCollisionChildLog struct {
	log     *lockedBuffer
	waiting chan<- struct{}
}

func (l pgCollisionChildLog) Write(p []byte) (int, error) {
	n, err := l.log.Write(p)
	if bytes.Contains(p, []byte(testPGProgram+": waiting ")) {
		select {
		case l.waiting <- struct{}{}:
		default:
		}
	}
	return n, err
}

func pgGuardHeld(guard *pidGuard) []int {
	guard.mu.Lock()
	defer guard.mu.Unlock()
	return slices.Sorted(maps.Keys(guard.pids))
}

func pgCollisionHolder() {
	if err := syscall.Setpgid(0, 0); err != nil {
		fmt.Printf("setpgid: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("held %d %d\n", os.Getpid(), syscall.Getpgrp())
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	<-stop
}

type pgProc struct {
	pid         int
	comm, start string
}

func (p pgProc) String() string { return strconv.Itoa(p.pid) + " " + p.comm }

func pgReadProc(pid int) (proc pgProc, parent int, state string, ok bool) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return proc, 0, "", false
	}
	open, closing := bytes.IndexByte(stat, '('), bytes.LastIndexByte(stat, ')')
	if open < 0 || closing < open {
		return proc, 0, "", false
	}
	fields := strings.Fields(string(stat[closing+1:]))
	if len(fields) < 20 {
		return proc, 0, "", false
	}
	parent, _ = strconv.Atoi(fields[1])
	return pgProc{pid: pid, comm: string(stat[open+1 : closing]), start: fields[19]}, parent, fields[0], true
}

func requireRoleNamespacesBy(ctx context.Context, t *testing.T) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if refusal := probeRoleNamespaces(ctx, t, self, t.TempDir()); refusal != "" {
		if ctx.Err() != nil {
			t.Fatalf("%s; the case's deadline stopped the probe", refusal)
		}
		skipOutsideCI(t, "%s", refusal)
	}
}

func pgProcessTree(root int) ([]pgProc, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("list /proc: %w", err)
	}
	procs, children := map[int]pgProc{}, map[int][]int{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if proc, parent, _, ok := pgReadProc(pid); ok {
			procs[pid] = proc
			children[parent] = append(children[parent], pid)
		}
	}
	var tree []pgProc
	for next := []int{root}; len(next) > 0; next = next[1:] {
		if proc, ok := procs[next[0]]; ok {
			tree = append(tree, proc)
		}
		next = append(next, children[next[0]]...)
	}
	return tree, nil
}

func pgRunning(procs []pgProc, mnt string) ([]pgProc, error) {
	seen := map[int]bool{}
	var left []pgProc
	for _, proc := range procs {
		if now, _, state, ok := pgReadProc(proc.pid); ok && now.start == proc.start && state != "Z" && state != "X" {
			seen[proc.pid] = true
			left = append(left, now)
		}
	}
	if own, _ := os.Readlink("/proc/self/ns/mnt"); mnt == "" || mnt == own {
		return left, nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return left, fmt.Errorf("list /proc for the processes of mount namespace %s: %w", mnt, err)
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || seen[pid] {
			continue
		}
		if ns, err := os.Readlink(filepath.Join("/proc", entry.Name(), "ns", "mnt")); err != nil || ns != mnt {
			continue
		}
		if now, _, state, ok := pgReadProc(pid); ok && state != "Z" && state != "X" {
			left = append(left, now)
		}
	}
	return left, nil
}

type pgKill struct {
	ran    bool
	tree   []pgProc
	scan   error
	mnt    string
	unread string
}

func (k *pgKill) confirmBefore(t *testing.T, what string, deadline time.Time) {
	t.Helper()
	if !k.ran {
		return
	}
	t.Logf("%s outlived the case's deadline, so the case killed it, then listed the processes it had started that were still there: %v", what, k.tree)
	if k.scan != nil {
		t.Errorf("%s: the list of its processes is incomplete: %v", what, k.scan)
	}
	if k.mnt == "" {
		t.Errorf("%s: %s, so no process of its that left the list can be found", what, k.unread)
	}
	left, err := pgRunning(k.tree, k.mnt)
	for (len(left) > 0 || err != nil) && time.Now().Before(deadline) {
		time.Sleep(min(50*time.Millisecond, time.Until(deadline)))
		left, err = pgRunning(k.tree, k.mnt)
	}
	if err != nil {
		t.Errorf("%s: whether its processes still ran at the cleanup deadline is unknown: %v", what, err)
	}
	if len(left) > 0 {
		t.Errorf("%s: %v still ran at the cleanup deadline", what, left)
	}
}
