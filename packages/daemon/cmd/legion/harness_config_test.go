package main

import (
	"strings"
	"testing"
)

// Every harness command reads harness: of --config, and a flag given on the command line wins over
// the file: the DSN file the command reads is the file's without the flag and the flag's with it.
// Control: a loader that sets a flag the command line already set reads the file's DSN file in the
// second case, and the test fails.
func TestAHarnessFlagWinsOverTheConfigFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fromFile, fromFlag := dir+"/dsn-from-config", dir+"/dsn-from-flag"
	token := writeFile(t, "token", "secret\n")
	cfg := writeFile(t, "harness.yaml", "harness:\n  postgres_dsn_file: "+fromFile+"\n  executor:\n    id: ex1\n    token_file: "+token+"\n    listen: 127.0.0.1:0\n")
	commands := map[string][]string{
		"migrate":  {},
		"driver":   {},
		"executor": {},
		"gateway":  {"--stdio"},
		"run":      {"--stdio"},
	}
	for command, extra := range commands {
		code, _, stderr := legionRun(t, append([]string{"harness", command, "--config", cfg}, extra...)...)
		if code != 1 || !strings.Contains(stderr, fromFile) {
			t.Errorf("harness %s --config = %d, stderr %q; want the DSN file of the config, %s, read", command, code, stderr, fromFile)
		}
		code, _, stderr = legionRun(t, append([]string{"harness", command, "--config", cfg, "--postgres-dsn-file", fromFlag}, extra...)...)
		if code != 1 || !strings.Contains(stderr, fromFlag) || strings.Contains(stderr, fromFile) {
			t.Errorf("harness %s --config --postgres-dsn-file = %d, stderr %q; want the flag's DSN file, %s, read", command, code, stderr, fromFlag)
		}
	}
	code, _, stderr := legionRun(t, "harness", "migrate", "--config", writeFile(t, "bad.yaml", "harness:\n  postgres_dns_file: x\n"))
	if code != 1 || !strings.Contains(stderr, "postgres_dns_file") {
		t.Errorf("harness migrate with a misspelled key = %d, stderr %q; want the key refused", code, stderr)
	}
}
