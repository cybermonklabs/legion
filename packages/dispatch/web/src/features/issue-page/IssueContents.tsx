import {
  Button,
  SPACE_SCALE,
  TEXT_STYLES,
  TreeItem,
  TreeRoot,
  treeNavigationAction,
} from "@legion/design";
import { focusVisibleRing } from "@legion/design/theme/shell-classes";
import { useQuery } from "@tanstack/react-query";
import { type KeyboardEvent, type ReactNode, useEffect, useMemo, useRef, useState } from "react";
import { whoAmIQuery } from "../../api/queries";
import { EVENT_FRESH } from "../refs/reference-target";
import { isContentsEntry } from "./contents-entries";
import { drawnLine, firstLineOf } from "./first-line";
import { useFocusedNode, useLastFocusedNodeId } from "./focused-node";
import { MenuMark } from "./IssuePresets";
import { isCheck, isStatement, lineWordsRaw, type TreeNode } from "./issue-tree";
import { NodeGlyph } from "./NodeGlyph";
import { type LineNames, oneLineCut, referenceStandIns, useOneLineBox } from "./one-line";
import { useOutlineRequest } from "./outline-request";
import { authorText, PROPERTY_LABELS, pageChrome } from "./page-structure";
import {
  CONTENTS_MARK_WORDS,
  CONTROL_LABELS,
  type ContentsMark,
  GLYPH_TOKENS,
  NODE_TYPE_NAMES,
  sentenceCase,
} from "./page-words";
import { pathTo } from "./tree-fold";

/** One entry of the list: a question, or a thread the reader began, with the entries under it,
 *  and what its own branch holds that its marks count (`CONTENTS_MARK_WORDS`). */
export interface ContentsEntry {
  readonly children: readonly ContentsEntry[];
  readonly marks: Readonly<Record<ContentsMark, number>>;
  readonly node: TreeNode;
}

/**
 * The entries of the list, read off the tree the outline draws by `isContentsEntry`: asks,
 * comment threads the reader began, and message threads the reader began with a non-message
 * node placed in them. Each sits under the nearest entry above it, in the tree's order. The
 * issue itself is no entry: the header is the issue, as the outline draws no row of it. A
 * transcluded copy and the branch under it are neither listed nor counted again: the list
 * reads those nodes at their own place.
 *
 * Each entry's marks count its own branch: every node under it that sits under no entry nearer
 * to it, so a node counts once, on the entry whose branch it is read in (the prototype's
 * `branchCounts`): its statements, its decisions waiting for the reader's review, its child
 * issues, and its statements a check under them failed. A statement and a check are what the
 * filter row counts as one (`isStatement`, `isCheck`): a `requirement` or `check` block of any
 * other document is counted as neither. What sits under the issue and under no entry is counted
 * on none, since the issue has no entry; the filter row's signals count it. `producing` is the
 * messages that produced a node in the whole tree (`producingMessages`), which `root` may be a
 * words filter's cut of.
 */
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

/** Each mark's shape and colour, in the order an entry draws them (the prototype's `.cnts`). */
const MARKS: readonly {
  readonly glyph: string;
  readonly mark: ContentsMark;
  readonly tone: string;
}[] = [
  { glyph: GLYPH_TOKENS.types.requirement, mark: "statements", tone: "text-text-muted" },
  { glyph: GLYPH_TOKENS.types.decision, mark: "for_review", tone: "text-attention" },
  { glyph: GLYPH_TOKENS.types.child_issue, mark: "children", tone: "text-text-muted" },
  { glyph: GLYPH_TOKENS.states.check.failed, mark: "failing", tone: "text-danger" },
];

/** The same sheet dimensions drive the row's layout and its measured line cut. */
const ROW = {
  dot: SPACE_SCALE[2],
  gap: SPACE_SCALE[2],
  guide: SPACE_SCALE[1] + SPACE_SCALE[3] / 2,
  indent: SPACE_SCALE[4],
  inset: SPACE_SCALE[1],
  margins: SPACE_SCALE[2],
  markGap: SPACE_SCALE[1],
  markGlyph: SPACE_SCALE[3],
  markInner: SPACE_SCALE[1],
  paddingRight: SPACE_SCALE[1],
  twisty: SPACE_SCALE[3],
  waiting: SPACE_SCALE[2],
};

const ROW_TEXT_REM = TEXT_STYLES["type-body"].fontSize / SPACE_SCALE[4];
const MARK_TEXT_REM = TEXT_STYLES["type-meta"].fontSize / SPACE_SCALE[4];

/**
 * The Contents list (R14, the prototype's `#left`): its heading with the Focus branch toggle,
 * and one row per entry, each its node's first line by R1's rule, cut from its first block's
 * words with each bare address as written (`lineWordsRaw`) at a word to the row's width, with
 * each reference in it named once the line is cut (`referenceStandIns`), by the names the page
 * published, as plain text writes a reference: an issue by its key alone, where the node's row in
 * the outline draws its status mark before the key, and a reference the page has no name for as its
 * author wrote it; a node with no words is named by its kind's word. `slots/contents.tsx` draws it
 * under the issue's three sentences, in the Contents pane from 1024 px up and in its Outline sheet
 * below that (`contents-frame.tsx`). It is one tab stop, as the outline is: the arrow keys move
 * inside it, the right and left arrows unfold and fold an entry, and Enter or a press goes to that
 * node in the outline. The entry the reader is in - the one holding the node the focus is on, or
 * last was on, else the entry the list last took the outline to - is marked by a rule and a ground
 * of its own, and is the branch Focus branch draws.
 */
export function ContentsList({
  focusBranch,
  lineNames,
  onFocusBranch,
  onGo,
  producing,
  root,
}: {
  /** Whether the outline draws one branch at a time, the current one. */
  focusBranch: boolean;
  /** What a reference an entry's words cite is named by (`useIssueNames`). */
  lineNames: LineNames;
  /** Turns Focus branch on or off, around the entry the reader is in. */
  onFocusBranch: (current: string | undefined) => void;
  /** Goes to the node in the outline. */
  onGo: (id: string) => void;
  /** The messages that produced a node in the whole tree (`producingMessages`). */
  producing: ReadonlySet<string>;
  /** The tree the outline draws. */
  root: TreeNode;
}): ReactNode {
  // The reader, read as the tree reads it (`useIssueTree`, `EVENT_FRESH`): staleness is per
  // observer, so under the app's 30 s `staleTime` the list drawn later would ask for it again.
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
  // The entry the reader is in: the nearest entry at or above the node the focus is on. The
  // focus leaving the outline - for this list, say - leaves the entry the reader was last in:
  // the last this list saw the focus in, else the nearest entry at or above the node the page
  // last saw the focus on (`useLastFocusedNodeId`). A list drawn again has seen no focus of its
  // own: the Outline sheet draws a new one each time it opens, after the focus left the outline
  // for the Outline control, and the reader may have moved on from the entry the sheet last took
  // the outline to. Where neither is an entry, the reader is in the entry the list last took the
  // outline to, which the page keeps across the sheet's openings (`useOutlineRequest`). Each of
  // the three holds only while it is an entry the list draws, so Focus branch draws no branch the
  // words filter left out, or one that is gone.
  const focused = useFocusedNode()?.id;
  const lastFocused = useLastFocusedNodeId();
  const requested = useOutlineRequest()?.id;
  const [lastIn, setLastIn] = useState<string | undefined>(undefined);
  const lastFocusedEntry = useMemo(
    () => nearestAtOrAbove(root, lastFocused, (id) => entryIds.has(id)),
    [entryIds, lastFocused, root]
  );
  // The provider sets the last focused node with the focused one, so while the focus is on a
  // node, that node's entry is the last focused one's.
  const inEntry = focused === undefined ? undefined : lastFocusedEntry;
  useEffect(() => {
    if (inEntry !== undefined) setLastIn(inEntry);
  }, [inEntry]);
  const current =
    inEntry ??
    [lastIn, lastFocusedEntry, requested].find((id) => id !== undefined && entryIds.has(id));

  const [folded, setFolded] = useState<ReadonlySet<string>>(() => new Set());
  const rows = useMemo(() => {
    const found: { depth: number; entry: ContentsEntry; level: number; expanded?: boolean }[] = [];
    const walk = (list: readonly ContentsEntry[], depth: number) => {
      for (const entry of list) {
        found.push({
          depth,
          entry,
          level: depth + 1,
          expanded: entry.children.length === 0 ? undefined : !folded.has(entry.node.id),
        });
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
  // What each row draws of its entry - its words, their cut and its marks - read again only
  // when what they are read from changes: the list is drawn again on every move of the focus in
  // the outline (`useFocusedNode`), and a cut measures its words on a canvas.
  const drawn = useMemo(
    () =>
      rows.map(({ depth, entry }) => {
        const { node } = entry;
        const isCurrent = node.id === current;
        // The line is cut with each reference it cites unnamed and measured with each named, so
        // no cut falls inside a word of a name (`referenceStandIns`).
        const references = referenceStandIns(lineNames);
        const held = references.standIn(lineWordsRaw(node));
        const unnamed = held.trim() === "";
        const words = unnamed ? NODE_TYPE_NAMES[node.type] : held;
        const indent = ROW.inset + depth * ROW.indent;
        const marks = MARKS.filter(({ mark }) => entry.marks[mark] > 0);
        // What stands after the words: the waiting dot, then each mark, its shape, its count
        // and the gaps between them, which the words' own line is cut to leave room for.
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
        // Every other part of the row counts before the line and none after it: where they
        // leave the line no word, it stands under all of them on a line of its own (R3), as
        // wide as the row inside its indent, and `oneLineCut` fits a line under the parts before
        // it to `room` less the parts after it.
        const cut =
          box === undefined
            ? undefined
            : oneLineCut({
                after: 0,
                before: ROW.twisty + ROW.gap + ROW.dot + ROW.gap + after,
                room: box.width - ROW.margins - ROW.paddingRight - indent,
                text: words,
                widthOf: (text) =>
                  box.widthOf(references.named(text), ROW_TEXT_REM, isCurrent ? 500 : undefined),
              });
        // Until the list's box is read, the entry draws its first line by R1's rule uncut by
        // width, never its whole words (`useOneLineBox`).
        const line = cut ?? { ...firstLineOf(words), under: false, wraps: false };
        const drawnWords = references.named(drawnLine(line));
        return { drawnWords, indent, isCurrent, line, marks, unnamed };
      }),
    [box, current, lineNames, rows]
  );
  // The list's one tab stop, always on a drawn row, so Tab never skips the list: the row the
  // reader last moved to, else the nearest drawn entry at or above the entry they are in - a
  // fold above that entry hides it - else the first.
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
    const action = treeNavigationAction(event.key, rows, at);
    if (
      action === undefined &&
      event.key !== "ArrowLeft" &&
      event.key !== "ArrowRight" &&
      event.key !== "Enter"
    )
      return;
    event.preventDefault();
    event.stopPropagation();
    if (event.key === "Enter") onGo(id);
    else if (action?.kind === "focus") moveTo(ids[action.index]);
    else if (action?.kind === "expand") fold(rows[action.index].entry.node.id, !action.expanded);
  };

  return (
    <>
      <div className="flex shrink-0 items-center justify-between gap-2 px-3 pt-3 pb-1">
        <h2 className="type-meta text-text-muted" {...pageChrome}>
          {CONTROL_LABELS.contents}
        </h2>
        <Button
          aria-pressed={focusBranch}
          className="shrink-0 rounded-full type-meta font-normal aria-pressed:border-accent aria-pressed:text-accent"
          onClick={() => onFocusBranch(current)}
          type="button"
          {...pageChrome}
        >
          {CONTROL_LABELS.focus_branch}
        </Button>
      </div>
      <TreeRoot
        aria-label={CONTROL_LABELS.contents}
        className="min-h-0 flex-1 overflow-x-hidden overflow-y-auto pb-2"
        ref={list}
      >
        {rows.map(({ depth, entry }, at) => {
          const { node } = entry;
          const holds = entry.children.length > 0;
          const { drawnWords, indent, isCurrent, line, marks, unnamed } = drawn[at];
          // A line that has less room beside the row's other parts than its first word stands
          // under all of them, on a line of its own at the entry's indent, and the row grows to
          // hold it (R3).
          const under = line.under || line.wraps;
          return (
            <TreeItem
              aria-expanded={holds ? !folded.has(node.id) : undefined}
              aria-level={depth + 1}
              aria-selected={isCurrent}
              className={`relative mx-1 flex ${
                under ? "min-h-8 flex-wrap gap-x-2" : "h-8 gap-2"
              } cursor-pointer items-center rounded-control pr-1 type-body whitespace-nowrap text-text select-none ${focusVisibleRing} ${
                isCurrent
                  ? "bg-surface-hover font-medium shadow-[inset_2px_0_0_var(--color-accent)]"
                  : ""
              }`}
              data-contents-entry={node.id}
              key={node.id}
              onClick={() => {
                setStop(node.id);
                onGo(node.id);
              }}
              onKeyDown={(event) => onKeyDown(event, at)}
              style={{ paddingLeft: `${indent}px` }}
              tabIndex={node.id === tabStop ? 0 : -1}
            >
              {Array.from({ length: depth }, (_, level) => (
                <i
                  aria-hidden="true"
                  className="absolute inset-y-0 w-px bg-border"
                  // biome-ignore lint/suspicious/noArrayIndexKey: a guide is its level and nothing else.
                  key={level}
                  style={{ left: `${ROW.guide + level * ROW.indent}px` }}
                />
              ))}
              {holds ? (
                <Button
                  aria-label={folded.has(node.id) ? CONTROL_LABELS.unfold : CONTROL_LABELS.fold}
                  className="h-8 min-h-0! w-3 shrink-0 border-0 p-0! text-center type-meta text-text-muted"
                  onClick={(event) => {
                    event.stopPropagation();
                    fold(node.id, !folded.has(node.id));
                  }}
                  tabIndex={-1}
                  type="button"
                  variant="ghost"
                >
                  {/* The view row's mark, turned a quarter to point right while the entry is
                      folded. It is a shape and not text, as `StatusGlyph`'s are, because the
                      page's typeface lacks ▸ and ▾: as text, they are drawn in a face of the
                      reader's own machine, at that face's width. The control's own `aria-label`
                      names the act, so the shape is hidden from assistive technology. */}
                  <span
                    aria-hidden="true"
                    className={`inline-flex shrink-0 align-middle ${
                      folded.has(node.id) ? "-rotate-90" : ""
                    }`}
                  >
                    <MenuMark />
                  </span>
                </Button>
              ) : (
                <span aria-hidden="true" className="h-8 w-3 shrink-0" />
              )}
              <span
                aria-hidden="true"
                className="inline-block size-2 shrink-0 rounded-full bg-text-muted"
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
                  <i aria-hidden="true" className="size-2 rounded-full bg-attention" />
                  <span className="sr-only" {...pageChrome}>
                    {PROPERTY_LABELS.waiting_on_you}
                  </span>
                </span>
              ) : null}
              {marks.length === 0 ? null : (
                <span className="flex shrink-0 gap-1">
                  {marks.map(({ glyph, mark, tone }) => (
                    <span
                      className={`inline-flex items-center gap-1 type-meta font-semibold ${tone}`}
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
            </TreeItem>
          );
        })}
      </TreeRoot>
    </>
  );
}

/** The nearest node at or above node `id` in `root` that `counts`: the last of them on the path
 *  from the root down to it, which is the one rule both the entry the reader is in and the
 *  tab stop's fallback are read by. Undefined where `id` is, or where no node on that path
 *  counts. */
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
