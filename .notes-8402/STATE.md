# State on 2 January, 13:53 UTC

- #22439 stands at 87a308601ff15057f14d4f977f5f77e44d7541cb; its `ci` is green there, and c-engine-image is recorded there.
- One more commit for it: af64fe777c0d04a88e7123d308715474495bcb81 (only `large_test.go`; the test of large calls waits until they hold every place). It is the parent of `infra-8402/engine-trial-full` (57b2ae17c604aeb7f1b4ca1017202d10f8169323) and `infra-8402/engine-kill` (fcece6d2d7e540ae3230d51772ffc82748cdcc7a).
  Push it to `legion/INFRA-8402.engine` if run 53303560019 shows that the repaired test never misses the fault, and the image and Bazel jobs of run 53303562979 are green.
  Then: record c-engine-image at the new head (`record.sh`, `observed.txt`, `control.txt`: change run, trial commit and head), write the body (`pr/body-full.md`: open places @DTEST@, @HEAD@, @RUN@), wait for `ci`, `handoff_complete`.
- dispatch_test at 87a308601f runs on the build cluster; `dtest.out` names its Job.
- #23615 (lines) is open at e641abc191583a0608daa21711de362225a87e54, `ci` green; the architect assigns the review.
- C3D run of 24 paragraphs: `c3dbatch.sh` with the commit in `batch.id`; the script's fault is repaired; not measured yet.
- Large documents (2.2 and 4.3 MiB) for the architect: branch `infra-8402/engine-measure`.

## Added at 13:57 UTC

- Run 53303562979 (trial at af64fe777c): both image jobs and both Bazel jobs are green. "The guards and the server's tests" still runs; in the trial before, four of its targets ran past 60 s on the small machine, and `ci` of the pull request passed them.
- Run 53303560019 (the control many times): jobs 165074596110 (old test), 165074596065, 165074595852, 165074596079 (repaired). Each prints `ROUND n exit`. A repaired job must show exit 0 four times and `THREE TESTS exit 0`.
- The commit af64fe777c is on GitHub, so the pull request can be moved without a clone: `legion gh api -X PATCH repos/cybermonklabs/legion/git/refs/heads/legion/INFRA-8402.engine -f sha=<commit> -F force=false`. The task's working copy must then stand on it before `handoff_complete`.
- dispatch_test at 87a308601f: Job `legion-rt-4xggh` (namespace builds, worker theorem-us-central1), run `20270102T131400Z-87a308601ff1-fd16`; its record: gs://theorem-build-io/out/legion/20270102T131400Z-87a308601ff1-fd16/run-record.json. Delete the Job if it is left over.
- Large documents, 12 shapes from 4.3 MiB down, with the repair (`any`) and without (`before`): commit 2074194cb77f1409f7c36e5f9cb028b52da76195 on `infra-8402/engine-measure`, workflow "Engine measure", jobs "large documents 0" to "5", lines `TIME fits|OVER`. Limits tried: 128, 256, 512 MiB, 66 s. Answer to the architect's message 17feb858dcf165a862d9a4acae49e624.
- One paragraph, 512 KiB to 1.5 MiB in steps of 128 KiB, five shapes, read, upload and write, least memory that each needs: commit d51643f3ed2fd179189f1789e21de71115055317 on `infra-8402/engine-shapes`, workflow "Engine shapes", jobs "one paragraph, any" (with #23615) and "before" (without). Its last lines show a 1 MiB paragraph that passes the memory limit beside small calls. Answer to the architect's message 66d890faf78f52b360bddd313a0f69ce.
- FIRST to read and send: single blocks (tables first), 12 shapes, one job each, with both repairs: commit 507918e94b1e3d148048082a90114bea116887d1 on `infra-8402/engine-blocks`, workflow "Engine blocks", jobs "one block, shape 0" to "11", lines `TIME`. Answer to the architect's message def36a6231e2770ca53154dd18f2da30: fits at 128 MiB or not, least memory, processor time.
- The red job "Larger package tests / ci" on #23404 (job 165032292457): `approval.e2e.ts:706` (caret in a numbered list) and `agent-list-refilling.e2e.ts:397`. Still to do: see whether both also fail without the change.
- Ids of runs: `legion gh api "repos/cybermonklabs/legion/actions/runs?head_sha=<commit>"`.

## Added at 14:09 UTC

- #22439 stands at af64fe777c0d04a88e7123d308715474495bcb81. The repaired test missed the fault in 0 of 1,800 runs, the old one in 78 of 600 (run 53303560019; its last extra step was cut off).
- Next for #22439: the failed targets of dispatch_test (Job legion-rt-4xggh; so far dispatch_full_margin_memory_headings_test, dispatch_twobuild_previous_test shard 16, and the tests TestADirectPostDrainedByBothBuildsKeepsItsReferences, TestAPersonalTokenHoldingP0KeepsItsRoutesOnBothBuilds, TestASaveAfterEdits91To100OfALargeDocumentStoresNoSecondBody, TestBackslashHardBreaksAndFootnoteReferencesWithAFullMarginStayWithinTheMemoryBound), each against main; c-engine-image at the new head from run 53303562979 (trial 57b2ae17c6, parent is the head); the body; `ci`; handoff.
- Look whether legion/INFRA-10564 (now db029606832fc68119916024fa494a289c98a0cc) must be merged into #22439 first.
- Large documents (53306567170) and single blocks (53307441633): read and sent. One paragraph (d51643f3ed): still to read; it also shows a call past the memory limit beside small calls.
