//go:build linux

package helper

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

const underBroker = "@under-broker"

const inherited = "@inherited"

type brokerTree struct {
	launcher, broker, plain int
	services                []int
	endLauncher             func()
}

func startBrokerTree(t *testing.T, brokerArg string, launcherEnv []string, plainEnv string, services ...string) brokerTree {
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
	if err := testexec.WriteFile(filepath.Join(dir, "omp"), binary, 0o755); err != nil {
		t.Fatal(err)
	}
	var script strings.Builder
	for _, env := range services {
		switch env {
		case "":
			script.WriteString(`(unset OMP_SERVICE_REQUESTER OMP_SESSION_ID; exec sleep "$LIVES") & echo "service $!"` + "\n")
		case underBroker:
			script.WriteString(`sleep "$LIVES" & inner=$!` + "\n")
			script.WriteString(`echo "inner $inner"` + "\n")
			script.WriteString(`OMP_SERVICE_REQUESTER="$BOOT:$inner:$(cut -d' ' -f22 /proc/$inner/stat)" sleep "$LIVES" & echo "service $!"` + "\n")
		case inherited:
			script.WriteString(`sleep "$LIVES" & echo "service $!"` + "\n")
		default:
			script.WriteString(env + ` sleep "$LIVES" & echo "service $!"` + "\n")
		}
	}
	script.WriteString("wait\n")
	if err := os.WriteFile(filepath.Join(dir, brokerArg), []byte(script.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", `OMP_SERVICE_REQUESTER="$BOOT:$$:$(cut -d' ' -f22 /proc/$$/stat)" "$PWD/omp" `+brokerArg+` & echo "broker $!"
`+plainEnv+` sleep "$LIVES" & echo "plain $!"
wait`)
	cmd.Dir = dir
	lives := childOutlives(t)
	cmd.Env = append(append(os.Environ(), launcherEnv...), "BOOT="+readBootID(), "LIVES="+lives)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
	tree := brokerTree{launcher: cmd.Process.Pid, endLauncher: func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }}
	var inners []int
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
		case "inner":
			inners = append(inners, pid)
		default:
			tree.services = append(tree.services, pid)
		}
	}
	if tree.broker == 0 || tree.plain == 0 || len(tree.services) != len(services) {
		t.Fatalf("the tree started broker %d, plain %d and %d services, want %d", tree.broker, tree.plain, len(tree.services), len(services))
	}
	for _, pid := range slices.Concat([]int{tree.plain}, inners, tree.services) {
		untilExecd(t, pid, lives)
	}
	if broker, err := procServiceBroker(tree.broker); !broker || err != nil {
		t.Fatalf("procServiceBroker(%d) = %v, %v for the stand-in; want it taken for omp's service broker", tree.broker, broker, err)
	}
	return tree
}

func untilExecd(t *testing.T, pid int, lives string) {
	t.Helper()
	want := []string{"sleep", lives}
	testwait.Until(t, fmt.Sprintf("pid %d's exec of sleep %s", pid, lives), func() ([]string, bool) {
		cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			t.Fatalf("read /proc/%d/cmdline: %v", pid, err)
		}
		argv := strings.Split(strings.TrimSuffix(string(cmdline), "\x00"), "\x00")
		return argv, slices.Equal(argv, want)
	})
	testwait.Until(t, fmt.Sprintf("pid %d's post-exec LIVES environment entry", pid), func() (string, bool) {
		got, err := procEnvValue(pid, "LIVES")
		if err != nil {
			t.Fatalf("read /proc/%d/environ: %v", pid, err)
		}
		return got, got == lives
	})
}

func requesterOf(t *testing.T, pid int, skew uint64) string {
	t.Helper()
	ticks, err := StartTicks(pid)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("OMP_SERVICE_REQUESTER=%s:%d:%d", readBootID(), pid, ticks+skew)
}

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
	testwait.Until(t, fmt.Sprintf("pid %d to exit and be left a zombie", pid), func() (string, bool) {
		fields, err := statFields(pid)
		if err != nil {
			return err.Error(), false
		}
		return "state " + fields[0], fields[0] == "Z"
	})
	return pid, ticks
}

func TestSignUnderTheServiceBrokerIsTheSessionOfItsRequester(t *testing.T) {
	t.Parallel()
	for _, brokerArg := range serviceBrokerArgs {
		t.Run(brokerArg, func(t *testing.T) {
			t.Parallel()
			signsAsItsRequester(t, brokerArg)
		})
	}
}

func signsAsItsRequester(t *testing.T, brokerArg string) {
	t.Helper()
	r := startRig(t, "")
	other := sleeper(t)
	outer, inner := ompTree(t, 1)
	dead, deadTicks := zombie(t)
	tree := startBrokerTree(t, brokerArg,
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
		resp := replyOf(t, startRegister(t, r, &id), `the helper's answer to "register"`)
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
	before := time.Now()
	signed := r.call(t, Request{Op: "sign-request", Secrets: []string{"DEEL_API_KEY"}, Reason: "x"})
	after := time.Now()
	if !signed.OK {
		t.Fatalf("sign-request from a service of session-b's process: %+v", signed)
	}
	issuedAt := requestObjectIssuedAt(t, signed.RequestObject)
	if issuedAt.Before(before.Truncate(time.Second)) || issuedAt.After(after) {
		t.Fatalf("the request object's issue time is %s; want within the signing interval from %s to %s", issuedAt, before.Truncate(time.Second), after)
	}
	ro, err := record.VerifyRequestObject(signed.RequestObject, r.srv.Broker.URL.Raw(), time.Minute, issuedAt)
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

// The session that started the broker runs, or has ended and left the broker to the other sessions.
func TestAServiceNeverActsAsTheSessionThatStartedItsBrokerNorAsTheOperator(t *testing.T) {
	t.Parallel()
	for _, brokerArg := range serviceBrokerArgs {
		for _, starter := range []string{"runs", "ended"} {
			t.Run(brokerArg+" whose starter "+starter, func(t *testing.T) {
				t.Parallel()
				r := startRig(t, "")
				other := sleeper(t).Process.Pid
				tree := startBrokerTree(t, brokerArg, nil, "", requesterOf(t, other, 0), "", inherited)
				ofOther, unnamed, ofStarter := tree.services[0], tree.services[1], tree.services[2]
				call := func(pid int, req Request) Response {
					r.callerPID.Store(int64(pid))
					return r.call(t, req)
				}
				enrolled := map[int]Response{}
				for id, root := range map[string]int{"session-a": tree.launcher, "session-b": other} {
					resp := call(root, Request{Op: "register", SessionID: &id, WaitSeconds: 5})
					if !resp.OK || resp.State != "enrolled" || resp.Service {
						t.Fatalf("register %s at its root: %+v", id, resp)
					}
					enrolled[root] = resp
				}
				sessions := 2
				if starter == "ended" {
					tree.endLauncher()
					testwait.Until(t, "the starter's session to end", func() (string, bool) {
						return "", r.srv.Registry.Get(tree.launcher) == nil
					})
					sessions = 1
				}

				for _, req := range []Request{{Op: "register"}, {Op: "register", Attach: true, RootPID: tree.broker}} {
					resp := call(ofOther, req)
					if !resp.OK || !resp.Service || resp.RootPID != other || resp.EnrollmentID != enrolled[other].EnrollmentID {
						t.Errorf("%+v from a service of session-b answered %+v; want session-b, rooted at %d, as a service", req, resp, other)
					}
					if resp := call(unnamed, req); resp.OK || !resp.Service || resp.Code != CodeServiceSession || !strings.Contains(resp.Error, "it has none") {
						t.Errorf("%+v from a service that names no requester answered %+v; want %s with the reason", req, resp, CodeServiceSession)
					}
					resp = call(ofStarter, req)
					if !resp.Service {
						t.Errorf("%+v from a service of session-a answered %+v; want it marked as a service", req, resp)
					}
					if starter == "runs" && (!resp.OK || resp.EnrollmentID != enrolled[tree.launcher].EnrollmentID) {
						t.Errorf("%+v from a service of session-a answered %+v; want session-a", req, resp)
					}
					if starter == "ended" && (resp.OK || resp.Code != CodeServiceSession || !strings.Contains(resp.Error, "is gone")) {
						t.Errorf("%+v from a service of the ended session-a answered %+v; want %s with the reason", req, resp, CodeServiceSession)
					}
				}
				nested := "session-nested"
				if resp := call(ofOther, Request{Op: "register", SessionID: &nested}); resp.OK || !resp.Service || resp.Code != CodeBadRequest {
					t.Errorf("a register from a service of session-b under another name answered %+v; want %s, marked as a service", resp, CodeBadRequest)
				}
				if got := r.srv.Registry.List(); len(got) != sessions {
					t.Errorf("the services' registers left the sessions %+v; want the %d there were", got, sessions)
				}

				sign := Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"}
				if resp := call(ofOther, sign); !resp.OK || resp.EnrollmentID != enrolled[other].EnrollmentID {
					t.Errorf("a service of session-b signed %+v; want session-b's enrollment", resp)
				}
				if resp := call(unnamed, sign); resp.OK || resp.Code != CodeServiceSession {
					t.Errorf("a service that names no requester signed %+v; want %s", resp, CodeServiceSession)
				}
				if resp := call(ofStarter, sign); resp.OK != (starter == "runs") {
					t.Errorf("a service of session-a, which %s, signed %+v", starter, resp)
				}

				operator := Request{Op: "sign-launcher", Method: "GET", URL: r.srv.Broker.URL.Raw() + "/v1/operator/machines"}
				for _, pid := range tree.services {
					if resp := call(pid, operator); resp.OK || resp.Code != CodeInSession {
						t.Errorf("a service at pid %d signed an operator's call: %+v; want %s", pid, resp, CodeInSession)
					}
				}
				if resp := call(sleeper(t).Process.Pid, operator); !resp.OK {
					t.Errorf("a process outside every session and broker was refused an operator's call: %+v", resp)
				}
			})
		}
	}
}

// AdmitRoot looks again under the lock: a caller whose first look saw no broker above it joins its
// requester's session there, and the answer says that it is a service.
func TestRegisterThatFindsTheServiceBrokerOnTheSecondLookSaysSo(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	other := sleeper(t).Process.Pid
	r.callerPID.Store(int64(other))
	if resp := r.call(t, Request{Op: "register", WaitSeconds: 5}); !resp.OK {
		t.Fatalf("register the requester's session: %+v", resp)
	}
	service := startBrokerTree(t, serviceBrokerArgs[1], nil, "", requesterOf(t, other, 0)).services[0]
	var looks atomic.Int32
	parent := func(pid int) (int, error) {
		if pid == service && looks.Add(1) == 1 {
			return 1, nil
		}
		return procParent(pid)
	}
	r.parentOf.Store(&parent)
	r.callerPID.Store(int64(service))
	if resp := r.call(t, Request{Op: "register"}); !resp.OK || !resp.Service || resp.RootPID != other || looks.Load() < 2 {
		t.Fatalf("register after %d looks: %+v; want the session rooted at %d, marked as a service, on the second look", looks.Load(), resp, other)
	}
}

func requestObjectIssuedAt(t *testing.T, compact string) time.Time {
	t.Helper()
	signed, err := jose.ParseSigned(compact, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		t.Fatalf("the request object does not parse: %v", err)
	}
	var claims struct {
		IssuedAt int64 `json:"iat"`
	}
	if err := json.Unmarshal(signed.UnsafePayloadWithoutVerification(), &claims); err != nil {
		t.Fatalf("the request object's claims do not decode: %v", err)
	}
	return time.Unix(claims.IssuedAt, 0)
}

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

func TestSignerBelowTheServiceBrokerIsItsRequestersSessionOrNone(t *testing.T) {
	t.Parallel()
	reg := NewRegistry(filepath.Join(t.TempDir(), "sessions.json"))
	reg.bootID = "boot-1"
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
		// These run below a registered root that is nearer than any broker.
		service := !slices.Contains([]int{300, 120, 131, 811}, tc.pid)
		got, isService, err := reg.Signer(tc.pid)
		if isService != service {
			t.Errorf("Signer(%d) says service %v; want %v", tc.pid, isService, service)
		}
		if got != tc.want || (tc.says == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.says)) {
			t.Fatalf("Signer(%d) = %+v, %v; want %+v and an error saying %q", tc.pid, got, err, tc.want, tc.says)
		}
	}
	if boot, pid, ticks, ok := parseRequester("boot-1:1:7"); !ok || boot != "boot-1" || pid != 1 || ticks != 7 {
		t.Fatalf(`parseRequester("boot-1:1:7") = %q, %d, %d, %v; want boot-1, 1, 7`, boot, pid, ticks, ok)
	}
	if _, _, _, ok := parseRequester("boot-1:0:7"); ok {
		t.Fatal(`parseRequester("boot-1:0:7") took pid 0`)
	}
}

func withParent(parent func(int) (int, error), child, of int) func(int) (int, error) {
	return func(pid int) (int, error) {
		if pid == child {
			return of, nil
		}
		return parent(pid)
	}
}

func TestProcServiceBrokerIsOmpsBinaryWithTheArgumentAlone(t *testing.T) {
	t.Parallel()
	for _, brokerArg := range serviceBrokerArgs {
		t.Run(brokerArg, func(t *testing.T) {
			t.Parallel()
			onlyOmpWithTheArgumentAlone(t, brokerArg)
		})
	}
}

func onlyOmpWithTheArgumentAlone(t *testing.T, brokerArg string) {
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
	omp := filepath.Join(dir, "omp")
	if err := testexec.WriteFile(omp, binary, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, brokerArg), []byte("sleep \"$LIVES\" &\nwait\n"), 0o644); err != nil {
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
	withExtra := start(omp, brokerArg, "extra")
	plainSh := start(sh, brokerArg)
	for pid, says := range map[int]string{withExtra: "an omp copy with one more argument", plainSh: "sh whose argv0 reads omp"} {
		testwait.Until(t, fmt.Sprintf("pid %d's argv in its /proc cmdline", pid), func() (string, bool) {
			cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
			if err != nil {
				return err.Error(), false
			}
			return strings.ReplaceAll(string(cmdline), "\x00", " "), strings.Contains(string(cmdline), brokerArg)
		})
		if broker, err := procServiceBroker(pid); broker || err != nil {
			t.Fatalf("procServiceBroker(%d), %s = %v, %v; want no broker and no error", pid, says, broker, err)
		}
	}
}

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
