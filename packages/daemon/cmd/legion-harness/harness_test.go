package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The serving commands refuse bad transport and actor settings before opening the log.
// Control: without the loopback check, a non-loopback address reaches the DSN read and fails
// with the wrong error.
func TestHarnessServesOnStdioOrALoopbackListenerWithCallers(t *testing.T) {
	t.Parallel()
	token := writeFile(t, "token", "secret\n")
	shared := writeFile(t, "shared", " secret \n")
	empty := writeFile(t, "empty", " \t\n")
	missing := token + ".missing"
	alice := "person:a@example.com=" + token
	for _, command := range []string{"run", "gateway"} {
		cases := []struct {
			name   string
			flags  []string
			stderr string
		}{
			{"no transport", nil, "exactly one of --stdio and --listen"},
			{"both transports", []string{"--stdio", "--stdio-actor", "person:a@example.com", "--listen", "127.0.0.1:0", "--caller", alice}, "exactly one of --stdio and --listen"},
			{"stdio without an actor", []string{"--stdio"}, "harness.stdio_actor"},
			{"session as stdio actor", []string{"--stdio", "--stdio-actor", "session:fc906716-4171-4094-8aa5-19f89ef680b9"}, "person or service"},
			{"stdio actor with uppercase email", []string{"--stdio", "--stdio-actor", "person:A@example.com"}, `--stdio-actor "person:A@example.com"`},
			{"stdio with a caller", []string{"--stdio", "--stdio-actor", "person:a@example.com", "--caller", alice}, "--caller is for --listen"},
			{"listen without a caller", []string{"--listen", "127.0.0.1:0"}, "--listen needs --caller"},
			{"caller without a file", []string{"--listen", "127.0.0.1:0", "--caller", "person:a@example.com="}, "ACTOR=FILE"},
			{"session as a caller", []string{"--listen", "127.0.0.1:0", "--caller", "session:fc906716-4171-4094-8aa5-19f89ef680b9=" + token}, "person or service"},
			{"malformed caller actor", []string{"--listen", "127.0.0.1:0", "--caller", "alice=" + token}, `--caller "alice"`},
			{"caller with uppercase email", []string{"--listen", "127.0.0.1:0", "--caller", "person:A@example.com=" + token}, `--caller "person:A@example.com"`},
			{"missing token file", []string{"--listen", "127.0.0.1:0", "--caller", "person:a@example.com=" + missing}, "read the token"},
			{"whitespace only token", []string{"--listen", "127.0.0.1:0", "--caller", "person:a@example.com=" + empty}, "is empty"},
			{"callers with the same trimmed token", []string{"--listen", "127.0.0.1:0", "--caller", alice, "--caller", "service:b=" + shared}, "same token"},
			{"invalid operator", []string{"--stdio", "--stdio-actor", "person:a@example.com", "--operator", "A@example.com"}, "lowercase email address"},
			{"all IPv4 addresses", []string{"--listen", "0.0.0.0:0", "--caller", alice}, "not a loopback address"},
			{"all IPv6 addresses", []string{"--listen", "[::]:0", "--caller", alice}, "not a loopback address"},
			{"a remote address", []string{"--listen", "192.0.2.1:7000", "--caller", alice}, "not a loopback address"},
			{"a hostname", []string{"--listen", "localhost:7000", "--caller", alice}, "no IP address and port"},
			{"stdio with a person", []string{"--stdio", "--stdio-actor", "person:a@example.com"}, "read the DSN"},
			{"stdio with a service", []string{"--stdio", "--stdio-actor", "service:terminal"}, "read the DSN"},
			{"listen with a caller", []string{"--listen", "127.0.0.1:0", "--caller", alice}, "read the DSN"},
		}
		for _, tc := range cases {
			t.Run(command+"/"+tc.name, func(t *testing.T) {
				code, stdout, stderr := harnessRun(t, append([]string{command, "--postgres-dsn-file", missing}, tc.flags...)...)
				if code != 1 || stdout != "" || !strings.Contains(stderr, tc.stderr) {
					t.Errorf("exit %d, stdout %q, stderr %q; want exit 1, empty stdout and stderr containing %q", code, stdout, stderr, tc.stderr)
				}
			})
		}
	}
}

func TestAgentDefinitionsStayInsideTheirDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const contents = "---\nname: worker\nmodel: mock/mock-model\n---\nTest definition.\n"
	if err := os.WriteFile(filepath.Join(dir, "worker.md"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "alias.md")
	if err := os.Symlink("worker.md", link); err != nil {
		t.Fatal(err)
	}
	read := definitionsIn(dir)
	for _, name := range []string{"worker", "alias"} {
		got, path, err := read(name)
		if err != nil || string(got) != contents || path != filepath.Join(dir, name+".md") {
			t.Fatalf("read %s: path %q, %d bytes, error %v; want the installed definition", name, path, len(got), err)
		}
	}
	if _, _, err := read("missing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing installed definition: %v; want not exist", err)
	}

	replacement := filepath.Join(dir, "replacement")
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing.md"), replacement); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, link); err != nil {
		t.Fatal(err)
	}
	if got, _, err := read("alias"); err == nil || errors.Is(err, os.ErrNotExist) || len(got) != 0 {
		t.Fatalf("replaced alias: %d bytes, error %v; want refusal at the directory boundary, not lookup of the target", len(got), err)
	}
}
