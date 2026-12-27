package launcher

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// poolRoles are the roles the tests' warm pod runs.
var poolRoles = []string{"architect", "tester"}

// poolRolesDir is a warm pod's roles directory as its roles container mounts it: each role's
// launcher, gh, private and state directories, the pool token's directory and the store-token
// directory, every one empty but the pool token.
func poolRolesDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, role := range poolRoles {
		for _, sub := range []string{RoleLauncherDir, RoleGHDir, RolePrivateDir, RoleStateDir} {
			if err := os.MkdirAll(filepath.Join(dir, role, sub), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, sub := range []string{PoolTokenDirName, StoreTokenDirName, WorkspaceInitTempDirName} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, PoolTokenDirName, LauncherTokenFile), []byte("pool-token\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	return dir
}

// testAdoption is an adoption of issue for the warm pod whose roles directory is dir: its
// provision writes `provisioned <issue>` to dir/provisioned, and every secret it carries names
// the issue, so a file one adoption wrote is told from another's.
func testAdoption(dir, issue string) shimwire.LauncherAdopt {
	roles := map[string]shimwire.LauncherAdoptRole{}
	for _, role := range poolRoles {
		roles[role] = shimwire.LauncherAdoptRole{
			LauncherToken: "launcher-" + role + "-" + issue,
			GH:            map[string]string{"acme/hosts.yml": "token-" + role + "-" + issue, "renames.txt": ""},
		}
	}
	return shimwire.LauncherAdopt{
		ID: "adopt-" + issue, Issue: issue, Repo: "acme/widgets", DefaultBranch: "main",
		Workspace: "/vws/workspaces/acme/widgets/" + strings.ToLower(issue),
		InitArgv:  []string{"/bin/sh", "-c", `printf 'provisioned %s\n' "$ISSUE" >> "$MARK"`},
		InitEnv:   []string{"ISSUE=" + issue, "MARK=" + filepath.Join(dir, "provisioned")},
		Provision: map[string]string{"LEGION_PROVISION_TOKEN": "github-" + issue, "LEGION_GIT_CACHE_CA": "ca-" + issue, "ca.crt": "ca-" + issue},
		Roles:     roles,
	}
}

// filesUnder is every regular file under dir, by its path relative to dir, with what it holds.
func filesUnder(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		files[rel] = string(body)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func newTestPoolLink(t *testing.T, dir string) *poolLink {
	t.Helper()
	link, err := newPoolLink(Config{RolesDir: dir, Roles: poolRoles, Sandbox: "pool-legion-acme-widgets-0a1b2c3d-0", PodUID: "uid-pool"}, &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	return link
}

// The pool launcher writes the git cache's token and CA into the store-token directory under the
// roles directory, where the vws sidecar's mount of the same volume reads them, each role's
// launcher token and gh files under that role's own directory, every file owner-only, and runs the
// workspace provision once with the environment the adoption names. A second adoption of the same
// issue writes each file anew and provisions nothing again. The control: before the adoption the
// directories hold the pool token alone, so the files read afterwards are the adoption's.
func TestPoolLauncherWritesTheStoreTokenAndRoleFiles(t *testing.T) {
	t.Parallel()
	dir := poolRolesDir(t)
	if got := filesUnder(t, dir); len(got) != 1 || got[filepath.Join(PoolTokenDirName, LauncherTokenFile)] != "pool-token\n" {
		t.Fatalf("control: before any adoption the roles directory holds %v, want the pool token alone", got)
	}
	link := newTestPoolLink(t, dir)
	ctx := testwait.Context(t)
	if answer := link.adopt(ctx, testAdoption(dir, "ACME-7")); !answer.OK || answer.Issue != "ACME-7" {
		t.Fatalf("adopt = %+v, want OK for ACME-7", answer)
	}
	want := map[string]string{
		filepath.Join(PoolTokenDirName, LauncherTokenFile):         "pool-token\n",
		filepath.Join(StoreTokenDirName, "LEGION_PROVISION_TOKEN"): "github-ACME-7",
		filepath.Join(StoreTokenDirName, "LEGION_GIT_CACHE_CA"):    "ca-ACME-7",
		filepath.Join(StoreTokenDirName, "ca.crt"):                 "ca-ACME-7",
		"provisioned": "provisioned ACME-7\n",
	}
	for _, role := range poolRoles {
		want[filepath.Join(role, RoleLauncherDir, LauncherTokenFile)] = "launcher-" + role + "-ACME-7\n"
		want[filepath.Join(role, RoleGHDir, "acme", "hosts.yml")] = "token-" + role + "-ACME-7"
		want[filepath.Join(role, RoleGHDir, "renames.txt")] = ""
	}
	if got := filesUnder(t, dir); !maps.Equal(got, want) {
		t.Fatalf("after the adoption the roles directory holds %v, want %v", got, want)
	}
	for rel := range want {
		if rel == "provisioned" || strings.HasPrefix(rel, PoolTokenDirName) {
			continue
		}
		info, err := os.Stat(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != adoptedFileMode {
			t.Errorf("%s has mode %v, want %v", rel, info.Mode().Perm(), fs.FileMode(adoptedFileMode))
		}
	}
	link.markReady()
	select {
	case <-link.ready:
	default:
		t.Fatal("the pool launcher is not ready after its adoption's provision succeeded")
	}
	if got := link.adopted(); got != "/vws/workspaces/acme/widgets/acme-7" {
		t.Errorf("adopted workspace = %q", got)
	}
	again := testAdoption(dir, "ACME-7")
	again.ID = "adopt-again"
	again.Provision["LEGION_PROVISION_TOKEN"] = "github-refreshed"
	if answer := link.adopt(ctx, again); !answer.OK {
		t.Fatalf("a second adoption of the same issue = %+v, want OK", answer)
	}
	got := filesUnder(t, dir)
	if got[filepath.Join(StoreTokenDirName, "LEGION_PROVISION_TOKEN")] != "github-refreshed" {
		t.Errorf("the second adoption left the store token %q, want it rewritten", got[filepath.Join(StoreTokenDirName, "LEGION_PROVISION_TOKEN")])
	}
	if got["provisioned"] != "provisioned ACME-7\n" {
		t.Errorf("the second adoption provisioned again: %q", got["provisioned"])
	}
}

// A pool launcher adopted for one issue refuses an adoption of another, writing nothing: every
// file under the roles directory is the first issue's afterwards, and the provision does not run
// again. It refuses too, writing nothing, an adoption whose roles are not the roles the pod runs,
// and one Validate refuses. The control is the same launcher's adoption of its own issue again,
// which does write, so the comparison sees a write where there is one.
func TestPoolLauncherWritesNoSecretOfAnotherIssue(t *testing.T) {
	t.Parallel()
	dir := poolRolesDir(t)
	link := newTestPoolLink(t, dir)
	ctx := testwait.Context(t)
	if answer := link.adopt(ctx, testAdoption(dir, "ACME-7")); !answer.OK {
		t.Fatalf("adopt ACME-7 = %+v", answer)
	}
	before := filesUnder(t, dir)
	other := testAdoption(dir, "ACME-8")
	extra := testAdoption(dir, "ACME-7")
	extra.Roles["reviewer"] = shimwire.LauncherAdoptRole{LauncherToken: "launcher-reviewer-ACME-7"}
	bad := testAdoption(dir, "ACME-7")
	bad.Roles["tester"] = shimwire.LauncherAdoptRole{LauncherToken: "x", GH: map[string]string{"../architect/gh/acme/hosts.yml": "planted"}}
	for name, f := range map[string]shimwire.LauncherAdopt{"another issue": other, "a role the pod does not run": extra, "a gh path out of the role's directory": bad} {
		answer := link.adopt(ctx, f)
		if answer.OK || answer.Error == "" || answer.Issue != "ACME-7" {
			t.Errorf("%s: adopt = %+v, want a refusal naming the pod adopted for ACME-7", name, answer)
		}
		if after := filesUnder(t, dir); !maps.Equal(after, before) {
			t.Errorf("%s: the refused adoption changed the roles directory from %v to %v", name, before, after)
		}
	}
	control := testAdoption(dir, "ACME-7")
	control.Roles["tester"] = shimwire.LauncherAdoptRole{LauncherToken: "launcher-tester-rotated"}
	if answer := link.adopt(ctx, control); !answer.OK {
		t.Fatalf("control: the pod's own issue adopted again = %+v, want OK", answer)
	}
	if after := filesUnder(t, dir); maps.Equal(after, before) {
		t.Error("control: an adoption of the pod's own issue changed nothing the comparison could see")
	}
}

// The adoption's workspace provision runs within a bound, workspace.ProvisionBound in a pod: one
// that runs past it is stopped, its process group with it, and the adoption is refused with the
// bound named, the pod staying adopted for its issue and serving no role, so the daemon's next
// adoption runs the provision again. The control is a provision that ends within the same short
// bound, which the next adoption runs and the launcher answers OK.
func TestPoolLauncherBoundsTheProvision(t *testing.T) {
	t.Parallel()
	dir := poolRolesDir(t)
	link := newTestPoolLink(t, dir)
	link.provisionBound = 500 * time.Millisecond
	ctx := testwait.Context(t)
	hung := testAdoption(dir, "ACME-7")
	hung.InitArgv = []string{"/bin/sh", "-c", "sleep 60 & sleep 60"}
	answered := make(chan shimwire.LauncherAdoptResult, 1)
	go func() { answered <- link.adopt(ctx, hung) }()
	select {
	case answer := <-answered:
		if answer.OK || !strings.Contains(answer.Error, "500ms") || answer.Issue != "ACME-7" {
			t.Fatalf("adopt with a hung provision = %+v, want a refusal naming the bound of 500ms, bound to ACME-7", answer)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("adopt with a provision that never ends did not answer within 20s: the provision has no bound")
	}
	link.markReady()
	select {
	case <-link.ready:
		t.Fatal("the pool launcher is ready though its provision was stopped at its bound")
	default:
	}
	if answer := link.adopt(ctx, testAdoption(dir, "ACME-7")); !answer.OK {
		t.Fatalf("control: the issue's next adoption, whose provision ends within the bound = %+v, want OK", answer)
	}
}

// A provision that fails leaves the pod adopted for its issue and serving no role, and the next
// adoption of the issue runs it again; the control is that second run, which succeeds.
func TestPoolLauncherRetriesAFailedProvision(t *testing.T) {
	t.Parallel()
	dir := poolRolesDir(t)
	link := newTestPoolLink(t, dir)
	ctx := testwait.Context(t)
	failing := testAdoption(dir, "ACME-7")
	failing.InitArgv = []string{"/bin/sh", "-c", "exit 3"}
	if answer := link.adopt(ctx, failing); answer.OK || !strings.Contains(answer.Error, "provision") || answer.Issue != "ACME-7" {
		t.Fatalf("adopt with a failing provision = %+v, want a refusal naming the provision, bound to ACME-7", answer)
	}
	link.markReady()
	select {
	case <-link.ready:
		t.Fatal("the pool launcher is ready though its provision failed")
	default:
	}
	if answer := link.adopt(ctx, testAdoption(dir, "ACME-8")); answer.OK {
		t.Fatal("a pod whose provision failed for ACME-7 was adopted for ACME-8")
	}
	if answer := link.adopt(ctx, testAdoption(dir, "ACME-7")); !answer.OK {
		t.Fatalf("control: the issue's next adoption = %+v, want OK", answer)
	}
	link.markReady()
	<-link.ready
}

// fakePoolDaemon is the daemon's side of a warm pod's launcher stream for Run: it answers every
// hello, sends the pool hello's connection one adoption, and keeps each role hello's token.
type fakePoolDaemon struct {
	listener net.Listener
	adoption shimwire.LauncherAdopt
	hellos   chan shimwire.LauncherHello
	answers  chan shimwire.LauncherAdoptResult
}

func newFakePoolDaemon(t *testing.T, adoption shimwire.LauncherAdopt) *fakePoolDaemon {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	d := &fakePoolDaemon{listener: listener, adoption: adoption, hellos: make(chan shimwire.LauncherHello, 16), answers: make(chan shimwire.LauncherAdoptResult, 4)}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go d.serve(conn)
		}
	}()
	return d
}

func (d *fakePoolDaemon) serve(conn net.Conn) {
	defer conn.Close()
	reader := shimwire.NewReader(bufio.NewReader(conn))
	writer := shimwire.NewWriter(conn)
	frame, err := readFrame(reader)
	if err != nil {
		return
	}
	hello, ok := frame.(shimwire.LauncherHello)
	if !ok || hello.Validate() != nil {
		return
	}
	d.hellos <- hello
	if err := writer.WriteFrame(shimwire.LauncherHelloAck{}); err != nil {
		return
	}
	if hello.Pool {
		if err := writer.WriteFrame(d.adoption); err != nil {
			return
		}
	}
	for {
		frame, err := readFrame(reader)
		if err != nil {
			return
		}
		if answer, ok := frame.(shimwire.LauncherAdoptResult); ok {
			d.answers <- answer
		}
	}
}

// The pool launcher becomes ready, which starts its roles, only once the daemon has read all of the
// adoption's answer. A write to a net.Pipe returns only when its last byte is read, so a launcher
// that became ready before its answer was written is ready when the answer's first byte arrives.
func TestPoolLauncherIsReadyOnlyOnceItsAnswerIsRead(t *testing.T) {
	t.Parallel()
	dir := poolRolesDir(t)
	link := newTestPoolLink(t, dir)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	daemon, launcher := net.Pipe()
	context.AfterFunc(ctx, func() { _, _ = daemon.Close(), launcher.Close() })
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = link.converse(ctx, launcher, "pipe")
	}()
	t.Cleanup(func() {
		cancel()
		<-ended
	})
	writer := shimwire.NewWriter(daemon)
	if frame, err := readFrame(shimwire.NewReader(daemon)); err != nil {
		t.Fatalf("the pool hello: %v", err)
	} else if hello, ok := frame.(shimwire.LauncherHello); !ok || !hello.Pool {
		t.Fatalf("the first frame is %+v, want the pool hello", frame)
	}
	for _, frame := range []shimwire.Frame{shimwire.LauncherHelloAck{}, testAdoption(dir, "ACME-7")} {
		if err := writer.WriteFrame(frame); err != nil {
			t.Fatal(err)
		}
	}
	first := make([]byte, 1)
	if _, err := io.ReadFull(daemon, first); err != nil {
		t.Fatalf("the adoption's answer: %v", err)
	}
	select {
	case <-link.ready:
		t.Fatal("the pool launcher is ready though the daemon has not read its answer")
	default:
	}
	frame, err := readFrame(shimwire.NewReader(io.MultiReader(bytes.NewReader(first), daemon)))
	if err != nil {
		t.Fatalf("the adoption's answer: %v", err)
	}
	if answer, ok := frame.(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", frame)
	}
	select {
	case <-link.ready:
	case <-ctx.Done():
		t.Fatal("the pool launcher is not ready though the daemon has read its answer")
	}
}

func received[T any](ctx context.Context, t *testing.T, frames <-chan T, done <-chan error, what string) T {
	t.Helper()
	select {
	case frame := <-frames:
		return frame
	case err := <-done:
		t.Fatalf("Run returned before %s: %v", what, err)
	case <-ctx.Done():
		t.Fatalf("no sign of %s before the test's context ended: %v", what, context.Cause(ctx))
	}
	panic("unreachable")
}

// A warm pod's launcher run as `legion launcher --pool` says hello with the pod's pool token and
// no role, and once the daemon has adopted the pod it says hello for each role with the launcher
// token the adoption carried, after the provision ran.
func TestPoolLauncherServesRolesAfterAdoption(t *testing.T) {
	t.Parallel()
	dir := poolRolesDir(t)
	adoption := testAdoption(dir, "ACME-7")
	d := newFakePoolDaemon(t, adoption)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	cfg := Config{
		Connect: "tcp://" + d.listener.Addr().String(), Sandbox: "pool-legion-acme-widgets-0a1b2c3d-0", PodUID: "uid-pool",
		RolesDir: dir, Roles: poolRoles, Pool: true, StopGrace: time.Second, LeakCheckDir: t.TempDir(), WatchmanDir: t.TempDir(),
	}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()
	pool := received(ctx, t, d.hellos, done, "the pool hello")
	if !pool.Pool || pool.Role != "" || pool.Token != "pool-token" || pool.Sandbox != cfg.Sandbox {
		t.Fatalf("the first hello is %+v, want the pool hello with the pod's pool token and no role", pool)
	}
	if answer := received(ctx, t, d.answers, done, "the adoption's answer"); !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", answer)
	}
	if body, err := os.ReadFile(filepath.Join(dir, "provisioned")); err != nil || string(body) != "provisioned ACME-7\n" {
		t.Fatalf("the provision's mark is %q, %v; want it run once for ACME-7", body, err)
	}
	tokens := map[string]string{}
	for len(tokens) < len(poolRoles) {
		hello := received(ctx, t, d.hellos, done, fmt.Sprintf("a role's hello, after those of %v", slices.Sorted(maps.Keys(tokens))))
		if hello.Pool {
			continue
		}
		tokens[hello.Role] = hello.Token
	}
	for _, role := range poolRoles {
		if tokens[role] != "launcher-"+role+"-ACME-7" {
			t.Errorf("role %s said hello with %q, want the adoption's token", role, tokens[role])
		}
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
	if got := slices.Sorted(maps.Keys(tokens)); !slices.Equal(got, slices.Sorted(slices.Values(poolRoles))) {
		t.Errorf("roles = %v", got)
	}
}

// A launcher in --pool mode needs the roles-dir form and names no workspace of its own.
func TestPoolLauncherConfigRefusals(t *testing.T) {
	t.Parallel()
	base := Config{Connect: "tcp://127.0.0.1:1", Sandbox: "pool-x-0", PodUID: "uid", RolesDir: "/roles", Roles: poolRoles, Pool: true}
	if err := base.validate(); err != nil {
		t.Fatalf("control: a pool launcher in the roles-dir form = %v, want it valid", err)
	}
	single := Config{Connect: base.Connect, Sandbox: base.Sandbox, PodUID: base.PodUID, Token: "t", Role: "architect", PrivateDir: "/p", Pool: true}
	if err := single.validate(); err == nil || !strings.Contains(err.Error(), "--roles-dir") {
		t.Errorf("a pool launcher in the single-role form = %v, want a refusal naming --roles-dir", err)
	}
	told := base
	told.Workspace = "/vws/workspaces/acme/widgets/acme-7"
	if err := told.validate(); err == nil || !strings.Contains(err.Error(), "--"+WorkspaceFlag) {
		t.Errorf("a pool launcher told a workspace = %v, want a refusal naming --%s", err, WorkspaceFlag)
	}
}

//nolint:paralleltest // it changes the whole process's working directory.
func TestACredentialUpdateIsWrittenOnlyToTheSlotsOwnGHDirectoryAndRefusedWithoutOne(t *testing.T) {
	update := shimwire.LauncherRefreshGitHub{ID: "refresh", GH: map[string]string{"acme/config.yml": "second"}}
	t.Run("a launcher with no roles directory refuses and writes nothing where it runs", func(t *testing.T) {
		cwd := t.TempDir()
		relative := filepath.Join(cwd, "implementer", RoleGHDir)
		if err := os.MkdirAll(relative, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Chdir(cwd)
		m := &manager{cfg: Config{Token: "t", Role: "implementer", PrivateDir: t.TempDir()}, role: "implementer"}
		answer := m.refreshGitHub(update)
		if answer.OK || !strings.Contains(answer.Error, "--roles-dir") {
			t.Errorf("the update of a launcher with no roles directory answered %+v, want a refusal naming --roles-dir", answer)
		}
		if written := filesUnder(t, relative); len(written) != 0 {
			t.Errorf("the update wrote %v under the relative path %s/%s of the launcher's working directory, want nothing", written, "implementer", RoleGHDir)
		}
	})
	t.Run("a single-role launcher with a gh directory writes the slot's file there", func(t *testing.T) {
		t.Chdir(t.TempDir())
		gh := t.TempDir()
		m := &manager{cfg: Config{Token: "t", Role: "implementer", PrivateDir: t.TempDir(), GHDir: gh}, role: "implementer"}
		if answer := m.refreshGitHub(update); !answer.OK || answer.ID != "refresh" {
			t.Fatalf("the update of a launcher with a gh directory answered %+v, want it acknowledged", answer)
		}
		if got, err := os.ReadFile(filepath.Join(gh, "acme", "config.yml")); err != nil || string(got) != "second" {
			t.Errorf("the slot's gh directory holds %q (%v) after the update, want %q", got, err, "second")
		}
	})
	t.Run("a relative gh directory is refused and nothing is written", func(t *testing.T) {
		cwd := t.TempDir()
		relative := filepath.Join(cwd, "gh")
		if err := os.MkdirAll(relative, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Chdir(cwd)
		m := &manager{cfg: Config{Token: "t", Role: "implementer", PrivateDir: t.TempDir(), GHDir: "gh"}, role: "implementer"}
		if answer := m.refreshGitHub(update); answer.OK || answer.Error == "" {
			t.Errorf("the update of a launcher whose gh directory is the relative %q answered %+v, want a refusal", "gh", answer)
		}
		if written := filesUnder(t, relative); len(written) != 0 {
			t.Errorf("the update wrote %v under the relative gh directory, want nothing", written)
		}
	})
	t.Run("a roles-dir launcher writes only its own slot's gh directory", func(t *testing.T) {
		roles := t.TempDir()
		for _, role := range []string{"implementer", "planner"} {
			if err := os.MkdirAll(filepath.Join(roles, role, RoleGHDir, "acme"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(roles, role, RoleGHDir, "acme", "config.yml"), []byte(role+"-first"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		sibling := filesUnder(t, filepath.Join(roles, "planner", RoleGHDir))
		m := &manager{cfg: Config{RolesDir: roles, Roles: []string{"implementer", "planner"}}, role: "implementer", namespaced: true}
		if answer := m.refreshGitHub(update); !answer.OK {
			t.Fatalf("the update of a roles-dir launcher answered %+v, want it acknowledged", answer)
		}
		if got, err := os.ReadFile(filepath.Join(roles, "implementer", RoleGHDir, "acme", "config.yml")); err != nil || string(got) != "second" {
			t.Errorf("the joining slot's gh file reads %q (%v), want %q", got, err, "second")
		}
		if after := filesUnder(t, filepath.Join(roles, "planner", RoleGHDir)); !maps.Equal(sibling, after) {
			t.Errorf("the other slot's gh files went from %v to %v, want them untouched", sibling, after)
		}
	})
}

func TestStartupCopiesEachSlotsFilesFromOneProjection(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	projection := filepath.Join(dir, RoleCredentialsDir)
	for _, role := range poolRoles {
		for _, path := range []string{RoleLauncherDir, filepath.Join(RoleGHDir, "owner")} {
			if err := os.MkdirAll(filepath.Join(projection, "..version", role, path), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(filepath.Join("..data", role), filepath.Join(projection, role)); err != nil {
			t.Fatal(err)
		}
		for path, value := range map[string]string{
			filepath.Join(RoleLauncherDir, LauncherTokenFile): "launcher-" + role,
			filepath.Join(RoleGHDir, "owner", "hosts.yml"):    "gh-" + role,
		} {
			if err := os.WriteFile(filepath.Join(projection, "..version", role, path), []byte(value), 0o440); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.Symlink("..version", filepath.Join(projection, "..data")); err != nil {
		t.Fatal(err)
	}

	if err := prepareRoleFiles(Config{RolesDir: dir, Roles: poolRoles}, filepath.Join(dir, "absent-broker-token")); err != nil {
		t.Fatal(err)
	}
	for _, role := range poolRoles {
		want := map[string]string{
			filepath.Join(RoleLauncherDir, LauncherTokenFile): "launcher-" + role + "\n",
			filepath.Join(RoleGHDir, "owner", "hosts.yml"):    "gh-" + role,
		}
		if files := filesUnder(t, filepath.Join(dir, role)); !maps.Equal(files, want) {
			t.Fatalf("slot %s has files %v, want only %v", role, files, want)
		}
	}
}

func TestStartupMakesEachSlotsBrokerKeyDirOnlyWithAToken(t *testing.T) {
	t.Parallel()
	for _, mounted := range []bool{true, false} {
		name := "without token"
		if mounted {
			name = "with token"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			roles := t.TempDir()
			token := filepath.Join(t.TempDir(), "token")
			if mounted {
				if err := os.WriteFile(token, []byte("broker-test-token"), 0o400); err != nil {
					t.Fatal(err)
				}
			}
			for _, role := range poolRoles {
				dir := filepath.Join(roles, RoleCredentialsDir, role, RoleLauncherDir)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, LauncherTokenFile), []byte(role+"-launcher"), 0o400); err != nil {
					t.Fatal(err)
				}
			}
			if err := prepareRoleFiles(Config{RolesDir: roles, Roles: poolRoles}, token); err != nil {
				t.Fatal(err)
			}
			for _, role := range poolRoles {
				dir := filepath.Join(roles, ".broker-keys", role)
				if !mounted {
					if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("unenrolled %s: Stat(%s) = %v, want not found", role, dir, err)
					}
					continue
				}
				if err := os.WriteFile(filepath.Join(dir, "enrollment"), []byte(role), 0o600); err != nil {
					t.Errorf("enrolled %s cannot write its broker key directory: %v", role, err)
				}
			}
		})
	}
}
