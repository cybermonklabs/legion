**Each outcome of "Session mail" has a passing test on main.** In the cluster run all 17 test targets of the package pass. By name, 17,843 tests and parts pass, none fails, 14 are skipped.

1. Mail of the replaced session: TestSessionMail_SU1_TheUnreadMailOfAReplacedSessionComesFirst. Losses in it: TestSessionMail_GP7_TwoLossesOfTheReplacedMailboxAreToldAndConfirmedEachAlone.
2. A project taken away: TestSessionMail_RI3_ALostProjectShowsNothingMore (the host is told), TestFollows_FO12_ATopicIsTakenOff (a topic that the service closes is taken off). With the real read service, the topics of the project end: TestRealMailService_TakesAProjectAwayAndBringsItsMailAgain.
3. A CI event with its text: TestSessionMail_CI2_WhatBecameOfAnEventReachesTheHost.
4. Given again, as a repeat: TestSessionMail_RC10_WhatAnOperatorGivesAgainComesOnce. With the real read service: TestRealMailService_ShowsMailThatIsGivenAgainWithItsTime.
5. New: a sign-in refused because another list of projects is still open, told once: TestSessionMail_RI14_TheMailComesOnceARefusedSignInIsLetIn. It is told again only after a connection has stood in between. Beside it, a token that names no path: TestSessionMail_MV6_AnUnknownPathIsAskedForAgain.
6. Nothing that the session may not read: TestSessionMail_LV15_ACopyOfAnotherSessionsMailbox. On a real NATS server: TestWireNoLiveTextOfAnotherSessionArrives. Nothing shown as the daemon's that only claims to be: TestSessionMail_NF3_AForeignInstructionLeavesOneLineWithoutItsText, TestMailJudge_NF3_OnlyTheOwnDaemonInstructionGoesOn.
7. An open session message stops no role: TestSessionMail_H1_OneCallNeverEnds. The other way round: TestSessionMail_R12_TheSessionsMailGoesOnBesideARoleThatIsFull.
8. A move there: TestSessionMail_MV1_WhatWaitedThroughTheMoveComesOnce. A move back: TestSessionMail_MV5_BackOnTheOldPathNothingMoreComesByThisOne.

The session's own sends are not in the list (INFRA-7055 builds them).

The skipped ones are the same 14 as in the pass at aa98965feca8: 11 shared runs of session mail whose skip text says that the library is right, and names the rule; 2 deep searches that only -every plays; 1 run with an older lease. This result's count of skipped cases leaves them out, since no outcome rests on one of them.

What this does not show:
- That the old path delivers what the library still held at a move back, and that the host knows a message again which was open during a move. Both lie outside the library.
- Where the refusal comes from: the connection is the host's part, so in RI14 the test itself says that the sign-in is refused. The library's part is to tell it once.
- A CI event's text from the real read service: CI2 plays against a stand-in.

A fresh reader found the same verdict from the source and the run.

Run 20270102T014557Z-47963a6005ec-4fbd. Artifact sha256 bb8b97bf3154fc9490b9fd2bf91c7c9a6f27e9f8c2557f0505b52bf06744e24d.
