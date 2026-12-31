package agentsession_test

import (
	"encoding/json"
	"errors"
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

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
)

const (
	roleVar   = "AGENTSESSION_TEST_ROLE"
	binaryVar = "AGENTSESSION_TEST_BINARY"
	underVar  = "AGENTSESSION_TEST_UNDER"

	noNamespaceExit = 3
)

type report struct {
	PID             int
	PPID            int
	Under           int
	Processes       []agentsession.Process
	Err             string
	Agent           bool
	Session         string
	UnknownIdentity bool
	Harness         agentsession.Harness
	HarnessPID      int
	NSpid           []string
}

func TestMain(m *testing.M) {
	if role := os.Getenv(roleVar); role != "" {
		os.Exit(helper(role))
	}
	os.Exit(m.Run())
}

func helper(role string) int {
	switch role {
	case "report":
		return writeReport(0)
	case "parent", "parent-of-a-namespace":
		child := exec.Command(os.Getenv(binaryVar))
		child.Env = append(os.Environ(), roleVar+"=report")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if role == "parent-of-a-namespace" {
			child.SysProcAttr = &syscall.SysProcAttr{
				Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID,
				UidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
				GidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
			}
		}
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			if child.SysProcAttr != nil {
				return noNamespaceExit
			}
			return 1
		}
		if err := child.Wait(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "orphaning":
		child := exec.Command(os.Getenv(binaryVar))
		child.Env = append(os.Environ(), roleVar+"=orphan", underVar+"="+strconv.Itoa(os.Getpid()))
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "orphan":
		under, _ := strconv.Atoi(os.Getenv(underVar))
		for deadline := time.Now().Add(20 * time.Second); os.Getppid() == under; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				fmt.Fprintln(os.Stderr, "the orphan's parent did not exit")
				return 1
			}
		}
		return writeReport(under)
	}
	fmt.Fprintln(os.Stderr, "unknown role", role)
	return 2
}

func writeReport(under int) int {
	processes, err := agentsession.ProcessAncestry()
	r := report{PID: os.Getpid(), PPID: os.Getppid(), Under: under, Processes: processes}
	if err != nil {
		r.Err = err.Error()
	}
	d := agentsession.Detect(os.LookupEnv, func() ([]agentsession.Process, error) { return processes, err })
	r.Agent, r.Session, r.UnknownIdentity, r.Harness, r.HarnessPID = d.Agent, d.Session, d.UnknownIdentity, d.Harness, d.HarnessPID
	if status, err := os.ReadFile("/proc/self/status"); err == nil {
		for line := range strings.Lines(string(status)) {
			if ids, ok := strings.CutPrefix(line, "NSpid:"); ok {
				r.NSpid = strings.Fields(ids)
			}
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		return 1
	}
	return 0
}

var sessionVars = []string{
	"ENVOY_AGENT_SOCKET", "ENVOY_AGENT_SOCKET_KIND", "ENVOY_SESSION_ID", "OMP_SESSION_ID", "AGENT_SESSION_OMP_ID",
	"CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "DISPATCH_SESSION_ID", "OMPCODE", "CLAUDECODE",
}

func childEnv(more ...string) []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(sessionVars, name) || name == roleVar || name == binaryVar || name == underVar
	})
	return append(env, more...)
}

func harnessComm(pid int) (string, bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	comm := strings.TrimSuffix(string(data), "\n")
	exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	d := agentsession.Detect(nil, agentsessiontest.Case{Processes: []agentsession.Process{{PID: pid, Comm: comm, Exe: exe}}}.Ancestry())
	return comm, err == nil && d.Harness != ""
}

func runAs(t *testing.T, role string) (report, int) {
	t.Helper()
	return runUnder(t, "omp", role, "OMP_SESSION_ID="+agentsessiontest.SessionA, "OMPCODE=1")
}

func runUnder(t *testing.T, name, role string, env ...string) (report, int) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	harness := filepath.Join(t.TempDir(), name)
	if err := os.Symlink(self, harness); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(harness)
	cmd.Env = childEnv(append([]string{roleVar + "=" + role, binaryVar + "=" + self}, env...)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if role == "parent-of-a-namespace" && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == noNamespaceExit {
		t.Skipf("this system starts no process in a user and PID namespace of its own: %s", strings.TrimSpace(stderr.String()))
	}
	if err != nil {
		t.Fatalf("%s as %s: %v, stderr %q", harness, role, err, stderr.String())
	}
	var r report
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("report %q: %v", out, err)
	}
	return r, cmd.Process.Pid
}

func TestThisProcesssOwnAncestry(t *testing.T) {
	t.Parallel()
	got, err := agentsession.ProcessAncestry()
	nested := errors.Is(err, agentsession.ErrNestedPIDNamespace)
	if (err != nil && !nested) || len(got) == 0 {
		t.Fatalf("ProcessAncestry = %+v, %v; want this process's ancestors", got, err)
	}
	if got[0].PID != os.Getppid() || got[len(got)-1].PID != 1 {
		t.Errorf("ancestry %+v; want it to start at the parent %d and end at process 1", got, os.Getppid())
	}
	under := ""
	for _, p := range got {
		comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", p.PID))
		if err == nil && p.Comm != strings.TrimSuffix(string(comm), "\n") {
			t.Errorf("process %d has comm %q, want /proc/%d/comm's %q", p.PID, p.Comm, p.PID, comm)
		}
		if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", p.PID)); err == nil && p.Exe != exe {
			t.Errorf("process %d has exe %q, want %q", p.PID, p.Exe, exe)
		}
		if _, harness := harnessComm(p.PID); harness && under == "" {
			under = fmt.Sprintf("%s (pid %d)", p.Comm, p.PID)
		}
	}
	t.Logf("this test's ancestry: %+v (error %v)", got, err)
	if under != "" {
		t.Skipf("this test runs under the harness %s, so its own ancestry has one", under)
	}
	env := agentsessiontest.Case{Env: map[string]string{"OMP_SESSION_ID": agentsessiontest.SessionA, "DISPATCH_SESSION_ID": agentsessiontest.SessionB}}
	d := agentsession.Detect(env.Lookup(), agentsession.ProcessAncestry)
	if nested {
		if !d.Agent || !d.UnknownIdentity || d.Session != "" || d.Harness != "" || !errors.Is(d.AncestryErr, agentsession.ErrNestedPIDNamespace) {
			t.Fatalf("Detect under go test in a nested PID namespace = %+v; want an agent session of unknown identity: no harness was found and OMP_SESSION_ID is set", d)
		}
		return
	}
	if d.Agent || d.Session != "" || d.Harness != "" || d.AncestryErr != nil {
		t.Fatalf("Detect under go test = %+v; want no agent and no session: no harness is an ancestor", d)
	}
}

func TestAChildOfAProcessNamedOmpIsInItsSession(t *testing.T) {
	t.Parallel()
	r, harnessPID := runAs(t, "parent")
	if len(r.Processes) == 0 || r.Processes[0].PID != harnessPID {
		t.Fatalf("the child's ancestry %+v (error %q) does not start at the process %d that ran it", r.Processes, r.Err, harnessPID)
	}
	t.Logf("the harness process as read: %+v", r.Processes[0])
	if r.Processes[0].Comm != "omp" {
		t.Skipf("this kernel names the process that ran a file named omp %q, so no process here can be named omp", r.Processes[0].Comm)
	}
	if !r.Agent || r.Session != agentsessiontest.SessionA || r.Harness != agentsession.OhMyPi || r.HarnessPID != harnessPID {
		t.Fatalf("the child decided agent %t, session %q, harness %q (pid %d); want an agent in session %s under omp (pid %d)",
			r.Agent, r.Session, r.Harness, r.HarnessPID, agentsessiontest.SessionA, harnessPID)
	}
}

func TestAChildOfCodexsEarlyNativeBinaryIsInItsSession(t *testing.T) {
	t.Parallel()
	r, harnessPID := runUnder(t, "codex-x86_64-unknown-linux-musl", "parent", "CODEX_THREAD_ID="+agentsessiontest.SessionB)
	if len(r.Processes) == 0 || r.Processes[0].PID != harnessPID {
		t.Fatalf("the child's ancestry %+v (error %q) does not start at the process %d that ran it", r.Processes, r.Err, harnessPID)
	}
	t.Logf("the harness process as read: %+v", r.Processes[0])
	if !r.Agent || r.Session != agentsessiontest.SessionB || r.Harness != agentsession.Codex || r.HarnessPID != harnessPID {
		t.Fatalf("under %+v the child decided agent %t, session %q, harness %q (pid %d); want an agent in session %s under codex (pid %d)",
			r.Processes[0], r.Agent, r.Session, r.Harness, r.HarnessPID, agentsessiontest.SessionB, harnessPID)
	}
}

func TestAChildInAPIDNamespaceOfItsOwnIsInItsHarnesssSession(t *testing.T) {
	t.Parallel()
	r, harnessPID := runUnder(t, "codex", "parent-of-a-namespace", "CODEX_THREAD_ID="+agentsessiontest.SessionB)
	t.Logf("the child's parent in its own PID namespace is %d, its NSpid %q; its ancestry as read: %+v (error %q)", r.PPID, r.NSpid, r.Processes, r.Err)
	if r.PPID == harnessPID {
		t.Fatalf("the child names its parent %d, the harness's process id here: it runs in no PID namespace of its own", r.PPID)
	}
	if len(r.Processes) == 0 || r.Processes[0].PID != harnessPID {
		t.Fatalf("the child's ancestry %+v (error %q) does not start at the process %d that ran it", r.Processes, r.Err, harnessPID)
	}
	if len(r.NSpid) > 1 && !strings.Contains(r.Err, agentsession.ErrNestedPIDNamespace.Error()) {
		t.Errorf("the child's ancestry error %q does not say it runs in a nested PID namespace (NSpid %q)", r.Err, r.NSpid)
	}
	if !r.Agent || r.Session != agentsessiontest.SessionB || r.UnknownIdentity || r.Harness != agentsession.Codex || r.HarnessPID != harnessPID {
		t.Fatalf("the child decided agent %t, session %q, unknown identity %t, harness %q (pid %d); want an agent in session %s under codex (pid %d)",
			r.Agent, r.Session, r.UnknownIdentity, r.Harness, r.HarnessPID, agentsessiontest.SessionB, harnessPID)
	}
}

func TestAChildInANestedPIDNamespaceWithNoHarnessHasAnUnknownIdentity(t *testing.T) {
	t.Parallel()
	r, parentPID := runUnder(t, "unshare", "parent-of-a-namespace", "OMP_SESSION_ID="+agentsessiontest.SessionA)
	t.Logf("the child's parent in its own PID namespace is %d, its NSpid %q; its ancestry as read: %+v (error %q)", r.PPID, r.NSpid, r.Processes, r.Err)
	if r.PPID == parentPID {
		t.Fatalf("the child names its parent %d, the parent's process id here: it runs in no PID namespace of its own", r.PPID)
	}
	for _, p := range r.Processes {
		if _, harness := harnessComm(p.PID); harness {
			t.Skipf("the child's ancestry holds the harness %s (pid %d), which decides its session", p.Comm, p.PID)
		}
	}
	if len(r.NSpid) < 2 {
		t.Skipf("the child's /proc/self/status gives NSpid %q, not two ids, so this system shows no process that it runs in a nested PID namespace", r.NSpid)
	}
	if !strings.Contains(r.Err, agentsession.ErrNestedPIDNamespace.Error()) || !strings.Contains(r.Err, "NSpid "+strings.Join(r.NSpid, " ")) {
		t.Errorf("the child's ancestry error %q does not say it runs in a nested PID namespace (NSpid %q)", r.Err, r.NSpid)
	}
	if !r.Agent || !r.UnknownIdentity || r.Session != "" || r.Harness != "" {
		t.Fatalf("the child decided agent %t, session %q, unknown identity %t, harness %q; want an agent session of unknown identity: OMP_SESSION_ID is set and the walk from a nested PID namespace found no harness",
			r.Agent, r.Session, r.UnknownIdentity, r.Harness)
	}
}

func TestAProcessThatOutlivesItsHarnessIsNotInItsSession(t *testing.T) {
	t.Parallel()
	r, harnessPID := runAs(t, "orphaning")
	if r.Under != harnessPID {
		t.Fatalf("the orphan was under %d, want the process %d named omp", r.Under, harnessPID)
	}
	t.Logf("the orphan's ancestry after its parent exited: %+v", r.Processes)
	if r.Err != "" || len(r.Processes) == 0 {
		t.Fatalf("the orphan read its ancestry as %+v, %q; want it read", r.Processes, r.Err)
	}
	if slices.ContainsFunc(r.Processes, func(p agentsession.Process) bool { return p.PID == harnessPID }) || r.HarnessPID == harnessPID {
		t.Fatalf("the orphan's ancestry %+v still holds the exited process %d (harness %q pid %d)", r.Processes, harnessPID, r.Harness, r.HarnessPID)
	}
	for _, p := range r.Processes {
		if _, harness := harnessComm(p.PID); harness {
			t.Skipf("the orphan's new ancestry holds the harness %s (pid %d), so it is in that one's session", p.Comm, p.PID)
		}
	}
	if r.Agent || r.Session != "" || r.Harness != "" {
		t.Fatalf("the orphan decided agent %t, session %q, harness %q; want no agent and no session once its harness exited", r.Agent, r.Session, r.Harness)
	}
}
