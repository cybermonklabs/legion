package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// TestACheckoutOfASHA256RepositoryWritesItsResults: in a checkout of a SHA-256 repository, whose
// commit git rev-parse HEAD names in 64 hex digits, each test that ran writes its result at that
// commit, as in a SHA-1 repository's. It fails at main, which refuses the commit and writes
// nothing.
func TestACheckoutOfASHA256RepositoryWritesItsResults(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-report")
	p := newProbe(t)
	dir, commit := checkoutOf(t, probeSpec, "--object-format=sha256")
	if len(commit) != 64 {
		t.Fatalf("the SHA-256 checkout's commit is %q, want 64 hex digits", commit)
	}
	stub := newStub(t)
	got := runReporter(t, binary, dir, stub.env("store"), p.args(stub.path)...)
	if got.code != 0 {
		t.Fatalf("exit %d, want 0; stderr:\n%s", got.code, got.stderr)
	}
	expectLines(t, got.stdout, p.stored())
	expectCalls(t, stub, p.wantCalls(t, commit))
}
