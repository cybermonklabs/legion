"""The daemon cores' Lake project as its Bazel targets read it (cores.bzl): each module of Cores
and the modules of Cores it imports, and each entry's modules.

Generated from the Lean files' imports and the entry files by
`go run ./internal/core/lean/leancores generate`, run in packages/daemon; leancores_test fails while
this file is not what that writes. Do not edit it.
"""

# Each module of Cores, and the modules of Cores it imports.
MODULES = {
    "Cores.Acceptance.Daemon.AlertUnfaulted": [
        "Cores.Daemon.Faults.RouteDropAlert",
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
        "Cores.Workflow.LegacyWaits",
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
    "Cores.Close": [
        "Cores.Close.Codec",
        "Cores.Close.Doors",
        "Cores.Close.Faults.ArchitectsPark",
        "Cores.Close.Faults.BrokenTable",
        "Cores.Close.Faults.ClosesOverUnmerged",
        "Cores.Close.Faults.ControllerPark",
        "Cores.Close.Faults.DropsUnknown",
        "Cores.Close.Faults.MergeCloses",
        "Cores.Close.Faults.OutsideSessionPerson",
        "Cores.Close.Faults.PersonsClose",
        "Cores.Close.Faults.ReadBeforeEntry",
        "Cores.Close.Faults.RuleFaults",
        "Cores.Close.Guarantee",
        "Cores.Close.Link",
        "Cores.Close.RuleCases",
        "Cores.Close.Rules",
        "Cores.Close.RulesGuarantee",
        "Cores.Close.Strings",
        "Cores.Close.Types",
        "Cores.Close.UnicodeTables",
        "Cores.Close.Unmerged",
        "Cores.Close.Wait",
    ],
    "Cores.Close.Codec": [
        "Cores.Close.Rules",
        "Cores.Close.Types",
        "Cores.Codec",
    ],
    "Cores.Close.Doors": [
        "Cores.Close.RulesGuarantee",
    ],
    "Cores.Close.Faults.ArchitectsPark": [
        "Cores.Close.Doors",
    ],
    "Cores.Close.Faults.BrokenTable": [
        "Cores.Close.Strings",
    ],
    "Cores.Close.Faults.ClosesOverUnmerged": [
        "Cores.Close.Unmerged",
    ],
    "Cores.Close.Faults.ControllerPark": [
        "Cores.Close.Doors",
    ],
    "Cores.Close.Faults.DropsUnknown": [
        "Cores.Close.Faults.RuleFaults",
    ],
    "Cores.Close.Faults.MergeCloses": [
        "Cores.Close.Doors",
        "Cores.Close.Faults.RuleFaults",
    ],
    "Cores.Close.Faults.OutsideSessionPerson": [
        "Cores.Close.Doors",
    ],
    "Cores.Close.Faults.PersonsClose": [
        "Cores.Close.Faults.RuleFaults",
    ],
    "Cores.Close.Faults.ReadBeforeEntry": [
        "Cores.Close.Faults.RuleFaults",
    ],
    "Cores.Close.Faults.RuleFaults": [
        "Cores.Close.RulesGuarantee",
    ],
    "Cores.Close.Guarantee": [
        "Cores.Close.Wait",
    ],
    "Cores.Close.Link": [
        "Cores.Close.Codec",
        "Cores.Close.Faults.BrokenTable",
        "Cores.Close.Rules",
    ],
    "Cores.Close.RuleCases": [
        "Cores.Close.Faults.RuleFaults",
    ],
    "Cores.Close.Rules": [
        "Cores.Close.Guarantee",
    ],
    "Cores.Close.RulesGuarantee": [
        "Cores.Close.Rules",
    ],
    "Cores.Close.Strings": [
        "Cores.Close.Types",
        "Cores.Close.UnicodeTables",
    ],
    "Cores.Close.Types": [],
    "Cores.Close.UnicodeTables": [],
    "Cores.Close.Unmerged": [
        "Cores.Close.Doors",
    ],
    "Cores.Close.Wait": [
        "Cores.Close.Strings",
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
    "Cores.Daemon.Faults.AlertEarly": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.AlertTwice": [
        "Cores.Daemon.TableWitnesses",
    ],
    "Cores.Daemon.Faults.DropAlert": [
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
    "Cores.Daemon.Faults.RouteCarryAny": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.RouteDropAlert": [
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
    "Cores.Daemon.Faults.RouteOpenNotice": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.RouteOwnerOnly": [
        "Cores.Daemon.WorkflowProofs",
    ],
    "Cores.Daemon.Faults.RouteRound": [
        "Cores.Daemon.WorkflowRound",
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
    "Cores.Daemon.Faults.TellControllerAtAlert": [
        "Cores.Daemon.TableWitnesses",
        "Cores.Daemon.WorkflowProofs",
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
    "Cores.Daemon.WorkflowRound": [
        "Cores.Daemon.WorkflowRun",
        "Cores.Workflow.RoundObligation",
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
        "Cores.Workflow.ApprovalBool",
        "Cores.Workflow.ApprovalKept",
        "Cores.Workflow.AttestHeadScope",
        "Cores.Workflow.AwaitAgentRepeat",
        "Cores.Workflow.C5",
        "Cores.Workflow.C5Answers",
        "Cores.Workflow.C5Points",
        "Cores.Workflow.C5Settle",
        "Cores.Workflow.C5Starts",
        "Cores.Workflow.CaseRules",
        "Cores.Workflow.ClarifyFailure",
        "Cores.Workflow.Codec",
        "Cores.Workflow.DoneKept",
        "Cores.Workflow.DoneKeptStep",
        "Cores.Workflow.DoneKeptWalk",
        "Cores.Workflow.DoneOnly",
        "Cores.Workflow.DoneOnlyStep",
        "Cores.Workflow.DoneOnlyWalk",
        "Cores.Workflow.EntryZeroRuns",
        "Cores.Workflow.Faults.ApprovalBool",
        "Cores.Workflow.Faults.ApprovalHeadDropped",
        "Cores.Workflow.Faults.ApprovalUnbound",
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
        "Cores.Workflow.Faults.CarriedRerunsIdle",
        "Cores.Workflow.Faults.ClarifySilent",
        "Cores.Workflow.Faults.ClearedEntryMoves",
        "Cores.Workflow.Faults.CloseEarly",
        "Cores.Workflow.Faults.CommentAppDecides",
        "Cores.Workflow.Faults.Compare",
        "Cores.Workflow.Faults.DeliveredDiscards",
        "Cores.Workflow.Faults.DoneByPass",
        "Cores.Workflow.Faults.DoneEarly",
        "Cores.Workflow.Faults.DoneInputsWait",
        "Cores.Workflow.Faults.DoneOnStalePass",
        "Cores.Workflow.Faults.DraftJudged",
        "Cores.Workflow.Faults.DropsTasks",
        "Cores.Workflow.Faults.EmptyFailedStays",
        "Cores.Workflow.Faults.EndHoldOnMain",
        "Cores.Workflow.Faults.EntryBindsNoMerge",
        "Cores.Workflow.Faults.ExpiryActsAsChange",
        "Cores.Workflow.Faults.ExpiryKeepsWait",
        "Cores.Workflow.Faults.ExpiryMessagesReviewer",
        "Cores.Workflow.Faults.FailReturns",
        "Cores.Workflow.Faults.FinishOwed",
        "Cores.Workflow.Faults.FirstStartRejoin",
        "Cores.Workflow.Faults.FlagOutlivesHead",
        "Cores.Workflow.Faults.GateAttesterUnreadWaits",
        "Cores.Workflow.Faults.GateReadAfterOthers",
        "Cores.Workflow.Faults.GateUnreadWaits",
        "Cores.Workflow.Faults.GateUnreadableWaits",
        "Cores.Workflow.Faults.GateWaits",
        "Cores.Workflow.Faults.HandOffOpensRun",
        "Cores.Workflow.Faults.HeldForever",
        "Cores.Workflow.Faults.HeldReviewDropped",
        "Cores.Workflow.Faults.HeldWithoutWait",
        "Cores.Workflow.Faults.HoldReasonDropped",
        "Cores.Workflow.Faults.HoldWhyNoReviewer",
        "Cores.Workflow.Faults.InferredRecorded",
        "Cores.Workflow.Faults.L15",
        "Cores.Workflow.Faults.LackingNamesNothing",
        "Cores.Workflow.Faults.LackingWaits",
        "Cores.Workflow.Faults.LastRerunIdles",
        "Cores.Workflow.Faults.LateCloseCleared",
        "Cores.Workflow.Faults.LateMergeCleared",
        "Cores.Workflow.Faults.LateOwnMergeDropped",
        "Cores.Workflow.Faults.LateReportTaken",
        "Cores.Workflow.Faults.LateReviewAnyTask",
        "Cores.Workflow.Faults.LegacyApprovalDropped",
        "Cores.Workflow.Faults.LegacyWaitUnconverted",
        "Cores.Workflow.Faults.LinkedMarksKept",
        "Cores.Workflow.Faults.LinkedRejectionWordsDropped",
        "Cores.Workflow.Faults.MergeOfMainWaits",
        "Cores.Workflow.Faults.MergeTakenOffMain",
        "Cores.Workflow.Faults.MergeTakesReplacement",
        "Cores.Workflow.Faults.MergedGateReads",
        "Cores.Workflow.Faults.MergedGateWaits",
        "Cores.Workflow.Faults.MergedHeadProves",
        "Cores.Workflow.Faults.MergedHeld",
        "Cores.Workflow.Faults.MergedInputTold",
        "Cores.Workflow.Faults.MergedRejection",
        "Cores.Workflow.Faults.MergedReturns",
        "Cores.Workflow.Faults.MergedSentBack",
        "Cores.Workflow.Faults.MergedSentBackS3",
        "Cores.Workflow.Faults.MergedStands",
        "Cores.Workflow.Faults.MergerHoldsPreUpgrade",
        "Cores.Workflow.Faults.MergerHoldsWithoutReviewer",
        "Cores.Workflow.Faults.MootAnyBy",
        "Cores.Workflow.Faults.MootUnentered",
        "Cores.Workflow.Faults.NoPullRefused",
        "Cores.Workflow.Faults.OnMainHeldForever",
        "Cores.Workflow.Faults.OnMainHolds",
        "Cores.Workflow.Faults.OnMainOutside",
        "Cores.Workflow.Faults.OnMainOutsideMoves",
        "Cores.Workflow.Faults.OnMainRefusalSpends",
        "Cores.Workflow.Faults.OnMainStaleJoinSkips",
        "Cores.Workflow.Faults.OnMainWaitingPasses",
        "Cores.Workflow.Faults.OpenOnResend",
        "Cores.Workflow.Faults.OpenTwice",
        "Cores.Workflow.Faults.OweAgain",
        "Cores.Workflow.Faults.OweLeavesPlace",
        "Cores.Workflow.Faults.OwnApprovalAnyReview",
        "Cores.Workflow.Faults.PassedHoldEnd",
        "Cores.Workflow.Faults.PullRequestIgnored",
        "Cores.Workflow.Faults.PullRequestOwnRow",
        "Cores.Workflow.Faults.PullRequestTrustsOwn",
        "Cores.Workflow.Faults.QueueReversed",
        "Cores.Workflow.Faults.ReadAnswersUncompared",
        "Cores.Workflow.Faults.ReadDigestStale",
        "Cores.Workflow.Faults.ReadEntryOfClaim",
        "Cores.Workflow.Faults.RecordedResetsApprovedHead",
        "Cores.Workflow.Faults.RefusalReceipt",
        "Cores.Workflow.Faults.RejectionCarriesEmptyReport",
        "Cores.Workflow.Faults.ReleaseKeepsOwed",
        "Cores.Workflow.Faults.ReplacementInherits",
        "Cores.Workflow.Faults.RerunReportRefused",
        "Cores.Workflow.Faults.RerunReviewAnyEntry",
        "Cores.Workflow.Faults.RerunRunMarked",
        "Cores.Workflow.Faults.RerunToldLoadedWhy",
        "Cores.Workflow.Faults.RerunWhyKept",
        "Cores.Workflow.Faults.RerunWithdrawsOwe",
        "Cores.Workflow.Faults.ResetAllocator",
        "Cores.Workflow.Faults.ResetBindsNoMerge",
        "Cores.Workflow.Faults.ResetKeepsApprovedHead",
        "Cores.Workflow.Faults.ResetKeepsEarlierWhy",
        "Cores.Workflow.Faults.ResetNeedsReruns",
        "Cores.Workflow.Faults.ResetOnApprovedHead",
        "Cores.Workflow.Faults.ReturnKeepsState",
        "Cores.Workflow.Faults.ReturnOweFailure",
        "Cores.Workflow.Faults.ReviewModelSol",
        "Cores.Workflow.Faults.ReviewOutsideRoundDecides",
        "Cores.Workflow.Faults.ReviewReportRefused",
        "Cores.Workflow.Faults.ReviewReturnExactRefused",
        "Cores.Workflow.Faults.ReviewReturnRefused",
        "Cores.Workflow.Faults.ReviewReturnRefused2",
        "Cores.Workflow.Faults.ReviewReturnSol",
        "Cores.Workflow.Faults.ReviewReturnWholeSol",
        "Cores.Workflow.Faults.RevokeLoop",
        "Cores.Workflow.Faults.RevokeOnMain",
        "Cores.Workflow.Faults.RevokeWaitKeepsOwed",
        "Cores.Workflow.Faults.RevokeWhileVerifying",
        "Cores.Workflow.Faults.RoundCloseRouted",
        "Cores.Workflow.Faults.RoundEarlierRun",
        "Cores.Workflow.Faults.RoundEndedWaits",
        "Cores.Workflow.Faults.RoundInputKeeps",
        "Cores.Workflow.Faults.RoundMergeUnapproved",
        "Cores.Workflow.Faults.RoundMergedReturns",
        "Cores.Workflow.Faults.RoundObligation",
        "Cores.Workflow.Faults.RoundOnlyGate",
        "Cores.Workflow.Faults.RoundOpenRouted",
        "Cores.Workflow.Faults.RoundRejoinKeeps",
        "Cores.Workflow.Faults.RoundRerunsDropped",
        "Cores.Workflow.Faults.RoundSettleSkips",
        "Cores.Workflow.Faults.RoundStuckOpened",
        "Cores.Workflow.Faults.RoundTakeThrough",
        "Cores.Workflow.Faults.RoundToldTwice",
        "Cores.Workflow.Faults.RunEndLeavesOwed",
        "Cores.Workflow.Faults.RunEndOwnEnds",
        "Cores.Workflow.Faults.SettleBindsTaskPull",
        "Cores.Workflow.Faults.SettleGateFaults",
        "Cores.Workflow.Faults.SettleKeepsReplaced",
        "Cores.Workflow.Faults.SettleLeavesComplete",
        "Cores.Workflow.Faults.SettleReleaseFirst",
        "Cores.Workflow.Faults.SettleStartOpens",
        "Cores.Workflow.Faults.SettleStartRetro",
        "Cores.Workflow.Faults.SharesOutsideRound",
        "Cores.Workflow.Faults.SiblingHeadsWait",
        "Cores.Workflow.Faults.SignOffJoinedReplaces",
        "Cores.Workflow.Faults.SignOffRefused",
        "Cores.Workflow.Faults.SilentAnswers",
        "Cores.Workflow.Faults.SilentRound",
        "Cores.Workflow.Faults.StaleBroad",
        "Cores.Workflow.Faults.StaleDropsStarts",
        "Cores.Workflow.Faults.StaleEntryReowes",
        "Cores.Workflow.Faults.StaleJoinUnrejoined",
        "Cores.Workflow.Faults.StaleNarrowed",
        "Cores.Workflow.Faults.StaleReadOtherStep",
        "Cores.Workflow.Faults.StaleReadRunZero",
        "Cores.Workflow.Faults.StaleReviewerDropped",
        "Cores.Workflow.Faults.StartAlwaysWaits",
        "Cores.Workflow.Faults.StartMootUnwithdrawn",
        "Cores.Workflow.Faults.StartPointClosesOther",
        "Cores.Workflow.Faults.StartWhileBusy",
        "Cores.Workflow.Faults.StepLeavesMerge",
        "Cores.Workflow.Faults.SupersededRunDelivered",
        "Cores.Workflow.Faults.UnreadJoinUnready",
        "Cores.Workflow.Faults.UnreadWaits",
        "Cores.Workflow.Faults.WaitingRerunUnlisted",
        "Cores.Workflow.Faults.WaitsOutsideRound",
        "Cores.Workflow.Faults.WorkPointCloses",
        "Cores.Workflow.GateRules",
        "Cores.Workflow.GateUnreadRules",
        "Cores.Workflow.HeldCompletion",
        "Cores.Workflow.LackingOnce",
        "Cores.Workflow.LackingRules",
        "Cores.Workflow.LegacyWaits",
        "Cores.Workflow.LegacyWaitsTable",
        "Cores.Workflow.Link",
        "Cores.Workflow.LoadedPlan",
        "Cores.Workflow.Main9982Rules",
        "Cores.Workflow.MergeDoneStep",
        "Cores.Workflow.MergeDoneWalk",
        "Cores.Workflow.MergeKept",
        "Cores.Workflow.MergeProgress",
        "Cores.Workflow.MergedGate",
        "Cores.Workflow.MergedNeverBack",
        "Cores.Workflow.MergedNeverBackReport",
        "Cores.Workflow.MergedNeverBackStep",
        "Cores.Workflow.MergedNeverBackWalk",
        "Cores.Workflow.MergedRejectionRules",
        "Cores.Workflow.MergesOfMain",
        "Cores.Workflow.OnMainRejoin",
        "Cores.Workflow.OwnHeadRead",
        "Cores.Workflow.OwnPullChange",
        "Cores.Workflow.Proofs",
        "Cores.Workflow.ProofsBase",
        "Cores.Workflow.PullRequestMergeWitness",
        "Cores.Workflow.PullRequestOwn",
        "Cores.Workflow.PullRequestRules",
        "Cores.Workflow.ReportRuleSettle",
        "Cores.Workflow.RevokeRules",
        "Cores.Workflow.Round",
        "Cores.Workflow.RoundMembers",
        "Cores.Workflow.RoundObligation",
        "Cores.Workflow.Rows.EnterExact",
        "Cores.Workflow.Rows.OpenSpec",
        "Cores.Workflow.Rows.ReturnRule",
        "Cores.Workflow.Rows.ReturnWhole",
        "Cores.Workflow.SettleDetermined",
        "Cores.Workflow.SettleFixpoint",
        "Cores.Workflow.SettleHolds",
        "Cores.Workflow.SettlePasses",
        "Cores.Workflow.SettleRerun",
        "Cores.Workflow.SettleRules",
        "Cores.Workflow.SignOffJoined",
        "Cores.Workflow.StaleGate",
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
        "Cores.Workflow.StepKeepsMerge",
        "Cores.Workflow.StepVerifying",
        "Cores.Workflow.SupersedingRules",
        "Cores.Workflow.Types",
        "Cores.Workflow.UnmergedHeads",
        "Cores.Workflow.UnreadRules",
        "Cores.Workflow.Witnesses.ApprovalBool",
        "Cores.Workflow.Witnesses.ClearedEntryReview",
        "Cores.Workflow.Witnesses.DoneInputs",
        "Cores.Workflow.Witnesses.DoneUnattested",
        "Cores.Workflow.Witnesses.DraftLinked",
        "Cores.Workflow.Witnesses.EntryZeroRuns",
        "Cores.Workflow.Witnesses.GateUnreadable",
        "Cores.Workflow.Witnesses.HeldReview",
        "Cores.Workflow.Witnesses.LinkedOldHead",
        "Cores.Workflow.Witnesses.Main9982",
        "Cores.Workflow.Witnesses.MergedForwardReview",
        "Cores.Workflow.Witnesses.MergedGate",
        "Cores.Workflow.Witnesses.MergedGateUnloaded",
        "Cores.Workflow.Witnesses.NoFailedInputs",
        "Cores.Workflow.Witnesses.OwnHeadRead",
        "Cores.Workflow.Witnesses.Restated",
        "Cores.Workflow.Witnesses.ReturnSettle",
        "Cores.Workflow.Witnesses.ReviewHold",
        "Cores.Workflow.Witnesses.RevokeInputs",
        "Cores.Workflow.Witnesses.Round",
        "Cores.Workflow.Witnesses.RoundMembers",
        "Cores.Workflow.Witnesses.SettleAgain",
        "Cores.Workflow.Witnesses.SiblingTesters",
        "Cores.Workflow.Witnesses.StationaryMove",
        "Cores.Workflow.Witnesses.UnreadReturn",
        "Cores.Workflow.Witnesses.VerifyingForward",
        "Cores.Workflow.Words",
    ],
    "Cores.Workflow.AgentWaitRules": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.ApprovalBool": [
        "Cores.Workflow.ApprovalKept",
        "Cores.Workflow.PullRequestRules",
    ],
    "Cores.Workflow.ApprovalKept": [
        "Cores.Workflow.C5Settle",
        "Cores.Workflow.SettleRules",
        "Cores.Workflow.StartOneDecider",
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
        "Cores.Workflow.EntryZeroRuns",
        "Cores.Workflow.PullRequestMergeWitness",
        "Cores.Workflow.Rows.InputsOf",
        "Cores.Workflow.SettleWaits",
        "Cores.Workflow.StartPasses",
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
    ],
    "Cores.Workflow.CaseRules": [
        "Cores.Workflow.SupersedingRules",
    ],
    "Cores.Workflow.ClarifyFailure": [
        "Cores.Workflow.MergedRejectionRules",
    ],
    "Cores.Workflow.Codec": [
        "Cores.Codec",
        "Cores.Workflow.Types",
    ],
    "Cores.Workflow.DoneKept": [
        "Cores.Workflow.DoneOnlyStep",
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.DoneKeptStep": [
        "Cores.Workflow.DoneKeptWalk",
    ],
    "Cores.Workflow.DoneKeptWalk": [
        "Cores.Workflow.DoneKept",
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
    "Cores.Workflow.Fact": [
        "Cores.Workflow.ReviewHandler",
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Faults.ApprovalAfterRejoin": [
        "Cores.Workflow.RejoinRound",
    ],
    "Cores.Workflow.Faults.ApprovalBool": [
        "Cores.Workflow.ApprovalBool",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.ApprovalHeadDropped": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.ApprovalUnbound": [
        "Cores.Workflow.Witnesses.Round",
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
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.AwaitAgentRetakes": [
        "Cores.Workflow.AwaitAgentRepeat",
    ],
    "Cores.Workflow.Faults.AwaitDropsOwed": [
        "Cores.Workflow.C5Answers",
    ],
    "Cores.Workflow.Faults.AwaitLosesSince": [
        "Cores.Workflow.C5Answers",
    ],
    "Cores.Workflow.Faults.CarriedRerunsIdle": [
        "Cores.Workflow.Faults.ResetReruns",
        "Cores.Workflow.MergeProgress",
    ],
    "Cores.Workflow.Faults.ClarifySilent": [
        "Cores.Workflow.ClarifyFailure",
        "Cores.Workflow.MergedRejectionRules",
    ],
    "Cores.Workflow.Faults.ClearedEntryMoves": [
        "Cores.Workflow.Witnesses.ClearedEntryReview",
    ],
    "Cores.Workflow.Faults.CloseEarly": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.CommentAppDecides": [
        "Cores.Workflow.Witnesses.ConsumeDeciding",
    ],
    "Cores.Workflow.Faults.Compare": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Faults.ConflictArmStale": [
        "Cores.Workflow.Round",
        "Cores.Workflow.Witnesses.ConflictRead",
    ],
    "Cores.Workflow.Faults.ConsumeBeforeDecides": [
        "Cores.Workflow.Witnesses.ConsumeDeciding",
    ],
    "Cores.Workflow.Faults.DeliveredDiscards": [
        "Cores.Workflow.C5Answers",
    ],
    "Cores.Workflow.Faults.DoneByPass": [
        "Cores.Workflow.DoneOnlyStep",
        "Cores.Workflow.Witnesses.RevokeInputs",
    ],
    "Cores.Workflow.Faults.DoneEarly": [
        "Cores.Workflow.DoneKeptStep",
    ],
    "Cores.Workflow.Faults.DoneInputsWait": [
        "Cores.Workflow.RevokeRules",
        "Cores.Workflow.Witnesses.DoneInputs",
    ],
    "Cores.Workflow.Faults.DoneOnStalePass": [
        "Cores.Workflow.DoneOnlyStep",
    ],
    "Cores.Workflow.Faults.DraftJudged": [
        "Cores.Workflow.RoundRules",
        "Cores.Workflow.Witnesses.DraftLinked",
    ],
    "Cores.Workflow.Faults.DropsTasks": [
        "Cores.Workflow.DoneKept",
    ],
    "Cores.Workflow.Faults.EmptyFailedStays": [
        "Cores.Workflow.SettleAttest",
        "Cores.Workflow.Witnesses.NoFailedInputs",
    ],
    "Cores.Workflow.Faults.EndHoldOnMain": [
        "Cores.Workflow.HeldCompletion",
        "Cores.Workflow.MergedNeverBackStep",
    ],
    "Cores.Workflow.Faults.EntryBindsNoMerge": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.ExpiryActsAsChange": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.ExpiryKeepsWait": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.ExpiryMessagesReviewer": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.FailReturns": [
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.Faults.FinishDoneUnpassed": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.FinishOwed": [
        "Cores.Workflow.Witnesses.SettleAgain",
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
    "Cores.Workflow.Faults.GateUnreadableWaits": [
        "Cores.Workflow.Witnesses.GateUnreadable",
        "Cores.Workflow.Witnesses.UnreadReturn",
    ],
    "Cores.Workflow.Faults.GateWaits": [
        "Cores.Workflow.LackingRules",
    ],
    "Cores.Workflow.Faults.HandOffOpensRun": [
        "Cores.Workflow.StartRunOnce",
    ],
    "Cores.Workflow.Faults.HeldForever": [
        "Cores.Workflow.HeldCompletion",
    ],
    "Cores.Workflow.Faults.HeldReleaseEarly": [
        "Cores.Workflow.HeldRelease",
    ],
    "Cores.Workflow.Faults.HeldReviewDropped": [
        "Cores.Workflow.Witnesses.HeldReview",
    ],
    "Cores.Workflow.Faults.HeldWithoutWait": [
        "Cores.Workflow.LackingRules",
    ],
    "Cores.Workflow.Faults.HoldReasonDropped": [
        "Cores.Workflow.Proofs",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.HoldWhyNoReviewer": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.InferredRecorded": [
        "Cores.Workflow.Proofs",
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
    "Cores.Workflow.Faults.LastRerunIdles": [
        "Cores.Workflow.Faults.ResetReruns",
    ],
    "Cores.Workflow.Faults.LateCloseCleared": [
        "Cores.Workflow.OwnPullChange",
        "Cores.Workflow.Progress",
    ],
    "Cores.Workflow.Faults.LateMergeCleared": [
        "Cores.Workflow.Faults.LateCloseCleared",
    ],
    "Cores.Workflow.Faults.LateOwnMergeDropped": [
        "Cores.Workflow.OwnPullChange",
    ],
    "Cores.Workflow.Faults.LateReportTaken": [
        "Cores.Workflow.AttestRules",
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Faults.LateReviewAnyTask": [
        "Cores.Workflow.CaseRules",
    ],
    "Cores.Workflow.Faults.LegacyApprovalDropped": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.LegacyWaitUnconverted": [
        "Cores.Workflow.LegacyWaitsTable",
    ],
    "Cores.Workflow.Faults.LinkedMarksKept": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.LinkedRejectionWordsDropped": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.MergeOfMainWaits": [
        "Cores.Workflow.MergesOfMain",
    ],
    "Cores.Workflow.Faults.MergeTakenOffMain": [
        "Cores.Workflow.MergeDoneStep",
    ],
    "Cores.Workflow.Faults.MergeTakesReplacement": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.MergedGateReads": [
        "Cores.Workflow.Main9982Rules",
        "Cores.Workflow.Witnesses.Main9982",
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
    "Cores.Workflow.Faults.MergedSentBackS3": [
        "Cores.Workflow.MergedNeverBackStep",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.MergedStands": [
        "Cores.Workflow.HeldCompletion",
        "Cores.Workflow.Proofs",
        "Cores.Workflow.PullRequestRules",
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.Faults.MergerHoldsPreUpgrade": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.MergerHoldsWithoutReviewer": [
        "Cores.Workflow.Witnesses.Round",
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
    "Cores.Workflow.Faults.OnMainHeldForever": [
        "Cores.Workflow.HeldCompletion",
    ],
    "Cores.Workflow.Faults.OnMainHolds": [
        "Cores.Workflow.LackingRules",
    ],
    "Cores.Workflow.Faults.OnMainOutside": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.OnMainOutsideMoves": [
        "Cores.Workflow.ClarifyFailure",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.OnMainRefusalSpends": [
        "Cores.Workflow.Witnesses.RevokeInputs",
    ],
    "Cores.Workflow.Faults.OnMainStaleJoinSkips": [
        "Cores.Workflow.OnMainRejoin",
    ],
    "Cores.Workflow.Faults.OnMainWaitingPasses": [
        "Cores.Workflow.OnMainRejoin",
    ],
    "Cores.Workflow.Faults.OpenOnResend": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.OpenTwice": [
        "Cores.Workflow.C5Answers",
    ],
    "Cores.Workflow.Faults.OtherPlaceReport": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.OweAgain": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.OweLeavesPlace": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.OwnApprovalAnyReview": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.PassLosesWitness": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.PassedHoldEnd": [
        "Cores.Workflow.HeldCompletion",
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
        "Cores.Workflow.ProgressStalls",
    ],
    "Cores.Workflow.Faults.ProgressMergedGateWaits": [
        "Cores.Workflow.ProgressStated",
    ],
    "Cores.Workflow.Faults.ProgressUnreadWaits": [
        "Cores.Workflow.ProgressStated",
    ],
    "Cores.Workflow.Faults.PullRequestIgnored": [
        "Cores.Workflow.PullRequestRules",
    ],
    "Cores.Workflow.Faults.PullRequestOwnRow": [
        "Cores.Workflow.HeldCompletion",
        "Cores.Workflow.ProgressEvents",
        "Cores.Workflow.ProgressStalls",
        "Cores.Workflow.PullRequestRules",
    ],
    "Cores.Workflow.Faults.PullRequestTrustsOwn": [
        "Cores.Workflow.PullRequestOwn",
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
    "Cores.Workflow.Faults.ReadEntryOfClaim": [
        "Cores.Workflow.AttestRules",
        "Cores.Workflow.Witnesses.Main9982",
    ],
    "Cores.Workflow.Faults.ReadOnAnswer": [
        "Cores.Workflow.Witnesses.MergeStateAnswer",
    ],
    "Cores.Workflow.Faults.RecordedResetsApprovedHead": [
        "Cores.Workflow.PullRequestRules",
    ],
    "Cores.Workflow.Faults.RefusalReceipt": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.RejectionCarriesEmptyReport": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.ReleaseForgotten": [
        "Cores.Workflow.ProgressCloseWhole",
        "Cores.Workflow.ProgressStalls",
    ],
    "Cores.Workflow.Faults.ReleaseKeepsOwed": [
        "Cores.Workflow.C5Settle",
    ],
    "Cores.Workflow.Faults.ReplacementInherits": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RerunReportRefused": [
        "Cores.Workflow.ReportRuleSettle",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RerunReviewAnyEntry": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RerunRunEnds": [
        "Cores.Workflow.Faults.ResetReruns",
        "Cores.Workflow.SettleRules",
    ],
    "Cores.Workflow.Faults.RerunRunMarked": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RerunToldLoadedWhy": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RerunWhyKept": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RerunWithdrawsOwe": [
        "Cores.Workflow.SettleRerun",
    ],
    "Cores.Workflow.Faults.ResetAllocator": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.ResetBindsNoMerge": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.ResetJoinsWaiting": [
        "Cores.Workflow.Faults.ResetReruns",
    ],
    "Cores.Workflow.Faults.ResetKeepsApprovedHead": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.ResetKeepsEarlierWhy": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.ResetNeedsReruns": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.ResetOnApprovedHead": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.ResetReruns": [
        "Cores.Workflow.ResetRerun",
        "Cores.Workflow.StaleGate",
    ],
    "Cores.Workflow.Faults.ResetWithdrawsHeld": [
        "Cores.Workflow.Faults.ResetReruns",
    ],
    "Cores.Workflow.Faults.ReturnKeepsState": [
        "Cores.Workflow.Proofs",
        "Cores.Workflow.Rows.Return",
        "Cores.Workflow.Witnesses.HeldReview",
    ],
    "Cores.Workflow.Faults.ReturnOweFailure": [
        "Cores.Workflow.ProofsReturn",
    ],
    "Cores.Workflow.Faults.ReviewModelSol": [
        "Cores.Workflow.Faults.ReviewReturnSol",
    ],
    "Cores.Workflow.Faults.ReviewOutsideRoundDecides": [
        "Cores.Workflow.Witnesses.Round",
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
    "Cores.Workflow.Faults.RevokeWhileVerifying": [
        "Cores.Workflow.Faults.RevokeWaitKeepsOwed",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.RoundCloseRouted": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RoundEarlierRun": [
        "Cores.Workflow.Round",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RoundEndedWaits": [
        "Cores.Workflow.Round",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RoundInputKeeps": [
        "Cores.Workflow.Rows.EnterExact",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RoundMergeUnapproved": [
        "Cores.Workflow.Round",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RoundMergedReturns": [
        "Cores.Workflow.Round",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RoundObligation": [
        "Cores.Workflow.RoundObligation",
    ],
    "Cores.Workflow.Faults.RoundOnlyGate": [
        "Cores.Workflow.HeldCompletion",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RoundOpenRouted": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RoundRejoinKeeps": [
        "Cores.Workflow.MergeKept",
        "Cores.Workflow.Rows.Fixtures",
    ],
    "Cores.Workflow.Faults.RoundRerunsDropped": [
        "Cores.Workflow.MergeKept",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RoundSettleSkips": [
        "Cores.Workflow.MergeKept",
        "Cores.Workflow.SettleAttest",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RoundStuckOpened": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.RoundTakeThrough": [
        "Cores.Workflow.MergeKept",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RoundToldTwice": [
        "Cores.Workflow.Round",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.RunEndLeavesOwed": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.RunEndOwnEnds": [
        "Cores.Workflow.SettleRules",
    ],
    "Cores.Workflow.Faults.SettleBindsTaskPull": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Faults.SettleGateFaults": [
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.Faults.SettleKeepsReplaced": [
        "Cores.Workflow.Witnesses.Round",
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
    "Cores.Workflow.Faults.SharesOutsideRound": [
        "Cores.Workflow.Witnesses.RoundMembers",
    ],
    "Cores.Workflow.Faults.SiblingHeadsWait": [
        "Cores.Workflow.AttestHeadScope",
        "Cores.Workflow.Witnesses.SiblingTesters",
    ],
    "Cores.Workflow.Faults.SignOffJoinedReplaces": [
        "Cores.Workflow.Faults.SignOffRefused",
    ],
    "Cores.Workflow.Faults.SignOffRefused": [
        "Cores.Workflow.SignOffJoined",
    ],
    "Cores.Workflow.Faults.SilentAnswers": [
        "Cores.Workflow.C5Answers",
    ],
    "Cores.Workflow.Faults.SilentRound": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.StaleBroad": [
        "Cores.Workflow.StaleGate",
    ],
    "Cores.Workflow.Faults.StaleDropsStarts": [
        "Cores.Workflow.C5Answers",
    ],
    "Cores.Workflow.Faults.StaleEntryReowes": [
        "Cores.Workflow.StartAgentStep",
    ],
    "Cores.Workflow.Faults.StaleJoinUnrejoined": [
        "Cores.Workflow.Witnesses.SettleAgain",
    ],
    "Cores.Workflow.Faults.StaleNarrowed": [
        "Cores.Workflow.StaleGate",
    ],
    "Cores.Workflow.Faults.StaleReadOtherStep": [
        "Cores.Workflow.Witnesses.DoneInputs",
    ],
    "Cores.Workflow.Faults.StaleReadRunZero": [
        "Cores.Workflow.Faults.StaleReadOtherStep",
    ],
    "Cores.Workflow.Faults.StaleReviewerDropped": [
        "Cores.Workflow.StaleGate",
    ],
    "Cores.Workflow.Faults.StartAlwaysWaits": [
        "Cores.Workflow.C5Answers",
        "Cores.Workflow.StartHandedOff",
    ],
    "Cores.Workflow.Faults.StartMootUnwithdrawn": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.StartPassOnce": [
        "Cores.Workflow.HeldRelease",
        "Cores.Workflow.StartPasses",
    ],
    "Cores.Workflow.Faults.StartPointClosesOther": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Faults.StartWhileBusy": [
        "Cores.Workflow.C5Answers",
        "Cores.Workflow.StartHandedOff",
    ],
    "Cores.Workflow.Faults.StepLeavesMerge": [
        "Cores.Workflow.Faults.RoundTakeThrough",
        "Cores.Workflow.StepKeepsMerge",
    ],
    "Cores.Workflow.Faults.SupersededRunDelivered": [
        "Cores.Workflow.Faults.ResetReruns",
    ],
    "Cores.Workflow.Faults.UnreadJoinUnready": [
        "Cores.Workflow.Main9982Rules",
        "Cores.Workflow.Witnesses.Main9982",
    ],
    "Cores.Workflow.Faults.UnreadWaits": [
        "Cores.Workflow.UnreadRules",
        "Cores.Workflow.Witnesses.UnreadReturn",
    ],
    "Cores.Workflow.Faults.UntimedReviewEarlier": [
        "Cores.Workflow.Witnesses.UntimedReview",
    ],
    "Cores.Workflow.Faults.WaitingRerunUnlisted": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Faults.WaitsOutsideRound": [
        "Cores.Workflow.Witnesses.RoundMembers",
    ],
    "Cores.Workflow.Faults.WorkPointCloses": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.FirstJoinRules": [
        "Cores.Workflow.SettleAttest",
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
    "Cores.Workflow.Held": [
        "Cores.Workflow.Stepping",
    ],
    "Cores.Workflow.HeldCompletion": [
        "Cores.Workflow.Proofs",
        "Cores.Workflow.PullRequestRules",
    ],
    "Cores.Workflow.HeldRelease": [
        "Cores.Workflow.LegacyWaits",
        "Cores.Workflow.StartAgentRelease",
    ],
    "Cores.Workflow.LackingForward": [
        "Cores.Workflow.DoneOnlyWalk",
        "Cores.Workflow.LackingRules",
        "Cores.Workflow.ProgressCloseSettle",
        "Cores.Workflow.SettleKeeps",
    ],
    "Cores.Workflow.LackingOnce": [
        "Cores.Workflow.DoneOnlyWalk",
        "Cores.Workflow.LackingForward",
        "Cores.Workflow.LackingRules",
        "Cores.Workflow.RejoinMono",
        "Cores.Workflow.SettleKeeps",
    ],
    "Cores.Workflow.LackingRules": [
        "Cores.Workflow.OwnHeadRead",
        "Cores.Workflow.Rows.Inputs",
    ],
    "Cores.Workflow.LegacyWaits": [
        "Cores.Workflow.AwaitAgentRepeat",
    ],
    "Cores.Workflow.LegacyWaitsTable": [
        "Cores.Workflow.LegacyWaits",
    ],
    "Cores.Workflow.Link": [
        "Cores.Workflow.Codec",
        "Cores.Workflow.Fact",
        "Cores.Workflow.Faults.Compare",
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.LoadedPlan": [
        "Cores.Workflow.Types",
    ],
    "Cores.Workflow.Main9982Rules": [
        "Cores.Workflow.ProofsReturn",
        "Cores.Workflow.UnreadRules",
    ],
    "Cores.Workflow.MergeDoneStep": [
        "Cores.Workflow.DoneKeptStep",
        "Cores.Workflow.MergeDoneWalk",
        "Cores.Workflow.MergedNeverBackStep",
    ],
    "Cores.Workflow.MergeDoneWalk": [
        "Cores.Workflow.DoneKeptWalk",
        "Cores.Workflow.Rows.Return",
    ],
    "Cores.Workflow.MergeKept": [
        "Cores.Workflow.C5Reach",
    ],
    "Cores.Workflow.MergeProgress": [
        "Cores.Workflow.MergeKept",
        "Cores.Workflow.Rows.StartsExact",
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
        "Cores.Workflow.MergedNeverBackReport",
    ],
    "Cores.Workflow.MergedNeverBackWalk": [
        "Cores.Workflow.C5",
        "Cores.Workflow.GateRules",
        "Cores.Workflow.ProofsAttest",
        "Cores.Workflow.Rows.Inputs",
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.MergedRejectionRules": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Merger": [
        "Cores.Workflow.Stepping",
    ],
    "Cores.Workflow.MergesOfMain": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.OnMainRejoin": [
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.OwnHeadRead": [
        "Cores.Workflow.SettleAttest",
        "Cores.Workflow.Witnesses.OwnHeadRead",
    ],
    "Cores.Workflow.OwnPullChange": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Progress": [
        "Cores.Workflow.Fact",
        "Cores.Workflow.Rows.Inputs",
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
        "Cores.Workflow.Rows.InputsOf",
    ],
    "Cores.Workflow.ProgressCloseActs": [
        "Cores.Workflow.ProgressCloseWhole",
        "Cores.Workflow.ProgressHolds",
        "Cores.Workflow.ProgressStalls",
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
        "Cores.Workflow.ProgressStalls",
    ],
    "Cores.Workflow.ProgressCloseCx2": [
        "Cores.Workflow.ProgressCloseCx",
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
        "Cores.Workflow.SettleAttest",
        "Cores.Workflow.SettleFixpoint",
    ],
    "Cores.Workflow.ProgressCloseRead": [
        "Cores.Workflow.ProgressCloseLacking",
    ],
    "Cores.Workflow.ProgressCloseRoute": [
        "Cores.Workflow.ProgressStalls",
    ],
    "Cores.Workflow.ProgressCloseSettle": [
        "Cores.Workflow.AttestHeadScope",
        "Cores.Workflow.ProgressCloseRead",
        "Cores.Workflow.ProgressPassHead",
    ],
    "Cores.Workflow.ProgressCloseVerifying": [
        "Cores.Workflow.AwaitAgentRepeat",
        "Cores.Workflow.ProgressCloseAvail",
        "Cores.Workflow.ProgressCloseSettle",
        "Cores.Workflow.ProgressHeldBlocked",
        "Cores.Workflow.ProgressKept",
        "Cores.Workflow.ProgressWhole",
        "Cores.Workflow.ProgressWrites",
        "Cores.Workflow.SettleHolds",
    ],
    "Cores.Workflow.ProgressCloseWhole": [
        "Cores.Workflow.AwaitAgentRepeat",
        "Cores.Workflow.ProgressCloseAvail",
        "Cores.Workflow.ProgressCloseSettle",
        "Cores.Workflow.ProgressCloseVerifying",
        "Cores.Workflow.ProgressHeldBlocked",
        "Cores.Workflow.ProgressKept",
        "Cores.Workflow.ProgressWhole",
        "Cores.Workflow.ProgressWrites",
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
        "Cores.Workflow.ProgressStated",
    ],
    "Cores.Workflow.ProgressEventsWhole": [
        "Cores.Workflow.ProgressAttestPass",
        "Cores.Workflow.ProgressAvailable",
        "Cores.Workflow.ProgressEntryMoves",
        "Cores.Workflow.ProgressRoundEvent",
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
        "Cores.Workflow.ProgressStalls",
    ],
    "Cores.Workflow.ProgressHolds": [
        "Cores.Workflow.ProgressStated",
        "Cores.Workflow.ProgressWrites",
    ],
    "Cores.Workflow.ProgressKept": [
        "Cores.Workflow.ProgressPassHead",
    ],
    "Cores.Workflow.ProgressPassHead": [
        "Cores.Workflow.AwaitAgentRepeat",
        "Cores.Workflow.DoneOnly",
        "Cores.Workflow.Progress",
        "Cores.Workflow.SettleRules",
    ],
    "Cores.Workflow.ProgressRelease": [
        "Cores.Workflow.C5Queue",
        "Cores.Workflow.OwnHeadRead",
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
    "Cores.Workflow.ProgressReportRound": [
        "Cores.Workflow.ProgressEntryMoves",
    ],
    "Cores.Workflow.ProgressReportStill": [
        "Cores.Workflow.C5Reach",
    ],
    "Cores.Workflow.ProgressReportTaken": [
        "Cores.Workflow.ProgressReportStill",
    ],
    "Cores.Workflow.ProgressRoundEvent": [
        "Cores.Workflow.ProgressEvents",
        "Cores.Workflow.ProgressReportRound",
        "Cores.Workflow.StaleGate",
    ],
    "Cores.Workflow.ProgressSelfCovered": [
        "Cores.Workflow.DoneOnly",
        "Cores.Workflow.ProgressCloseCx3",
    ],
    "Cores.Workflow.ProgressSettle": [
        "Cores.Workflow.ProgressEntryMoves",
        "Cores.Workflow.ProofsReturn",
        "Cores.Workflow.Rows.LastImpl",
        "Cores.Workflow.SettleKeeps",
    ],
    "Cores.Workflow.ProgressStalls": [
        "Cores.Workflow.ProgressClose",
        "Cores.Workflow.ProgressStated",
        "Cores.Workflow.ProgressWrites",
    ],
    "Cores.Workflow.ProgressStallsReview": [
        "Cores.Workflow.ProgressStalls",
    ],
    "Cores.Workflow.ProgressStated": [
        "Cores.Workflow.DoneKept",
        "Cores.Workflow.Progress",
        "Cores.Workflow.ProgressKept",
        "Cores.Workflow.ProgressWrites",
    ],
    "Cores.Workflow.ProgressWhole": [
        "Cores.Workflow.Progress",
    ],
    "Cores.Workflow.ProgressWrites": [
        "Cores.Workflow.AgentWaitRules",
        "Cores.Workflow.C5Frames",
        "Cores.Workflow.Progress",
        "Cores.Workflow.ProgressEntryMoves",
    ],
    "Cores.Workflow.Proofs": [
        "Cores.Workflow.AgentWaitRules",
        "Cores.Workflow.C5",
        "Cores.Workflow.CaseRules",
        "Cores.Workflow.GateRules",
        "Cores.Workflow.MergeKept",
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
        "Cores.Workflow.StepVerifying",
    ],
    "Cores.Workflow.ProofsReturn": [
        "Cores.Workflow.ProofsAttest",
    ],
    "Cores.Workflow.ProofsSettle": [
        "Cores.Workflow.ProofsAttest",
        "Cores.Workflow.ProofsBase",
        "Cores.Workflow.SettleRepeat",
    ],
    "Cores.Workflow.PullRequestMergeWitness": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.PullRequestOwn": [
        "Cores.Workflow.PullRequestRules",
    ],
    "Cores.Workflow.PullRequestRules": [
        "Cores.Workflow.CaseRules",
        "Cores.Workflow.LoadedPlan",
    ],
    "Cores.Workflow.RejoinMono": [
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.RejoinRound": [
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.ReportRuleSettle": [
        "Cores.Workflow.Proofs",
        "Cores.Workflow.SettleFixpoint",
    ],
    "Cores.Workflow.ResetRerun": [
        "Cores.Workflow.ProofsAttest",
        "Cores.Workflow.Round",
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
    "Cores.Workflow.Round": [
        "Cores.Workflow.PullRequestRules",
        "Cores.Workflow.RoundRules",
        "Cores.Workflow.Rows.EnterExact",
    ],
    "Cores.Workflow.RoundMembers": [
        "Cores.Workflow.ApprovalBool",
        "Cores.Workflow.C5Starts",
        "Cores.Workflow.RoundRules",
    ],
    "Cores.Workflow.RoundObligation": [
        "Cores.Workflow.Rows.Frame",
        "Cores.Workflow.SettleRepeat",
        "Cores.Workflow.Step",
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
    "Cores.Workflow.SettleAttest": [
        "Cores.Workflow.GateRules",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.SettleDetermined": [
        "Cores.Workflow.SettlePasses",
    ],
    "Cores.Workflow.SettleFinished": [
        "Cores.Workflow.RejoinMono",
    ],
    "Cores.Workflow.SettleFixpoint": [
        "Cores.Workflow.SettleKeeps",
        "Cores.Workflow.SettleStill",
        "Cores.Workflow.SettleWaits",
    ],
    "Cores.Workflow.SettleHolds": [
        "Cores.Workflow.C5Reach",
        "Cores.Workflow.SettleAttest",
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
        "Cores.Workflow.SettleFinished",
    ],
    "Cores.Workflow.SettleWaits": [
        "Cores.Workflow.ProofsSettle",
        "Cores.Workflow.Rows.EnterFields",
    ],
    "Cores.Workflow.SignOffJoined": [
        "Cores.Workflow.ProofsSettle",
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.StaleGate": [
        "Cores.Workflow.CaseRules",
        "Cores.Workflow.Rows.EnterFields",
        "Cores.Workflow.Witnesses.Round",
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
    "Cores.Workflow.StartPasses": [
        "Cores.Workflow.Step",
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
    "Cores.Workflow.StepKeepsMerge": [
        "Cores.Workflow.DoneOnlyStep",
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.StepVerifying": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Stepping": [
        "Cores.Workflow.Words",
    ],
    "Cores.Workflow.SupersedingRules": [
        "Cores.Workflow.Step",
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
    "Cores.Workflow.UnmergedHeads": [
        "Cores.Workflow.HeldCompletion",
    ],
    "Cores.Workflow.UnreadRules": [
        "Cores.Workflow.LackingRules",
    ],
    "Cores.Workflow.Witnesses.ApprovalBool": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Witnesses.ClearedEntryReview": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Witnesses.ConflictRead": [
        "Cores.Workflow.RoundObligation",
    ],
    "Cores.Workflow.Witnesses.ConsumeDeciding": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Witnesses.DoneInputs": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Witnesses.DoneUnattested": [
        "Cores.Workflow.DoneKept",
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
    "Cores.Workflow.Witnesses.HeldReview": [
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Witnesses.LinkedOldHead": [
        "Cores.Workflow.Rows.Fixtures",
    ],
    "Cores.Workflow.Witnesses.Main9982": [
        "Cores.Workflow.Witnesses.MergedGate",
        "Cores.Workflow.Witnesses.UnreadReturn",
    ],
    "Cores.Workflow.Witnesses.MergeStateAnswer": [
        "Cores.Workflow.RoundObligation",
    ],
    "Cores.Workflow.Witnesses.MergedForwardReview": [
        "Cores.Workflow.Proofs",
    ],
    "Cores.Workflow.Witnesses.MergedGate": [
        "Cores.Workflow.Witnesses.OwnHeadRead",
    ],
    "Cores.Workflow.Witnesses.MergedGateUnloaded": [
        "Cores.Workflow.MergedGate",
        "Cores.Workflow.Witnesses.MergedGate",
    ],
    "Cores.Workflow.Witnesses.NoFailedInputs": [
        "Cores.Workflow.Witnesses.DoneInputs",
    ],
    "Cores.Workflow.Witnesses.OwnHeadRead": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Witnesses.ReachFinishedOnMain": [
        "Cores.Workflow.ProgressStalls",
    ],
    "Cores.Workflow.Witnesses.ReachMergeMissing": [
        "Cores.Workflow.ProgressStalls",
    ],
    "Cores.Workflow.Witnesses.Restated": [
        "Cores.Workflow.ProofsBase",
    ],
    "Cores.Workflow.Witnesses.ReturnSettle": [
        "Cores.Workflow.C5",
    ],
    "Cores.Workflow.Witnesses.ReviewHold": [
        "Cores.Workflow.ReviewHandler",
    ],
    "Cores.Workflow.Witnesses.RevokeInputs": [
        "Cores.Workflow.RevokeRules",
        "Cores.Workflow.Witnesses.DoneInputs",
    ],
    "Cores.Workflow.Witnesses.Round": [
        "Cores.Workflow.Rows.Fixtures",
    ],
    "Cores.Workflow.Witnesses.RoundMembers": [
        "Cores.Workflow.RoundMembers",
        "Cores.Workflow.Witnesses.Round",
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
    "Cores.Workflow.Witnesses.UntimedReview": [
        "Cores.Workflow.Round",
        "Cores.Workflow.Witnesses.Round",
    ],
    "Cores.Workflow.Witnesses.VerifyingForward": [
        "Cores.Workflow.GateUnreadRules",
        "Cores.Workflow.MergesOfMain",
        "Cores.Workflow.Rows.Inputs",
        "Cores.Workflow.UnreadRules",
        "Cores.Workflow.Witnesses.OwnHeadRead",
    ],
    "Cores.Workflow.Witnesses.WorkStandsGap": [
        "Cores.Workflow.SettleAttest",
    ],
    "Cores.Workflow.Words": [
        "Cores.Workflow.Types",
    ],
}

# Each step entry's lean.modules and lean.archive, and the package of its go.fuzz target.
ENTRIES = {
    "close-wait": {
        "archive": "Cores.Close.Link",
        "fuzz_package": "packages/daemon/internal/record/leancopy",
        "modules": [
            "Cores.Close",
            "Cores.Close.Codec",
            "Cores.Close.Doors",
            "Cores.Close.Faults.ArchitectsPark",
            "Cores.Close.Faults.ClosesOverUnmerged",
            "Cores.Close.Faults.ControllerPark",
            "Cores.Close.Faults.DropsUnknown",
            "Cores.Close.Faults.MergeCloses",
            "Cores.Close.Faults.OutsideSessionPerson",
            "Cores.Close.Faults.PersonsClose",
            "Cores.Close.Faults.ReadBeforeEntry",
            "Cores.Close.Faults.RuleFaults",
            "Cores.Close.Guarantee",
            "Cores.Close.RuleCases",
            "Cores.Close.Rules",
            "Cores.Close.RulesGuarantee",
            "Cores.Close.Unmerged",
        ],
    },
    "step-daemon": {
        "archive": "Cores.Daemon.WorkflowLink",
        "fuzz_package": "packages/daemon/internal/core/daemon",
        "modules": [
            "Cores.Acceptance.Daemon.AlertUnfaulted",
            "Cores.Acceptance.Daemon.RouteEffectIds",
            "Cores.Acceptance.Daemon.RouteReuseItem",
            "Cores.Acceptance.Daemon.RouteStateForgotten",
            "Cores.Acceptance.Daemon.RouteTellAgain",
            "Cores.Acceptance.Daemon.TableDoNothing",
            "Cores.Acceptance.Daemon.TableOutageForgotOnRestart",
            "Cores.Daemon.Faults.AcceptCloseNeverOpened",
            "Cores.Daemon.Faults.AcceptInvalidOpen",
            "Cores.Daemon.Faults.AcceptInvalidOutcome",
            "Cores.Daemon.Faults.AlertEarly",
            "Cores.Daemon.Faults.AlertTwice",
            "Cores.Daemon.Faults.DropAlert",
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
            "Cores.Daemon.Faults.RouteCarryAny",
            "Cores.Daemon.Faults.RouteDropAlert",
            "Cores.Daemon.Faults.RouteForget",
            "Cores.Daemon.Faults.RouteLater",
            "Cores.Daemon.Faults.RouteLaterInt64",
            "Cores.Daemon.Faults.RouteOpenNotice",
            "Cores.Daemon.Faults.RouteOwnerOnly",
            "Cores.Daemon.Faults.RouteRound",
            "Cores.Daemon.Faults.RouteShift",
            "Cores.Daemon.Faults.RouteTellAnyway",
            "Cores.Daemon.Faults.RouteTellTwice",
            "Cores.Daemon.Faults.TellAtWorkPoint",
            "Cores.Daemon.Faults.TellBeforeWorkPoint",
            "Cores.Daemon.Faults.TellControllerAtAlert",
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
            "Cores.Daemon.WorkflowFrame",
            "Cores.Daemon.WorkflowOnce",
            "Cores.Daemon.WorkflowProofs",
            "Cores.Daemon.WorkflowRound",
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
            "Cores.Acceptance.Workflow.AwaitForgedStart",
            "Cores.Acceptance.Workflow.AwaitKeepsOwedClosed",
            "Cores.Acceptance.Workflow.AwaitMoveForgetsClosed",
            "Cores.Acceptance.Workflow.AwaitPayloadForged",
            "Cores.Acceptance.Workflow.AwaitSilentStartPointClosed",
            "Cores.Acceptance.Workflow.AwaitStartStateClosed",
            "Cores.Acceptance.Workflow.AwaitStateUnheld",
            "Cores.Acceptance.Workflow.B1Closed",
            "Cores.Acceptance.Workflow.B3Closed",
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
            "Cores.Acceptance.Workflow.SettleForgedCauses",
            "Cores.Acceptance.Workflow.SettleSkipsAttest",
            "Cores.Acceptance.Workflow.StartOutputCorrupted",
            "Cores.Acceptance.Workflow.StillDropsMergerOwed",
            "Cores.Acceptance.Workflow.StuckForgesApproval",
            "Cores.Acceptance.Workflow.StuckForgetsHeldStart",
            "Cores.Acceptance.Workflow.Transport",
            "Cores.Workflow",
            "Cores.Workflow.ApprovalBool",
            "Cores.Workflow.ApprovalKept",
            "Cores.Workflow.ClarifyFailure",
            "Cores.Workflow.DoneKept",
            "Cores.Workflow.DoneKeptStep",
            "Cores.Workflow.Fact",
            "Cores.Workflow.Faults.ApprovalAfterRejoin",
            "Cores.Workflow.Faults.ApprovalBool",
            "Cores.Workflow.Faults.ApprovalHeadDropped",
            "Cores.Workflow.Faults.ApprovalUnbound",
            "Cores.Workflow.Faults.AttestWaitKeepsOwed",
            "Cores.Workflow.Faults.CarriedRerunsIdle",
            "Cores.Workflow.Faults.ClarifySilent",
            "Cores.Workflow.Faults.ClearedEntryMoves",
            "Cores.Workflow.Faults.CommentAppDecides",
            "Cores.Workflow.Faults.ConflictArmStale",
            "Cores.Workflow.Faults.ConsumeBeforeDecides",
            "Cores.Workflow.Faults.DoneEarly",
            "Cores.Workflow.Faults.DoneOnStalePass",
            "Cores.Workflow.Faults.DropsTasks",
            "Cores.Workflow.Faults.EntryBindsNoMerge",
            "Cores.Workflow.Faults.ExpiryActsAsChange",
            "Cores.Workflow.Faults.ExpiryKeepsWait",
            "Cores.Workflow.Faults.ExpiryMessagesReviewer",
            "Cores.Workflow.Faults.FinishDoneUnpassed",
            "Cores.Workflow.Faults.FirstJoinStalls",
            "Cores.Workflow.Faults.FirstStartRejoin",
            "Cores.Workflow.Faults.HandOffOpensRun",
            "Cores.Workflow.Faults.HeldReleaseEarly",
            "Cores.Workflow.Faults.HeldReviewDropped",
            "Cores.Workflow.Faults.HoldReasonDropped",
            "Cores.Workflow.Faults.HoldWhyNoReviewer",
            "Cores.Workflow.Faults.LastRerunIdles",
            "Cores.Workflow.Faults.LegacyApprovalDropped",
            "Cores.Workflow.Faults.LinkedMarksKept",
            "Cores.Workflow.Faults.LinkedRejectionWordsDropped",
            "Cores.Workflow.Faults.MergeTakenOffMain",
            "Cores.Workflow.Faults.MergeTakesReplacement",
            "Cores.Workflow.Faults.MergedSentBack",
            "Cores.Workflow.Faults.MergedSentBackS3",
            "Cores.Workflow.Faults.MergerHoldsPreUpgrade",
            "Cores.Workflow.Faults.MergerHoldsWithoutReviewer",
            "Cores.Workflow.Faults.OnMainOutsideMoves",
            "Cores.Workflow.Faults.OnMainStaleJoinSkips",
            "Cores.Workflow.Faults.OnMainWaitingPasses",
            "Cores.Workflow.Faults.OtherPlaceReport",
            "Cores.Workflow.Faults.OweLeavesPlace",
            "Cores.Workflow.Faults.OwnApprovalAnyReview",
            "Cores.Workflow.Faults.PassLosesWitness",
            "Cores.Workflow.Faults.ProgressAttesterUnreadWaits",
            "Cores.Workflow.Faults.ProgressGateUnreadWaits",
            "Cores.Workflow.Faults.ProgressLackingWaits",
            "Cores.Workflow.Faults.ProgressLinkedRejection",
            "Cores.Workflow.Faults.ProgressMergedGateWaits",
            "Cores.Workflow.Faults.ProgressUnreadWaits",
            "Cores.Workflow.Faults.ReadEntryOfClaim",
            "Cores.Workflow.Faults.ReadOnAnswer",
            "Cores.Workflow.Faults.RecordedResetsApprovedHead",
            "Cores.Workflow.Faults.RejectionCarriesEmptyReport",
            "Cores.Workflow.Faults.ReleaseForgotten",
            "Cores.Workflow.Faults.ReplacementInherits",
            "Cores.Workflow.Faults.RerunReportRefused",
            "Cores.Workflow.Faults.RerunReviewAnyEntry",
            "Cores.Workflow.Faults.RerunRunEnds",
            "Cores.Workflow.Faults.RerunRunMarked",
            "Cores.Workflow.Faults.RerunToldLoadedWhy",
            "Cores.Workflow.Faults.RerunWhyKept",
            "Cores.Workflow.Faults.RerunWithdrawsOwe",
            "Cores.Workflow.Faults.ResetBindsNoMerge",
            "Cores.Workflow.Faults.ResetJoinsWaiting",
            "Cores.Workflow.Faults.ResetKeepsApprovedHead",
            "Cores.Workflow.Faults.ResetKeepsEarlierWhy",
            "Cores.Workflow.Faults.ResetNeedsReruns",
            "Cores.Workflow.Faults.ResetOnApprovedHead",
            "Cores.Workflow.Faults.ResetReruns",
            "Cores.Workflow.Faults.ResetWithdrawsHeld",
            "Cores.Workflow.Faults.ReturnKeepsState",
            "Cores.Workflow.Faults.ReviewOutsideRoundDecides",
            "Cores.Workflow.Faults.RoundCloseRouted",
            "Cores.Workflow.Faults.RoundEarlierRun",
            "Cores.Workflow.Faults.RoundEndedWaits",
            "Cores.Workflow.Faults.RoundInputKeeps",
            "Cores.Workflow.Faults.RoundMergeUnapproved",
            "Cores.Workflow.Faults.RoundMergedReturns",
            "Cores.Workflow.Faults.RoundObligation",
            "Cores.Workflow.Faults.RoundOnlyGate",
            "Cores.Workflow.Faults.RoundOpenRouted",
            "Cores.Workflow.Faults.RoundRejoinKeeps",
            "Cores.Workflow.Faults.RoundRerunsDropped",
            "Cores.Workflow.Faults.RoundSettleSkips",
            "Cores.Workflow.Faults.RoundTakeThrough",
            "Cores.Workflow.Faults.RoundToldTwice",
            "Cores.Workflow.Faults.SettleBindsTaskPull",
            "Cores.Workflow.Faults.SettleKeepsReplaced",
            "Cores.Workflow.Faults.SharesOutsideRound",
            "Cores.Workflow.Faults.StaleBroad",
            "Cores.Workflow.Faults.StaleEntryReowes",
            "Cores.Workflow.Faults.StaleNarrowed",
            "Cores.Workflow.Faults.StaleReviewerDropped",
            "Cores.Workflow.Faults.StartAlwaysWaits",
            "Cores.Workflow.Faults.StartPassOnce",
            "Cores.Workflow.Faults.StartWhileBusy",
            "Cores.Workflow.Faults.StepLeavesMerge",
            "Cores.Workflow.Faults.SupersededRunDelivered",
            "Cores.Workflow.Faults.UntimedReviewEarlier",
            "Cores.Workflow.Faults.WaitingRerunUnlisted",
            "Cores.Workflow.Faults.WaitsOutsideRound",
            "Cores.Workflow.FirstJoinRules",
            "Cores.Workflow.HeldRelease",
            "Cores.Workflow.MergeDoneStep",
            "Cores.Workflow.MergeKept",
            "Cores.Workflow.MergeProgress",
            "Cores.Workflow.MergedNeverBackStep",
            "Cores.Workflow.Progress",
            "Cores.Workflow.ProgressAttestPass",
            "Cores.Workflow.ProgressAvailable",
            "Cores.Workflow.ProgressClose",
            "Cores.Workflow.ProgressCloseActs",
            "Cores.Workflow.ProgressCloseAvail",
            "Cores.Workflow.ProgressCloseCx",
            "Cores.Workflow.ProgressCloseCx2",
            "Cores.Workflow.ProgressCloseCx3",
            "Cores.Workflow.ProgressCloseLacking",
            "Cores.Workflow.ProgressCloseRead",
            "Cores.Workflow.ProgressCloseRoute",
            "Cores.Workflow.ProgressCloseSettle",
            "Cores.Workflow.ProgressCloseVerifying",
            "Cores.Workflow.ProgressCloseWhole",
            "Cores.Workflow.ProgressEntry",
            "Cores.Workflow.ProgressEntryAttest",
            "Cores.Workflow.ProgressEntryMoves",
            "Cores.Workflow.ProgressEvents",
            "Cores.Workflow.ProgressEventsFindings",
            "Cores.Workflow.ProgressEventsWhole",
            "Cores.Workflow.ProgressFact",
            "Cores.Workflow.ProgressFinal",
            "Cores.Workflow.ProgressHeldBlocked",
            "Cores.Workflow.ProgressHeldBridge",
            "Cores.Workflow.ProgressHeldChain",
            "Cores.Workflow.ProgressHolds",
            "Cores.Workflow.ProgressKept",
            "Cores.Workflow.ProgressPassHead",
            "Cores.Workflow.ProgressRelease",
            "Cores.Workflow.ProgressRelease2",
            "Cores.Workflow.ProgressReport",
            "Cores.Workflow.ProgressReportFrame",
            "Cores.Workflow.ProgressReportRound",
            "Cores.Workflow.ProgressReportStill",
            "Cores.Workflow.ProgressReportTaken",
            "Cores.Workflow.ProgressRoundEvent",
            "Cores.Workflow.ProgressSelfCovered",
            "Cores.Workflow.ProgressSettle",
            "Cores.Workflow.ProgressStalls",
            "Cores.Workflow.ProgressStallsReview",
            "Cores.Workflow.ProgressStated",
            "Cores.Workflow.ProgressWhole",
            "Cores.Workflow.ProgressWrites",
            "Cores.Workflow.RejoinRound",
            "Cores.Workflow.ResetRerun",
            "Cores.Workflow.Round",
            "Cores.Workflow.RoundMembers",
            "Cores.Workflow.RoundObligation",
            "Cores.Workflow.SettleRerun",
            "Cores.Workflow.StaleGate",
            "Cores.Workflow.StartAgentExclusive",
            "Cores.Workflow.StartAgentMove",
            "Cores.Workflow.StartAgentRelease",
            "Cores.Workflow.StartAgentReport",
            "Cores.Workflow.StartAgentSettle",
            "Cores.Workflow.StartAgentStep",
            "Cores.Workflow.StartAgentWhole",
            "Cores.Workflow.StartHandedOff",
            "Cores.Workflow.StartOneDecider",
            "Cores.Workflow.StartPasses",
            "Cores.Workflow.StartRunFrame",
            "Cores.Workflow.StartRunOnce",
            "Cores.Workflow.StepKeepsMerge",
            "Cores.Workflow.SupersedingRules",
            "Cores.Workflow.Witnesses.ApprovalBool",
            "Cores.Workflow.Witnesses.ClearedEntryReview",
            "Cores.Workflow.Witnesses.ConflictRead",
            "Cores.Workflow.Witnesses.ConsumeDeciding",
            "Cores.Workflow.Witnesses.DoneUnattested",
            "Cores.Workflow.Witnesses.HeldReview",
            "Cores.Workflow.Witnesses.LinkedOldHead",
            "Cores.Workflow.Witnesses.MergeStateAnswer",
            "Cores.Workflow.Witnesses.ReachFinishedOnMain",
            "Cores.Workflow.Witnesses.ReachMergeMissing",
            "Cores.Workflow.Witnesses.Round",
            "Cores.Workflow.Witnesses.RoundMembers",
            "Cores.Workflow.Witnesses.UntimedReview",
            "Cores.Workflow.Witnesses.WorkStandsGap",
        ],
    },
}

# Each model entry's lean.modules.
MODELS = {
    "close": [
        "Cores.Close",
    ],
    "tree": [
        "Cores.Tree",
    ],
}

# The harness every copy links: its lean.modules and lean.archive.
HARNESS = {
    "archive": "Cores.Core.Link",
    "modules": [
        "Cores.Codec",
        "Cores.Core.OutcomeTests",
    ],
}
