import { type FocusEvent, type ReactNode, useMemo } from "react";

import { primarySpec } from "../../api/issue-cache";
import type { DecisionEntry, DisplayTree, IssueAskRow, IssueDetails } from "../../api/types";
import { dsGhostControlStart } from "../../components/design-controls";
import { pageHairBorder } from "../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import {
  cardPaths,
  decisionPlace,
  excerptWords,
  fromEntry,
  withStatementTexts,
} from "../decision-card/adapters";
import { decisionDocumentId } from "../decision-card/change-anchor";
import {
  type CardPalette,
  DecisionCard,
  type DecisionCardProps,
  type DecisionText,
} from "../decision-card/DecisionCard";
import { useTextBelowHeading } from "../decision-card/useTextBelowHeading";
import { WritableDecisionCard } from "../decision-card/WritableDecisionCard";
import { ApprovalChip } from "../doc/ApprovalChip";
import { useDecisionHeadingWords } from "../issue/decision-heading";
import { ISSUE_SIDEBAR_ATTRIBUTE } from "../issue/IssueSidebar";
import type { PriorityUrgentMark } from "../issue/PriorityControl";
import { authorText, pageChrome } from "../issue/text-marks";
import { AskRowCard, useIssueRowAsk } from "../issue-page/AskRowCard";
import { isBlurringKeptSlot, useSetFocusedNode } from "../issue-page/focused-node";
import {
  DASHBOARD_WORDS,
  EMPTY_STATE_LINES,
  NODE_STATE_WORDS,
  PRESET_NAMES,
} from "../issue-page/page-words";
import { RowText } from "../issue-page/RowText";
import { buildDispatchReference } from "../refs/routes";
import { type TextSource, textSourceOf } from "../refs/text-references";
import { textMarks } from "./row-text";
import { ThreadItem } from "./ThreadItem";
import type { DashboardNames } from "./useDashboardNames";
import type { WaitingItem } from "./useWaitingItems";

/** The page Dashboard is drawn on: today's issue page, as its first tab, or the new page, as its
 *  opening view. */
export type DashboardPage = "today" | "new";

/** The palette the ask body and the decision card draw in on each page: the new page's own
 *  colours on the new page (dispatch://INFRA-3940 R13), and on today's page the classes they
 *  always drew there. */
const PALETTES: Readonly<Record<DashboardPage, CardPalette>> = { new: "page", today: "main" };

/** P0's mark in a card's head on each page: the bars the new page's header draws, and on today's
 *  page the square its header draws, so a card and the header above it say P0 one way. */
const URGENT_MARKS: Readonly<Record<DashboardPage, PriorityUrgentMark>> = {
  new: "bars",
  today: "square",
};

/** How many items the list draws at a time (R4). */
export const WAITING_STEP = 5;

/**
 * A question or an approval request of the list, as the one ask card (`issue-page/AskRowCard`,
 * the design's 9.1 and 17.7): its head with the kind, the urgency, the issue's priority, Snooze
 * and the "⋯", the question, its options, the thread and the box the reader answers in, with no
 * issue line, since the page is that issue. Both pages host the same card (root R39), and
 * neither rebuilds it; the card is seeded from the one read of the issue's asks with their
 * threads that every host on the page shares, so it reads no thread of its own and draws
 * nothing until that read answers.
 *
 * On the new page, the focus going inside the item sets the page's focused node to the ask, so
 * the sidebar draws that ask's facts where it draws a focused node's;
 * today's page has no such group.
 */
function AskItem({
  ask,
  issue,
  page,
}: {
  ask: IssueAskRow;
  issue: IssueDetails;
  page: DashboardPage;
}): ReactNode {
  const setFocusedNode = useSetFocusedNode();
  // The ask with its thread, from the one read every host of the card on the page shares, so
  // the card reads no thread of its own; until it answers the item draws nothing.
  const read = useIssueRowAsk(issue.key, ask.id);
  const body = (
    <AskRowCard
      priority={issue}
      read={read}
      unassigned={issue.assignee === null}
      urgentMark={URGENT_MARKS[page]}
    />
  );
  if (page === "today") return body;
  // The ask as the page's focused node reads it: the ask by its own id, its address, its words,
  // who asked it and how it stands, which is open for every ask the list holds.
  const focus = () =>
    setFocusedNode({
      author: ask.author,
      id: ask.id,
      item: { id: ask.id, kind: "ask" },
      reference: buildDispatchReference({ id: ask.id, key: issue.key, kind: "ask" }),
      source: textSourceOf("ask", ask.id, issue.key),
      state: NODE_STATE_WORDS.ask.open,
      text: ask.question,
      ...(ask.question_tree === undefined ? {} : { tree: ask.question_tree }),
      type: "ask",
    });
  // The focus leaving the item hands the page back to the issue itself, as the outline does
  // (`IssueTree.tsx`'s `useReleaseFocus`), unless it went to the sidebar, where the reader reads
  // the ask's facts, or stays inside the item. A switch that keeps Dashboard hidden blurs the item
  // (`stage.tsx`'s `KeptSlot`), which keeps the ask, as the outline keeps its node.
  const release = (event: FocusEvent<HTMLDivElement>) => {
    if (isBlurringKeptSlot()) return;
    const to = event.relatedTarget;
    if (to instanceof Node && event.currentTarget.contains(to)) return;
    if (to instanceof Element && to.closest(`[${ISSUE_SIDEBAR_ATTRIBUTE}]`) !== null) return;
    setFocusedNode(undefined);
  };
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: this observes focus bubbling from the card's own controls to publish the page's focused node for the sidebar; the wrapper itself is not interactive.
    <div onBlur={release} onFocus={focus}>
      {body}
    </div>
  );
}

/** An approval a newer version made stale, by the one approval control, in the page's words:
 *  the document by the page's word for it, the version approved and the newer one, and Approve
 *  and Request changes (R5). */
function StaleItem({
  document,
  issue,
}: {
  document: Extract<WaitingItem, { kind: "stale" }>["document"];
  issue: IssueDetails;
}): ReactNode {
  return (
    <div className="flex flex-wrap items-center gap-2">
      <span className={`text-sm font-medium ${pageInkText}`} {...pageChrome}>
        {document.id === issue.primary_artifact_id ? PRESET_NAMES.spec : PRESET_NAMES.verification}
      </span>
      {/* The one approval control draws its own words, not the page's: a hosted control, marked
          as the margin's own cards are (`IssueMargin.tsx`), and `contents` keeps the chip this
          line's item. */}
      <div className="contents" {...authorText}>
        <ApprovalChip artifact={document} variant="header" />
      </div>
    </div>
  );
}

/** The Waiting list's renderer of a decision's text: the text below the heading the card draws,
 *  by `RowText`, so neither a heading of the text nor the plain block that names it is drawn
 *  again (`textBelowHeading`, as the margin's renderer reads it). An answer with no reading is
 *  split with the text's own extent (`DecisionText.wholeText`), so a whole text's one leading
 *  byte order mark is dropped first. The card hands its renderer a new text object on each of
 *  its renders, and the list draws each item again whenever Dashboard draws it, so the body is
 *  made again only when the words, their reading, their extent or the name change: a body made
 *  from a reading holds a new copy of it (`tree`), which paints the text again and replaces the
 *  nodes a reader has scrolled, selected or focused in. */
function WaitingDecisionText({
  name,
  source,
  text,
}: {
  readonly name: string | undefined;
  readonly source: TextSource | undefined;
  readonly text: DecisionText;
}): ReactNode {
  const body = useTextBelowHeading(text, name);
  return <RowText markdown={body.markdown} source={source} tabStops tree={body.tree} />;
}

/** A decision to review, by the decision card with its author line and level word on (R5), its
 *  text and heading drawn by `RowText`, in the palette of the page it is drawn on. A statement
 *  it shaped is drawn by the words the batched name read gives it, so the card reads no
 *  statement of its own (R8). */
function DecisionItem({
  decision,
  issue,
  names,
  palette,
}: {
  decision: DecisionEntry;
  issue: IssueDetails;
  names: DashboardNames;
  palette: CardPalette;
}): ReactNode {
  const documentId = decisionDocumentId(issue, decision);
  const source = textSourceOf("artifact", documentId, issue.key);
  const { reads, tree: headingTree, words: name } = useDecisionHeadingWords(decision, source);
  // The card is made from the entry alone, and the statements' names are put in after, so a new
  // names object leaves the text's reading the same object and the body is not painted again
  // (`WaitingDecisionText`). `useDashboardNames` returns a new object whenever its read answers
  // or what Dashboard cites changes.
  const card = useMemo(() => fromEntry(decision), [decision]);
  const shown = useMemo(
    () =>
      // The words of the stored excerpt, and where the server cut it at its cap, ending after a
      // whole word with "…" (`excerptWords`): the statement read "…three routes o" on today's
      // Dashboard, cut inside a word with no ellipsis (the triage's item 18; the design's Part
      // 5, 21.2 rule 4).
      withStatementTexts(card, (reference) => ({
        text: excerptWords(names.excerptOf(reference)),
      })),
    [card, names]
  );
  // The heading's reading as the card's heading draws it, made again only for a new reading:
  // a new copy paints the heading again and replaces its nodes.
  const headingReading = useMemo(() => headingWords(headingTree), [headingTree]);
  const props: DecisionCardProps = {
    authorLine: true,
    decision: shown,
    heading: {
      node: <RowText markdown={card.heading} source={source} tabStops tree={headingReading} />,
      words: name,
    },
    marks: textMarks,
    palette,
    // The decision's own place: the frame head's "⋯" opens it, and the heading links it (the
    // design's Part 2, 9.7 row 1), as the comments margin's card already draws it.
    paths: { ...cardPaths(issue.key, primarySpec(issue)), decision: decisionPlace(decision) },
    renderText: (text) => (
      <WaitingDecisionText
        name={decision.question === null ? shown.heading : undefined}
        source={source}
        text={text}
      />
    ),
  };
  return (
    <>
      {reads}
      {documentId === undefined || issue.closed_at !== null ? (
        <DecisionCard {...props} />
      ) : (
        <WritableDecisionCard
          {...props}
          documentId={documentId}
          issueKey={issue.key}
          model={decision}
        />
      )}
    </>
  );
}

/** The reading of a decision's heading as the card's own heading element draws it: the card's
 *  heading is the one heading the reader's tools name, so a heading block of the reading is drawn
 *  as a paragraph of its words, as the heading parsed from its words is (`decisionHeading`). */
function headingWords(tree: DisplayTree | undefined): DisplayTree | undefined {
  const content = tree?.content;
  if (tree === undefined || !Array.isArray(content)) return tree;
  return {
    ...tree,
    content: (content as DisplayTree[]).map((node) => {
      if (node.type !== "heading") return node;
      const { attrs: _level, ...words } = node;
      return { ...words, type: "paragraph" };
    }),
  };
}

function ItemBody({
  issue,
  item,
  names,
  page,
  viewer,
}: {
  issue: IssueDetails;
  item: WaitingItem;
  names: DashboardNames;
  page: DashboardPage;
  viewer: string | undefined;
}): ReactNode {
  switch (item.kind) {
    case "question":
    case "approval":
      return <AskItem ask={item.ask} issue={issue} page={page} />;
    case "stale":
      return <StaleItem document={item.document} issue={issue} />;
    case "decision":
      return (
        <DecisionItem
          decision={item.decision}
          issue={issue}
          names={names}
          palette={PALETTES[page]}
        />
      );
    case "thread":
      return (
        <ThreadItem
          closed={issue.closed_at !== null}
          issueKey={issue.key}
          palette={PALETTES[page]}
          priority={issue}
          row={item.row}
          unassigned={issue.assignee === null}
          urgentMark={URGENT_MARKS[page]}
          viewer={viewer}
        />
      );
  }
}

/**
 * Dashboard's second part, first and largest (dispatch://INFRA-5702/spec#b-r-waiting): what waits
 * on the reader under its count, which is the number of items. It draws five items at a time,
 * newest first, each whole and acted on in place, with a control that says how many are left and
 * draws the next five; where nothing waits, one line of the page's words says so. Until the reads
 * the items come from have answered, it draws neither a count nor a line.
 */
export function WaitingList({
  drawn,
  issue,
  items,
  names,
  onMore,
  page,
  viewer,
}: {
  drawn: number;
  /** The issue, once its read has answered. */
  issue: IssueDetails | undefined;
  /** R4's items, newest first, once the reads they come from have answered. */
  items: readonly WaitingItem[] | undefined;
  names: DashboardNames;
  onMore: () => void;
  /** The page the list is drawn on. */
  page: DashboardPage;
  viewer: string | undefined;
}): ReactNode {
  const shown = items?.slice(0, drawn) ?? [];
  const left = (items?.length ?? 0) - shown.length;
  return (
    <section aria-label={DASHBOARD_WORDS.parts.waiting} className="space-y-3">
      <div className="flex items-baseline gap-3">
        {items === undefined ? null : (
          <p
            // The design language's three type sizes: the count and the heading beside it are
            // the largest of them, 20 px, where a 30 px count and a 16 px heading made a fourth
            // and a fifth (the design's Part 5, 21.2 rule 4; the triage's item 46).
            className={`text-xl leading-none font-semibold tabular-nums ${pageInkText}`}
            data-dashboard-heading=""
            data-testid="dashboard-waiting-count"
            {...{ elementtiming: "issue-page-content" }}
            {...authorText}
          >
            {items.length}
          </p>
        )}
        <h2
          className={`text-xl font-semibold ${pageInkText}`}
          data-dashboard-heading=""
          {...pageChrome}
        >
          {DASHBOARD_WORDS.parts.waiting}
        </h2>
      </div>
      {items === undefined || issue === undefined ? null : items.length === 0 ? (
        <p className={`text-sm ${pageMutedText}`} {...pageChrome}>
          {EMPTY_STATE_LINES.dashboard}
        </p>
      ) : (
        <ol className="space-y-3">
          {shown.map((item) => (
            <li
              // A question and an approval request are the one ask card, which draws the card's
              // own frame and its own content edge (`issue-page/AskRowCard`): a frame here would
              // nest a second one around those words, where the design draws one card's chrome
              // (step 9's review, visual issue a #8; 21.2 rules 1 and 8). A thread on an ask is
              // that same card (`ThreadItem`'s `AskThreadItem`), so it draws none either (the
              // triage's item 44). Every other item draws no frame of its own, so the list
              // gives it this one.
              className={
                item.kind === "question" ||
                item.kind === "approval" ||
                (item.kind === "thread" && item.row.kind === "ask")
                  ? "min-w-0"
                  : `rounded-xl border p-3 ${pageHairBorder}`
              }
              data-testid={`dashboard-item-${item.kind}-${item.id}`}
              key={`${item.kind}-${item.id}`}
            >
              <ItemBody issue={issue} item={item} names={names} page={page} viewer={viewer} />
            </li>
          ))}
        </ol>
      )}
      {left > 0 ? (
        <button
          // A ghost control that starts its line: no outline standing alone under a list of
          // cards, and its words on the list's own edge (the design's Part 5, 21.2 rules 1
          // and 3; the triage's items 28 and 30).
          className={`${dsGhostControlStart} ${pageMutedText}`}
          data-dashboard-more=""
          onClick={onMore}
          type="button"
          {...pageChrome}
        >
          {DASHBOARD_WORDS.next_five}
          {/* `whitespace-pre`: below 80rem under a finger every button is an inline flex box
              (`styles.css`), so each child of it is a flex item and the edge spaces of this
              one's text collapse - "Show the next five· 29 left" (the triage's item 24). */}
          <span className={`whitespace-pre ${pageQuietText}`}>
            {" · "}
            <span {...authorText}>{left}</span>
            {` ${DASHBOARD_WORDS.left}`}
          </span>
        </button>
      ) : null}
    </section>
  );
}
