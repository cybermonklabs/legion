//go:build linux

package launcher

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Every git and jj of the reviewer's own clone's provisioning starts in the role's own unprivileged
// user namespace (enterRoleUserNamespace), as the role's shim does: it runs there as the image's
// unprivileged user, mapped to the uid its parent runs as, with no capability, so a command the
// clone's configuration or the reviewer's home names cannot unmount or remount a cover role-init
// made. The stand-in git here is a shell that prints its user map and its effective capabilities.
// The control is the same runner with no namespace: the child is in its parent's user namespace.
func TestTheReviewClonesCommandsRunInTheRolesOwnUserNamespace(t *testing.T) {
	requireRoleNamespaces(t)
	const probe = "cat /proc/self/uid_map; grep '^CapEff:' /proc/self/status"
	read := func(run workspace.Runner) string {
		t.Helper()
		result, err := run.Run(context.Background(), workspace.Command{Argv: []string{"git", "-c", probe}, Dir: t.TempDir(), Timeout: time.Minute})
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("run the probe: %v, exit %d, %q", err, result.ExitCode, result.Stderr)
		}
		return result.Stdout
	}
	tools := map[string]string{"git": "/bin/sh"}
	host := os.Getuid()
	nested := read(workspace.NewRunnerEntering(time.Minute, tools, enterRoleUserNamespace(host)))
	fields := strings.Fields(nested)
	if len(fields) < 5 || fields[0] != strconv.Itoa(roleUID) || fields[1] != strconv.Itoa(host) || fields[2] != "1" {
		t.Fatalf("the provisioning's command reads its user map and capabilities as %q, want %d mapped to %d alone", nested, roleUID, host)
	}
	if capabilities := fields[len(fields)-1]; strings.Trim(capabilities, "0") != "" {
		t.Errorf("the provisioning's command holds the capabilities %s, want none", capabilities)
	}
	plain := read(workspace.NewRunner(time.Minute, tools))
	if strings.HasPrefix(strings.TrimSpace(plain), strconv.Itoa(roleUID)+" ") {
		t.Errorf("control: the runner with no namespace reads its user map as %q, want its parent's", plain)
	}
}
