package app

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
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
	want := fmt.Sprintf("%d %d\n", api.DaemonAPIFloor(), api.DaemonAPIVersion())
	if code != 0 || out.String() != want {
		t.Fatalf("contract range = %d, stdout %q, stderr %q, want stdout %q", code, &out, &stderr, want)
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
