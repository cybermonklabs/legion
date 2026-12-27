package aws_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

func TestRoleServiceProvisionWaitsPastOneRetirementWindowAndStopsAtItsBound(t *testing.T) {
	children, err := runRoleService(t, exampleRoleServiceArgs())
	require.NoError(t, err)
	run := children["example-roles-provision"]
	require.Equal(t, "40m", run.RPC.GetCustomTimeouts().GetCreate())
	require.Equal(t, "40m", run.RPC.GetCustomTimeouts().GetUpdate())
	for _, row := range []struct {
		name, mode string
		success    bool
		waits      string
	}{
		{"retirement and ordinary work", "fourth", true, "4\n"},
		{"total waiter exhausted", "always", false, "4\n"},
		{"not a waiter timeout", "denied", false, "1\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			program := `#!/bin/sh
set -eu
case "$1 $2" in
  'ecs run-task') printf '%s\n' task-example ;;
  'ecs wait')
    count=0
    if [ -f "$WAIT_RECORD/count" ]; then read -r count < "$WAIT_RECORD/count"; fi
    count=$((count + 1)); printf '%s\n' "$count" > "$WAIT_RECORD/count"
    if [ "$WAIT_MODE" = denied ]; then echo AccessDenied >&2; exit 254; fi
    if [ "$WAIT_MODE" = always ] || [ "$count" -lt 4 ]; then echo 'Waiter TasksStopped failed: Max attempts exceeded' >&2; exit 255; fi ;;
  'ecs describe-tasks') printf '%s\n' 0 ;;
  *) echo "unexpected aws command: $*" >&2; exit 2 ;;
esac
`
			require.NoError(t, testexec.WriteFile(filepath.Join(root, "aws"), []byte(program), 0o755))
			cmd := exec.CommandContext(testwait.Context(t), "/bin/bash", "-c", run.Inputs["create"].StringValue())
			cmd.Env = []string{"PATH=" + root + ":/usr/bin:/bin", "WAIT_RECORD=" + root, "WAIT_MODE=" + row.mode, "TMPDIR=" + root}
			out, err := cmd.CombinedOutput()
			if row.success {
				require.NoError(t, err, "%s", out)
			} else {
				require.Error(t, err, "%s", out)
			}
			waits, err := os.ReadFile(filepath.Join(root, "count"))
			require.NoError(t, err)
			require.Equal(t, row.waits, string(waits))
			if row.success {
				require.Contains(t, string(out), "after 30 minutes")
			} else if row.mode == "denied" {
				require.True(t, strings.Contains(string(out), "AccessDenied"))
			}
		})
	}
}
