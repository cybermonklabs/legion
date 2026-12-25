package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFlowHoldsCommand(t *testing.T) {
	t.Parallel()
	d := newP0BoundCommandDaemon(t)
	for _, change := range []struct {
		flag, reason string
		holds        bool
	}{
		{"--off", "review the target", false},
		{"--on", "start using the target", true},
	} {
		code, stdout, stderr := d.legion("project", "flow-holds", change.flag, "--reason", change.reason,
			"--operator-token-file", d.tokenFile, "--json")
		if code != 0 {
			t.Fatalf("project flow-holds %s: got exit %d, stderr %q; want the daemon to record the switch", change.flag, code, stderr)
		}
		var result struct{ Holds *bool }
		if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.Holds == nil || *result.Holds != change.holds {
			t.Fatalf("project flow-holds %s: got %q (%v), want holds=%t", change.flag, stdout, err, change.holds)
		}
		var holds bool
		var actor, reason string
		if err := d.store.Pool().QueryRow(t.Context(), `select holds,by_kind,reason from project_flow_holds_changes
			where project='LEGION' order by id desc limit 1`).Scan(&holds, &actor, &reason); err != nil || holds != change.holds || actor != "operator" || reason != change.reason {
			t.Fatalf("stored switch: got holds=%t actor=%q reason=%q (%v), want %t operator %q", holds, actor, reason, err, change.holds, change.reason)
		}
	}
	for _, extra := range [][]string{nil, {"--on", "--off"}} {
		args := append([]string{"project", "flow-holds", "--reason", "choose one", "--operator-token-file", d.tokenFile}, extra...)
		if code, _, stderr := d.legion(args...); code != 2 || !strings.Contains(stderr, "--on or --off") {
			t.Fatalf("project flow-holds %v: got exit %d, stderr %q; want usage error requiring --on or --off", extra, code, stderr)
		}
	}
}
