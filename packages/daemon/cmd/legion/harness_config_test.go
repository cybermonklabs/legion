package main

import (
	"strings"
	"testing"
)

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
		"gateway":  {"--stdio", "--stdio-actor", "person:a@example.com"},
		"run":      {"--stdio", "--stdio-actor", "person:a@example.com"},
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

func TestHarnessConfigActors(t *testing.T) {
	t.Parallel()
	missing := t.TempDir() + "/missing-dsn"
	token := writeFile(t, "token", "secret\n")
	const stdio = "  stdio_actor: person:a@example.com\n"
	callers := "  gateway:\n    listen: 127.0.0.1:0\n    callers:\n      - actor: person:a@example.com\n        token_file: " + token + "\n"
	invalidCaller := callers + "      - actor: invalid\n        token_file: " + token + "\n"
	const invalidOperator = stdio + "  operators: [a@example.com, Invalid@example.com]\n"
	cases := []struct {
		name   string
		config string
		flags  []string
		stderr string
	}{
		{"stdio actor from YAML", stdio, []string{"--stdio"}, missing},
		{"stdio actor flag replaces YAML", "  stdio_actor: invalid\n", []string{"--stdio", "--stdio-actor", "person:a@example.com"}, missing},
		{"stdio refuses the migration marker", "  stdio_actor: service:unrecorded\n", []string{"--stdio"}, `--stdio-actor "service:unrecorded"`},
		{"callers from YAML", callers, nil, missing},
		{"service name is separate from the YAML token path", strings.Replace(callers, "person:a@example.com", "service:api=e2e", 1), nil, missing},
		{"listener refuses the migration marker", strings.Replace(callers, "person:a@example.com", "service:unrecorded", 1), nil, `--caller "service:unrecorded"`},
		{"every caller in YAML is used", invalidCaller, nil, `--caller "invalid"`},
		{"caller flag replaces YAML list", invalidCaller, []string{"--caller", "service:api=" + token}, missing},
		{"every operator in YAML is used", invalidOperator, []string{"--stdio"}, `--operator "Invalid@example.com"`},
		{"operators refuse the migration marker", stdio + "  operators: ['service:unrecorded']\n", []string{"--stdio"}, `--operator "service:unrecorded"`},
		{"operator flag replaces YAML list", invalidOperator, []string{"--stdio", "--operator", "op@example.com"}, missing},
		{"removed gateway token key", callers + "    token_file: " + token + "\n", []string{"--caller", "service:api=" + token}, "field token_file not found"},
	}
	for _, command := range []string{"run", "gateway"} {
		for _, tc := range cases {
			t.Run(command+"/"+tc.name, func(t *testing.T) {
				cfg := writeFile(t, "harness.yaml", "harness:\n  postgres_dsn_file: "+missing+"\n"+tc.config)
				code, stdout, stderr := legionRun(t, append([]string{"harness", command, "--config", cfg}, tc.flags...)...)
				if code != 1 || stdout != "" || !strings.Contains(stderr, tc.stderr) {
					t.Errorf("exit %d, stdout %q, stderr %q; want exit 1, empty stdout and stderr containing %q", code, stdout, stderr, tc.stderr)
				}
			})
		}
	}
}
