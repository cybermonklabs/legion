| Case | Run | Test, file:line | Note |
| --- | --- | --- | --- |
| K14 | first: lost, the other session releases, the connection breaks 20 minutes later | TestCase_K14/on_a_new_connection cases_claims_test.go:1126 (row :1132); script lease_cases_test.go:53 in TestLeaseCases :197 |  |
| K14 | second: the rights change | TestCase_K14/under_new_rights cases_claims_test.go:1126 (row :1133); script lease_cases_test.go:54 |  |
| K14 | third: a claim from before the loss arrives late | TestCase_K14_AClaimFromBeforeTheLossIsLate cases_claims_test.go:1168; script lease_cases_test.go:55 |  |
| K14 | fourth: a claim beside a hold, a later `read` confirms it, then another session takes the role | TestLeaseRunK14FourthTheRepeatOfAClaimForAHoldIsRefused lease_runs_test.go:147 | lease alone, no session around it. The name speaks of a refusal, but it plays the confirming `read` |
| K14 | fourth, second play: the `read` went out before the word, the repeat is refused | TestLeaseRunK14FourthTheReadWentOutBeforeTheWord lease_runs_test.go:288 | lease alone, no session around it. The `read` after the refusal gets no answer if it goes |
| K14 | fifth: by force, `held` by the `read`, the library's soft claim is lost, `lost` comes before its next try | TestLeaseK14FifthTheSoftClaimBehindAForceDoesNotGoAgainAfterLost lease_wishes_test.go:36 | lease alone, no session around it |
| K14 | sixth: `superseded` beside the host's open claim, `lost` without a name, then the refusal in B's name | TestLeaseRunK14SixthTheRefusalAfterALossWithoutAName lease_runs_test.go:163 | lease alone, no session around it |
| K20 | first: by force without the rights, an hour later they reach the role, another session holds it | TestCase_K20 cases_claims_test.go:3461 (the two rows with taken true, :3463); script lease_cases_test.go:70 |  |
| K20 | second: nobody holds it | TestCase_K20 cases_claims_test.go:3461 (the two rows with taken false, :3463); script lease_cases_test.go:71 |  |
| K20 | third: the claim by force has no answer, goes again under rights that do not see the role, a page says `not_allowed` | TestCase_K20_AClaimByForceGoesAgainUnderOtherRights cases_claims_test.go:3659; script lease_cases_test.go:72 |  |
| K20 | fourth: `lost` for the old epoch, then `not_allowed`, an hour later the rights are back | TestLeaseK20TheRightsComeBackAfterALossWithoutAName lease_review_test.go:36 | lease alone, no session around it |
| K20 | fifth: `lost` with B, then the rights shrink and come back | TestLeaseRunK20FifthALossThatEndedTheWishStays lease_review_test.go:489 | lease alone, no session around it |
| K20 | sixth: the release is answered `superseded`, the `read` after it is slow, the rights come back | TestLeaseK20SixthTheClaimWaitsForTheLookBehindASupersededFiveSecondsAtMost lease_wishes_test.go:47 | lease alone, no session around it |
| K20 | seventh: B is known, `not_allowed`, the rights come back, the library's claim is told to wait 30 minutes | TestLeaseY1TheHostHearsWhoHasTheRoleWhileItsClaimWaits lease_form_test.go:192 | lease alone, no session around it |
| K20 | eighth: a slow `held` 1 after "nobody, epoch 2" | TestLeaseK20EighthAndNinthAnOvertakenAnswerBehindTheNewRightsBringsOneMoreClaim lease_wishes_test.go:58, map entry "eighth" | lease alone, no session around it |
| K20 | ninth: the slow answer is a refusal in B's name | the same test, map entry "ninth" (lease_wishes_test.go:59) | lease alone, no session around it |
| R10 | first: a body that does not parse, and a message behind it | TestCase_R10 cases_reading_test.go:475 |  |
| R10 | second: the program ends before the host has saved the word | TestCase_R10_TheProgramEnds cases_reading_test.go:523 (rows :529 by a crash, :530 in order) |  |
| R10 | from "what must hold": it ends after the save and before the refusal has its answer | TestCase_R10_TheProgramEnds cases_reading_test.go:523 (row :531) |  |
| R10 | from "what must hold": the host cannot save the word | TestCase_R10_TheHostCannotSaveTheWord cases_reading_test.go:575 |  |
| R21 | first: a mode that the host does not take, one that cannot be read, none, and an ordinary one after each | TestCase_R21 cases_reading_test.go:2881 (rows :2888-2890) | the host shows `steer` and the message asks for `btw`; each message has a run of its own |
| R21 | second: the host takes the mode no more after a "not now" | TestCase_R21_TheHostTakesTheModeNoMore cases_reading_test.go:2924 |  |
| R21 | third: finished, the receipt has not gone, the next program's host takes no `steer` | TestCase_R21_AMessageThatMayHaveBeenHandled cases_reading_test.go:2970 (row "the host has its record") |  |
| G2 | first: a newer `gap_at` while the older one is put off | TestCase_G2 cases_reading_test.go:1376; TestCase_G1_EachOfTwoGapsIsSaved/a_push cases_reading_test.go:1884 | in TestCase_G2 the page with the newer one is already out when the older one is put off |
| G2 | second: the hold ends first, the same session wins a new one | TestCase_G2_EachOwedGapComesUntilItIsSaved cases_reading_test.go:2756 (released, leases lost); TestCase_G2_AGapOutlivesTheHold cases_reading_test.go:2572 |  |
| G2 | third: a lost connection | TestCase_G1_EachOfTwoGapsIsSaved/on_a_new_connection cases_reading_test.go:1884 |  |
| G2 | fourth: a change of rights | TestCase_G1_EachOfTwoGapsIsSaved/under_rights_that_are_new cases_reading_test.go:1884 |  |
| G2 | fifth: the role stays with another session for a while | TestCase_G2_EachOwedGapComesUntilItIsSaved cases_reading_test.go:2756 (another session in between, one minute); TestCase_G2_AGapOutlivesTheHold cases_reading_test.go:2572 | no gap comes meanwhile: :2635 |
| G2 | sixth: a crash between the two gaps | TestCase_G2_TheNextSessionGivesTheLastGap/the_program_has_crashed cases_reading_test.go:1934 |  |
| P4 | first: 60 seconds, the connection breaks (or the rights change) after 10 | TestCase_P4 cases_pushes_test.go:256 | each of the six role calls |
| P4 | one day and 30 days, with a random part: read of the mail | TestCase_P4_AWaitOfMoreThanADay cases_pushes_test.go:1727 | stays, reconnect and new rights |
| P4 | one day and 30 days, with a random part: claim | TestLeaseP4ANamedWaitIsNeverShortened lease_test.go:220; TestLeaseP4ANamedDayIsADayWithEachRandomPart lease_review_test.go:133 | lease alone, no session around it; reconnect and new rights in one run |
| P4 | one day and 30 days: read of the holder, release, receipt, refusal | NONE | the first two share the code of the claim, the last two that of the read of the mail |
| P8 | first: no heartbeat is answered for an hour, one more role is claimed | TestCase_P8 cases_pushes_test.go:596 |  |
| P8 | second: and the connection breaks each minute for 20 minutes | TestCase_P8_TheConnectionBreaksEachMinute cases_pushes_test.go:1771 |  |
| P8 | third: the host has heard the word, and on the new connection each heartbeat is answered | TestCase_P8_TheConnectionBreaksEachMinute cases_pushes_test.go:1771 (its end, :1819-1822) |  |
| P15 | the title is too long | TestCase_P15 cases_pushes_test.go:1442 (rows :1461-1463) |  |
| P15 | the title has a line break, a colour code, half a character | TestCase_P15 cases_pushes_test.go:1442 (rows :1464, :1465, :1466) |  |
| P15 | the tmux place has a window name that is too long | TestCase_P15 cases_pushes_test.go:1442 (row :1473) |  |
| P15 | each of these comes while the session works | TestCase_P15 cases_pushes_test.go:1442 (each row with "later true", :1478) |  |
| P15 | the directory is oversized, has a control character, a broken character | TestCase_P15 cases_pushes_test.go:1442 (rows :1467, :1468, :1469) |  |
| P15 | the session's id does not fit | TestCase_P15_AnIDIsNeverChanged cases_pushes_test.go:1525 (row :1531) |  |
| P15 | its process does not fit | TestCase_P15_AnIDIsNeverChanged cases_pushes_test.go:1525 (rows :1532, :1533); TestStartRefusesAProcessIDThatNoPresenceTakes cases_pushes_test.go:1552 |  |
