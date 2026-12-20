"""The daemon cores' Lake project as its Bazel targets read it (cores.bzl): each module of Cores
and the modules of Cores it imports, and each entry's modules.

Generated from the Lean files' imports and the entry files by
`go run ./internal/core/lean/leancores generate`, run in packages/daemon; leancores_test fails while
this file is not what that writes. Do not edit it.
"""

# Each module of Cores, and the modules of Cores it imports.
MODULES = {
    "Cores.Acceptance.Daemon.ControllerUnfaulted": [
        "Cores.Daemon.Faults.RouteDropController",
        "Cores.Daemon.WorkflowOnce",
    ],
    "Cores.Acceptance.Daemon.RouteEffectIds": [
        "Cores.Daemon.WorkflowOnce",
    ],
    "Cores.Acceptance.Daemon.RouteReuseItem": [
        "Cores.Daemon.TableWitnesses",
        "Cores.Daemon.WorkflowWitnesses",
    ],
    "Cores.Acceptance.Daemon.RouteStateForgotten": [
        "Cores.Daemon.WorkflowFrame",
        "Cores.Daemon.WorkflowRun",
    ],
    "Cores.Acceptance.Daemon.RouteTellAgain": [
        "Cores.Daemon.WorkflowOnce",
    ],
    "Cores.Acceptance.Daemon.TableDoNothing": [
        "Cores.Daemon.Faults.OutageDoNothing",
        "Cores.Daemon.TableProofs",
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Acceptance.Daemon.TableOutageForgotOnRestart": [
        "Cores.Daemon.Faults.OutageForgotOnRestart",
        "Cores.Daemon.TableProofs",
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Acceptance.Settle.Common": [
        "Cores.Workflow.SettlePasses",
    ],
    "Cores.Acceptance.Settle.DoneMidLoop": [
        "Cores.Acceptance.Settle.Common",
    ],
    "Cores.Acceptance.Settle.DoneUnattested": [
        "Cores.Acceptance.Settle.Common",
    ],
    "Cores.Acceptance.Settle.GateIdentity": [
        "Cores.Acceptance.Settle.Common",
    ],
    "Cores.Acceptance.Settle.MoveOnUnconstrained": [
        "Cores.Acceptance.Settle.Common",
    ],
    "Cores.Acceptance.Settle.OneRound": [
        "Cores.Acceptance.Settle.Common",
    ],
    "Cores.Acceptance.Settle.ReadNotAsked": [
        "Cores.Acceptance.Settle.Common",
    ],
    "Cores.Acceptance.Settle.Rejections": [
        "Cores.Acceptance.Settle.MoveOnUnconstrained",
        "Cores.Workflow.Faults.SettleLeavesComplete",
    ],
    "Cores.Acceptance.Settle.RejoinKeepsOwed": [
        "Cores.Acceptance.Settle.Common",
    ],
    "Cores.Acceptance.Settle.SettleGateFrame": [
        "Cores.Acceptance.Settle.Common",
    ],
    "Cores.Acceptance.Settle.SettleRunEndNotOver": [
        "Cores.Workflow.C5Settle",
        "Cores.Workflow.SettlePasses",
        "Cores.Workflow.SettleRules",
    ],
    "Cores.Acceptance.Settle.StayMoved": [
        "Cores.Acceptance.Settle.Common",
    ],
    "Cores.Acceptance.Workflow.AttestingPartition": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.AttestingStillDropsMergerOwed": [
        "Cores.Acceptance.Workflow.StillDropsMergerOwed",
        "Cores.Acceptance.Workflow.Transport",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.AwaitAcceptForgetsClosed": [
        "Cores.Workflow.C5Starts",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.AwaitBusyStartClosed": [
        "Cores.Workflow.C5Points",
    ],
    "Cores.Acceptance.Workflow.AwaitForgedStart": [
        "Cores.Acceptance.Workflow.SettleForgedCauses",
    ],
    "Cores.Acceptance.Workflow.AwaitKeepsOwedClosed": [
        "Cores.Acceptance.Workflow.Transport",
    ],
    "Cores.Acceptance.Workflow.AwaitMoveForgetsClosed": [
        "Cores.Workflow.C5Starts",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.AwaitPayloadForged": [
        "Cores.Acceptance.Workflow.Transport",
    ],
    "Cores.Acceptance.Workflow.AwaitSilentStartPointClosed": [
        "Cores.Workflow.C5Points",
    ],
    "Cores.Acceptance.Workflow.AwaitStartStateClosed": [
        "Cores.Acceptance.Workflow.Transport",
    ],
    "Cores.Acceptance.Workflow.AwaitStateUnheld": [
        "Cores.Acceptance.Workflow.Transport",
    ],
    "Cores.Acceptance.Workflow.B1Closed": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.B3Closed": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.B4Closed": [
        "Cores.Workflow.C5",
    ],
    "Cores.Acceptance.Workflow.C7Closed": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.EntryForgetsHeldStart": [
        "Cores.Acceptance.Workflow.Transport",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.FaultTypes": [
        "Cores.Workflow.Faults.AttestingApprovalRefused",
        "Cores.Workflow.Faults.AttestingFail",
        "Cores.Workflow.Faults.AttestingMoves",
        "Cores.Workflow.Faults.AttestingPass",
        "Cores.Workflow.Faults.AttestingPassThrough",
        "Cores.Workflow.Faults.AttestingReviewGate",
        "Cores.Workflow.Faults.AttestingSilent",
        "Cores.Workflow.Faults.AwaitAgentAgain",
        "Cores.Workflow.Faults.AwaitAgentRetakes",
        "Cores.Workflow.Faults.CloseEarly",
        "Cores.Workflow.Faults.L15",
        "Cores.Workflow.Faults.MootAnyBy",
        "Cores.Workflow.Faults.MootUnentered",
        "Cores.Workflow.Faults.OpenOnResend",
        "Cores.Workflow.Faults.OpenTwice",
        "Cores.Workflow.Faults.OweAgain",
        "Cores.Workflow.Faults.RefusalReceipt",
        "Cores.Workflow.Faults.ReleaseKeepsOwed",
        "Cores.Workflow.Faults.ResetAllocator",
        "Cores.Workflow.Faults.RestartMoots",
        "Cores.Workflow.Faults.ReturnOweFailure",
        "Cores.Workflow.Faults.RunEndLeavesOwed",
        "Cores.Workflow.Faults.RunEndOwnEnds",
        "Cores.Workflow.Faults.SettleReleaseFirst",
        "Cores.Workflow.Faults.SettleStartOpens",
        "Cores.Workflow.Faults.SettleStartRetro",
        "Cores.Workflow.Faults.StartMootUnwithdrawn",
        "Cores.Workflow.Faults.StartPointClosesOther",
        "Cores.Workflow.Faults.WorkPointCloses",
    ],
    "Cores.Acceptance.Workflow.IdentityAndControls": [
        "Cores.Acceptance.Workflow.Transport",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.InvalidSpendsKey": [
        "Cores.Acceptance.Workflow.Transport",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.L15Reading": [
        "Cores.Workflow.C5",
        "Cores.Workflow.Faults.L15",
    ],
    "Cores.Acceptance.Workflow.LeftForgetsHeldStart": [
        "Cores.Acceptance.Workflow.Transport",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.OpenOnceSilent": [
        "Cores.Acceptance.Workflow.Transport",
        "Cores.Workflow.Faults.SilentAnswers",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.OtherEventOfKind": [
        "Cores.Workflow.Proofs",
        "Cores.Workflow.SettlePasses",
        "Cores.Workflow.SettleRules",
    ],
    "Cores.Acceptance.Workflow.PullRequestMootsOther": [
        "Cores.Workflow.C5",
        "Cores.Workflow.PullRequestRules",
    ],
    "Cores.Acceptance.Workflow.PullRequestSilent": [
        "Cores.Workflow.Proofs",
        "Cores.Workflow.PullRequestRules",
    ],
    "Cores.Acceptance.Workflow.SettleForgedCauses": [
        "Cores.Workflow.C5",
        "Cores.Workflow.SettleDetermined",
    ],
    "Cores.Acceptance.Workflow.SettleSkipsAttest": [
        "Cores.Workflow.SettlePasses",
    ],
    "Cores.Acceptance.Workflow.StartOutputCorrupted": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.StillDropsMergerOwed": [
        "Cores.Acceptance.Workflow.Transport",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.StuckForgesApproval": [
        "Cores.Acceptance.Workflow.Transport",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.StuckForgetsHeldStart": [
        "Cores.Acceptance.Workflow.Transport",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Acceptance.Workflow.Transport": [
        "Cores.Workflow.AwaitAgentRepeat",
        "Cores.Workflow.C5",
        "Cores.Workflow.C5Answers",
        "Cores.Workflow.C5Points",
        "Cores.Workflow.C5Settle",
        "Cores.Workflow.C5Starts",
        "Cores.Workflow.SettlePasses",
    ],
    "Cores.Codec": [
        "Cores.Core",
    ],
    "Cores.Core": [],
    "Cores.Core.Link": [
        "Cores.Codec",
    ],
    "Cores.Core.OutcomeTests": [
        "Cores.Core",
    ],
    "Cores.Daemon.Faults.AcceptCloseNeverOpened": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.AcceptInvalidOpen": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.AcceptInvalidOutcome": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.DropControllerNotice": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.DropOnRestart": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.DropOutageJoin": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.DropOwnerNotice": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.DropPointRequests": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.DropWorkPoint": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.EndItemEarly": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.ExtraJoin": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.IgnoreBadMoot": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.KeepEnded": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.LateOutagePoint": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.LateOutagePointInt64": [
        "Cores.Daemon.Faults.LateOutagePoint",
    ],
    "Cores.Daemon.Faults.MootAnyBy": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.MoveDeadline": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.NoticeDischarge": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.OutageDoNothing": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.OutageEndWhileOpen": [
        "Cores.Daemon.Faults.EndItemEarly",
    ],
    "Cores.Daemon.Faults.OutageForgotOnRestart": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.PruneUnended": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.RepeatOpen": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.RouteAskedAtWorkPointOnly": [
        "Cores.Daemon.WorkflowAsked",
    ],
    "Cores.Daemon.Faults.RouteCarryAny": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.RouteDropController": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.RouteForget": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.RouteLater": [
        "Cores.Daemon.WorkflowRun",
    ],
    "Cores.Daemon.Faults.RouteLaterInt64": [
        "Cores.Daemon.Faults.RouteLater",
    ],
    "Cores.Daemon.Faults.RouteNoReadObligation": [
        "Cores.Daemon.WorkflowAsked",
    ],
    "Cores.Daemon.Faults.RouteOpenNotice": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.RouteOwnerOnly": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.RouteShift": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.RouteTellAnyway": [
        "Cores.Daemon.Faults.WorkflowStart",
    ],
    "Cores.Daemon.Faults.RouteTellTwice": [
        "Cores.Daemon.WorkflowOnce",
    ],
    "Cores.Daemon.Faults.TellAtWorkPoint": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.TellBeforeWorkPoint": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.WorkflowCompare": [
        "Cores.Daemon.Workflow",
    ],
    "Cores.Daemon.Faults.WorkflowDropsOpen": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.WorkflowMootPassed": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.WorkflowNoOwnerCheck": [
        "Cores.Daemon.Faults.WorkflowCompare",
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.WorkflowSkipsOutage": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.WorkflowStart": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.WorkflowStartBound": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Table": [
        "Cores.Core",
    ],
    "Cores.Daemon.TableLink": [
        "Cores.Daemon.TableWire",
    ],
    "Cores.Daemon.TableProofs": [
        "Cores.Daemon.TableSpec",
    ],
    "Cores.Daemon.TableRules": [
        "Cores.Daemon.Table",
    ],
    "Cores.Daemon.TableSpec": [
        "Cores.Daemon.TableRules",
    ],
    "Cores.Daemon.TableWire": [
        "Cores.Codec",
        "Cores.Daemon.Table",
    ],
    "Cores.Daemon.TableWitnesses": [
        "Cores.Daemon.TableSpec",
    ],
    "Cores.Daemon.Workflow": [
        "Cores.Daemon.Table",
        "Cores.Workflow.Step",
    ],
    "Cores.Daemon.WorkflowAsked": [
        "Cores.Daemon.WorkflowWitnesses",
        "Cores.Workflow.Witnesses.Restated",
    ],
    "Cores.Daemon.WorkflowFrame": [
        "Cores.Daemon.Faults.WorkflowStart",
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.WorkflowLink": [
        "Cores.Core.Link",
        "Cores.Daemon.Faults.WorkflowCompare",
        "Cores.Daemon.TableLink",
        "Cores.Workflow.Link",
    ],
    "Cores.Daemon.WorkflowOnce": [
        "Cores.Daemon.WorkflowRun",
    ],
    "Cores.Daemon.WorkflowProofs": [
        "Cores.Daemon.TableProofs",
        "Cores.Daemon.TableRules",
        "Cores.Daemon.Workflow",
        "Cores.Workflow.C5",
    ],
    "Cores.Daemon.WorkflowRun": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.WorkflowWitnesses": [
        "Cores.Daemon.Faults.WorkflowStart",
        "Cores.Daemon.WorkflowRun",
        "Cores.Workflow.PullRequestMergeWitness",
    ],
    "Cores.Tree": [
        "Cores.Tree.Cases",
        "Cores.Tree.Faults.AnyUnlabelledStops",
        "Cores.Tree.Faults.BacklogRefusal",
        "Cores.Tree.Faults.ReopenKeepsPlan",
        "Cores.Tree.Faults.StopOnlyRoot",
        "Cores.Tree.Faults.UnlinkAtBoot",
        "Cores.Tree.Faults.UnlistedParentAccepted",
        "Cores.Tree.Faults.WalkStopsAtUnlisted",
        "Cores.Tree.Model",
        "Cores.Tree.Proofs",
        "Cores.Tree.State",
    ],
    "Cores.Tree.Cases": [
        "Cores.Tree.Proofs",
    ],
    "Cores.Tree.Faults.AnyUnlabelledStops": [
        "Cores.Tree.Proofs",
    ],
    "Cores.Tree.Faults.BacklogRefusal": [
        "Cores.Tree.Proofs",
    ],
    "Cores.Tree.Faults.ReopenKeepsPlan": [
        "Cores.Tree.Proofs",
    ],
    "Cores.Tree.Faults.StopOnlyRoot": [
        "Cores.Tree.Proofs",
    ],
    "Cores.Tree.Faults.UnlinkAtBoot": [
        "Cores.Tree.Proofs",
    ],
    "Cores.Tree.Faults.UnlistedParentAccepted": [
        "Cores.Tree.Proofs",
    ],
    "Cores.Tree.Faults.WalkStopsAtUnlisted": [
        "Cores.Tree.Proofs",
    ],
    "Cores.Tree.Model": [
        "Cores.Tree.State",
    ],
    "Cores.Tree.Proofs": [
        "Cores.Tree.Model",
    ],
    "Cores.Tree.State": [],
    "Cores.Workflow": [
        "Cores.Workflow.AttestHeadScope",
        "Cores.Workflow.AwaitAgentRepeat",
        "Cores.Workflow.C5",
        "Cores.Workflow.C5Answers",
        "Cores.Workflow.C5Points",
        "Cores.Workflow.C5Settle",
        "Cores.Workflow.C5Starts",
        "Cores.Workflow.CaseRules",
        "Cores.Workflow.Codec",
        "Cores.Workflow.CoverSpec",
        "Cores.Workflow.DoneOnly",
        "Cores.Workflow.DoneOnlyStep",
        "Cores.Workflow.DoneOnlyWalk",
        "Cores.Workflow.EntryZeroRuns",
        "Cores.Workflow.EvidenceSorted",
        "Cores.Workflow.EvidenceSortedStep",
        "Cores.Workflow.Faults.ApprovalBehindWaits",
        "Cores.Workflow.Faults.AttestNamesOnly",
        "Cores.Workflow.Faults.AttestWaitKeepsOwed",
        "Cores.Workflow.Faults.AttestationReleasable",
        "Cores.Workflow.Faults.AttesterUnreadWaits",
        "Cores.Workflow.Faults.AttestingApprovalRefused",
        "Cores.Workflow.Faults.AttestingFail",
        "Cores.Workflow.Faults.AttestingMoves",
        "Cores.Workflow.Faults.AttestingPass",
        "Cores.Workflow.Faults.AttestingPassThrough",
        "Cores.Workflow.Faults.AttestingReviewGate",
        "Cores.Workflow.Faults.AttestingSilent",
        "Cores.Workflow.Faults.AwaitAgentAgain",
        "Cores.Workflow.Faults.AwaitAgentRetakes",
        "Cores.Workflow.Faults.AwaitDropsOwed",
        "Cores.Workflow.Faults.AwaitLosesSince",
        "Cores.Workflow.Faults.CarriedAttestListed",
        "Cores.Workflow.Faults.CarriedJoinReadsHead",
        "Cores.Workflow.Faults.CloseEarly",
        "Cores.Workflow.Faults.Compare",
        "Cores.Workflow.Faults.DeliveredDiscards",
        "Cores.Workflow.Faults.DoneByPass",
        "Cores.Workflow.Faults.DoneInputsWait",
        "Cores.Workflow.Faults.DraftJudged",
        "Cores.Workflow.Faults.EmptyFailedStays",
        "Cores.Workflow.Faults.FailReturns",
        "Cores.Workflow.Faults.FinishOwed",
        "Cores.Workflow.Faults.FinishedAttesterUncovered",
        "Cores.Workflow.Faults.FinishedOnMainRerun",
        "Cores.Workflow.Faults.FirstJoinStalls",
        "Cores.Workflow.Faults.FirstStartRejoin",
        "Cores.Workflow.Faults.FlagOutlivesHead",
        "Cores.Workflow.Faults.GateAttesterUnreadWaits",
        "Cores.Workflow.Faults.GateReadAfterOthers",
        "Cores.Workflow.Faults.GateUnreadWaits",
        "Cores.Workflow.Faults.GateWaits",
        "Cores.Workflow.Faults.HandOffKeepsWait",
        "Cores.Workflow.Faults.HandOffOpensRun",
        "Cores.Workflow.Faults.HeadsUnrecorded",
        "Cores.Workflow.Faults.KeptStartsBare",
        "Cores.Workflow.Faults.L15",
        "Cores.Workflow.Faults.LackingNamesNothing",
        "Cores.Workflow.Faults.LackingWaits",
        "Cores.Workflow.Faults.LateCloseCleared",
        "Cores.Workflow.Faults.LateMergeCleared",
        "Cores.Workflow.Faults.LateReportJoinWait",
        "Cores.Workflow.Faults.LateReportTaken",
        "Cores.Workflow.Faults.LateReviewAnyTask",
        "Cores.Workflow.Faults.LaterStartsKept",
        "Cores.Workflow.Faults.MergeAtClosedPull",
        "Cores.Workflow.Faults.MergeMissingWaits",
        "Cores.Workflow.Faults.MergeOnMainOwesMerger",
        "Cores.Workflow.Faults.MergePullIgnored",
        "Cores.Workflow.Faults.MergedGateReads",
        "Cores.Workflow.Faults.MergedGateUnloaded",
        "Cores.Workflow.Faults.MergedGateWaits",
        "Cores.Workflow.Faults.MergedHeadProves",
        "Cores.Workflow.Faults.MergedHeld",
        "Cores.Workflow.Faults.MergedInputTold",
        "Cores.Workflow.Faults.MergedRejection",
        "Cores.Workflow.Faults.MergedReturns",
        "Cores.Workflow.Faults.MergedSentBack",
        "Cores.Workflow.Faults.MergedStands",
        "Cores.Workflow.Faults.MootAnyBy",
        "Cores.Workflow.Faults.MootUnentered",
        "Cores.Workflow.Faults.NoPullRefused",
        "Cores.Workflow.Faults.OnMainHolds",
        "Cores.Workflow.Faults.OnMainOutside",
        "Cores.Workflow.Faults.OnMainRefusalSpends",
        "Cores.Workflow.Faults.OnMainStaleJoinSkips",
        "Cores.Workflow.Faults.OpenOnResend",
        "Cores.Workflow.Faults.OpenTwice",
        "Cores.Workflow.Faults.OweAgain",
        "Cores.Workflow.Faults.OwedKeepsWait",
        "Cores.Workflow.Faults.PullMovedStays",
        "Cores.Workflow.Faults.PullRequestIgnored",
        "Cores.Workflow.Faults.QueueReversed",
        "Cores.Workflow.Faults.ReadAnswersUncompared",
        "Cores.Workflow.Faults.ReadDigestStale",
        "Cores.Workflow.Faults.RefusalReceipt",
        "Cores.Workflow.Faults.ReleaseKeepsOwed",
        "Cores.Workflow.Faults.ReportRefusedM3",
        "Cores.Workflow.Faults.RerunGuard",
        "Cores.Workflow.Faults.RerunLater",
        "Cores.Workflow.Faults.RerunWithdrawsOwe",
        "Cores.Workflow.Faults.ResetAllocator",
        "Cores.Workflow.Faults.RestartMoots",
        "Cores.Workflow.Faults.ReturnOweFailure",
        "Cores.Workflow.Faults.ReviewModelSol",
        "Cores.Workflow.Faults.ReviewOnMainWaits",
        "Cores.Workflow.Faults.ReviewReportRefused",
        "Cores.Workflow.Faults.ReviewReturnExactRefused",
        "Cores.Workflow.Faults.ReviewReturnRefused",
        "Cores.Workflow.Faults.ReviewReturnRefused2",
        "Cores.Workflow.Faults.ReviewReturnSol",
        "Cores.Workflow.Faults.ReviewReturnWholeSol",
        "Cores.Workflow.Faults.RevokeLoop",
        "Cores.Workflow.Faults.RevokeOnMain",
        "Cores.Workflow.Faults.RevokeWaitKeepsOwed",
        "Cores.Workflow.Faults.RoundStuckOpened",
        "Cores.Workflow.Faults.RunEndLeavesOwed",
        "Cores.Workflow.Faults.RunEndOwnEnds",
        "Cores.Workflow.Faults.SettleGateFaults",
        "Cores.Workflow.Faults.SettleLeavesComplete",
        "Cores.Workflow.Faults.SettleReleaseFirst",
        "Cores.Workflow.Faults.SettleStartOpens",
        "Cores.Workflow.Faults.SettleStartRetro",
        "Cores.Workflow.Faults.SiblingHeadsWait",
        "Cores.Workflow.Faults.SignOffBeforeJoin",
        "Cores.Workflow.Faults.SignOffRefused",
        "Cores.Workflow.Faults.SilentAnswers",
        "Cores.Workflow.Faults.SilentRound",
        "Cores.Workflow.Faults.StaleDropsStarts",
        "Cores.Workflow.Faults.StaleEntryReowes",
        "Cores.Workflow.Faults.StaleEvidenceStalls",
        "Cores.Workflow.Faults.StaleJoinUnrejoined",
        "Cores.Workflow.Faults.StartAlwaysWaits",
        "Cores.Workflow.Faults.StartMootUnwithdrawn",
        "Cores.Workflow.Faults.StartPointClosesOther",
        "Cores.Workflow.Faults.StartWhileBusy",
        "Cores.Workflow.Faults.UnreadJoinUnready",
        "Cores.Workflow.Faults.UnreadWaits",
        "Cores.Workflow.Faults.VersionStartsEnded",
        "Cores.Workflow.Faults.WorkPointCloses",
        "Cores.Workflow.Faults.WorkUnstoodWaits",
        "Cores.Workflow.FirstJoinRules",
        "Cores.Workflow.GateLackRules",
        "Cores.Workflow.GateRules",
        "Cores.Workflow.GateUnreadRules",
        "Cores.Workflow.HandOffEndsWait",
        "Cores.Workflow.HeadsWalk",
        "Cores.Workflow.HeldCompletion",
        "Cores.Workflow.JoinWaitingRules",
        "Cores.Workflow.LackingOnce",
        "Cores.Workflow.LackingRules",
        "Cores.Workflow.Link",
        "Cores.Workflow.Main9982Rules",
        "Cores.Workflow.MainGateRules",
        "Cores.Workflow.MergeOnMainRules",
        "Cores.Workflow.MergePullRules",
        "Cores.Workflow.MergedGate",
        "Cores.Workflow.MergedNeverBack",
        "Cores.Workflow.MergedNeverBackReport",
        "Cores.Workflow.MergedNeverBackStep",
        "Cores.Workflow.MergedNeverBackWalk",
        "Cores.Workflow.MergedRejectionRules",
        "Cores.Workflow.MergerNoPullRules",
        "Cores.Workflow.OnMainRejoin",
        "Cores.Workflow.OnMainRerun",
        "Cores.Workflow.OwnHeadRead",
        "Cores.Workflow.OwnPullChange",
        "Cores.Workflow.ProgressReportOpen",
        "Cores.Workflow.Proofs",
        "Cores.Workflow.ProofsBase",
        "Cores.Workflow.PullHeadRules",
        "Cores.Workflow.PullRequestMergeWitness",
        "Cores.Workflow.PullRequestRules",
        "Cores.Workflow.ReportRuleSettle",
        "Cores.Workflow.ReportSameRun",
        "Cores.Workflow.RerunDone",
        "Cores.Workflow.ReviewHandler",
        "Cores.Workflow.RevokeRules",
        "Cores.Workflow.Rows.EnterExact",
        "Cores.Workflow.Rows.OpenSpec",
        "Cores.Workflow.Rows.ReturnRule",
        "Cores.Workflow.Rows.ReturnWhole",
        "Cores.Workflow.RunsCurrentFindings",
        "Cores.Workflow.SettleDetermined",
        "Cores.Workflow.SettleFixpoint",
        "Cores.Workflow.SettlePasses",
        "Cores.Workflow.SettleRerun",
        "Cores.Workflow.SettleRules",
        "Cores.Workflow.SignOffRules",
        "Cores.Workflow.StaleEvidenceOnce",
        "Cores.Workflow.StaleEvidenceRules",
        "Cores.Workflow.StaleInputOnMain",
        "Cores.Workflow.StartAgentExclusive",
        "Cores.Workflow.StartAgentMove",
        "Cores.Workflow.StartAgentRelease",
        "Cores.Workflow.StartAgentReport",
        "Cores.Workflow.StartAgentSettle",
        "Cores.Workflow.StartAgentStep",
        "Cores.Workflow.StartAgentWhole",
        "Cores.Workflow.StartHandedOff",
        "Cores.Workflow.StartOneDecider",
        "Cores.Workflow.StartRunFrame",
        "Cores.Workflow.StartRunOnce",
        "Cores.Workflow.Step",
        "Cores.Workflow.Types",
        "Cores.Workflow.UnreadRules",
        "Cores.Workflow.VersionRules",
        "Cores.Workflow.Witnesses.AgentInputCycle",
        "Cores.Workflow.Witnesses.CycleExcluded",
        "Cores.Workflow.Witnesses.DoneInputs",
        "Cores.Workflow.Witnesses.DraftLinked",
        "Cores.Workflow.Witnesses.EntryZeroRuns",
        "Cores.Workflow.Witnesses.GateUnreadable",
        "Cores.Workflow.Witnesses.HandOffLegacy",
        "Cores.Workflow.Witnesses.HeadsUnrecordedStall",
        "Cores.Workflow.Witnesses.Main9982",
        "Cores.Workflow.Witnesses.MainGateRoute",
        "Cores.Workflow.Witnesses.MergedForwardReview",
        "Cores.Workflow.Witnesses.MergedGate",
        "Cores.Workflow.Witnesses.NoFailedInputs",
        "Cores.Workflow.Witnesses.OwnHeadRead",
        "Cores.Workflow.Witnesses.PullHead",
        "Cores.Workflow.Witnesses.RefusedStartOwe",
        "Cores.Workflow.Witnesses.ReportRefusals",
        "Cores.Workflow.Witnesses.RerunOnce",
        "Cores.Workflow.Witnesses.RerunUnmerged",
        "Cores.Workflow.Witnesses.Restated",
        "Cores.Workflow.Witnesses.ReturnSettle",
        "Cores.Workflow.Witnesses.RevokeInputs",
        "Cores.Workflow.Witnesses.SettleAgain",
        "Cores.Workflow.Witnesses.SiblingTesters",
        "Cores.Workflow.Witnesses.StationaryMove",
        "Cores.Workflow.Witnesses.UnreadReturn",
        "Cores.Workflow.Words",
        "Cores.Workflow.WorkUnstoodRules",
    ],
    "Cores.Workflow.AgentWaitRules": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Attest": [
        "Cores.Workflow.GoText",
        "Cores.Workflow.Held",
        "Cores.Workflow.Stepping",
    ],
    "Cores.Workflow.AttestHeadScope": [
        "Cores.Workflow.LackingRules",
    ],
    "Cores.Workflow.AttestRules": [
        "Cores.Workflow.RoundRules",
    ],
    "Cores.Workflow.AwaitAgentRepeat": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.C5": [
        "Cores.Workflow.AgentWaitRules",
        "Cores.Workflow.C5Frames",
        "Cores.Workflow.C5Reach",
        "Cores.Workflow.PullRequestMergeWitness",
        "Cores.Workflow.Rows.InputsOf",
        "Cores.Workflow.SettleWaits",
    ],
    "Cores.Workflow.C5Answers": [
        "Cores.Workflow.AwaitAgentRepeat",
        "Cores.Workflow.C5",
        "Cores.Workflow.ProofsAttest",
    ],
    "Cores.Workflow.C5Frames": [
        "Cores.Workflow.ProofsBase",
    ],
    "Cores.Workflow.C5Points": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.C5Queue": [
        "Cores.Workflow.Stepping",
    ],
    "Cores.Workflow.C5Reach": [
        "Cores.Workflow.C5Frames",
        "Cores.Workflow.ProofsReturn",
        "Cores.Workflow.ProofsSettle",
        "Cores.Workflow.Rows.Return",
    ],
    "Cores.Workflow.C5Settle": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.C5Starts": [
        "Cores.Workflow.C5Answers",
        "Cores.Workflow.C5Queue",
        "Cores.Workflow.C5Settle",
        "Cores.Workflow.CoverSpec",
    ],
    "Cores.Workflow.CaseRules": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Codec": [
        "Cores.Codec",
        "Cores.Workflow.Types",
    ],
    "Cores.Workflow.CoverSpec": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.DoneOnly": [
        "Cores.Workflow.C5Starts",
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.DoneOnlyStep": [
        "Cores.Workflow.DoneOnlyWalk",
    ],
    "Cores.Workflow.DoneOnlyWalk": [
        "Cores.Workflow.DoneOnly",
        "Cores.Workflow.SettleRepeat",
    ],
    "Cores.Workflow.EntryZeroRuns": [
        "Cores.Workflow.CaseRules",
    ],
    "Cores.Workflow.EvidenceSorted": [
        "Cores.Workflow.CoverSpec",
    ],
    "Cores.Workflow.EvidenceSortedStep": [
        "Cores.Workflow.DoneOnlyStep",
        "Cores.Workflow.EvidenceSorted",
    ],
    "Cores.Workflow.Fact": [
        "Cores.Workflow.PullHeadRules",
        "Cores.Workflow.ReviewHandler",
        "Cores.Workflow.Step",
        "Cores.Workflow.VersionRules",
    ],
    "Cores.Workflow.Faults.ApprovalBehindWaits": [
        "Cores.Workflow.Witnesses.PullHead",
    ],
    "Cores.Workflow.Faults.AttestNamesOnly": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.AttestWaitKeepsOwed": [
        "Cores.Workflow.StartAgentRelease",
        "Cores.Workflow.StartAgentReport",
        "Cores.Workflow.Witnesses.Restated",
    ],
    "Cores.Workflow.Faults.AttestationReleasable": [
        "Cores.Workflow.Witnesses.SettleAgain",
    ],
    "Cores.Workflow.Faults.AttesterUnreadWaits": [
        "Cores.Workflow.UnreadRules",
        "Cores.Workflow.Witnesses.UnreadReturn",
    ],
    "Cores.Workflow.Faults.AttestingApprovalRefused": [
        "Cores.Workflow.Faults.AttestingMoves",
    ],
    "Cores.Workflow.Faults.AttestingFail": [
        "Cores.Workflow.Faults.AttestingMoves",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.AttestingMoves": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.AttestingPass": [
        "Cores.Workflow.C5",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.AttestingPassThrough": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.AttestingReviewGate": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.AttestingSilent": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.AwaitAgentAgain": [
        "Cores.Workflow.HandOffEndsWait",
    ],
    "Cores.Workflow.Faults.AwaitAgentRetakes": [
        "Cores.Workflow.AwaitAgentRepeat",
    ],
    "Cores.Workflow.Faults.AwaitDropsOwed": [
        "Cores.Workflow.C5Answers",
    ],
    "Cores.Workflow.Faults.AwaitLosesSince": [
        "Cores.Workflow.HandOffEndsWait",
    ],
    "Cores.Workflow.Faults.CarriedAttestListed": [
        "Cores.Workflow.VersionRules",
    ],
    "Cores.Workflow.Faults.CarriedJoinReadsHead": [
        "Cores.Workflow.VersionRules",
    ],
    "Cores.Workflow.Faults.CloseEarly": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.Compare": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Faults.DeliveredDiscards": [
        "Cores.Workflow.C5Answers",
    ],
    "Cores.Workflow.Faults.DoneByPass": [
        "Cores.Workflow.DoneOnlyStep",
        "Cores.Workflow.Witnesses.RevokeInputs",
    ],
    "Cores.Workflow.Faults.DoneInputsWait": [
        "Cores.Workflow.RevokeRules",
        "Cores.Workflow.Witnesses.DoneInputs",
    ],
    "Cores.Workflow.Faults.DraftJudged": [
        "Cores.Workflow.RoundRules",
        "Cores.Workflow.Witnesses.DraftLinked",
    ],
    "Cores.Workflow.Faults.EmptyFailedStays": [
        "Cores.Workflow.SettleAttest",
        "Cores.Workflow.Witnesses.NoFailedInputs",
    ],
    "Cores.Workflow.Faults.FailReturns": [
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.Faults.FinishOwed": [
        "Cores.Workflow.Witnesses.SettleAgain",
    ],
    "Cores.Workflow.Faults.FinishedAttesterUncovered": [
        "Cores.Workflow.Faults.StaleEvidenceStalls",
    ],
    "Cores.Workflow.Faults.FinishedOnMainRerun": [
        "Cores.Workflow.Faults.FinishedAttesterUncovered",
        "Cores.Workflow.OnMainRerun",
        "Cores.Workflow.StaleInputOnMain",
    ],
    "Cores.Workflow.Faults.FirstJoinStalls": [
        "Cores.Workflow.FirstJoinRules",
    ],
    "Cores.Workflow.Faults.FirstStartRejoin": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Faults.FlagOutlivesHead": [
        "Cores.Workflow.MergedNeverBackStep",
        "Cores.Workflow.Witnesses.RevokeInputs",
    ],
    "Cores.Workflow.Faults.GateAttesterUnreadWaits": [
        "Cores.Workflow.UnreadRules",
        "Cores.Workflow.Witnesses.Main9982",
    ],
    "Cores.Workflow.Faults.GateReadAfterOthers": [
        "Cores.Workflow.Faults.SettleGateFaults",
    ],
    "Cores.Workflow.Faults.GateUnreadWaits": [
        "Cores.Workflow.UnreadRules",
        "Cores.Workflow.Witnesses.UnreadReturn",
    ],
    "Cores.Workflow.Faults.GateWaits": [
        "Cores.Workflow.LackingRules",
    ],
    "Cores.Workflow.Faults.HandOffKeepsWait": [
        "Cores.Workflow.HandOffEndsWait",
    ],
    "Cores.Workflow.Faults.HandOffOpensRun": [
        "Cores.Workflow.StartRunOnce",
    ],
    "Cores.Workflow.Faults.HeadsUnrecorded": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.HeldReleaseEarly": [
        "Cores.Workflow.HeldRelease",
    ],
    "Cores.Workflow.Faults.KeptStartsBare": [
        "Cores.Workflow.VersionRules",
    ],
    "Cores.Workflow.Faults.L15": [
        "Cores.Workflow.C5",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.LackingNamesNothing": [
        "Cores.Workflow.Main9982Rules",
        "Cores.Workflow.Witnesses.Main9982",
    ],
    "Cores.Workflow.Faults.LackingWaits": [
        "Cores.Workflow.LackingRules",
    ],
    "Cores.Workflow.Faults.LateCloseCleared": [
        "Cores.Workflow.Faults.StaleEvidenceStalls",
        "Cores.Workflow.MergerNoPullRules",
        "Cores.Workflow.OwnPullChange",
    ],
    "Cores.Workflow.Faults.LateMergeCleared": [
        "Cores.Workflow.Faults.LateCloseCleared",
    ],
    "Cores.Workflow.Faults.LateReportJoinWait": [
        "Cores.Workflow.JoinWaitingRules",
    ],
    "Cores.Workflow.Faults.LateReportTaken": [
        "Cores.Workflow.AttestRules",
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Faults.LateReviewAnyTask": [
        "Cores.Workflow.CaseRules",
    ],
    "Cores.Workflow.Faults.LaterStartsKept": [
        "Cores.Workflow.VersionRules",
    ],
    "Cores.Workflow.Faults.MergeAtClosedPull": [
        "Cores.Workflow.Faults.StaleEvidenceStalls",
        "Cores.Workflow.MergerNoPullRules",
    ],
    "Cores.Workflow.Faults.MergeMissingWaits": [
        "Cores.Workflow.Faults.StaleEvidenceStalls",
        "Cores.Workflow.GateLackRules",
        "Cores.Workflow.PullHeadRules",
    ],
    "Cores.Workflow.Faults.MergeOnMainOwesMerger": [
        "Cores.Workflow.MergeOnMainRules",
    ],
    "Cores.Workflow.Faults.MergePullIgnored": [
        "Cores.Workflow.MergePullRules",
    ],
    "Cores.Workflow.Faults.MergedGateReads": [
        "Cores.Workflow.Main9982Rules",
        "Cores.Workflow.Witnesses.Main9982",
    ],
    "Cores.Workflow.Faults.MergedGateUnloaded": [
        "Cores.Workflow.MergedGate",
        "Cores.Workflow.Witnesses.MergedGate",
    ],
    "Cores.Workflow.Faults.MergedGateWaits": [
        "Cores.Workflow.MergedGate",
        "Cores.Workflow.Witnesses.MergedGate",
    ],
    "Cores.Workflow.Faults.MergedHeadProves": [
        "Cores.Workflow.OwnHeadRead",
        "Cores.Workflow.Witnesses.OwnHeadRead",
    ],
    "Cores.Workflow.Faults.MergedHeld": [
        "Cores.Workflow.HeldCompletion",
    ],
    "Cores.Workflow.Faults.MergedInputTold": [
        "Cores.Workflow.Main9982Rules",
        "Cores.Workflow.Witnesses.Main9982",
    ],
    "Cores.Workflow.Faults.MergedRejection": [
        "Cores.Workflow.MergedRejectionRules",
    ],
    "Cores.Workflow.Faults.MergedReturns": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.MergedSentBack": [
        "Cores.Workflow.Faults.OnMainOutside",
        "Cores.Workflow.MergedNeverBackStep",
    ],
    "Cores.Workflow.Faults.MergedStands": [
        "Cores.Workflow.Proofs",
        "Cores.Workflow.PullRequestRules",
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.Faults.MootAnyBy": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.MootUnentered": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.NoPullRefused": [
        "Cores.Workflow.HeldCompletion",
    ],
    "Cores.Workflow.Faults.OnMainHolds": [
        "Cores.Workflow.LackingRules",
    ],
    "Cores.Workflow.Faults.OnMainOutside": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.OnMainRefusalSpends": [
        "Cores.Workflow.Witnesses.RevokeInputs",
    ],
    "Cores.Workflow.Faults.OnMainStaleJoinSkips": [
        "Cores.Workflow.OnMainRejoin",
    ],
    "Cores.Workflow.Faults.OpenOnResend": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.OpenTwice": [
        "Cores.Workflow.HandOffEndsWait",
    ],
    "Cores.Workflow.Faults.OweAgain": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.OwedKeepsWait": [
        "Cores.Workflow.HandOffEndsWait",
    ],
    "Cores.Workflow.Faults.ProgressAttesterUnreadWaits": [
        "Cores.Workflow.ProgressStated",
    ],
    "Cores.Workflow.Faults.ProgressGateUnreadWaits": [
        "Cores.Workflow.ProgressStated",
    ],
    "Cores.Workflow.Faults.ProgressLackingWaits": [
        "Cores.Workflow.ProgressStated",
    ],
    "Cores.Workflow.Faults.ProgressLinkedRejection": [
        "Cores.Workflow.ProgressStated",
    ],
    "Cores.Workflow.Faults.ProgressMergedGateWaits": [
        "Cores.Workflow.ProgressStated",
    ],
    "Cores.Workflow.Faults.ProgressPullCleared": [
        "Cores.Workflow.Faults.ProgressTreeClearStall",
        "Cores.Workflow.ProgressCloseCx",
        "Cores.Workflow.ProgressKeptAll",
    ],
    "Cores.Workflow.Faults.ProgressReadmitOwes": [
        "Cores.Workflow.ProgressClose",
    ],
    "Cores.Workflow.Faults.ProgressReplanBeyond": [
        "Cores.Workflow.ProgressPullKept",
    ],
    "Cores.Workflow.Faults.ProgressReplanRow": [
        "Cores.Workflow.ProgressPullKept",
    ],
    "Cores.Workflow.Faults.ProgressTreeClearStall": [
        "Cores.Workflow.Faults.ProgressReadmitOwes",
    ],
    "Cores.Workflow.Faults.ProgressUnreadWaits": [
        "Cores.Workflow.ProgressStated",
    ],
    "Cores.Workflow.Faults.ProgressVersionOverEnded": [
        "Cores.Workflow.Witnesses.HeadsRoutes",
    ],
    "Cores.Workflow.Faults.ProgressWaitingOnMain": [
        "Cores.Workflow.ProgressHeads",
    ],
    "Cores.Workflow.Faults.PullMovedStays": [
        "Cores.Workflow.Witnesses.PullHead",
    ],
    "Cores.Workflow.Faults.PullRequestIgnored": [
        "Cores.Workflow.PullRequestRules",
    ],
    "Cores.Workflow.Faults.QueueReversed": [
        "Cores.Workflow.C5Points",
        "Cores.Workflow.C5Starts",
    ],
    "Cores.Workflow.Faults.ReadAnswersUncompared": [
        "Cores.Workflow.Main9982Rules",
        "Cores.Workflow.Witnesses.Main9982",
    ],
    "Cores.Workflow.Faults.ReadDigestStale": [
        "Cores.Workflow.Main9982Rules",
        "Cores.Workflow.Witnesses.Main9982",
    ],
    "Cores.Workflow.Faults.RefusalReceipt": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.ReleaseKeepsOwed": [
        "Cores.Workflow.C5Settle",
    ],
    "Cores.Workflow.Faults.ReportRefusedM3": [
        "Cores.Workflow.Progress",
        "Cores.Workflow.Witnesses.ReportRefusals",
    ],
    "Cores.Workflow.Faults.RerunGuard": [
        "Cores.Workflow.Faults.FinishedAttesterUncovered",
    ],
    "Cores.Workflow.Faults.RerunLater": [
        "Cores.Workflow.Faults.RerunGuard",
    ],
    "Cores.Workflow.Faults.RerunWithdrawsOwe": [
        "Cores.Workflow.SettleRerun",
    ],
    "Cores.Workflow.Faults.ResetAllocator": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.RestartMoots": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.RetroAtNoAct": [
        "Cores.Workflow.ProgressReportOpen",
        "Cores.Workflow.RetroStart",
    ],
    "Cores.Workflow.Faults.RetroBesideMerge": [
        "Cores.Workflow.Faults.ProgressPullCleared",
        "Cores.Workflow.Faults.ProgressReadmitOwes",
        "Cores.Workflow.ProgressFinal",
        "Cores.Workflow.RetroStart",
    ],
    "Cores.Workflow.Faults.ReturnOweFailure": [
        "Cores.Workflow.ProofsReturn",
    ],
    "Cores.Workflow.Faults.ReturnRetroOpen": [
        "Cores.Workflow.RetroStart",
    ],
    "Cores.Workflow.Faults.ReviewModelSol": [
        "Cores.Workflow.Faults.ReviewReturnSol",
    ],
    "Cores.Workflow.Faults.ReviewOnMainWaits": [
        "Cores.Workflow.ReviewHandler",
    ],
    "Cores.Workflow.Faults.ReviewReportRefused": [
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.Faults.ReviewReturnExactRefused": [
        "Cores.Workflow.Faults.ReviewReturnSol",
        "Cores.Workflow.Rows.ReturnWhole",
    ],
    "Cores.Workflow.Faults.ReviewReturnRefused": [
        "Cores.Workflow.Faults.ReviewReturnSol",
        "Cores.Workflow.Rows.ReturnWhole",
    ],
    "Cores.Workflow.Faults.ReviewReturnRefused2": [
        "Cores.Workflow.Faults.ReviewReturnWholeSol",
    ],
    "Cores.Workflow.Faults.ReviewReturnSol": [
        "Cores.Workflow.Rows.Fixtures",
        "Cores.Workflow.Rows.ReturnRule",
    ],
    "Cores.Workflow.Faults.ReviewReturnWholeSol": [
        "Cores.Workflow.Faults.ReviewReturnSol",
        "Cores.Workflow.Rows.ReturnWhole",
    ],
    "Cores.Workflow.Faults.RevokeLoop": [
        "Cores.Workflow.Witnesses.RevokeInputs",
    ],
    "Cores.Workflow.Faults.RevokeOnMain": [
        "Cores.Workflow.Witnesses.RevokeInputs",
    ],
    "Cores.Workflow.Faults.RevokeWaitKeepsOwed": [
        "Cores.Workflow.Faults.AttestWaitKeepsOwed",
        "Cores.Workflow.Witnesses.RevokeInputs",
    ],
    "Cores.Workflow.Faults.RoundStuckOpened": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.RunEndLeavesOwed": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.RunEndOwnEnds": [
        "Cores.Workflow.SettleRules",
    ],
    "Cores.Workflow.Faults.SettleGateFaults": [
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.Faults.SettleLeavesComplete": [
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.Faults.SettleReleaseFirst": [
        "Cores.Workflow.SettlePasses",
    ],
    "Cores.Workflow.Faults.SettleStartOpens": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.SettleStartRetro": [
        "Cores.Workflow.SettleRules",
    ],
    "Cores.Workflow.Faults.SiblingHeadsWait": [
        "Cores.Workflow.AttestHeadScope",
        "Cores.Workflow.Witnesses.SiblingTesters",
    ],
    "Cores.Workflow.Faults.SignOffBeforeJoin": [
        "Cores.Workflow.Faults.SignOffRefused",
    ],
    "Cores.Workflow.Faults.SignOffRefused": [
        "Cores.Workflow.SignOffRules",
    ],
    "Cores.Workflow.Faults.SilentAnswers": [
        "Cores.Workflow.C5Answers",
    ],
    "Cores.Workflow.Faults.SilentRound": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.StaleDropsStarts": [
        "Cores.Workflow.C5Answers",
    ],
    "Cores.Workflow.Faults.StaleEntryReowes": [
        "Cores.Workflow.StartAgentStep",
    ],
    "Cores.Workflow.Faults.StaleEvidenceStalls": [
        "Cores.Workflow.StaleEvidenceRules",
    ],
    "Cores.Workflow.Faults.StaleJoinUnrejoined": [
        "Cores.Workflow.Witnesses.SettleAgain",
    ],
    "Cores.Workflow.Faults.StartAlwaysWaits": [
        "Cores.Workflow.C5Answers",
        "Cores.Workflow.StartHandedOff",
    ],
    "Cores.Workflow.Faults.StartMootUnwithdrawn": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.StartPointClosesOther": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.StartWhileBusy": [
        "Cores.Workflow.HandOffEndsWait",
    ],
    "Cores.Workflow.Faults.UnreadJoinUnready": [
        "Cores.Workflow.Main9982Rules",
        "Cores.Workflow.Witnesses.Main9982",
    ],
    "Cores.Workflow.Faults.UnreadWaits": [
        "Cores.Workflow.UnreadRules",
        "Cores.Workflow.Witnesses.UnreadReturn",
    ],
    "Cores.Workflow.Faults.VersionStartsEnded": [
        "Cores.Workflow.VersionRules",
    ],
    "Cores.Workflow.Faults.WorkPointCloses": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.WorkUnstoodWaits": [
        "Cores.Workflow.Proofs",
        "Cores.Workflow.ReviewHandler",
        "Cores.Workflow.WorkUnstoodRules",
    ],
    "Cores.Workflow.FirstJoinRules": [
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.GateLackRules": [
        "Cores.Workflow.GateUnreadRules",
    ],
    "Cores.Workflow.GateRules": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.GateUnreadRules": [
        "Cores.Workflow.UnreadRules",
    ],
    "Cores.Workflow.GoText": [
        "Cores.Workflow.Types",
    ],
    "Cores.Workflow.HandOffEndsWait": [
        "Cores.Workflow.C5Answers",
        "Cores.Workflow.StartAgentExclusive",
        "Cores.Workflow.StartOneDecider",
    ],
    "Cores.Workflow.HeadsWalk": [
        "Cores.Workflow.DoneOnlyWalk",
        "Cores.Workflow.RerunDone",
    ],
    "Cores.Workflow.Held": [
        "Cores.Workflow.Stepping",
    ],
    "Cores.Workflow.HeldCompletion": [
        "Cores.Workflow.JoinWaitingRules",
        "Cores.Workflow.Proofs",
        "Cores.Workflow.PullRequestRules",
    ],
    "Cores.Workflow.HeldRelease": [
        "Cores.Workflow.StartAgentRelease",
    ],
    "Cores.Workflow.JoinWaitingRules": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.LackingOnce": [
        "Cores.Workflow.DoneOnlyWalk",
        "Cores.Workflow.LackingRules",
        "Cores.Workflow.RejoinMono",
        "Cores.Workflow.SettleKeeps",
    ],
    "Cores.Workflow.LackingRules": [
        "Cores.Workflow.OwnHeadRead",
        "Cores.Workflow.Rows.Inputs",
    ],
    "Cores.Workflow.Link": [
        "Cores.Workflow.Codec",
        "Cores.Workflow.Faults.Compare",
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Main9982Rules": [
        "Cores.Workflow.ProofsReturn",
        "Cores.Workflow.UnreadRules",
    ],
    "Cores.Workflow.MainGateRules": [
        "Cores.Workflow.MergedGate",
        "Cores.Workflow.StaleEvidenceRules",
        "Cores.Workflow.Witnesses.Main9982",
    ],
    "Cores.Workflow.MergeOnMainRules": [
        "Cores.Workflow.Proofs",
        "Cores.Workflow.Witnesses.OwnHeadRead",
    ],
    "Cores.Workflow.MergePullRules": [
        "Cores.Workflow.C5",
        "Cores.Workflow.PullRequestRules",
    ],
    "Cores.Workflow.MergedGate": [
        "Cores.Workflow.LackingRules",
        "Cores.Workflow.Rows.EnterExact",
    ],
    "Cores.Workflow.MergedNeverBack": [
        "Cores.Workflow.AttestRules",
        "Cores.Workflow.ProofsBase",
        "Cores.Workflow.Rows.Inputs",
    ],
    "Cores.Workflow.MergedNeverBackReport": [
        "Cores.Workflow.MergedNeverBack",
        "Cores.Workflow.MergedNeverBackWalk",
    ],
    "Cores.Workflow.MergedNeverBackStep": [
        "Cores.Workflow.AwaitAgentRepeat",
        "Cores.Workflow.MergedNeverBackReport",
    ],
    "Cores.Workflow.MergedNeverBackWalk": [
        "Cores.Workflow.C5",
        "Cores.Workflow.GateRules",
        "Cores.Workflow.ProofsAttest",
        "Cores.Workflow.RerunDone",
        "Cores.Workflow.Rows.Inputs",
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.MergedRejectionRules": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Merger": [
        "Cores.Workflow.Stepping",
    ],
    "Cores.Workflow.MergerNoPullRules": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.OnMainRejoin": [
        "Cores.Workflow.StaleEvidenceRules",
    ],
    "Cores.Workflow.OnMainRerun": [
        "Cores.Workflow.StaleEvidenceRules",
    ],
    "Cores.Workflow.OutOfWorkflowFrame": [
        "Cores.Workflow.Fact",
        "Cores.Workflow.StartRunFrame",
    ],
    "Cores.Workflow.OwnHeadRead": [
        "Cores.Workflow.SettleAttest",
        "Cores.Workflow.Witnesses.OwnHeadRead",
    ],
    "Cores.Workflow.OwnPullChange": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Progress": [
        "Cores.Workflow.ProofsBase",
        "Cores.Workflow.Rows.Inputs",
        "Cores.Workflow.RunsCurrent",
    ],
    "Cores.Workflow.ProgressAttestPass": [
        "Cores.Workflow.ProgressEntryAttest",
        "Cores.Workflow.ProgressEntryMoves",
        "Cores.Workflow.ProofsSettle",
    ],
    "Cores.Workflow.ProgressAvailable": [
        "Cores.Workflow.ProgressEvents",
    ],
    "Cores.Workflow.ProgressClose": [
        "Cores.Workflow.C5Frames",
        "Cores.Workflow.Progress",
        "Cores.Workflow.ProgressReportOpen",
        "Cores.Workflow.Rows.InputsOf",
    ],
    "Cores.Workflow.ProgressCloseActs": [
        "Cores.Workflow.ProgressCloseWhole",
        "Cores.Workflow.ProgressHolds",
    ],
    "Cores.Workflow.ProgressCloseAvail": [
        "Cores.Workflow.C5",
        "Cores.Workflow.EntryZeroRuns",
        "Cores.Workflow.ProgressClose",
        "Cores.Workflow.ProofsReturn",
        "Cores.Workflow.ProofsSettle",
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.ProgressCloseCx": [
        "Cores.Workflow.ProgressClose",
        "Cores.Workflow.ProgressKept",
        "Cores.Workflow.ProgressReportOpen",
        "Cores.Workflow.ProgressWhole",
    ],
    "Cores.Workflow.ProgressCloseCx2": [
        "Cores.Workflow.ProgressClose",
        "Cores.Workflow.ProgressKept",
        "Cores.Workflow.ProgressWhole",
    ],
    "Cores.Workflow.ProgressCloseCx3": [
        "Cores.Workflow.ProgressCloseCx",
    ],
    "Cores.Workflow.ProgressCloseLacking": [
        "Cores.Workflow.C5",
        "Cores.Workflow.GateRules",
        "Cores.Workflow.ProgressAttestPass",
        "Cores.Workflow.ProgressClose",
        "Cores.Workflow.ProgressSettle",
        "Cores.Workflow.ProofsReturn",
        "Cores.Workflow.ProofsSettle",
        "Cores.Workflow.Rows.EnterExact",
        "Cores.Workflow.SettleFixpoint",
    ],
    "Cores.Workflow.ProgressCloseRead": [
        "Cores.Workflow.ProgressCloseLacking",
    ],
    "Cores.Workflow.ProgressCloseRoute": [
        "Cores.Workflow.ProgressCloseCx",
        "Cores.Workflow.ProgressFact",
    ],
    "Cores.Workflow.ProgressCloseSettle": [
        "Cores.Workflow.AttestHeadScope",
        "Cores.Workflow.ProgressCloseRead",
        "Cores.Workflow.ProgressKept",
    ],
    "Cores.Workflow.ProgressCloseWhole": [
        "Cores.Workflow.AwaitAgentRepeat",
        "Cores.Workflow.ProgressCloseAvail",
        "Cores.Workflow.ProgressCloseSettle",
        "Cores.Workflow.ProgressEventsWhole",
        "Cores.Workflow.ProgressHeldBlocked",
        "Cores.Workflow.ProgressWhole",
        "Cores.Workflow.ProgressWrites",
        "Cores.Workflow.StartRunFrame",
    ],
    "Cores.Workflow.ProgressEntry": [
        "Cores.Workflow.C5Frames",
        "Cores.Workflow.C5Queue",
        "Cores.Workflow.Progress",
        "Cores.Workflow.Proofs",
        "Cores.Workflow.ProofsSettle",
    ],
    "Cores.Workflow.ProgressEntryAttest": [
        "Cores.Workflow.ProgressEntry",
    ],
    "Cores.Workflow.ProgressEntryMoves": [
        "Cores.Workflow.ProgressEntryAttest",
    ],
    "Cores.Workflow.ProgressEvents": [
        "Cores.Workflow.C5",
        "Cores.Workflow.ProgressSettle",
    ],
    "Cores.Workflow.ProgressEventsFindings": [
        "Cores.Workflow.Progress",
    ],
    "Cores.Workflow.ProgressEventsWhole": [
        "Cores.Workflow.ProgressAttestPass",
        "Cores.Workflow.ProgressAvailable",
        "Cores.Workflow.ProgressEntryMoves",
    ],
    "Cores.Workflow.ProgressFact": [
        "Cores.Workflow.ProgressCloseWhole",
        "Cores.Workflow.ProgressStated",
        "Cores.Workflow.ProgressWhole",
        "Cores.Workflow.ProgressWrites",
    ],
    "Cores.Workflow.ProgressFinal": [
        "Cores.Workflow.ProgressEventsWhole",
        "Cores.Workflow.ProgressFact",
        "Cores.Workflow.ProgressReport",
    ],
    "Cores.Workflow.ProgressHeads": [
        "Cores.Workflow.C5Queue",
        "Cores.Workflow.DoneOnlyStep",
        "Cores.Workflow.Faults.HeadsUnrecorded",
        "Cores.Workflow.OutOfWorkflowFrame",
        "Cores.Workflow.ProgressClose",
        "Cores.Workflow.ProofsSettle",
        "Cores.Workflow.Rows.InputsOf",
        "Cores.Workflow.Rows.LastImpl",
    ],
    "Cores.Workflow.ProgressHeldBlocked": [
        "Cores.Workflow.ProgressRelease2",
    ],
    "Cores.Workflow.ProgressHeldBridge": [
        "Cores.Workflow.HeldRelease",
        "Cores.Workflow.ProgressCloseWhole",
        "Cores.Workflow.ProgressHeldChain",
    ],
    "Cores.Workflow.ProgressHeldChain": [
        "Cores.Workflow.ProgressClose",
        "Cores.Workflow.ProgressHolds",
        "Cores.Workflow.ProgressKept",
    ],
    "Cores.Workflow.ProgressHolds": [
        "Cores.Workflow.ProgressWrites",
    ],
    "Cores.Workflow.ProgressJoinedHead": [
        "Cores.Workflow.FirstJoinRules",
        "Cores.Workflow.ProgressHeads",
    ],
    "Cores.Workflow.ProgressJoinedHeadEvents": [
        "Cores.Workflow.ProgressJoinedHeadWalk",
    ],
    "Cores.Workflow.ProgressJoinedHeadWalk": [
        "Cores.Workflow.OutOfWorkflowFrame",
        "Cores.Workflow.OwnHeadRead",
        "Cores.Workflow.ProgressJoinedHead",
        "Cores.Workflow.ProgressPassedNoMerge",
        "Cores.Workflow.ProgressReportFrame",
        "Cores.Workflow.ProgressSelfCoveredStep5",
        "Cores.Workflow.StaleEvidenceOnce",
    ],
    "Cores.Workflow.ProgressJoinedHeadWrites": [
        "Cores.Workflow.EntryZeroRuns",
        "Cores.Workflow.MergedNeverBackStep",
        "Cores.Workflow.ProgressJoinedHeadEvents",
        "Cores.Workflow.ProgressSelfCoveredStep11",
        "Cores.Workflow.ProgressWrites",
        "Cores.Workflow.RetroStart",
    ],
    "Cores.Workflow.ProgressKept": [
        "Cores.Workflow.ProgressPassHead",
        "Cores.Workflow.ProgressPassedNoMerge",
    ],
    "Cores.Workflow.ProgressKeptAll": [
        "Cores.Workflow.ProgressHeads",
        "Cores.Workflow.ProgressJoinedHeadWrites",
        "Cores.Workflow.ProgressKept",
        "Cores.Workflow.ProgressPullKeptFact",
        "Cores.Workflow.ProgressSelfCoveredStep9",
    ],
    "Cores.Workflow.ProgressPassHead": [
        "Cores.Workflow.AwaitAgentRepeat",
        "Cores.Workflow.CoverSpec",
        "Cores.Workflow.Progress",
        "Cores.Workflow.SettleRules",
    ],
    "Cores.Workflow.ProgressPassedNoMerge": [
        "Cores.Workflow.DoneOnlyStep",
        "Cores.Workflow.Progress",
    ],
    "Cores.Workflow.ProgressPullKept": [
        "Cores.Workflow.ProgressClose",
        "Cores.Workflow.ProgressHeads",
        "Cores.Workflow.ProgressPassedNoMerge",
    ],
    "Cores.Workflow.ProgressPullKeptEngine": [
        "Cores.Workflow.ProgressPullKeptStep",
    ],
    "Cores.Workflow.ProgressPullKeptFact": [
        "Cores.Workflow.ProgressPullKeptWrite",
    ],
    "Cores.Workflow.ProgressPullKeptReport": [
        "Cores.Workflow.CaseRules",
        "Cores.Workflow.ProgressPullKeptWalk",
    ],
    "Cores.Workflow.ProgressPullKeptStep": [
        "Cores.Workflow.ProgressPullKeptReport",
        "Cores.Workflow.StartRunFrame",
    ],
    "Cores.Workflow.ProgressPullKeptWalk": [
        "Cores.Workflow.ProgressHeads",
        "Cores.Workflow.ProgressPullKept",
        "Cores.Workflow.Rows.EnterExact",
    ],
    "Cores.Workflow.ProgressPullKeptWrite": [
        "Cores.Workflow.ProgressPullKeptEngine",
        "Cores.Workflow.ProgressWrites",
    ],
    "Cores.Workflow.ProgressRelease": [
        "Cores.Workflow.C5Queue",
        "Cores.Workflow.LackingOnce",
        "Cores.Workflow.OwnHeadRead",
        "Cores.Workflow.ProgressJoinedHead",
        "Cores.Workflow.ProgressRelease2",
        "Cores.Workflow.ReportRuleSettle",
    ],
    "Cores.Workflow.ProgressRelease2": [
        "Cores.Workflow.AgentWaitRules",
        "Cores.Workflow.C5Frames",
        "Cores.Workflow.Progress",
        "Cores.Workflow.ProgressCloseAvail",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.ProgressReport": [
        "Cores.Workflow.C5",
        "Cores.Workflow.ProgressAttestPass",
        "Cores.Workflow.ProgressReportFrame",
        "Cores.Workflow.ProgressReportRound",
        "Cores.Workflow.ProgressReportTaken",
    ],
    "Cores.Workflow.ProgressReportFrame": [
        "Cores.Workflow.C5Reach",
    ],
    "Cores.Workflow.ProgressReportOpen": [
        "Cores.Workflow.C5Frames",
        "Cores.Workflow.Progress",
        "Cores.Workflow.Proofs",
        "Cores.Workflow.RunsCurrent",
    ],
    "Cores.Workflow.ProgressReportRound": [
        "Cores.Workflow.ProgressEntryMoves",
    ],
    "Cores.Workflow.ProgressReportStill": [
        "Cores.Workflow.C5Reach",
    ],
    "Cores.Workflow.ProgressReportTaken": [
        "Cores.Workflow.ProgressReportStill",
    ],
    "Cores.Workflow.ProgressSelfCovered": [
        "Cores.Workflow.DoneOnly",
        "Cores.Workflow.ProgressCloseCx3",
    ],
    "Cores.Workflow.ProgressSelfCoveredStep": [
        "Cores.Workflow.AgentWaitRules",
        "Cores.Workflow.AwaitAgentRepeat",
        "Cores.Workflow.C5Frames",
        "Cores.Workflow.C5Queue",
        "Cores.Workflow.DoneOnlyWalk",
        "Cores.Workflow.LackingOnce",
        "Cores.Workflow.MainGateRules",
        "Cores.Workflow.Progress",
        "Cores.Workflow.ProgressCloseAvail",
        "Cores.Workflow.Proofs",
        "Cores.Workflow.ReportRuleSettle",
        "Cores.Workflow.ReviewHandler",
        "Cores.Workflow.SettleRules",
    ],
    "Cores.Workflow.ProgressSelfCoveredStep10": [
        "Cores.Workflow.ProgressSelfCovered",
        "Cores.Workflow.ProgressSelfCoveredStep9",
    ],
    "Cores.Workflow.ProgressSelfCoveredStep11": [
        "Cores.Workflow.Progress",
        "Cores.Workflow.ProgressSelfCoveredStep8",
    ],
    "Cores.Workflow.ProgressSelfCoveredStep2": [
        "Cores.Workflow.ProgressSelfCoveredStep",
    ],
    "Cores.Workflow.ProgressSelfCoveredStep3": [
        "Cores.Workflow.ProgressSelfCoveredStep2",
    ],
    "Cores.Workflow.ProgressSelfCoveredStep4": [
        "Cores.Workflow.ProgressSelfCoveredStep3",
    ],
    "Cores.Workflow.ProgressSelfCoveredStep5": [
        "Cores.Workflow.ProgressSelfCoveredStep4",
    ],
    "Cores.Workflow.ProgressSelfCoveredStep6": [
        "Cores.Workflow.ProgressReportFrame",
        "Cores.Workflow.ProgressSelfCoveredStep5",
    ],
    "Cores.Workflow.ProgressSelfCoveredStep7": [
        "Cores.Workflow.ProgressSelfCoveredStep6",
    ],
    "Cores.Workflow.ProgressSelfCoveredStep8": [
        "Cores.Workflow.Progress",
        "Cores.Workflow.ProgressSelfCoveredStep7",
    ],
    "Cores.Workflow.ProgressSelfCoveredStep9": [
        "Cores.Workflow.ProgressClose",
        "Cores.Workflow.ProgressSelfCoveredStep11",
    ],
    "Cores.Workflow.ProgressSettle": [
        "Cores.Workflow.ProgressEntryMoves",
        "Cores.Workflow.ProofsReturn",
        "Cores.Workflow.Rows.LastImpl",
        "Cores.Workflow.SettleKeeps",
    ],
    "Cores.Workflow.ProgressStated": [
        "Cores.Workflow.Progress",
        "Cores.Workflow.ProgressClose",
        "Cores.Workflow.ProgressKeptAll",
    ],
    "Cores.Workflow.ProgressWhole": [
        "Cores.Workflow.Progress",
    ],
    "Cores.Workflow.ProgressWrites": [
        "Cores.Workflow.ProgressKept",
        "Cores.Workflow.ProgressReportRound",
    ],
    "Cores.Workflow.Proofs": [
        "Cores.Workflow.AgentWaitRules",
        "Cores.Workflow.C5",
        "Cores.Workflow.CaseRules",
        "Cores.Workflow.GateRules",
        "Cores.Workflow.ProofsBase",
        "Cores.Workflow.ProofsReturn",
        "Cores.Workflow.ProofsSettle",
        "Cores.Workflow.RoundRules",
    ],
    "Cores.Workflow.ProofsAttest": [
        "Cores.Workflow.ProofsBase",
    ],
    "Cores.Workflow.ProofsBase": [
        "Cores.Workflow.AttestRules",
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.ProofsReturn": [
        "Cores.Workflow.ProofsAttest",
    ],
    "Cores.Workflow.ProofsSettle": [
        "Cores.Workflow.ProofsAttest",
        "Cores.Workflow.ProofsBase",
        "Cores.Workflow.SettleRepeat",
    ],
    "Cores.Workflow.PullHeadRules": [
        "Cores.Workflow.SettleAttest",
        "Cores.Workflow.SettlePasses",
        "Cores.Workflow.UnreadRules",
    ],
    "Cores.Workflow.PullRequestMergeWitness": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.PullRequestRules": [
        "Cores.Workflow.CaseRules",
    ],
    "Cores.Workflow.RejoinMono": [
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.ReportRuleSettle": [
        "Cores.Workflow.Proofs",
        "Cores.Workflow.SettleFixpoint",
    ],
    "Cores.Workflow.ReportSameRun": [
        "Cores.Workflow.C5Frames",
        "Cores.Workflow.CaseRules",
        "Cores.Workflow.Progress",
        "Cores.Workflow.Rows.InputsOf",
    ],
    "Cores.Workflow.RerunDone": [
        "Cores.Workflow.SettleKeeps",
        "Cores.Workflow.SettleStill",
        "Cores.Workflow.SettleWaits",
    ],
    "Cores.Workflow.RetroStart": [
        "Cores.Workflow.C5Frames",
        "Cores.Workflow.Progress",
    ],
    "Cores.Workflow.Review": [
        "Cores.Workflow.Attest",
        "Cores.Workflow.Held",
    ],
    "Cores.Workflow.ReviewHandler": [
        "Cores.Workflow.GateRules",
    ],
    "Cores.Workflow.RevokeRules": [
        "Cores.Workflow.Rows.Inputs",
        "Cores.Workflow.SettleAttest",
        "Cores.Workflow.StartAgentRelease",
    ],
    "Cores.Workflow.RoundRules": [
        "Cores.Workflow.Review",
    ],
    "Cores.Workflow.Rows.Effects": [
        "Cores.Workflow.Rows.Frame",
    ],
    "Cores.Workflow.Rows.EnterExact": [
        "Cores.Workflow.Rows.Inputs",
        "Cores.Workflow.Rows.OpenSpec",
    ],
    "Cores.Workflow.Rows.EnterFields": [
        "Cores.Workflow.Rows.Frame",
    ],
    "Cores.Workflow.Rows.Fixtures": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Rows.Frame": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Rows.Inputs": [
        "Cores.Workflow.Rows.EnterFields",
        "Cores.Workflow.Rows.LastImpl",
        "Cores.Workflow.Rows.StartsExact",
    ],
    "Cores.Workflow.Rows.InputsOf": [
        "Cores.Workflow.Rows.Inputs",
    ],
    "Cores.Workflow.Rows.LastImpl": [
        "Cores.Workflow.Rows.Return",
    ],
    "Cores.Workflow.Rows.OpenSpec": [
        "Cores.Workflow.Rows.StartsExact",
    ],
    "Cores.Workflow.Rows.Return": [
        "Cores.Workflow.Rows.Frame",
    ],
    "Cores.Workflow.Rows.ReturnRule": [
        "Cores.Workflow.Rows.InputsOf",
    ],
    "Cores.Workflow.Rows.ReturnWhole": [
        "Cores.Workflow.Rows.EnterExact",
        "Cores.Workflow.Rows.OpenSpec",
        "Cores.Workflow.Rows.ReturnRule",
        "Cores.Workflow.Rows.StartsExact",
    ],
    "Cores.Workflow.Rows.StartsExact": [
        "Cores.Workflow.Rows.Effects",
    ],
    "Cores.Workflow.RunsCurrent": [
        "Cores.Workflow.Fact",
    ],
    "Cores.Workflow.RunsCurrentFindings": [
        "Cores.Workflow.Progress",
    ],
    "Cores.Workflow.SettleAttest": [
        "Cores.Workflow.CoverSpec",
        "Cores.Workflow.GateRules",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.SettleDetermined": [
        "Cores.Workflow.SettlePasses",
    ],
    "Cores.Workflow.SettleFixpoint": [
        "Cores.Workflow.RerunDone",
        "Cores.Workflow.SettleKeeps",
        "Cores.Workflow.SettleStill",
        "Cores.Workflow.SettleWaits",
    ],
    "Cores.Workflow.SettleKeeps": [
        "Cores.Workflow.SettleRules",
    ],
    "Cores.Workflow.SettlePasses": [
        "Cores.Workflow.SettleAttest",
        "Cores.Workflow.SettleFixpoint",
        "Cores.Workflow.SettleKeeps",
    ],
    "Cores.Workflow.SettleRepeat": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.SettleRerun": [
        "Cores.Workflow.C5",
        "Cores.Workflow.SettleRules",
    ],
    "Cores.Workflow.SettleRules": [
        "Cores.Workflow.AgentWaitRules",
        "Cores.Workflow.ProofsSettle",
    ],
    "Cores.Workflow.SettleStill": [
        "Cores.Workflow.RejoinMono",
    ],
    "Cores.Workflow.SettleWaits": [
        "Cores.Workflow.ProofsSettle",
        "Cores.Workflow.Rows.EnterFields",
    ],
    "Cores.Workflow.SignOffRules": [
        "Cores.Workflow.HeadsWalk",
    ],
    "Cores.Workflow.StaleEvidenceOnce": [
        "Cores.Workflow.EvidenceSortedStep",
        "Cores.Workflow.HeadsWalk",
        "Cores.Workflow.StaleEvidenceRules",
    ],
    "Cores.Workflow.StaleEvidenceRules": [
        "Cores.Workflow.SettleAttest",
        "Cores.Workflow.SettleFixpoint",
    ],
    "Cores.Workflow.StaleInputOnMain": [
        "Cores.Workflow.DoneOnly",
        "Cores.Workflow.StaleEvidenceRules",
    ],
    "Cores.Workflow.StartAgentExclusive": [
        "Cores.Workflow.C5Queue",
        "Cores.Workflow.StartOneDecider",
    ],
    "Cores.Workflow.StartAgentMove": [
        "Cores.Workflow.StartAgentStep",
    ],
    "Cores.Workflow.StartAgentRelease": [
        "Cores.Workflow.StartAgentMove",
        "Cores.Workflow.StartAgentSettle",
    ],
    "Cores.Workflow.StartAgentReport": [
        "Cores.Workflow.StartAgentMove",
        "Cores.Workflow.StartAgentSettle",
    ],
    "Cores.Workflow.StartAgentSettle": [
        "Cores.Workflow.StartAgentMove",
    ],
    "Cores.Workflow.StartAgentStep": [
        "Cores.Workflow.StartAgentExclusive",
    ],
    "Cores.Workflow.StartAgentWhole": [
        "Cores.Workflow.StartAgentRelease",
        "Cores.Workflow.StartAgentReport",
    ],
    "Cores.Workflow.StartHandedOff": [
        "Cores.Workflow.AwaitAgentRepeat",
    ],
    "Cores.Workflow.StartOneDecider": [
        "Cores.Workflow.StartHandedOff",
    ],
    "Cores.Workflow.StartRunFrame": [
        "Cores.Workflow.C5Settle",
        "Cores.Workflow.SettleRules",
        "Cores.Workflow.StartOneDecider",
    ],
    "Cores.Workflow.StartRunOnce": [
        "Cores.Workflow.Rows.StartsExact",
        "Cores.Workflow.StartRunFrame",
    ],
    "Cores.Workflow.Step": [
        "Cores.Workflow.Merger",
        "Cores.Workflow.Techread",
        "Cores.Workflow.Tree",
    ],
    "Cores.Workflow.Stepping": [
        "Cores.Workflow.Words",
    ],
    "Cores.Workflow.Techread": [
        "Cores.Workflow.Review",
    ],
    "Cores.Workflow.Tree": [
        "Cores.Workflow.Stepping",
    ],
    "Cores.Workflow.Types": [
        "Cores.Core",
    ],
    "Cores.Workflow.UnreadRules": [
        "Cores.Workflow.LackingRules",
    ],
    "Cores.Workflow.VersionRules": [
        "Cores.Workflow.RejoinMono",
    ],
    "Cores.Workflow.Witnesses.AgentInputCycle": [
        "Cores.Workflow.Witnesses.ReportRefusals",
    ],
    "Cores.Workflow.Witnesses.CycleExcluded": [
        "Cores.Workflow.ProgressClose",
        "Cores.Workflow.Witnesses.AgentInputCycle",
    ],
    "Cores.Workflow.Witnesses.DoneInputs": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Witnesses.DraftLinked": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Witnesses.EntryZeroRuns": [
        "Cores.Workflow.EntryZeroRuns",
        "Cores.Workflow.Proofs",
        "Cores.Workflow.StartAgentStep",
        "Cores.Workflow.Witnesses.UnreadReturn",
    ],
    "Cores.Workflow.Witnesses.GateUnreadable": [
        "Cores.Workflow.GateUnreadRules",
    ],
    "Cores.Workflow.Witnesses.HandOffLegacy": [
        "Cores.Workflow.HandOffEndsWait",
    ],
    "Cores.Workflow.Witnesses.HeadsRoutes": [
        "Cores.Workflow.ProgressHeads",
    ],
    "Cores.Workflow.Witnesses.HeadsUnrecordedStall": [
        "Cores.Workflow.Faults.ProgressReadmitOwes",
        "Cores.Workflow.ProgressKeptAll",
    ],
    "Cores.Workflow.Witnesses.Main9982": [
        "Cores.Workflow.Witnesses.MergedGate",
        "Cores.Workflow.Witnesses.UnreadReturn",
    ],
    "Cores.Workflow.Witnesses.MainGateRoute": [
        "Cores.Workflow.MainGateRules",
    ],
    "Cores.Workflow.Witnesses.MergedForwardReview": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Witnesses.MergedGate": [
        "Cores.Workflow.Witnesses.OwnHeadRead",
    ],
    "Cores.Workflow.Witnesses.NoFailedInputs": [
        "Cores.Workflow.Witnesses.DoneInputs",
    ],
    "Cores.Workflow.Witnesses.OwnHeadRead": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Witnesses.PullHead": [
        "Cores.Workflow.PullHeadRules",
    ],
    "Cores.Workflow.Witnesses.ReachFinishedOnMain": [
        "Cores.Workflow.ProgressClose",
    ],
    "Cores.Workflow.Witnesses.ReachMergeMissing": [
        "Cores.Workflow.ProgressClose",
        "Cores.Workflow.ProgressReportOpen",
    ],
    "Cores.Workflow.Witnesses.RefusedStartOwe": [
        "Cores.Workflow.Progress",
        "Cores.Workflow.Witnesses.ReportRefusals",
    ],
    "Cores.Workflow.Witnesses.ReportRefusals": [
        "Cores.Workflow.ReportSameRun",
        "Cores.Workflow.RunsCurrent",
    ],
    "Cores.Workflow.Witnesses.RerunOnce": [
        "Cores.Workflow.Faults.StaleEvidenceStalls",
        "Cores.Workflow.StaleEvidenceOnce",
    ],
    "Cores.Workflow.Witnesses.RerunUnmerged": [
        "Cores.Workflow.Witnesses.MainGateRoute",
    ],
    "Cores.Workflow.Witnesses.Restated": [
        "Cores.Workflow.ProofsBase",
    ],
    "Cores.Workflow.Witnesses.ReturnSettle": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Witnesses.RevokeInputs": [
        "Cores.Workflow.RevokeRules",
        "Cores.Workflow.Witnesses.DoneInputs",
    ],
    "Cores.Workflow.Witnesses.SettleAgain": [
        "Cores.Workflow.SettleFixpoint",
    ],
    "Cores.Workflow.Witnesses.SiblingTesters": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Witnesses.StationaryMove": [
        "Cores.Workflow.SettlePasses",
    ],
    "Cores.Workflow.Witnesses.UnreadReturn": [
        "Cores.Workflow.Witnesses.OwnHeadRead",
    ],
    "Cores.Workflow.Witnesses.WorkStandsGap": [
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.Words": [
        "Cores.Workflow.Types",
    ],
    "Cores.Workflow.WorkUnstoodRules": [
        "Cores.Workflow.StaleEvidenceRules",
    ],
}

# Each step entry's lean.modules and lean.archive, and the package of its go.fuzz target.
ENTRIES = {
    "step-daemon": {
        "archive": "Cores.Daemon.WorkflowLink",
        "fuzz_package": "packages/daemon/internal/core/daemon",
        "modules": [
            "Cores.Acceptance.Daemon.ControllerUnfaulted",
            "Cores.Acceptance.Daemon.RouteEffectIds",
            "Cores.Acceptance.Daemon.RouteReuseItem",
            "Cores.Acceptance.Daemon.RouteStateForgotten",
            "Cores.Acceptance.Daemon.RouteTellAgain",
            "Cores.Acceptance.Daemon.TableDoNothing",
            "Cores.Acceptance.Daemon.TableOutageForgotOnRestart",
            "Cores.Daemon.Faults.AcceptCloseNeverOpened",
            "Cores.Daemon.Faults.AcceptInvalidOpen",
            "Cores.Daemon.Faults.AcceptInvalidOutcome",
            "Cores.Daemon.Faults.DropControllerNotice",
            "Cores.Daemon.Faults.DropOnRestart",
            "Cores.Daemon.Faults.DropOutageJoin",
            "Cores.Daemon.Faults.DropOwnerNotice",
            "Cores.Daemon.Faults.DropPointRequests",
            "Cores.Daemon.Faults.DropWorkPoint",
            "Cores.Daemon.Faults.EndItemEarly",
            "Cores.Daemon.Faults.ExtraJoin",
            "Cores.Daemon.Faults.IgnoreBadMoot",
            "Cores.Daemon.Faults.KeepEnded",
            "Cores.Daemon.Faults.LateOutagePoint",
            "Cores.Daemon.Faults.LateOutagePointInt64",
            "Cores.Daemon.Faults.MootAnyBy",
            "Cores.Daemon.Faults.MoveDeadline",
            "Cores.Daemon.Faults.NoticeDischarge",
            "Cores.Daemon.Faults.OutageDoNothing",
            "Cores.Daemon.Faults.OutageEndWhileOpen",
            "Cores.Daemon.Faults.OutageForgotOnRestart",
            "Cores.Daemon.Faults.PruneUnended",
            "Cores.Daemon.Faults.RepeatOpen",
            "Cores.Daemon.Faults.RouteAskedAtWorkPointOnly",
            "Cores.Daemon.Faults.RouteCarryAny",
            "Cores.Daemon.Faults.RouteDropController",
            "Cores.Daemon.Faults.RouteForget",
            "Cores.Daemon.Faults.RouteLater",
            "Cores.Daemon.Faults.RouteLaterInt64",
            "Cores.Daemon.Faults.RouteNoReadObligation",
            "Cores.Daemon.Faults.RouteOpenNotice",
            "Cores.Daemon.Faults.RouteOwnerOnly",
            "Cores.Daemon.Faults.RouteShift",
            "Cores.Daemon.Faults.RouteTellAnyway",
            "Cores.Daemon.Faults.RouteTellTwice",
            "Cores.Daemon.Faults.TellAtWorkPoint",
            "Cores.Daemon.Faults.TellBeforeWorkPoint",
            "Cores.Daemon.Faults.WorkflowDropsOpen",
            "Cores.Daemon.Faults.WorkflowMootPassed",
            "Cores.Daemon.Faults.WorkflowNoOwnerCheck",
            "Cores.Daemon.Faults.WorkflowSkipsOutage",
            "Cores.Daemon.Faults.WorkflowStart",
            "Cores.Daemon.Faults.WorkflowStartBound",
            "Cores.Daemon.TableProofs",
            "Cores.Daemon.TableRules",
            "Cores.Daemon.TableWire",
            "Cores.Daemon.TableWitnesses",
            "Cores.Daemon.WorkflowAsked",
            "Cores.Daemon.WorkflowFrame",
            "Cores.Daemon.WorkflowOnce",
            "Cores.Daemon.WorkflowProofs",
            "Cores.Daemon.WorkflowRun",
            "Cores.Daemon.WorkflowWitnesses",
        ],
    },
    "step-workflow": {
        "archive": "Cores.Workflow.Link",
        "fuzz_package": "packages/daemon/internal/core/workflow/leancopy",
        "modules": [
            "Cores.Acceptance.Settle.Common",
            "Cores.Acceptance.Settle.DoneMidLoop",
            "Cores.Acceptance.Settle.DoneUnattested",
            "Cores.Acceptance.Settle.GateIdentity",
            "Cores.Acceptance.Settle.MoveOnUnconstrained",
            "Cores.Acceptance.Settle.OneRound",
            "Cores.Acceptance.Settle.ReadNotAsked",
            "Cores.Acceptance.Settle.Rejections",
            "Cores.Acceptance.Settle.RejoinKeepsOwed",
            "Cores.Acceptance.Settle.SettleGateFrame",
            "Cores.Acceptance.Settle.SettleRunEndNotOver",
            "Cores.Acceptance.Settle.StayMoved",
            "Cores.Acceptance.Workflow.AttestingPartition",
            "Cores.Acceptance.Workflow.AttestingStillDropsMergerOwed",
            "Cores.Acceptance.Workflow.AwaitAcceptForgetsClosed",
            "Cores.Acceptance.Workflow.AwaitBusyStartClosed",
            "Cores.Acceptance.Workflow.AwaitKeepsOwedClosed",
            "Cores.Acceptance.Workflow.AwaitMoveForgetsClosed",
            "Cores.Acceptance.Workflow.AwaitPayloadForged",
            "Cores.Acceptance.Workflow.AwaitSilentStartPointClosed",
            "Cores.Acceptance.Workflow.AwaitStartStateClosed",
            "Cores.Acceptance.Workflow.AwaitStateUnheld",
            "Cores.Acceptance.Workflow.B4Closed",
            "Cores.Acceptance.Workflow.C7Closed",
            "Cores.Acceptance.Workflow.EntryForgetsHeldStart",
            "Cores.Acceptance.Workflow.FaultTypes",
            "Cores.Acceptance.Workflow.IdentityAndControls",
            "Cores.Acceptance.Workflow.InvalidSpendsKey",
            "Cores.Acceptance.Workflow.L15Reading",
            "Cores.Acceptance.Workflow.LeftForgetsHeldStart",
            "Cores.Acceptance.Workflow.OpenOnceSilent",
            "Cores.Acceptance.Workflow.OtherEventOfKind",
            "Cores.Acceptance.Workflow.PullRequestMootsOther",
            "Cores.Acceptance.Workflow.PullRequestSilent",
            "Cores.Acceptance.Workflow.SettleSkipsAttest",
            "Cores.Acceptance.Workflow.StartOutputCorrupted",
            "Cores.Acceptance.Workflow.StillDropsMergerOwed",
            "Cores.Acceptance.Workflow.StuckForgesApproval",
            "Cores.Acceptance.Workflow.StuckForgetsHeldStart",
            "Cores.Acceptance.Workflow.Transport",
            "Cores.Workflow",
            "Cores.Workflow.Faults.AttestWaitKeepsOwed",
            "Cores.Workflow.Faults.FirstStartRejoin",
            "Cores.Workflow.Faults.HandOffOpensRun",
            "Cores.Workflow.Faults.HeldReleaseEarly",
            "Cores.Workflow.Faults.MergedSentBack",
            "Cores.Workflow.Faults.OnMainStaleJoinSkips",
            "Cores.Workflow.Faults.ProgressAttesterUnreadWaits",
            "Cores.Workflow.Faults.ProgressGateUnreadWaits",
            "Cores.Workflow.Faults.ProgressLackingWaits",
            "Cores.Workflow.Faults.ProgressLinkedRejection",
            "Cores.Workflow.Faults.ProgressMergedGateWaits",
            "Cores.Workflow.Faults.ProgressPullCleared",
            "Cores.Workflow.Faults.ProgressReadmitOwes",
            "Cores.Workflow.Faults.ProgressReplanBeyond",
            "Cores.Workflow.Faults.ProgressReplanRow",
            "Cores.Workflow.Faults.ProgressTreeClearStall",
            "Cores.Workflow.Faults.ProgressUnreadWaits",
            "Cores.Workflow.Faults.ProgressVersionOverEnded",
            "Cores.Workflow.Faults.ProgressWaitingOnMain",
            "Cores.Workflow.Faults.RerunWithdrawsOwe",
            "Cores.Workflow.Faults.RetroAtNoAct",
            "Cores.Workflow.Faults.RetroBesideMerge",
            "Cores.Workflow.Faults.ReturnRetroOpen",
            "Cores.Workflow.Faults.StaleEntryReowes",
            "Cores.Workflow.Faults.StartAlwaysWaits",
            "Cores.Workflow.Faults.StartWhileBusy",
            "Cores.Workflow.HeldRelease",
            "Cores.Workflow.MergedNeverBackStep",
            "Cores.Workflow.OutOfWorkflowFrame",
            "Cores.Workflow.ProgressCloseActs",
            "Cores.Workflow.ProgressCloseCx",
            "Cores.Workflow.ProgressCloseCx2",
            "Cores.Workflow.ProgressCloseCx3",
            "Cores.Workflow.ProgressCloseRoute",
            "Cores.Workflow.ProgressEventsFindings",
            "Cores.Workflow.ProgressFinal",
            "Cores.Workflow.ProgressHeldBridge",
            "Cores.Workflow.ProgressHeldChain",
            "Cores.Workflow.ProgressHolds",
            "Cores.Workflow.ProgressKept",
            "Cores.Workflow.ProgressPassHead",
            "Cores.Workflow.ProgressRelease",
            "Cores.Workflow.ProgressRelease2",
            "Cores.Workflow.ProgressSelfCovered",
            "Cores.Workflow.ProgressSelfCoveredStep10",
            "Cores.Workflow.ProgressStated",
            "Cores.Workflow.RetroStart",
            "Cores.Workflow.SettleRerun",
            "Cores.Workflow.StartAgentExclusive",
            "Cores.Workflow.StartAgentMove",
            "Cores.Workflow.StartAgentRelease",
            "Cores.Workflow.StartAgentReport",
            "Cores.Workflow.StartAgentSettle",
            "Cores.Workflow.StartAgentStep",
            "Cores.Workflow.StartAgentWhole",
            "Cores.Workflow.StartHandedOff",
            "Cores.Workflow.StartOneDecider",
            "Cores.Workflow.StartRunFrame",
            "Cores.Workflow.StartRunOnce",
            "Cores.Workflow.Witnesses.HeadsRoutes",
            "Cores.Workflow.Witnesses.ReachFinishedOnMain",
            "Cores.Workflow.Witnesses.ReachMergeMissing",
            "Cores.Workflow.Witnesses.WorkStandsGap",
        ],
    },
}

# Each model entry's lean.modules.
MODELS = {
    "tree": [
        "Cores.Tree",
    ],
}

# The harness every copy links: its lean.modules and lean.archive.
HARNESS = {
    "archive": "Cores.Core.Link",
    "modules": [
        "Cores.Codec",
    ],
}
