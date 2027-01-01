package leakguardtest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

const CheckName = "public-leak-check.sh"

const (
	ProgramName  = "public_leak_check.py"
	Program      = "# the check itself\n"
	ReadmeName   = "README.md"
	Readme       = "# the check's readme\n"
	MustPassName = "must-pass-lines.txt"
	MustPass     = "a line the self-test must pass\n"
)

func Companions(t testing.TB, dir, program string) {
	t.Helper()
	files := map[string]string{ReadmeName: Readme, MustPassName: MustPass}
	if program != "" {
		files[ProgramName] = program
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const recordVar = "LEAK_CHECK_RECORD"

const stdinVar = "PUBLIC_LEAK_CHECK_STDIN"

const readsStdin = "cat >/dev/null 2>&1\n"

const (
	Passes       = readsStdin + "exit 0\n"
	Refuses      = readsStdin + "echo 'LEAK CHECK: refusing: one of ours'\nexit 3\n"
	CannotFinish = readsStdin + "echo 'LEAK CHECK SETUP ERROR: python3 did not start'\nexit 2\n"
)

func Refusing(report string) string {
	return readsStdin + "echo '" + report + "'\nexit 3\n"
}

func AnswersHelp(runs string) string {
	return "echo help >>" + shellprefix.Literal(runs) + "\n" +
		"echo '# Usage: check-public-text FILE..., --commits REV..., --tree DIR, gh-guard ARGS, or REMOTE URL.'\nexit 1\n"
}

func Recording(script string) string {
	return "printf 'checked %s\\n' \"$*\" >>\"${" + recordVar + ":-/dev/null}\"\n" + script
}

func Reading(status int, report string) string {
	refusal := ""
	if report != "" {
		refusal = "echo '" + report + "'\n"
	}
	return "if [ -z \"$" + stdinVar + "\" ]; then exit 4; fi\n" +
		"printf 'checked stdin %s\\n' \"$(cat \"$" + stdinVar + "\")\" >>\"${" + recordVar + ":-/dev/null}\"\n" +
		refusal + fmt.Sprintf("exit %d\n", status)
}

func WriteFile(dir, script string) (string, error) {
	path := filepath.Join(dir, CheckName)
	if err := execfile.Write(path, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		return "", err
	}
	return path, nil
}

// Write writes script as the stand-in shared check in dir, and answers its path. A test of the leak
// guard, or of code that runs it, takes this stand-in (with Passes, Refuses or a script of its own),
// and the invented names of this package (InventedHost, InventedWord) where it needs text the guard
// clears.
func Write(t testing.TB, dir, script string) string {
	t.Helper()
	path, err := WriteFile(dir, script)
	if err != nil {
		t.Fatal(err)
	}
	return path
}
