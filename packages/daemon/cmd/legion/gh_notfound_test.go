package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
)

const noSuchRepo = "acme/no-such-repo"

var restRead = strings.Join(leakguard.VisibilityReadWithHeadersArgs(noSuchRepo), " ")

func visibilityReadGh(t *testing.T, read string) (stub, record string) {
	t.Helper()
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	stub, record = filepath.Join(dir, "real-gh"), filepath.Join(dir, "record")
	script := ghStandInHelp(help) +
		"printf '%s\\n' \"$*\" >> " + shellWord(record) + "\n" +
		"if [ \"$*\" = " + shellWord(restRead) + " ]; then\n" + read + "fi\n" +
		"echo 'gh ran'\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return stub, record
}

func curlNotFound(t *testing.T) string { return printsAnswer(forkReadFixture(t, "not-found.http"), 0) }
