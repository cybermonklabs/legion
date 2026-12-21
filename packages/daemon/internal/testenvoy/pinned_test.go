package testenvoy_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
)

// A proof must not pass against this checkout's listener just because the same change made it
// accept the head's behavior. Its target is the deployment configuration's pin.
func TestAListenerOfAnotherTreeIsRefusedAsThePinnedOne(t *testing.T) {
	t.Parallel()
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
	err := testenvoy.CheckPinned(binary)
	if err == nil {
		t.Fatalf("this checkout's listener %s was taken for the one built from %s", binary, testenvoy.PinnedRevision)
	}
	if !strings.Contains(err.Error(), testenvoy.PinnedRevision) {
		t.Errorf("the refusal does not name the pinned revision %s: %v", testenvoy.PinnedRevision, err)
	}
}

// A file that carries no Go build information says nothing about the commit it came from, so it
// is refused too rather than read as a binary of unknown origin that may pass.
func TestAFileWithNoBuildInformationIsRefusedAsThePinnedListener(t *testing.T) {
	t.Parallel()
	script := filepath.Join(t.TempDir(), "envoy-listener")
	if err := testexec.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := testenvoy.CheckPinned(script); err == nil {
		t.Fatalf("a shell script was taken for the listener built from %s", testenvoy.PinnedRevision)
	}
}
