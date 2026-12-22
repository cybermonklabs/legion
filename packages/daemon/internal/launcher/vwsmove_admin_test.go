//go:build linux

package launcher

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

const moveAdminHelperEnv = "LEGION_MOVE_ADMIN_HELPER"

func init() { helperChildVariables = append(helperChildVariables, moveAdminHelperEnv) }

type moveAdminPlan struct {
	Cover     RoleCover
	Workspace string
}

func TestMoveJJRunsAsOwnerBehindAdminCover(t *testing.T) {
	requireRoleNamespaces(t)
	root := namespaceScratch(t, "")
	f := newReadFixture(t, root, filepath.Join(root, "home"))
	admin := filepath.Join(root, "admin")
	if err := os.Mkdir(admin, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(admin, "admin.sock"), []byte("test socket marker"), 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "fake-bin")
	if err := os.Mkdir(bin, 0755); err != nil {
		t.Fatal(err)
	}
	fake := fmt.Sprintf("#!/bin/sh\nprintf 'uid=%%s ' \"$(id -u)\"\nif [ -e '%s/admin.sock' ]; then echo admin=visible; else echo admin=hidden; fi\n", admin)
	if err := testexec.WriteFile(filepath.Join(bin, "jj"), []byte(fake), 0755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, virtual := range []bool{true, false} {
		t.Run(fmt.Sprintf("covered=%t", virtual), func(t *testing.T) {
			cover := coverUnder(t, filepath.Join(root, fmt.Sprintf("cover-%t", virtual)))
			if virtual {
				cover.AdminDir = admin
			}
			body, err := json.Marshal(moveAdminPlan{Cover: cover, Workspace: f.ws})
			if err != nil {
				t.Fatal(err)
			}
			attr, err := roleNamespaceAttr(true)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(self, reentry(t, "TestMoveAdminHelper")...)
			cmd.SysProcAttr = attr
			cmd.Env = append(os.Environ(), moveAdminHelperEnv+"="+string(body), "PATH="+bin+":"+os.Getenv("PATH"), "TMPDIR="+root)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("move jj: %v: %s", err, output)
			}
			want := "uid=1000 admin=hidden"
			if !virtual {
				want = "uid=1000 admin=visible"
			}
			if !strings.Contains(string(output), want) {
				t.Fatalf("move jj = %s, want %s", output, want)
			}
		})
	}
}

func TestMoveAdminHelper(t *testing.T) {
	body := os.Getenv(moveAdminHelperEnv)
	if body == "" {
		return
	}
	var plan moveAdminPlan
	if err := json.Unmarshal([]byte(body), &plan); err != nil {
		t.Fatal(err)
	}
	if err := WorkspaceMoveJJ(plan.Cover, true, plan.Workspace, []string{"status"}, os.Stdout, os.Stderr); err != nil {
		t.Fatal(err)
	}
}
