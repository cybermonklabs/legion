package sameoutput

// The old readers of packages/contracts/fixtures/capability-redaction.json, row 10d of rows.json
// (R44), moved here unchanged from the merge base, f038551e7c34, when the tests that ran them
// moved onto contracttest.Cases. From packages/daemon/internal/capabilities/capabilities_test.go:
// readFixture, a copy of the helper that stays there for the plugin's report, and redactionCase;
// and redactionPatterns, the four lines each of three tests there read the fixture with, as a
// function of their own. From packages/daemon/internal/daemon/capability_reports_test.go:
// redactionBranch and redactionBranches. Each reads the fixture by its path from the working
// directory, as it did from its own package's, so readers_test.go runs each from a directory of
// its own.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// readFixture decodes one file of packages/contracts/fixtures into into.
func readFixture(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("decode the fixture %s: %v", name, err)
	}
}

// redactionCase is one entry of packages/contracts/fixtures/capability-redaction.json's patterns:
// a detail and what it reads cleaned, each prefixed with Pad letters `a` where it has one. The
// plugin's cleanDetail is held to the same cases (packages/pi-legion/src/capability-report.test.ts).
type redactionCase struct {
	Pattern string `json:"pattern"`
	Name    string `json:"name"`
	Pad     int    `json:"pad"`
	Detail  string `json:"detail"`
	Want    string `json:"want"`
}

// redactionPatterns is the fixture's patterns as three tests of capabilities_test.go read them, in
// the same four lines each: lines 276 to 279 of TestNormalizeCleansEachDetailAsTheSharedFixtureSays,
// 298 to 301 of TestRedactCredentialsReachesAFixedPointWithinItsBound and 348 to 351 of
// TestCleanDetailKeepsWhatCameBeforeTheCutAndIsIdempotent.
func redactionPatterns(t *testing.T) []redactionCase {
	var fixture struct {
		Patterns []redactionCase `json:"patterns"`
	}
	readFixture(t, "capability-redaction.json", &fixture)
	return fixture.Patterns
}

// redactionBranch is one entry of packages/contracts/fixtures/capability-redaction.json's
// branches: upstream text one of a session's checks quotes on a row, the credential in it, and that
// text redacted.
type redactionBranch struct {
	Row        string `json:"row"`
	Upstream   string `json:"upstream"`
	Credential string `json:"credential"`
	Redacted   string `json:"redacted"`
}

// redactionBranches is the shared fixture's branches.
func redactionBranches(t *testing.T) []redactionBranch {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "capability-redaction.json"))
	if err != nil {
		t.Fatalf("read the redaction fixture: %v", err)
	}
	var fixture struct {
		Branches []redactionBranch `json:"branches"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the redaction fixture: %v", err)
	}
	return fixture.Branches
}
