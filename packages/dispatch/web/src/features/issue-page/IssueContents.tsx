import { useQuery } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { whoAmIQuery } from "../../api/queries";
import {
  pageControlHeight,
  pageControlHitArea,
  pageFailedText,
  pageGuideBg,
  pageHairBg,
  pageHairBorder,
  pageInkBg,
  pageInkBorder,
  pageKindTag,
  pageListLine,
  pageMarkBg,
  pagePaneBg,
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
import { scrollportTop } from "../doc/readers-place";
import { isPlainClick } from "../refs/picture-lightbox";
import { EVENT_FRESH } from "../refs/reference-target";
import { isContentsEntry } from "./contents-entries";
import { drawnLine, firstLineOf } from "./first-line";
import { MenuMark } from "./IssuePresets";
import { isCheck, isStatement, lineWordsRaw, type TreeNode } from "./issue-tree";
import { NodeGlyph } from "./NodeGlyph";
import {
  type LineNames,
  MORE_PARTS,
  type OneLineBox,
  oneLineCut,
  referenceStandIns,
  statedLine,
  useOneLineBox,
  widestLead,
} from "./one-line";
import { authorText, PROPERTY_LABELS, pageChrome } from "./page-structure";
import {
  CONTENTS_MARK_WORDS,
  CONTROL_LABELS,
  type ContentsMark,
  GLYPH_TOKENS,
  NODE_TYPE_NAMES,
  sentenceCase,
} from "./page-words";
import { usePaneShown, useSubscribeWhileShown, whileShown } from "./pane-shown";
import { abortOnReaderAct } from "./reader-acts";
import { ROWS_PENDING_ATTRIBUTE } from "./row-chunks";
import { indentOf, pathTo } from "./tree-fold";
import { useRowChunks } from "./useRowChunks";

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
  { glyph: GLYPH_TOKENS.types.requirement, mark: "statements", tone: pageKindTag.statement },
  { glyph: GLYPH_TOKENS.types.decision, mark: "for_review", tone: pageKindTag.decision },
  { glyph: GLYPH_TOKENS.types.child_issue, mark: "children", tone: pageKindTag.child },
  { glyph: GLYPH_TOKENS.states.check.failed, mark: "failing", tone: pageFailedText },
];

/** What a line of the list draws of its entry (`ContentsList`'s `lineOf`): its words as cut to
 *  the line and whole, where it stands (`indent`, in px, and `level`), its marks, whether it is
 *  the current line, and whether its node has no words of its own. */
interface EntryLine {
  readonly drawnWords: string;
  readonly indent: number;
  readonly isCurrent: boolean;
  readonly level: number;
  readonly marks: typeof MARKS;
  readonly unnamed: boolean;
  readonly whole: string;
}

/** The pixels a line of the list spends beside its words (design parts 3.2 and 4), each on the
 *  page's spacing scale: its 4 px side margins, which keep the line, a control, 4 px inside the
 *  scroller's edge, its 4 px right padding, the 4 px it starts at and 16 px a level for six
 *  levels at most; the fold column's 16 with a mouse (`twisty`; by touch 36, `FOLD_COLUMN`) and
 *  the kind's mark's 16, and the 4 px gaps between the line's parts; and after the words the
 *  waiting dot's 8 and each mark's 12 px shape, the 2 px between it and its count, and the 6 px
 *  between marks (the prototype's `.cnts`). So at 280 px an entry of the first level keeps 227 px
 *  of the pane's 279 inside its border for its words with a mouse, the 200 px of about 30
 *  characters that part 3.2 asks for, with room for a scrollbar, and 207 px by touch. */
const ROW = {
  gap: 4,
  indent: 16,
  inset: 4,
  kind: 16,
  margins: 8,
  markGap: 6,
  markGlyph: 12,
  markInner: 2,
  paddingRight: 4,
  twisty: 16,
  waiting: 8,
};

/** The custom property the list sets the width of its fold column in (`FOLD_COLUMN`). */
export const FOLD_COLUMN_PROPERTY = "--contents-fold";

/**
 * The list's fold column, the box an entry draws its fold mark in, as wide in an entry that holds
 * no others, so every entry's kind's mark and words start at one x: 16 px with a mouse, and by
 * touch the 36 px box of a row's fold control (design part 4), round which the control draws its
 * 44 px hit area. The control, the room an entry that holds no others keeps in its place and each
 * guide take the width from the property, and each line's cut reads it with the list's box
 * (`foldColumnOf`), so the words keep the room the column leaves them.
 */
const FOLD_COLUMN = "[--contents-fold:16px] any-pointer-coarse:[--contents-fold:36px]";

/** The width of `list`'s fold column in CSS pixels, as its classes set it (`FOLD_COLUMN`), read
 *  with each reading of the list's box (`box`), against which every entry's cut is summed: by
 *  touch the column is 20 px wider, and the words keep 20 px less. The column's width with a
 *  mouse where the list, its box or the property is not there to read. */
function foldColumnOf(list: HTMLElement | null, box: OneLineBox | undefined): number {
  if (list === null || box === undefined) return ROW.twisty;
  const width = Number.parseFloat(
    window.getComputedStyle(list).getPropertyValue(FOLD_COLUMN_PROPERTY)
  );
  return width > 0 ? width : ROW.twisty;
}

/** The line's words are 14 px: 0.875 rem; a mark's count, and the parts after an index line's
 *  words, are 12 px. */
const ROW_TEXT_REM = 0.875;
const MARK_TEXT_REM = 0.75;

/** The sections of the Contents pane and the Outline sheet, each under a heading line the reader
 *  folds and opens (design part 3.2): In short, the view's index, and Contents. */
export type ContentsSection = "contents" | "index" | "in_short";

/** The sections the reader folded, for the load: a move to another view, the pane giving way and
 *  standing again, and the sheet closing and opening keep each fold, and a reload opens them all
 *  (design part 3.3). One set for the page, as every heading line of a section reads it, In short
 *  above the view's first row included. */
const foldedSections = new Set<ContentsSection>();
const foldListeners = new Set<() => void>();

function subscribeFolds(listener: () => void): () => void {
  foldListeners.add(listener);
  return () => {
    foldListeners.delete(listener);
  };
}

/** Whether `section` stands open, and the press that folds or opens it, for every heading line
 *  of it at once. Inside a Contents pane hidden under a view that draws none it hears no fold,
 *  and reads the folds again as the pane shows (`useSubscribeWhileShown`). */
export function useSectionFold(section: ContentsSection): readonly [boolean, () => void] {
  const folded = useSyncExternalStore(
    useSubscribeWhileShown(subscribeFolds),
    () => foldedSections.has(section),
    () => false
  );
  const toggle = useCallback(() => {
    if (!foldedSections.delete(section)) foldedSections.add(section);
    for (const listener of foldListeners) listener();
  }, [section]);
  return [!folded, toggle];
}

/** The mark the pane's and the sheet's scroller carries (`contents-frame.tsx`), by which the
 *  list finds the box it opens and keeps its current entry in. */
export const CONTENTS_SCROLLER_ATTRIBUTE = "data-contents-scroller";

/** The Outline sheet, by the test id `contents-frame.tsx` draws it with, which the heading line
 *  finds it by (`heading-line.tsx`). The pane's own selector is `reader-place-node.ts`'s
 *  `CONTENTS_PANE`, which the reader's place reads without importing this component. */
export const OUTLINE_SHEET = '[data-testid="issue-outline-sheet"]';

/** The entries of the pane and the sheet: an index entry by its group's id, a Contents entry by
 *  its node's. */
export const CONTENTS_ENTRIES = "[data-index-entry], [data-contents-entry]";

/** The one line of the pane or the sheet that carries the current mark, the reader's place (the
 *  architect's ruling 1): under a view with an index, the index line of the group at the top of
 *  the column; else the Contents entry of the row there. */
export const PLACE_LINE =
  '[data-index-entry][aria-current="location"], [data-contents-entry][aria-selected="true"]';

/** The mark of the scroller's head line, which stays at its top. */
export const CONTENTS_HEAD_ATTRIBUTE = "data-contents-head";

/** The head line of the pane and the sheet: one control's height with 4 px above and below it,
 *  so the scroller does not cut the control's hit area (design part 4), 36 px with a mouse; by
 *  touch 48 px, 8 px above its 36 px controls and 4 px below. The pane stands right under the
 *  view row, whose toggles from 1280 px end at its lower edge with their 44 px hit areas reaching
 *  4 px under it (`IssuePresets.tsx`), so Hide stands 8 px under that edge, as two controls one
 *  above the other do, and its own hit area meets theirs and does not stand under them. */
export const CONTENTS_HEAD_LINE = "h-9 any-pointer-coarse:h-12 any-pointer-coarse:pt-1";

/** Where a section's heading line sticks while its section is in the scroller's view: right
 *  under the head (`CONTENTS_HEAD_LINE`). */
const UNDER_THE_HEAD = "top-9 any-pointer-coarse:top-12";

/** A section's fold mark: the view row's mark, 16 px square, turned a quarter to point right
 *  while what it opens is folded. It is a shape and not text, since the page's typeface lacks ▸
 *  and ▾; the control's name says what it opens, so the shape is hidden from assistive
 *  technology. */
export function FoldMark({ open }: { open: boolean }): ReactNode {
  return (
    <span
      aria-hidden="true"
      className={`inline-flex size-4 shrink-0 items-center justify-center text-base ${
        open ? "" : "-rotate-90"
      }`}
    >
      <MenuMark />
    </span>
  );
}

/**
 * A section's heading line (design part 3.2): a button named by the section, with
 * `aria-expanded`, that folds and opens it for the load (`useSectionFold`), at the page's
 * control height with its hit area by touch (part 4), and whatever else the line holds at its
 * right (Contents' Focus branch). By touch the line is 44 px, 4 px above and below its 36 px
 * controls, so neither the head it sticks under nor what stands above it cuts their hit areas.
 * In the pane and the sheet it sticks right under the head while its section is in the
 * scroller's view, over the entries that pass under it, so its section's element must be its
 * parent; above the view's first row it stands in its place (`sticky` false).
 */
export function SectionLine({
  children,
  label,
  onToggle,
  open,
  sticky = true,
}: {
  children?: ReactNode;
  label: string;
  onToggle: () => void;
  open: boolean;
  sticky?: boolean;
}): ReactNode {
  return (
    <div
      className={`flex min-w-0 shrink-0 items-center justify-between gap-2 ${
        sticky
          ? `sticky ${UNDER_THE_HEAD} z-[1] h-8 px-2 any-pointer-coarse:h-11 ${pagePaneBg}`
          : "py-0.5 any-pointer-coarse:py-1"
      }`}
      data-section-line=""
    >
      {/* The disclosure's heading (WAI-ARIA's accordion): the section's name is a heading, and
          the button inside it folds and opens what follows. */}
      <h2 className="flex min-w-0">
        <button
          aria-expanded={open}
          className={`inline-flex min-w-0 items-center gap-1 rounded-md pr-1.5 pl-0.5 text-sm leading-5 font-semibold whitespace-nowrap ${pageControlHeight} ${pageControlHitArea} ${pageInkText} ${focusVisibleRing}`}
          onClick={onToggle}
          type="button"
          {...pageChrome}
        >
          <FoldMark open={open} />
          {label}
        </button>
      </h2>
      {children}
    </div>
  );
}

/** A box of the scroller, in pixels down its content from its top. */
export interface ScrollerSpan {
  readonly bottom: number;
  readonly top: number;
}

/** What the opening reads of the pane or the sheet as it is first drawn with its entries. */
export interface ScrollerLayout {
  /** Where the current entry is among `entries`, where it marks one. */
  readonly current: number | undefined;
  /** Every entry of the view's index and of Contents, in the order they are drawn. */
  readonly entries: readonly ScrollerSpan[];
  /** The head's height, which stays at the scroller's top. */
  readonly head: number;
  /** A section heading line's height, which sticks under the head. */
  readonly heading: number;
  /** One entry's height. */
  readonly line: number;
  /** Where Contents' heading line stands in the scroller's content, where it is drawn. */
  readonly list: number | undefined;
  /** How far the scroller scrolls. */
  readonly room: number;
  /** The scroller's height on the screen. */
  readonly view: number;
}

/**
 * Where the pane or the sheet opens, in pixels down its content (design part 3.2, point 3). It
 * opens at its top only where the entries whole on the screen there are at least as many as its
 * height holds under its head and one section heading, less one (row A3's count at another
 * size), with the current entry among them; else scrolled so that Contents' heading stands just
 * under the head, where the current entry is in view there; else with the current entry in the
 * middle of what is left under the head and that heading, as near as the scroller's ends let it.
 */
export function openingScroll(layout: ScrollerLayout): number {
  const { current, entries, head, heading, line, list, room, view } = layout;
  const within = (top: number) => Math.min(Math.max(0, Math.round(top)), Math.max(0, room));
  const whole = (scroll: number, cover: number) => (entry: ScrollerSpan) =>
    entry.top >= scroll + cover - 0.5 && entry.bottom <= scroll + view + 0.5;
  const least = line > 0 ? Math.max(1, Math.floor((view - head - heading) / line) - 1) : 1;
  const mark = current === undefined ? undefined : entries[current];
  const atTop = whole(0, head);
  if (entries.filter(atTop).length >= least && (mark === undefined || atTop(mark))) return 0;
  const cover = head + heading;
  const atList = list === undefined ? 0 : within(list - head);
  if (mark === undefined || whole(atList, cover)(mark)) return atList;
  return within(mark.top - cover - (view - cover - (mark.bottom - mark.top)) / 2);
}

/** Where the scroller stands once the entry `entry` is in its view under `cover`, the head and
 *  the heading stuck under it: where it stands now (`scroll`) where it is in view already, else
 *  the least scroll that brings it in (design part 3.2: the scroller keeps the marked entry in
 *  view). */
export function keptInView({
  cover,
  entry,
  scroll,
  view,
}: {
  cover: number;
  entry: ScrollerSpan;
  scroll: number;
  view: number;
}): number {
  if (entry.top < scroll + cover) return Math.max(0, entry.top - cover);
  if (entry.bottom > scroll + view) return entry.bottom - view;
  return scroll;
}

/** `element`'s box in `scroller`'s content, from the content's top. */
function spanIn(scroller: HTMLElement, element: Element): ScrollerSpan {
  const offset = scrollportTop(scroller) - scroller.scrollTop;
  const box = element.getBoundingClientRect();
  return { bottom: box.bottom - offset, top: box.top - offset };
}

/**
 * Opens the scroller the first time it draws the line of the reader's place or Contents' entries
 * (`openingScroll`), around the section that holds that line - the view's index under a view
 * with an index, else Contents (`section`) - and from then on keeps that line in its view
 * whenever the place moves (`keptInView`); `place` names the place, and changes as it moves. The
 * scroller is the pane's or the sheet's (`CONTENTS_SCROLLER_ATTRIBUTE`); a list drawn in none
 * places nothing.
 *
 * What stands above the list may draw after it: the view's index answers with its own reads -
 * Verification's waits on the checks', which come after the tree's - and In short with the
 * names. Read once as the list first drew, the place was where Contents' heading stood under
 * the head before the index drew its lines, and the index drawn later pushed the list down
 * under it, so the pane stood in the index with its first line under the index's heading. So
 * until the reader's first act (`abortOnReaderAct`), each change of size of what stands above
 * the list places the scroller again, by the same rule, on the sections as they are drawn now:
 * opened anew while the place has not moved since, and its line kept in view once it has.
 *
 * In a pane hidden under a view that draws none (`PaneShown`), the list places nothing and
 * watches nothing, and its scroller keeps its layout and its scroll as the reader left them
 * (`contents-frame.tsx`); the hide itself draws nothing of the list again. As the pane shows again
 * (`whileShown`), the place and the state the scroller was last placed for are placed nothing
 * again, so the pane stands where the reader scrolled it; a place that moved while the pane was
 * hidden is kept in view as any move is. The watch over what stands above the list ends as the
 * pane hides: it lasts until the reader's first act, which nothing hears while the pane is
 * hidden, so it does not start again.
 *
 * The placing reads the page's layout - the head's and the heading's heights, the scroller's own
 * box, each entry's - so it runs as a passive effect and not a layout effect: a layout effect of
 * this list ran before the layout effects of the outline's rows in the commit that draws both
 * (the page's first frame), and made the browser lay the whole page out for it with the rows not
 * yet filled (600 ms at 1440 px on a conversation of 1,162 rows), before the rows' own writes
 * made it lay the page out again. A commit the page draws from an event, or from a layout
 * effect, flushes its passive effects before it paints, so the scroller is placed in the frame
 * that draws the list all the same, once every layout effect of that commit has written.
 */
function useScrollerPlace(
  section: RefObject<HTMLElement | null>,
  drawn: boolean,
  place: string | undefined
): void {
  const pane = usePaneShown();
  const opened = useRef(false);
  // The place the opening read, whether it has moved since the opening, the state and the place
  // the scroller was last placed for, and the watch over what stands above the list, which ends at
  // the reader's first act, or as the list leaves the page or the pane hides.
  const openedFor = useRef(place);
  const moved = useRef(false);
  const placedFor = useRef({ drawn, place });
  const above = useRef<AbortController | undefined>(undefined);
  useEffect(() => {
    const hides = pane.subscribe(() => {
      if (!pane.shown()) above.current?.abort();
    });
    return () => {
      hides();
      above.current?.abort();
    };
  }, [pane]);
  useEffect(() => {
    return whileShown(pane, () => {
      const element = section.current;
      const scroller = element?.closest<HTMLElement>(`[${CONTENTS_SCROLLER_ATTRIBUTE}]`);
      if (
        element === null ||
        element === undefined ||
        scroller === null ||
        scroller === undefined
      ) {
        return;
      }
      const placeScroller = () => {
        const marked = scroller.querySelector<HTMLElement>(PLACE_LINE);
        // The section of the reader's place: the index where its line is the index's, else
        // Contents.
        const placed = marked?.closest<HTMLElement>("section") ?? element;
        // What stays at the scroller's top while that section is in view: the head, and the
        // section's heading line stuck under it.
        const head =
          scroller.querySelector<HTMLElement>(`[${CONTENTS_HEAD_ATTRIBUTE}]`)?.offsetHeight ?? 0;
        const heading = placed.querySelector<HTMLElement>("[data-section-line]")?.offsetHeight ?? 0;
        // The scroller's height on the screen. Until the pane has read its own top on the screen
        // (`contents-frame.tsx`'s `usePaneOnScreen`, an effect of its parent, which runs after
        // this one), at the page's top it stands under the whole header with the height of the
        // window less the band it sticks under, so its foot runs past the screen's: an entry
        // placed in that foot is in the scroller's view and not on the screen.
        const view = Math.max(
          0,
          Math.min(
            scroller.clientHeight,
            window.innerHeight - scroller.getBoundingClientRect().top - scroller.clientTop
          )
        );
        if (!moved.current) {
          const entries = [...scroller.querySelectorAll<HTMLElement>(CONTENTS_ENTRIES)];
          const at = marked === null ? -1 : entries.indexOf(marked);
          // The pane's or the sheet's own scroll box, not the page: it opens at the reader's
          // place.
          scroller.scrollTop = openingScroll({
            current: at < 0 ? undefined : at,
            entries: entries.map((entry) => spanIn(scroller, entry)),
            head,
            heading,
            line: entries[0]?.offsetHeight ?? 0,
            list: spanIn(scroller, placed).top,
            room: scroller.scrollHeight - scroller.clientHeight,
            view,
          });
          return;
        }
        if (marked === null) return;
        // The pane's or the sheet's own scroll box, not the page: the place's line kept in it.
        scroller.scrollTop = keptInView({
          cover: head + heading,
          entry: spanIn(scroller, marked),
          scroll: scroller.scrollTop,
          view,
        });
      };
      if (!opened.current) {
        if (!drawn) return;
        opened.current = true;
        openedFor.current = place;
        placedFor.current = { drawn, place };
        placeScroller();
        if (typeof ResizeObserver === "undefined") return;
        const watch = abortOnReaderAct();
        above.current = watch;
        // A `ResizeObserver` reports each element it starts to watch once, at the size it has
        // then, which the opening above has just read: placed again for that report, the
        // scroller took the room the pane's own height left it a frame after the first one (the
        // pane reads its top on the screen, which sets that height, after this effect), and the
        // pane's content went up by the few pixels it overflowed by at 3840 by 2160 px. So only a
        // section that has changed in size since the opening places it again.
        const heights = new Map<Element, number>();
        const sizes = new ResizeObserver((reports) => {
          let changed = false;
          for (const { borderBoxSize, contentRect, target } of reports) {
            const height = borderBoxSize?.[0]?.blockSize ?? contentRect.height;
            const kept = heights.get(target);
            if (kept !== undefined && Math.abs(kept - height) < 0.5) continue;
            heights.set(target, height);
            changed = true;
          }
          if (changed) placeScroller();
        });
        // The sections before the list: In short and the view's index.
        for (const before of element.parentElement?.children ?? []) {
          if (before === element) break;
          heights.set(before, before.getBoundingClientRect().height);
          sizes.observe(before);
        }
        watch.signal.addEventListener("abort", () => sizes.disconnect());
        return;
      }
      if (drawn === placedFor.current.drawn && place === placedFor.current.place) return;
      placedFor.current = { drawn, place };
      if (place !== openedFor.current) moved.current = true;
      placeScroller();
    });
  }, [drawn, pane, place, section]);
}

/** The ids of `entries` and of every entry under them. */
export function contentsEntryIds(entries: readonly ContentsEntry[]): ReadonlySet<string> {
  const ids = new Set<string>();
  const walk = (list: readonly ContentsEntry[]) => {
    for (const entry of list) {
      ids.add(entry.node.id);
      walk(entry.children);
    }
  };
  walk(entries);
  return ids;
}

/**
 * The Contents list (R14, the prototype's `#left`), the last section of the pane and the sheet
 * (design part 3.2): its heading line, which folds and opens it for the load and holds the Focus
 * branch toggle, and one line per entry, each its node's first line by R1's rule, cut from its
 * first block's words with each bare address as written (`lineWordsRaw`) to the line's width
 * (`oneLineCut`: at a word end, or at the room's end where no word end falls inside it), with each
 * reference in it named once the line is cut (`referenceStandIns`), by the names the page
 * published, as plain text writes a reference: an issue by its key alone, where the node's row in
 * the outline draws its status mark before the key, and a reference the page has no name for as
 * its author wrote it; a node with no words is named by its
 * kind's word. An entry is one line at every width, and its accessible name holds its whole first
 * line where the line is cut (the architect's ruling 4): its 16 px fold mark beside its own words
 * where it holds entries, in a fold column 16 px wide with a mouse and 36 px by touch
 * (`FOLD_COLUMN`), its kind's dot, its words, its waiting dot and its marks, 16 px a level for six
 * levels, 32 px tall with a mouse and 44 px by touch (part 4). The list scrolls in no box
 * of its own: the pane or the sheet it stands in is the one scroller, which it opens and keeps the
 * line of the reader's place in view in (`useScrollerPlace`).
 *
 * A list of many entries draws the entries that fill two screens, as the list lays them out, in
 * its first drawing - with every entry through the reader's place and the tab stop, which the
 * scroller and the focus find by their lines - and the rest below them in chunks, each in a
 * task of its own (`useRowChunks`), the list carrying `data-rows-pending` until every entry is
 * drawn: each line is cut on a canvas, and a conversation of 200 threads drew and cut them all
 * in the first frame, most of them below the pane's foot. A key that moves to an entry not drawn
 * yet draws through it first.
 *
 * It is one tab stop, as the outline is: the arrow keys move inside it, the right and left arrows
 * unfold and fold an entry, and Enter or a press goes to that node. The entry of the reader's
 * place (`current`, `slots/contents.tsx`'s `useReaderPlaceEntry`) is marked by a rule and a
 * ground of its own, and is the branch Focus branch draws; under a view with an index, the
 * index's line carries the place and no entry of this list does (`indexPlace`).
 */
export function ContentsList({
  current,
  focusBranch,
  indexPlace,
  lineNames,
  onFocusBranch,
  onGo,
  producing,
  root,
}: {
  /** The entry of the reader's place: the nearest entry at or before the row at the top of the
   *  content column, in the outline's order; undefined where none is, and under a view with an
   *  index, whose line carries the place. */
  current: string | undefined;
  /** Whether the outline draws one branch at a time, the current one. */
  focusBranch: boolean;
  /** Under a view with an index, the group whose index line carries the reader's place, which
   *  the scroller opens at and keeps in view: the group at the top of the column, undefined at
   *  the view's top, where the index's first line carries it (`heading-groups.ts`'s
   *  `useHeadingGroup`). Absent under every other view. */
  indexPlace?: { readonly group: string | undefined };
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
  const entryIds = useMemo(() => contentsEntryIds(entries), [entries]);
  // The mark holds only on an entry the list holds, so Focus branch draws no branch the words
  // filter left out, or one that is gone.
  const marked = current !== undefined && entryIds.has(current) ? current : undefined;
  const [open, toggle] = useSectionFold("contents");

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

  const section = useRef<HTMLElement | null>(null);
  const list = useRef<HTMLDivElement | null>(null);
  const box = useOneLineBox(list);
  // The fold column's width, read with each reading of the box (`foldColumnOf`), which the cut
  // counts before the words.
  const twisty = useMemo(() => foldColumnOf(list.current, box), [box]);
  useScrollerPlace(
    section,
    indexPlace !== undefined || (open && rows.length > 0),
    indexPlace === undefined ? marked : `index:${indexPlace.group ?? ""}`
  );
  // What each line draws of its entry - its words, their cut and its marks - read again only
  // when what they are read from changes: a cut measures its words on a canvas. The current
  // entry's words are bold, so its line is cut again in that weight, and a move of the mark cuts
  // the lines it leaves and reaches, not every line.
  const lineOf = useCallback(
    ({ depth, entry }: { depth: number; entry: ContentsEntry }, isCurrent: boolean): EntryLine => {
      const { node } = entry;
      // The line is cut with each reference it cites unnamed and measured with each named, so
      // no cut falls inside a word of a name (`referenceStandIns`).
      const references = referenceStandIns(lineNames);
      const held = references.standIn(lineWordsRaw(node));
      const unnamed = held.trim() === "";
      const words = unnamed ? NODE_TYPE_NAMES[node.type] : held;
      // From the seventh level down an entry stands at the sixth's indent, as an outline row
      // does, so a deep thread keeps room for its words (design part 3.2, root R16).
      const level = indentOf(depth + 1);
      const indent = ROW.inset + level * ROW.indent;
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
      // Every other part of the line counts before the words and none after them, and
      // `oneLineCut` fits the words beside them, so the entry stays one line.
      const cut =
        box === undefined
          ? undefined
          : oneLineCut({
              after: 0,
              before: twisty + ROW.gap + ROW.kind + ROW.gap + after,
              room: box.width - ROW.margins - ROW.paddingRight - indent,
              text: words,
              widthOf: (text) =>
                box.widthOf(references.named(text), ROW_TEXT_REM, isCurrent ? 600 : undefined),
            });
      // Until the list's box is read, the entry draws its first line by R1's rule uncut by
      // width, never its whole words (`useOneLineBox`).
      const whole = references.named(drawnLine(firstLineOf(words)));
      const drawnWords = cut === undefined ? whole : references.named(drawnLine(cut));
      return { drawnWords, indent, isCurrent, level, marks, unnamed, whole };
    },
    [box, lineNames, twisty]
  );
  // The list's one tab stop, always on a drawn line, so Tab never skips the list: the line the
  // reader last moved to, else the nearest drawn entry at or above the marked one - a fold above
  // it hides it - else the first.
  const [stop, setStop] = useState<string | undefined>(undefined);
  const ids = rows.map((row) => row.entry.node.id);
  const drawnAtOrAbove = nearestAtOrAbove(root, marked, (id) => ids.includes(id));
  const tabStop = stop !== undefined && ids.includes(stop) ? stop : (drawnAtOrAbove ?? ids[0]);
  // The entries drawn now (`useRowChunks`): at a cold open the entries that fill two screens, as
  // the list lays them out, and every entry through the marked one, which the scroller opens at
  // and keeps in view (`useScrollerPlace`), and through the tab stop, which the focus finds, so
  // both find their line in the first frame; the rest come in chunks, each in a task of its own,
  // below those. A key that goes to an entry not drawn yet draws through it first (`moveTo`).
  const through = (id: string | undefined): number => (id === undefined ? 0 : ids.indexOf(id) + 1);
  const chunks = useRowChunks(rows.length, Math.max(through(marked), through(tabStop)), list);
  // The lines cut so far, each when the list first draws its entry, and kept until the entries or
  // what they are cut from change: the first commit cuts the entries it draws and no more, and a
  // chunk cuts its own entries alone.
  const regular = useMemo(() => {
    const cut: EntryLine[] = [];
    return (at: number): EntryLine => (cut[at] ??= lineOf(rows[at], false));
  }, [lineOf, rows]);
  const markedAt = through(marked) - 1;
  const bold = useMemo(
    () => (markedAt === -1 ? undefined : lineOf(rows[markedAt], true)),
    [lineOf, markedAt, rows]
  );
  const moveTo = (id: string | undefined) => {
    if (id === undefined) return;
    // An entry not drawn yet is drawn, with every entry before it, before the focus goes to it.
    chunks.drawThrough(ids.indexOf(id));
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
    <section className="flex min-w-0 shrink-0 flex-col pb-2" ref={section}>
      <SectionLine label={CONTROL_LABELS.contents} onToggle={toggle} open={open}>
        <button
          aria-pressed={focusBranch}
          className={`inline-flex items-center gap-[7px] rounded-full border pr-2.5 pl-1 text-xs leading-5 font-medium whitespace-nowrap ${pageControlHeight} ${pageControlHitArea} ${pagePaperBg} ${
            focusBranch ? `${pageInkBorder} ${pageInkText}` : `${pageHairBorder} ${pageMutedText}`
          } ${focusVisibleRing}`}
          onClick={() => onFocusBranch(marked)}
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
      </SectionLine>
      <div
        aria-label={CONTROL_LABELS.contents}
        className={`min-w-0 overflow-x-hidden ${FOLD_COLUMN}`}
        hidden={!open}
        // Marks the list while chunks of entries are still to come (`useRowChunks`), which a
        // browser row that reads the entries waits out (`row-chunks.ts`'s `ROWS_PENDING`).
        {...(chunks.pending ? { [ROWS_PENDING_ATTRIBUTE]: "" } : {})}
        ref={list}
        role="tree"
      >
        {rows.slice(0, chunks.count).map(({ depth, entry }, at) => {
          const { node } = entry;
          const holds = entry.children.length > 0;
          const { drawnWords, indent, isCurrent, level, marks, unnamed, whole } =
            at === markedAt && bold !== undefined ? bold : regular(at);
          return (
            <div
              aria-expanded={holds ? !folded.has(node.id) : undefined}
              aria-level={depth + 1}
              aria-selected={isCurrent}
              className={`relative mx-1 flex ${pageListLine} cursor-pointer items-center gap-1 rounded-md pr-1 text-sm leading-5 whitespace-nowrap select-none ${focusVisibleRing} ${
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
              {/* One guide per level above the entry, at the middle of that level's fold mark:
                  half the fold column into the level. */}
              {Array.from({ length: level }, (_, guide) => (
                <i
                  aria-hidden="true"
                  className={`absolute inset-y-0 w-px ${pageGuideBg}`}
                  // biome-ignore lint/suspicious/noArrayIndexKey: a guide is its level and nothing else.
                  key={guide}
                  style={{
                    left: `calc(${ROW.inset + guide * ROW.indent}px + var(${FOLD_COLUMN_PROPERTY}) / 2)`,
                  }}
                />
              ))}
              {holds ? (
                // The entry's own fold control, its 16 px mark directly left of its words, out
                // of the tab order: the arrow keys fold and unfold. Its box is the fold column
                // (`FOLD_COLUMN`) at the page's control height, which takes it out of the 44 px
                // floor below 1280 px: with a mouse 16 by 28 px in the 32 px line, as before; by
                // touch a row fold control's 36 px box with its 44 px hit area centred on it
                // (design part 4), which fills the 44 px line's height and reaches 4 px into
                // its left gutter - the line's 4 px start keeps it 4 px inside the scroller's
                // edge - and 4 px into the gap after the box, so it meets neither the kind's
                // mark, nor the words, nor another entry's control. The hit area is positioned
                // and comes after the line's guides, so it is drawn over them and a press
                // anywhere in it reaches the control.
                <button
                  aria-label={folded.has(node.id) ? CONTROL_LABELS.unfold : CONTROL_LABELS.fold}
                  className={`inline-flex w-(--contents-fold) shrink-0 items-center justify-center ${pageControlHeight} ${pageControlHitArea} ${pageQuietText}`}
                  onClick={(event) => {
                    event.stopPropagation();
                    fold(node.id, !folded.has(node.id));
                  }}
                  tabIndex={-1}
                  type="button"
                >
                  <FoldMark open={!folded.has(node.id)} />
                </button>
              ) : (
                // The fold column kept empty, so the entry's words start where those of an
                // entry that holds others do.
                <span aria-hidden="true" className="h-4 w-(--contents-fold) shrink-0" />
              )}
              {/* The kind's mark: its dot in a 16 px box, the page's one mark size. */}
              <span
                aria-hidden="true"
                className="inline-flex size-4 shrink-0 items-center justify-center"
              >
                <i
                  className={`size-[7px] rounded-full ${
                    node.type === "ask" ? pageQuestionBg : pagePersonBg
                  }`}
                />
              </span>
              <span className="sr-only" {...pageChrome}>
                {sentenceCase(NODE_TYPE_NAMES[node.type])}
              </span>
              <EntryWords drawn={drawnWords} unnamed={unnamed} whole={whole} />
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
                      className={`inline-flex items-center gap-0.5 text-xs leading-5 font-semibold ${tone}`}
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
    </section>
  );
}

/** One part an index line draws beside its words: a state's word, or a count with its word. */
export interface IndexPart {
  /** Its shape, before its words, and the colour that repeats what its word says. */
  readonly glyph?: { readonly token: string; readonly tone: string };
  readonly key: string;
  /** The words its box is at least as wide as, so the parts of the index stand in one column
   *  and each first line starts at one x (Spec's state word, as wide as "No check"). */
  readonly least?: string;
  /** Its colour, which repeats what its words say. */
  readonly tone?: string;
  readonly words: string;
}

/**
 * One line of the view's index (design part 3.2): one group of the view, in the view's order, as
 * a link to the group. `lead` is what stands first in bold, a statement's number; `words` the
 * group's words as a node's first line is cut from (`lineWordsRaw`), cut to the line's width;
 * `parts` what says the group's state, each whole, which gives way from its end where the line has
 * no room for it beside a third of the line (`statedLine`). On a statement's line (`stated`) the
 * parts stand before the words (the architect's rulings 2 and 3), and on every other line - the
 * checks that serve no statement, a Decisions part - after them.
 */
export interface IndexLine {
  /** The address the link carries, which a press with a key that opens it elsewhere follows: for
   *  a statement, the view's own address with the statement's block as its fragment
   *  (`issue-address.ts`'s `blockPath`), which opens the view at its row; for a line that names
   *  no block - the checks that serve no statement, a Decisions part - the view's own address. */
  readonly href: string;
  /** The group's id (`data-index-entry`): a statement's node id, `no-statement`, or a Decisions
   *  part's token. */
  readonly id: string;
  readonly lead?: string;
  readonly parts: readonly IndexPart[];
  /** Whether the line says a state before its words: a statement's line of Spec and of
   *  Verification. */
  readonly stated: boolean;
  /** The group's element in the page, which the link brings to the top of the column. */
  readonly target: string;
  readonly words: string;
}

/** The pixels an index line spends on its sides: its side margins and its padding. */
const INDEX_LINE_SIDES = 12 + 20;

/** An entry's first line as it draws it (`drawn`), cut to its room; where it is cut, its whole
 *  first line (`whole`) stands in its accessible name alone (the architect's ruling 4). */
function EntryWords({
  drawn,
  unnamed = false,
  whole,
}: {
  drawn: string;
  unnamed?: boolean;
  whole: string;
}): ReactNode {
  const marks = unnamed ? pageChrome : authorText;
  if (drawn === whole) {
    return (
      <span className="min-w-0 flex-1" data-contents-line="" {...marks}>
        {drawn}
      </span>
    );
  }
  return (
    <>
      <span className="sr-only" {...marks}>
        {whole}
      </span>
      <span aria-hidden="true" className="min-w-0 flex-1" data-contents-line="" {...marks}>
        {drawn}
      </span>
    </>
  );
}

/**
 * The view's index (design part 3.2), the section between In short and Contents under Spec,
 * Verification and Decisions: its heading line, which folds and opens it for the load, and one
 * line for each group of the view (`lines`), each a link to its group, one line at every width,
 * 32 px with a mouse and 44 px by touch (part 4). Each line follows the rule of a line that says
 * a state (`statedLine`, the architect's rulings 2 and 3): its number whole, in a box as wide as
 * the index's widest; its parts whole, each in a box at least as wide as its `least`, so Spec's
 * first lines start at one x; and its words, cut to the room left as an entry's are
 * (`oneLineCut`), keeping at least a third of the line, the parts giving way from the end
 * otherwise, with an ellipsis after the last drawn and every part in the line's accessible name.
 *
 * The line of the reader's place carries the current mark (`aria-current`, the rule and ground of
 * Contents' current entry, its words in bold): the line of `place`, the group at the top of the
 * column, or the first line where `place` is undefined, at the view's top (the architect's ruling
 * 1). A press on a line hands it to `onChosen`, which closes the sheet and brings the group to the
 * top of the column; a press with a key that opens the address elsewhere is the browser's.
 */
export function IndexSection({
  heading,
  lineNames,
  lines,
  onChosen,
  place,
}: {
  heading: string;
  lineNames: LineNames;
  lines: readonly IndexLine[];
  onChosen: (line: IndexLine) => void;
  place: string | undefined;
}): ReactNode {
  const [open, toggle] = useSectionFold("index");
  const list = useRef<HTMLDivElement | null>(null);
  const box = useOneLineBox(list);
  const marked = place ?? lines[0]?.id;
  // The index's widest number by its drawn width, which every number's box is as wide as.
  const leastLead = useMemo(
    () =>
      widestLead(
        box,
        lines.flatMap((line) => (line.lead === undefined ? [] : [line.lead]))
      ),
    [box, lines]
  );
  const lineOf = useCallback(
    (line: IndexLine, bold: boolean) =>
      statedLine({
        bold,
        box,
        lead: line.lead,
        ...(leastLead === undefined ? {} : { leastLead }),
        lineNames,
        padding: INDEX_LINE_SIDES,
        pageWords: false,
        parts: line.parts.map((part) => ({
          ...(part.least === undefined ? {} : { least: part.least }),
          shape: part.glyph !== undefined,
          words: part.words,
        })),
        words: line.words,
      }),
    [box, leastLead, lineNames]
  );
  // Each line cut once, and the marked line again in bold: a move of the mark cuts the line it
  // reaches, not every line.
  const regular = useMemo(() => lines.map((line) => lineOf(line, false)), [lineOf, lines]);
  const drawn = useMemo(
    () => lines.map((line, at) => (line.id === marked ? lineOf(line, true) : regular[at])),
    [lineOf, lines, marked, regular]
  );
  const whole = useMemo(() => {
    const references = referenceStandIns(lineNames);
    return lines.map((line) =>
      references.named(drawnLine(firstLineOf(references.standIn(line.words))))
    );
  }, [lineNames, lines]);
  return (
    <section className="flex min-w-0 shrink-0 flex-col pb-2" data-contents-section="index">
      <SectionLine label={heading} onToggle={toggle} open={open} />
      <div className="flex min-w-0 flex-col" hidden={!open} ref={list}>
        {lines.map((line, at) => {
          const cut = drawn[at];
          const isCurrent = line.id === marked;
          const parts =
            line.parts.length === 0 || cut === undefined ? null : (
              <>
                {line.parts.map((part, place) => (
                  <span
                    className={
                      place < cut.parts
                        ? `inline-flex shrink-0 items-center gap-1 text-xs leading-5 font-medium ${part.tone ?? pageQuietText}`
                        : "sr-only"
                    }
                    data-index-part={part.key}
                    key={part.key}
                    style={
                      place < cut.parts && cut.least !== undefined
                        ? { minWidth: `${cut.least.parts[place] ?? 0}px` }
                        : undefined
                    }
                  >
                    {part.glyph === undefined ? null : (
                      <span aria-hidden="true" className="inline-flex">
                        <NodeGlyph
                          className={`size-3 shrink-0 ${part.glyph.tone}`}
                          token={part.glyph.token}
                        />
                      </span>
                    )}
                    <span {...pageChrome}>{part.words}</span>
                  </span>
                ))}
                {cut.parts < line.parts.length ? (
                  <span
                    aria-hidden="true"
                    className={`shrink-0 text-xs leading-5 font-medium ${pageQuietText}`}
                    data-more-parts=""
                    {...pageChrome}
                  >
                    {MORE_PARTS}
                  </span>
                ) : null}
              </>
            );
          return (
            <a
              aria-current={isCurrent ? "location" : undefined}
              className={`mx-1.5 flex min-w-0 items-center gap-1.5 ${pageListLine} rounded-md px-2.5 text-sm leading-5 whitespace-nowrap ${focusVisibleRing} ${
                isCurrent
                  ? `font-semibold shadow-[inset_2px_0_0_var(--color-page-ink)] ${pageMarkBg} ${pageInkText}`
                  : pageInkText
              }`}
              data-index-entry={line.id}
              href={line.href}
              key={line.id}
              onClick={(event) => {
                if (!isPlainClick(event.nativeEvent)) return;
                event.preventDefault();
                onChosen(line);
              }}
            >
              {line.lead === undefined ? null : (
                <span
                  className="shrink-0 font-semibold"
                  style={cut?.least === undefined ? undefined : { minWidth: `${cut.least.lead}px` }}
                  {...authorText}
                >
                  {line.lead}
                </span>
              )}
              {line.stated ? parts : null}
              <EntryWords drawn={cut?.line ?? whole[at] ?? ""} whole={whole[at] ?? ""} />
              {line.stated ? null : parts}
            </a>
          );
        })}
      </div>
    </section>
  );
}

/** The nearest node at or above node `id` in `root` that `counts`: the last of them on the path
 *  from the root down to it, which is the rule the tab stop's fallback is read by. Undefined
 *  where `id` is, or where no node on that path counts. */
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
