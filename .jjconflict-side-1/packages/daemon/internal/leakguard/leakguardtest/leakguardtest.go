// Package leakguardtest writes the stand-in shared public leak checks the guard's own tests and
// the tests of everything that drives the guard are run against. The real check is a script no
// clone of this repository holds — the daemon reads it from a private repository and the pod's
// launcher installs what the daemon served — and the guard refuses a write it can run no check
// for under a deployment that names one, so every test whose write reaches the shared check
// carries a stand-in of its own (a push through the pre-push hook that can only write to a local
// path reaches none: the hook clears it first, Guard.StaysLocal; an in-process Guard.Push still
// runs the check): a shell script under the real check's name, which reads its standard input as
// the real one does, so nothing is left in a pipe when it exits, and whose exit status is the
// verdict.
//
// What a caller needs of that stand-in differs, so the shapes are offered rather than flattened
// into one: Passes, Refuses and CannotFinish are the plain ones, Refusing is a refusal whose
// report is the caller's own, Recording records the call it was handed, Reading is the
// two-go shape of a call whose body is on standard input, and AnswersHelp is a check a pod's
// launcher installs, counting the verifications that ran it. GitHubTarball writes the tarball
// GitHub serves of the check's repository, which the daemon packs for the launcher, and Tarball
// one of a shape GitHub's is not. GhReadNotFound and GhReadServerError are what gh prints for
// the guard's own REST visibility read of a repository GitHub answers 404 and 500 for, which a
// stand-in gh of the guard's tests and of `legion gh`'s prints in the real gh's place.
//
// It also holds the fixture private-name rule file (Rules, written by WriteRules) and the
// invented names its rules refuse and allow: the guard runs the rule file a deployment names, and
// no Legion binary carries one of its own.
//
// It is an ordinary package rather than a _test.go file of one of them because cmd/legion is
// package main, which can import no other package's test-only helpers (internal/fixturegit says
// the same of itself). It imports the guard not at all, so that the guard's own in-package tests
// can use it: a file of package leakguard importing a package that imported leakguard would be an
// import cycle.
package leakguardtest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// CheckName is the shared check's file name, which is how the guard finds it on PATH. The guard
// spells it for itself (leakguard.checkName, unexported), and the two parting is what the guard's
// own resolution tests fail on: they write a stand-in with Write and read it back through the
// guard's PATH lookup (leakguard/check_test.go).
const CheckName = "public-leak-check.sh"

// ProgramName is the file beside the check that the check only runs, and Program a stand-in body
// for it, which a stand-in check a test installs carries beside itself. ReadmeName and
// MustPassName are the two other files the check's manifest digest covers (leakguard.Manifest), and
// Readme and MustPass stand-in bodies for them. A test holds a stand-in to a digest by computing
// leakguard.Manifest over its directory, never by a copy of the formula here.
const (
	ProgramName  = "public_leak_check.py"
	Program      = "# the check itself\n"
	ReadmeName   = "README.md"
	Readme       = "# the check's readme\n"
	MustPassName = "must-pass-lines.txt"
	MustPass     = "a line the self-test must pass\n"
)

// Companions writes, beside the stand-in check in dir, the files its manifest covers but the
// check itself: program as its public_leak_check.py (none where program is empty), and Readme and
// MustPass. A test that holds a stand-in to the deployment's manifest digest writes them, so the
// digest is computable.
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

// recordVar names the file a recording stand-in appends what it was asked to, which is how a test
// reads whether the check ran at all and with what. A stand-in run without it records nowhere.
const recordVar = "LEAK_CHECK_RECORD"

// stdinVar names the file the guard hands a check that answered the exit-4 handshake: the call's
// standard input, buffered. It is the guard's own variable (leakguard's gh.go), spelled here
// because this package imports the guard not at all.
const stdinVar = "PUBLIC_LEAK_CHECK_STDIN"

// readsStdin is what every plain stand-in begins with: the real check reads its standard input,
// and one that did not would leave the guard writing into a pipe nobody drains.
const readsStdin = "cat >/dev/null 2>&1\n"

// The plain stand-ins. Passes clears every write; Refuses refuses it as the check refuses one of
// ours, its report and exit 3; CannotFinish is the check that could not be made to run, which the
// guard reads as a setup failure rather than a verdict.
const (
	Passes       = readsStdin + "exit 0\n"
	Refuses      = readsStdin + "echo 'LEAK CHECK: refusing: one of ours'\nexit 3\n"
	CannotFinish = readsStdin + "echo 'LEAK CHECK SETUP ERROR: python3 did not start'\nexit 2\n"
)

// Refusing is Refuses with a report of the caller's own, the line the check prints before it
// exits 3 and the whole of what a refusal carries back from it. A caller whose tests read that
// text back — `legion gh`, whose report names the call it refused — builds its stand-in from
// here rather than from Refuses.
func Refusing(report string) string {
	return readsStdin + "echo '" + report + "'\nexit 3\n"
}

// AnswersHelp is the stand-in of a check a pod's launcher installs: it answers `--help` as the
// real one does, with the usage header naming the two shapes the install's verification reads
// (check-public-text and gh-guard) and exit 1, and appends one line to the file runs names on
// every run, so a test reads how many verifications ran. The path is written into the script
// rather than read from the environment, since the verification hands the check none of the
// test's. It reads no standard input: the verification gives it none.
func AnswersHelp(runs string) string {
	return "echo help >>" + shellprefix.Literal(runs) + "\n" +
		"echo '# Usage: check-public-text FILE..., --commits REV..., --tree DIR, gh-guard ARGS, or REMOTE URL.'\nexit 1\n"
}

// Recording is script with a line before it that appends the call's own arguments to the file
// recordVar names, so a test can read that the guard ran the check and what it handed it.
func Recording(script string) string {
	return "printf 'checked %s\\n' \"$*\" >>\"${" + recordVar + ":-/dev/null}\"\n" + script
}

// Reading is the check's two-go shape for a call whose body is on standard input: the first run
// exits 4 to say the call reads standard input, and the second, handed that input as the file
// stdinVar names, records what it read in recordVar and ends with status — 0 for a call it
// clears, anything else for one it refuses, report being the line it prints first.
func Reading(status int, report string) string {
	refusal := ""
	if report != "" {
		refusal = "echo '" + report + "'\n"
	}
	return "if [ -z \"$" + stdinVar + "\" ]; then exit 4; fi\n" +
		"printf 'checked stdin %s\\n' \"$(cat \"$" + stdinVar + "\")\" >>\"${" + recordVar + ":-/dev/null}\"\n" +
		refusal + fmt.Sprintf("exit %d\n", status)
}

// WriteFile writes script as the body of a stand-in shared check in dir, under the real check's
// own name, and answers its path. The file is executable, since the guard runs it as a program,
// and a second call over the same directory replaces it, which is how a test moves a disk from
// one stand-in to another. It answers an error rather than failing, for the caller that has no
// *testing.T to fail: a TestMain, which runs before any test has one (internal/workspace's
// stand-in, written once for the package's own home).
func WriteFile(dir, script string) (string, error) {
	path := filepath.Join(dir, CheckName)
	if err := execfile.Write(path, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		return "", err
	}
	return path, nil
}

// Write is WriteFile for a test, which it fails rather than answering the error to.
func Write(t testing.TB, dir, script string) string {
	t.Helper()
	path, err := WriteFile(dir, script)
	if err != nil {
		t.Fatal(err)
	}
	return path
}
