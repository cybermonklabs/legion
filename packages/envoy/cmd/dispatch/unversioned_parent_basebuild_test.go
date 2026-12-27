//go:build basebuild

package main

import (
	"bytes"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testbaseline"
)

// TestUnversionedParentsAreTheMergeBasesWithoutTheRowsTheReaderMayNotRead is c-unversioned-parent on
// four Dispatch processes for each kind: this build and the build of the merge base that
// BASELINE_SHA names, each on the seed and on the seed without the rows the second reader may not
// read. The merge base states no order between two documents that held one address, so its answers
// take the one apitest.UnversionedParentCase.BaselineParent states, where they name one its lookup
// reaches, and each value it sent is logged. Each answer the first reader gets from this build must
// then be the merge base's on the same data, and each answer the second reader gets from it, on
// either data, the merge base's without those rows.
func TestUnversionedParentsAreTheMergeBasesWithoutTheRowsTheReaderMayNotRead(t *testing.T) {
	older := baseBuild(t)
	t.Logf("HEAD is %s", testbaseline.Git(t, ".", "rev-parse", "HEAD"))
	for _, kind := range apitest.UnversionedParentKinds {
		t.Run(kind, func(t *testing.T) {
			headFull := startReferencesAccessArm(t, "this build on the seed", "")
			headWithout := startReferencesAccessArm(t, "this build without the second reader's rows", "")
			baseFull := startReferencesAccessArm(t, "the merge base on the seed", older)
			baseWithout := startReferencesAccessArm(t, "the merge base without the second reader's rows", older)

			headFullWorld := apitest.SeedUnversionedParents(t, headFull, headFull.pool, kind)
			headWithoutWorld := apitest.SeedUnversionedParentsWithout(t, headWithout, headWithout.pool, headFullWorld)
			baseFullWorld := apitest.SeedUnversionedParents(t, baseFull, baseFull.pool, kind)
			baseWithoutWorld := apitest.SeedUnversionedParentsWithout(t, baseWithout, baseWithout.pool, baseFullWorld)
			apitest.PrepareReferencesAccessScalars(t, headFullWorld.ReferencesAccessWorld, headWithoutWorld.ReferencesAccessWorld,
				baseFullWorld.ReferencesAccessWorld, baseWithoutWorld.ReferencesAccessWorld)

			baseFullReads, baseWithoutReads, headWithoutReads := baseFullWorld.ParentReads(), baseWithoutWorld.ParentReads(), headWithoutWorld.ParentReads()
			for index, read := range headFullWorld.ParentReads() {
				onHeadFull := headFull.parents(t, headFullWorld, read)
				onHeadWithout := headWithout.parents(t, headWithoutWorld, headWithoutReads[index])
				onBaseFull := baseFull.baselineParents(t, baseFullWorld, baseFullReads[index])
				onBaseWithout := baseWithout.baselineParents(t, baseWithoutWorld, baseWithoutReads[index])
				apitest.RequireUnversionedOutcome(t, read, baseFullReads[index].Case, baseWithoutReads[index].Case)

				requireAlike(t, read, headWithout.name, onHeadWithout, baseWithout.name, onBaseWithout)
				if read.Login == apitest.ReferencesAccessFirstReader {
					requireAlike(t, read, headFull.name, onHeadFull, baseFull.name, onBaseFull)
				} else {
					requireAlike(t, read, headFull.name, onHeadFull, headWithout.name, onHeadWithout)
				}
			}
		})
	}
}

func (a *referencesAccessArm) parents(t *testing.T, world *apitest.UnversionedParentWorld, read apitest.UnversionedParentRead) []byte {
	t.Helper()
	answer := a.answer(t, world.ReferencesAccessWorld, read.ReferencesAccessRead)
	world.RequireParents(t, a.name, read, answer.normalized)
	return answer.normalized
}

func (a *referencesAccessArm) baselineParents(t *testing.T, world *apitest.UnversionedParentWorld, read apitest.UnversionedParentRead) []byte {
	t.Helper()
	answer := a.answer(t, world.ReferencesAccessWorld, read.ReferencesAccessRead)
	return world.OrderBaselineParents(t, a.name, read, answer.normalized)
}

func requireAlike(t *testing.T, read apitest.UnversionedParentRead, name string, answer []byte, otherName string, other []byte) {
	t.Helper()
	for _, answered := range [][]byte{answer, other} {
		if !bytes.HasPrefix(answered, []byte("200 ")) || bytes.Contains(answered, []byte("{UNLABELLED")) {
			t.Errorf("%s answers %s", read.Name, answered)
		}
	}
	if !bytes.Equal(answer, other) {
		t.Errorf("%s: %s answers otherwise than %s: %s", read.Name, name, otherName, referencesAccessDifference(answer, other))
	}
}
