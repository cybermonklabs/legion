//go:build testhooks

package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// TestTheBlockSchemaWhoseClaimServesRequirements runs, beside each other, the tests that read and
// write by one block schema for their whole run: the schema in use with a test type claim whose
// serves attribute points only at requirements (pmdoctest.BlockPointerSchema(nil)). The block
// schema is the process's, so this test installs it once, before any subtest builds a server or
// service, and puts the one in use before back only once every subtest has ended:
// pmdoctest.UseBlockSchema's cleanup is this test's, and a test's cleanups run after its parallel
// subtests. A test that installs another block schema, or this one for part of its run, is not
// one of them.
func TestTheBlockSchemaWhoseClaimServesRequirements(t *testing.T) {
	// Not parallel: it installs pmdoctest.BlockPointerSchema(nil) as pmdoc's block schema for the whole process
	// (pmdoctest.UseBlockSchema) while its subtests run beside each other under it.
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(nil))
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"TestAWriteRefusesABlockPointerToADisallowedType", testAWriteRefusesABlockPointerToADisallowedType},
		{"TestANewDocumentIsRefusedAPointerToItsOwnDisallowedBlock", testANewDocumentIsRefusedAPointerToItsOwnDisallowedBlock},
		{"TestAnUnchangedPointerIsNotRefusedWhenItsTargetIsRetyped", testAnUnchangedPointerIsNotRefusedWhenItsTargetIsRetyped},
		{"TestARebuildFromMarkdownRefusesABlockPointerToADisallowedType", testARebuildFromMarkdownRefusesABlockPointerToADisallowedType},
		{"TestAWriteRefusesABlockPointerOutsideItsIssueOrDocument", testAWriteRefusesABlockPointerOutsideItsIssueOrDocument},
		{"TestABrowserWritePointingAtAMissingBlockIsSavedAndUnresolved", testABrowserWritePointingAtAMissingBlockIsSavedAndUnresolved},
		{"TestALiveRoomWriteRefusesABlockPointerItMayNotHold", testALiveRoomWriteRefusesABlockPointerItMayNotHold},
		{"TestASavedBlockPointerIsALinkNamedByItsAttribute", testASavedBlockPointerIsALinkNamedByItsAttribute},
		{"TestABlockPointerAttributeLinksEachDistinctTargetOnce", testABlockPointerAttributeLinksEachDistinctTargetOnce},
		{"TestABlockPointerIsListedOnlyWhileItsTargetHasAnAllowedType", testABlockPointerIsListedOnlyWhileItsTargetHasAnAllowedType},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			test.run(t)
		})
	}
}
