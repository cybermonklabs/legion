import { useQuery } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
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
  type OneLineCut,
  oneLineCut,
  referenceStandIns,
  useOneLineBox,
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
import { abortOnReaderAct } from "./reader-acts";
import { indentOf, pathTo } from "./tree-fold";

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

/** The pixels a line of the list spends beside its words (design parts 3.2 and 4), each on the
 *  page's spacing scale: its 4 px side margins, which keep the line, a control, 4 px inside the
 *  scroller's edge, its 4 px right padding, the 4 px it starts at and 16 px a level for six
 *  levels at most; the fold mark's 16 and the kind's mark's 16, and the 4 px gaps between the
 *  line's parts; and after the words the waiting dot's 8 and each mark's 12 px shape, the 2 px
 *  between it and its count, and the 6 px between marks (the prototype's `.cnts`). So at 280 px
 *  an entry of the first level keeps 227 px of the pane's 279 inside its border for its words,
 *  the 200 px of about 30 characters that part 3.2 asks for, with room for a scrollbar. */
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
 *  of it at once. */
export function useSectionFold(section: ContentsSection): readonly [boolean, () => void] {
  const folded = useSyncExternalStore(
    subscribeFolds,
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

/** The Contents pane and the Outline sheet, by the test ids `contents-frame.tsx` draws them with,
 *  which the heading line and the reader's place find them by (`heading-line.tsx`,
 *  `current-point.ts`). */
export const CONTENTS_PANE = '[data-testid="issue-contents"]';
export const OUTLINE_SHEET = '[data-testid="issue-outline-sheet"]';

/** The entries of the pane and the sheet: an index entry by its group's id, a Contents entry by
 *  its node's. */
export const CONTENTS_ENTRIES = "[data-index-entry], [data-contents-entry]";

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
 * Opens the scroller around `section`, Contents' section, the first time it draws entries
 * (`openingScroll`), and from then on keeps the entry the current mark is on in its view
 * whenever the mark moves (`keptInView`). The scroller is the pane's or the sheet's
 * (`CONTENTS_SCROLLER_ATTRIBUTE`); a list drawn in none places nothing.
 *
 * What stands above the list may draw after it: the view's index answers with its own reads -
 * Verification's waits on the checks', which come after the tree's - and In short with the
 * names. Read once as the list first drew, the place was where Contents' heading stood under
 * the head before the index drew its lines, and the index drawn later pushed the list down
 * under it, so the pane stood in the index with its first line under the index's heading. So
 * until the reader's first act (`abortOnReaderAct`), each change of size of what stands above
 * the list places the scroller again, by the same rule, on the sections as they are drawn now:
 * opened anew while the mark has not moved since, and its entry kept in view once it has.
 */
function useScrollerPlace(
  section: RefObject<HTMLElement | null>,
  drawn: boolean,
  current: string | undefined
): void {
  const opened = useRef(false);
  // The mark the opening read, the latest one, whether it has moved since the opening, and the
  // watch over what stands above the list, which ends at the reader's first act, or as the list
  // leaves the page.
  const openedFor = useRef(current);
  const mark = useRef(current);
  mark.current = current;
  const moved = useRef(false);
  const above = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => above.current?.abort(), []);
  useLayoutEffect(() => {
    const element = section.current;
    const scroller = element?.closest<HTMLElement>(`[${CONTENTS_SCROLLER_ATTRIBUTE}]`);
    if (element === null || element === undefined || scroller === null || scroller === undefined) {
      return;
    }
    const place = () => {
      const id = mark.current;
      const marked =
        id === undefined
          ? null
          : element.querySelector<HTMLElement>(`[data-contents-entry="${CSS.escape(id)}"]`);
      // What stays at the scroller's top while the list is in view: the head, and the section's
      // heading line stuck under it.
      const head =
        scroller.querySelector<HTMLElement>(`[${CONTENTS_HEAD_ATTRIBUTE}]`)?.offsetHeight ?? 0;
      const heading = element.querySelector<HTMLElement>("[data-section-line]")?.offsetHeight ?? 0;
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
        // The pane's or the sheet's own scroll box, not the page: Contents opens its list in it.
        scroller.scrollTop = openingScroll({
          current: at < 0 ? undefined : at,
          entries: entries.map((entry) => spanIn(scroller, entry)),
          head,
          heading,
          line: entries[0]?.offsetHeight ?? 0,
          list: spanIn(scroller, element).top,
          room: scroller.scrollHeight - scroller.clientHeight,
          view,
        });
        return;
      }
      if (marked === null) return;
      // The pane's or the sheet's own scroll box, not the page: the current mark's entry kept in it.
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
      openedFor.current = current;
      place();
      if (typeof ResizeObserver === "undefined") return;
      const watch = abortOnReaderAct();
      above.current = watch;
      const sizes = new ResizeObserver(place);
      // The sections before the list: In short and the view's index.
      for (const before of element.parentElement?.children ?? []) {
        if (before === element) break;
        sizes.observe(before);
      }
      watch.signal.addEventListener("abort", () => sizes.disconnect());
      return;
    }
    if (current !== openedFor.current) moved.current = true;
    place();
  }, [current, drawn, section]);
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
 * first block's words with each bare address as written (`lineWordsRaw`) at a word to the line's
 * width, with each reference in it named once the line is cut (`referenceStandIns`), as the
 * node's row in the outline names it, from the names the page published: an issue by its key and
 * its title, and a reference the page has no name for as its author wrote it; a node with no
 * words is named by its kind's word. An entry is one line: its 16 px fold mark beside its own
 * words where it holds entries, its kind's dot, its words, its waiting dot and its marks, 16 px a
 * level for six levels, 32 px tall with a mouse and 44 px by touch (part 4). The list scrolls in
 * no box of its own: the pane or the sheet it stands in is the one scroller, which it opens and
 * keeps its current entry in view in (`useScrollerPlace`).
 *
 * It is one tab stop, as the outline is: the arrow keys move inside it, the right and left arrows
 * unfold and fold an entry, and Enter or a press goes to that node. The entry of the reader's
 * place (`current`, `slots/contents.tsx`'s `useReaderPlaceEntry`) is marked by a rule and a
 * ground of its own, and is the branch Focus branch draws.
 */
export function ContentsList({
  current,
  focusBranch,
  lineNames,
  onFocusBranch,
  onGo,
  producing,
  root,
}: {
  /** The entry of the reader's place: the nearest entry at or before the row at the top of the
   *  content column, in the outline's order; undefined where none is. */
  current: string | undefined;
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
  useScrollerPlace(section, open && rows.length > 0, marked);
  // What each line draws of its entry - its words, their cut and its marks - read again only
  // when what they are read from changes: a cut measures its words on a canvas. The current
  // entry's words are bold, so its line is cut again in that weight, and a move of the mark cuts
  // the lines it leaves and reaches, not every line.
  const lineOf = useCallback(
    ({ depth, entry }: { depth: number; entry: ContentsEntry }, isCurrent: boolean) => {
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
      // Every other part of the line counts before the words and none after them: where they
      // leave the words no word, the words stand under all of them on a line of their own
      // (R3), as wide as the line inside its indent, and `oneLineCut` fits words under the
      // parts before them to `room` less the parts after them.
      const cut =
        box === undefined
          ? undefined
          : oneLineCut({
              after: 0,
              before: ROW.twisty + ROW.gap + ROW.kind + ROW.gap + after,
              room: box.width - ROW.margins - ROW.paddingRight - indent,
              text: words,
              widthOf: (text) =>
                box.widthOf(references.named(text), ROW_TEXT_REM, isCurrent ? 600 : undefined),
            });
      // Until the list's box is read, the entry draws its first line by R1's rule uncut by
      // width, never its whole words (`useOneLineBox`).
      const line = cut ?? { ...firstLineOf(words), under: false, wraps: false };
      const drawnWords = references.named(drawnLine(line));
      return { drawnWords, indent, isCurrent, level, line, marks, unnamed };
    },
    [box, lineNames]
  );
  const regular = useMemo(() => rows.map((row) => lineOf(row, false)), [lineOf, rows]);
  const bold = useMemo(
    () =>
      new Map(
        rows.flatMap((row, at) =>
          row.entry.node.id === marked ? [[at, lineOf(row, true)] as const] : []
        )
      ),
    [lineOf, marked, rows]
  );
  const drawn = useMemo(
    () => (bold.size === 0 ? regular : regular.map((line, at) => bold.get(at) ?? line)),
    [bold, regular]
  );
  // The list's one tab stop, always on a drawn line, so Tab never skips the list: the line the
  // reader last moved to, else the nearest drawn entry at or above the marked one - a fold above
  // it hides it - else the first.
  const [stop, setStop] = useState<string | undefined>(undefined);
  const ids = rows.map((row) => row.entry.node.id);
  const drawnAtOrAbove = nearestAtOrAbove(root, marked, (id) => ids.includes(id));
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
        className="min-w-0 overflow-x-hidden"
        hidden={!open}
        ref={list}
        role="tree"
      >
        {rows.map(({ depth, entry }, at) => {
          const { node } = entry;
          const holds = entry.children.length > 0;
          const { drawnWords, indent, isCurrent, level, line, marks, unnamed } = drawn[at];
          // A line that has less room beside the entry's other parts than its first word stands
          // under all of them, on a line of its own at the entry's indent, and the entry grows to
          // hold it (R3).
          const under = line.under || line.wraps;
          return (
            <div
              aria-expanded={holds ? !folded.has(node.id) : undefined}
              aria-level={depth + 1}
              aria-selected={isCurrent}
              className={`relative mx-1 flex ${pageListLine} ${
                under ? "flex-wrap gap-x-1" : "gap-1"
              } cursor-pointer items-center rounded-md pr-1 text-sm leading-5 whitespace-nowrap select-none ${focusVisibleRing} ${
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
              {Array.from({ length: level }, (_, guide) => (
                <i
                  aria-hidden="true"
                  className={`absolute inset-y-0 w-px ${pageGuideBg}`}
                  // biome-ignore lint/suspicious/noArrayIndexKey: a guide is its level and nothing else.
                  key={guide}
                  style={{ left: `${ROW.inset + guide * ROW.indent + ROW.twisty / 2}px` }}
                />
              ))}
              {holds ? (
                // The entry's own fold mark, directly left of its words, 16 px wide. The whole
                // line is the target a hit area would be, so the control draws none and takes
                // no tab stop: the arrow keys fold and unfold (design part 4). It is the page's
                // control height, which takes it out of the 44 px floor below 1280 px, where a
                // 44 px box took 28 px of the entry's words and made the line 44 px tall.
                <button
                  aria-label={folded.has(node.id) ? CONTROL_LABELS.unfold : CONTROL_LABELS.fold}
                  className={`inline-flex w-4 shrink-0 items-center justify-center ${pageControlHeight} ${pageQuietText}`}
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
                <span aria-hidden="true" className="size-4 shrink-0" />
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

/** One part an index line draws after its words: a state's word, or a count with its word. */
export interface IndexPart {
  readonly key: string;
  /** Its colour, which repeats what its words say. */
  readonly tone?: string;
  readonly words: string;
}

/**
 * One line of the view's index (design part 3.2): one group of the view, in the view's order, as
 * a link to the group. `lead` is what stands first in bold, a statement's number; `words` the
 * group's words as a node's first line is cut from (`lineWordsRaw`), cut at a word to the line's
 * width; `after` what stands at the line's right end, each part whole, which gives way from its
 * end where the line has no room for it beside the words (`IndexSection`).
 */
export interface IndexLine {
  readonly after: readonly IndexPart[];
  /** The address the link carries, which a press with a key that opens it elsewhere follows: for
   *  a statement, the view's own address with the statement's block as its fragment
   *  (`issue-address.ts`'s `blockPath`), which opens the view at its row; for a line that names
   *  no block - the checks that serve no statement, a Decisions part - the view's own address. */
  readonly href: string;
  /** The group's id (`data-index-entry`): a statement's node id, `no-statement`, or a Decisions
   *  part's token. */
  readonly id: string;
  readonly lead?: string;
  /** The group's element in the page, which the link brings to the top of the column. */
  readonly target: string;
  readonly words: string;
}

/** The pixels an index line spends beside its words: its side margins, its padding, and the
 *  gaps between its parts; and the least its words keep where they are cut, an entry's 200 px
 *  of about 30 characters (design part 3.2, row A4). */
const INDEX_ROW = { gap: 6, margins: 12, padding: 20, words: 200 };

/**
 * The view's index (design part 3.2), the section between In short and Contents under Spec,
 * Verification and Decisions: its heading line, which folds and opens it for the load, and one
 * line for each group of the view (`lines`), each a link to its group, one line, 32 px with a
 * mouse and 44 px by touch (part 4). Its words are cut at a word to the line's width as an
 * entry's are (`oneLineCut`). The parts after them give way, the last first, as the heading
 * line's counts do (part 5), while the words stand cut beside them in less than an entry's
 * 200 px (`INDEX_ROW.words`): so a line keeps each part that leaves its words whole or that room,
 * a Verification statement's as many of its counts as that leaves, and the group's heading draws
 * them all. A press on a line hands it to `onChosen`, which closes the sheet and brings the group
 * to the top of the column; a press with a key that opens the address elsewhere is the browser's.
 */
export function IndexSection({
  heading,
  lineNames,
  lines,
  onChosen,
}: {
  heading: string;
  lineNames: LineNames;
  lines: readonly IndexLine[];
  onChosen: (line: IndexLine) => void;
}): ReactNode {
  const [open, toggle] = useSectionFold("index");
  const list = useRef<HTMLDivElement | null>(null);
  const box = useOneLineBox(list);
  const drawn = useMemo(
    () =>
      lines.map((line) => {
        const references = referenceStandIns(lineNames);
        const words = references.standIn(line.words);
        const measure = (text: string, rem: number, weight?: number) =>
          box === undefined ? 0 : box.widthOf(text, rem, weight);
        const before =
          line.lead === undefined ? 0 : measure(line.lead, ROW_TEXT_REM, 600) + INDEX_ROW.gap;
        const afterOf = (parts: number) =>
          line.after
            .slice(0, parts)
            .reduce(
              (total, part) => total + INDEX_ROW.gap + measure(part.words, MARK_TEXT_REM, 500),
              0
            );
        const room = box === undefined ? 0 : box.width - INDEX_ROW.margins - INDEX_ROW.padding;
        const cutWith = (parts: number) =>
          box === undefined
            ? undefined
            : oneLineCut({
                after: afterOf(parts),
                before,
                room,
                text: words,
                widthOf: (text) => measure(references.named(text), ROW_TEXT_REM),
              });
        const whole = drawnLine(firstLineOf(words));
        // Whether the words stand on the line beside `parts` parts whole, or keep their room.
        const keeps = (cut: OneLineCut, parts: number) =>
          !cut.under &&
          !cut.wraps &&
          (drawnLine(cut) === whole || room - before - afterOf(parts) >= INDEX_ROW.words);
        let parts = line.after.length;
        let cut = cutWith(parts);
        while (cut !== undefined && parts > 0 && !keeps(cut, parts)) {
          parts -= 1;
          cut = cutWith(parts);
        }
        const cutLine = cut ?? { ...firstLineOf(words), under: false, wraps: false };
        return {
          after: line.after.slice(0, parts),
          line,
          under: cutLine.under || cutLine.wraps,
          words: references.named(drawnLine(cutLine)),
        };
      }),
    [box, lineNames, lines]
  );
  return (
    <section className="flex min-w-0 shrink-0 flex-col pb-2" data-contents-section="index">
      <SectionLine label={heading} onToggle={toggle} open={open} />
      <div className="flex min-w-0 flex-col" hidden={!open} ref={list}>
        {drawn.map(({ after, line, under, words }) => (
          <a
            className={`mx-1.5 flex min-w-0 items-center ${pageListLine} ${
              under ? "flex-wrap gap-x-1.5" : "gap-1.5"
            } rounded-md px-2.5 text-sm leading-5 whitespace-nowrap ${pageInkText} ${focusVisibleRing}`}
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
              <span className="shrink-0 font-semibold" {...authorText}>
                {line.lead}
              </span>
            )}
            <span
              className={`min-w-0 ${
                under ? "order-last basis-full whitespace-normal break-words" : "flex-1"
              }`}
              data-contents-line=""
              {...authorText}
            >
              {words}
            </span>
            {after.map((part) => (
              <span
                className={`shrink-0 text-xs leading-5 font-medium ${part.tone ?? pageQuietText}`}
                key={part.key}
                {...pageChrome}
              >
                {part.words}
              </span>
            ))}
          </a>
        ))}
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
