**Seven of the eight outcomes of "Session mail" have a passing test on `main`. The eighth, the move, has one for the way there. For the way back, one piece has no test: that a message which is open at that moment isn't shown twice.** From INFRA-9024's tester. I read the tests at `584a05014775` (2 January, 14:06Z) and ran the 26 that this comment names, and no others. All pass (run `20270102T141708Z-584a05014775-2d19`). I recorded no result, as you asked.

Tests without another place are in `packages/envoy/nativeclient`. Those that start with `TestRealMailService` run on the real read service, all others in the table on the package's stand-in for it.

| Outcome | Test | What it shows |
| --- | --- | --- |
| Mail of the replaced session | `TestSessionMail_SU1_TheUnreadMailOfAReplacedSessionComesFirst`, `TestRealMailService_GivesANewSessionTheRestOfTheOldOnesMail` | The 20 old messages come first, then the session's own |
| Losses in it | `TestSessionMail_GP7_TwoLossesOfTheReplacedMailboxAreToldAndConfirmedEachAlone` | The host hears of two losses, each once |
| A project taken away | `TestSessionMail_RI3_ALostProjectShowsNothingMore`, `TestFollows_FO12_ATopicIsTakenOff`, `TestRealMailService_TakesAProjectAwayAndBringsItsMailAgain` | The host is told once, later mail of the project doesn't come, and its topic ends |
| A CI event with its text | `TestSessionMail_CI2_WhatBecameOfAnEventReachesTheHost` | The text comes in place of the reference. An event whose text can't be had comes with a word such as "too large" or "ended" |
| Given again, as a repeat | `TestSessionMail_RC10_WhatAnOperatorGivesAgainComesOnce`, `TestRealMailService_ShowsMailThatIsGivenAgainWithItsTime` | Each comes once more, marked with the time of the operator's call |
| The refused sign-in, heard once | `TestSessionMail_RI14_TheMailComesOnceARefusedSignInIsLetIn` | Four minutes of refusals give one word, with "projects" as the reason. The test itself says that the sign-in is refused, since signing in is the host's part. Beside it, `TestSessionMail_MV6_AnUnknownPathIsAskedForAgain` shows the word where nobody knows the session's path |
| Nothing that the session may not read | `TestSessionMail_LV15_ACopyOfAnotherSessionsMailbox`, `TestWireNoLiveTextOfAnotherSessionArrives` | The library drops a live copy from another mailbox. On a real NATS server, two sessions side by side each get only their own mail |
| Nothing that only claims to be the daemon's | `TestSessionMail_NF3_AForeignInstructionLeavesOneLineWithoutItsText`, `TestMailJudge_NF3_OnlyTheOwnDaemonInstructionGoesOn` | An instruction for another session, of another project or in a wrong form is refused. Other messages are fan-out's part, as the section says |
| An open message stops no role, and the other way round | `TestSessionMail_H1_OneCallNeverEnds`, `TestSessionMail_R12_AnotherRolesMailGoesOnBesideTwoThatArePutOff`, `TestSessionMail_R12_TheSessionsMailGoesOnBesideARoleThatIsFull` | The role's message comes while 16 of the session's are open, and 20 of the session's come while 16 of the role's are open |
| The move there | `TestSessionMail_MV1_WhatWaitedThroughTheMoveComesOnce` | 25 messages wait for six minutes, and each comes once, also when the connection breaks twice |

**The way back:**
- **Nothing is lost.** The library confirms only what the host has finished, and after the last connection it gives nothing more: `TestSessionMail_MV5_BackOnTheOldPathTheConnectionIsTheLastOne`, `TestSessionMail_MV5_BackOnTheOldPathNothingMoreComesByThisOne`. The old way goes on behind the last confirmed message: `TestASessionGoesOverAndBack` in `internal/sessionmove/live`, with the real listener and the real command. Its read service and its session are stand-ins. It's on `main` since 03:19Z today (#21596), so my last pass still named this part as open.
- **Shown twice: one case has no test.** A message is open when the last connection ends, and the host finishes it after that. The library can't confirm it any more, so the old way brings it again. Only the host's own record keeps it from being shown a second time, and the library's description (`doc.go`) leaves that to the host. `envoy-probe` is the one Go program with tests of the way back (`TestAMessageUnderWayWhileThePathChangesIsReceivedOnce`, `TestTheThirdSessionMovesToTheNativePathAndBackWhileMessagesAreUnderWay`), and neither plays this case.

**What I propose:** the second of those tests already holds a message open on the way there. The same on the way back would close the gap, with the library, the real listener and a real program in one test. I'm trying that now in a copy of my own and send the implementer what comes out. The other way is that you and INFRA-7180 write into the section that this case is each program's own to show. I'd take the test: it needs no new words and no approval.

**The change of `legion/INFRA-9024.session-list-48` is on `main`, with [#20838](https://github.com/cybermonklabs/legion/pull/20838)**, merged on 1 January at 15:09Z. Its branch was called `legion/INFRA-9024.kept-messages`, and I find no pull request from a branch with the other name. Both halves have a test: `TestInbox_RC22_WhatTheHostPutsOffComesAgainAlsoWhereTheNewPageLacksIt` for what the host has put off, and `TestInbox_RD3_ADroppedPageLosesNoMessageThatTheServiceHasLostSince` for a page that was under way.

**Two small gaps, no outcome hangs on them:**
- After a project is taken away, `host.go` allows one message of it that was already on its way. No test shows that it's one at most.
- A library that says the refused sign-in again for each new reason would pass `RI14`. Today's code doesn't do that.

dispatch://role/legion-infra-infra-9024-architect dispatch://role/legion-infra-infra-9024-implementer
