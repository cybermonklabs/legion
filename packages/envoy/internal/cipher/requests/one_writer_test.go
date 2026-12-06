package requests

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// envoyRoot is the envoy module's directory, packages/envoy, from this package.
const envoyRoot = "../../.."

// recordTableWrite is an INSERT, UPDATE or DELETE of one of the three tables of the credential
// requests' records, in any letter case and across lines: credential_requests,
// credential_request_events and credential_request_dismissals.
var recordTableWrite = regexp.MustCompile(`(?is)\b(insert\s+into|update|delete\s+from)\s+(credential_requests|credential_request_events|credential_request_dismissals)\b`)

// recordTableWriters are the places, relative to envoyRoot and with forward slashes, that may hold
// such a write: this package, the one writer (its doc comment); and two test supports, the broker
// store's storetest, which forges the records a test of the chain check tampers with, and
// scripts/judge-check.sh, which forges a judge's approval of a record straight into its stack's
// database (forge_judged_approval).
var recordTableWriters = []string{"internal/cipher/requests/", "internal/cipher/store/storetest/", "scripts/judge-check.sh"}

// TestOnlyTheRequestsPackageWritesTheRecordTables holds R7: every non-test .go file and every .sh
// file of packages/envoy that writes credential_requests, credential_request_events or
// credential_request_dismissals is in this package or one of the two test supports, and the test
// fails naming each other file that does. The migrations are .sql files, which it does not read.
// It also requires the scan to find this package's own writes, so a pattern that matches nothing
// fails rather than passing for want of a match.
func TestOnlyTheRequestsPackageWritesTheRecordTables(t *testing.T) {
	t.Parallel()
	var writers []string
	err := filepath.WalkDir(envoyRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() || !(strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, ".sh")) {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// Only a file that names one of the tables is matched against the pattern, the slow half
		// of the scan.
		if bytes.Contains(bytes.ToLower(source), []byte("credential_request")) && recordTableWrite.Match(source) {
			rel, err := filepath.Rel(envoyRoot, path)
			if err != nil {
				return err
			}
			writers = append(writers, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", envoyRoot, err)
	}
	if !slices.Contains(writers, "internal/cipher/requests/machine_state.go") {
		t.Fatalf("the scan found no write in internal/cipher/requests/machine_state.go, which creates every agent_secret record; it found %v", writers)
	}
	var outside []string
	for _, file := range writers {
		if !slices.ContainsFunc(recordTableWriters, func(allowed string) bool {
			return file == allowed || strings.HasSuffix(allowed, "/") && strings.HasPrefix(file, allowed)
		}) {
			outside = append(outside, file)
		}
	}
	if len(outside) > 0 {
		t.Errorf("these files write credential_requests, credential_request_events or credential_request_dismissals outside internal/cipher/requests, the one writer, and its two test supports (internal/cipher/store/storetest, scripts/judge-check.sh): %s", strings.Join(outside, ", "))
	}
}
