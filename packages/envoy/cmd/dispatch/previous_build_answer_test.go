//go:build basebuild

// The basebuild tag, and how a test of it is run: store_census_test.go. This file holds the
// readers of the base release the Verification document's preamble builds once per head
// (baseRelease), which TestNoReadReachesTheDecisionsDocument (document_gone_test.go) reads, run as
//
//	go test -tags basebuild -timeout 30m ./cmd/dispatch -run '^TestNoReadReachesTheDecisionsDocument$' -count=1 -v

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/testbaseline"
)

// baseRelease is the envoy-dispatch binary of the base release at $TMPDIR/base-dispatch, which
// the Verification document's preamble builds once for each head from BASELINE_SHA, stamped with
// that commit, and which //packages/envoy/cmd/dispatch:dispatch_basebuild_test prepares, stamped the
// same way, from the commit it pins for TestNoReadReachesTheDecisionsDocument (BASE_COMMIT of
// packages/envoy/scripts/dispatch-build-pins.txt).
// It builds nothing: a test of this tag compares this head with that one build, and a binary this
// helper built would be another. It fails the test where the binary is not there, never skips it,
// since a skipped comparison with the previous release reads as one that held.
func baseRelease(t *testing.T) string {
	t.Helper()
	binary, err := releaseBinary("base release", "base-dispatch", testbaseline.Variable)
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

// releaseBinary is the envoy-dispatch binary at $TMPDIR/file, which what calls, or why it cannot
// be run: TMPDIR is unset, the file cannot be read, or it is no executable file. The Verification
// document's preamble builds it from the commit the environment variable variable names, and
// dispatch_basebuild_test prepares the base release for the one test of this tag CI runs
// (baseRelease). It builds nothing, for the reason baseRelease gives. baseRelease fails the test
// with that reason, and the named builds (named_builds_test.go) fail it as a run that could not
// run.
func releaseBinary(what, file, variable string) (string, error) {
	dir := os.Getenv("TMPDIR")
	if dir == "" {
		return "", fmt.Errorf("TMPDIR is unset, so the %s at $TMPDIR/%s cannot be found; build it as the Verification document's preamble does", what, file)
	}
	binary := filepath.Join(dir, file)
	info, err := os.Stat(binary)
	if err != nil {
		return "", fmt.Errorf("the %s %s cannot be read: %v; build it from %s as the Verification document's preamble does", what, binary, err, variable)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("the %s %s is no executable file", what, binary)
	}
	return binary, nil
}

// previousBuildSigningKey is the one DISPATCH_SIGNING_KEY both builds carry: a process whose key
// a live peer does not share refuses to start (processes.Register).
const previousBuildSigningKey = "previous-build-answer-signing-key"

// headBuildStamp is the commit this head is stamped with for the test, which no base release
// carries, so the two processes serve two builds as a roll has them (processes.Process.Commit).
const headBuildStamp = "1150115011501150115011501150115011501150"
