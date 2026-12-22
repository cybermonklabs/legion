// packages/envoy/internal/cipher/helper/servicebroker_test.go
//go:build linux

package helper

import (
	"bufio"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/testwait"
)

// underBroker is a services entry of startBrokerTree for a service whose OMP_SERVICE_REQUESTER
// names a process that itself runs under the broker: a `sleep` the broker starts first, with the
// broker's own environment, whose OMP_SERVICE_REQUESTER names the launcher, as an omp run as the
// launcher's service starts with the launcher's value.
const underBroker = "@under-broker"

// inherited is a services entry of startBrokerTree for a process the broker starts with its own
// environment, as it starts omp's own daemons: its OMP_SERVICE_REQUESTER is the broker's, which
// names the launcher that started the broker (omp's brokerEnvFromParent starts the broker with the
// environment of the omp that starts it, where `agent-secrets register --exec` set it).
const inherited = "@inherited"

// brokerTree is the processes of one session root running omp's service broker, which it started:
// the launcher, an `sh` the test registers as that session's root; a stand-in for the broker as
// its child — a copy of sh named `omp`, run as `omp __omp_worker_daemon_broker` from a directory
// where that name is the script it reads — with services, one `sleep` child of the broker per
// entry; and plain, a `sleep` child of the launcher outside the broker. A services entry is the
// variable assignments its service starts with (`OMP_SERVICE_REQUESTER=…`), "" for a service with
// neither OMP_SERVICE_REQUESTER nor OMP_SESSION_ID, underBroker or inherited. plainEnv is plain's
// assignments, and launcherEnv the launcher's, which the broker inherits, as it inherits the
// environment of the session that started it; the launcher starts the broker with an
// OMP_SERVICE_REQUESTER that names itself. Every process lives as long as sleeper's
// (childOutlives).
type brokerTree struct {
	launcher, broker, plain int
	services                []int
}

// startBrokerTree starts a brokerTree and fails, rather than going on, when the stand-in is not
// what procServiceBroker takes for omp's service broker: a test of the broker rule needs a broker.
func startBrokerTree(t *testing.T, launcherEnv []string, plainEnv string, services ...string) brokerTree {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(sh)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "omp"), binary, 0o755); err != nil {
		t.Fatal(err)
	}
	var script strings.Builder
	for _, env := range services {
		switch env {
		case "":
			script.WriteString(`(unset OMP_SERVICE_REQUESTER OMP_SESSION_ID; exec sleep "$LIVES") & echo "service $!"` + "\n")
		case underBroker:
			// Field 22 of /proc/<pid>/stat is the start ticks; sleep's comm holds no space.
			script.WriteString(`sleep "$LIVES" & inner=$!` + "\n")
			script.WriteString(`OMP_SERVICE_REQUESTER="$BOOT:$inner:$(cut -d' ' -f22 /proc/$inner/stat)" sleep "$LIVES" & echo "service $!"` + "\n")
		case inherited:
			script.WriteString(`sleep "$LIVES" & echo "service $!"` + "\n")
		default:
			script.WriteString(env + ` sleep "$LIVES" & echo "service $!"` + "\n")
		}
	}
	script.WriteString("wait\n")
	if err := os.WriteFile(filepath.Join(dir, serviceBrokerArg), []byte(script.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	// The launcher names itself to the broker it starts: its comm, sh, holds no space, so field 22
	// of its stat is its start ticks.
	cmd := exec.Command("sh", "-c", `OMP_SERVICE_REQUESTER="$BOOT:$$:$(cut -d' ' -f22 /proc/$$/stat)" "$PWD/omp" `+serviceBrokerArg+` & echo "broker $!"
`+plainEnv+` sleep "$LIVES" & echo "plain $!"
wait`)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), launcherEnv...), "BOOT="+readBootID(), "LIVES="+childOutlives(t))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
	tree := brokerTree{launcher: cmd.Process.Pid}
	lines := bufio.NewScanner(stdout)
	for (tree.broker == 0 || tree.plain == 0 || len(tree.services) < len(services)) && lines.Scan() {
		kind, raw, _ := strings.Cut(lines.Text(), " ")
		pid, err := strconv.Atoi(raw)
		if err != nil {
			t.Fatalf("the tree printed %q, want a kind and a pid", lines.Text())
		}
		switch kind {
		case "broker":
			tree.broker = pid
		case "plain":
			tree.plain = pid
		default:
			tree.services = append(tree.services, pid)
		}
	}
	if tree.broker == 0 || tree.plain == 0 || len(tree.services) != len(services) {
		t.Fatalf("the tree started broker %d, plain %d and %d services, want %d", tree.broker, tree.plain, len(tree.services), len(services))
	}
	if broker, err := procServiceBroker(tree.broker); !broker || err != nil {
		t.Fatalf("procServiceBroker(%d) = %v, %v for the stand-in; want it taken for omp's service broker", tree.broker, broker, err)
	}
	return tree
}

// requesterOf is the OMP_SERVICE_REQUESTER assignment naming pid, a live process of this boot, at
// its start ticks plus skew.
func requesterOf(t *testing.T, pid int, skew uint64) string {
	t.Helper()
	ticks, err := StartTicks(pid)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("OMP_SERVICE_REQUESTER=%s:%d:%d", readBootID(), pid, ticks+skew)
}

// zombie is a child of this test that has exited and that nothing reaps until the test ends: its
// pid and the start ticks it had.
func zombie(t *testing.T) (int, uint64) {
	t.Helper()
	cmd := exec.Command("sh", "-c", "read line")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	pid := cmd.Process.Pid
	ticks, err := StartTicks(pid)
	if err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if fields, err := statFields(pid); err == nil && fields[0] == "Z" {
			return pid, ticks
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid %d did not become a zombie", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestSignUnderTheServiceBrokerIsTheSessionOfItsRequester: omp's service broker runs the services
// of every omp session in its project and descends from the session that started it. A service
// under it signs as the session of the omp process its own OMP_SERVICE_REQUESTER names, by the
// ancestry rule from that process: a requester whose OMP_SESSION_ID has changed since it registered
// keeps its registered session, and a requester inside a session's tree that is not its root has
// that session; sign-request's object is the same session's. A process the broker starts with its
// own environment, as it starts omp's own daemons, names the omp that started the broker, and
// signs as that session. A requester that itself runs under the broker is followed to the process
// the value it was started with names: here the launcher. A requester at other start ticks, a
// zombie, or none at all is refused, and does not sign as the session the broker descends from. A
// process of that session outside the broker keeps the ancestry rule, whatever it names. A peer
// that no longer names the service's pid is refused on both of the broker's branches, and
// unregister follows the same rule as sign.
func TestSignUnderTheServiceBrokerIsTheSessionOfItsRequester(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	other := sleeper(t)
	outer, inner := ompTree(t, 1)
	dead, deadTicks := zombie(t)
	tree := startBrokerTree(t,
		[]string{"OMP_SESSION_ID=session-a"},
		requesterOf(t, other.Process.Pid, 0),
		requesterOf(t, other.Process.Pid, 0)+" OMP_SESSION_ID=changed-after-register",
		requesterOf(t, other.Process.Pid, 1),
		"",
		requesterOf(t, inner[0], 0),
		fmt.Sprintf("OMP_SERVICE_REQUESTER=%s:%d:%d", readBootID(), dead, deadTicks),
		underBroker,
		inherited,
	)
	enrolled := map[string]Response{}
	for id, root := range map[string]int{"session-a": tree.launcher, "session-b": other.Process.Pid, "session-c": outer} {
		r.callerPID.Store(int64(root))
		resp := r.call(t, Request{Op: "register", SessionID: &id, WaitSeconds: 5})
		if !resp.OK || resp.State != "enrolled" || resp.RuntimeID != SessionRuntimeID(id) {
			t.Fatalf("register %s at pid %d: %+v", id, root, resp)
		}
		enrolled[id] = resp
	}
	sign := func(pid int) Response {
		r.callerPID.Store(int64(pid))
		return r.call(t, Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"})
	}
	for _, tc := range []struct {
		pid     int
		session string
	}{
		{tree.services[0], "session-b"},
		{tree.services[3], "session-c"},
		{tree.services[5], "session-a"},
		{tree.services[6], "session-a"},
		{tree.plain, "session-a"},
	} {
		if resp := sign(tc.pid); !resp.OK || resp.EnrollmentID != enrolled[tc.session].EnrollmentID {
			t.Fatalf("pid %d signed %+v; want %s's enrollment %s", tc.pid, resp, tc.session, enrolled[tc.session].EnrollmentID)
		}
	}
	r.callerPID.Store(int64(tree.services[0]))
	signed := r.call(t, Request{Op: "sign-request", Secrets: []string{"DEEL_API_KEY"}, Reason: "x"})
	if !signed.OK {
		t.Fatalf("sign-request from a service of session-b's process: %+v", signed)
	}
	ro, err := record.VerifyRequestObject(signed.RequestObject, r.srv.Broker.URL.Raw(), time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if want := r.srv.Registry.Get(other.Process.Pid).identity().Thumbprint; ro.Thumbprint != want {
		t.Fatalf("the request object's iss is %q, want session-b's key %q", ro.Thumbprint, want)
	}
	for _, tc := range []struct {
		pid  int
		says string
	}{
		{tree.services[1], fmt.Sprintf("names (pid %d) is gone", other.Process.Pid)},
		{tree.services[2], "OMP_SERVICE_REQUESTER names, and it has none"},
		{tree.services[4], fmt.Sprintf("names (pid %d) is gone", dead)},
	} {
		resp := sign(tc.pid)
		if resp.OK || resp.Code != CodeServiceSession || !strings.Contains(resp.Error, tc.says) || !strings.Contains(resp.Error, "service broker (pid "+strconv.Itoa(tree.broker)+")") {
			t.Fatalf("a service at pid %d signed %+v; want %s saying %q and naming the broker %d", tc.pid, resp, CodeServiceSession, tc.says, tree.broker)
		}
	}
	// A peer that no longer names the pid the walk and the variable read were about: refused,
	// whether the service names a live requester or none.
	for _, service := range []int{tree.services[0], tree.services[2]} {
		peer, err := PinPID(sleeper(t).Process.Pid)
		if err != nil {
			t.Fatal(err)
		}
		if resp := r.srv.sign(peer, service, "GET", "https://secrets.test/v1/enrollments/self"); resp.OK || resp.Code != CodeUnidentified {
			t.Fatalf("a peer that is not the service at pid %d signed %+v; want %s", service, resp, CodeUnidentified)
		}
	}
	unregister := func(pid int) Response {
		r.callerPID.Store(int64(pid))
		return r.call(t, Request{Op: "unregister"})
	}
	if resp := unregister(tree.services[2]); resp.OK || resp.Code != CodeServiceSession {
		t.Fatalf("unregister from a service naming no requester: %+v; want %s", resp, CodeServiceSession)
	}
	if resp := unregister(tree.services[0]); !resp.OK || resp.RuntimeID != SessionRuntimeID("session-b") {
		t.Fatalf("unregister from a service of session-b's process: %+v; want session-b retired", resp)
	}
	if r.srv.Registry.Get(other.Process.Pid) != nil || r.srv.Registry.Get(tree.launcher) == nil {
		t.Fatal("unregister from a service of session-b's process must retire session-b, and session-a stays")
	}
}

// TestRequesterNamesAProcessAsSignerReadsIt: Requester, which `agent-secrets register --exec` sets
// RequesterVar with, writes what Signer reads: this boot's id, the pid and the pid's start ticks.
// A pid that names no process has no value.
func TestRequesterNamesAProcessAsSignerReadsIt(t *testing.T) {
	t.Parallel()
	pid := sleeper(t).Process.Pid
	value, err := Requester(pid)
	if err != nil {
		t.Fatal(err)
	}
	ticks, err := StartTicks(pid)
	if err != nil {
		t.Fatal(err)
	}
	if boot, named, started, ok := parseRequester(value); !ok || boot != readBootID() || named != pid || started != ticks {
		t.Fatalf("Requester(%d) = %q, read as %q, %d, %d, %v; want %q, %d, %d", pid, value, boot, named, started, ok, readBootID(), pid, ticks)
	}
	if value, err := Requester(math.MaxInt32); err == nil {
		t.Fatalf("Requester of a pid that names no process = %q; want an error", value)
	}
}

// TestSignerBelowTheServiceBrokerIsItsRequestersSessionOrNone walks fake trees: below a service
// broker the caller signs as the session of the process its own OMP_SERVICE_REQUESTER names, by the
// ancestry rule from that process, whether a root is above the broker or none is (its session
// ended); a root between the caller and the broker is the nearer one and takes it, and so does one
// between a requester and the broker. A caller naming nothing, a malformed value, another boot, a
// process that is not the live one named or that exits while its session is read, or one in no
// session, gets none and a reason; so does one whose walk meets a process whose broker check cannot
// be read; and a caller outside every broker keeps the ancestry rule, whatever it names.
//
// An omp started in a session's tree names the session's root (an omp with neither pi-envoy nor a
// `register --exec` of its own, which inherited the value) or itself (pi-envoy's), and its services
// sign as its own commands do either way. Where a root is between the two, the process an
// inherited value names is in no session, and its services are refused.
//
// A requester that itself runs under the broker, an omp run as another omp's service, is followed
// to the process the value it was started with names, so its services and its own commands sign as
// that session, through as many as four requesters; a fifth, a requester named twice (spelled
// otherwise or not), and a start value that is empty, stale, unreadable or read while its process
// exits are refused.
func TestSignerBelowTheServiceBrokerIsItsRequestersSessionOrNone(t *testing.T) {
	t.Parallel()
	reg := NewRegistry(filepath.Join(t.TempDir(), "sessions.json"))
	reg.bootID = "boot-1"
	// 100 (root a) -> 120 (a's omp, no root) and 170 (unreadable) -> 180; 100 -> 150 (broker) ->
	// 200 (root c) -> 300; 150 -> the services and the omps run as services, 250..299 and 600..640,
	// and 290 (an omp run as b's service) -> 292 (its own command); 50 (broker, no root above) -> 60;
	// 400 (root b) -> 410, and 130 (an omp started in b's shell) -> 131; 500 (in no session); 800
	// (in no session) -> 810 (root e) -> 811.
	tree := map[int]int{100: 1, 120: 100, 170: 100, 180: 170, 150: 100, 200: 150, 300: 200, 292: 290,
		50: 1, 60: 50, 400: 1, 410: 400, 130: 400, 131: 130, 500: 1, 800: 1, 810: 800, 811: 810}
	for _, pid := range []int{250, 260, 265, 270, 275, 276, 277, 278, 279, 280, 281, 282, 283, 285, 290, 291,
		293, 294, 295, 296, 297, 298, 600, 601, 602, 603, 610, 611, 612, 613, 614, 620, 621, 625, 626, 630, 631,
		635, 636, 637, 638, 640} {
		tree[pid] = 150
	}
	reg.parent = fakeTree(tree)
	reg.serviceBroker = func(pid int) (bool, error) {
		switch pid {
		case 150, 50:
			return true, nil
		case 170:
			return false, errors.New("permission denied")
		}
		return false, nil
	}
	// Each process's own value: a caller's, or the one a requester under the broker was started
	// with.
	requesters := map[int]string{
		260: "boot-1:400:4", 265: "boot-1:410:41", 270: "boot-1:120:12", 275: "boot-1:280:28",
		276: "boot-1:400:5", 277: "boot-2:400:4", 278: "400:4", 279: "boot-1:500:50", 281: "boot-1:420:42",
		60: "boot-1:400:4", 120: "boot-1:400:4", 300: "boot-1:400:4", 180: "boot-1:400:4",
		130: "boot-1:400:4", 131: "boot-1:130:13", 282: "boot-1:400:4", 285: "boot-1:130:13",
		810: "boot-1:800:80", 283: "boot-1:800:80",
		290: "boot-1:400:4", 291: "boot-1:290:29", 292: "boot-1:290:29",
		293: "boot-1:293:30", 294: "boot-1:293:30", 298: "boot-1:0293:30",
		295: "boot-1:296:32", 296: "boot-1:295:31", 297: "boot-1:295:31",
		600: "boot-1:601:61", 601: "boot-1:602:62", 602: "boot-1:603:63", 603: "boot-1:400:4",
		610: "boot-1:611:71", 611: "boot-1:612:72", 612: "boot-1:613:73", 613: "boot-1:614:74", 614: "boot-1:400:4",
		620: "boot-1:400:5", 621: "boot-1:620:65", 626: "boot-1:625:66", 630: "boot-1:400:4", 631: "boot-1:630:67",
		635: "400:4", 636: "boot-1:635:68", 637: "boot-2:400:4", 638: "boot-1:637:69",
		640: "boot-1:300:30",
	}
	reg.envValue = func(pid int, name string) (string, error) {
		if name != RequesterVar {
			t.Fatalf("read %s of pid %d; want only %s", name, pid, RequesterVar)
		}
		if pid == 625 {
			return "", errors.New("permission denied")
		}
		return requesters[pid], nil
	}
	// Live processes by their start ticks; 420 and 630 exit while their session is read.
	live := map[int]uint64{400: 4, 410: 41, 120: 12, 130: 13, 280: 28, 300: 30, 500: 50, 420: 42, 800: 80,
		290: 29, 293: 30, 295: 31, 296: 32, 601: 61, 602: 62, 603: 63, 611: 71, 612: 72, 613: 73, 614: 74,
		620: 65, 625: 66, 630: 67, 635: 68, 637: 69}
	reg.parent = withParent(reg.parent, 420, 400)
	reg.pinLive = func(pid int, ticks uint64) (func() bool, error) {
		if live[pid] != ticks || ticks == 0 {
			return nil, errNotTheRequester
		}
		return func() bool { return pid != 420 && pid != 630 }, nil
	}
	sessions := map[string]*Session{}
	for id, pid := range map[string]int{"a": 100, "b": 400, "c": 200, "e": 810} {
		sess, err := newSession(pid, 1, SessionRuntimeID(id), id, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		reg.Add(sess)
		sessions[id] = sess
	}
	const startedWith = "the OMP_SERVICE_REQUESTER that pid %d, itself under the broker, was started with"
	for _, tc := range []struct {
		pid  int
		want *Session
		says string
	}{
		{260, sessions["b"], ""},
		{265, sessions["b"], ""},
		{270, sessions["a"], ""},
		{300, sessions["c"], ""},
		{60, sessions["b"], ""},
		{120, sessions["a"], ""},
		{250, nil, "it has none"},
		{276, nil, "the process it names (pid 400) is gone"},
		{277, nil, "another boot (boot-2)"},
		{278, nil, `"400:4", is not <boot id>:<pid>:<start ticks>`},
		{279, nil, "the process it names (pid 500) is in no session registered with this helper"},
		{281, nil, "the process it names (pid 420) exited while its session was read"},
		{180, nil, "whether pid 170 is that broker cannot be read"},
		{131, sessions["b"], ""},
		{282, sessions["b"], ""},
		{285, sessions["b"], ""},
		{811, sessions["e"], ""},
		{283, nil, "the process it names (pid 800) is in no session registered with this helper"},
		{291, sessions["b"], ""},
		{292, sessions["b"], ""},
		{600, sessions["b"], ""},
		{640, sessions["c"], ""},
		{610, nil, "the processes it leads to still run under omp's service broker after 4 of them"},
		{294, nil, fmt.Sprintf(startedWith+" names pid 293 again", 293)},
		{298, nil, fmt.Sprintf(startedWith+" names pid 293 again", 293)},
		{297, nil, fmt.Sprintf(startedWith+" names pid 295 again", 296)},
		{275, nil, fmt.Sprintf(startedWith+" has none", 280)},
		{621, nil, fmt.Sprintf("the process "+startedWith+" names (pid 400) is gone", 620)},
		{626, nil, "the process it names (pid 625) itself runs under omp's service broker (pid 150), and reading the OMP_SERVICE_REQUESTER it was started with failed: permission denied"},
		{631, nil, "the process it names (pid 630) exited while its session was read"},
		{636, nil, fmt.Sprintf(startedWith+`, "400:4", is not <boot id>:<pid>:<start ticks>`, 635)},
		{638, nil, fmt.Sprintf(startedWith+" names a process of another boot (boot-2)", 637)},
	} {
		got, err := reg.Signer(tc.pid)
		if got != tc.want || (tc.says == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.says)) {
			t.Fatalf("Signer(%d) = %+v, %v; want %+v and an error saying %q", tc.pid, got, err, tc.want, tc.says)
		}
	}
	// A requester may be its pid namespace's init: a container's `register --exec` omp is pid 1.
	if boot, pid, ticks, ok := parseRequester("boot-1:1:7"); !ok || boot != "boot-1" || pid != 1 || ticks != 7 {
		t.Fatalf(`parseRequester("boot-1:1:7") = %q, %d, %d, %v; want boot-1, 1, 7`, boot, pid, ticks, ok)
	}
	if _, _, _, ok := parseRequester("boot-1:0:7"); ok {
		t.Fatal(`parseRequester("boot-1:0:7") took pid 0`)
	}
}

// withParent is parent with one more child -> parent entry.
func withParent(parent func(int) (int, error), child, of int) func(int) (int, error) {
	return func(pid int) (int, error) {
		if pid == child {
			return of, nil
		}
		return parent(pid)
	}
}

// TestProcServiceBrokerIsOmpsBinaryWithTheArgumentAlone: a process is omp's service broker only
// when its executable, by /proc/<pid>/exe, is an omp binary and its argv is that executable and the
// broker's argument alone. A copy of sh named omp given one more argument is not, nor is plain sh
// whose argv0 reads omp and whose one argument is the broker's.
func TestProcServiceBrokerIsOmpsBinaryWithTheArgumentAlone(t *testing.T) {
	t.Parallel()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(sh)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	omp := filepath.Join(dir, "omp")
	// Written under syscall.ForkLock's read lock: every fork of the test process takes its write lock
	// (syscall.forkExec), so no other test's fork copies the copy's write descriptor and holds it
	// past this test's exec of the copy, which the kernel would refuse with ETXTBSY
	// (golang/go#22315).
	writeHeldFromForks(t, omp, binary, 0o755)
	// The script both read: it keeps its shell alive, waiting on a sleep, so each stays the process
	// a check reads until the case ends it and the sleep, with its process group.
	if err := os.WriteFile(filepath.Join(dir, serviceBrokerArg), []byte("sleep \"$LIVES\" &\nwait\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	start := func(path string, args ...string) int {
		cmd := exec.Command(path, args...)
		cmd.Args[0] = "omp"
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "LIVES="+childOutlives(t))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
		return cmd.Process.Pid
	}
	withExtra := start(omp, serviceBrokerArg, "extra")
	plainSh := start(sh, serviceBrokerArg)
	for pid, says := range map[int]string{withExtra: "an omp copy with one more argument", plainSh: "sh whose argv0 reads omp"} {
		// The argv the kernel reports is what a check of it reads; wait for the exec to show it.
		testwait.Until(t, fmt.Sprintf("pid %d's argv in its /proc cmdline", pid), func() (string, bool) {
			cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
			return string(cmdline), err == nil && strings.Contains(string(cmdline), serviceBrokerArg)
		})
		if broker, err := procServiceBroker(pid); broker || err != nil {
			t.Fatalf("procServiceBroker(%d), %s = %v, %v; want no broker and no error", pid, says, broker, err)
		}
	}
}

// writeHeldFromForks writes content to a new file at path, with mode perm, while it holds
// syscall.ForkLock for reading, so that no fork of the test process copies the file's write
// descriptor between its open and its close.
func writeHeldFromForks(t *testing.T, path string, content []byte, perm os.FileMode) {
	t.Helper()
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestOmpExecutableIsOmpsBinaryByItsName: the executable of omp's service broker is omp's binary,
// `omp` or the `omp.real` an `omp` wrapper script runs, also once an upgrade replaced the file
// under it; any other binary, one whose name only starts with omp among them, is not.
func TestOmpExecutableIsOmpsBinaryByItsName(t *testing.T) {
	t.Parallel()
	for exe, want := range map[string]bool{
		"/usr/local/bin/omp":              true,
		"/opt/omp/bin/omp.real":           true,
		"/opt/omp/bin/omp.real (deleted)": true,
		"/usr/bin/ompx":                   false,
		"/usr/bin/bun":                    false,
		"/bin/sh":                         false,
	} {
		if got := ompExecutable(exe); got != want {
			t.Errorf("ompExecutable(%q) = %v, want %v", exe, got, want)
		}
	}
}
