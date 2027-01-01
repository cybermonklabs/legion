package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/toolusers"
)

// fakeHost is a machine whose accounts, owners, file capabilities and services the test keeps. An
// owner and capabilities follow the file's inode, as across a rename; chown clears capabilities,
// as the kernel does.
type fakeHost struct {
	euid      int
	accounts  map[string]toolusers.User
	owners    map[uint64][2]uint32
	caps      map[uint64]string
	calls     [][]string
	untrusted error
}

func newFakeHost() *fakeHost {
	return &fakeHost{
		accounts: map[string]toolusers.User{
			"alice": {Name: "alice", UID: 3000, GID: 3000},
			"bob":   {Name: "bob", UID: 3001, GID: 3001},
			"root":  {Name: "root"},
		},
		owners: map[uint64][2]uint32{},
		caps:   map[uint64]string{},
	}
}

func inode(path string) (uint64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	return info.Sys().(*syscall.Stat_t).Ino, nil
}

func (h *fakeHost) Euid() int { return h.euid }

func (h *fakeHost) Account(_ context.Context, name string) (toolusers.User, bool, error) {
	u, ok := h.accounts[name]
	return u, ok, nil
}

func (h *fakeHost) AddServiceUser(_ context.Context, name, home string) error {
	h.calls = append(h.calls, []string{"useradd", name, home})
	h.accounts[name] = toolusers.User{Name: name, UID: 990, GID: 990, Home: home}
	return nil
}

func (h *fakeHost) Owner(path string) (uint32, uint32, error) {
	ino, err := inode(path)
	if err != nil {
		return 0, 0, err
	}
	if o, ok := h.owners[ino]; ok {
		return o[0], o[1], nil
	}
	return uint32(os.Getuid()), uint32(os.Getgid()), nil
}

func (h *fakeHost) Chown(path string, uid, gid uint32) error {
	ino, err := inode(path)
	if err != nil {
		return err
	}
	h.owners[ino] = [2]uint32{uid, gid}
	delete(h.caps, ino)
	return nil
}

func (h *fakeHost) Capabilities(path string) (string, error) {
	ino, err := inode(path)
	return h.caps[ino], err
}

func (h *fakeHost) SetCapabilities(path, caps string) error {
	ino, err := inode(path)
	if err != nil {
		return err
	}
	h.calls = append(h.calls, []string{"setcap", caps, path})
	h.caps[ino] = caps
	return nil
}

func (h *fakeHost) TrustedExecutable(string) error { return h.untrusted }

func (h *fakeHost) LoadToolUsers(_ context.Context, path string, executorUID uint32) (map[string]toolusers.User, error) {
	var list toolUsersList
	if err := readYAML(path, &list); err != nil {
		return nil, err
	}
	users := map[string]toolusers.User{}
	for _, name := range list.Users {
		u, ok := h.accounts[name]
		if !ok || u.UID == 0 || u.UID == executorUID {
			return nil, fmt.Errorf("tool users: user %q is not an allowed canonical user", name)
		}
		users[name] = u
	}
	return users, nil
}

func (h *fakeHost) Systemctl(_ context.Context, args ...string) error {
	h.calls = append(h.calls, append([]string{"systemctl"}, args...))
	return nil
}

type setupRig struct {
	t              *testing.T
	root           string
	host           *fakeHost
	helper, reaper hostBinary
}

const (
	testHelperPath = "/usr/local/libexec/legion/legion-toolwrap-p1"
	testReaperPath = "/usr/local/libexec/legion/legion-toolreap-p1"
)

func newSetupRig(t *testing.T) *setupRig {
	t.Helper()
	r := &setupRig{t: t, root: t.TempDir(), host: newFakeHost()}
	for _, dir := range []string{"/etc/systemd/system", "/var/lib"} {
		if err := os.MkdirAll(filepath.Join(r.root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	release := t.TempDir()
	r.helper = hostBinary{source: filepath.Join(release, "legion-toolwrap"), path: testHelperPath, caps: helperCapabilities}
	r.reaper = hostBinary{source: filepath.Join(release, "legion-toolreap"), path: testReaperPath}
	for _, b := range []hostBinary{r.helper, r.reaper} {
		if err := os.WriteFile(b.source, []byte("#!"+b.path+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r *setupRig) run(flags setupHostFlags) (string, error) {
	r.t.Helper()
	r.host.calls = nil
	var out bytes.Buffer
	s := &hostSetup{root: r.root, sys: r.host, out: &out, exe: "/usr/local/bin/legion-harness", helper: r.helper, reaper: r.reaper}
	err := s.run(context.Background(), flags)
	return out.String(), err
}

func (r *setupRig) mustRun(flags setupHostFlags) string {
	r.t.Helper()
	out, err := r.run(flags)
	if err != nil {
		r.t.Fatalf("setup-host: %v\n%s", err, out)
	}
	return out
}

// snapshot is every file's contents, mode, owner and modification time under the rig's root.
func (r *setupRig) snapshot() map[string]string {
	r.t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(r.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		uid, gid, err := r.host.Owner(path)
		if err != nil {
			return err
		}
		caps, err := r.host.Capabilities(path)
		if err != nil {
			return err
		}
		// A directory's time moves whenever a file in it is replaced, so only files carry theirs.
		state := fmt.Sprintf("%v %d:%d caps=%q", info.Mode(), uid, gid, caps)
		if !d.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			state += " " + info.ModTime().Format(time.RFC3339Nano) + " " + string(data)
		}
		files[strings.TrimPrefix(path, r.root)] = state
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return files
}

func (r *setupRig) expect(path string, mode fs.FileMode, uid, gid uint32) {
	r.t.Helper()
	full := filepath.Join(r.root, path)
	info, err := os.Lstat(full)
	if err != nil {
		r.t.Fatal(err)
	}
	haveUID, haveGID, err := r.host.Owner(full)
	if err != nil {
		r.t.Fatal(err)
	}
	if info.Mode().Perm() != mode || haveUID != uid || haveGID != gid {
		r.t.Errorf("%s is %04o %d:%d; want %04o %d:%d", path, info.Mode().Perm(), haveUID, haveGID, mode, uid, gid)
	}
}

func (r *setupRig) read(path string) string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.root, path))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(data)
}

func TestSetupHostRefusesWithoutRoot(t *testing.T) {
	t.Parallel()
	r := newSetupRig(t)
	r.host.euid = 1000
	if _, err := r.run(setupHostFlags{allow: []string{"alice=alice@example.com"}}); err == nil || !strings.Contains(err.Error(), "sudo legion-harness setup-host") {
		t.Fatalf("setup-host as a user = %v; want a refusal naming sudo", err)
	}
	for _, made := range []string{hostConfigDir, hostStateDir, testHelperPath} {
		if _, err := os.Lstat(filepath.Join(r.root, made)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("the refused run made %s: %v", made, err)
		}
	}
}

func TestSetupHost(t *testing.T) {
	t.Parallel()
	r := newSetupRig(t)
	out := r.mustRun(setupHostFlags{allow: []string{"alice=alice@example.com"}})
	if !slices.ContainsFunc(r.host.calls, func(c []string) bool { return c[0] == "useradd" && c[1] == hostServiceUser }) {
		t.Errorf("the first run created no %s: %v", hostServiceUser, r.host.calls)
	}
	exec := r.host.accounts[hostServiceUser]
	r.expect(hostStateDir, 0o700, exec.UID, exec.GID)
	r.expect(hostStateDir+"/records", 0o700, exec.UID, exec.GID)
	r.expect(hostConfigDir, 0o750, 0, exec.GID)
	for _, file := range []string{hostToolUsersFile, hostPeerUsersFile, hostConfigFile} {
		r.expect(file, 0o640, 0, exec.GID)
	}
	r.expect(hostUnitPath, 0o644, 0, 0)
	r.expect(testHelperPath, 0o750, 0, exec.GID)
	r.expect(testReaperPath, 0o755, 0, 0)
	for path, want := range map[string]string{testHelperPath: helperCapabilities, testReaperPath: ""} {
		if got, err := r.host.Capabilities(filepath.Join(r.root, path)); err != nil || got != want {
			t.Errorf("%s has capabilities %q, %v; want %q", path, got, err, want)
		}
	}
	if got := r.read(hostToolUsersFile); got != "users:\n    - alice\n" {
		t.Errorf("tool-users.yaml = %q", got)
	}
	if got := r.read(hostPeerUsersFile); got != "people:\n    alice: alice@example.com\n" {
		t.Errorf("peer-users.yaml = %q", got)
	}
	if got := r.read(hostUnitPath); !strings.Contains(got, "TasksMax=1024\n") {
		t.Errorf("unit for one user:\n%s", got)
	}
	wantCalls := [][]string{
		{"useradd", hostServiceUser, hostStateDir},
		{"setcap", helperCapabilities, filepath.Join(r.root, testHelperPath)},
		{"systemctl", "daemon-reload"}, {"systemctl", "enable", hostUnitName}, {"systemctl", "restart", hostUnitName},
	}
	if !slices.EqualFunc(r.host.calls, wantCalls, slices.Equal) {
		t.Errorf("first run calls = %v, want %v", r.host.calls, wantCalls)
	}
	if strings.Contains(out, "in place") && !strings.Contains(out, "created") {
		t.Errorf("the first run created nothing:\n%s", out)
	}

	before := r.snapshot()
	out = r.mustRun(setupHostFlags{allow: []string{"alice=alice@example.com"}})
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(line, "in place") {
			t.Errorf("the second run changed something: %q\n%s", line, out)
		}
	}
	if after := r.snapshot(); !mapsEqual(before, after) {
		t.Errorf("the second run changed files:\nbefore %v\nafter  %v", before, after)
	}
	if want := [][]string{{"systemctl", "enable", hostUnitName}, {"systemctl", "start", hostUnitName}}; !slices.EqualFunc(r.host.calls, want, slices.Equal) {
		t.Errorf("second run calls = %v, want %v", r.host.calls, want)
	}

	r.mustRun(setupHostFlags{allow: []string{"bob=bob@example.com"}})
	after := r.snapshot()
	for path, state := range before {
		changed := after[path] != state
		want := path == hostToolUsersFile || path == hostPeerUsersFile || path == hostUnitPath
		if changed != want {
			t.Errorf("--allow bob changed %s: %v, want %v", path, changed, want)
		}
	}
	if got := r.read(hostToolUsersFile); got != "users:\n    - alice\n    - bob\n" {
		t.Errorf("tool-users.yaml after --allow bob = %q", got)
	}
	if got := r.read(hostUnitPath); !strings.Contains(got, "TasksMax=2048\n") {
		t.Errorf("unit for two users:\n%s", got)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestSetupHostRefusesBadUsers(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		allow []string
		want  string
	}{
		"root":                      {[]string{"root=root@example.com"}, "never run as root"},
		"the service's user":        {[]string{hostServiceUser + "=x@example.com"}, "never run as " + hostServiceUser},
		"no person":                 {[]string{"alice"}, "<user>=<person's email>"},
		"not an email":              {[]string{"alice=Alice"}, "lowercase email"},
		"one user for two people":   {[]string{"alice=alice@example.com,alice=bob@example.com"}, "both"},
		"an unknown account":        {[]string{"carol=carol@example.com"}, `"carol"`},
		"two users for one person":  {[]string{"alice=alice@example.com", "bob=alice@example.com"}, "both map to alice@example.com"},
		"nobody allowed on a fresh": {nil, "--allow"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSetupRig(t)
			if _, err := r.run(setupHostFlags{allow: tc.allow}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("--allow %v = %v; want an error naming %s", tc.allow, err, tc.want)
			}
			if _, err := os.Lstat(filepath.Join(r.root, hostToolUsersFile)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("a refused --allow left tool-users.yaml: %v", err)
			}
		})
	}
	r := newSetupRig(t)
	r.mustRun(setupHostFlags{allow: []string{"alice=alice@example.com"}})
	if _, err := r.run(setupHostFlags{allow: []string{"alice=other@example.com"}}); err == nil || !strings.Contains(err.Error(), "already gives alice the authority of alice@example.com") {
		t.Fatalf("remapping alice = %v; want a refusal naming the mapping", err)
	}
	if got := r.read(hostPeerUsersFile); got != "people:\n    alice: alice@example.com\n" {
		t.Errorf("a refused remap changed peer-users.yaml: %q", got)
	}
}

func TestSetupHostRefusesAnExecutableOthersMayWrite(t *testing.T) {
	t.Parallel()
	r := newSetupRig(t)
	r.host.untrusted = errors.New("/home/alice/bin is writable by group or others")
	if _, err := r.run(setupHostFlags{allow: []string{"alice=alice@example.com"}}); err == nil || !strings.Contains(err.Error(), "/home/alice/bin") {
		t.Fatalf("an untrusted binary = %v; want a refusal naming it", err)
	}
}

func TestSetupHostKeepsCredentials(t *testing.T) {
	t.Parallel()
	r := newSetupRig(t)
	home := t.TempDir()
	original := filepath.Join(home, "db.dsn")
	if err := os.WriteFile(original, []byte("postgres://one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	flags := setupHostFlags{allow: []string{"alice=alice@example.com"}, credentials: []string{"db=" + original}}
	r.mustRun(flags)
	exec := r.host.accounts[hostServiceUser]
	r.expect(hostConfigDir+"/db", 0o640, 0, exec.GID)
	if got := r.read(hostConfigDir + "/db"); got != "postgres://one\n" {
		t.Errorf("copied credential = %q", got)
	}
	if data, err := os.ReadFile(original); err != nil || string(data) != "postgres://one\n" {
		t.Errorf("the original changed: %q, %v", data, err)
	}
	if got := r.read(hostConfigFile); !strings.Contains(got, "postgres_dsn_file: "+hostConfigDir+"/db") {
		t.Errorf("harness.yaml does not name the copied DSN:\n%s", got)
	}
	other := filepath.Join(home, "other.dsn")
	if err := os.WriteFile(other, []byte("postgres://two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	flags.credentials = []string{"db=" + other}
	if _, err := r.run(flags); err == nil || !strings.Contains(err.Error(), "--replace db") {
		t.Fatalf("a different credential = %v; want a refusal naming --replace", err)
	}
	if got := r.read(hostConfigDir + "/db"); got != "postgres://one\n" {
		t.Errorf("the refused run overwrote the credential: %q", got)
	}
	flags.replace = []string{"db"}
	r.mustRun(flags)
	if got := r.read(hostConfigDir + "/db"); got != "postgres://two\n" {
		t.Errorf("--replace db left %q", got)
	}
	for _, bad := range []string{"harness.yaml=" + other, "tool-users.yaml=" + other, "../db=" + other, "db"} {
		if _, err := r.run(setupHostFlags{allow: []string{"alice=alice@example.com"}, credentials: []string{bad}}); err == nil {
			t.Errorf("--credential %s was accepted", bad)
		}
	}
}

func TestUnitSettings(t *testing.T) {
	t.Parallel()
	unit, err := renderHostUnit("/usr/local/bin/legion-harness", 3)
	if err != nil {
		t.Fatal(err)
	}
	text := string(unit)
	for _, want := range []string{
		"\nUser=" + hostServiceUser + "\n",
		"\nExecStart=/usr/local/bin/legion-harness run --config " + hostConfigFile + " --listen unix:" + hostSocket + "\n",
		"\nRuntimeDirectory=legion-harness\n",
		"\nDelegate=yes\n",
		"\nKillMode=process\n",
		"\nTasksMax=3072\n",
		"\nWantedBy=multi-user.target\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the unit lacks %q:\n%s", strings.TrimSpace(want), text)
		}
	}
	for _, setting := range []string{"PrivateTmp", "ProtectHome", "ProtectSystem", "ReadOnlyPaths", "NoNewPrivileges", "{{", "<no value>"} {
		if strings.Contains(text, setting) {
			t.Errorf("the unit sets %s:\n%s", setting, text)
		}
	}
}
