//go:build narrowtag

package narrow

import "testing"

// A tagged run's runfiles hold the package's test files, which tagged-tests reads to name the
// tag's tests, and no BUILD file nor document.
func TestTaggedHoldsNoBuildFileNorDocument(t *testing.T) {
	TestHoldsItsTestFiles(t)
	TestHoldsNoBuildFileNorDocument(t)
}
