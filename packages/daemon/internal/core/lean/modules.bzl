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
    "Cores.Workflow.AgentWaitRules": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Attest": [
        "Cores.Workflow.GoText",
        "Cores.Workflow.Held",
        "Cores.Workflow.Stepping",
    ],
    "Cores.Workflow.AttestRules": [
        "Cores.Workflow.RoundRules",
    ],
    "Cores.Workflow.C5": [
        "Cores.Workflow.AgentWaitRules",
        "Cores.Workflow.C5Frames",
        "Cores.Workflow.C5Reach",
        "Cores.Workflow.EntryZeroRuns",
        "Cores.Workflow.PullRequestMergeWitness",
        "Cores.Workflow.Rows.InputsOf",
        "Cores.Workflow.S6Judge",
        "Cores.Workflow.SettleWaits",
    ],
    "Cores.Workflow.C5Frames": [
        "Cores.Workflow.ProofsBase",
    ],
    "Cores.Workflow.C5Reach": [
        "Cores.Workflow.C5Frames",
        "Cores.Workflow.ProofsReturn",
        "Cores.Workflow.ProofsSettle",
        "Cores.Workflow.Rows.Return",
    ],
    "Cores.Workflow.CaseRules": [
        "Cores.Workflow.SupersedingRules",
    ],
    "Cores.Workflow.Codec": [
        "Cores.Codec",
        "Cores.Workflow.Types",
    ],
    "Cores.Workflow.EntryZeroRuns": [
        "Cores.Workflow.CaseRules",
    ],
    "Cores.Workflow.Fact": [
        "Cores.Workflow.ReviewHandler",
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Faults.Compare": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.GateRules": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.GoText": [
        "Cores.Workflow.Types",
    ],
    "Cores.Workflow.Held": [
        "Cores.Workflow.Stepping",
    ],
    "Cores.Workflow.Link": [
        "Cores.Workflow.Codec",
        "Cores.Workflow.Fact",
        "Cores.Workflow.Faults.Compare",
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.Merger": [
        "Cores.Workflow.Stepping",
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
    "Cores.Workflow.ReportEffects": [
        "Cores.Workflow.Attest",
        "Cores.Workflow.Tree",
    ],
    "Cores.Workflow.RequestWords": [
        "Cores.Workflow.Tree",
    ],
    "Cores.Workflow.Review": [
        "Cores.Workflow.Attest",
        "Cores.Workflow.Held",
    ],
    "Cores.Workflow.ReviewHandler": [
        "Cores.Workflow.GateRules",
    ],
    "Cores.Workflow.RoundRules": [
        "Cores.Workflow.Review",
    ],
    "Cores.Workflow.Rows.Effects": [
        "Cores.Workflow.Rows.Frame",
    ],
    "Cores.Workflow.Rows.EnterFields": [
        "Cores.Workflow.Rows.Frame",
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
    "Cores.Workflow.Rows.Return": [
        "Cores.Workflow.Rows.Frame",
    ],
    "Cores.Workflow.Rows.StartsExact": [
        "Cores.Workflow.Rows.Effects",
    ],
    "Cores.Workflow.S6Judge": [
        "Cores.Workflow.C5Frames",
    ],
    "Cores.Workflow.SettleRepeat": [
        "Cores.Workflow.Step",
    ],
    "Cores.Workflow.SettleWaits": [
        "Cores.Workflow.ProofsSettle",
        "Cores.Workflow.Rows.EnterFields",
    ],
    "Cores.Workflow.Step": [
        "Cores.Workflow.Merger",
        "Cores.Workflow.ReportEffects",
        "Cores.Workflow.RequestWords",
        "Cores.Workflow.Techread",
        "Cores.Workflow.Tree",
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
            "Cores.Daemon.WorkflowRun",
            "Cores.Daemon.WorkflowWitnesses",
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
