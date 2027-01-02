Outcomes of the section "Session mail" (Verification version 112) and the tests named for each, at aa98965feca8731046abb15e0e7fcfb4d5d24f9f:

1. Mail of the replaced session: TestSessionMail_SU1_TheUnreadMailOfAReplacedSessionComesFirst, and with the real read service TestRealMailService_GivesANewSessionTheRestOfTheOldOnesMail. Losses in it: TestSessionMail_GP7_TwoLossesOfTheReplacedMailboxAreToldAndConfirmedEachAlone.
2. A project taken away: the host is told of it, TestSessionMail_RI3_ALostProjectShowsNothingMore. Its topic ends and the host is told of that, TestFollows_FO12_ATopicIsTakenOff. With the real read service: TestRealMailService_TakesAProjectAwayAndBringsItsMailAgain.
3. CI event by reference, with its text: TestSessionMail_CI2_WhatBecameOfAnEventReachesTheHost, TestSessionMail_CI1_ManyEventsHoldTheMailBehindThemNoLonger.
4. Given again, as a repeat: TestSessionMail_RC10_WhatAnOperatorGivesAgainComesOnce, and with the real read service TestRealMailService_ShowsMailThatIsGivenAgainWithItsTime.
5. Nothing that the session may not read: TestSessionMail_LV15_ACopyOfAnotherSessionsMailbox, TestSessionMail_NewRights, and on a real NATS server TestWireNoLiveTextOfAnotherSessionArrives. Nothing shown as the daemon's that only claims to be: TestSessionMail_NF3_AForeignInstructionLeavesOneLineWithoutItsText, TestMailJudge_NF3_OnlyTheOwnDaemonInstructionGoesOn.
6. An open message of the session stops no role's mail: TestSessionMail_H1_OneCallNeverEnds. The other way round: TestSessionMail_R12_TheSessionsMailGoesOnBesideARoleThatIsFull (new), TestSessionMail_EN1_BothEndsGoAfterTheRolesAndTheOwnMail.
7. A move there: TestSessionMail_MV1_WhatWaitedThroughTheMoveComesOnce (new). A move back: TestSessionMail_MV5_BackOnTheOldPathNothingMoreComesByThisOne (new), TestSessionMail_MV5_BackOnTheOldPathTheConnectionIsTheLastOne.

Each of these outcomes was also seen failing: the library was broken once per outcome, and the first test named for it turned red. For the move there, two breaks: handled messages are forgotten at a break of the connection (they come twice), and one waiting message is lost.

Left open and said so: that the old path delivers the messages which the library still held at a move back is the old path's work. That the host joins a message which was open during a move, and comes again, to its existing call is the host's work (rule 25 of the case list).
