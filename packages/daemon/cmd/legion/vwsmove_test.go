package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestMoveJJCommandRefusesOutsideLauncherNamespace(t *testing.T) {
	t.Parallel()
	var out, stderr bytes.Buffer
	code := run(context.Background(), []string{"legion", "launcher", "workspace-move-jj", "--roles-dir", "/var/run/legion/roles", "--microvm", "--workspace", "/vws/workspaces/acme/widgets/issue-1", "--", "status"}, &out, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), "user namespace") {
		t.Fatalf("uncontained command = %d, %s", code, stderr.String())
	}
	if out.Len() != 0 {
		t.Fatalf("uncontained jj ran: %s", out.String())
	}
}
