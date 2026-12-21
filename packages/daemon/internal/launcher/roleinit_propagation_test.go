//go:build linux

package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

func TestRoleMountDoesNotReachContainer(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "propagation"})
	for key, want := range map[string]string{
		"agent-a own-mount": "from-role", "agent-b role-mount": "ENOENT", "stage role-mount": "ENOENT",
	} {
		if got := report[key]; got != want {
			t.Errorf("%s = %q, want %q\n%s", key, got, want, output)
		}
	}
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
	if !awaitPath(filepath.Join(control, "local-ready"), roles[0].ended, s.plan.Deadline) {
		return errors.New("role A did not make its local mount")
	}
	fmt.Printf("stage role-mount=%s\n", opened(filepath.Join(root, "local", "visible")))
	return os.WriteFile(filepath.Join(control, "inspect"), nil, 0o644)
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
	if plan.Role == "a" {
		script := `mount -t tmpfs -o size=1m tmpfs "$1" && printf from-role > "$1/visible" && cat "$1/visible" && touch "$2/local-ready" && while [ ! -f "$2/done" ]; do sleep 0.01; done`
		cmd := exec.Command("unshare", "-Urnm", "/bin/sh", "-c", script, "role-mount", filepath.Join(plan.Run, "local"), plan.Control)
		var output []byte
		output, err = cmd.Output()
		if err != nil {
			return fmt.Errorf("role's mount control: %w", err)
		}
		say("own-mount", string(output))
	} else {
		if !awaitPath(filepath.Join(plan.Control, "inspect"), nil, plan.Deadline) {
			return errors.New("stage never inspected role mount")
		}
		say("role-mount", opened(filepath.Join(plan.Run, "local", "visible")))
	}
	return nil
}
