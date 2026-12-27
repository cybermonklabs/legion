package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
)

func TestConfiguredCallersKeepToolUsers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	one, two := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	if err := os.WriteFile(one, []byte("token-one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(two, []byte("token-two\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config := "harness:\n  gateway:\n    callers:\n      first:\n        actor: service:registrar\n        token_file: " + one + "\n        tool_user: alice\n      second:\n        actor: service:registrar\n        token_file: " + two + "\n        tool_user: bob\n"
	path := filepath.Join(dir, "harness.yaml")
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadHarnessConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{Use: "gateway"}
	var flags harnessFlags
	flags.register(cmd)
	if err := applyHarnessConfig(cmd, cfg, &flags); err != nil {
		t.Fatal(err)
	}
	callers, err := flags.readCallers()
	if err != nil || len(callers) != 2 {
		t.Fatalf("callers = %+v, %v", callers, err)
	}
	got := make(map[string]string)
	for _, caller := range callers {
		got[string(caller.Token)] = caller.ToolUser
	}
	if got["token-one"] != "alice" || got["token-two"] != "bob" {
		t.Fatalf("token users = %v", got)
	}
}
