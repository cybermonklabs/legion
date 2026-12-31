import { type FocusEvent, type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";

import { primarySpec } from "../../api/issue-cache";
import type { DecisionEntry, DisplayTree, IssueAskRow, IssueDetails } from "../../api/types";
import { pressLive, pressOfWrite, type WritePress } from "../../components/focus-place";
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
import { buildDispatchReference } from "../refs/routes";
import { type TextSource, textSourceOf } from "../refs/text-references";
import { DashboardAskBody } from "./DashboardAskBody";
import { DashboardReplyFocus } from "./reply-focus";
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

interface EditedReply {
  readonly item: Extract<WaitingItem, { kind: "thread" }>;
  readonly issue: string;
  readonly viewer: string;
}

function itemKey(item: WaitingItem): string {
  return `${item.kind}-${item.id}`;
}

export function WaitingList({
  active = true,
  drawn,
  issue,
  items,
  names,
  onMore,
  page,
  viewer,
}: {
  active?: boolean;
  drawn: number;
  issue: IssueDetails | undefined;
  items: readonly WaitingItem[] | undefined;
  names: DashboardNames;
  onMore: () => void;
  page: DashboardPage;
  viewer: string | undefined;
}): ReactNode {
  const [editing, setEditing] = useState<EditedReply>();
  const committed = useRef<readonly WaitingItem[]>([]);
  const focusedRow = useRef<HTMLLIElement>(null);
  const sentFrom = useRef<{ control: Element; press: WritePress } | null>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const canKeepReply =
    editing !== undefined &&
    active &&
    items !== undefined &&
    editing.issue === issue?.key &&
    editing.viewer === viewer &&
    !items.some((item) => item.id === editing.item.id && item.kind !== "thread");
  const held = canKeepReply ? editing : undefined;
  if (editing !== undefined && held === undefined) setEditing(undefined);
  const shown = items?.slice(0, drawn) ?? [];
  const left = (items?.length ?? 0) - shown.length;
  const heldKey = held === undefined ? undefined : itemKey(held.item);
  const ordinaryIndex = shown.findIndex((item) => itemKey(item) === heldKey);
  if (held !== undefined && heldKey !== undefined) {
    const matches = (item: WaitingItem) => itemKey(item) === heldKey;
    const previousIndex = committed.current.findIndex(matches);
    const later = new Set(committed.current.slice(previousIndex + 1).map(itemKey));
    const live = items?.find(matches);
    const reply = live ?? committed.current[previousIndex] ?? held.item;
    if (ordinaryIndex !== -1) shown.splice(ordinaryIndex, 1);
    else if (live !== undefined) shown.pop();
    const firstLater = shown.findIndex((item) => later.has(itemKey(item)));
    const limit = firstLater === -1 ? shown.length : firstLater;
    shown.splice(ordinaryIndex === -1 ? limit : Math.min(ordinaryIndex, limit), 0, reply);
  }
  useLayoutEffect(() => {
    committed.current = shown;
  });
  useLayoutEffect(() => {
    const row = focusedRow.current;
    if (held === undefined || row === null) return;
    const owner = row.ownerDocument;
    const leaveRow = (event: Event) => {
      if (event.target instanceof Node && !row.contains(event.target)) {
        setEditing((current) => (current === held ? undefined : current));
      }
    };
    owner.addEventListener("focusin", leaveRow, true);
    owner.addEventListener("pointerdown", leaveRow, true);
    return () => {
      owner.removeEventListener("focusin", leaveRow, true);
      owner.removeEventListener("pointerdown", leaveRow, true);
    };
  }, [held]);
  const focusWaiting = () => heading.current?.focus({ preventScroll: true });
  const releaseReply = (item: WaitingItem) => {
    setEditing((current) =>
      current?.item.id === item.id && current.issue === issue?.key && current.viewer === viewer
        ? undefined
        : current
    );
  };
  const finishReply = (item: WaitingItem) => {
    const row = focusedRow.current;
    if (heldKey !== itemKey(item) || row === null) return;
    const { activeElement, body } = row.ownerDocument;
    if (activeElement === body || (ordinaryIndex === -1 && row.contains(activeElement))) {
      focusWaiting();
    } else if (activeElement !== null && row.contains(activeElement)) {
      sentFrom.current = { control: activeElement, press: pressOfWrite() };
    }
    releaseReply(item);
  };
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
        <h2
          className={`text-base font-semibold ${pageInkText}`}
          onKeyDown={(event) => {
            if (event.key.length === 1 && !event.ctrlKey && !event.metaKey && !event.altKey) {
              event.preventDefault();
              event.stopPropagation();
            }
          }}
          ref={heading}
          tabIndex={-1}
          {...pageChrome}
        >
          {DASHBOARD_WORDS.parts.waiting}
        </h2>
      </div>
      {items === undefined || issue === undefined ? null : shown.length === 0 ? (
        <p className={`text-sm ${pageMutedText}`} {...pageChrome}>
          {EMPTY_STATE_LINES.dashboard}
        </p>
      ) : (
        <ol className="space-y-3">
          {shown.map((item) => (
            <li
              className={`rounded-xl border p-3 ${pageHairBorder}`}
              data-testid={`dashboard-item-${itemKey(item)}`}
              key={itemKey(item)}
              ref={itemKey(item) === heldKey ? focusedRow : undefined}
            >
              <DashboardReplyFocus.Provider
                value={
                  item.kind !== "thread" || viewer === undefined || !active
                    ? null
                    : {
                        enter: () => {
                          sentFrom.current = null;
                          setEditing((current) =>
                            current?.item.id === item.id
                              ? current
                              : {
                                  issue: issue.key,
                                  item,
                                  viewer,
                                }
                          );
                        },
                        finish: () => finishReply(item),
                        leave: (control) => {
                          const sent = sentFrom.current;
                          const sentHere = sent?.control === control && pressLive(sent.press);
                          if (control !== null && !sentHere) focusWaiting();
                          releaseReply(item);
                        },
                      }
                }
              >
                <ItemBody issue={issue} item={item} names={names} page={page} viewer={viewer} />
              </DashboardReplyFocus.Provider>
            </li>
          ))}
        </ol>
      )}
      {left > 0 ? (
        <button
          className={`rounded-lg border px-3 py-1 text-sm font-medium ${pageLineBorder} ${pageMutedText}`}
          onClick={onMore}
          type="button"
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
