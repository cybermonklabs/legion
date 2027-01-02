package toolwrap

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// namespaceTool is a tool user no account on a test host is expected to hold.
var namespaceTool = &Identity{UID: 64201, GID: 64201, Groups: []uint32{64201, 64202, 64203}}

// A tool namespace maps the tool user, its primary group and each supplementary group to
// themselves, allows setgroups, and gives toolwrap what it needs to switch to that user and stop
// it. The nil row is the control: without a tool user the attributes are exactly NamespaceAttrs.
func TestNamespaceAttrsForMapsTheToolUser(t *testing.T) {
	t.Parallel()
	uid, gid := os.Getuid(), os.Getgid()
	plain, err := NamespaceAttrsFor(nil)
	if err != nil || !reflect.DeepEqual(plain, NamespaceAttrs()) {
		t.Fatalf("NamespaceAttrsFor(nil) = %+v, %v; want NamespaceAttrs() exactly", plain, err)
	}
	tool := &Identity{UID: 64201, GID: 64201, Groups: []uint32{64201, 64202, uint32(gid)}}
	attrs, err := NamespaceAttrsFor(tool)
	if err != nil {
		t.Fatal(err)
	}
	wantUID := []syscall.SysProcIDMap{{ContainerID: max(uid, 1), HostID: uid, Size: 1}, {ContainerID: 64201, HostID: 64201, Size: 1}}
	wantGID := []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}, {ContainerID: 64201, HostID: 64201, Size: 1}, {ContainerID: 64202, HostID: 64202, Size: 1}}
	if !reflect.DeepEqual(attrs.UidMappings, wantUID) || !reflect.DeepEqual(attrs.GidMappings, wantGID) {
		t.Fatalf("maps = %+v %+v; want %+v %+v", attrs.UidMappings, attrs.GidMappings, wantUID, wantGID)
	}
	if !attrs.GidMappingsEnableSetgroups {
		t.Fatal("setgroups is denied in the namespace; toolwrap cannot give the tool its groups")
	}
	if want := []uintptr{unix.CAP_SYS_ADMIN, unix.CAP_SETUID, unix.CAP_SETGID, unix.CAP_KILL}; !reflect.DeepEqual(attrs.AmbientCaps, want) {
		t.Fatalf("ambient capabilities = %v, want %v", attrs.AmbientCaps, want)
	}
	if attrs.Cloneflags != plain.Cloneflags || attrs.Setsid != plain.Setsid {
		t.Fatalf("namespaces %#x setsid %v, want %#x %v", attrs.Cloneflags, attrs.Setsid, plain.Cloneflags, plain.Setsid)
	}

	many := &Identity{UID: 64201, GID: 64201}
	for g := range uint32(maxIDLines) {
		many.Groups = append(many.Groups, 70000+g)
	}
	for _, tc := range []struct {
		name string
		tool *Identity
		want string
	}{
		{"toolwrap's own user", &Identity{UID: uint32(uid), GID: 64201}, "also toolwrap's user"},
		{"toolwrap's user inside", &Identity{UID: uint32(max(uid, 1)), GID: 64201}, "also toolwrap's user"},
		{"more groups than a map holds", many, "exceed the kernel's 340 lines"},
	} {
		if got, err := NamespaceAttrsFor(tc.tool); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: NamespaceAttrsFor = %+v, %v; want an error naming %q", tc.name, got, err, tc.want)
		}
	}
}

// The flag form carries the identity whole and keeps NewIdentity's refusals.
func TestIdentityFlagRoundTrips(t *testing.T) {
	t.Parallel()
	for _, id := range []*Identity{namespaceTool, {UID: 1000, GID: 1000, Groups: []uint32{}}} {
		got, err := ParseIdentityFlag(id.Flag())
		if err != nil || !reflect.DeepEqual(got, id) {
			t.Errorf("ParseIdentityFlag(%q) = %+v, %v; want %+v", id.Flag(), got, err, id)
		}
	}
	if got := namespaceTool.Flag(); got != "64201:64201:64201,64202,64203" {
		t.Errorf("Flag() = %q", got)
	}
	for _, bad := range []string{"", "1000", "1000:1000", "0:1000:1000", "1000:0:1000", "1000:1000:1000,0", "1000:1000:x", "1000:1000:1000:1"} {
		if got, err := ParseIdentityFlag(bad); err == nil {
			t.Errorf("ParseIdentityFlag(%q) = %+v, want a refusal", bad, got)
		}
	}
}

// Outside a tool namespace toolwrap starts its tool exactly as before; only as a namespace's init
// with a tool user does it also empty the tool's inheritable set.
func TestToolStartOutsideANamespaceIsUnchanged(t *testing.T) {
	t.Parallel()
	if os.Getpid() == 1 {
		t.Skip("this test process is a namespace init")
	}
	ambient := reflect.ValueOf(startDroppingAmbient).Pointer()
	for _, user := range []*Identity{nil, namespaceTool} {
		if got := reflect.ValueOf(toolStart(user)).Pointer(); got != ambient {
			t.Errorf("toolStart(%+v) is not startDroppingAmbient outside a namespace", user)
		}
	}
}

const namespaceStageEnv = "LEGION_TOOLWRAP_NAMESPACE_STAGE"

// toolReport is what the tool process says about itself from inside the namespace.
const toolReport = `cat /proc/self/uid_map; echo ==; cat /proc/self/gid_map; echo ==; cat /proc/self/setgroups; echo ==
grep -E '^(Uid|Gid|Groups|CapInh|CapPrm|CapEff|CapAmb|NoNewPrivs):' /proc/self/status; echo ==; readlink /proc/self/ns/user`

// The real mechanism: this test process forks itself as a namespace's init under the tool user's
// attributes, prepares the namespace as toolwrap does, and starts a tool as the tool user the way
// toolwrap does. The tool reports its maps, setgroups, user, groups, capabilities and user
// namespace. The control runs the same fork under NamespaceAttrs, which maps no tool user, and
// the switch to the tool user must fail there.
func TestToolUserInsideTheNamespace(t *testing.T) {
	if os.Getenv(namespaceStageEnv) == "init" {
		namespaceInitStage(t)
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("writing a tool user's maps needs CAP_SETUID and CAP_SETGID; the kind rig runs this as root")
	}
	run := func(attrs *syscall.SysProcAttr) (string, error) {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestToolUserInsideTheNamespace$", "-test.count=1", "-test.v")
		cmd.Env = append(os.Environ(), namespaceStageEnv+"=init")
		cmd.SysProcAttr = attrs
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	attrs, err := NamespaceAttrsFor(namespaceTool)
	if err != nil {
		t.Fatal(err)
	}
	out, err := run(attrs)
	if err != nil {
		if (errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EINVAL) || strings.Contains(out, "mount the tool's own /proc")) && os.Getenv("LEGION_REQUIRE_TOOL_NAMESPACE") == "" {
			t.Skipf("this host cannot make a tool namespace: %v: %s", err, out)
		}
		t.Fatalf("the namespace init failed: %v\n%s", err, out)
	}
	_, report, _ := strings.Cut(out, "<<report\n")
	report, _, found := strings.Cut(report, "report>>")
	parts := strings.Split(report, "==\n")
	if !found || len(parts) != 5 {
		t.Fatalf("no whole report in\n%s", out)
	}
	uid, gid := os.Getuid(), os.Getgid()
	wantUIDMap := [][]string{{fmt.Sprint(max(uid, 1)), fmt.Sprint(uid), "1"}, {"64201", "64201", "1"}}
	wantGIDMap := [][]string{{fmt.Sprint(gid), fmt.Sprint(gid), "1"}, {"64201", "64201", "1"}, {"64202", "64202", "1"}, {"64203", "64203", "1"}}
	if got := idMap(parts[0]); !reflect.DeepEqual(got, wantUIDMap) {
		t.Errorf("uid_map = %q, want %q", got, wantUIDMap)
	}
	if got := idMap(parts[1]); !reflect.DeepEqual(got, wantGIDMap) {
		t.Errorf("gid_map = %q, want %q", got, wantGIDMap)
	}
	if got := strings.TrimSpace(parts[2]); got != "allow" {
		t.Errorf("setgroups = %q, want allow", got)
	}
	status := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(parts[3]), "\n") {
		key, value, _ := strings.Cut(line, ":")
		status[key] = strings.Join(strings.Fields(value), " ")
	}
	for key, want := range map[string]string{
		"Uid": "64201 64201 64201 64201", "Gid": "64201 64201 64201 64201", "Groups": "64201 64202 64203",
		"CapInh": "0000000000000000", "CapPrm": "0000000000000000", "CapEff": "0000000000000000", "CapAmb": "0000000000000000",
	} {
		if status[key] != want {
			t.Errorf("tool %s = %q, want %q", key, status[key], want)
		}
	}
	own, err := os.Readlink("/proc/self/ns/user")
	if got := strings.TrimSpace(parts[4]); err != nil || got == "" || got == own {
		t.Errorf("tool user namespace %q, this test's %q (%v); want a namespace of its own", got, own, err)
	}
	t.Logf("tool report from inside the namespace:\n%s", report)

	out, err = run(NamespaceAttrs())
	if err == nil || !strings.Contains(out, "start the tool user:") {
		t.Fatalf("a namespace that maps no tool user started the tool as that user: %v\n%s", err, out)
	}
	t.Logf("control, the namespace without the tool user's maps: %v: %s", err, lastLine(out, "start the tool user:"))
}

// namespaceInitStage runs as the namespace's init, as toolwrap's namespace mode does.
func namespaceInitStage(t *testing.T) {
	if err := PrepareNamespace(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", toolReport)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: namespaceTool.UID, Gid: namespaceTool.GID, Groups: namespaceTool.Groups}}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := toolStart(namespaceTool)(cmd); err != nil {
		t.Fatalf("start the tool user: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the tool's report: %v: %s", err, out.String())
	}
	fmt.Printf("<<report\n%sreport>>\n", out.String())
}

func idMap(text string) [][]string {
	var lines [][]string
	for line := range strings.SplitSeq(strings.TrimSpace(text), "\n") {
		lines = append(lines, strings.Fields(line))
	}
	slices.SortStableFunc(lines[min(1, len(lines)):], func(a, b []string) int { return strings.Compare(a[0], b[0]) })
	return lines
}

func lastLine(out, containing string) string {
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], containing) {
			return lines[i]
		}
	}
	return ""
}
