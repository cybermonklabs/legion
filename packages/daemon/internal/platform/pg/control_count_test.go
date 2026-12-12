package pg

import (
	"bytes"
	"os/exec"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

func TestControlNestedAcquireHasOneDefinition(t *testing.T) {
	cmd := exec.Command("git", "grep", "-l", "ErrNestedAcquire"+" = errors.New", "--", "packages")
	cmd.Dir = testcheckout.In(t, "../../../../..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("UNKNOWN: enumerate guard definitions: %v", err)
	}
	files := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	if len(files) != 1 {
		t.Fatalf("found %d guard definitions, want one: %s", len(files), out)
	}
}
