package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

const migrationDisposalRoleEnv = "MIGRATION_DISPOSAL_TARGET"
const migrationDisposalWriterReached = "migration-disposal: result writer reached before Store.Close"

// migrationDisposalRole runs only in a separately compiled test executable.
// migrate's existing io.Writer seam pauses the actual command before its deferred
// Store.Close can hide a backend incorrectly returned to the pool after an unlock
// error. There is no production setting, callback or fault hook.
func migrationDisposalRole() (int, bool) {
	if os.Getenv(migrationDisposalRoleEnv) != "1" {
		return 0, false
	}
	for _, arg := range os.Args[1:] {
		if arg == "-h" || arg == "--help" {
			fmt.Fprintln(os.Stdout, "migration-disposal: compiled migrate target role")
			return 0, true
		}
	}
	writer := &migrationResultWriter{}
	return migrate(context.Background(), writer, writer), true
}

type migrationResultWriter struct {
	held bool
}

func (w *migrationResultWriter) Write(p []byte) (int, error) {
	if _, err := os.Stdout.Write(p); err != nil {
		return 0, err
	}
	if w.held {
		return len(p), nil
	}
	w.held = true
	if _, err := fmt.Fprintln(os.Stdout, migrationDisposalWriterReached); err != nil {
		return 0, err
	}
	_, err := bufio.NewReader(os.Stdin).ReadString('\n')
	return len(p), err
}

func migrationDisposalChildRefusal() error {
	if os.Getenv(migrationDisposalRoleEnv) != "" {
		return fmt.Errorf("a migration disposal target must not start another target")
	}
	return nil
}

func TestAMigrationDisposalTargetCannotStartAnotherTarget(t *testing.T) {
	// Not parallel: t.Setenv changes the target-role marker for this test process.
	t.Setenv(migrationDisposalRoleEnv, "")
	if err := migrationDisposalChildRefusal(); err != nil {
		t.Fatal(err)
	}
	t.Setenv(migrationDisposalRoleEnv, "1")
	if err := migrationDisposalChildRefusal(); err == nil {
		t.Fatal("target can recursively start another target")
	}
}

func TestTheMigrationDisposalTargetHandlesHelpBeforeTestFlags(t *testing.T) {
	t.Parallel()
	if err := migrationDisposalChildRefusal(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-h")
	cmd.Env = append(os.Environ(), migrationDisposalRoleEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "migration-disposal: compiled migrate target role") {
		t.Fatalf("compiled target role help: %v\n%s", err, out)
	}
}
