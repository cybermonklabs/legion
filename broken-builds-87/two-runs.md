# Runs of K22 and K3, and the Go test that plays each

Files are in packages/envoy/nativeclient/. "Script" is one row of a table, played as a subtest of the test named beside it.

## K22

| Run | What happens | Go test | Remarks |
| --- | --- | --- | --- |
| first | the claim is stored, answered `unavailable` for 30 minutes, and a heartbeat comes | TestCase_K22, cases_claims_test.go:4330 (softly and by force); script "K22 the claim was stored", lease_cases_test.go:86 (TestLeaseCases) | |
| second | the host asks who has the role in that time | TestCase_K22_TheHostAsksWhoHasTheRole, cases_claims_test.go:4847 | the library has no question of its own: the host asks by a claim by force, whose `read` goes first |
| third | the role is released, the look waits for its next try, the host claims again | TestCase_K22_TheHostClaimsWhileTheLookWaitsForItsNextTry, cases_claims_test.go:4880 | |
| third, the look is still open | the claim goes at the answer, or after 5 seconds | TestLeaseRunK22ThirdTheClaimWaitsForAnOpenLookFiveSecondsAtMost, lease_review_test.go:505 (both); TestCase_K22, cases_claims_test.go:4360 (5 seconds); script "K22c", lease_cases_test.go:87 | |
| fourth | one message is open at the host, the host lets the role go and asks who holds it | NONE | nearest: TestCase_E3_TheHostWantsTheRoleBeforeTheReleaseGoes, "by force true", cases_ending_test.go:1257: the message is handled, and its receipt has no answer |
| fifth | `superseded`, the `read` is told to wait 60 seconds, the host claims softly, or by force | TestLeaseK22FifthASoftClaimGoesBesideALookThatHasToWait, lease_wishes_test.go:206 | TestLeaseOnlyASoftClaimGoesBesideAReadThatHasToWait, lease_runs_test.go:192, plays it too |
| sixth | a soft claim waits, the `read` names B, who is live | TestLeaseK22SixthAReadEndsAWishWhoseClaimHasToWait, lease_form_test.go:116, row 125 | with two tries out: TestLeaseK22SixthALaterTryWithoutAnAnswerKeepsNoWishOpen, lease_wishes_test.go:475 |
| sixth, B has gone | | the same test, row 131 | it sees that the claim goes, not that it wins |
| sixth, B has handed it back | | the same test, row 132 | the same |
| sixth, `/clear`, the last session in B's place | | the same test, row 133 | the same |
| sixth, another process of this session | | the same test, row 126 | |
| sixth, by force, B with the same epoch | | the same test, row 127 | it sees that the claim goes, not that it wins |
| sixth, by force, a higher epoch, C | | TestLeaseK4SeventhAnotherSessionHasANewerEpochWhileTheForceWaits, lease_wishes_test.go:25; script "V9", lease_scripts_test.go:700 (TestLeaseKnownOrders) | |
| sixth, by force, a higher epoch, B itself | | TestLeaseK22SixthAReadEndsAWishWhoseClaimHasToWait, lease_form_test.go:116, row 128 | rows 134 to 136 are the three holders that do not keep the role |
| sixth, by force, "nobody" with a higher epoch | | the same test, row 130 | it sees that the claim goes, not that it wins |
| seventh | a hold, new rights, the soft claim waits, another session takes the role | TestLeaseK22SeventhTheLooksGoOnWhileTheClaimBehindNewRightsWaits, lease_form_test.go:415 | |
| eighth | handed back, claimed softly, told to wait, the `read` shows the own lease as handed back | TestLeaseK22EighthALeaseThatWasHandedBackEndsNoWish, lease_form_test.go:425 | |
| ninth | by force with B's epoch, refused in C's name, C is no longer live | script "K22 ninth", lease_wishes_test.go:555 (TestLeaseAHolderWhoIsAway) | |
| tenth | a hold, a new claim waits, the `read` names B, who is no longer live | script "K22 tenth", lease_wishes_test.go:556 (TestLeaseAHolderWhoIsAway); TestLeaseTheHostHearsOfAnAwayHolderForTheHoldThatItHad, lease_wishes_test.go:299 | |
| eleventh | the hand-back has no answer, a page is answered `superseded` | TestLeaseK22EleventhTheLookGoesBesideAHandBackWithoutAnAnswer, lease_wishes_test.go:872 | |

## K3

| Run | What happens | Go test | Remarks |
| --- | --- | --- | --- |
| first | the leases were lost, the heartbeat's `read` says `no_lease` | TestCase_K3, cases_claims_test.go:245; script "K3 the leases were lost", lease_cases_test.go:10 (TestLeaseCases) | |
| second | a new connection, the answer to the own claim is lost, a page says `superseded` | TestCase_K3_TheAnswerToItsOwnClaimIsLost, cases_claims_test.go:4044, row "once"; script "K3b", lease_cases_test.go:11 | with 1 ms, 1 s and 3 s, and a `read` of 1 ms and 4 s |
| third | then the claim for the new epoch is lost, or its answer, once or twice | the same test, the four other rows, 4049 to 4052; script "K3c", lease_cases_test.go:12 | |
| fourth | the own claim is slow, a `read` says `no_lease`, another session takes the role, the claim is refused | script "D7 a hold after an overtaken refusal", lease_scripts_test.go:685 (TestLeaseKnownOrders) | script "V6", line 697, has the name of this run, but its refusal comes before any `read` goes |
| fifth | a `read` says `no_lease`, the claim is answered `held` with the old epoch | script "V7 the leases come back from a restore", lease_scripts_test.go:698 (TestLeaseKnownOrders) | V7 wants at most one release and does not look for the new epoch, so it cannot see K3-v87-3; TestLeaseRunK3Twelfth..., lease_runs_test.go:52, begins the same way and asks for the release |
| sixth | B had a higher epoch, the host leaves the role alone, only a `read` names the old lease | script "V14", lease_scripts_test.go:705 (TestLeaseKnownOrders) | |
| seventh | the host then claims by force | script "V15", lease_scripts_test.go:706 (TestLeaseKnownOrders); TestLeaseK3TheDoneOfAnEpochThatWasOverIsNoNews, lease_test.go:1696 | |
| eighth | 1001 is released, D has 1002, the host claims by force, each `read` says "nobody, epoch 1001" | script "L1", lease_cases_test.go:143 (TestLeaseALowerEpoch) | the old lease is back 5 seconds before the claim by force, not after it; what the library hears after the word is the same |
| ninth | a hold with 1002, no mail, a `read` names this session with 1001 | script "L13", lease_cases_test.go:155 (TestLeaseALowerEpoch) | |
| tenth | 1010 is known, `held` 1002, then `held` 1011 | TestLeaseRunK3TenthAHeldBelowTheHighestEpoch, lease_runs_test.go:38 | with 10, 2 and 11 |
| eleventh, "nobody, epoch 1" | | script "R1", lease_cases_test.go:188 (TestLeaseAReleasedEpoch) | |
| eleventh, "nobody, epoch 2" | | script "R4", lease_cases_test.go:191 (TestLeaseAReleasedEpoch) | |
| twelfth | as the fifth, the release is told to wait 30 minutes and is carried out all the same | TestLeaseRunK3TwelfthTheReleaseHasToWaitAndIsCarriedOut, lease_runs_test.go:52, `isTaken` false | |
| twelfth, B takes the role after that | | the same test, `isTaken` true | |
| twelfth, by force more than 12 minutes after the last claim | | TestLeaseRule10AHeartbeatLooksWhileTheReleaseOfAnOldEpochWaits, lease_review_test.go:82 | the list asks this only of a library that leaves the claim out while the release waits; Go's soft claims go on |
