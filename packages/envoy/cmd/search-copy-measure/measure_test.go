package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestRowSecurityStatementsAreTheMigrationsBytes(t *testing.T) {
	sources, err := rowSecuritySQL.ReadFile("sql/rls/SOURCES.tsv")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(sources)), "\n")[1:]
	if len(lines) != len(rowSecurityStatements) {
		t.Fatalf("SOURCES.tsv names %d statements, the program holds %d", len(lines), len(rowSecurityStatements))
	}
	for at, line := range lines {
		fields := strings.Split(line, "\t")
		statement := rowSecurityStatements[at]
		sum := sha256.Sum256([]byte(statement.text))
		if fields[0] != statement.file || fields[4] != hex.EncodeToString(sum[:]) {
			t.Errorf("%s: its bytes are not those SOURCES.tsv names", statement.file)
		}
	}
	if got := len(rowSecurityFunctions()); got != 8 {
		t.Errorf("the statements create %d functions, want 8", got)
	}
}

func TestEveryStatementIsThere(t *testing.T) {
	for name, text := range map[string]string{
		"engine": engineSQL, "screen": screenSQL, "pick wide": pickWideSQL, "pick wide without": pickWideWithout,
		"pick narrow": pickNarrowSQL, "pick narrow without": pickNarrowWithout, "rank": rankSQL, "keyed page": keyedPageSQL,
		"count keys": countKeysSQL,
	} {
		if strings.TrimSpace(text) == "" {
			t.Errorf("%s: empty", name)
		}
	}
}

func TestNoAddressNoRun(t *testing.T) {
	t.Setenv("DISPATCH_COPY_DATABASE_URL", "")
	var out bytes.Buffer
	if got := run(config{runs: 1}, &out); got != 2 {
		t.Fatalf("run without an address ended %d, want 2", got)
	}
}

func TestReaderVisibilityForm(t *testing.T) {
	got := string(reader{name: "largest", sees: []string{"P"}}.visibility())
	want := `{"person":"copy-measure@example.invalid","session":null,"own_sign_in":false,"open":false,"all":false,"sees":["P"],"private":false,"lists":[],"issued":null,"login":null}`
	if got != want {
		t.Fatalf("visibility %s, want %s", got, want)
	}
}

func TestStepErrorsHoldNoText(t *testing.T) {
	if got := stepError("pick", errKeysShapeText).Error(); got != "pick: failed (detail withheld)" {
		t.Fatalf("got %q", got)
	}
}

var errKeysShapeText = &textError{"a title from a row"}

type textError struct{ text string }

func (e *textError) Error() string { return e.text }
