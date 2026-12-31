package sandbox

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

// The standard output of a run of the new way is the connection the launcher speaks ACP on, so
// nothing of the start script may write a byte there. The two install blocks reach the network and
// absolute paths of the image, so this test runs the part a test machine can run, the setup block
// and the exec, with a stub program, and holds the blocks it cannot run to their redirection.
func TestTheStartScriptLeavesStandardOutputToTheProgram(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	argv := startArgv(home, 7, nil, "", []string{"/bin/sh", "-c", "echo the setup speaks; echo its error 1>&2"},
		[]string{"/bin/echo", "the program speaks"}, 1)
	if argv[0] != "/bin/sh" {
		t.Fatalf("the start argv is %q, want the start script", argv)
	}
	command := exec.Command(argv[0], argv[1:]...)
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	if err := command.Run(); err != nil {
		t.Fatalf("the start script: %v\nstandard error:\n%s", err, errOut.String())
	}
	if out.String() != "the program speaks\n" {
		t.Errorf("the standard output of the start script is %q, want the program's line alone", out.String())
	}
	if !strings.Contains(errOut.String(), "the setup speaks") || !strings.Contains(errOut.String(), "its error") {
		t.Errorf("the error output of the start script is %q, want both lines of the setup", errOut.String())
	}
}

func TestEachInstallBlockOfTheStartScriptWritesToTheErrorOutput(t *testing.T) {
	t.Parallel()
	script := startScript(roleStateHome("tester"), 7, testPlugins(), claudeConfigDir("tester"), 1)
	blocks := strings.Count(script, "\n) 1>&2\n")
	if opened := strings.Count(script, "\n(\n"); opened != 2 || blocks != opened {
		t.Errorf("the start script opens %d blocks and sends %d of them to the error output, want two of each:\n%s", opened, blocks, script)
	}
	for _, word := range []string{"/usr/local/bin/npm", "/usr/local/bin/bun", "node -e"} {
		at := strings.Index(script, word)
		if at < 0 {
			t.Fatalf("the start script runs no %s:\n%s", word, script)
		}
		if closed := strings.Index(script[at:], "\n) 1>&2\n"); closed < 0 {
			t.Errorf("%s stands outside a block that writes to the error output:\n%s", word, script)
		}
	}
	if !strings.HasSuffix(script, "exec \"$@\"\n") {
		t.Errorf("the start script does not end in the exec of the program:\n%s", script)
	}
}

func TestTheStartOfARunOfTheNewWayKeepsTheStartScript(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := agentOrderSpec(t)
	spec.Plugins = testPlugins()
	start := launcherCommand(launchOf(t, r, spec), r)
	if start.Argv[0] != "/bin/sh" || start.Argv[1] != "-c" || start.Argv[3] != startName {
		t.Fatalf("the argv of a run of the new way is %q, want the start script around the adapter", start.Argv)
	}
	if !strings.Contains(start.Argv[2], claudeCodeRoot(roleStateHome("implementer"))) {
		t.Errorf("the start script of a run of the new way installs no Claude Code:\n%s", start.Argv[2])
	}
	spec.Plugins = nil
	if plain := launcherCommand(launchOf(t, r, spec), r); plain.Argv[0] != "/bin/sh" {
		t.Errorf("a run of the new way without a plugin pair is not wrapped: %q", plain.Argv)
	}
}
