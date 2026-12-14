# H9: targeted exact-Go-byte decode recording

Effective input tree: `f33fb75ca8fa347987befe13a466c7394148d9d9` plus overlay `d580e8d22065b3dd19c3e9bc488d39f5faae63e17314406540155bad140681bd`.
This is not a run of the unmodified commit.
The archive pins in `manifest.json` identify the overlay's complete generated patch, logs and generator/input hashes.

The existing `gen/engine-answers.sh --run` workflow reached unchanged outputs after round 2 and exited 0 for `TestUpdateFromEmptyEqualsAuthoredByBrowser`, `TestAListAfterIndentedCodeIsWrittenAndReadBackAsItsTree` and `TestBothWritersKeepTheEditorsTreeForBothReaders`.
It extended the fixture from 245 to 253 answers, adding eight decode answers without replacing or removing an old answer.
Seven decode the corrected documents' exact Go-authored Yjs bytes; the eighth supplies the predecessor's missing `callout` answer.
The manifest maps each update's raw-byte SHA-256 to its decoded fixture tree; this mapping uses only the browser defaults declared in `update_test.go:asTheLiveDocumentHoldsIt` and ignores block identity, as the actual passing test does.

The subsequent targeted correction tests, including ask extraction, corrected placements, write/read-back, display and version goldens, exited 0.
The live fixture comparison also exited 0.
The attempted 14-row capture selection exited 1 because the parent harness requires all 19 in-memory rows even when a Go subtest filter skips them.
That is not a capture pass; the next job uses the unfiltered harness and reports the corrected rows and predecessor failures separately.
