package app

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func TestTheReleasedDaemonNamesItsReleaseBeforeItsRevision(t *testing.T) {
	// Not parallel: linker variables are package-wide.
	oldRelease, oldRevision := release, revision
	t.Cleanup(func() { release, revision = oldRelease, oldRevision })
	release, revision = "v9.8.7", "abc123"
	if got := dispatchRelease(); got != "v9.8.7" {
		t.Fatalf("Dispatch release = %q, want v9.8.7", got)
	}
	var out, stderr bytes.Buffer
	if code := Main([]string{"version"}, strings.NewReader(""), &out, &stderr); code != 0 || !strings.Contains(out.String(), "v9.8.7") || !strings.Contains(out.String(), "abc123") {
		t.Fatalf("version = %d, stdout %q, stderr %q", code, out.String(), stderr.String())
	}
	release = ""
	if got := dispatchRelease(); got != "abc123" {
		t.Fatalf("unstamped release = %q, want abc123", got)
	}
}

func TestDaemonVersionReportsItsSupportedContractRange(t *testing.T) {
	t.Parallel()
	var out, stderr bytes.Buffer
	code := Main([]string{"version", "--contract-range"}, strings.NewReader(""), &out, &stderr)
	fields := strings.Fields(out.String())
	if code != 0 || len(fields) != 2 || strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("contract range = %d, stdout %q, stderr %q", code, &out, &stderr)
	}
	floor, floorErr := strconv.Atoi(fields[0])
	version, versionErr := strconv.Atoi(fields[1])
	if floorErr != nil || versionErr != nil || floor <= 0 || version < floor {
		t.Fatalf("contract range %q does not contain two ordered positive integers", &out)
	}
	out.Reset()
	stderr.Reset()
	if code := Main([]string{"version", "--contracts"}, strings.NewReader(""), &out, &stderr); code != 0 {
		t.Fatalf("contracts = %d, stderr %q", code, &stderr)
	}
	header, _, _ := strings.Cut(out.String(), "\n")
	if want := fmt.Sprintf("contract %d", version); header != want {
		t.Fatalf("contracts header %q does not report version %d", header, version)
	}
}

func TestAdminCommandsAreRegistered(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"controller", "start", "--help"},
		{"probe-boot", "--help"},
		{"merge-history-report", "--help"},
	} {
		var out, stderr bytes.Buffer
		if code := Main(args, strings.NewReader(""), &out, &stderr); code != 0 || !strings.Contains(out.String(), "--config") {
			t.Errorf("%v: code %d, stdout %q, stderr %q; want command help with --config", args, code, out.String(), stderr.String())
		}
	}
}
