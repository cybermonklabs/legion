package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretFormCallbacksKeepExitCodesChecked(t *testing.T) {
	const source = `package main
const exitUsageError = 2
type command struct{}
type secretForm struct { help command; run func() int }
var secretForms []secretForm
func init() { secretForms = []secretForm{{command{}, good}} }
func good() int { return exitUsageError }
func dispatch() int {
	for _, form := range secretForms { return form.run() }
	return 0
}
`
	for _, tc := range []struct{ name, before, after, want string }{
		{"registered checked function", "", "", ""},
		{"undocumented handler exit", "return exitUsageError", "return 17", "exit code 17"},
		{"foreign handler", "command{}, good", "command{}, foreign.Run", "checked local exit-code function"},
		{"literal callback", "command{}, good", "command{}, func() int { return 17 }", "checked local exit-code function"},
		{"changed row", "return form.run()", "form.run = foreign.Run; return form.run()", "cannot be reassigned"},
		{"shadowed row", "return form.run()", "if true { form := foreign.Form(); return form.run() }", "exit code form.run()"},
		{"unknown callback", "range secretForms", "range otherForms", "exit code form.run()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, cliDir)
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			text := source
			if tc.before != "" {
				text = strings.Replace(text, tc.before, tc.after, 1)
			}
			if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			err := checkExitCodes(root, []docConst{{name: "exitUsageError"}})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// TestGhStatusIsThePassThroughExit: agent-secrets gh exits with the status the real gh ended with,
// so ghStatus may return any int, and a function may return a call of it. The same body under
// another name is refused (the control), and a caller's own literal beside the call still is.
func TestGhStatusIsThePassThroughExit(t *testing.T) {
	const source = `package main
import "os"
func ghStatus(state *os.ProcessState) int { return 128 + state.ExitCode() }
func runGh(state *os.ProcessState) int {
	if state == nil {
		return 0
	}
	return ghStatus(state)
}
`
	for _, tc := range []struct{ name, before, after, want string }{
		{"gh's status", "", "", ""},
		{"another name", "ghStatus", "childStatus", "exit code 128 + state.ExitCode()"},
		{"a literal beside it", "return 0", "return 17", "exit code 17"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, cliDir)
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			text := source
			if tc.before != "" {
				text = strings.ReplaceAll(text, tc.before, tc.after)
			}
			if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			err := checkExitCodes(root, nil)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// TestTheCLIsExitCodesAreTheDocumentedOnes: checkExitCodes passes over the CLI's own source, as the
// docs build reads it, with the exit constants docConsts reads there.
func TestTheCLIsExitCodesAreTheDocumentedOnes(t *testing.T) {
	codes, err := docConsts(repoRoot(), cliDir, "exit")
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) == 0 {
		t.Fatal("docConsts read no exit constant in the CLI's source: the check below would see none")
	}
	if err := checkExitCodes(repoRoot(), codes); err != nil {
		t.Fatalf("the CLI's source is refused:\n%v", err)
	}
}

// TestAStorePackageCallsNoExit: checkExitCodes parses every non-test package under
// internal/cipher/secretstore and refuses an os.Exit there, naming its file, since a store's code
// runs inside agent-secrets and cipherd alike and an exit code from it is none the error page
// lists. A store package that calls none passes (the control).
func TestAStorePackageCallsNoExit(t *testing.T) {
	const cli = "package main\nfunc run() int { return 0 }\n"
	for _, tc := range []struct{ name, store, want string }{
		{"store exit", "package fixture\nimport \"os\"\nfunc Quit() { os.Exit(3) }\n", "internal/cipher/secretstore/fixture/store.go"},
		{"store without exit", "package fixture\nfunc Quit() {}\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for dir, text := range map[string]string{cliDir: cli, storesDir + "/fixture": tc.store} {
				if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
					t.Fatal(err)
				}
				name := "main.go"
				if dir != cliDir {
					name = "store.go"
				}
				if err := os.WriteFile(filepath.Join(root, dir, name), []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := checkExitCodes(root, nil)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "os.Exit") {
				t.Fatalf("got %v, want the os.Exit in %s refused", err, tc.want)
			}
		})
	}
}

// TestAFileOnlyATagBuildCompilesIsNoPartOfTheCLI: checkExitCodes reads the files a build of the CLI
// for a release platform compiles, so a file only a build with a tag of its own compiles (the exec
// tests' hooked build of agent-secrets, cmd/cipher/backoff_test_hook.go) may exit with a code the
// error page does not list. The same exit in a file one release platform's plain build compiles is
// refused (the control).
func TestAFileOnlyATagBuildCompilesIsNoPartOfTheCLI(t *testing.T) {
	const cli = "package main\nfunc run() int { return 0 }\n"
	for _, tc := range []struct{ name, constraint, want string }{
		{"test tag", "//go:build cipher_test_backoff\n\n", ""},
		{"one release platform", "//go:build darwin && !cgo\n\n", "exit code 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, cliDir), 0755); err != nil {
				t.Fatal(err)
			}
			files := map[string]string{
				"main.go": cli,
				"hook.go": tc.constraint + "package main\nimport \"os\"\nfunc init() { os.Exit(2) }\n",
			}
			for name, text := range files {
				if err := os.WriteFile(filepath.Join(root, cliDir, name), []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := checkExitCodes(root, nil)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q refused", err, tc.want)
			}
		})
	}
}
