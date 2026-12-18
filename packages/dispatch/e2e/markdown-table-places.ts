/** The places a block of a Markdown body draws: every reading surface of
 *  `DISPATCH_READING_SURFACES` that paints block bodies, with their alternate mounts, and the five
 *  Proof editor mounts. `visitBlockPlaces` writes one body into each place of a group and hands
 *  the caller each place's containing scope, so a table row reads the table inside it
 *  (`tableIn`) and a GitHub snippet row the snippet figure inside it, from one route map. For an
 *  editor mount it also hands a read of the source the server stores for that mount's body.
 *
 *  `READING_MOUNTS` holds every mount of each rendered reading surface in `web/src`, one entry per
 *  mount: a block body names the places whose routes reach it, and every other mount says why it
 *  paints no block body. */
import { DISPATCH_READING_SURFACES, type DispatchReadingSurface } from "@legion/contracts";

import { agentRow, setLiveSessions } from "./agents";
import {
  answerAsk,
  createArtifactComment,
  createAsk,
  createBroadcast,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createMessage,
  createPriority,
  createProject,
  createProjectDocument,
  editArtifact,
  editAsk,
  getArtifactText,
  getArtifactVersion,
  listPriorities,
  publishAgentStreamFrame,
  putArchitectureSource,
  replyToMessageDelivery,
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
  answerEntries,
  askCard,
  inboxPane,
  inboxRow,
  openAnswered,
  selectRow,
} from "./inbox-pane";
import { asSession, replyRowId } from "./inbox-threads";
import { openIssueDetails } from "./issue-details";
import { openDetails } from "./issue-page";
import { blockNode, focusRow, nodeRow, openIssue, READER, rowWords } from "./issue-page-g";
import { marginSection } from "./issue-page-h";
import { daemonOf, handoffLineOf, historyItem, historyPanel } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { frontLiveView } from "./live-views";
import { sql } from "./psql";
import {
  COMPONENT_ID,
  COMPONENT_REPO,
  COMPONENT_TITLE,
  collapsedMarginThread,
  conversationTurn,
  openMarginThread,
  referenceSession,
  SESSION_ID,
  SESSION_TITLE,
} from "./reference-surfaces";
import { sqlLiteral } from "./seed";
import { MESSAGE_REFUSED, refusePosts } from "./sends";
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
// At or above PHONE_WIDTH (768 px) to keep the desktop layout, but narrow enough for a
// table with 12-glyph cells to overflow the Referenced by panel.
const BACKLINK_DESKTOP_WIDTH = 800;
export const POST_TABLE = "div.dispatch-markdown table";
export const SPEC_PLACE = "spec on its own page";

/** The places of the block bodies Dashboard's `rowText` draws where `markdownText` draws inline
 *  (`READING_MOUNTS`' ` under rowText` entries). Each is a row of its own (`visitBlockPlaces`'
 *  `rowText`), so a renderer that draws them inline fails each at its own snippet. */
export const ROW_TEXT_PLACES = [
  "ask-option-text (Dashboard option label)",
  "ask-option-text (Dashboard option description)",
  "earlier-chosen-option (Dashboard thread's earlier answer)",
  "resolved-ask (Threads record's resolution reason)",
] as const;
export type RowTextPlace = (typeof ROW_TEXT_PLACES)[number];

type OpenPlace = () => Promise<Locator>;
type NamedPlace = { name: string; open: OpenPlace };

/** A read of the source the server stores for an editor mount's body: the Markdown of the
 *  document, the version or the priority description the mount edits or shows. */
export type StoredSource = () => Promise<string>;

/** An editor mount opened: its containing scope and the read of its stored source. */
type OpenEditor = () => Promise<{ readonly scope: Locator; readonly stored: StoredSource }>;

type PostPlaceGroup = "agents" | "asks" | "conversation" | "documents" | "inbox" | "issue-page";
export type BlockPlaceGroup = "editors" | PostPlaceGroup;

/** What holds a place's body: a painted post, or a Proof editor mount. */
export type PlaceMount = "post" | "editor";

/** The table a place's scope draws, as the table rows read it. */
export function tableIn(scope: Locator, mount: PlaceMount): Locator {
  return scope.locator(mount === "post" ? POST_TABLE : "table");
}

/** The group of the table controls' post row (`markdown-table-controls`), which no other row
 *  visits: the six post places the frame is read in, in this order: a comment in the margin, a
 *  reply in the reading pane of the Inbox, an ask's card, a message in the Conversation tab, a
 *  handoff in the Conversation tab, and an agent's turn in the live view. */
export const CONTROL_POST_SURFACES: readonly DispatchReadingSurface[] = [
  "margin-comment-body",
  "inbox-thread-turn",
  "ask-card-question",
  "conversation-message",
  "conversation-handoff-body",
  "agent-turn-text",
];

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

/** What `READING_MOUNTS` says of one mount: a block body and the places whose routes reach it; a
 *  block body that never draws a snippet, and why; or how a mount that paints no block body draws
 *  its text, and where: the renderer's inline body (`variant="inline"`), a preview of a line or
 *  two (`MarkdownPreview`, `PostPreview`), a reference card, or the plain-text projection. A
 *  snippet takes the place of a paragraph that is one GitHub line link and nothing else
 *  (`drawGitHubSnippets`), and only a block body paints paragraphs. */
type ReadingMount =
  | { readonly kind: "body"; readonly places: readonly string[] }
  | {
      readonly kind: "card" | "inline" | "no snippet" | "plain" | "preview";
      readonly reason: string;
    };

const body = (...places: string[]): ReadingMount => ({ kind: "body", places });
const preview = (reason: string): ReadingMount => ({ kind: "preview", reason });
const inline = (reason: string): ReadingMount => ({ kind: "inline", reason });

/**
 * Every mount of each rendered row of `DISPATCH_READING_SURFACES` in `web/src`: the element of the
 * renderer, a card or the projection that names the row in its `surface`, or the ask body's
 * `renderText` call that does. Each is keyed by its file under `web/src` and the top-level
 * declaration that holds it, with `#n` in source order where that declaration holds more than one
 * mount of the row.
 *
 * A `renderText` call draws its text with the renderer the ask body's host hands it (R17):
 * `markdownText` (`ask-body/ask-text.tsx`), which honors the call's `variant`, or Dashboard's
 * `rowText` (`dashboard/row-text.tsx`), which draws every text as a block `RowText` and which
 * `DashboardAskBody` hands the Dashboard and the Threads view. So a call that asks for an inline
 * text has an entry for each renderer, its key ending ` under markdownText` or ` under rowText`;
 * a call that asks for a block is a block body under either.
 */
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
    "features/agent-view/AgentThread.tsx Reasoning": body("agent-turn-reasoning"),
  },
  "agent-turn-text": {
    "features/agent-view/AgentThread.tsx MarkdownText": body("agent-turn-text"),
  },
  "agents-row-message": {
    "features/agents/AgentsPage.tsx AgentTargetedMessage": body("agents-row-message"),
  },
  "agents-row-reply": {
    "features/agents/AgentsPage.tsx AgentExchangeReply": body("agents-row-reply"),
  },
  "answered-ask": {
    "features/ask-body/AskCompletionCard.tsx AnsweredAsk #1": body("answered-ask"),
    "features/ask-body/AskCompletionCard.tsx AnsweredAsk #2": body("answered-ask (Other answer)"),
    "features/ask-body/AskCompletionCard.tsx AnsweredAsk #3": body("answered-ask (answer text)"),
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
    "features/inbox/Inbox.tsx AnsweredShortRow": preview(
      "AnsweredShortRow's question in Done's list, one or two lines"
    ),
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
    "features/ask-body/AskBody.tsx AskBody #1": body(
      "ask-card-question (original wording in a decision block)"
    ),
    "features/ask-body/AskBody.tsx AskBody #2": body("ask-card-question"),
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
  "conversation-message": {
    "features/conversation/ConversationCards.tsx MessageTurnText": body("conversation-message"),
  },
  "conversation-reply": {
    "features/conversation/ConversationCards.tsx ConversationReply": body("conversation-reply"),
  },
  "conversation-targeted-message": {
    "features/conversation/ConversationCards.tsx MessageTurnText": body(
      "conversation-targeted-message"
    ),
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
    "features/inbox/Inbox.tsx AskShortRow": preview(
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
    // A decision's text is drawn one top-level block to a mount, so a paragraph after its doubt
    // is drawn by the mount after this one.
    "features/issue/DecisionsPanel.tsx DecisionBlocks #1": {
      kind: "no snippet",
      reason:
        "DecisionBlocks draws in the unsure accent one block alone, the decision's doubt: a paragraph whose first words are `Unsure:` (`isUnsureBlock`), so no link is all the words of its paragraph",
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
    "features/issue-page/history-entries.tsx Turn": body("issue-page-history-turn"),
  },
  "margin-comment-body": {
    "features/margin/ThreadCard.tsx CommentBody #1": body("margin-comment-body"),
    "features/margin/ThreadCard.tsx CommentBody #2": body("margin-comment-body (suggestion note)"),
  },
  "margin-decision-passage": {
    "features/margin/DecisionCard.tsx DecisionCard": inline(
      "DecisionCard's heading of the margin card"
    ),
    "features/margin/DecisionCard.tsx MarginDecisionText": body("margin-decision-passage"),
  },
  "margin-pinned-conversation": {
    "features/margin/PinnedTab.tsx PinnedTab": body("margin-pinned-conversation"),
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

/** Seed one small issue and use the same locators and actions as the reading drivers. The
 * outline gets its own signed-in context so its page preference cannot change the legacy
 * Conversation, Decisions, and margin routes used by the other surfaces.
 * Open the live spec first as the reference for the look of each place.
 * With a citation, `blockMarkdown` makes a body short enough to fit the server's item excerpt.
 * `visit` gets each place's containing scope and its mount, and for an editor mount a read of the
 * source the server stores for it. `preparePage` runs on every page this opens of its own before
 * that page navigates (the outline's), so a caller can route that page's requests as it routes
 * `page`'s. `everyMount` visits, beside each row's own route and its alternate host, the routes of
 * the row's other block-body mounts (`READING_MOUNTS`); the table rows, which read one table in
 * each row, leave it off. `rowText` visits, after the spec, the one place of `ROW_TEXT_PLACES` it
 * names and nothing else. The group `control-posts` visits `CONTROL_POST_SURFACES` and nothing
 * else. */
export async function visitBlockPlaces(
  browser: Browser,
  page: Page,
  project: string,
  group: BlockPlaceGroup | "control-posts",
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
  const conversationMessage = (id: string) =>
    page
      .getByRole("list", { name: "Conversation turns" })
      .locator(conversationTurn(page, "message", id));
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
      return askCard(page, id);
    };
    // A later write by the session gives Alice a Reply row for the closed ask.
    const openAskRecord = async (id: string) => {
      await createComment(key, { ask_id: id, body: "The checks are ready." }, AGENT);
      await page.goto("/");
      await selectRow(page, replyRowId(id));
      return inboxPane(page).getByTestId(`ask-${id}`);
    };
    const targetedMessage = (body: string, delivery: "aside" | "steer") =>
      createMessage(key, { body, delivery, target: `session:${SESSION_ID}` });
    const openAgentRow = async () => {
      await page.goto("/agents");
      const row = agentRow(page, SESSION_ID);
      const toggle = row.locator("[data-agent-toggle]");
      await toggle.click();
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      return row;
    };
    // The fake session answers Dispatch's replay request with one finished assistant turn.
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
    // Pin is visible on hover in a Conversation turn. On the phone the Pinned tab lives
    // in the review sheet, not beside the page.
    const openPinned = async (target: Locator) => {
      await target.hover();
      await target.getByRole("button", { name: "Pin" }).click();
      await expect(target.getByRole("button", { name: "Unpin" })).toHaveAttribute(
        "aria-pressed",
        "true"
      );
      await setSheet(page, project, true);
      const margin = page.getByTestId("margin-sheet");
      await margin.getByRole("tab", { name: "Pinned" }).click();
      return margin.getByRole("article");
    };
    // An ask's event draws its question and its answer in its article of the Pinned tab
    // (`AskEventBody`), which `words` of that article tell from the other pinned events.
    const openPinnedEvent = async (line: string, words: string) => {
      await page.goto(`/issues/${key}/activity`);
      const event = page
        .getByRole("list", { name: "Issue activity" })
        .getByRole("listitem")
        .filter({ hasText: line });
      await expect(event).toHaveCount(1);
      return (await openPinned(event)).filter({ hasText: words });
    };
    // A handoff stored before the handoff write refused a body that is no JSON object
    // (`api/handoffs.go`), as a database of then still holds one: written through the route, then
    // given such a body.
    const legacyHandoff = async (phase: string) => {
      const { id } = await createHandoff(key, phase, { phase }, AGENT.actor);
      await sql(
        `UPDATE handoffs SET body = ${sqlLiteral(markdown)} WHERE id = ${sqlLiteral(id)}::uuid`
      );
      return id;
    };
    const specText: StoredSource = async () => (await getArtifactText(spec.id)).markdown;
    await test.step(SPEC_PLACE, async () => {
      await openSpec(page, key, ANCHOR);
      await visit(SPEC_PLACE, documentEditor(page), "editor", specText);
    });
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
        await page.goto(`/priorities/${priority.id}`);
        return {
          scope: page.getByRole("textbox", { exact: true, name: "Description" }),
          stored: async () =>
            (await listPriorities()).priorities?.find((row) => row.id === priority.id)
              ?.description ?? "",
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

    if (group === "documents") {
      // Both decision routes use the same decision, reached through the spec block it shaped
      // in the margin or the decision card on the Decisions tab. It is a decision block of a
      // document of the issue, tied to that block by its `shaped` attribute.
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
    if (group === "conversation" || group === "issue-page" || group === "control-posts") {
      // The legacy Conversation and new History read the same stored handoff field.
      await createHandoff(key, "implement", { phase: "implement", summary: markdown }, AGENT.actor);
    }
    let askCardId: string | undefined;
    const routes: Partial<Record<DispatchReadingSurface, PostPlace>> = {
      "activity-event-body": turns(async () => {
        await createComment(key, { body: markdown }, AGENT);
        await page.goto(`/issues/${key}/activity`);
        const event = page
          .getByRole("list", { name: "Issue activity" })
          .getByRole("listitem")
          .filter({ hasText: "commented" });
        await expect(event).toHaveCount(1);
        return openPinned(event);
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
        // A settled turn's reasoning is folded away until a press opens it.
        await reasoning.getByTestId("agent-reasoning-toggle").click();
        return reasoning;
      }),
      "agent-held-send": agents(async () => {
        const lead = "Ready for the next check.";
        const view = await openLiveTurn([{ text: lead, type: "text" }]);
        await expect(view.getByTestId("agent-message-assistant")).toContainText(lead);
        const refuse = await refusePosts(
          page,
          `**/api/v1/agents/${SESSION_ID}/messages`,
          MESSAGE_REFUSED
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
        const message = await targetedMessage(markdown, "aside");
        const row = await openAgentRow();
        return row.locator(`li[data-turn="message:${message.id}"]`);
      }),
      "agents-row-reply": agents(async () => {
        const message = await targetedMessage("Report on the checks.", "aside");
        const reply = await replyToMessageDelivery(
          message.id,
          { attempt: 1, body: markdown },
          AGENT.actor
        );
        // The endpoint can also answer a delivery receipt; only its stored message can be a turn.
        if (!("id" in reply)) throw new Error("the delivery did not create a reply turn");
        const row = await openAgentRow();
        return row.locator(`li[data-reply][data-turn="message:${reply.id}"]`);
      }),
      "answered-ask": inbox(async () => {
        const asked = await ask(markdown);
        await answer(asked.id, "Run every check.");
        return openAskRecord(asked.id);
      }),
      "answers-answer": inbox(async () => {
        const asked = await ask();
        await answer(asked.id, markdown);
        await openAnswered(page, asked.id);
        return answerEntries(page, asked.id, "answer");
      }),
      "approval-ask-question": inbox(async () => {
        const { artifact } = await createIssueArtifact(
          key,
          { content: ANCHOR, name: "release-notes.md" },
          AGENT
        );
        // ApprovalQuestion adds its own first sentence before the summary. Start the table after
        // a paragraph break so it is still a block in the resulting question.
        const requested = withOpenedAsk(
          await requestApproval(
            artifact.id,
            { summary: `Review the checks:\n\n${markdown}` },
            AGENT
          )
        );
        await page.goto("/");
        await selectRow(page, requested.ask.id);
        return inboxPane(page).getByTestId("pane-approval-question");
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
        const asked = await ask(markdown);
        askCardId = asked.id;
        return openAsk(asked.id);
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
        await replyToMessageDelivery(
          recipient.message.id,
          { attempt: 1, body: markdown },
          AGENT.actor
        );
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
      "conversation-message": turns(async () => {
        const message = await createMessage(key, { body: markdown }, AGENT);
        await page.goto(conversation);
        return conversationMessage(message.id);
      }),
      "conversation-reply": turns(async () => {
        const root = await createMessage(key, { body: "Report on the checks." });
        const reply = await createMessage(key, { body: markdown, in_reply_to: root.id }, AGENT);
        await page.goto(conversation);
        const turn = conversationMessage(reply.id);
        await expect(turn).toHaveAttribute("data-reply", "");
        return turn;
      }),
      "conversation-targeted-message": turns(async () => {
        const message = await targetedMessage(markdown, "steer");
        await page.goto(conversation);
        const turn = conversationMessage(message.id);
        await expect(turn).toContainText(`Sent to ${SESSION_TITLE} (Send)`);
        return turn;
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
        const outlinePage = await getOutlinePage();
        await outlinePage.goto(`/issues/${key}/activity`);
        return historyPanel(outlinePage).locator(HANDOFF_SUMMARY);
      }),
      "issue-page-history-turn": issuePage(async () => {
        const turn = await createMessage(key, { body: markdown }, daemonOf(PROJECT));
        const outlinePage = await getOutlinePage();
        await outlinePage.goto(`/issues/${key}/activity`);
        return historyItem(outlinePage, turn.id);
      }),
      "margin-comment-body": documents(async () => {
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
      }),
      "margin-decision-passage": documents(async () => {
        await openSpec(page, key, ANCHOR);
        await setSheet(page, project, true);
        return page
          .getByRole("article", { name: `Decision: ${DECISION}` })
          .locator("[data-decision-text]");
      }),
      "margin-pinned-conversation": turns(async () => {
        const lead = "Pinned release checks";
        const message = await createMessage(key, { body: `${lead}\n\n${markdown}` }, AGENT);
        await page.goto(conversation);
        const pinned = await openPinned(conversationMessage(message.id));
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
        // A backlink shows only the citing top-level block's excerpt. The fixture must keep
        // its body and citation in that block and span over three source lines for Show more.
        const excerpt = blockMarkdown(target.key);
        expect(
          excerpt.length,
          "the server's 240-character excerpt must include the whole body"
        ).toBeLessThan(240);
        await createComment(key, { body: excerpt }, AGENT);
        const size = page.viewportSize();
        if (size !== null) {
          const width = Math.min(size.width, BACKLINK_DESKTOP_WIDTH);
          if (width !== size.width) await page.setViewportSize({ ...size, width });
        }
        await page.goto(`/issues/${target.key}`);
        const details = await openIssueDetails(page);
        await details.getByRole("button", { name: /^Referenced by/ }).click();
        const panel = details.getByRole("region", { name: "Referenced by" });
        await panel.getByRole("button", { name: "Show more" }).click();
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
        await expect(record.getByTestId("ask-resolution-badge")).toHaveText("Resolved");
        return record;
      }),
    };
    if (group === "control-posts") {
      for (const surface of CONTROL_POST_SURFACES) {
        const route = routes[surface];
        if (route === undefined) {
          throw new Error(`${surface}: missing route for a framed post`);
        }
        await test.step(surface, async () => {
          await visit(surface, await route.open(), "post");
          if (surface === "ask-card-question" && askCardId !== undefined) {
            // inbox-ask-row is listed in noBlockTable as MarkdownPreview: one-line draws no frame.
            const row = inboxRow(page, askCardId);
            await expect(row, "inbox-ask-row is drawn beside the ask card").toBeVisible();
            await expect(
              row.locator("[data-markdown-table-frame]"),
              "inbox-ask-row (one-line MarkdownPreview) draws no table frame"
            ).toHaveCount(0);
          }
        });
      }
      return;
    }
    // The routes of the block-body mounts a row's own route does not reach (`READING_MOUNTS`),
    // each in its row's group.
    const mountRoutes: Partial<Record<DispatchReadingSurface, readonly NamedPlace[]>> = {
      "activity-event-body": [
        {
          name: "ask question",
          open: async () => {
            await ask(markdown);
            return openPinnedEvent("asked “", "Ask opened:");
          },
        },
        {
          name: "ask answer",
          open: async () => {
            const asked = await ask();
            await answer(asked.id, markdown);
            return openPinnedEvent("answered “", "Answered by");
          },
        },
      ],
      "answered-ask": [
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
            return openAskRecord(asked.id);
          },
        },
        {
          name: "answer text",
          open: async () => {
            const asked = await ask();
            await answer(asked.id, markdown);
            return openAskRecord(asked.id);
          },
        },
      ],
      "ask-card-question": [
        {
          name: "original wording in a decision block",
          open: async () => {
            // The tester's session is in no fake Envoy here, so the rewrite asks it nothing.
            await editArtifact(
              spec.id,
              {
                ops: [
                  {
                    after: "end",
                    markdown: `:::ask{#${ORIGINAL_ASK} urgency="low" multiple="false" state="open"}\n${markdown}\n\n- Smoke checks\n- Full checks\n:::\n`,
                    op: "insert",
                  },
                ],
              },
              asTester
            );
            const { id: askId } = await indexedBlockAsk(key, ORIGINAL_ASK);
            // A rewrite keeps the question's first line and its links, so this one adds a line.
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
            await openSpec(page, key, ANCHOR);
            const block = documentEditor(page).locator(
              `[data-dispatch-ask-block="${ORIGINAL_ASK}"]`
            );
            const badge = badgeOf(block);
            await expect(badge).toHaveText("Rewritten");
            await badge.click();
            await expect(badge).toHaveText("Original");
            return block.locator("[data-ask-question]");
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
            // The history reads a handoff's body once its fields come near Details' view.
            await handoffLineOf(outlinePage, id).scrollIntoViewIfNeeded();
            return historyPanel(outlinePage).locator(
              `[data-handoff-line="${id}"] ~ span [data-handoff-raw]`
            );
          },
        },
      ],
      "margin-comment-body": [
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
            // A suggestion's collapsed card draws its diff where another card draws its quote,
            // and its note's line keeps live links, so the click lands on the struck quote.
            const toggle = await collapsedMarginThread(page, project, root.id);
            await toggle.locator("del").click();
            const card = openedThreadCard(page, project, root.id);
            await expect(card.locator('button[aria-expanded="false"]')).toHaveCount(0);
            return card;
          },
        },
      ],
      "referenced-by-excerpt": [
        {
          name: "new issue page Details",
          open: async () => {
            // The new page opens with the focus on a row of the issue's outline
            // (`expectOpeningLanded`), and a plain paragraph of a spec is no row: a typed block is.
            const target = await createIssue({
              project: PROJECT,
              spec: ":::requirement{#r-cited}\nThe new issue page lists what cites this issue.\n:::\n",
              title: "Cited on the new issue page",
            });
            await createComment(key, { body: blockMarkdown(target.key) }, AGENT);
            const outlinePage = await getOutlinePage();
            await openIssue(outlinePage, target.key);
            await openDetails(outlinePage);
            const control = marginSection(outlinePage, "references").getByRole("button", {
              name: /Referenced by/,
            });
            await control.click();
            await expect(control).toHaveAttribute("aria-expanded", "true");
            return outlinePage.locator(`[id="${await control.getAttribute("aria-controls")}"]`);
          },
        },
      ],
    };
    // The Dashboard lists an open ask that waits on the reader (`readersTurn`), as the asks of an
    // issue assigned to them do, and a closed ask's thread that holds a reply to the reader they
    // have not read (`useWaitingItems.ts`).
    const dashboardItem = async (issueKey: string, item: WaitingItem) => {
      await page.goto(`/issues/${issueKey}/dashboard`);
      return itemOf(waitingOf(page.locator("#issue-dashboard-panel")), item);
    };
    // Each scope holds one field that carries the body, so no other field's snippet can stand in
    // for it: the option with no description, the option whose label holds no link, the opened
    // history, whose earlier choice the current options repeat, and the record of an ask whose
    // question holds no link.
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
    // Each row's own route and its alternate host, which every caller visits, then the routes of
    // the row's other block-body mounts, which a caller visits when it asks for every mount, and
    // the place `rowText` names.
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
          ...more.map(({ due, name, open }) => ({
            due,
            group: route.group,
            name: `${surface} (${name})`,
            open,
          })),
        ];
      }),
      ...ROW_TEXT_PLACES.map((name) => ({
        due: options.rowText === name,
        group: "inbox" as const,
        name,
        open: rowTextRoutes[name],
      })),
    ];
    const visited = new Set<string>();
    for (const place of places) {
      if (place.group !== group || !place.due) continue;
      await visitPost(place.name, place.open);
      visited.add(place.name);
    }
    // Every rendered row has its mounts recorded and no other row has; each block body's places
    // are routes of this map, and those of this group that this caller visits were visited; and
    // every route reaches a recorded mount.
    const routed = new Map(places.map((place) => [place.name, place]));
    const failures: string[] = [];
    for (const { rendered, surface } of DISPATCH_READING_SURFACES) {
      if (rendered !== (READING_MOUNTS[surface] !== undefined)) {
        failures.push(
          `${surface}: ${rendered ? "a rendered row with no mount recorded" : "mounts recorded for a row drawn some other way"}`
        );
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
          } else if (place.group === group && place.due && !visited.has(name)) {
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
