# Runs of K13, and the Go test that plays each

Files are in packages/envoy/nativeclient/. "Script" is one row of a table, played as a subtest of the test named beside it. The lines are those of tree/. In tree20/ only lease_wishes_test.go has moved: each line below is two further down there. I read the tests and the code; I ran nothing.

| Run | What happens | Go test | Remarks |
| --- | --- | --- | --- |
| first | a `read` is open, and the host claims by force | script "K13 the host claims by force", lease_cases_test.go:39 (TestLeaseCases); TestCase_K13, cases_claims_test.go:1850, with three occasions for the `read` | |
| second | a slow `read`, a refusal in C's name, then B with the old epoch | script "K13b", lease_cases_test.go:40 (TestLeaseCases) | |
| third | the first try is refused slowly, the repeat wins | script "K13c", lease_cases_test.go:41 (TestLeaseCases) | script "T2", lease_scripts_test.go:717, plays it with an epoch that the library doesn't know |
| fourth | the first try wins late, then the refusal of the repeat comes | script "K13d", lease_cases_test.go:42 (TestLeaseCases) | |
| fifth | a slow `held`, then the refusal of the repeat | script "K13e", lease_cases_test.go:43 (TestLeaseCases); script "B2", lease_scripts_test.go:671 (TestLeaseKnownOrders) | |
| sixth | the `read` after a loss names the next holder with a higher epoch, before its next try went out | NONE as written | nearest: script "A2", lease_scripts_test.go:669 (TestLeaseKnownOrders). There the next try has gone out and been answered before the first one's answer comes |
| seventh, the refusal first | then `held` | script "T4", lease_scripts_test.go:719 (TestLeaseKnownOrders) | its title says the opposite order, but the refusal comes at 17.05 and `held` at 17.5 |
| seventh, `held` first | then the refusal | script "K13g", lease_cases_test.go:44 (TestLeaseCases) | |
| eighth | a refusal in C's name, then a slow `read` names D with a higher epoch | script "K13h", lease_cases_test.go:45 (TestLeaseCases) | |
| ninth | a slow `held` behind a session that a `read` has named | script "K13i", lease_cases_test.go:46 (TestLeaseCases); TestLeaseAHolderThatIsAwayEndsNoWishBehindAnOvertakenAnswer, row "it is live", lease_wishes_test.go:278 | |
| tenth | that session has let the role go before the `read` | script "K13j", lease_cases_test.go:47 (TestLeaseCases) | |
| eleventh | a `read` names B once more while the claim is on its way, then the refusal in C's name | script "X1", lease_scripts_test.go:696 (TestLeaseKnownOrders) | script "V11", :702, has the title of this run but doesn't play it: the claim of 88 keeps the place until 93, so no `read` goes before the refusal of 92.05 |
| twelfth | the ninth with another process of this session | script "K13l", lease_cases_test.go:48 (TestLeaseCases) | |
| thirteenth | `superseded` has ended the epoch of the slow `held`, and the `read` has no answer | script "V13", lease_scripts_test.go:704 (TestLeaseKnownOrders); script "K13r", lease_cases_test.go:51 (TestLeaseCases), with a `held` that comes after the host has heard `lost` | TestLeaseK13Thirteenth..., lease_wishes_test.go:802, plays it up to `lost` and doesn't look for a claim |
| fourteenth | a slow refusal in B's name behind a `read` that says "nobody" with B's epoch | TestLeaseK13ARefusalBehindAReadThatFoundNobodyIsNoLoss, lease_test.go:113 | it sets what is known by hand and stops at the soft claim, so it doesn't see that the host holds the role in the end. TestLeaseK13TheRefusalBesideARelease, lease_test.go:1303, first round, plays it to the end with one slow `read` more |
| fifteenth, the refusal first | the seventh without a name | script "K13o", lease_cases_test.go:49 (TestLeaseCases); script "V18", lease_scripts_test.go:709 (TestLeaseKnownOrders) | in both the `read` has no answer, so `lost` comes after 5 seconds and not with an answer |
| fifteenth, `held` first | then the refusal without a name | NONE | nearest: script "K13g", with a name |
| sixteenth, the older `read` | B holds 1, then "nobody, epoch 1" to an older question | TestLeaseRunK13SixteenthAnOlderReadSaysNobody, lease_runs_test.go:107 | it asks that the older answer counts at once; the list also allows a library that leaves it out |
| sixteenth, the next heartbeat's `read` says that too | | NONE | Go's library has taken the older answer in by then |
| seventeenth | a refusal in C's name, then a `read` from before it says that B holds 1 | TestLeaseRunK13SeventeenthAReadWithALowerEpochBehindARefusal, lease_runs_test.go:119 | |
| eighteenth | an older `read` says `no_lease` behind a `superseded` | TestLeaseRunK13EighteenthAnOlderNoLeaseBehindASuperseded, lease_runs_test.go:135 | |
| nineteenth, the claim went before the second `read` | | TestLeaseK13TheRefusalBesideARelease, lease_test.go:1303, first round | |
| nineteenth, the claim went after it | | the same test, second round (isClaimLater) | |
| twentieth, the host held the role before | C with a higher epoch, then a refusal in the other process's name | TestLeaseK13TwentiethAnotherProcessTakesTheRoleBehindTheHolderOfALook, lease_form_test.go:380, second round (isHeld) | |
| twentieth, it held nothing | | the same test, first round | |
| twenty-first | the claim by force waits, then a `read` from before the word names B | TestLeaseK13TwentyFirstALookFromBeforeTheWordEndsNoWishByForce, lease_form_test.go:400 | |
| twenty-second | the claim by force can't be sent, then the soft claim is refused in B's name | script "K13 22nd", lease_form_test.go:14 (TestLeaseForm) | |
| twenty-third, first play | C has handed the role back | script "K13 23rd, C has handed the role back", lease_wishes_test.go:553 (TestLeaseAHolderWhoIsAway) | |
| twenty-third, second play | the answer is so late that C no longer counts as `live` | NONE as written | nearest: script "K13 23rd, C no longer counts as live", lease_wishes_test.go:554. There the `read` already says that C has gone; in the list the `read` has it `live` and handed back |
| twenty-fourth | `claim_again`, the first try is refused without a name, the second is `held` | TestLeaseTheRefusalOfAnEarlierTryTellsTheHostNothing, row "without a name", lease_wishes_test.go:721 | |
