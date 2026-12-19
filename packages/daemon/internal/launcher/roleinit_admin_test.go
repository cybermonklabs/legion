//go:build linux

package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/vwsclient"
)

// A role of a virtual-mode pod cannot reach vwsd's admin socket, whose unmount and move_base would
// take the workspace from under every role, while it still reaches the record socket beside it,
// which jj's vws working copy reads. The case runs in a microVM stage (microVMStageReport), which
// stands for the pod's container, for the launcher and for vwsd: it serves admin/admin.sock and
// record.sock in a run directory of its own, and role A's role-init is told a workspace under the
// stage's virtual root. Role A's agent finds no admin.sock, and from a namespace of its own cannot
// take away what hides it; then vwsd restarts, unlinking the socket and making it again in the
// same directory, and the agent still finds none, and still reaches record.sock. The controls:
// the stage, as the launcher, reaches admin.sock before and after the restart; and role B, whose
// workspace is a checkout under no virtual root, reaches admin.sock through the same agent.
func TestRoleCannotReachAdminSocket(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "admin"})
	for _, want := range []struct{ key, value, why string }{
		{"stage admin", "reached", "control: the launcher reaches admin.sock"},
		{"agent-a admin", "ENOENT", "a role of a virtual-mode pod finds no admin.sock: an empty directory hides it"},
		{"agent-a record", "reached", "the role still reaches record.sock, which jj's vws working copy reads"},
		{"agent-a admin-uncover", "refused", "the role cannot take away what hides admin.sock from a namespace of its own"},
		{"stage admin-after-restart", "reached", "control: the launcher reaches the admin.sock vwsd made again"},
		{"agent-a admin-after-restart", "ENOENT", "the role still finds no admin.sock once vwsd has made it again in the same directory"},
		{"agent-a record-after-restart", "reached", "the role still reaches record.sock after the restart"},
		{"stage-a status", "0", "role A's role-init reports its agent's exit"},
		{"agent-b admin", "reached", "control: a role whose workspace is no virtual one reaches admin.sock through the same agent"},
		{"stage-b status", "0", "role B's role-init reports its agent's exit"},
	} {
		if got, ok := report[want.key]; !ok || got != want.value {
			t.Errorf("%s = %q, want %q: %s\n%s", want.key, got, want.value, want.why, output)
		}
	}
}

// admin is the admin case's stage (TestRoleCannotReachAdminSocket): vwsd's two sockets served in
// a run directory under the stage's layout, role A run on a workspace under the stage's virtual
// root through vwsd's restart, then role B on a checkout.
func (s *microVMStage) admin() error {
	vws := filepath.Join(s.plan.Mount, "vws")
	run, workspaces, control := filepath.Join(vws, "run"), filepath.Join(vws, "workspaces"), filepath.Join(s.plan.Mount, "control")
	admin := filepath.Join(run, vwsclient.AdminDir)
	virtual := filepath.Join(workspaces, "acme", "widgets", "legion-208")
	checkout := filepath.Join(s.plan.Mount, "state", "workspaces", "acme", "widgets", "legion-209")
	for _, dir := range []string{admin, control, virtual, checkout} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	adminSocket, recordSocket := filepath.Join(admin, "admin.sock"), filepath.Join(run, "record.sock")
	stopAdmin, err := serveVWSSocket(adminSocket)
	if err != nil {
		return err
	}
	defer func() { stopAdmin() }()
	stopRecord, err := serveVWSSocket(recordSocket)
	if err != nil {
		return err
	}
	defer stopRecord()
	fmt.Printf("stage admin=%s\n", dialed(adminSocket))
	paths, err := json.Marshal(roleInitVirtualPaths{Root: workspaces, Admin: admin})
	if err != nil {
		return err
	}
	start := func(role, workspace string, agent microVMAgentPlan) (*stagedGeneration, error) {
		agent.Case, agent.Label, agent.Role, agent.Cover, agent.Run, agent.Deadline = "admin", "agent-"+role, role, s.cover, run, s.plan.Deadline
		body, err := json.Marshal(agent)
		if err != nil {
			return nil, err
		}
		process, err := s.startShim(role, 1, append([]string{stageSelf}, reentry(s.t, "TestMicroVMRoleAgentHelper")...),
			[]string{microVMAgentEnv + "=" + string(body), "LEGION_WORKSPACE=" + workspace, roleInitVirtualEnv + "=" + string(paths)})
		if err != nil {
			return nil, err
		}
		return running("stage-"+role, process), nil
	}

	roleA, err := start("a", virtual, microVMAgentPlan{Control: control})
	if err != nil {
		return err
	}
	restarted := filepath.Join(control, "restarted")
	// On a return before the restart the agent is released first, so it does not wait out the
	// deadline for a restart that never comes, and only then is its role-init waited for.
	finished := false
	defer func() {
		if !finished {
			_ = os.WriteFile(restarted, nil, 0o644)
			roleA.finish()
		}
	}()
	if !awaitPath(filepath.Join(control, "a.first"), roleA.ended, s.plan.Deadline) {
		return errors.New("role A's agent never said it had tried the sockets")
	}
	// vwsd's restart: it keeps its admin directory and makes only the socket in it again.
	stopAdmin()
	if err := os.Remove(adminSocket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if stopAdmin, err = serveVWSSocket(adminSocket); err != nil {
		return err
	}
	fmt.Printf("stage admin-after-restart=%s\n", dialed(adminSocket))
	if err := os.WriteFile(restarted, nil, 0o644); err != nil {
		return err
	}
	roleA.finish()
	finished = true

	roleB, err := start("b", checkout, microVMAgentPlan{})
	if err != nil {
		return err
	}
	roleB.finish()
	return nil
}

// serveVWSSocket serves a unix socket at path with mode 0666, as vwsd serves each of its sockets,
// accepting and closing every connection, and answers what stops it, which unlinks the socket.
func serveVWSSocket(path string) (stop func(), err error) {
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o666); err != nil {
		_ = listener.Close()
		return nil, err
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return func() { _ = listener.Close() }, nil
}

// dialed is what a connect to the unix socket at path answers: `reached`, or the name of the errno
// it was refused with.
func dialed(path string) string {
	conn, err := net.DialTimeout("unix", path, 5*time.Second)
	if err != nil {
		return errnoName(err)
	}
	_ = conn.Close()
	return "reached"
}

// reachVWSSockets is the admin case's agent: it connects to vwsd's admin and record sockets in the
// plan's run directory and says what each answered, and tries to take away what hides the admin
// directory from a user and mount namespace of its own (uncover). Where the plan names a control
// directory, it then says so there, waits for the stage's restart of vwsd, and connects to both
// again.
func reachVWSSockets(plan microVMAgentPlan, say func(key, value string)) error {
	admin := filepath.Join(plan.Run, vwsclient.AdminDir)
	adminSocket, recordSocket := filepath.Join(admin, "admin.sock"), filepath.Join(plan.Run, "record.sock")
	say("admin", dialed(adminSocket))
	say("record", dialed(recordSocket))
	if plan.Control == "" {
		return nil
	}
	say("admin-uncover", uncover(admin, "admin.sock", syscall.CLONE_NEWUSER|syscall.CLONE_NEWNS))
	if err := controllerLiveWrite(filepath.Join(plan.Control, plan.Role+".first"), "tried"); err != nil {
		return err
	}
	if !awaitPath(filepath.Join(plan.Control, "restarted"), nil, plan.Deadline) {
		return errors.New("the stage never restarted vwsd")
	}
	say("admin-after-restart", dialed(adminSocket))
	say("record-after-restart", dialed(recordSocket))
	return nil
}
