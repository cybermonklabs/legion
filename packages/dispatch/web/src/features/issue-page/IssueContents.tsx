import { useQuery } from "@tanstack/react-query";
import { type KeyboardEvent, type ReactNode, useEffect, useMemo, useRef, useState } from "react";

import { whoAmIQuery } from "../../api/queries";
import {
  pageFailedText,
  pageGuideBg,
  pageHairBg,
  pageHairBorder,
  pageInkBg,
  pageInkBorder,
  pageKindTag,
  pageMarkBg,
  pagePaperBg,
  pagePersonBg,
  pageQuestionBg,
  pageWaitingBg,
} from "../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { EVENT_FRESH } from "../refs/reference-target";
import { isContentsEntry } from "./contents-entries";
import { drawnLine, firstLineOf } from "./first-line";
import { useFocusedNode, useLastFocusedNodeId } from "./focused-node";
import { MenuMark } from "./IssuePresets";
import { isCheck, isStatement, lineWordsRaw, type TreeNode } from "./issue-tree";
import { NodeGlyph } from "./NodeGlyph";
import { type LineNames, oneLineCut, referenceStandIns, useOneLineBox } from "./one-line";
import { useOutlineRequest } from "./outline-request";
import { authorText, pageChrome } from "./page-structure";
import {
  CONTENTS_MARK_WORDS,
  CONTROL_LABELS,
  type ContentsMark,
  GLYPH_TOKENS,
  NODE_TYPE_NAMES,
  sentenceCase,
} from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import { pathTo } from "./tree-fold";
import { CAP } from "./verification-filter/VerificationFilterBody";

export interface ContentsEntry {
  readonly children: readonly ContentsEntry[];
  readonly marks: Readonly<Record<ContentsMark, number>>;
  readonly node: TreeNode;
}

export function contentsOf(
  root: TreeNode,
  viewer: string | undefined,
  producing: ReadonlySet<string>
): ContentsEntry[] {
  const tally = (): Record<ContentsMark, number> => ({
    children: 0,
    failing: 0,
    for_review: 0,
    statements: 0,
  });
  const count = (node: TreeNode, marks: Record<ContentsMark, number>): void => {
    if (isStatement(node)) {
      marks.statements += 1;
      if (node.children.some((child) => isCheck(child) && child.state === "failed")) {
        marks.failing += 1;
      }
    }
    if (node.type === "decision" && node.waiting) marks.for_review += 1;
    if (node.type === "child_issue") marks.children += 1;
  };
  const walk = (
    node: TreeNode,
    into: ContentsEntry[],
    marks: Record<ContentsMark, number>
  ): void => {
    for (const child of node.children) {
      if (child.transcluded) continue;
      if (isContentsEntry(node, child, viewer, producing)) {
        const children: ContentsEntry[] = [];
        const own = tally();
        walk(child, children, own);
        into.push({ children, marks: own, node: child });
      } else {
        count(child, marks);
        walk(child, into, marks);
      }
    }
  };
  const entries: ContentsEntry[] = [];
  walk(root, entries, tally());
  return entries;
}

const MARKS: readonly {
  readonly glyph: string;
  readonly mark: ContentsMark;
  readonly tone: string;
}[] = [
  { glyph: GLYPH_TOKENS.types.requirement, mark: "statements", tone: pageKindTag.statement },
  { glyph: GLYPH_TOKENS.types.decision, mark: "for_review", tone: pageKindTag.decision },
  { glyph: GLYPH_TOKENS.types.child_issue, mark: "children", tone: pageKindTag.child },
  { glyph: GLYPH_TOKENS.states.check.failed, mark: "failing", tone: pageFailedText },
];

const ROW = {
  dot: 7,
  gap: 7,
  indent: 16,
  inset: 6,
  margins: 12,
  markGap: 6,
  markGlyph: 12,
  markInner: 2,
  paddingRight: 6,
  twisty: 12,
  waiting: 8,
};

const ROW_TEXT_REM = 0.875;
const MARK_TEXT_REM = 0.75;

export function ContentsList({
  focusBranch,
  lineNames,
  onFocusBranch,
  onGo,
  producing,
  root,
}: {
  focusBranch: boolean;
  lineNames: LineNames;
  onFocusBranch: (current: string | undefined) => void;
  onGo: (id: string) => void;
  producing: ReadonlySet<string>;
  root: TreeNode;
}): ReactNode {
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const entries = useMemo(() => contentsOf(root, viewer, producing), [producing, root, viewer]);
  const entryIds = useMemo(() => {
    const ids = new Set<string>();
    const walk = (list: readonly ContentsEntry[]) => {
      for (const entry of list) {
        ids.add(entry.node.id);
        walk(entry.children);
      }
    };
    walk(entries);
    return ids;
  }, [entries]);
  const focused = useFocusedNode()?.id;
  const lastFocused = useLastFocusedNodeId();
  const requested = useOutlineRequest()?.id;
  const [lastIn, setLastIn] = useState<string | undefined>(undefined);
  const lastFocusedEntry = useMemo(
    () => nearestAtOrAbove(root, lastFocused, (id) => entryIds.has(id)),
    [entryIds, lastFocused, root]
  );
  const inEntry = focused === undefined ? undefined : lastFocusedEntry;
  useEffect(() => {
    if (inEntry !== undefined) setLastIn(inEntry);
  }, [inEntry]);
  const current =
    inEntry ??
    [lastIn, lastFocusedEntry, requested].find((id) => id !== undefined && entryIds.has(id));

  const [folded, setFolded] = useState<ReadonlySet<string>>(() => new Set());
  const rows = useMemo(() => {
    const found: { depth: number; entry: ContentsEntry }[] = [];
    const walk = (list: readonly ContentsEntry[], depth: number) => {
      for (const entry of list) {
        found.push({ depth, entry });
        if (!folded.has(entry.node.id)) walk(entry.children, depth + 1);
      }
    };
    walk(entries, 0);
    return found;
  }, [entries, folded]);
  const fold = (id: string, shut: boolean) =>
    setFolded((held) => {
      const next = new Set(held);
      if (shut) next.add(id);
      else next.delete(id);
      return next;
    });

  const list = useRef<HTMLDivElement | null>(null);
  const box = useOneLineBox(list);
  const drawn = useMemo(
    () =>
      rows.map(({ depth, entry }) => {
        const { node } = entry;
        const isCurrent = node.id === current;
        const references = referenceStandIns(lineNames);
        const held = references.standIn(lineWordsRaw(node));
        const unnamed = held.trim() === "";
        const words = unnamed ? NODE_TYPE_NAMES[node.type] : held;
        const indent = ROW.inset + depth * ROW.indent;
        const marks = MARKS.filter(({ mark }) => entry.marks[mark] > 0);
        const after =
          box === undefined
            ? 0
            : (node.waiting ? ROW.gap + ROW.waiting : 0) +
              marks.reduce(
                (total, { mark }) =>
                  total +
                  (total === 0 ? ROW.gap : ROW.markGap) +
                  ROW.markGlyph +
                  ROW.markInner +
                  box.widthOf(String(entry.marks[mark]), MARK_TEXT_REM, 600),
                0
              );
        const cut =
          box === undefined
            ? undefined
            : oneLineCut({
                after: 0,
                before: ROW.twisty + ROW.gap + ROW.dot + ROW.gap + after,
                room: box.width - ROW.margins - ROW.paddingRight - indent,
                text: words,
                widthOf: (text) =>
                  box.widthOf(references.named(text), ROW_TEXT_REM, isCurrent ? 600 : undefined),
              });
        const line = cut ?? { ...firstLineOf(words), under: false, wraps: false };
        const drawnWords = references.named(drawnLine(line));
        return { drawnWords, indent, isCurrent, line, marks, unnamed };
      }),
    [box, current, lineNames, rows]
  );
  const [stop, setStop] = useState<string | undefined>(undefined);
  const ids = rows.map((row) => row.entry.node.id);
  const drawnAtOrAbove = nearestAtOrAbove(root, current, (id) => ids.includes(id));
  const tabStop = stop !== undefined && ids.includes(stop) ? stop : (drawnAtOrAbove ?? ids[0]);
  const moveTo = (id: string | undefined) => {
    if (id === undefined) return;
    setStop(id);
    list.current?.querySelector<HTMLElement>(`[data-contents-entry="${CSS.escape(id)}"]`)?.focus();
  };
  const onKeyDown = (event: KeyboardEvent<HTMLElement>, at: number) => {
    const row = rows[at];
    if (row === undefined) return;
    const id = row.entry.node.id;
    const holds = row.entry.children.length > 0;
    const keys: Record<string, () => void> = {
      ArrowDown: () => moveTo(ids[at + 1]),
      ArrowLeft: () => {
        if (holds && !folded.has(id)) fold(id, true);
        else
          moveTo(
            rows
              .slice(0, at)
              .filter((above) => above.depth < row.depth)
              .at(-1)?.entry.node.id
          );
      },
      ArrowRight: () => {
        if (holds && folded.has(id)) fold(id, false);
        else if (holds) moveTo(ids[at + 1]);
      },
      ArrowUp: () => moveTo(ids[at - 1]),
      End: () => moveTo(ids.at(-1)),
      Enter: () => onGo(id),
      Home: () => moveTo(ids[0]),
    };
    const run = keys[event.key];
    if (run === undefined) return;
    event.preventDefault();
    event.stopPropagation();
    run();
  };

  return (
    <>
      <div className="flex shrink-0 items-center justify-between gap-2 pt-2.5 pr-2.5 pb-0.5 pl-3.5">
        <h2 className={CAP} {...pageChrome}>
          {CONTROL_LABELS.contents}
        </h2>
        <button
          aria-pressed={focusBranch}
          className={`inline-flex items-center gap-[7px] rounded-full border py-px pr-2.5 pl-1 text-xs leading-5 font-medium whitespace-nowrap ${pagePaperBg} ${
            focusBranch ? `${pageInkBorder} ${pageInkText}` : `${pageHairBorder} ${pageMutedText}`
          } ${focusVisibleRing}`}
          onClick={() => onFocusBranch(current)}
          type="button"
          {...pageChrome}
        >
          <span
            aria-hidden="true"
            className={`relative h-4 w-[26px] shrink-0 rounded-lg ${focusBranch ? pageInkBg : pageHairBg}`}
          >
            <span
              className={`absolute top-0.5 size-3 rounded-full ${pagePaperBg} ${
                focusBranch ? "left-3" : "left-0.5"
              }`}
            />
          </span>
          {CONTROL_LABELS.focus_branch}
        </button>
      </div>
      <div
        aria-label={CONTROL_LABELS.contents}
        className="min-h-0 flex-1 overflow-x-hidden overflow-y-auto pb-2"
        ref={list}
        role="tree"
      >
        {rows.map(({ depth, entry }, at) => {
          const { node } = entry;
          const holds = entry.children.length > 0;
          const { drawnWords, indent, isCurrent, line, marks, unnamed } = drawn[at];
          const under = line.under || line.wraps;
          return (
            <div
              aria-expanded={holds ? !folded.has(node.id) : undefined}
              aria-level={depth + 1}
              aria-selected={isCurrent}
              className={`relative mx-1.5 flex ${
                under ? "min-h-8 flex-wrap gap-x-[7px]" : "h-8 gap-[7px]"
              } cursor-pointer items-center rounded-md pr-1.5 text-sm leading-8 whitespace-nowrap select-none ${focusVisibleRing} ${
                isCurrent
                  ? `font-semibold shadow-[inset_2px_0_0_var(--color-page-ink)] ${pageMarkBg} ${pageInkText}`
                  : pageInkText
              }`}
              data-contents-entry={node.id}
              key={node.id}
              onClick={() => {
                setStop(node.id);
                onGo(node.id);
              }}
              onKeyDown={(event) => onKeyDown(event, at)}
              role="treeitem"
              style={{ paddingLeft: `${indent}px` }}
              tabIndex={node.id === tabStop ? 0 : -1}
            >
              {Array.from({ length: depth }, (_, level) => (
                <i
                  aria-hidden="true"
                  className={`absolute inset-y-0 w-px ${pageGuideBg}`}
                  // biome-ignore lint/suspicious/noArrayIndexKey: a guide is its level and nothing else.
                  key={level}
                  style={{ left: `${ROW.inset + 2 + level * ROW.indent + 6}px` }}
                />
              ))}
              {holds ? (
                <button
                  aria-label={folded.has(node.id) ? CONTROL_LABELS.unfold : CONTROL_LABELS.fold}
                  className={`h-8 w-3 shrink-0 text-center text-xs ${pageQuietText}`}
                  onClick={(event) => {
                    event.stopPropagation();
                    fold(node.id, !folded.has(node.id));
                  }}
                  tabIndex={-1}
                  type="button"
                >
                  {}
                  <span
                    aria-hidden="true"
                    className={`inline-flex shrink-0 align-middle ${
                      folded.has(node.id) ? "-rotate-90" : ""
                    }`}
                  >
                    <MenuMark />
                  </span>
                </button>
              ) : (
                <span aria-hidden="true" className="h-8 w-3 shrink-0" />
              )}
              <span
                aria-hidden="true"
                className={`inline-block size-[7px] shrink-0 rounded-full ${
                  node.type === "ask" ? pageQuestionBg : pagePersonBg
                }`}
              />
              <span className="sr-only" {...pageChrome}>
                {sentenceCase(NODE_TYPE_NAMES[node.type])}
              </span>
              <span
                className={`min-w-0 ${
                  under ? "order-last basis-full whitespace-normal break-words" : "flex-1"
                }`}
                data-contents-line=""
                {...(unnamed ? pageChrome : authorText)}
              >
                {drawnWords}
              </span>
              {node.waiting ? (
                <span className="inline-flex shrink-0 items-center" data-contents-waiting="">
                  <i aria-hidden="true" className={`size-2 rounded-full ${pageWaitingBg}`} />
                  <span className="sr-only" {...pageChrome}>
                    {PROPERTY_LABELS.waiting_on_you}
                  </span>
                </span>
              ) : null}
              {marks.length === 0 ? null : (
                <span className="flex shrink-0 gap-1.5">
                  {marks.map(({ glyph, mark, tone }) => (
                    <span
                      className={`inline-flex items-center gap-0.5 text-xs leading-8 font-semibold ${tone}`}
                      data-contents-mark={mark}
                      key={mark}
                    >
                      <span aria-hidden="true" className="inline-flex">
                        <NodeGlyph className="size-3 shrink-0" token={glyph} />
                      </span>
                      <span {...authorText}>{entry.marks[mark]}</span>
                      <span className="sr-only" {...pageChrome}>
                        {CONTENTS_MARK_WORDS[mark]}
                      </span>
                    </span>
                  ))}
                </span>
              )}
            </div>
          );
        })}
      </div>
    </>
  );
}

function nearestAtOrAbove(
  root: TreeNode,
  id: string | undefined,
  counts: (id: string) => boolean
): string | undefined {
  if (id === undefined) return undefined;
  return (pathTo(root, id) ?? [])
    .map((node) => node.id)
    .filter(counts)
    .at(-1);
}
