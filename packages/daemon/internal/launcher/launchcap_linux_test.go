//go:build linux

package launcher

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestLaunchReporterCapability runs the capability verifier on a fixture installation owned by the
// test user. Each row holds its checks in one subtest; every check starts from a fresh fixture.
func TestLaunchReporterCapability(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		checks []launchCapabilityCheck
	}{
		{"missing", []launchCapabilityCheck{
			{name: "no manifest", mutate: func(t *testing.T, f *launchFixture) { f.remove(t, launchFixtureManifest) }},
			{name: "no installation directory", mutate: func(t *testing.T, f *launchFixture) { f.remove(t, "opt/agent/omp") }},
			{name: "another resolved entry", detect: "/usr/local/bin/omp"},
		}},
		{"matching", []launchCapabilityCheck{
			{name: "installed chain", available: true},
			{name: "indented and reordered manifest", available: true, mutate: func(t *testing.T, f *launchFixture) {
				f.write(t, launchFixtureManifest, f.manifestText(true))
			}},
		}},
		{"changed-bytes", []launchCapabilityCheck{
			{name: "outer wrapper", symptom: "digest", mutate: flipFixtureByte("opt/agent/omp/omp")},
			{name: "second wrapper", symptom: "digest", mutate: flipFixtureByte("opt/agent/omp/omp.real")},
			{name: "reaper", symptom: "digest", mutate: flipFixtureByte("opt/agent/omp/omp-reaper")},
			{name: "session helper", symptom: "digest", mutate: flipFixtureByte("usr/local/bin/theorem-session")},
			{name: "appended reaper byte", symptom: "digest", mutate: func(t *testing.T, f *launchFixture) {
				f.write(t, "opt/agent/omp/omp-reaper", launchFixtureContents["opt/agent/omp/omp-reaper"]+"\n")
			}},
		}},
		{"wrong-owner", []launchCapabilityCheck{
			{name: "another test owner", symptom: "wrong owner", mutate: func(_ *testing.T, f *launchFixture) { f.owner++ }},
		}},
		{"symlink", []launchCapabilityCheck{
			{name: "second wrapper", symptom: "symlink", mutate: linkFixtureCopy("opt/agent/omp/omp.real")},
			{name: "manifest", symptom: "symlink", mutate: linkFixtureCopy(launchFixtureManifest)},
			{name: "installation directory", symptom: "symlink", mutate: linkFixtureCopy("opt/agent/omp")},
			{name: "compiled entry", symptom: "symlink", mutate: linkFixtureCopy("opt/omp/bin/omp.real")},
		}},
		{"writable", []launchCapabilityCheck{
			{name: "group-writable directory", symptom: "writable", mutate: chmodFixture("opt/agent", 0o775)},
			{name: "world-writable reaper", symptom: "writable", mutate: chmodFixture("opt/agent/omp/omp-reaper", 0o757)},
			{name: "group-writable manifest", symptom: "writable", mutate: chmodFixture(launchFixtureManifest, 0o664)},
			{name: "world-writable anchor", symptom: "writable", mutate: chmodFixture(".", 0o757)},
			{name: "group-writable interpreter behind a link", symptom: "writable", mutate: chmodFixture("usr/bin/python3.13", 0o775)},
		}},
		{"bad-schema", []launchCapabilityCheck{
			{name: "extra field", symptom: "fields", mutate: editFixtureManifest(`"version":1,`, `"version":1,"extra":true,`)},
			{name: "missing field", symptom: "fields", mutate: func(t *testing.T, f *launchFixture) {
				text := f.manifestText(false)
				f.write(t, launchFixtureManifest, text[:strings.Index(text, `,"session_helper_sha256"`)]+"}")
			}},
			{name: "duplicate field", symptom: "duplicate", mutate: editFixtureManifest(`"version":1,`, `"version":1,"version":1,`)},
			{name: "array", symptom: "JSON object", mutate: func(t *testing.T, f *launchFixture) {
				f.write(t, launchFixtureManifest, "["+f.manifestText(false)+"]")
			}},
			{name: "trailing data", symptom: "after", mutate: func(t *testing.T, f *launchFixture) {
				f.write(t, launchFixtureManifest, f.manifestText(false)+"{}")
			}},
			{name: "uppercase digest", symptom: "digest field", mutate: func(t *testing.T, f *launchFixture) {
				digest := f.digest("opt/agent/omp/omp-reaper")
				f.write(t, launchFixtureManifest, strings.Replace(f.manifestText(false), digest, strings.ToUpper(digest), 1))
			}},
			{name: "digest number", symptom: "digest field", mutate: func(t *testing.T, f *launchFixture) {
				f.write(t, launchFixtureManifest, strings.Replace(f.manifestText(false), `"`+f.digest("opt/agent/omp/omp-reaper")+`"`, "1", 1))
			}},
			{name: "short digest", symptom: "digest field", mutate: func(t *testing.T, f *launchFixture) {
				digest := f.digest("opt/agent/omp/omp-reaper")
				f.write(t, launchFixtureManifest, strings.Replace(f.manifestText(false), digest, digest[1:], 1))
			}},
			{name: "oversize", symptom: "size", mutate: func(t *testing.T, f *launchFixture) {
				f.write(t, launchFixtureManifest, f.manifestText(false)+strings.Repeat(" ", 2048))
			}},
			{name: "empty", symptom: "size", mutate: func(t *testing.T, f *launchFixture) { f.write(t, launchFixtureManifest, "") }},
		}},
		{"wrong-version", []launchCapabilityCheck{
			{name: "version 2", symptom: "version", mutate: editFixtureManifest(`"version":1,`, `"version":2,`)},
			{name: "version string", symptom: "version", mutate: editFixtureManifest(`"version":1,`, `"version":"1",`)},
			{name: "version 1.0", symptom: "version", mutate: editFixtureManifest(`"version":1,`, `"version":1.0,`)},
			{name: "version 0", symptom: "version", mutate: editFixtureManifest(`"version":1,`, `"version":0,`)},
			{name: "no version", symptom: "version", mutate: editFixtureManifest(`"version":1,`, ``)},
		}},
		{"wrong-entry", []launchCapabilityCheck{
			{name: "another outer", symptom: "entry", mutate: func(_ *testing.T, f *launchFixture) { f.entry = "/other/omp" }},
			{name: "entry link to the second wrapper", symptom: "points to", mutate: func(t *testing.T, f *launchFixture) {
				f.remove(t, "opt/omp/bin/omp")
				f.symlink(t, "/opt/agent/omp/omp.real", "opt/omp/bin/omp")
			}},
			{name: "entry copy instead of a link", symptom: "points to", mutate: func(t *testing.T, f *launchFixture) {
				f.remove(t, "opt/omp/bin/omp")
				f.create(t, "opt/omp/bin/omp", launchFixtureContents["opt/agent/omp/omp"], 0o755)
			}},
			{name: "script entry backing", symptom: "ELF", mutate: func(t *testing.T, f *launchFixture) {
				f.write(t, "opt/omp/bin/omp.real", "#!/bin/sh\nexit 0\n")
			}},
			{name: "outer in the root's omp directory", symptom: "unexpected launch reporter entry", mutate: setFixtureEntry("/omp/omp")},
			{name: "outer outside an omp directory", symptom: "unexpected launch reporter entry", mutate: setFixtureEntry("/opt/agent/bin/omp")},
			{name: "the entry as its own outer", symptom: "unexpected launch reporter entry", mutate: setFixtureEntry(launchEntry)},
			{name: "relative outer", symptom: "unexpected launch reporter entry", mutate: setFixtureEntry("opt/agent/omp/omp")},
			{name: "outer with a dot-dot", symptom: "unexpected launch reporter entry", mutate: setFixtureEntry("/opt/agent/omp/../omp/omp")},
		}},
		{"another-home", []launchCapabilityCheck{
			{name: "installed chain", available: true, mutate: moveFixtureHome("srv/tools")},
			{name: "no manifest", mutate: func(t *testing.T, f *launchFixture) {
				moveFixtureHome("srv/tools")(t, f)
				f.remove(t, "srv/tools/omp/launch-report-v1.json")
			}},
			{name: "no shared helper", symptom: "/srv/tools/session-home", mutate: func(t *testing.T, f *launchFixture) {
				moveFixtureHome("srv/tools")(t, f)
				f.remove(t, "srv/tools/session-home")
			}},
			{name: "no wrapper program", symptom: "/srv/tools/omp/route-drift", mutate: func(t *testing.T, f *launchFixture) {
				moveFixtureHome("srv/tools")(t, f)
				f.remove(t, "srv/tools/omp/route-drift")
			}},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, check := range row.checks {
				fixture := newLaunchFixture(t)
				if check.mutate != nil {
					check.mutate(t, fixture)
				}
				var available bool
				var err error
				if check.detect != "" {
					available, err = detectLaunchReporter(check.detect)
				} else {
					available, err = fixture.verify(t)
				}
				if available != check.available {
					t.Fatalf("%s: capability = %t, %v; want %t", check.name, available, err, check.available)
				}
				if check.symptom == "" {
					if err != nil {
						t.Fatalf("%s: %v; want no error", check.name, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), check.symptom) {
					t.Fatalf("%s: %v; want a refusal naming %q", check.name, err, check.symptom)
				}
			}
		})
	}
}

// launchOwnerHelperEnv holds the fixture directory and the file to give another owner, for the
// helper copy of TestLaunchReporterRefusesAForeignOwnerInTheChain.
const launchOwnerHelperEnv = "LEGION_TEST_LAUNCH_OWNER_HELPER"

// launchOwnerNoMount is the helper's exit status where its mount namespace takes no mount, as in a
// container whose security profile refuses mount.
const launchOwnerNoMount = 3

func init() { helperChildVariables = append(helperChildVariables, launchOwnerHelperEnv) }

// launchForeignOwnerFiles are files deep in the checked chain whose bytes no digest pins, so a file of
// the same kind and mode but of another owner is refused by the owner check alone: the compiled entry
// in the entry's directory, the interpreter behind a link, and a helper in the installation's home.
var launchForeignOwnerFiles = []string{"opt/omp/bin/omp.real", "usr/bin/python3.13", "opt/agent/session-home"}

// TestLaunchReporterRefusesAForeignOwnerInTheChain checks the owner of each path the verifier walks,
// not only the anchor's: an installation owned as expected but for one file deep in the chain is
// refused, naming that file. Where the test may give a file to another user, the file is given to
// user 65534 in place; elsewhere a copy of the test runs as root of a user and mount namespace of its
// own, where the installation's owner is root, and binds a file of an owner that namespace does not
// map over the fixture's file. Where neither can be done the case skips, and fails in GitHub Actions
// (skipOutsideCI), as the cases that need a role's namespaces do.
func TestLaunchReporterRefusesAForeignOwnerInTheChain(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	chown := os.Lchown(probe, 65534, 65534) == nil
	for _, name := range launchForeignOwnerFiles {
		t.Run(filepath.Base(name), func(t *testing.T) {
			t.Parallel()
			f := newLaunchFixture(t)
			if chown {
				t.Log(requireOnlyTheOwnerRefuses(t, f, name, func(path string) (uint32, error) {
					return 65534, os.Lchown(path, 65534, 65534)
				}))
				return
			}
			helper := exec.Command(self, reentry(t, "TestLaunchOwnerHelper")...)
			helper.Env = append(os.Environ(), launchOwnerHelperEnv+"="+f.dir+"\n"+name)
			helper.WaitDelay = time.Second
			helper.SysProcAttr = &syscall.SysProcAttr{
				Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
				UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
				GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
				GidMappingsEnableSetgroups: false,
			}
			said, err := helper.CombinedOutput()
			var exit *exec.ExitError
			switch {
			case err != nil && !errors.As(err, &exit):
				skipOutsideCI(t, "no user and mount namespace for the copy of the test: %v", err)
			case exit != nil && exit.ExitCode() == launchOwnerNoMount:
				skipOutsideCI(t, "the copy of the test in a user and mount namespace can mount nothing there: %s", said)
			case err != nil:
				t.Fatalf("the copy of the test in a user namespace: %v\n%s", err, said)
			}
			t.Logf("the copy of the test in a user namespace:\n%s", said)
		})
	}
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestLaunchOwnerHelper(t *testing.T) {
	plan := os.Getenv(launchOwnerHelperEnv)
	if plan == "" {
		return
	}
	dir, name, _ := strings.Cut(plan, "\n")
	if err := privateMounts(); err != nil {
		fmt.Println("make the mounts private:", err)
		os.Exit(launchOwnerNoMount)
	}
	fmt.Println(requireOnlyTheOwnerRefuses(t, &launchFixture{dir: dir, owner: 0, entry: "/opt/agent/omp/omp"}, name, bindForeignOwned))
	exitHelper(t)
}

// requireOnlyTheOwnerRefuses requires the fixture to verify, then gives one of its files another owner
// and requires a refusal that names that file's owner. It returns what it saw.
func requireOnlyTheOwnerRefuses(t *testing.T, f *launchFixture, name string, give func(string) (uint32, error)) string {
	t.Helper()
	if available, err := f.verify(t); !available || err != nil {
		t.Fatalf("before %s has another owner: capability = %t, %v; want true", name, available, err)
	}
	owner, err := give(f.path(name))
	if err != nil {
		t.Fatalf("give %s another owner: %v", name, err)
	}
	if owner == f.owner {
		t.Fatalf("%s still has the installation's owner %d", name, owner)
	}
	available, err := f.verify(t)
	want := "launch reporter path /" + name + " has the wrong owner"
	if available || err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%s of owner %d, the installation's %d: capability = %t, %v; want a refusal naming %q", name, owner, f.owner, available, err, want)
	}
	return fmt.Sprintf("%s of owner %d, the installation's %d: refused: %v", name, owner, f.owner, err)
}

// bindForeignOwned binds a regular file of an owner the user namespace does not map over path, and
// returns the owner path shows then.
func bindForeignOwned(path string) (uint32, error) {
	for _, candidate := range []string{"/usr/bin/true", "/bin/true"} {
		var source unix.Stat_t
		if err := unix.Stat(candidate, &source); err != nil || source.Uid == 0 || source.Mode&unix.S_IFMT != unix.S_IFREG {
			continue
		}
		if err := unix.Mount(candidate, path, "", unix.MS_BIND, ""); err != nil {
			return 0, err
		}
		var bound unix.Stat_t
		if err := unix.Stat(path, &bound); err != nil {
			return 0, err
		}
		return bound.Uid, nil
	}
	return 0, errors.New("neither /usr/bin/true nor /bin/true is a regular file of an owner this namespace does not map")
}

type launchCapabilityCheck struct {
	name      string
	mutate    func(*testing.T, *launchFixture)
	detect    string // when set, call detectLaunchReporter with this outer path instead of the fixture
	available bool
	symptom   string // empty: no error
}

const launchFixtureManifest = "opt/agent/omp/launch-report-v1.json"

var launchFixtureContents = map[string]string{
	"opt/agent/omp/omp":                "#!/bin/sh\n# agent-session omp wrapper: fixture\nexec /opt/agent/omp/omp.real \"$@\"\n",
	"opt/agent/omp/omp.real":           "#!/bin/sh\nexec /opt/agent/omp/omp-reaper /opt/omp/bin/omp.real \"$@\"\n",
	"opt/agent/omp/omp-reaper":         "#!/usr/bin/python3 -I\nprint('fixture')\n",
	"usr/local/bin/theorem-session":    "\x7fELFfixture theorem-session\n",
	"opt/omp/bin/omp.real":             "\x7fELFfixture omp\n",
	"usr/bin/dash":                     "\x7fELFdash",
	"usr/bin/python3.13":               "\x7fELFpython",
	"usr/bin/readlink":                 "\x7fELFreadlink",
	"usr/bin/dirname":                  "\x7fELFdirname",
	"usr/bin/timeout":                  "\x7fELFtimeout",
	"opt/agent/session-home":           "#!/bin/sh\nexit 0\n",
	"opt/agent/omp/omp-settings-files": "#!/bin/sh\nexit 0\n",
	"opt/agent/farm-kubeconfig":        "#!/bin/sh\nexit 0\n",
	"opt/agent/omp/route-drift":        "#!/bin/sh\nexit 0\n",
}

// launchFixtureDigests names the manifest field for each digest-listed file, in the expected schema.
var launchFixtureDigests = [...]struct{ field, name string }{
	{"outer_sha256", "opt/agent/omp/omp"},
	{"wrapper_sha256", "opt/agent/omp/omp.real"},
	{"reaper_sha256", "opt/agent/omp/omp-reaper"},
	{"session_helper_sha256", "usr/local/bin/theorem-session"},
}

type launchFixture struct {
	dir   string
	owner uint32
	entry string
}

func newLaunchFixture(t *testing.T) *launchFixture {
	t.Helper()
	f := &launchFixture{dir: t.TempDir(), owner: uint32(os.Geteuid()), entry: "/opt/agent/omp/omp"}
	for name, content := range launchFixtureContents {
		f.create(t, name, content, 0o755)
	}
	for name, target := range map[string]string{
		"bin": "usr/bin", "usr/bin/sh": "dash", "usr/bin/python3": "python3.13", "opt/omp/bin/omp": "/opt/agent/omp/omp",
	} {
		f.symlink(t, target, name)
	}
	f.create(t, launchFixtureManifest, f.manifestText(false), 0o644)
	return f
}

func (f *launchFixture) path(name string) string {
	return filepath.Join(f.dir, filepath.FromSlash(name))
}

func (f *launchFixture) create(t *testing.T, name, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path(name)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.path(name), []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// writeLaunchCapabilityFixture builds a valid fixture installation owned by the test user and returns
// its held root, the manifest path and the manifest text.
func writeLaunchCapabilityFixture(t *testing.T) (*os.File, string, string) {
	t.Helper()
	f := newLaunchFixture(t)
	root, err := os.Open(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, f.path(launchFixtureManifest), f.manifestText(false)
}

// write replaces a file's bytes and keeps its mode.
func (f *launchFixture) write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(f.path(name), []byte(content), 0); err != nil {
		t.Fatal(err)
	}
}

func (f *launchFixture) remove(t *testing.T, name string) {
	t.Helper()
	if err := os.RemoveAll(f.path(name)); err != nil {
		t.Fatal(err)
	}
}

func (f *launchFixture) symlink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, f.path(name)); err != nil {
		t.Fatal(err)
	}
}

func (f *launchFixture) digest(name string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(launchFixtureContents[name])))
}

// manifestText is the valid manifest for the fixture's original bytes, compact with version first, or
// indented with the fields in reverse order.
func (f *launchFixture) manifestText(indented bool) string {
	fields := []string{`"version":1`}
	for _, asset := range launchFixtureDigests {
		fields = append(fields, fmt.Sprintf(`"%s":"%s"`, asset.field, f.digest(asset.name)))
	}
	if !indented {
		return "{" + strings.Join(fields, ",") + "}"
	}
	for left, right := 0, len(fields)-1; left < right; left, right = left+1, right-1 {
		fields[left], fields[right] = fields[right], fields[left]
	}
	return "{\n  " + strings.Join(fields, ",\n  ") + "\n}\n"
}

func (f *launchFixture) verify(t *testing.T) (bool, error) {
	t.Helper()
	root, err := os.Open(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	return verifyLaunchReporter(root, f.owner, f.entry)
}

func flipFixtureByte(name string) func(*testing.T, *launchFixture) {
	return func(t *testing.T, f *launchFixture) {
		content := []byte(launchFixtureContents[name])
		content[len(content)-1] ^= 1
		f.write(t, name, string(content))
	}
}

// linkFixtureCopy moves a path aside and leaves a relative symlink to it, so the bytes still match.
func linkFixtureCopy(name string) func(*testing.T, *launchFixture) {
	return func(t *testing.T, f *launchFixture) {
		if err := os.Rename(f.path(name), f.path(name+".copy")); err != nil {
			t.Fatal(err)
		}
		f.symlink(t, filepath.Base(name)+".copy", name)
	}
}

func chmodFixture(name string, mode os.FileMode) func(*testing.T, *launchFixture) {
	return func(t *testing.T, f *launchFixture) {
		if err := os.Chmod(f.path(name), mode); err != nil {
			t.Fatal(err)
		}
	}
}

func setFixtureEntry(outer string) func(*testing.T, *launchFixture) {
	return func(_ *testing.T, f *launchFixture) { f.entry = outer }
}

// moveFixtureHome moves the fixture's installation to another home and links the entry to the
// moved outer wrapper, so each file the verifier reads is found only through the entry's link.
func moveFixtureHome(home string) func(*testing.T, *launchFixture) {
	return func(t *testing.T, f *launchFixture) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(f.path(home)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(f.path("opt/agent"), f.path(home)); err != nil {
			t.Fatal(err)
		}
		f.entry = "/" + home + "/omp/omp"
		f.remove(t, "opt/omp/bin/omp")
		f.symlink(t, f.entry, "opt/omp/bin/omp")
	}
}

func editFixtureManifest(old, replacement string) func(*testing.T, *launchFixture) {
	return func(t *testing.T, f *launchFixture) {
		text := f.manifestText(false)
		if !strings.Contains(text, old) {
			t.Fatalf("manifest has no %q", old)
		}
		f.write(t, launchFixtureManifest, strings.Replace(text, old, replacement, 1))
	}
}
