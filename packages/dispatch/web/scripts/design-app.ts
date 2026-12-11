import { join } from "node:path";
import { SHELL_CLASS_FUNCTION_BRANCHES } from "@legion/design/checks/class-branches";
import type {
  DesignApp,
  HeaderCardEntry,
  HeaderCardState,
  HeaderPlace,
} from "@legion/design/checks/design-app";

const source = join(import.meta.dir, "../src");
const API_QUERY_EXCEPTIONS = [
  {
    file: "features/artifacts/ArtifactHeader.tsx",
    text: `\`\${url}?download=true\``,
    reason: "The artifact version download requests the Dispatch API, not a page.",
  },
  {
    file: "features/issue/GitHubLink.tsx",
    text: `api.githubRest(\`\${path}\${separator}per_page=\${pageSize}&page=\${page}\`)`,
    reason: "The pagination parameters belong to a GitHub API request, not a page.",
  },
  {
    file: "features/issue/GitHubLink.tsx",
    text: `\`\${repositoryPath}/actions/runs?head_sha=\${headSHA}\``,
    reason: "The workflow runs path is a GitHub API request URL, not a page.",
  },
] as const;
const ADDRESS_FEATURES = [
  "agents",
  "architecture",
  "artifacts",
  "delivery",
  "inbox",
  "priorities",
  "project",
  "search",
];
const localSwatch = (symbol: string) => ({
  file: join(source, "theme/palette.ts"),
  symbol,
  reason: "Dispatch owns this feature or issue-page swatch in both schemes.",
});

/** Source declarations, not drawn instances: each required header is checked even when it draws
 *  neither a person nor a time. The inventory fixture keeps this list complete. */
function header(
  component: string,
  file: string,
  composition: HeaderCardEntry["composition"],
  places: readonly HeaderPlace[],
  states: readonly HeaderCardState[] = ["idle"]
): HeaderCardEntry {
  return { component, file: join(source, file), composition, places, states };
}

const writeStates = ["pending", "done", "failed"] as const;
const askStates = [...writeStates, "rewriting", "rewritten", "rewrite-failed"] as const;

export const designApp: DesignApp = {
  sourceRoots: [source, join(import.meta.dir, "../../e2e")],
  testRoots: [join(import.meta.dir, "../../e2e")],
  stylesheet: join(source, "styles.css"),
  assetRoots: [join(import.meta.dir, "../public")],
  classModules: [
    join(source, "theme/shell-classes.ts"),
    join(source, "theme/classes.ts"),
    join(source, "features/issue-page/page-looks.ts"),
  ],
  builtDir: join(import.meta.dir, "../dist"),
  functionBranches: [SHELL_CLASS_FUNCTION_BRANCHES],
  headerCards: [
    header(
      "AskHeader",
      "features/ask-body/AskHeader.tsx",
      "card",
      ["issue", "urgency", "kind", "who", "time", "status", "actions"],
      askStates
    ),
    header(
      "NamedAskHeader",
      "features/ask-body/AskHeader.tsx",
      "card",
      ["issue", "urgency", "kind", "who", "time", "status", "actions"],
      askStates
    ),
    header(
      "DrawnAskHeader",
      "features/ask-body/AskHeader.tsx",
      "card",
      ["issue", "urgency", "kind", "who", "time", "status", "actions"],
      askStates
    ),
    header(
      "CardAskHeader",
      "features/ask-body/AskHeader.tsx",
      "card",
      ["issue", "urgency", "kind", "who", "time", "status", "actions"],
      askStates
    ),
    header(
      "RecordAskHeader",
      "features/ask-body/AskHeader.tsx",
      "card",
      ["issue", "urgency", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "BlockAskHeader",
      "features/ask-body/AskHeader.tsx",
      "card",
      ["urgency", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "AskCard",
      "features/inbox/AskCard.tsx",
      "card",
      ["issue", "urgency", "kind", "who", "time", "status", "actions"],
      askStates
    ),
    header(
      "AskBody",
      "features/ask-body/AskBody.tsx",
      "card",
      ["issue", "urgency", "kind", "who", "time", "status", "actions"],
      askStates
    ),
    header(
      "AnsweredAsk",
      "features/ask-body/AskCompletionCard.tsx",
      "card",
      ["issue", "urgency", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "ResolvedAsk",
      "features/ask-body/AskCompletionCard.tsx",
      "card",
      ["issue", "urgency", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "AskBlockCard",
      "features/doc/AskBlockCard.tsx",
      "card",
      ["issue", "urgency", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "InboxCardRow",
      "features/inbox/Inbox.tsx",
      "row",
      ["issue", "urgency", "kind", "who", "status", "actions"],
      writeStates
    ),
    header(
      "ShortRowFrame",
      "features/inbox/Inbox.tsx",
      "row",
      ["issue", "urgency", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "AskShortRow",
      "features/inbox/Inbox.tsx",
      "row",
      ["issue", "urgency", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "ThreadShortRow",
      "features/inbox/Inbox.tsx",
      "row",
      ["issue", "urgency", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "ThreadCardRow",
      "features/inbox/Inbox.tsx",
      "row",
      ["issue", "urgency", "kind", "time", "actions"],
      writeStates
    ),
    header(
      "ThreadRowCard",
      "features/inbox/ThreadRowCard.tsx",
      "card",
      ["issue", "urgency", "kind", "time", "actions"],
      writeStates
    ),
    header(
      "ReadingPaneHead",
      "features/inbox/ReadingPaneHead.tsx",
      "card",
      ["issue", "urgency", "status", "actions"],
      writeStates
    ),
    header(
      "ThreadPaneHead",
      "features/inbox/ReadingPaneHead.tsx",
      "card",
      ["issue", "status", "actions"],
      writeStates
    ),
    header("ThreadTurnView", "features/inbox/ThreadBody.tsx", "card", [
      "issue",
      "who",
      "time",
      "status",
    ]),
    header("AskReply", "features/inbox/AskThread.tsx", "card", ["issue", "who", "time", "actions"]),
    header(
      "NodeRow",
      "features/issue-page/NodeRow.tsx",
      "row",
      ["issue", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header("RowMargin", "features/issue-page/NodeRow.tsx", "row", [
      "kind",
      "who",
      "time",
      "status",
    ]),
    header("ThreadRow", "features/issue-page/threads/ThreadRow.tsx", "row", [
      "issue",
      "kind",
      "who",
      "time",
      "status",
    ]),
    header("OpenedRecord", "features/issue-page/threads/ThreadRecord.tsx", "card", [
      "issue",
      "kind",
      "actions",
    ]),
    header(
      "RecordEntry",
      "features/issue-page/threads/RecordEntry.tsx",
      "card",
      ["who", "time", "actions"],
      writeStates
    ),
    header(
      "DecisionCard",
      "features/margin/DecisionCard.tsx",
      "card",
      ["issue", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "ThreadCard",
      "features/margin/ThreadCard.tsx",
      "card",
      ["kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header("CommentBody", "features/margin/ThreadCard.tsx", "card", ["who", "time", "actions"]),
    header(
      "HandoffTurn",
      "features/conversation/HandoffTurn.tsx",
      "card",
      ["kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "MessageTurn",
      "features/conversation/ConversationCards.tsx",
      "card",
      ["who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "ReplyTurn",
      "features/conversation/ReplyTurn.tsx",
      "card",
      ["who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "CommentTurn",
      "features/conversation/ConversationCards.tsx",
      "card",
      ["who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "TargetedMessageTurn",
      "features/conversation/ConversationCards.tsx",
      "card",
      ["who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "TargetedMessageCard",
      "features/conversation/TargetedMessageCard.tsx",
      "card",
      ["who", "time", "status", "actions"],
      writeStates
    ),
    header("EntryView", "features/dashboard/ThreadItem.tsx", "row", ["who", "time"]),
    header(
      "DecisionCard",
      "features/decision-card/DecisionCard.tsx",
      "card",
      ["issue", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "DecisionsRow",
      "features/issue-page/decisions-filter/DecisionsRow.tsx",
      "row",
      ["issue", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "AgentRow",
      "features/agents/AgentsPage.tsx",
      "row",
      ["issue", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "UserMessage",
      "features/agent-view/AgentThread.tsx",
      "card",
      ["issue", "who", "status"],
      writeStates
    ),
    header("AssistantMessage", "features/agent-view/AgentThread.tsx", "card", ["who", "status"]),
    header("BroadcastsPage", "features/agents/BroadcastsPage.tsx", "row", [
      "kind",
      "who",
      "time",
      "status",
    ]),
    header(
      "BroadcastRecipientRow",
      "features/agents/BroadcastPage.tsx",
      "row",
      ["who", "time", "status", "actions"],
      writeStates
    ),
    header("DocumentRow", "features/project/DocumentList.tsx", "row", [
      "issue",
      "kind",
      "time",
      "status",
      "actions",
    ]),
    header(
      "ArtifactRow",
      "features/artifacts/ArtifactsTab.tsx",
      "row",
      ["issue", "kind", "time", "status", "actions"],
      writeStates
    ),
    header(
      "ArtifactHeader",
      "features/artifacts/ArtifactHeader.tsx",
      "card",
      ["issue", "who", "status", "actions"],
      writeStates
    ),
    header("MachineList", "features/machines/ui/MachineList.tsx", "row", ["issue", "status"]),
    header("ServerPart", "features/machines/MachinePage.tsx", "card", [
      "issue",
      "status",
      "actions",
    ]),
    header("PersonPage", "features/people/PersonPage.tsx", "row", [
      "issue",
      "kind",
      "time",
      "status",
      "actions",
    ]),
    header("TaskSection", "features/steps/StepsTab.tsx", "card", ["issue", "kind", "status"]),
    header("Task", "features/plan/PlanTab.tsx", "row", ["issue"]),
    header("Check", "features/verification/VerificationTab.tsx", "card", [
      "issue",
      "who",
      "status",
    ]),
    header(
      "ActivityTab",
      "features/activity/ActivityTab.tsx",
      "row",
      ["who", "time", "actions"],
      writeStates
    ),
    header(
      "AnswerRow",
      "features/answers/AnswersPage.tsx",
      "row",
      ["issue", "time", "status", "actions"],
      writeStates
    ),
    header(
      "IssueCard",
      "features/project/IssueBoard.tsx",
      "card",
      ["issue", "urgency", "who", "status", "actions"],
      writeStates
    ),
    header("ChildrenTab", "features/issue/ChildrenTab.tsx", "row", ["issue", "time", "status"]),
    header("IssuePreview", "features/refs/RefPreview.tsx", "card", ["issue", "urgency", "status"]),
    header("AskPreview", "features/refs/RefPreview.tsx", "card", ["issue", "status"]),
    header("CommentPreview", "features/refs/RefPreview.tsx", "card", ["who", "status"]),
    header("MessagePreview", "features/refs/RefPreview.tsx", "card", ["who", "status"]),
    header("DispatchUnfurl", "features/refs/Unfurl.tsx", "card", ["issue", "status"]),
    header("GitHubUnfurl", "features/refs/Unfurl.tsx", "card", ["issue", "status"]),
    header("RequestSummary", "features/credentials/CredentialRequestsSection.tsx", "row", [
      "issue",
      "kind",
      "time",
    ]),
    header(
      "PendingRowLine",
      "features/credentials/CredentialRequestsSection.tsx",
      "row",
      ["issue", "kind", "time", "actions"],
      writeStates
    ),
    header(
      "ExpiredRowLines",
      "features/credentials/CredentialRequestsSection.tsx",
      "row",
      ["issue", "kind", "time", "status", "actions"],
      writeStates
    ),
    header("RowHead", "features/architecture/AttachmentLists.tsx", "row", ["issue", "status"]),
    header(
      "UnassignedRow",
      "features/architecture/AttachmentLists.tsx",
      "row",
      ["issue", "status", "actions"],
      writeStates
    ),
    header("RelatedItemRow", "features/issue/RelatedItems.tsx", "row", ["issue", "kind", "status"]),
    header("Row", "features/issue-page/IssueCollaboratorList.tsx", "row", ["who"]),
    header("Row", "features/issue/CollaboratorsTab.tsx", "row", ["who"]),
    header("GroupHeading", "features/issue-page/spec-filter/SpecFilterBody.tsx", "row", [
      "issue",
      "kind",
      "who",
      "time",
    ]),
    header(
      "DecisionCell",
      "features/issue-page/spec-filter/SpecFilterBody.tsx",
      "row",
      ["issue", "kind", "who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "Statement",
      "features/issue-page/spec-filter/SpecFilterBody.tsx",
      "row",
      ["issue", "status", "actions"],
      writeStates
    ),
    header(
      "Statement",
      "features/issue-page/verification-filter/VerificationFilterBody.tsx",
      "row",
      ["issue", "status", "actions"],
      writeStates
    ),
    header(
      "Check",
      "features/issue-page/verification-filter/VerificationFilterBody.tsx",
      "row",
      ["issue", "status", "actions"],
      writeStates
    ),
    header(
      "LatestResult",
      "features/issue-page/verification-filter/VerificationFilterBody.tsx",
      "row",
      ["issue", "who", "time", "status"]
    ),
    header("BarRow", "features/issue-page/plan-filter/PlanFilterBody.tsx", "row", [
      "issue",
      "urgency",
      "kind",
    ]),
    header("CycleLine", "features/issue-page/plan-filter/PlanFilterBody.tsx", "row", ["issue"]),
    header("CycleRow", "features/issue-page/plan-filter/PlanFilterBody.tsx", "row", ["issue"]),
    header(
      "Entry",
      "features/issue-page/history-entries.tsx",
      "row",
      ["issue", "kind", "who", "time", "actions"],
      writeStates
    ),
    header(
      "HandoffParts",
      "features/issue-page/history-entries.tsx",
      "row",
      ["issue", "kind", "who", "time", "actions"],
      writeStates
    ),
    header(
      "Turn",
      "features/issue-page/history-entries.tsx",
      "row",
      ["who", "time", "actions"],
      writeStates
    ),
    header(
      "AgentTargetedMessage",
      "features/agents/AgentsPage.tsx",
      "card",
      ["who", "time", "status", "actions"],
      writeStates
    ),
    header(
      "AgentExchangeReply",
      "features/agents/AgentsPage.tsx",
      "card",
      ["who", "time", "status", "actions"],
      writeStates
    ),
    header("ComponentRow", "features/architecture/ArchitecturePage.tsx", "row", [
      "issue",
      "status",
      "actions",
    ]),
    header("ComponentDetails", "features/architecture/ComponentDetails.tsx", "card", [
      "issue",
      "status",
    ]),
    header("WorkRow", "features/architecture/ComponentDetails.tsx", "row", [
      "issue",
      "time",
      "status",
      "actions",
    ]),
    header(
      "NotArchitecturalRow",
      "features/architecture/AttachmentLists.tsx",
      "row",
      ["issue", "status", "actions"],
      writeStates
    ),
    header(
      "RetiredRow",
      "features/architecture/AttachmentLists.tsx",
      "row",
      ["issue", "status", "actions"],
      writeStates
    ),
    header("ReferenceLinkRow", "features/artifacts/ArtifactsTab.tsx", "row", [
      "issue",
      "kind",
      "status",
    ]),
    header(
      "GroupCard",
      "features/delivery/SessionGroupsEditor.tsx",
      "card",
      ["issue", "who", "status", "actions"],
      writeStates
    ),
  ],
  exemptions: {
    rawColorDirectories: [join(source, "theme")],
    literalFiles: [join(source, "theme/palette.ts")],
    tokenExcludeRoots: [join(import.meta.dir, "../../e2e")],
    // checkboxAccent sets accent-color, not text. disclosureButtonText uses TEXT_DISABLED's
    // WCAG-exempt resting shade for a non-active control (SC 1.4.11).
    textIdentifiers: ["checkboxAccent", "disclosureButtonText"],
    // The asymmetric error-code-block pair reuses primary text on surface in light and danger
    // callout text in dark, so it needs no third contrast registration.
    pairs: ["errorCodeBlockText|errorCodeBlockBg"],
    apiQueries: API_QUERY_EXCEPTIONS,
    addressFeatures: ADDRESS_FEATURES,
    controlRoots: [join(source, "features")],
    swatchModules: [join(source, "theme/palette.ts")],
    structural: [
      {
        file: join(source, "features/issue/parent-status/ParentStatusDialog.tsx"),
        original: join(import.meta.dir, "../../../design/src/components/ConfirmDialog.tsx"),
        reason:
          "the parent-status dialog keeps its own markup, as every feature dialog does; it shares the confirm dialog's frame",
      },
      {
        file: join(import.meta.dir, "../../e2e/foot-probe.ts"),
        original: join(import.meta.dir, "../../../design/src/hooks/useFootInset.ts"),
        reason:
          "the browser probe repeats the foot-inset measurement inside the page, which Playwright evaluates with no import of the package",
      },
    ],
  },
  minimums: {
    rawColors: 20,
    themeTokens: 500,
    contrast: 20,
    components: 20,
    backgrounds: 15,
    texts: 30,
    registeredPairs: 20,
    controls: 200,
    classes: 50,
  },
  local: [
    localSwatch("PAGE_PAPER"),
    {
      file: join(source, "features/inbox/inbox-row.ts"),
      symbol: "ROW_SELECTOR",
      reason: "A product row selector that shares the package name, not a copy.",
    },
    {
      file: join(source, "features/issue-page/issue-tree.ts"),
      symbol: "TreeNode",
      reason: "A domain graph tree node type that shares the package name, not a copy.",
    },
    {
      file: join(import.meta.dir, "../../e2e/__tests__/committed-tree.ts"),
      symbol: "Tree",
      reason: "A git committed-tree test helper type that shares the package name, not a copy.",
    },
    {
      file: join(source, "features/issue-page/PullRequestLink.tsx"),
      symbol: "PullRequestLink",
      reason:
        "Pre-migration Dispatch pull-request link; replaced by foundation PullRequestLink in surface moves.",
    },
    {
      file: join(source, "features/steps/StepsTab.tsx"),
      symbol: "Time",
      reason:
        "Pre-migration StepsTab local time helper; replaced by foundation Time in surface moves.",
    },
    {
      file: join(source, "features/issue-page/history-entries.tsx"),
      symbol: "TimeValue",
      reason:
        "Pre-migration history entry time helper; replaced by foundation Time in surface moves.",
    },
    {
      file: join(import.meta.dir, "../../e2e/shard-split.ts"),
      symbol: "Row",
      reason: "A Playwright shard-split timing row type that shares the package name, not a copy.",
    },
    {
      file: join(import.meta.dir, "../../e2e/tools/check-slow-rows.ts"),
      symbol: "Row",
      reason: "A slow-row check record type that shares the package name, not a copy.",
    },
    {
      file: join(source, "features/issue-page/details-leaves.tsx"),
      symbol: "Row",
      reason: "Pre-migration issue-page details leaf row; replaced or renamed in surface moves.",
    },
    {
      file: join(source, "features/issue-page/shared-controls-fixture.tsx"),
      symbol: "colourOf",
      reason: "classifies utility names in a test fixture; draws no colour",
    },
    ...[
      "PAGE_INK",
      "PAGE_WORDS",
      "PAGE_MUTED",
      "PAGE_QUIET",
      "PAGE_LINE",
      "PAGE_HAIR",
      "PAGE_PANE",
      "PAGE_MARK",
      "PAGE_GUIDE",
      "PAGE_BULLET",
      "PAGE_QUESTION",
      "PAGE_QUESTION_TINT",
      "PAGE_PERSON_TINT",
      "PAGE_DECISION",
      "PAGE_DECISION_TINT",
      "PAGE_STATEMENT",
      "PAGE_STATEMENT_TINT",
      "PAGE_CHECK",
      "PAGE_CHECK_TINT",
      "PAGE_STEP",
      "PAGE_STEP_TINT",
      "PAGE_CHILD",
      "PAGE_CHILD_TINT",
      "PAGE_LENS",
      "PAGE_LENS_TINT",
      "PAGE_AGENT",
      "PAGE_ISSUE",
      "PAGE_WAITING",
      "PAGE_WAITING_TINT",
      "PAGE_WAITING_TEXT",
      "PAGE_PASSED",
      "PAGE_FAILED",
      "PAGE_NOT_RUN",
      "PAGE_IN_PROGRESS",
      "ICON_RAIL_TEXT",
      "ICON_RAIL_ACCENT",
      "ICON_RAIL_ACTIVE",
      "SLATE_100",
      "SLATE_400",
      "SLATE_500",
      "SLATE_800",
      "SLATE_900",
      "SLATE_950",
      "BLUE_400",
      "VIOLET_400",
      "ORANGE_300",
      "ORANGE_950",
      "GREEN_400",
      "RED_400",
      "AMBER_400",
      "ORANGE_700_V3",
      "VIOLET_600_V3",
      "PURE_WHITE",
    ].map(localSwatch),
    {
      file: join(source, "styles.css"),
      selector: "@theme",
      reason:
        "Dispatch owns its feature and page tokens; shared token overrides are still refused.",
    },
    {
      file: join(source, "styles.css"),
      selector: "@theme static",
      reason: "Dispatch owns its chart and presence tokens.",
    },
    {
      file: join(source, "styles.css"),
      selector: "@media (prefers-color-scheme: dark) { :root }",
      reason: "Dispatch owns its feature and page tokens' dark values.",
    },
  ],
};
