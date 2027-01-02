import {
  type Ask,
  DISPATCH_READING_SURFACES,
  type DispatchReadingSurface,
} from "@legion/contracts";

import { pinnedItemMarker } from "../web/src/features/issue/pins";
import { agentRow, setLiveSessions } from "./agents";
import { withAnswerCard } from "./answer-card-option";
import {
  answerAsk,
  createArtifactComment,
  createAsk,
  createBroadcast,
  createComment,
  createDirectPost,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createPriority,
  createProject,
  createProjectDocument,
  editArtifact,
  editAsk,
  getArtifactText,
  getArtifactVersion,
  getComment,
  getMyState,
  listPriorities,
  publishAgentStreamFrame,
  putArchitectureSource,
  putIssueState,
  replyToCommentDelivery,
  replyToDirectPost,
  requestApproval,
  resolveAsk,
  reviewArtifact,
  rewriteAsk,
  syncArchitectureSource,
  withOpenedAsk,
} from "./api";
import { askNow, asTester, badgeOf, keptRewrite, rewriteRule } from "./ask-card";
import type { WaitingItem } from "./dashboard-seed";
import { itemOf, waitingOf } from "./dashboard-support";
import {
  connectedDot,
  documentEditor,
  indexedBlockAsk,
  openedThreadCard,
  openSpec,
  setSheet,
} from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { setModelRules } from "./fake-model-helpers";
import {
  answerCard,
  answerEntries,
  askCard,
  inboxPane,
  inboxRow,
  openAnswered,
  selectRow,
} from "./inbox-pane";
import { asSession, replyRowId } from "./inbox-threads";
import { issueFootReferences } from "./issue-details";
import { blockNode, focusRow, nodeRow, openIssue, READER, rowWords } from "./issue-page-g";
import {
  daemonOf,
  handoffFieldsOf,
  handoffLineOf,
  historyItem,
  historyPanel,
} from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { modKey } from "./keyboard-palette";
import { frontLiveView } from "./live-views";
import { sql } from "./psql";
import {
  COMPONENT_ID,
  COMPONENT_REPO,
  COMPONENT_TITLE,
  collapsedMarginThread,
  conversationTurn,
  expandedComment,
  openMarginThread,
  referenceSession,
  SESSION_ID,
  SESSION_TITLE,
} from "./reference-surfaces";
import { searchable } from "./search";
import { sqlLiteral } from "./seed";
import { DIRECT_POST_REFUSED, refusePosts } from "./sends";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const PROJECT = "CORE";
const ANCHOR = "The table records the release checks.";
const STATEMENT = "table-layout";
const TABLE_NOTE = "table-note";
const DECISION = "Store the release checks";
const QUESTION = "Which checks should run first?";
const FOOTER_ASK = "release-check-order";
const ORIGINAL_ASK = "release-check-wording";
const HANDOFF_SUMMARY = '[data-handoff-field="summary"]';
const AGENT = asSession(referenceSession);
const BACKLINK_DESKTOP_WIDTH = 800;
const EDITOR_LIBRARY = /\/assets\/lib-[\w-]{8}\.js$/;
export const POST_TABLE = "div.dispatch-markdown table";
export const SPEC_PLACE = "spec on its own page";

const REQUIRED_POST_PLACES = [
  "margin-comment-body",
  "inbox-thread-turn",
  "ask-card-question",
  "margin-comment-body (Conversation root)",
  "conversation-handoff-body",
  "agent-turn-text",
] as const;

export const ROW_TEXT_PLACES = [
  "ask-option-text (Dashboard option label)",
  "ask-option-text (Dashboard option description)",
  "earlier-chosen-option (Dashboard thread's earlier answer)",
  "resolved-ask (Threads record's resolution reason)",
] as const;
export type RowTextPlace = (typeof ROW_TEXT_PLACES)[number];

type OpenPlace = () => Promise<Locator>;
type NamedPlace = { group?: PostPlaceGroup; name: string; open: OpenPlace };

export type StoredSource = () => Promise<string>;

type OpenEditor = () => Promise<{ readonly scope: Locator; readonly stored: StoredSource }>;

type PostPlaceGroup = "agents" | "asks" | "conversation" | "documents" | "inbox" | "issue-page";
export type BlockPlaceGroup = "editors" | "posts" | PostPlaceGroup;

export type PlaceMount = "post" | "editor";

export function tableIn(scope: Locator, mount: PlaceMount): Locator {
  return scope.locator(mount === "post" ? POST_TABLE : "table");
}

interface PostPlace {
  alternate?: NamedPlace;
  group: PostPlaceGroup;
  open: OpenPlace;
}

function postPlaces(group: PostPlaceGroup) {
  return (open: OpenPlace, alternate?: NamedPlace): PostPlace => ({
    alternate,
    group,
    open,
  });
}

const agents = postPlaces("agents");
const turns = postPlaces("conversation");
const issuePage = postPlaces("issue-page");
const documents = postPlaces("documents");
const inbox = postPlaces("inbox");
const asks = postPlaces("asks");

type ReadingMount =
  | { readonly kind: "body"; readonly places: readonly string[] }
  | {
      readonly kind: "card" | "inline" | "no table" | "plain" | "preview";
      readonly reason: string;
    };

const body = (...places: string[]): ReadingMount => ({ kind: "body", places });
const preview = (reason: string): ReadingMount => ({ kind: "preview", reason });
const inline = (reason: string): ReadingMount => ({ kind: "inline", reason });

const READING_MOUNTS: Partial<
  Record<DispatchReadingSurface, Readonly<Record<string, ReadingMount>>>
> = {
  "activity-event-body": {
    "features/activity/EventBody.tsx AskEventBody #1": body("activity-event-body (ask question)"),
    "features/activity/EventBody.tsx AskEventBody #2": body("activity-event-body (ask answer)"),
    "features/activity/EventBody.tsx AskEventBody #3": inline(
      "AskEventBody's replaced answer, struck through in the `was:` line"
    ),
    "features/activity/EventBody.tsx AskEventBody #4": inline(
      "AskEventBody's resolution reason, in the line after AskResolutionLine"
    ),
    "features/activity/EventBody.tsx EventBody": body("activity-event-body"),
  },
  "agent-event-words": {
    "features/agent-view/AgentThread.tsx EventPart #1": inline(
      "EventPart's source heading, under the diff host, which paints plain text"
    ),
    "features/agent-view/AgentThread.tsx EventPart #2": inline(
      "EventPart's event words, under the diff host, which paints plain text"
    ),
  },
  "agent-held-send": {
    "features/conversation/PendingSendTurn.tsx PendingSendTurn": body("agent-held-send"),
  },
  "agent-turn-reasoning": {
    "features/agent-view/reasoning-body.tsx Reasoning": body("agent-turn-reasoning"),
  },
  "agent-turn-text": {
    "features/agent-view/AgentThread.tsx MarkdownText": body("agent-turn-text"),
    "features/going/card/AnswerPanel.tsx AnswerBody": body("agent-turn-text (command bar answer)"),
  },
  "agents-row-message": {
    "features/agents/AgentExchange.tsx AgentTargetedMessage": body(
      "agents-row-message",
      "agents-row-message (direct-message)"
    ),
  },
  "agents-row-reply": {
    "features/agents/AgentExchange.tsx AgentExchangeReply": body(
      "agents-row-reply",
      "agents-row-reply (direct-message)"
    ),
  },
  "answered-ask": {
    "features/ask-body/AskAnswerResult.tsx AskAnswerResult": body("answered-ask (result note)"),
    "features/ask-body/AskCompletionCard.tsx framed question": body("answered-ask"),
    "features/ask-body/AskCompletionCard.tsx compact question": body(
      "answered-ask (compact question)"
    ),
    "features/ask-body/AskCompletionCard.tsx Other answer": body("answered-ask (Other answer)"),
    "features/ask-body/AskCompletionCard.tsx answer text": body("answered-ask (answer text)"),
  },
  "answers-answer": { "features/inbox/DonePane.tsx RecordEntry": body("answers-answer") },
  "answers-chosen-options": {
    "features/inbox/DonePane.tsx RecordEntry": inline("RecordEntry's chosen option, in its pill"),
    "features/issue-page/NodeRow.tsx AnswerChoices": inline(
      "AnswerChoices' chosen option in an outline row"
    ),
  },
  "answers-reply": {
    "features/inbox/DonePane.tsx RecordEntry": preview(
      "RecordEntry's reply, clamped to three lines"
    ),
  },
  "answers-subject": {
    "features/inbox/InboxRows.tsx AnsweredShortRow": preview(
      "AnsweredShortRow's question in Done's list, one or two lines"
    ),
    "features/inbox/DonePane.tsx DoneAskCard (failed read)": body("answers-subject"),
  },
  "approval-ask-question": {
    "features/inbox/ReadingPane.tsx ApprovalBody": body("approval-ask-question"),
  },
  "approval-review-reason": {
    "features/doc/ApprovalChip.tsx ReviewsDialog": body("approval-review-reason"),
    "features/issue/ApprovalSteps.tsx StepReason": inline(
      "StepReason's line under the design gate's steps in a root issue's header"
    ),
  },
  "ask-answer-history": {
    "features/ask-body/AskCompletionCard.tsx AskAnswerHistory": body("ask-answer-history"),
  },
  "ask-card-question": {
    "features/ask-body/AskBody.tsx original or draft question portal": body(
      "ask-card-question (original wording in a decision block)"
    ),
    "features/ask-body/AskBody.tsx saved question portal": {
      kind: "no table",
      reason: "The saved Rewrite receipt holds only question paragraphs from the decision block",
    },
    "features/ask-body/AskBody.tsx card question": body("ask-card-question"),
  },
  "ask-edit-history": {
    "features/ask-body/AskCompletionCard.tsx AskEditHistory": body("ask-edit-history"),
  },
  "ask-option-text": {
    "features/ask-body/AskOptionRow.tsx OptionText #1 under markdownText": inline(
      "OptionText's option label"
    ),
    "features/ask-body/AskOptionRow.tsx OptionText #1 under rowText": body(
      "ask-option-text (Dashboard option label)"
    ),
    "features/ask-body/AskOptionRow.tsx OptionText #2 under markdownText": inline(
      "OptionText's option description"
    ),
    "features/ask-body/AskOptionRow.tsx OptionText #2 under rowText": body(
      "ask-option-text (Dashboard option description)"
    ),
    "features/issue-page/NodeRow.tsx NodeOptions #1": inline(
      "NodeOptions' option label in an outline row"
    ),
    "features/issue-page/NodeRow.tsx NodeOptions #2": inline(
      "NodeOptions' option description in an outline row"
    ),
  },
  "ask-thread-reply": {
    "features/inbox/AskThread.tsx AskReply": body(
      "ask-thread-reply",
      "ask-thread-reply (document footer)"
    ),
  },
  "body-reference-cards": {
    "features/refs/MarkdownBody.tsx PaintedBody": {
      kind: "card",
      reason: "PaintedBody's cards under a body of references alone (`UnfurlRead`)",
    },
  },
  "broadcast-recipient-reply": {
    "features/agents/BroadcastPage.tsx BroadcastRecipientRow": body("broadcast-recipient-reply"),
  },
  "broadcast-send-row": {
    "features/agents/BroadcastSends.tsx BroadcastSends #1": preview(
      "BroadcastSends' row of a made broadcast, one line"
    ),
    "features/agents/BroadcastSends.tsx BroadcastSends #2": preview(
      "BroadcastSends' row of a send not made yet, one line"
    ),
  },
  "broadcast-sent-body": {
    "features/agents/BroadcastPage.tsx BroadcastPage": body("broadcast-sent-body"),
  },
  "broadcasts-list-body": {
    "features/agents/BroadcastsPage.tsx BroadcastsPage": preview(
      "BroadcastsPage's row, one line inside the row's link"
    ),
  },
  "component-prose": {
    "features/architecture/ComponentDetails.tsx ComponentDetails": body("component-prose"),
  },
  "conversation-handoff-body": {
    "features/conversation/HandoffTurn.tsx HandoffFields #1": body(
      "conversation-handoff-body (seeded legacy row)"
    ),
    "features/conversation/HandoffTurn.tsx HandoffFields #2": body("conversation-handoff-body"),
  },
  "dispatch-reference-card": {
    "features/refs/Unfurl.tsx DispatchUnfurl": preview(
      "DispatchUnfurl's description, inside the card's link"
    ),
  },
  "earlier-chosen-option": {
    "features/activity/EventBody.tsx AskEventBody": inline(
      "AskEventBody's option a replaced answer chose, in the `was:` line"
    ),
    "features/ask-body/AskCompletionCard.tsx AskAnswerHistory under markdownText": inline(
      "AskAnswerHistory's options an earlier answer chose, in one line"
    ),
    "features/ask-body/AskCompletionCard.tsx AskAnswerHistory under rowText": body(
      "earlier-chosen-option (Dashboard thread's earlier answer)"
    ),
  },
  "event-line": {
    "features/activity/SentenceParts.tsx SentenceParts #1": preview(
      "SentenceParts' event line, clamped to one line"
    ),
    "features/activity/SentenceParts.tsx SentenceParts #2": inline(
      "SentenceParts' event line, a sentence with the event's words"
    ),
  },
  "inbox-ask-row": {
    "features/inbox/AskShortRow.tsx AskShortRow": preview(
      "AskShortRow's question in the Inbox list, one or two lines"
    ),
  },
  "inbox-thread-title": {
    "features/inbox/ThreadTitle.tsx ThreadLine": {
      kind: "plain",
      reason: "ThreadLine's words for the row's checkbox and Dismiss names, which hold no markup",
    },
    "features/inbox/ThreadTitle.tsx ThreadTitle": preview("ThreadTitle's row title, one line"),
  },
  "inbox-thread-turn": {
    "features/inbox/ThreadBody.tsx ThreadTurnView": body("inbox-thread-turn"),
  },
  "issue-components-reason": {
    "features/issue/IssueComponentsLine.tsx IssueComponentsLine": inline(
      "IssueComponentsLine's reason, in the components line"
    ),
  },
  "issue-decision": {
    "features/issue/DecisionsPanel.tsx DecisionBlocks #1": {
      kind: "no table",
      reason: "DecisionBlocks draws only the paragraph beginning with Unsure: in this mount",
    },
    "features/issue/DecisionsPanel.tsx DecisionBlocks #2": body("issue-decision"),
    "features/issue/DecisionsPanel.tsx TabDecision": inline(
      "TabDecision's heading of the decision card"
    ),
  },
  "issue-page-history-handoff-body": {
    "features/issue-page/HistoryHandoff.tsx HandoffFields #1": body(
      "issue-page-history-handoff-body (seeded legacy row)"
    ),
    "features/issue-page/HistoryHandoff.tsx HandoffFields #2": body(
      "issue-page-history-handoff-body"
    ),
  },
  "issue-page-history-turn": {
    "features/issue-page/history-entries.tsx Turn": body(
      "issue-page-history-turn",
      "issue-page-history-turn (legacy message address)"
    ),
  },
  "margin-comment-body": {
    "features/margin/ThreadCard.tsx CommentBody #1": body(
      "margin-comment-body",
      "margin-comment-body (suggestion note)",
      "margin-comment-body (Conversation root)",
      "margin-comment-body (Conversation targeted comment)"
    ),
    "features/margin/ThreadCard.tsx CommentBody #2": body(
      "margin-comment-body (Conversation reply)"
    ),
  },
  "margin-decision-passage": {
    "features/margin/DecisionCard.tsx DecisionCard": inline(
      "DecisionCard's heading of the margin card"
    ),
    "features/margin/DecisionCard.tsx MarginDecisionText": body("margin-decision-passage"),
  },
  "margin-pinned-conversation": {
    "features/margin/PinnedTab.tsx PinnedTab": body(
      "margin-pinned-conversation",
      "margin-pinned-conversation (legacy message pin)"
    ),
  },
  "margin-suggestion-diff": {
    "features/margin/ThreadCard.tsx SuggestionDiff #1": inline(
      "SuggestionDiff's struck quote, inside `<del>`"
    ),
    "features/margin/ThreadCard.tsx SuggestionDiff #2": inline(
      "SuggestionDiff's replacement, inside `<ins>`"
    ),
  },
  "margin-thread-preview": {
    "features/margin/ThreadCard.tsx CollapsedRootPreview": preview(
      "CollapsedRootPreview's root of a closed thread"
    ),
  },
  "my-reply-subject": {
    "features/inbox/ThreadPane.tsx ThreadSubject": preview("ThreadSubject's heading, one line"),
  },
  "node-row-words": { "features/issue-page/RowText.tsx DrawnText": body("node-row-words") },
  "not-architectural-reason": {
    "features/architecture/AttachmentLists.tsx NotArchitecturalRow": inline(
      "NotArchitecturalRow's reason, in its paragraph"
    ),
  },
  "person-node-title": {
    "features/people/PersonPage.tsx PersonPage": preview("PersonPage's first line of a node"),
  },
  "reference-hover-card": {
    "app.tsx AppShell": {
      kind: "card",
      reason: "the shell's one hover card host (`RefPreviewHost`), whose text RefPreview previews",
    },
    "features/refs/RefPreview.tsx Body": preview(
      "RefPreview's body under the hover card's title, three lines"
    ),
  },
  "reference-hover-card-ask": {
    "features/refs/RefPreview.tsx AskPreview": preview(
      "AskPreview's question in the hover card, two lines"
    ),
  },
  "referenced-by-excerpt": {
    "features/refs/ReferencedBy.tsx Excerpt #1": body(
      "referenced-by-excerpt (new issue page Details)"
    ),
    "features/refs/ReferencedBy.tsx Excerpt #2": preview(
      "Excerpt's clamped excerpt, until Show more"
    ),
    "features/refs/ReferencedBy.tsx Excerpt #3": body("referenced-by-excerpt"),
  },
  "reply-quote": {
    "features/conversation/ReplyQuote.tsx ReplyQuote": preview(
      "ReplyQuote's quoted line, one line"
    ),
  },
  "resolved-ask": {
    "features/ask-body/AskCompletionCard.tsx ResolvedAsk #1 under markdownText": inline(
      "ResolvedAsk's resolution reason, in the record's trailing line"
    ),
    "features/ask-body/AskCompletionCard.tsx ResolvedAsk #1 under rowText": body(
      "resolved-ask (Threads record's resolution reason)"
    ),
    "features/ask-body/AskCompletionCard.tsx ResolvedAsk #2": body("resolved-ask"),
  },
  "search-ask-chosen-options": {
    "features/search/AskHitStatus.tsx AskHitStatus": inline(
      "AskHitStatus' chosen options, in the hit's status line"
    ),
  },
  "search-ask-status": {
    "features/search/AskHitStatus.tsx AskHitStatus": preview("AskHitStatus' answer, three lines"),
  },
  "search-result": {
    "features/search/SearchPalette.tsx ResultOption": preview(
      "ResultOption's result snippet, two lines"
    ),
  },
  "session-switch-answer": {
    "features/agent-view/SessionSettings.tsx SessionSwitchLines": inline(
      "SessionSwitchLines' status line in the session header"
    ),
  },
};

export async function visitBlockPlaces(
  browser: Browser,
  page: Page,
  project: string,
  group: BlockPlaceGroup,
  blockMarkdown: (citation?: string) => string,
  visit: (place: string, scope: Locator, mount: PlaceMount, stored?: StoredSource) => Promise<void>,
  options: {
    readonly everyMount?: boolean;
    readonly preparePage?: (page: Page) => Promise<void>;
    readonly rowText?: RowTextPlace;
  } = {}
): Promise<void> {
  const markdown = blockMarkdown();
  await createProject({ key: PROJECT, name: "Core" });
  await setLiveSessions([referenceSession]);
  const host = await createIssue({
    project: PROJECT,
    spec: [
      ANCHOR,
      "",
      `:::requirement{#${STATEMENT}}`,
      "The release keeps its checks.",
      ":::",
      "",
      ':::callout{#summary kind="note"}',
      "Checks for the release.",
      ":::",
      "",
      `:::callout{#${TABLE_NOTE} kind="note"}`,
      "The table lists each check.",
      "",
      markdown,
      ":::",
      "",
    ].join("\n"),
    title: "Release table places",
  });
  const spec = { id: host.primary_artifact_id, slug: "spec" };
  const key = host.key;
  const conversation = `/issues/${key}/conversation`;
  let outline: BrowserContext | undefined;
  let outlinePage: Page | undefined;
  const getOutlinePage = async () => {
    if (outlinePage === undefined) {
      outline = await asUser(browser, READER, { viewport: page.viewportSize() });
      await withIssuePage(outline, READER);
      outlinePage = await outline.newPage();
      await options.preparePage?.(outlinePage);
    }
    return outlinePage;
  };
  try {
    const ask = (question = QUESTION) => createAsk(key, { question }, AGENT);
    const answer = (id: string, text: string) =>
      answerAsk(id, { expected_edited_at: null, selected: [], text });
    const openAsk = async (id: string) => {
      await page.goto("/");
      await selectRow(page, id);
      return askCard(page, id);
    };
    const openAskRecord = async (id: string) => {
      await createComment(key, { ask_id: id, body: "The checks are ready." }, AGENT);
      await page.goto("/");
      await selectRow(page, replyRowId(id));
      return inboxPane(page).getByTestId(`ask-${id}`);
    };
    const openCompactAsk = async (id: string) => {
      await page.goto(`/issues/${key}/asks/${id}`);
      const record = conversationTurn(page, "ask", id).getByTestId(`ask-${id}`);
      await expect(record).toBeVisible();
      await expect(record.locator("[data-ask-result]")).toHaveCount(0);
      return record;
    };
    const targetedComment = (body: string, delivery: "aside" | "steer") =>
      createComment(key, { body, delivery, mentions: [{ target: `session:${SESSION_ID}` }] });
    const openConversationThread = async (rootId: string) => {
      await page.goto(conversation);
      return expandedComment(page, rootId);
    };
    const openAgentRow = async () => {
      await page.goto("/agents");
      const row = agentRow(page, SESSION_ID);
      const toggle = row.locator("[data-agent-toggle]");
      await toggle.click();
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      return row;
    };
    const openLiveTurn = async (parts: readonly { text: string; type: "reasoning" | "text" }[]) => {
      await publishAgentStreamFrame(
        SESSION_ID,
        {
          frames: [
            {
              kind: "message",
              message: { at: 1_000, id: "a1000", parts, role: "assistant", streaming: false },
              seq: 1,
              v: 1,
            },
          ],
          session_id: SESSION_ID,
          v: 1,
        },
        "replay"
      );
      await page.goto(`/agents/${SESSION_ID}/live`);
      return frontLiveView(page);
    };
    const openPinnedTab = async () => {
      await setSheet(page, project, true);
      const margin = page.getByTestId("margin-sheet");
      await margin.getByRole("tab", { name: "Pinned" }).click();
      return margin.getByRole("article");
    };
    const openPinned = async (target: Locator) => {
      await target.hover();
      await target.getByRole("button", { exact: true, name: "Pin" }).click();
      await expect(target.getByRole("button", { exact: true, name: "Unpin" })).toBeVisible();
      return openPinnedTab();
    };
    const openPinnedEvent = async (line: string, words: string) => {
      await page.goto(`/issues/${key}/activity`);
      const event = page
        .getByRole("list", { name: "Issue activity" })
        .getByRole("listitem")
        .filter({ hasText: line });
      await expect(event).toHaveCount(1);
      return (await openPinned(event)).filter({ hasText: words });
    };
    const legacyHandoff = async (phase: string) => {
      const { id } = await createHandoff(key, phase, { phase }, AGENT.actor);
      await sql(
        `UPDATE handoffs SET body = ${sqlLiteral(markdown)} WHERE id = ${sqlLiteral(id)}::uuid`
      );
      return id;
    };
    const openReferencedBy = async (page: Page) => {
      const foot = issueFootReferences(page);
      await foot.getByRole("button", { name: /^Referenced by/u }).click();
      return foot.getByRole("region", { name: "Referenced by" });
    };
    const specText: StoredSource = async () => (await getArtifactText(spec.id)).markdown;
    if (group !== "posts") {
      await test.step(SPEC_PLACE, async () => {
        await openSpec(page, key, ANCHOR);
        await visit(SPEC_PLACE, documentEditor(page), "editor", specText);
      });
    }
    const editors: Record<string, OpenEditor> = {
      "older spec version": async () => {
        await editArtifact(
          spec.id,
          { ops: [{ after: "end", markdown: "A later version.", op: "insert" }] },
          AGENT
        );
        await page.goto(`/issues/${key}/artifacts/${spec.slug}?v=1`);
        const version = page.getByTestId("version-view");
        await expect(version.getByRole("textbox", { name: "Document editor" })).toHaveAttribute(
          "contenteditable",
          "false"
        );
        return {
          scope: version.locator(".milkdown"),
          stored: async () => (await getArtifactVersion(spec.id, 1)).markdown,
        };
      },
      "Inbox reading-pane document": async () => {
        const root = await createComment(key, {
          anchor: { artifact: spec.slug, quote: ANCHOR },
          body: "Which checks should we run?",
        });
        await createComment(
          key,
          { body: "Run the checks in this table.", reply_to: root.id },
          AGENT
        );
        await page.goto("/");
        await selectRow(page, replyRowId(root.id));
        return {
          scope: inboxPane(page).locator('[data-inbox-pane-body="document"] .milkdown'),
          stored: specText,
        };
      },
      "priority description": async () => {
        const priority = await createPriority({
          description: markdown,
          owner: "alice",
          title: "Release check priority",
        });
        const editor = page.getByRole("textbox", { exact: true, name: "Description" });
        const library = Promise.withResolvers<void>();
        let waiting = false;
        await page.route(EDITOR_LIBRARY, async (route) => {
          waiting = true;
          await library.promise;
          await route.fallback();
        });
        try {
          await page.goto(`/priorities/${priority.id}`);
          const standIn = page.getByRole("region", { exact: true, name: "Description" });
          await expect(standIn.getByRole("table")).toBeVisible();
          await expect
            .poll(() => waiting, { message: "the priority is waiting for its editor" })
            .toBe(true);
          await expect(editor).toHaveCount(0);
          const frame = standIn.locator("[data-markdown-table-frame]");
          await expect
            .soft(frame, "priority description stand-in: the table has its own frame")
            .toHaveCount(1);
        } finally {
          library.resolve();
          await page.unroute(EDITOR_LIBRARY);
        }
        return {
          scope: editor,
          stored: async () =>
            (await listPriorities()).find((row) => row.id === priority.id)?.description ?? "",
        };
      },
      "priority description (expanded priorities row)": async () => {
        const priority = await createPriority({
          description: markdown,
          owner: "alice",
          title: "Release check row",
        });
        await page.goto("/priorities");
        const row = page.locator(`[data-priority-row="${priority.id}"]`);
        await row.getByRole("button", { name: /^Open #\d+ /u }).click();
        return {
          scope: row.getByRole("textbox", { name: /^Description of #\d+$/u }),
          stored: async () =>
            (await listPriorities()).find((row) => row.id === priority.id)?.description ?? "",
        };
      },
      "new issue page's editor box": async () => {
        const outlinePage = await getOutlinePage();
        await openIssue(outlinePage, key);
        const row = await focusRow(outlinePage, blockNode(spec.slug, TABLE_NOTE));
        await outlinePage.keyboard.press("Enter");
        const editor = row.locator('[data-editor-box] [contenteditable="true"]');
        await expect(editor).toBeFocused();
        return { scope: editor, stored: specText };
      },
    };
    if (group === "editors") {
      for (const [place, open] of Object.entries(editors)) {
        await test.step(place, async () => {
          const { scope, stored } = await open();
          await visit(place, scope, "editor", stored);
        });
      }
      return;
    }

    if (group === "documents" || group === "posts") {
      const statement = `dispatch://${key}/${spec.slug}#b-${STATEMENT}`;
      await createIssueArtifact(
        key,
        {
          content: `:::decision{#d-table shaped="${statement}"}\n### ${DECISION}\n\nShapes ${statement}.\n\n${markdown}\n:::\n`,
          name: "choices.md",
        },
        AGENT
      );
    }
    const handoff =
      group === "conversation" || group === "issue-page" || group === "posts"
        ? await createHandoff(
            key,
            "implement",
            { phase: "implement", summary: markdown },
            AGENT.actor
          )
        : undefined;
    const openAgentPost = async (id: string) => {
      const row = await openAgentRow();
      return row.locator(conversationTurn(page, "comment", id));
    };
    const openAgentReply = async (
      id: string,
      replyTo: typeof replyToCommentDelivery | typeof replyToDirectPost
    ) => {
      const reply = await replyTo(id, { attempt: 1, body: markdown }, AGENT.actor);
      if (!("id" in reply)) throw new Error("the delivery did not create a reply turn");
      const turn = await openAgentPost(reply.id);
      await expect(turn).toHaveAttribute("data-reply", "");
      return turn;
    };
    const routes: Partial<Record<DispatchReadingSurface, PostPlace>> = {
      "activity-event-body": turns(async () => {
        const lead = "The Activity comment records the release checks.";
        const comment = await createComment(key, { body: `${lead}\n\n${markdown}` }, AGENT);
        await page.goto(`/issues/${key}/activity`);
        const event = page
          .getByRole("list", { name: "Issue activity" })
          .getByRole("listitem")
          .filter({ has: page.locator(`a[href$="/comments/${comment.id}"]`) });
        await expect(event).toHaveCount(1);
        return (await openPinned(event)).filter({ hasText: lead });
      }),
      "agent-turn-text": agents(async () => {
        const view = await openLiveTurn([{ text: markdown, type: "text" }]);
        return view.getByTestId("agent-message-assistant");
      }),
      "agent-turn-reasoning": agents(async () => {
        const view = await openLiveTurn([
          { text: markdown, type: "reasoning" },
          { text: "The release checks are ready.", type: "text" },
        ]);
        const reasoning = view.getByTestId("agent-reasoning");
        await expect(reasoning.getByTestId("agent-reasoning-toggle")).toHaveAttribute(
          "aria-expanded",
          "true"
        );
        return reasoning;
      }),
      "agent-held-send": agents(async () => {
        const lead = "Ready for the next check.";
        const view = await openLiveTurn([{ text: lead, type: "text" }]);
        await expect(view.getByTestId("agent-message-assistant")).toContainText(lead);
        const refuse = await refusePosts(
          page,
          `**/api/v2/agents/${SESSION_ID}/comments`,
          DIRECT_POST_REFUSED
        );
        const held = view.getByTestId("agent-send-held");
        try {
          await view.getByTestId("agent-composer").locator("textarea").fill(markdown);
          await view.getByRole("button", { name: "Send" }).click();
          await expect(held.getByRole("status")).toHaveText("Sending…");
        } finally {
          refuse();
        }
        await expect(held.getByTestId("agent-send-error")).toBeVisible();
        return held;
      }),
      "agents-row-message": agents(async () => {
        const comment = await targetedComment(markdown, "aside");
        return openAgentPost(comment.id);
      }),
      "agents-row-reply": agents(async () => {
        const comment = await targetedComment("Report on the checks.", "aside");
        return openAgentReply(comment.id, replyToCommentDelivery);
      }),
      "answered-ask": inbox(async () => {
        const asked = await ask(markdown);
        await answer(asked.id, "Run every check.");
        return openAskRecord(asked.id);
      }),
      "answers-answer": inbox(async () => {
        const asked = await ask();
        const first = await answer(asked.id, "Run every check.");
        if (first.answer == null) throw new Error("the first answer was not stored");
        await answerAsk(asked.id, {
          expected_answer_at: first.answer.at,
          expected_edited_at: null,
          selected: [],
          text: markdown,
        });
        await openAnswered(page, asked.id);
        return answerEntries(page, asked.id, "answer").filter({
          has: page.locator('[data-done-entry-state="current"]'),
        });
      }),
      "answers-subject": inbox(async () => {
        const asked = await ask(`${QUESTION}\n\n${markdown}`);
        await answer(asked.id, "Run every check.");
        await page.route(`**/api/v1/asks/${asked.id}`, (route) =>
          route.fulfill({
            status: 404,
            json: { code: "ASK_NOT_FOUND", error: "The answer's question could not be read." },
          })
        );
        await openAnswered(page, asked.id);
        const card = answerCard(page, asked.id);
        await expect(card).toContainText("The answer's question could not be read.");
        return card;
      }),
      "approval-ask-question": inbox(async () => {
        const { artifact } = await createIssueArtifact(
          key,
          { content: ANCHOR, name: "release-notes.md" },
          AGENT
        );
        const requested = withOpenedAsk(
          await requestApproval(
            artifact.id,
            { summary: `Review the checks:\n\n${markdown}` },
            AGENT
          )
        );
        await page.goto("/");
        return (await askCard(page, requested.ask.id)).locator("[data-ask-question]");
      }),
      "approval-review-reason": documents(async () => {
        const { artifact } = await createProjectDocument(
          PROJECT,
          { content: ANCHOR, name: "review-notes.md" },
          AGENT
        );
        await reviewArtifact(
          artifact.id,
          { reason: markdown, state: "changes_requested" },
          { login: "bob" }
        );
        await page.goto(`/projects/${PROJECT}/documents/${artifact.slug}`);
        await page.getByRole("button", { name: "Changes requested" }).click();
        return page.getByRole("dialog", { name: "Reviews" });
      }),
      "ask-answer-history": inbox(async () => {
        const asked = await ask();
        const first = await answer(asked.id, markdown);
        if (first.answer == null) throw new Error("the first answer was not stored");
        await answerAsk(asked.id, {
          expected_answer_at: first.answer.at,
          expected_edited_at: null,
          selected: [],
          text: "Run the smoke check first.",
        });
        const record = await openAskRecord(asked.id);
        await record.getByText("Show 1 earlier answer").click();
        return record.locator("details");
      }),
      "ask-card-question": asks(async () => {
        const asked = await ask(`${QUESTION}\n\n${markdown}`);
        const card = await openAsk(asked.id);
        if (group === "posts") {
          const preview = inboxRow(page, asked.id).locator("[data-markdown-preview]");
          await expect(preview, "inbox-ask-row: the question's one-line preview").toBeVisible();
          await expect(
            preview.locator("[data-markdown-table-frame]"),
            "inbox-ask-row: the question's preview draws no table frame"
          ).toHaveCount(0);
        }
        return card;
      }),
      "ask-edit-history": asks(async () => {
        const asked = await ask(markdown);
        await editAsk(asked.id, { question: QUESTION }, AGENT);
        const card = await openAsk(asked.id);
        await card.getByText("Show 1 previous version").click();
        return card.locator("details");
      }),
      "ask-thread-reply": asks(
        async () => {
          const asked = await ask();
          await createComment(key, { ask_id: asked.id, body: markdown }, AGENT);
          const card = await openAsk(asked.id);
          return card.getByTestId(`thread-${asked.id}`).locator("li[data-reply]");
        },
        {
          name: "document footer",
          open: async () => {
            await editArtifact(
              spec.id,
              {
                ops: [
                  {
                    after: "end",
                    markdown: `:::ask{#${FOOTER_ASK} urgency="low" multiple="false" state="open"}\n${QUESTION}\n\n- Smoke checks\n- Full checks\n:::\n`,
                    op: "insert",
                  },
                ],
              },
              AGENT
            );
            const { id: askId } = await indexedBlockAsk(key, FOOTER_ASK);
            await createComment(key, { ask_id: askId, body: markdown }, AGENT);
            await openSpec(page, key, ANCHOR);
            return documentEditor(page)
              .locator(`[data-dispatch-ask-block="${FOOTER_ASK}"] [data-dispatch-ask-footer]`)
              .getByTestId(`thread-${askId}`)
              .locator("li[data-reply]");
          },
        }
      ),
      "broadcast-recipient-reply": agents(async () => {
        const sent = await createBroadcast({
          body: "Report on the checks.",
          delivery: "steer",
          session_ids: [SESSION_ID],
        });
        const recipient = sent.recipients?.[0];
        if (recipient === undefined) throw new Error("the broadcast reached no recipient");
        await replyToDirectPost(recipient.message.id, { attempt: 1, body: markdown }, AGENT.actor);
        await page.goto(`/agents/broadcasts/${sent.id}`);
        return page
          .getByRole("region", { name: "Broadcast" })
          .getByRole("article", { name: SESSION_TITLE });
      }),
      "broadcast-sent-body": agents(async () => {
        const sent = await createBroadcast({
          body: markdown,
          delivery: "steer",
          session_ids: [SESSION_ID],
        });
        expect(sent.excluded, "broadcast-sent-body: no recipient was excluded").toEqual([]);
        await page.goto(`/agents/broadcasts/${sent.id}`);
        return page.getByRole("region", { name: "Broadcast" }).locator("header");
      }),
      "component-prose": documents(async () => {
        await seedFakeGithub({
          [COMPONENT_REPO]: {
            contents: "read",
            files: { [`${COMPONENT_ID}.md`]: `---\ntitle: ${COMPONENT_TITLE}\n---\n${markdown}\n` },
            installation_id: 101,
          },
        });
        await putArchitectureSource(PROJECT, { branch: "main", repo: COMPONENT_REPO });
        const source = await syncArchitectureSource(PROJECT, COMPONENT_REPO);
        expect(source.last_error, "component-prose: the architecture source synced").toBeNull();
        await page.goto(`/projects/${PROJECT}/architecture?component=${COMPONENT_ID}`);
        const details = page.getByTestId("component-details");
        await expect(
          details.getByRole("heading", { level: 2, name: COMPONENT_TITLE })
        ).toBeVisible();
        return details;
      }),
      "conversation-handoff-body": turns(async () => {
        await page.goto(conversation);
        const card = page
          .getByRole("list", { name: "Conversation turns" })
          .locator(":scope > li[data-turn]")
          .filter({ has: page.getByText("implement handoff, version 1", { exact: true }) });
        await card.getByRole("button", { name: "Show fields" }).click();
        return card.locator(HANDOFF_SUMMARY);
      }),
      "inbox-thread-turn": inbox(async () => {
        const root = await createComment(key, { body: "Report on the checks." });
        const reply = await createComment(key, { body: markdown, reply_to: root.id }, AGENT);
        await page.goto("/");
        await selectRow(page, replyRowId(root.id));
        return inboxPane(page).locator(`[data-inbox-thread-turn="${reply.id}"]`);
      }),
      "issue-decision": documents(async () => {
        await page.goto(`/issues/${key}/decisions`);
        const card = page.locator("[data-decision]").filter({ hasText: DECISION });
        await expect(card.getByRole("heading", { name: DECISION })).toBeVisible();
        return card;
      }),
      "issue-page-history-handoff-body": issuePage(async () => {
        if (handoff === undefined) throw new Error("the issue history has no seeded handoff");
        const outlinePage = await getOutlinePage();
        await outlinePage.goto(`/issues/${key}/activity`);
        await handoffLineOf(outlinePage, handoff.id).scrollIntoViewIfNeeded();
        return handoffFieldsOf(outlinePage, handoff.id).and(outlinePage.locator(HANDOFF_SUMMARY));
      }),
      "issue-page-history-turn": issuePage(async () => {
        const turn = await createComment(key, { body: markdown }, daemonOf(PROJECT));
        const outlinePage = await getOutlinePage();
        await outlinePage.goto(`/issues/${key}/activity`);
        return historyItem(outlinePage, turn.id);
      }),
      "margin-comment-body": documents(
        async () => {
          const { artifact } = await createProjectDocument(
            PROJECT,
            { content: ANCHOR, name: "margin-notes.md" },
            AGENT
          );
          const root = await createArtifactComment(
            artifact.id,
            { anchor: { artifact: artifact.slug, quote: ANCHOR }, body: markdown },
            AGENT
          );
          await page.goto(`/projects/${PROJECT}/documents/${artifact.slug}`);
          await expect(documentEditor(page)).toContainText(ANCHOR);
          await expect(connectedDot(page)).toHaveText("connected");
          return openMarginThread(page, project, root.id);
        },
        {
          group: "conversation",
          name: "Conversation root",
          open: async () => {
            const root = await createComment(key, { body: markdown }, AGENT);
            const turn = await openConversationThread(root.id);
            return turn.getByTestId(`margin-comment-${root.id}`);
          },
        }
      ),
      "margin-decision-passage": documents(async () => {
        await openSpec(page, key, ANCHOR);
        await setSheet(page, project, true);
        return page
          .getByRole("article", { name: `Decision: ${DECISION}` })
          .locator("[data-decision-text]");
      }),
      "margin-pinned-conversation": turns(async () => {
        const lead = "Pinned release checks";
        const comment = await createComment(key, { body: `${lead}\n\n${markdown}` }, AGENT);
        await page.goto(conversation);
        const pinned = await openPinned(conversationTurn(page, "comment", comment.id));
        return pinned.filter({ hasText: lead });
      }),
      "node-row-words": issuePage(async () => {
        const comment = await createComment(key, { body: markdown });
        const outlinePage = await getOutlinePage();
        await openIssue(outlinePage, key);
        return rowWords(nodeRow(outlinePage, comment.id));
      }),
      "referenced-by-excerpt": documents(async () => {
        const target = await createIssue({ project: PROJECT, title: "Cited by the release table" });
        const excerpt = blockMarkdown(target.key);
        expect(
          excerpt.length,
          "the server's 240-character excerpt must include the whole body"
        ).toBeLessThan(240);
        await createComment(key, { body: excerpt }, AGENT);
        const size = page.viewportSize();
        if (group !== "posts" && size !== null) {
          const width = Math.min(size.width, BACKLINK_DESKTOP_WIDTH);
          if (width !== size.width) await page.setViewportSize({ ...size, width });
        }
        await page.goto(`/issues/${target.key}`);
        const panel = await openReferencedBy(page);
        await panel.getByRole("button", { exact: true, name: "Show more" }).click();
        return panel;
      }),
      "resolved-ask": inbox(async () => {
        const asked = await ask(markdown);
        await createComment(key, { ask_id: asked.id, body: "Are the checks ready?" });
        await createComment(key, { ask_id: asked.id, body: "The checks are ready." }, AGENT);
        await resolveAsk(asked.id, { kind: "resolved", reason: "Settled elsewhere." }, AGENT);
        await page.goto("/");
        await selectRow(page, replyRowId(asked.id));
        const record = inboxPane(page).getByTestId(`ask-${asked.id}`);
        await expect(
          inboxPane(page).locator(
            `article[data-ask-card="${asked.id}"] [data-ask-head-status] [data-ask-state]`
          )
        ).toHaveText("Resolved");
        return record;
      }),
    };
    const mountRoutes: Partial<Record<DispatchReadingSurface, readonly NamedPlace[]>> = {
      "agent-turn-text": [
        {
          name: "command bar answer",
          open: async () => {
            const question = "release table";
            await searchable(question, "issue", key);
            await withAnswerCard(page.context(), "alice");
            await page.route("**/api/v1/going/capability", (route) =>
              route.fulfill({
                json: {
                  answer: { configured: true, kind: "anthropic", model: "fixture" },
                  decision: { configured: false },
                },
              })
            );
            await page.route("**/api/v2/going-requests", (route) =>
              route.fulfill({
                status: 201,
                json: {
                  created_at: new Date().toISOString(),
                  id: "919ab0e4-3578-4b86-aa7d-3b7ac98459d0",
                },
              })
            );
            const text = `id: 1\nevent: text\ndata: ${JSON.stringify({ text: markdown })}\n\n`;
            const end = 'id: 2\nevent: end\ndata: {"items":0}\n\n';
            await page.route("**/api/v2/going-requests/*/stream", (route) =>
              route.fulfill({
                body: text + end,
                contentType: "text/event-stream",
              })
            );
            await page.goto(`/projects/${PROJECT}/issues`);
            await expect(page.getByRole("link", { name: /Release table places/u })).toBeVisible();
            await page.locator("body").focus();
            await page.keyboard.press(`${await modKey(page)}+k`);
            const bar = page.getByRole("dialog", { name: "Search" });
            await bar.getByRole("combobox", { name: "Search" }).fill(question);
            const card = bar.getByTestId("going-answer");
            await expect(card).toHaveAttribute("data-state", "ended", { timeout: 8_000 });
            return card.getByTestId("going-answer-text");
          },
        },
      ],
      "agents-row-message": [
        {
          name: "direct-message",
          open: async () => {
            const comment = await createDirectPost(SESSION_ID, {
              body: markdown,
              delivery: "aside",
            });
            return openAgentPost(comment.id);
          },
        },
      ],
      "agents-row-reply": [
        {
          name: "direct-message",
          open: async () => {
            const comment = await createDirectPost(SESSION_ID, {
              body: "Report on the checks directly.",
              delivery: "aside",
            });
            return openAgentReply(comment.id, replyToDirectPost);
          },
        },
      ],
      "activity-event-body": [
        {
          name: "ask question",
          open: async () => {
            const lead = "Which table does the pinned question show?";
            await ask(`${lead}\n\n${markdown}`);
            return openPinnedEvent(`asked “${lead}`, "Ask opened:");
          },
        },
        {
          name: "ask answer",
          open: async () => {
            const question = "Which table does the pinned answer show?";
            const asked = await ask(question);
            await answer(asked.id, markdown);
            return openPinnedEvent(`answered “${question}`, "Answered by");
          },
        },
      ],
      "answered-ask": [
        {
          name: "compact question",
          open: async () => {
            const asked = await ask(markdown);
            await answer(asked.id, "Run every check.");
            return openCompactAsk(asked.id);
          },
        },
        {
          name: "result note",
          open: async () => {
            const asked = await ask();
            await answer(asked.id, markdown);
            return (await openAskRecord(asked.id)).locator("[data-ask-result]");
          },
        },
        {
          name: "Other answer",
          open: async () => {
            const asked = await createAsk(
              key,
              {
                options: [{ label: "Smoke checks" }, { label: "Full checks" }],
                question: QUESTION,
              },
              AGENT
            );
            await answer(asked.id, markdown);
            return openCompactAsk(asked.id);
          },
        },
        {
          name: "answer text",
          open: async () => {
            const asked = await ask();
            await answer(asked.id, markdown);
            return openCompactAsk(asked.id);
          },
        },
      ],
      "ask-card-question": [
        {
          name: "original wording in a decision block",
          open: async () => {
            await editArtifact(
              spec.id,
              {
                ops: [
                  {
                    after: "end",
                    markdown: `:::ask{#${ORIGINAL_ASK} urgency="low" multiple="false" state="open"}\n${QUESTION}\n\n- Smoke checks\n- Full checks\n:::\n`,
                    op: "insert",
                  },
                ],
              },
              asTester
            );
            const { id: askId } = await indexedBlockAsk(key, ORIGINAL_ASK);
            const rewritten = await keptRewrite(
              askId,
              (question) => `${question}\n\nRun the smoke checks first.`
            );
            await setModelRules([rewriteRule(rewritten)]);
            await rewriteAsk(askId);
            await expect
              .poll(async () => (await askNow(askId)).rewrite?.state, {
                message: "the rewrite of the decision block's question",
                timeout: 20_000,
              })
              .toBe("rewritten");
            await page.route(
              (url) =>
                url.pathname === `/api/v1/issues/${key}/asks` &&
                url.searchParams.get("document") === spec.id,
              async (route) => {
                const response = await route.fetch();
                if (!response.ok()) return route.fulfill({ response });
                const rows: Ask[] = await response.json();
                return route.fulfill({
                  response,
                  json: rows.map((row) =>
                    row.id !== askId || row.rewrite?.state !== "rewritten"
                      ? row
                      : {
                          ...row,
                          rewrite: {
                            ...row.rewrite,
                            original: {
                              ...row.rewrite.original,
                              body: markdown,
                              body_tree: undefined,
                            },
                          },
                        }
                  ),
                });
              }
            );
            await openSpec(page, key, ANCHOR);
            const block = documentEditor(page).locator(
              `[data-dispatch-ask-block="${ORIGINAL_ASK}"]`
            );
            const badge = badgeOf(block);
            await expect(badge).toHaveText("Rewritten");
            await badge.click();
            await expect(badge).toHaveText("Original");
            return block.locator("[data-dispatch-ask-question] [data-ask-question]");
          },
        },
      ],
      "conversation-handoff-body": [
        {
          name: "seeded legacy row",
          open: async () => {
            await legacyHandoff("plan");
            await page.goto(conversation);
            const card = page
              .getByRole("list", { name: "Conversation turns" })
              .locator(":scope > li[data-turn]")
              .filter({ has: page.getByText("plan handoff, version 1", { exact: true }) });
            await card.getByRole("button", { name: "Show fields" }).click();
            return card.locator("[data-handoff-raw]");
          },
        },
      ],
      "issue-page-history-handoff-body": [
        {
          name: "seeded legacy row",
          open: async () => {
            const id = await legacyHandoff("review");
            const outlinePage = await getOutlinePage();
            await outlinePage.goto(`/issues/${key}/activity`);
            await handoffLineOf(outlinePage, id).scrollIntoViewIfNeeded();
            return historyPanel(outlinePage).locator(
              `[data-handoff-line="${id}"] ~ span [data-handoff-raw]`
            );
          },
        },
      ],
      "issue-page-history-turn": [
        {
          name: "legacy message address",
          open: async () => {
            const turn = await createComment(key, { body: markdown }, daemonOf(PROJECT));
            const outlinePage = await getOutlinePage();
            await outlinePage.goto(`/issues/${key}/messages/${turn.id}`);
            const entry = historyItem(outlinePage, turn.id);
            await expect(entry).toHaveAttribute("aria-current", "true");
            return entry;
          },
        },
      ],
      "margin-comment-body": [
        {
          group: "conversation",
          name: "Conversation reply",
          open: async () => {
            const root = await createComment(key, { body: "Report on the checks." });
            const reply = await createComment(key, { body: markdown, reply_to: root.id }, AGENT);
            const turn = await openConversationThread(root.id);
            return turn
              .getByRole("list", { name: "Replies" })
              .locator(`li[data-reply][data-issue-comment-result="${reply.id}"]`);
          },
        },
        {
          group: "conversation",
          name: "Conversation targeted comment",
          open: async () => {
            const comment = await targetedComment(markdown, "steer");
            const { comment: stored } = await getComment(comment.id);
            expect(stored.deliveries).toMatchObject([
              { delivery: "steer", target: `session:${SESSION_ID}` },
            ]);
            const turn = await openConversationThread(comment.id);
            const card = turn.getByTestId(`margin-comment-${comment.id}`);
            const deliveries = card.getByRole("list", { name: "Mention deliveries" });
            await expect(deliveries).toContainText(SESSION_TITLE);
            await expect(deliveries).toContainText("sent");
            return card;
          },
        },
        {
          name: "suggestion note",
          open: async () => {
            const root = await createComment(
              key,
              {
                anchor: { artifact: spec.slug, quote: ANCHOR },
                body: markdown,
                suggestion: { replace_with: "The table records each release check." },
              },
              AGENT
            );
            await openSpec(page, key, ANCHOR);
            const toggle = await collapsedMarginThread(page, project, root.id);
            await toggle.locator("del").click();
            const card = openedThreadCard(page, project, root.id);
            await expect(card).toHaveAttribute("aria-expanded", "true");
            return card;
          },
        },
      ],
      "margin-pinned-conversation": [
        {
          name: "legacy message pin",
          open: async () => {
            const lead = "Release checks pinned before the comment cutover";
            const comment = await createComment(key, { body: `${lead}\n\n${markdown}` }, AGENT);
            const dismissed = (await getMyState())[key]?.dismissed ?? [];
            await putIssueState(key, {
              dismissed: [...dismissed, pinnedItemMarker(`message:${comment.id}`)],
            });
            await page.goto(conversation);
            await expect(
              conversationTurn(page, "comment", comment.id).getByRole("button", {
                exact: true,
                name: "Unpin",
              })
            ).toBeVisible();
            return (await openPinnedTab()).filter({ hasText: lead });
          },
        },
      ],
      "referenced-by-excerpt": [
        {
          name: "new issue page Details",
          open: async () => {
            const target = await createIssue({
              project: PROJECT,
              spec: ":::requirement{#r-cited}\nThe new issue page lists what cites this issue.\n:::\n",
              title: "Cited on the new issue page",
            });
            await createComment(key, { body: blockMarkdown(target.key) }, AGENT);
            const outlinePage = await getOutlinePage();
            await openIssue(outlinePage, target.key);
            return openReferencedBy(outlinePage);
          },
        },
      ],
    };
    const dashboardItem = async (issueKey: string, item: WaitingItem) => {
      await page.goto(`/issues/${issueKey}/dashboard`);
      return itemOf(waitingOf(page.locator("#issue-dashboard-panel")), item);
    };
    const rowTextRoutes: Record<RowTextPlace, OpenPlace> = {
      "ask-option-text (Dashboard option label)": async () => {
        const issue = await createIssue({
          assignee: READER,
          project: PROJECT,
          title: "Release check labels",
        });
        const asked = await createAsk(
          issue.key,
          { options: [{ label: markdown }, { label: "Full checks" }], question: QUESTION },
          AGENT
        );
        const item = await dashboardItem(issue.key, { id: asked.id, kind: "question" });
        return item.locator("fieldset label").first();
      },
      "ask-option-text (Dashboard option description)": async () => {
        const issue = await createIssue({
          assignee: READER,
          project: PROJECT,
          title: "Release check descriptions",
        });
        const asked = await createAsk(
          issue.key,
          {
            options: [{ description: markdown, label: "Smoke checks" }, { label: "Full checks" }],
            question: QUESTION,
          },
          AGENT
        );
        const item = await dashboardItem(issue.key, { id: asked.id, kind: "question" });
        return item.locator("fieldset label").first();
      },
      "earlier-chosen-option (Dashboard thread's earlier answer)": async () => {
        const issue = await createIssue({ project: PROJECT, title: "Release checks answered" });
        const asked = await createAsk(
          issue.key,
          { options: [{ label: markdown }, { label: "Full checks" }], question: QUESTION },
          AGENT
        );
        const first = await answerAsk(asked.id, { expected_edited_at: null, selected: [markdown] });
        if (first.answer == null) throw new Error("the first answer was not stored");
        await answerAsk(asked.id, {
          expected_answer_at: first.answer.at,
          expected_edited_at: null,
          selected: ["Full checks"],
        });
        await createComment(issue.key, { ask_id: asked.id, body: "The checks are ready." }, AGENT);
        const item = await dashboardItem(issue.key, { id: asked.id, kind: "thread" });
        const history = item.locator("details").filter({ hasText: "Show 1 earlier answer" });
        await history.getByText("Show 1 earlier answer").click();
        await expect(history).toHaveAttribute("open", "");
        return history;
      },
      "resolved-ask (Threads record's resolution reason)": async () => {
        const asked = await ask();
        await resolveAsk(asked.id, { kind: "resolved", reason: markdown }, AGENT);
        const outlinePage = await getOutlinePage();
        await outlinePage.goto(`/issues/${key}/threads/${asked.id}`);
        const record = outlinePage
          .locator(`[data-thread-record="${asked.id}"]`)
          .getByTestId(`ask-${asked.id}`);
        await expect(record.getByTestId("ask-resolution-badge")).toHaveText("Resolved");
        return record;
      },
    };
    const visitPost = (place: string, open: OpenPlace) =>
      test.step(place, async () => {
        const viewport = page.viewportSize();
        try {
          await visit(place, await open(), "post");
        } finally {
          const current = page.viewportSize();
          if (
            viewport !== null &&
            current !== null &&
            (current.width !== viewport.width || current.height !== viewport.height)
          ) {
            await page.setViewportSize(viewport);
          }
        }
      });
    const owned = options.rowText === undefined;
    const places = [
      ...DISPATCH_READING_SURFACES.flatMap(({ rendered, surface }) => {
        const route = routes[surface];
        if (!rendered || route === undefined) return [];
        const more = [
          ...(route.alternate === undefined ? [] : [{ due: owned, ...route.alternate }]),
          ...(mountRoutes[surface] ?? []).map((mount) => ({
            due: owned && options.everyMount === true,
            ...mount,
          })),
        ];
        return [
          { due: owned, group: route.group, name: surface, open: route.open },
          ...more.map(({ due, group = route.group, name, open }) => ({
            due,
            group,
            name: `${surface} (${name})`,
            open,
          })),
        ];
      }),
      ...ROW_TEXT_PLACES.map((name) => ({
        due: options.rowText === name || (owned && options.everyMount === true),
        group: "inbox" as const,
        name,
        open: rowTextRoutes[name],
      })),
    ];
    const visited = new Set<string>();
    if (group === "posts") {
      for (const name of REQUIRED_POST_PLACES) {
        const place = places.find((candidate) => candidate.name === name && candidate.due);
        if (place === undefined) throw new Error(`${name}: a required post has no block route`);
        await visitPost(place.name, place.open);
        visited.add(place.name);
      }
    }
    for (const place of places) {
      if ((group !== "posts" && place.group !== group) || !place.due || visited.has(place.name)) {
        continue;
      }
      await visitPost(place.name, place.open);
      visited.add(place.name);
    }
    const routed = new Map(places.map((place) => [place.name, place]));
    const failures: string[] = [];
    for (const { arms, rendered, surface } of DISPATCH_READING_SURFACES) {
      if (rendered !== (READING_MOUNTS[surface] !== undefined)) {
        failures.push(
          `${surface}: ${rendered ? "a rendered row with no mount recorded" : "mounts recorded for a row drawn some other way"}`
        );
      }
      for (const arm of arms ?? []) {
        if (rendered && !routed.has(`${surface} (${arm.arm})`)) {
          failures.push(`${surface} (${arm.arm}): no route opens this arm`);
        }
      }
    }
    const reached = new Set<string>();
    for (const [surface, mounts] of Object.entries(READING_MOUNTS)) {
      for (const [key, mount] of Object.entries(mounts ?? {})) {
        if (mount.kind !== "body") continue;
        for (const name of mount.places) {
          reached.add(name);
          const place = routed.get(name);
          if (place === undefined) {
            failures.push(`${surface} ${key}: no route opens ${name}`);
          } else if (
            (group === "posts" || place.group === group) &&
            place.due &&
            !visited.has(name)
          ) {
            failures.push(`${surface} ${key}: ${name} was not visited`);
          }
        }
      }
    }
    for (const name of routed.keys()) {
      if (!reached.has(name)) failures.push(`${name}: a route that reaches no recorded mount`);
    }
    expect(failures, "READING_MOUNTS against the reading list and the routes").toEqual([]);
  } finally {
    await outline?.close();
  }
}
