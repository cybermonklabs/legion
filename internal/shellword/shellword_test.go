package shellword

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

// If this test fails because it is brittle, delete it.
func TestWordReadsBackAsItself(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"plain-word_1.0:a@b/c", "", "two words", "it's", "$HOME; printf unexpected"} {
		word := Word(in)
		out, err := exec.Command("sh", "-c", `set -- `+word+`; [ "$#" -eq 1 ] && printf '%s' "$1"`).Output()
		if err != nil {
			t.Fatalf("sh reading %q: %v", word, err)
		}
		if string(out) != in {
			t.Errorf("sh read %q as %q, want %q", word, out, in)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestCommandQuotesEachWordAfterThePrefix(t *testing.T) {
	t.Parallel()
	const account = "operator@example.test"
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\000' \"$CLOUDSDK_CORE_ACCOUNT\" \"$@\"\n"
	if err := testexec.WriteFile(filepath.Join(dir, "agent-secrets"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	words := []string{"secret", "show", "MY KEY", "$HOME", ""}
	cmd := exec.Command("sh", "-c", Command("CLOUDSDK_CORE_ACCOUNT="+account+" ", words...))
	cmd.Env = append(os.Environ(), "PATH="+dir, "HOME=/test-home")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run composed command: %v", err)
	}
	want := strings.Join(append([]string{account}, words...), "\x00") + "\x00"
	if string(out) != want {
		t.Errorf("command emitted NUL-delimited environment and arguments %q, want %q", out, want)
	}
}
