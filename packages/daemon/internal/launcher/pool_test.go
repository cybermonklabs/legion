package launcher

import (
	"bufio"
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// poolRoles are the roles the tests' actor runs.
var poolRoles = []string{"architect", "tester"}

// poolRolesDir is an actor's roles directory: each role's launcher, gh, private and state
// directories, the store-token directory and the provision's temporary directory, every one empty.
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
	for _, sub := range []string{StoreTokenDirName, WorkspaceInitTempDirName} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// testAdoption is an adoption of issue for the actor whose roles directory is dir: its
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
		Workspace: "/legion/workspaces/acme/widgets/" + strings.ToLower(issue),
		InitArgv:  []string{"/bin/sh", "-c", `printf 'provisioned %s\n' "$ISSUE" >> "$MARK"`},
		InitEnv:   []string{"ISSUE=" + issue, "MARK=" + filepath.Join(dir, "provisioned")},
		Provision: map[string]string{"LEGION_PROVISION_TOKEN": "github-" + issue, "ca.crt": "ca-" + issue},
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

// newTestPoolLink is an actor's launcher link over the roles directory dir, which says hello with a
// fixed token.
func newTestPoolLink(t *testing.T, dir string) *poolLink {
	t.Helper()
	link := newActorLink(Config{RolesDir: dir, Roles: poolRoles, Actor: true}, &pidGuard{})
	link.tokens, link.token = nil, "pool-token"
	return link
}

// The launcher writes the provision's files into the store-token directory under the roles
// directory, each role's launcher token and gh files under that role's own directory, every file
// owner-only, and runs the workspace provision once with the environment the adoption names. A
// second adoption of the same issue writes each file anew and provisions nothing again. The
// control: before the adoption the directories hold no file, so the files read afterwards are the
// adoption's.
func TestPoolLauncherWritesTheStoreTokenAndRoleFiles(t *testing.T) {
	t.Parallel()
	dir := poolRolesDir(t)
	if got := filesUnder(t, dir); len(got) != 0 {
		t.Fatalf("control: before any adoption the roles directory holds %v, want no file", got)
	}
	link := newTestPoolLink(t, dir)
	ctx := testwait.Context(t)
	if answer := link.adopt(ctx, testAdoption(dir, "ACME-7")); !answer.OK || answer.Issue != "ACME-7" {
		t.Fatalf("adopt = %+v, want OK for ACME-7", answer)
	}
	want := map[string]string{
		filepath.Join(StoreTokenDirName, "LEGION_PROVISION_TOKEN"): "github-ACME-7",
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
		if rel == "provisioned" {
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
	if got := link.adopted(); got != "/legion/workspaces/acme/widgets/acme-7" {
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

// fakePoolDaemon is the daemon's side of an actor's launcher stream for Run: it answers every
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

// newFakeTLSPoolDaemon is newFakePoolDaemon behind the daemon's TLS worker stream: it answers the
// launcher's connections on wss://<its address>/stream, and writes the CA file a launcher trusts
// it by.
func newFakeTLSPoolDaemon(t *testing.T, adoption shimwire.LauncherAdopt) (d *fakePoolDaemon, address, caFile string) {
	t.Helper()
	d = &fakePoolDaemon{adoption: adoption, hellos: make(chan shimwire.LauncherHello, 16), answers: make(chan shimwire.LauncherAdoptResult, 4)}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := transport.Upgrade(w, r, clock.Real())
		if err != nil {
			return
		}
		d.serve(conn)
	}))
	server.StartTLS()
	t.Cleanup(server.Close)
	d.listener = server.Listener
	caFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return d, "wss://" + server.Listener.Addr().String() + transport.Path, caFile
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
