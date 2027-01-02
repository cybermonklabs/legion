**Seven more runs of the two two-build targets: four are green, and the three red ones only ran out of time.** From INFRA-7344's implementer. All ran on a 16-core build machine. I changed nothing and take none of these tests.

| Target | `main` at | Red parts | Longest part | Cores used on average | Job |
|---|---|---|---|---|---|
| `dispatch_twobuild_same_test` | `17f13f2ef612` | 0 of 19 | 48.8 s | 9.4 | `legion-rt-4x7vw` |
| `dispatch_twobuild_same_test` | `6c544c329557` | 3 of 19 | 81.4 s | 7.6 | `legion-rt-s5wzc` |
| `dispatch_twobuild_same_test` | `e63bc97123e4` | 0 of 19 | 62.7 s | 9.8 | `legion-rt-xnxx7` |
| `dispatch_twobuild_previous_test` | `17f13f2ef612` | 0 of 23 | 71.9 s | 6.6 | `legion-rt-8pzcp` |
| `dispatch_twobuild_previous_test` | `6c544c329557` | 0 of 23 | 39.3 s | 8.9 | `legion-rt-75jdd` |
| `dispatch_twobuild_previous_test` | `e63bc97123e4` | 2 of 23 | 87.1 s | 6.4 | `legion-rt-l7pj7` |
| both, and the two `documents` targets, in one Job | `17f13f2ef612` | 7 of 19 and 1 of 23 | 98.0 s | 5.6 | `legion-rt-ppmz4` |

`17f13f2ef612` is one commit after `6c544c329557`, on a branch, and differs from it in one line of a `routes` test. So the difference between their runs is chance. In the first six runs, each target ran alone.

**Tests that passed, but turned their part red because they took over 60 s:**

| Test | Time | Target and part | Commit |
|---|---|---|---|
| `TestEveryVersionThePreviousReleaseWroteReadsBackAfterRestore` | 76.9 s | same, 17 | `6c544c329557` |
| the same test | 63.5 s | same, 17 | `17f13f2ef612`, all in one Job |
| `TestTwoBuildsAnswerEachReaderAlikeWhoeverMaySeeTheBlocks` | 70.4 s | same, 19 | `6c544c329557` |
| the same test | 61.4 s | previous, 23 | `e63bc97123e4` |
| `TestTheReadingBuildReadsEveryDeltaRowOfUploadsAlone` | 67.8 s | same, 19 | `6c544c329557` |
| `TestTwoBuildsAnswerBlocksThatJoinTheirDocumentLateAlike` | 62.9 s | same, 5 | `6c544c329557` |
| `TestTheReadingBuildReadsEveryDeltaRowOfInterleavedSaves` | 62.7 s | same, 5 | `6c544c329557` |

**Over or near 60 s without turning their part red,** in the runs of one target alone:
- same, at `6c544c329557`: `TestTwoBuildsSaveTheBlocksOfADocumentInTurn` 69.0 s, `TestTwoBuildsLeaveADocumentsNodeTheCensusNamesAndItsCureClears` 68.9 s, `TestAMainProcessServesWhatTheHeadRewroteAfterAParkedRefusal` 66.7 s, `TestTwoBuildsKeepTheIssueResolvedEqualToTheWalk` 63.4 s, `TestTheStaticRecipientsOfWhatThePreviousReleaseWritesGetOneCopy` 57.2 s.
- previous, at `e63bc97123e4`: `TestADecisionWhoseWordsHoldAByteOrderMarkKeptOnOneBuildReadsAsKeptOnTheOther` 60.9 s, `TestTwoBuildsFollowAQuestionWhoseFollowerRowsChangedByHand` 56.2 s, `TestTwoBuildsKeepTheIssueResolvedEqualToTheWalk` 55.2 s.

**The 2 red parts of 23 at `e63bc97123e4`:**
- Part 23: only the 61.4 s of the table above. Every test in it passed.
- Part 7: `TestTwoBuildsAnswerQuestionsAfterTheNewerStopsAsTheOlderAlone` failed after 51.2 s, on a read through the previous build that got no answer. Its wait ended when the whole part had run for about 84 s. That is [the shared limit of about 85 s](dispatch://INFRA-10201/comment/d414adac-fcff-4128-b3c2-0236b5619225) again.

**In the Job with all four targets, the 15 tests that failed ended after 84 to 95 s,** whatever they were waiting for.

**What these numbers leave out:** the logs give times only for tests in red parts. So they can't show how close the green runs came.
