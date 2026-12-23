//go:build linux

package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
)

// workspaceReadAdminEnv carries TestWorkspaceReadAdminHelper's plan, and adminSignerEnv
// TestAdminSignerHelper's socket and marker; each marks a helper child TestMain runs with no guard
// of its own.
const (
	workspaceReadAdminEnv = "LEGION_WORKSPACE_READ_ADMIN"
	adminSignerEnv        = "LEGION_ADMIN_SIGNER"
)

func init() {
	helperChildVariables = append(helperChildVariables, workspaceReadAdminEnv, adminSignerEnv)
}

// workspaceReadAdminPlan is the read TestWorkspaceReadAdminHelper makes: the pod's cover, the
// workspace it reads, and the signing program a role's configuration names.
type workspaceReadAdminPlan struct {
	Cover             RoleCover
	Workspace, Signer string
}

// No program a role's configuration names, which the launcher's workspace read runs through jj,
// reaches vwsd's admin socket in a virtual-mode pod. A role writes the workspace while the read
// runs, so it can put back a legacy workspace configuration between the read's guard and jj's
// start (workspaceread.go); here it names a signing program, which jj runs on its snapshot of the
// changed working copy. The read is the production one (containWorkspaceRead, then readWith
// through nestedReadStarter) in the microVM read's own namespaces, with real jj, and the role's
// write is made at the Starter seam before the first jj starts. In a virtual-mode pod, whose cover
// names vwsd's admin directory, the program finds no admin.sock. The control is the same read in a
// pod with no vwsd, whose cover names none: the program reaches the socket, so the case sees a
// reach where there is one.
func TestAWorkspaceReadRunsNoProgramThatReachesTheAdminSocket(t *testing.T) {
	requireRoleNamespaces(t)
	for _, tc := range []struct {
		name    string
		virtual bool
		want    string
	}{
		{"a virtual-mode pod", true, "ENOENT"},
		{"control: a pod with no vwsd", false, "reached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := namespaceScratch(t, "")
			f := newReadFixture(t, root, filepath.Join(root, "home"))
			run := namespaceScratch(t, "admin/admin.sock")
			admin := filepath.Join(run, "admin")
			if err := os.MkdirAll(admin, 0o755); err != nil {
				t.Fatal(err)
			}
			socket := filepath.Join(admin, "admin.sock")
			stop, err := serveVWSSocket(socket)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(root, "signer-reached")
			signer := filepath.Join(root, "signer.sh")
			script := fmt.Sprintf("#!/bin/sh\n%s='%s|%s' exec '%s' -test.run '^TestAdminSignerHelper$'\n", adminSignerEnv, socket, marker, self)
			if err := testexec.WriteFile(signer, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			fixtureSigner := filepath.Join(root, "fixture-signer.sh")
			if err := testexec.WriteFile(fixtureSigner, []byte("#!/bin/sh\ncat >/dev/null\nprintf -- '-----BEGIN PGP SIGNATURE-----\\nfixture\\n-----END PGP SIGNATURE-----\\n'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			f.run.Run(f.ws, "jj", "--config=signing.backend=gpg", "--config=signing.backends.gpg.program="+fixtureSigner, "sign", "-r", "@", "-R", f.ws)
			if err := os.WriteFile(filepath.Join(f.ws, "changed.txt"), []byte("change\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			cover := coverUnder(t, filepath.Join(root, "cover"))
			if tc.virtual {
				cover.AdminDir = admin
			}
			plan, err := json.Marshal(workspaceReadAdminPlan{Cover: cover, Workspace: f.ws, Signer: signer})
			if err != nil {
				t.Fatal(err)
			}
			attr, err := roleNamespaceAttr(true)
			if err != nil {
				t.Fatal(err)
			}
			child := exec.Command(self, reentry(t, "TestWorkspaceReadAdminHelper")...)
			child.Env = append(os.Environ(), workspaceReadAdminEnv+"="+string(plan), "TMPDIR="+root)
			child.SysProcAttr = attr
			out, err := child.CombinedOutput()
			if err != nil {
				t.Fatalf("the contained read: %v\n%s", err, out)
			}
			result, err := os.ReadFile(marker)
			if err != nil {
				t.Fatalf("jj ran no signing program the role's configuration names: %v\n%s", err, out)
			}
			if string(result) != tc.want {
				t.Errorf("the program the role's configuration names, run by the read's jj, connected to vwsd's admin socket: %s; want %s\n%s", result, tc.want, out)
			}
		})
	}
}

// TestWorkspaceReadAdminHelper is TestAWorkspaceReadRunsNoProgramThatReachesTheAdminSocket's
// read, in the microVM read's own namespaces: the production containment and read, with the role's
// write of a legacy workspace configuration made before the first jj starts.
func TestWorkspaceReadAdminHelper(t *testing.T) {
	body := os.Getenv(workspaceReadAdminEnv)
	if body == "" {
		return
	}
	var p workspaceReadAdminPlan
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	if err := requireLaunched("workspace-read", true); err != nil {
		t.Fatal(err)
	}
	home, release, err := containWorkspaceRead(p.Cover, p.Workspace, true)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	written := false
	start := func(cmd *exec.Cmd) (func(), error) {
		if !written {
			written = true
			if err := os.Remove(filepath.Join(p.Workspace, ".jj", "workspace-config-id")); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
			config := fmt.Sprintf("[signing]\nbehavior = \"force\"\nbackend = \"gpg\"\nbackends.gpg.program = %q\n", p.Signer)
			if err := os.WriteFile(filepath.Join(p.Workspace, ".jj", "workspace-config.toml"), []byte(config), 0o644); err != nil {
				return nil, err
			}
		}
		return nestedReadStarter(cmd)
	}
	if _, _, _, err := readWith(context.Background(), start, p.Workspace, "LEGION-208", home, time.Minute, false, nil); err != nil {
		t.Fatal(err)
	}
}

// TestAdminSignerHelper is the signing program the role's configuration names: it says what a
// connect to vwsd's admin socket answered, and signs as the fixture's signer does.
func TestAdminSignerHelper(t *testing.T) {
	value := os.Getenv(adminSignerEnv)
	if value == "" {
		return
	}
	socket, marker, ok := strings.Cut(value, "|")
	if !ok {
		os.Exit(2)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	if err := os.WriteFile(marker, []byte(dialed(socket)), 0o644); err != nil {
		os.Exit(3)
	}
	fmt.Print("-----BEGIN PGP SIGNATURE-----\nfixture\n-----END PGP SIGNATURE-----\n")
	os.Exit(0)
}
