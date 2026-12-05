/*
 * The places of the new issue page that draw a stored text - a node's words, a comment's, a
 * reply's, a question's, an answer's, a decision's, a handoff's or a reason's - for part N's R9
 * (spec v136): at 390 px a wide table and a wide code block in any of them stay inside the page's
 * width, so no view scrolls sideways. `STORED_TEXT_PLACES` lists each place, read at the issue's
 * branch merged with `main` (655c3613); `seedStoredTexts` writes a text that holds both blocks in
 * each place a stored text can hold them; `readWideBlocks` and `wideBlockFailures` read one place.
 * The row is `e2e/issue-page-n-documents.e2e.ts`'s "every stored text the new page draws keeps a
 * wide block inside the page, and the page never scrolls in two dimensions".
 *
 * The places drawn inside a node's words (`[data-node-words]`), whose blocks `styles.css` keeps
 * inside the words, stand first as the control group: a node's words in the outline and in each
 * view, and Details' places (`DETAILS_TEXT_PLACES`, imported, of which the Referenced by excerpt,
 * the focused row's facts and the history's lines draw inside the mark). Every place after them
 * draws its text outside the mark. Dashboard's thread reply stands there too: the clone this list
 * was read in draws it with no mark (`dashboard/ThreadItem.tsx:110`, `main`'s line).
 *
 * Two renderers that could be read as the new page's draw nothing on it, so neither is a place:
 * - Referenced by's unclamped excerpt (`refs/ReferencedBy.tsx:326-333`) is drawn on today's pages
 *   alone (`issue/IssueHeader.tsx:758`, `artifacts/ArtifactDetails.tsx:233`,
 *   `document/DocumentPage.tsx:185`, `inbox/AskCard.tsx:289`). The new page's Details passes
 *   `page` (`issue-page/IssueMargin.tsx:917-923`), so there the excerpt is drawn whole, inside the
 *   mark (`refs/ReferencedBy.tsx:293-297`): Details' `referenced_by`.
 * - The record of a completed ask (`ask-body/AskCompletionCard.tsx`) is drawn for an ask that is no
 *   longer open (`ask-body/AskBody.tsx:542-557`), and Dashboard lists only the reader's open asks
 *   (`dashboard/useWaitingItems.ts:192-200`). Details draws its edit history for the focused row
 *   (`focused_ask_facts`).
 */

import type { Locator, Page } from "@playwright/test";
import { conversationItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import {
  answerAsk,
  createAsk,
  createComment,
  createHandoff,
  declineAsk,
  editArtifact,
  editAsk,
  getMyState,
  putIssueState,
  requestApproval,
  reviewArtifact,
} from "./api";
import { seedWholeIssue, type WholeIssueSeed } from "./issue-layout-seed";
import { asPlanner } from "./issue-layout-seed-support";
import { requirementText } from "./issue-layout-seed-text";
import { issuePage } from "./issue-page";
import { DETAILS_TEXT_PLACES, type DetailsTextPlaceId } from "./issue-page-n";
import { dashboardView } from "./issue-page-n-documents";
import { openedRecord } from "./issue-page-threads";

/** The sixteen columns of `WIDE_STORED_TABLE`, each by its number written with two digits, so every
 *  word of the table is as long as the next. */
const COLUMNS = Array.from({ length: 16 }, (_, index) => String(index + 1).padStart(2, "0"));

/** A table of sixteen columns, a header row and two rows of values, each cell one word of 11
 *  characters: wider than a phone's screen, as an agent's report of its runs holds one. */
export const WIDE_STORED_TABLE = [
  `| ${COLUMNS.map((column) => `runcolumn${column}`).join(" | ")} |`,
  `|${" --- |".repeat(COLUMNS.length)}`,
  `| ${COLUMNS.map((column) => `passvalue${column}`).join(" | ")} |`,
  `| ${COLUMNS.map((column) => `failvalue${column}`).join(" | ")} |`,
].join("\n");

/** Thirty words of ten characters, `step00runs` to `step29runs`, which the two code blocks below
 *  run together into one line with no space. */
const STEPS = Array.from({ length: 30 }, (_, index) => `step${String(index).padStart(2, "0")}runs`);

/** A fenced code block of one line of 300 characters with no space, as a log line holds one. */
export const WIDE_CODE_BLOCK = ["```", STEPS.join(""), "```"].join("\n");

/**
 * The referencing comment's text: one table of sixteen columns whose first header cell is the
 * place's lead and whose first body cell is `reference`. A mention's excerpt is the innermost
 * block that holds it (`envoy/internal/dispatch/refs/excerpts.go`'s `MentionExcerpts`, and an
 * item's blocks, `refs/item_blocks.go:539`), cut to 480 runes (`refs/heads.go:22`): a mention in
 * a paragraph leaves every block beside it out of the excerpt, and a code block holds no
 * reference. So the reference stands in the table, which is short enough to be its excerpt whole
 * (about 440 runes) and, at sixteen columns, far wider than a phone's screen.
 */
function excerptTable(reference: string): string {
  const cells = STEPS.slice(0, 15).map((step) => step.slice(0, 6));
  return [
    `| ${STORED_TEXT_LEADS.referencing} | ${cells.join(" | ")} |`,
    `|${" --- |".repeat(16)}`,
    `| ${reference} | ${cells.join(" | ")} |`,
  ].join("\n");
}

/** The first line of each stored text `seedStoredTexts` writes, by what the text is: each place
 *  finds its drawn text by it. None holds another, and none holds an apostrophe, which a renderer
 *  may draw as a curly one. */
export const STORED_TEXT_LEADS = {
  answer: "The answer lists the runs, one column each:",
  change: "The change asks for the runs, one column each:",
  comment: "A comment in the outline lists the runs, one column each:",
  decision: "The decision rests on the runs, one column each:",
  declined: "The note on the declined question lists the runs, one column each:",
  documentAsk: "The question on the spec asks for the runs, one column each:",
  documentThread: "The thread on the spec lists the runs, one column each:",
  earlierWording: "The first wording asked for the runs, one column each:",
  handoff: "The handoff lists the runs, one column each:",
  historyTurn: "The note of the planner lists the runs, one column each:",
  option: "Keep the runs the table lists, one column each:",
  pinned: "The pinned comment lists the runs, one column each:",
  question: "Which runs does the release keep, one column each?",
  referencing: "The referencing note lists the runs:",
  reply: "The reply of the planner lists the runs, one column each:",
  review: "The review asks for the runs, one column each:",
  statement: "The statement names the runs, one column each:",
} as const;

/** A stored text that holds both wide blocks after its first line, `first`: the code block, then
 *  the table. */
export function storedText(first: string): string {
  return `${first}\n\n${WIDE_CODE_BLOCK}\n\n${WIDE_STORED_TABLE}`;
}

/** Identifier of one place of the new page that draws a stored text (`STORED_TEXT_PLACES`). */
export type StoredTextPlaceId =
  | DetailsTextPlaceId
  | "box_reply_quote"
  | "dashboard_decision_heading"
  | "dashboard_decision_text"
  | "dashboard_option"
  | "dashboard_question"
  | "dashboard_thread_reply"
  | "decisions_answer"
  | "decisions_change"
  | "decisions_declined_note"
  | "decisions_words"
  | "document_open_decision"
  | "document_thread_opened"
  | "outline_answer"
  | "outline_answer_choices"
  | "outline_options"
  | "outline_words"
  | "plan_task_line"
  | "reviews_reason"
  | "spec_statement"
  | "thread_reply_quote"
  | "threads_record"
  | "verification_statement";

/**
 * Where the R9 row opens a place at 390 px, as a reader reaches it:
 * - `conversation`: no view on, the outline at `/issues/<key>/conversation`, every branch unfolded;
 * - `dashboard`, `decisions`, `plan`, `spec`, `verification`: that view on, at its address;
 * - `threads`: Threads, with the seeded thread's record opened at its address;
 * - `details`: Details opened over Conversation;
 * - `document`: the spec opened as a document, at its own address;
 * - `document-details`: the spec opened as a document, with Details opened over it;
 * - `thread-dialog`: as `document-details`, and the spec's thread pressed in Details, which opens
 *   it in the phone's Thread dialog (`margin/MarginSheet.tsx:508-535`);
 * - `reviews`: Conversation, with the header's approval chip pressed, which opens its Reviews
 *   dialog (`doc/ApprovalChip.tsx:597`).
 */
export type StoredTextView =
  | "conversation"
  | "dashboard"
  | "decisions"
  | "details"
  | "document"
  | "document-details"
  | "plan"
  | "reviews"
  | "spec"
  | "thread-dialog"
  | "threads"
  | "verification";

/** One place of the new page that draws a stored text (R9). */
export interface StoredTextPlace {
  readonly id: StoredTextPlaceId;
  /** Locator for the drawn text at this place: where a seed writes one, the element that holds
   *  the seeded text, found by its first line (`STORED_TEXT_LEADS`). */
  readonly locate: (page: Page) => Locator;
  /** The renderer call that draws the text, `file:line` under `web/src/`, with what mounts it. */
  readonly source: string;
  /** Why no stored text drawn here can draw a table or a code block, or undefined where one can. */
  readonly unseedableReason?: string;
  /** Where the row opens the place (`StoredTextView`). */
  readonly view: StoredTextView;
  /** Plain name of this place, used in failure lines. */
  readonly what: string;
}

/** Why an inline body draws no block: what `MarkdownBody`'s `inline` variant draws. */
const INLINE =
  "it is drawn by `MarkdownBody` inline (`refs/MarkdownBody.tsx:49-82,294-299`), which draws the " +
  "first paragraph's words and the plain words of every later paragraph and leaves out a code " +
  "block's lines, so it draws no `table` and no `pre`";

/** Why a preview draws no block: what `MarkdownPreview` draws. */
const PREVIEW =
  "it is drawn by `MarkdownPreview` (`refs/MarkdownPreview.tsx:107-113`), which draws a text on " +
  "one run of words as the inline body does, so it draws no `table` and no `pre`";

/** For each of Details' places, the first line of the text the seed writes there, or why no text
 *  drawn there can hold a block. */
const DETAILS_TEXTS: Record<
  DetailsTextPlaceId,
  { readonly lead: string } | { readonly unseedableReason: string }
> = {
  approval_reason: {
    unseedableReason: `${INLINE} (\`issue/ApprovalSteps.tsx:194-201\`); the header chip's Reviews dialog draws the same reason whole (\`reviews_reason\`)`,
  },
  components: { unseedableReason: `${INLINE} (\`issue/IssueComponentsLine.tsx:197-202\`)` },
  document_ask_card: { lead: STORED_TEXT_LEADS.documentAsk },
  document_decision_card: { lead: STORED_TEXT_LEADS.decision },
  document_pinned_tab: { lead: STORED_TEXT_LEADS.pinned },
  document_thread_card: {
    unseedableReason: `the card stands collapsed in Details, where its root's words are a two-line preview (\`margin/ThreadCard.tsx:723-768\`, \`CollapsedRootPreview\` :175-196): ${PREVIEW}; the card opened is \`document_thread_opened\``,
  },
  focused_ask_facts: { lead: STORED_TEXT_LEADS.earlierWording },
  history_event_line: {
    unseedableReason: `${INLINE} (\`activity/SentenceParts.tsx:92-98\`)`,
  },
  history_handoff: { lead: STORED_TEXT_LEADS.handoff },
  history_turn: { lead: STORED_TEXT_LEADS.historyTurn },
  pins_event_line: { unseedableReason: `${INLINE} (\`activity/SentenceParts.tsx:92-98\`)` },
  referenced_by: { lead: STORED_TEXT_LEADS.referencing },
};

/** `DETAILS_TEXT_PLACES`, each with the id, the locator, the source and the surface that list
 *  holds, its locator narrowed to the seeded text where a seed writes one (`DETAILS_TEXTS`). */
const DETAILS_PLACES: readonly StoredTextPlace[] = DETAILS_TEXT_PLACES.map(
  (place): StoredTextPlace => {
    const text = DETAILS_TEXTS[place.id];
    const shared = {
      id: place.id,
      source: place.source,
      view: place.surface === "document" ? "document-details" : "details",
      what: place.what,
    } as const;
    return "lead" in text
      ? { ...shared, locate: (page) => place.locate(page).filter({ hasText: text.lead }) }
      : { ...shared, locate: place.locate, unseedableReason: text.unseedableReason };
  }
);

/** A node's words that `page` draws, as every row of the outline and of a view marks them. */
function nodeWords(page: Page, row: string): Locator {
  return issuePage(page).locator(`${row} [data-node-words]`);
}

/** The Dashboard item of `kind` (`dashboard/WaitingList.tsx:283`). */
function dashboardItems(page: Page, kind: "decision" | "question" | "thread"): Locator {
  return dashboardView(page).locator(`[data-testid^="dashboard-item-${kind}-"]`);
}

/**
 * Every place of the new issue page that draws a stored text, read at the issue's branch merged
 * with `main` (655c3613): first the control group, drawn inside a node's words, then every place
 * drawn outside them. A place that draws its text inline or as a one-line preview names why no
 * text drawn there can hold a block (`unseedableReason`).
 */
export const STORED_TEXT_PLACES: readonly StoredTextPlace[] = [
  {
    id: "outline_words",
    locate: (page) =>
      nodeWords(page, "[data-node-row]").filter({ hasText: STORED_TEXT_LEADS.comment }),
    source: "features/issue-page/NodeRow.tsx:366-388",
    view: "conversation",
    what: "a comment's words in the outline",
  },
  {
    id: "decisions_words",
    locate: (page) =>
      nodeWords(page, "[data-node-row]").filter({ hasText: STORED_TEXT_LEADS.decision }),
    source: "features/issue-page/decisions-filter/DecisionsRow.tsx:226-240",
    view: "decisions",
    what: "a decision's words in the Decisions view",
  },
  {
    id: "plan_task_line",
    locate: (page) => nodeWords(page, "[data-plan-bar-row]"),
    source:
      "features/issue-page/plan-filter/PlanFilterBody.tsx:1165-1172 (useTaskLine :458-463, node-line.tsx:34-47)",
    unseedableReason:
      "the Plan view draws a task as its first line, a plain string (`useNodeLine`, `issue-page/node-line.tsx:47`), so it draws no `table` and no `pre`",
    view: "plan",
    what: "a task's line in the Plan view",
  },
  {
    id: "spec_statement",
    locate: (page) =>
      nodeWords(page, "[data-spec-statement]").filter({ hasText: STORED_TEXT_LEADS.statement }),
    source: "features/issue-page/spec-filter/SpecFilterBody.tsx:1552-1561",
    view: "spec",
    unseedableReason:
      "a statement is a requirement block, whose content is paragraph+ (`packages/envoy/internal/dispatch/pmdoc/schema/blocks.json`): the server refuses a table or a code block in it (INVALID_OP), so its words hold neither",
    what: "a statement's words in the Spec view",
  },
  {
    id: "verification_statement",
    locate: (page) =>
      nodeWords(page, "[data-verification-card]").filter({ hasText: STORED_TEXT_LEADS.statement }),
    source:
      "features/issue-page/verification-filter/VerificationFilterBody.tsx:1271-1277 (CutWords.tsx:43-49)",
    view: "verification",
    unseedableReason:
      "a statement is a requirement block, whose content is paragraph+ (`packages/envoy/internal/dispatch/pmdoc/schema/blocks.json`): the server refuses a table or a code block in it (INVALID_OP), so its words hold neither",
    what: "a statement's words in the Verification view",
  },
  ...DETAILS_PLACES,
  {
    id: "threads_record",
    locate: (page) =>
      openedRecord(page)
        .locator("li[data-thread-entry]")
        .filter({ hasText: STORED_TEXT_LEADS.reply }),
    source: "features/issue-page/threads/RecordEntry.tsx:104-112",
    view: "threads",
    what: "a reply's words in Threads' record",
  },
  {
    id: "dashboard_thread_reply",
    locate: (page) =>
      dashboardItems(page, "thread").locator("li").filter({ hasText: STORED_TEXT_LEADS.reply }),
    source: "features/dashboard/ThreadItem.tsx:110-112",
    view: "dashboard",
    what: "a reply's words in Dashboard's thread",
  },
  {
    id: "outline_answer",
    locate: (page) =>
      issuePage(page)
        .locator("[data-node-answer] [data-answer-text]")
        .filter({ hasText: STORED_TEXT_LEADS.answer }),
    source: "features/issue-page/NodeRow.tsx:1248-1261 (AskAnswer, NodeRow.tsx:423-431)",
    view: "conversation",
    what: "a question's answer in the outline",
  },
  {
    id: "outline_options",
    locate: (page) => issuePage(page).locator("[data-node-options]"),
    source: "features/issue-page/NodeRow.tsx:1003-1009,1015-1021 (NodeOptions)",
    unseedableReason: INLINE,
    view: "conversation",
    what: "a question's options and their descriptions in the outline",
  },
  {
    id: "outline_answer_choices",
    locate: (page) => issuePage(page).locator("[data-answer-choice]"),
    source: "features/issue-page/NodeRow.tsx:1290-1296 (AnswerChoices, NodeRow.tsx:1245-1247)",
    unseedableReason: INLINE,
    view: "conversation",
    what: "the options an answer chose, in the outline",
  },
  {
    id: "decisions_answer",
    locate: (page) =>
      issuePage(page)
        .locator("[data-node-answer] [data-answer-text]")
        .filter({ hasText: STORED_TEXT_LEADS.answer }),
    source: "features/issue-page/decisions-filter/DecisionsRow.tsx:267-269 (NodeRow.tsx:1248-1261)",
    view: "decisions",
    what: "a question's answer in the Decisions view",
  },
  {
    id: "decisions_declined_note",
    locate: (page) =>
      issuePage(page)
        .locator("[data-ask-declined] [data-declined-note]")
        .filter({ hasText: STORED_TEXT_LEADS.declined }),
    source: "features/issue-page/decisions-filter/DecisionsRow.tsx:465-476",
    view: "decisions",
    what: "a declined question's note in the Decisions view",
  },
  {
    id: "decisions_change",
    locate: (page) =>
      issuePage(page)
        .locator("[data-decision-change] [data-change-words]")
        .filter({ hasText: STORED_TEXT_LEADS.change }),
    source: "features/issue-page/decisions-filter/DecisionsRow.tsx:567-578",
    view: "decisions",
    what: "a change asked of a decision, in the Decisions view",
  },
  {
    id: "dashboard_decision_heading",
    locate: (page) => dashboardItems(page, "decision").locator("h3"),
    source: "features/dashboard/WaitingList.tsx:154 (decision-card/DecisionCard.tsx:391-402)",
    unseedableReason:
      "a decision's heading is the `##` line that heads its section of the decisions document, one line of words, which holds no table and no code block",
    view: "dashboard",
    what: "a decision's heading on Dashboard's card",
  },
  {
    id: "dashboard_decision_text",
    locate: (page) =>
      dashboardItems(page, "decision")
        .locator("[data-decision-text]")
        .filter({ hasText: STORED_TEXT_LEADS.decision }),
    source: "features/dashboard/WaitingList.tsx:160-162 (decision-card/DecisionCard.tsx:433-435)",
    view: "dashboard",
    what: "a decision's words on Dashboard's card",
  },
  {
    id: "dashboard_question",
    locate: (page) =>
      dashboardItems(page, "question").filter({ hasText: STORED_TEXT_LEADS.question }),
    source:
      "features/ask-body/AskBody.tsx:671-680 (dashboard/DashboardAskBody.tsx:50, dashboard/row-text.tsx:9-11)",
    view: "dashboard",
    what: "a question's words on Dashboard's card",
  },
  {
    // Dashboard hands the ask body `rowText`, which draws every text of the ask with `RowText`
    // and drops the option rows' `variant: "inline"`, so an option is drawn whole here.
    id: "dashboard_option",
    locate: (page) =>
      dashboardItems(page, "question").filter({ hasText: STORED_TEXT_LEADS.option }),
    source: "features/ask-body/AskOptionRow.tsx:73-91 (dashboard/row-text.tsx:9-11)",
    view: "dashboard",
    what: "a question's option and its description on Dashboard's card",
  },
  {
    id: "document_thread_opened",
    locate: (page) =>
      page
        .getByRole("dialog", { exact: true, name: "Thread" })
        .locator('[data-testid^="margin-comment-"]')
        .filter({ hasText: STORED_TEXT_LEADS.documentThread }),
    source: "features/margin/ThreadCard.tsx:259-266,614-620 (margin/MarginSheet.tsx:508-535)",
    view: "thread-dialog",
    what: "a thread on the spec opened from Details, in the phone's Thread dialog",
  },
  {
    id: "thread_reply_quote",
    locate: (page) =>
      page.getByRole("dialog", { exact: true, name: "Thread" }).getByText("Replying to"),
    source: "features/margin/ThreadCard.tsx:685-693 (conversation/ReplyQuote.tsx:120-128)",
    unseedableReason: `a reply's quote of the passage it answers is one line: ${PREVIEW}`,
    view: "thread-dialog",
    what: "a reply's quote in an opened thread",
  },
  {
    id: "reviews_reason",
    locate: (page) =>
      page
        .getByRole("dialog", { exact: true, name: "Reviews" })
        .locator("li")
        .filter({ hasText: STORED_TEXT_LEADS.review }),
    source: "features/doc/ApprovalChip.tsx:221-231 (issue-page/IssuePropertiesRow.tsx:260-267)",
    view: "reviews",
    what: "a review's reason in the header approval chip's Reviews dialog",
  },
  {
    id: "document_open_decision",
    locate: (page) => page.getByRole("navigation", { exact: true, name: "Open decisions" }),
    source: "features/doc/ProofDocument.tsx:1278-1310 (refs/plain-text.tsx:344-371)",
    unseedableReason:
      "`PlainText` hands the line the question's plain words (`refs/plain-text.tsx:344-371`), drawn as a link's words, so it draws no `table` and no `pre`",
    view: "document",
    what: "the opened document's open decision line",
  },
  {
    id: "box_reply_quote",
    locate: (page) => issuePage(page).getByText("Replying to"),
    source: "features/conversation/ReplyQuote.tsx:120-128 (conversation/MentionComposer.tsx:2052)",
    unseedableReason: `the quote of what the box replies to is one line: ${PREVIEW}`,
    view: "conversation",
    what: "the box's quote of what it replies to",
  },
];

/** The fifth decision's words in R7's seed (`issue-layout-seed-text.ts`'s `seededDecisions`): an
 *  agent's decision tied to the fourth requirement, which a person asks to change by a comment
 *  anchored on these words (`issue-page/decision-review.ts`'s `decisionChangeComments`). */
const CHANGED_DECISION_WORDS = "One panel holds the properties and the conversation.";

/** The issue `seedStoredTexts` writes: R7's whole issue, and the records of it the R9 row opens
 *  its places from. */
export interface StoredTextSeed extends WholeIssueSeed {
  /** The ask whose first wording holds the blocks, since reworded: Details' facts of the focused
   *  row draw that wording. */
  readonly editedAskId: string;
  /** The handoff whose summary holds the blocks, an entry of Details' history. */
  readonly handoffId: string;
  /** The comment thread the planner's reply with the blocks answers: Threads opens its record,
   *  and Dashboard lists it. */
  readonly threadId: string;
}

/**
 * R7's whole issue (`seedWholeIssue`) with a stored text that holds both wide blocks
 * (`storedText`) in each place of `STORED_TEXT_PLACES` a text can hold them, by INV-13's path
 * (`e2e/issue-page-n.e2e.ts`'s "every place Details draws a stored text follows its links in the
 * page"), each write in the order that row makes it, and the places outside Details after them.
 * Referenced by draws only the block that holds the mention, so that comment is one wide table
 * holding it (`excerptTable`). The history's turn and handoff are written last, so they head the
 * history's first page.
 */
export async function seedStoredTexts(): Promise<StoredTextSeed> {
  const seeded = await seedWholeIssue();
  const text = (lead: keyof typeof STORED_TEXT_LEADS) => storedText(STORED_TEXT_LEADS[lead]);

  // A passage of the first decision, which the Decisions view, Dashboard's card and the spec's
  // margin draw.
  await editArtifact(seeded.decisionsArtifactId, {
    ops: [{ after: `block:${seeded.decisions[0]}`, markdown: text("decision"), op: "insert" }],
  });

  // The review's reason, which the header chip's Reviews dialog draws, on an approval request.
  await requestApproval(
    seeded.specArtifactId,
    { summary: "Read the runs before you approve." },
    asPlanner
  );
  await reviewArtifact(
    seeded.specArtifactId,
    { reason: text("review"), state: "changes_requested" },
    { login: "bob" }
  );

  // Details: the Referenced by excerpt, whose code block closes inside the server's cut, the
  // focused row's earlier wording, the spec's ask card, the spec's thread card, and the spec's
  // Pinned tab.
  await createComment(seeded.parentKey, {
    body: excerptTable(`dispatch://${seeded.key}`),
  });
  const editedAsk = await createAsk(seeded.key, { question: text("earlierWording") }, asPlanner);
  await editAsk(editedAsk.id, { question: "Reworded question for Details facts?" }, asPlanner);
  await createAsk(
    seeded.key,
    { anchor: { artifact: "spec", quote: requirementText(1) }, question: text("documentAsk") },
    asPlanner
  );
  await createComment(seeded.key, {
    anchor: { artifact: "spec", quote: requirementText(3) },
    body: text("documentThread"),
  });
  const pinned = await createComment(seeded.key, { body: text("pinned") });
  const state = (await getMyState("alice"))[seeded.key];
  await putIssueState(
    seeded.key,
    {
      dismissed: [pinnedItemMarker(conversationItemId("comment", pinned.id))],
      pinned: true,
      seq: (state?.seq ?? 0) + 1,
    },
    { login: "alice" }
  );

  // The outline's comment; the thread Threads opens and Dashboard lists, whose reply holds the
  // blocks; an answer, a declined question's note and a decision's change, which the outline and
  // the Decisions view draw; and the two questions Dashboard lists.
  await createComment(seeded.key, { body: text("comment") });
  const root = await createComment(seeded.key, { body: "Which runs did the change pass?" });
  await createComment(seeded.key, { body: text("reply"), reply_to: root.id }, asPlanner);
  const answered = await createAsk(
    seeded.key,
    { question: "Which runs did the change pass on a phone?" },
    asPlanner
  );
  await answerAsk(answered.id, { expected_edited_at: null, selected: [], text: text("answer") });
  const declined = await createAsk(
    seeded.key,
    { question: "Which runs does the release need?" },
    asPlanner
  );
  await declineAsk(declined.id, { note: text("declined") });
  await createComment(seeded.key, {
    anchor: { artifact: seeded.decisionsArtifactId, quote: CHANGED_DECISION_WORDS },
    body: text("change"),
  });
  await createAsk(seeded.key, { question: text("question") }, asPlanner);
  await createAsk(
    seeded.key,
    {
      options: [{ description: text("option"), label: "Keep the runs" }],
      question: "Which runs does the phone keep?",
    },
    asPlanner
  );

  // Details' history: an agents-only comment, a turn, and a handoff.
  await createComment(seeded.key, { body: text("historyTurn") }, asPlanner);
  const handoff = await createHandoff(seeded.key, "implement", { summary: text("handoff") });

  return { ...seeded, editedAskId: editedAsk.id, handoffId: handoff.id, threadId: root.id };
}

/** One `table` or `pre` of a drawn stored text, as the page lays it out. */
export interface WideBlock {
  /** Its box's right edge. */
  readonly right: number;
  /** The right edge of what it draws: past its box where its own `overflow-x` is `visible` and
   *  what it holds is wider than it. */
  readonly reach: number;
  readonly width: number;
  readonly scrollWidth: number;
  readonly clientWidth: number;
  readonly display: string;
  readonly overflowX: string;
  readonly maxWidth: string;
  /** The nearest box around it that scrolls sideways - `overflow-x` of `auto`, `scroll` or
   *  `overlay`, and wider inside than out - by its `data-testid`, else its tag and first `data-`
   *  attribute. */
  readonly scrolledBy?: {
    readonly name: string;
    readonly scrollWidth: number;
    readonly clientWidth: number;
  };
  /** The nearest box around it, under that one, that cuts what it draws at its right edge: an
   *  `overflow-x` of `hidden` or `clip`, ending before the block's reach. */
  readonly clippedBy?: { readonly name: string; readonly right: number };
  readonly tag: string;
}

/** A place's drawn text read in the page: every `table` and `pre` in it, and how wide the page
 *  is against its window. */
export interface WideBlockReading {
  readonly blocks: readonly WideBlock[];
  /** `document.documentElement`'s `clientWidth` and `scrollWidth`, and `window.innerWidth`. */
  readonly clientWidth: number;
  readonly innerWidth: number;
  readonly scrollWidth: number;
}

/** Reads `text`, one place's drawn stored text, in one evaluation in the page
 *  (`WideBlockReading`). */
export function readWideBlocks(text: Locator): Promise<WideBlockReading> {
  return text.evaluate((element) => {
    const named = (box: Element): string => {
      const testId = box.getAttribute("data-testid");
      if (testId !== null) return `[data-testid="${testId}"]`;
      const tag = box.tagName.toLowerCase();
      const mark = [...box.attributes].find((attribute) => attribute.name.startsWith("data-"));
      return mark === undefined ? tag : `${tag}[${mark.name}]`;
    };
    const blocks = [...element.querySelectorAll("table, pre")].map((block) => {
      const box = block.getBoundingClientRect();
      const style = getComputedStyle(block);
      const reach =
        style.overflowX === "visible"
          ? box.left + Math.max(box.width, block.scrollWidth)
          : box.right;
      let scrolledBy: { clientWidth: number; name: string; scrollWidth: number } | undefined;
      let clippedBy: { name: string; right: number } | undefined;
      for (
        let around = block.parentElement;
        around !== null && around !== document.documentElement && scrolledBy === undefined;
        around = around.parentElement
      ) {
        const overflowX = getComputedStyle(around).overflowX;
        if (
          ["auto", "overlay", "scroll"].includes(overflowX) &&
          around.scrollWidth > around.clientWidth + 1
        ) {
          scrolledBy = {
            clientWidth: around.clientWidth,
            name: named(around),
            scrollWidth: around.scrollWidth,
          };
        } else if (clippedBy === undefined && ["clip", "hidden"].includes(overflowX)) {
          const right = around.getBoundingClientRect().right;
          if (right + 1 < reach) clippedBy = { name: named(around), right: Math.round(right) };
        }
      }
      return {
        clientWidth: block.clientWidth,
        clippedBy,
        display: style.display,
        maxWidth: style.maxWidth,
        overflowX: style.overflowX,
        reach: Math.round(reach),
        right: Math.round(box.right),
        scrollWidth: block.scrollWidth,
        scrolledBy,
        tag: block.tagName.toLowerCase(),
        width: Math.round(box.width),
      };
    });
    return {
      blocks,
      clientWidth: document.documentElement.clientWidth,
      innerWidth: window.innerWidth,
      scrollWidth: document.documentElement.scrollWidth,
    };
  });
}

/**
 * The failure lines of one place, `what`, read at a window `viewport` px wide (`reading`):
 * - the page is wider than the window - its `scrollWidth` past its `clientWidth`, as
 *   `assertPageFits` reads it, or `innerWidth` past the window, where WebKit zooms out to fit
 *   (`e2e/unclipped.ts`) - each block of the place that reaches past the window, outside any box
 *   that scrolls or cuts it, named as what widens it, or a line that says none of them does;
 * - each block a box around it cuts at its right edge, by that box;
 * - each box around a block that scrolls sideways, by that box.
 * Each line is listed once.
 */
export function wideBlockFailures(
  what: string,
  reading: WideBlockReading,
  viewport: number
): string[] {
  const failures = new Set<string>();
  if (reading.scrollWidth > reading.clientWidth || reading.innerWidth > viewport) {
    const wide = `${what}: the page is ${Math.max(reading.scrollWidth, reading.innerWidth)} px wide in a ${viewport} px viewport`;
    const widening = reading.blocks.filter(
      (block) =>
        block.reach > viewport && block.scrolledBy === undefined && block.clippedBy === undefined
    );
    if (widening.length === 0) failures.add(`${wide}, widened by none of its blocks`);
    for (const block of widening) {
      failures.add(`${wide}, widened by its ${block.tag} (${block.reach} px)`);
    }
  }
  for (const block of reading.blocks) {
    if (block.clippedBy !== undefined) {
      failures.add(`${what}: its ${block.tag} is clipped by ${block.clippedBy.name}`);
    }
    if (block.scrolledBy !== undefined) {
      failures.add(`${what}: ${block.scrolledBy.name} scrolls sideways`);
    }
  }
  return [...failures];
}
