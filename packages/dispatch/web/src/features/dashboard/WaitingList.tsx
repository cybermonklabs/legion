import { type FocusEvent, type ReactNode, useMemo, useRef } from "react";

import { primarySpec } from "../../api/issue-cache";
import type { DecisionEntry, DisplayTree, IssueAskRow, IssueDetails } from "../../api/types";
import { ownStopOf } from "../../components/focus-place";
import { pageHairBorder } from "../../theme/classes";
import { pageInkText, pageMutedText } from "../../theme/shell-classes";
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
import { decisionTextSource } from "../issue/decision-entries";
import { useDecisionHeadingWords } from "../issue/decision-heading";
import { lastRowOf, useFirstNewRow } from "../issue-page/first-new-row";
import { isBlurringKeptSlot, useSetFocusedNode } from "../issue-page/focused-node";
import { DETAILS_ATTRIBUTE } from "../issue-page/margin-slot";
import { PageButton } from "../issue-page/PageButton";
import { authorText, pageChrome, pressLine } from "../issue-page/page-structure";
import {
  DASHBOARD_WORDS,
  EMPTY_STATE_LINES,
  NODE_STATE_WORDS,
  PRESET_NAMES,
} from "../issue-page/page-words";
import { RowText } from "../issue-page/RowText";
import { buildDispatchReference } from "../refs/routes";
import { type TextSource, textSourceOf } from "../refs/text-references";
import { DashboardAskBody } from "./DashboardAskBody";
import { textMarks } from "./row-text";
import { ThreadItem } from "./ThreadItem";
import type { DashboardNames } from "./useDashboardNames";
import type { WaitingItem } from "./useWaitingItems";

export type DashboardPage = "today" | "new";

const PALETTES: Readonly<Record<DashboardPage, CardPalette>> = { new: "page", today: "main" };

export const WAITING_STEP = 5;

function AskItem({
  ask,
  issueKey,
  page,
}: {
  ask: IssueAskRow;
  issueKey: string;
  page: DashboardPage;
}): ReactNode {
  const setFocusedNode = useSetFocusedNode();
  const body = <DashboardAskBody ask={ask} palette={PALETTES[page]} />;
  if (page === "today") return body;
  const focus = () =>
    setFocusedNode({
      author: ask.author,
      id: ask.id,
      item: { id: ask.id, kind: "ask" },
      reference: buildDispatchReference({ id: ask.id, key: issueKey, kind: "ask" }),
      source: textSourceOf("ask", ask.id, issueKey, ask.question_document),
      state: NODE_STATE_WORDS.ask.open,
      text: ask.question,
      ...(ask.question_tree === undefined ? {} : { tree: ask.question_tree }),
      type: "ask",
    });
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
      {}
      <div className="contents" {...authorText}>
        <ApprovalChip artifact={document} variant="header" />
      </div>
    </div>
  );
}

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
  const card = useMemo(() => fromEntry(decision), [decision]);
  const shown = useMemo(
    () => withStatementTexts(card, (reference) => ({ text: names.excerptOf(reference) })),
    [card, names]
  );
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
      return <AskItem ask={item.ask} issueKey={issue.key} page={page} />;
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
          row={item.row}
          viewer={viewer}
        />
      );
  }
}

function headingOf(section: HTMLElement | null): HTMLElement | null {
  const heading = section?.querySelector("h2");
  return heading == null ? null : ownStopOf(heading);
}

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
  issue: IssueDetails | undefined;
  items: readonly WaitingItem[] | undefined;
  names: DashboardNames;
  onMore: () => void;
  page: DashboardPage;
  viewer: string | undefined;
}): ReactNode {
  const shown = items?.slice(0, drawn) ?? [];
  const left = (items?.length ?? 0) - shown.length;
  const section = useRef<HTMLElement>(null);
  const { list, moreLeft } = useFirstNewRow<HTMLOListElement>(
    shown.map((item) => `${item.kind}-${item.id}`),
    ownStopOf,
    (rows) => lastRowOf(rows) ?? headingOf(section.current)
  );
  return (
    <section aria-label={DASHBOARD_WORDS.parts.waiting} className="space-y-3" ref={section}>
      <div className="flex items-baseline gap-3">
        {items === undefined ? null : (
          <p
            className={`text-3xl leading-none font-semibold tabular-nums ${pageInkText}`}
            data-testid="dashboard-waiting-count"
            {...{ elementtiming: "issue-page-content" }}
            {...authorText}
          >
            {items.length}
          </p>
        )}
        <h2 className={`text-base font-semibold ${pageInkText}`} {...pageChrome}>
          {DASHBOARD_WORDS.parts.waiting}
        </h2>
      </div>
      {items === undefined || issue === undefined ? null : items.length === 0 ? (
        <p className={`text-sm ${pageMutedText}`} {...pageChrome}>
          {EMPTY_STATE_LINES.dashboard}
        </p>
      ) : (
        <ol className="space-y-3" ref={list}>
          {shown.map((item) => (
            <li
              className={`rounded-xl border p-3 ${pageHairBorder}`}
              data-testid={`dashboard-item-${item.kind}-${item.id}`}
              key={`${item.kind}-${item.id}`}
            >
              <ItemBody issue={issue} item={item} names={names} page={page} viewer={viewer} />
            </li>
          ))}
        </ol>
      )}
      {left > 0 ? (
        <div className={`flex ${pressLine}`}>
          <PageButton
            count={{ marks: authorText, unit: DASHBOARD_WORDS.left, value: `${left}` }}
            onClick={onMore}
            ref={moreLeft}
            variant="secondary"
            wrap
          >
            {DASHBOARD_WORDS.next_five}
          </PageButton>
        </div>
      ) : null}
    </section>
  );
}
