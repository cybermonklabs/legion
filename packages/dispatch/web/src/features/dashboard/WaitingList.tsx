import { type FocusEvent, type ReactNode, useId, useLayoutEffect, useMemo, useRef } from "react";

import { primarySpec } from "../../api/issue-cache";
import { useRefusedReads } from "../../api/page-error";
import { askThreadQuery, issueOpenAsksQuery, issueQuery } from "../../api/queries";
import type { DecisionEntry, DisplayTree, IssueAskRow, IssueDetails } from "../../api/types";
import { focusGoesTo } from "../../components/press-focus";
import { pageHairBorder } from "../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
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
import type { RefusedReads } from "../inbox/list-row";
import { redactedApprovalQuestion } from "../inbox/readable-approval";
import { decisionTextSource } from "../issue/decision-entries";
import { useDecisionHeadingWords } from "../issue/decision-heading";
import {
  type FocusedNode,
  isBlurringKeptSlot,
  useFocusedNode,
  useSetFocusedNode,
} from "../issue-page/focused-node";
import { DETAILS_ATTRIBUTE } from "../issue-page/margin-slot";
import { authorText, pageChrome } from "../issue-page/page-structure";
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

function focusedAsk(ask: IssueAskRow, issueKey: string, refused: RefusedReads): FocusedNode {
  const redacted = redactedApprovalQuestion(ask, refused);
  return {
    author: ask.author,
    id: ask.id,
    item: { id: ask.id, kind: "ask" },
    reference: buildDispatchReference({ id: ask.id, key: issueKey, kind: "ask" }),
    ...(redacted === undefined
      ? {
          source: textSourceOf("ask", ask.id, issueKey, ask.question_document),
          ...(ask.question_tree === undefined ? {} : { tree: ask.question_tree }),
        }
      : {}),
    state: NODE_STATE_WORDS.ask.open,
    text: redacted ?? ask.question,
    type: "ask",
  };
}

function AskItem({
  ask,
  issueKey,
  page,
  setFocusedNode,
}: {
  ask: IssueAskRow;
  issueKey: string;
  page: DashboardPage;
  setFocusedNode: (node: FocusedNode | undefined) => void;
}): ReactNode {
  const refused = useRefusedReads();
  const body = <DashboardAskBody ask={ask} palette={PALETTES[page]} />;
  if (page === "today") return body;
  const focus = () => setFocusedNode(focusedAsk(ask, issueKey, refused));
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
  page,
}: {
  document: Extract<WaitingItem, { kind: "stale" }>["document"];
  issue: IssueDetails;
  page: DashboardPage;
}): ReactNode {
  const { queryKey } = issueQuery(issue.key, page === "new");
  return (
    <div className="flex flex-wrap items-center gap-2">
      <span className={`text-sm font-medium ${pageInkText}`} {...pageChrome}>
        {document.id === issue.primary_artifact_id ? PRESET_NAMES.spec : PRESET_NAMES.verification}
      </span>
      {}
      <div className="contents" {...authorText}>
        <ApprovalChip artifact={document} read={queryKey} variant="header" />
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
  setFocusedNode,
  viewer,
}: {
  issue: IssueDetails;
  item: WaitingItem;
  names: DashboardNames;
  page: DashboardPage;
  setFocusedNode: (node: FocusedNode | undefined) => void;
  viewer: string | undefined;
}): ReactNode {
  switch (item.kind) {
    case "question":
    case "approval":
      return (
        <AskItem ask={item.ask} issueKey={issue.key} page={page} setFocusedNode={setFocusedNode} />
      );
    case "stale":
      return <StaleItem document={item.document} issue={issue} page={page} />;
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
  const listId = useId();
  const focused = useFocusedNode();
  const setFocusedNode = useSetFocusedNode();
  const publishedAsk = useRef<FocusedNode | undefined>(undefined);
  const refused = useRefusedReads();
  const setFocusedAsk = (node: FocusedNode | undefined) => {
    publishedAsk.current = node;
    setFocusedNode(node);
  };
  useLayoutEffect(() => {
    if (issue === undefined || focused === undefined || focused !== publishedAsk.current) return;
    if (refused([issueOpenAsksQuery(issue.key).queryKey, askThreadQuery(focused.id).queryKey])) {
      publishedAsk.current = undefined;
      setFocusedNode(undefined);
      return;
    }
    const approval = items?.find((item) => item.kind === "approval" && item.id === focused.id);
    if (approval?.kind !== "approval") return;
    const next = focusedAsk(approval.ask, issue.key, refused);
    if (next.text === focused.text && next.tree === focused.tree) return;
    publishedAsk.current = next;
    setFocusedNode(next);
  }, [focused, issue, items, refused, setFocusedNode]);
  const shown = items?.slice(0, drawn) ?? [];
  const left = (items?.length ?? 0) - shown.length;
  return (
    <section aria-label={DASHBOARD_WORDS.parts.waiting} className="space-y-3">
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
        <ol className="space-y-3" id={listId}>
          {shown.map((item) => (
            <li
              className={`rounded-xl border p-3 ${pageHairBorder}`}
              data-testid={`dashboard-item-${item.kind}-${item.id}`}
              key={`${item.kind}-${item.id}`}
            >
              <ItemBody
                issue={issue}
                item={item}
                names={names}
                page={page}
                setFocusedNode={setFocusedAsk}
                viewer={viewer}
              />
            </li>
          ))}
        </ol>
      )}
      {left > 0 ? (
        <button
          className={`rounded-lg border px-3 py-1 text-sm font-medium ${pageLineBorder} ${pageMutedText}`}
          onClick={onMore}
          type="button"
          {...focusGoesTo(`#${CSS.escape(listId)} > :nth-child(${shown.length + 1})`)}
          {...pageChrome}
        >
          {DASHBOARD_WORDS.next_five}
          <span className={pageQuietText}>
            {" · "}
            <span {...authorText}>{left}</span>
            {` ${DASHBOARD_WORDS.left}`}
          </span>
        </button>
      ) : null}
    </section>
  );
}
