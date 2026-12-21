//go:build linux

package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRoleSeesMountMadeAfterStart(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "propagation"})
	for _, role := range []string{"a", "b"} {
		if got := report["agent-"+role+" later-mount"]; got != "from-sidecar" {
			t.Errorf("role %s read later mount = %q, want from-sidecar\n%s", role, got, output)
		}
	}
}

// A mount namespace cloned in the same user namespace does not get the kernel's
// automatic shared-to-slave conversion. Only privateMounts supplies the outbound guard.
func TestRoleMountDoesNotReachContainer(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "outbound-propagation"})
	for key, want := range map[string]string{
		"stage-guarded own-mount": "from-role", "stage-guarded container": "ENOENT", "stage-guarded peer": "ENOENT",
		"stage-control own-mount": "from-role", "stage-control container": "opened", "stage-control peer": "opened",
	} {
		if got := report[key]; got != want {
			t.Errorf("%s = %q, want %q\n%s", key, got, want, output)
		}
	}
}

func (s *microVMStage) outboundPropagation() error {
	self := fmt.Sprintf("/proc/%d/exe", os.Getpid())
	for _, label := range []string{"guarded", "control"} {
		root := filepath.Join(s.plan.Mount, label)
		if err := os.MkdirAll(filepath.Join(root, "local"), 0o755); err != nil {
			return err
		}
		if err := bindMount(root, root); err != nil {
			return err
		}
		if err := unix.Mount("none", root, "", unix.MS_SHARED, ""); err != nil {
			return err
		}
		cmd := exec.Command("unshare", append([]string{"--mount", "--propagation", "unchanged", self}, reentry(s.t, "TestOutboundMountHelper")...)...)
		cmd.Env = append(os.Environ(), "LEGION_OUTBOUND_MOUNT="+root, "LEGION_OUTBOUND_GUARD="+label)
		output, err := cmd.CombinedOutput()
		fmt.Print(string(output))
		if err != nil {
			return fmt.Errorf("%s mount: %w", label, err)
		}
		fmt.Printf("stage-%s container=%s\n", label, opened(filepath.Join(root, "local", "visible")))
		peer := exec.Command("unshare", "--mount", "--propagation", "unchanged", "/bin/cat", filepath.Join(root, "local", "visible"))
		// A peer made before the write would inherit the same shared group; after the
		// writer exits, a read here also proves the mount survived in that group.
		bytes, err := peer.CombinedOutput()
		if err == nil && string(bytes) == "from-role" {
			fmt.Printf("stage-%s peer=opened\n", label)
		} else if strings.Contains(string(bytes), "No such file") {
			fmt.Printf("stage-%s peer=ENOENT\n", label)
		} else {
			return fmt.Errorf("peer read: %w: %s", err, bytes)
		}
	}
	return nil
}

func TestOutboundMountHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	root := os.Getenv("LEGION_OUTBOUND_MOUNT")
	if root == "" {
		return
	}
	label := os.Getenv("LEGION_OUTBOUND_GUARD")
	if label == "guarded" {
		virtualRoot = root
		if err := os.Setenv("LEGION_WORKSPACE", filepath.Join(root, "issue")); err != nil {
			t.Fatal(err)
		}
		if err := privateMounts(); err != nil {
			t.Fatal(err)
		}
	}
	if err := mountTmpfs(filepath.Join(root, "local"), "size=1m"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "local", "visible"), []byte("from-role"), 0o644); err != nil {
		t.Fatal(err)
	}
	bytes, err := os.ReadFile(filepath.Join(root, "local", "visible"))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("stage-%s own-mount=%s\n", label, bytes)
	exitHelper(t)
}

// The sidecar's shared mount is made before either role starts. Both roles are alive before
// the task mount is made, so seeing its bytes cannot be an inherited-mount false positive.
func (s *microVMStage) propagation() error {
	root := filepath.Join(s.plan.Mount, "workspaces")
	control := filepath.Join(s.plan.Mount, "control")
	for _, dir := range []string{root, control, filepath.Join(root, "issue"), filepath.Join(root, "task"), filepath.Join(root, "local")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := bindMount(root, root); err != nil {
		return err
	}
	if err := unix.Mount("none", root, "", unix.MS_SHARED, ""); err != nil {
		return err
	}
	paths, err := json.Marshal(roleInitVirtualPaths{Root: root})
	if err != nil {
		return err
	}
	var roles []*stagedGeneration
	defer func() {
		_ = os.WriteFile(filepath.Join(control, "done"), nil, 0o644)
		for _, role := range roles {
			role.finish()
		}
	}()
	for _, role := range []string{"a", "b"} {
		agent := microVMAgentPlan{Case: "propagation", Label: "agent-" + role, Role: role, Control: control, Run: root, Deadline: s.plan.Deadline}
		body, err := json.Marshal(agent)
		if err != nil {
			return err
		}
		process, err := s.startShimInPod(role, 1, append([]string{stageSelf}, reentry(s.t, "TestMicroVMRoleAgentHelper")...),
			[]string{microVMAgentEnv + "=" + string(body), "LEGION_WORKSPACE=" + filepath.Join(root, "issue"), roleInitVirtualEnv + "=" + string(paths)}, "")
		if err != nil {
			return err
		}
		roles = append(roles, running("stage-"+role, process))
	}
	for i, role := range []string{"a", "b"} {
		if !awaitPath(filepath.Join(control, role+".ready"), roles[i].ended, s.plan.Deadline) {
			return fmt.Errorf("role %s did not start", role)
		}
	}
	if err := mountTmpfs(filepath.Join(root, "task"), "size=1m"); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(root, "task", "visible"), []byte("from-sidecar"), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(control, "mounted"), nil, 0o644); err != nil {
		return err
	}
	return nil
}

func readPropagatedMount(plan microVMAgentPlan, say func(string, string)) error {
	if err := os.WriteFile(filepath.Join(plan.Control, plan.Role+".ready"), nil, 0o644); err != nil {
		return err
	}
	if !awaitPath(filepath.Join(plan.Control, "mounted"), nil, plan.Deadline) {
		return errors.New("sidecar never mounted the task")
	}
	body, err := os.ReadFile(filepath.Join(plan.Run, "task", "visible"))
	if err != nil {
		say("later-mount", errnoName(err))
	} else {
		say("later-mount", string(body))
	}
	return nil
}
