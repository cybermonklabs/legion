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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	workspaceReadAdminEnv = "LEGION_WORKSPACE_READ_ADMIN"
	adminSignerEnv        = "LEGION_ADMIN_SIGNER"
	latticeSaveStateEnv   = "LEGION_LATTICE_SAVE_STATE_TEST"
)

func init() {
	helperChildVariables = append(helperChildVariables, workspaceReadAdminEnv, adminSignerEnv, latticeSaveStateEnv)
}

type workspaceReadAdminPlan struct {
	Cover             RoleCover
	Workspace, Signer string
}

func TestAWorkspaceReadRunsNoProgramThatReachesTheAdminSocket(t *testing.T) {
	t.Parallel()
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

//nolint:paralleltest // its marked helper reentry changes the process's mount namespace; an unmarked call returns.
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
	if _, _, _, err := readWith(context.Background(), start, p.Workspace, "LEGION-208", home, time.Minute, nil); err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // its marked helper reentry writes the signing protocol and exits the process; an unmarked call returns.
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

type latticeSaveStatePlan struct {
	Cover      RoleCover
	Dir, State string
}

func TestContainedLatticeSaveKeepsItsCheckpoint(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	root := namespaceScratch(t, "")
	dir := filepath.Join(root, "workspaces/acme/widgets/demo-1")
	cover := coverUnder(t, filepath.Join(root, "cover"))
	repo := filepath.Join(dir, ".jj/repo")
	for path, content := range map[string]string{
		filepath.Join(repo, "store/lattice.toml"):                                      "",
		filepath.Join(repo, "config-id"):                                               "fixture",
		filepath.Join(cover.HomeMounts, ConfigHomeDir, "jj/repos/fixture/config.toml"): "",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const server = "https://lattice.example.test"
	ws, err := workspace.WorkspaceOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	argv := workspace.LatticeSaveArgs(ws, server)
	state := slices.Index(argv, "--state-dir")
	if state < 0 || state+1 >= len(argv) {
		t.Fatalf("save argv %q has no checkpoint directory", argv)
	}
	plan, err := json.Marshal(latticeSaveStatePlan{Cover: cover, Dir: dir, State: argv[state+1]})
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	attr, err := roleNamespaceAttr(false)
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), self, reentry(t, "TestLatticeSaveStateHelper")...)
	child.Env = append(os.Environ(), latticeSaveStateEnv+"="+string(plan),
		workspace.LatticeServerEnv+"="+server, workspace.LatticeWorkspaceEnv+"=/legion/workspaces/acme/widgets/demo-1", "TMPDIR="+root)
	child.SysProcAttr = attr
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("contained checkpoint writer: %v\n%s", err, out)
	}
	checkpoint := filepath.Join(argv[state+1], "checkpoint.json")
	if got, err := os.ReadFile(checkpoint); err != nil || string(got) != "saved" {
		t.Fatalf("checkpoint after the contained write = %q, %v", got, err)
	}
}

//nolint:paralleltest // This helper runs inside a separate mount namespace.
func TestLatticeSaveStateHelper(t *testing.T) {
	body := os.Getenv(latticeSaveStateEnv)
	if body == "" {
		return
	}
	var p latticeSaveStatePlan
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	_, release, err := containWorkspaceRead(p.Cover, p.Dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	writer := exec.CommandContext(t.Context(), "sh", "-ec", `mkdir -p -- "$1" && printf saved >"$1/checkpoint.json"`, "checkpoint-writer", p.State)
	writer.Stdout, writer.Stderr = os.Stdout, os.Stderr
	if _, err := nestedReadStarter(writer); err != nil {
		t.Fatal(err)
	}
	if err := writer.Wait(); err != nil {
		t.Fatal(err)
	}
}
