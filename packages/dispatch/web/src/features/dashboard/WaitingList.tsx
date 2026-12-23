import { useQuery } from "@tanstack/react-query";
import { type FocusEvent, type ReactNode, type Ref, useMemo } from "react";

import { primarySpec } from "../../api/issue-cache";
import { issueAskThreadsQuery } from "../../api/queries";
import type { DecisionEntry, DisplayTree, IssueAskThreadRow, IssueDetails } from "../../api/types";
import { dsGhostControlStart } from "../../components/design-controls";
import { pageHairBorder } from "../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { cardPaths, fromEntry, withStatementTexts } from "../decision-card/adapters";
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
import { useApprovalCardState } from "../inbox/ApprovalRequestReview";
import { AskCard } from "../inbox/AskCard";
import { AskAssignWritesProvider } from "../inbox/AssignToMe";
import { AskSnoozeWritesProvider } from "../inbox/useAskSnooze";
import { decisionTextSource } from "../issue/decision-entries";
import { useDecisionHeadingWords } from "../issue/decision-heading";
import { isBlurringKeptSlot, useSetFocusedNode } from "../issue-page/focused-node";
import { DETAILS_ATTRIBUTE } from "../issue-page/margin-slot";
import { authorText, pageChrome } from "../issue-page/page-structure";
import {
  DASHBOARD_WORDS,
  EMPTY_STATE_LINES,
  NODE_STATE_WORDS,
  PRESET_NAMES,
} from "../issue-page/page-words";
import { RowText } from "../issue-page/RowText";
import { CachedNaming } from "../refs/agent-registry";
import { buildIssuePath } from "../refs/page-routes";
import { EVENT_FRESH } from "../refs/reference-target";
import { buildDispatchReference } from "../refs/routes";
import { type TextSource, textSourceOf } from "../refs/text-references";
import { DashboardPartHeading } from "./DashboardPartHeading";
import { rowText, textMarks } from "./row-text";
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

/** How many items the list draws at a time (R4). */
export const WAITING_STEP = 5;

/** A question or approval answered in its shared card. On the new page, focus inside it
 *  selects the ask for Details; today's page draws no Details panel. */
function AskItem({
  ask,
  issue,
  page,
  viewer,
  updatedAt,
}: {
  ask: IssueAskThreadRow;
  issue: IssueDetails;
  page: DashboardPage;
  viewer: string | undefined;
  updatedAt: number;
}): ReactNode {
  const setFocusedNode = useSetFocusedNode();
  const { approvalAwaits, approvalState } = useApprovalCardState(ask);
  const body = (
    <div {...authorText}>
      <CachedNaming.Provider value={true}>
        <AskAssignWritesProvider>
          <AskSnoozeWritesProvider>
            <AskCard
              agentNames="cache"
              approvalAwaits={approvalAwaits}
              approvalState={approvalState}
              ask={ask}
              head={{
                issue: { key: issue.key, status: issue.status, title: issue.title },
                priority: {
                  priority: issue.priority,
                  priority_from: issue.priority_from,
                  resolved_priority: issue.resolved_priority,
                  urgentMark: page === "new" ? "bars" : "square",
                },
                actions: {
                  assigns: true,
                  openPage: buildIssuePath({ id: ask.id, key: issue.key, kind: "ask" }),
                  snoozes: true,
                  unassigned: issue.assignee === null,
                  viewer,
                },
              }}
              initialThread={{ ask, ...ask.thread, mark: ask.mark }}
              initialThreadUpdatedAt={updatedAt}
              marks={textMarks}
              palette={PALETTES[page]}
              renderText={rowText}
            />
          </AskSnoozeWritesProvider>
        </AskAssignWritesProvider>
      </CachedNaming.Provider>
    </div>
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
      source: textSourceOf("ask", ask.id, issue.key, ask.question_document),
      state: NODE_STATE_WORDS.ask.open,
      text: ask.question,
      ...(ask.question_tree === undefined ? {} : { tree: ask.question_tree }),
      type: "ask",
    });
  // The focus leaving the item hands the page back to the issue itself, as the outline does
  // (`IssueTree.tsx`'s `useReleaseFocus`), unless it went to Details, where the reader reads the
  // ask's facts, or stays inside the item. A switch that keeps Dashboard hidden blurs the item
  // (`stage.tsx`'s `KeptSlot`), which keeps the ask, as the outline keeps its node.
  const release = (event: FocusEvent<HTMLDivElement>) => {
    if (isBlurringKeptSlot()) return;
    const to = event.relatedTarget;
    if (to instanceof Node && event.currentTarget.contains(to)) return;
    if (to instanceof Element && to.closest(`[${DETAILS_ATTRIBUTE}]`) !== null) return;
    setFocusedNode(undefined);
  };
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: this observes focus bubbling from the ask body's own controls to publish the page's focused node for Details; the wrapper itself is not interactive.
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
  const source = decisionTextSource(decision, documentId, issue.key);
  const { reads, tree: headingTree, words: name } = useDecisionHeadingWords(decision, source);
  // The card is made from the entry alone, and the statements' names are put in after, so a new
  // names object leaves the text's reading the same object and the body is not painted again
  // (`WaitingDecisionText`). `useDashboardNames` returns a new object whenever its read answers
  // or what Dashboard cites changes.
  const card = useMemo(() => fromEntry(decision), [decision]);
  const shown = useMemo(
    () => withStatementTexts(card, (reference) => ({ text: names.excerptOf(reference) })),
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
    paths: cardPaths(issue.key, primarySpec(issue)),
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
  ask,
  asksUpdatedAt,
  issue,
  item,
  names,
  page,
  viewer,
}: {
  ask: IssueAskThreadRow | undefined;
  asksUpdatedAt: number;
  issue: IssueDetails;
  item: WaitingItem;
  names: DashboardNames;
  page: DashboardPage;
  viewer: string | undefined;
}): ReactNode {
  switch (item.kind) {
    case "question":
    case "approval":
      return ask === undefined ? (
        <RowText
          markdown={item.ask.question}
          source={textSourceOf("ask", item.ask.id, issue.key, item.ask.question_document)}
          tree={item.ask.question_tree}
        />
      ) : (
        <AskItem ask={ask} issue={issue} page={page} updatedAt={asksUpdatedAt} viewer={viewer} />
      );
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
          issue={issue}
          issueKey={issue.key}
          palette={PALETTES[page]}
          row={item.row}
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
  ref,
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
  /** The list's own section, which the header's press of "Waiting on you · N" brings into view
   *  (`DashboardTab`, `waiting-in-view.ts`). */
  ref?: Ref<HTMLElement>;
  viewer: string | undefined;
}): ReactNode {
  const shown = items?.slice(0, drawn) ?? [];
  const left = (items?.length ?? 0) - shown.length;
  // The waiting count keeps its plain read. Only a drawn ask card needs the shared threads.
  const threads = useQuery({
    ...issueAskThreadsQuery(issue?.key ?? ""),
    ...EVENT_FRESH,
    enabled:
      issue !== undefined &&
      shown.some((item) => item.kind === "question" || item.kind === "approval"),
  });
  const askById = useMemo(() => new Map(threads.data?.map((ask) => [ask.id, ask])), [threads.data]);
  return (
    <section aria-label={DASHBOARD_WORDS.parts.waiting} className="space-y-3" ref={ref}>
      <div className="flex items-baseline gap-3">
        {items === undefined ? null : (
          <p
            className={`text-xl leading-none font-semibold tabular-nums ${pageInkText}`}
            data-dashboard-heading=""
            data-testid="dashboard-waiting-count"
            {...{ elementtiming: "issue-page-content" }}
            {...authorText}
          >
            {items.length}
          </p>
        )}
        <DashboardPartHeading className={`text-xl font-semibold ${pageInkText}`}>
          {DASHBOARD_WORDS.parts.waiting}
        </DashboardPartHeading>
      </div>
      {items === undefined || issue === undefined ? null : items.length === 0 ? (
        <p className={`text-sm ${pageMutedText}`} {...pageChrome}>
          {EMPTY_STATE_LINES.dashboard}
        </p>
      ) : (
        <ol className="space-y-3">
          {shown.map((item) => (
            <li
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
              <ItemBody
                ask={askById.get(item.id)}
                asksUpdatedAt={threads.dataUpdatedAt}
                issue={issue}
                item={item}
                names={names}
                page={page}
                viewer={viewer}
              />
            </li>
          ))}
        </ol>
      )}
      {left > 0 ? (
        <button
          className={`${dsGhostControlStart} ${pageMutedText}`}
          onClick={onMore}
          type="button"
          {...pageChrome}
        >
          {DASHBOARD_WORDS.next_five}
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
