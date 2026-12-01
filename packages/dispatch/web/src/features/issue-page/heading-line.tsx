import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../api/issue-cache";
import {
  focusVisibleRing,
  pageControlHeight,
  pageControlHitArea,
  pageInkText,
  pageLineBorder,
  pagePaperBg,
  pageQuietText,
} from "../../theme/classes";
import { OUTLINE_CONTROL_ATTRIBUTE, PAGE_INSET, PANE_WIDTHS, usePane } from "./contents-frame";
import { entryAtOrBefore } from "./current-point";
import { drawnLine, firstLineOf } from "./first-line";
import { type HeadingGroups, type HeadingWords, useOfferedHeadings } from "./heading-groups";
import { issueAddress } from "./issue-address";
import { lineWordsRaw, type TreeNode } from "./issue-tree";
import { NodeGlyph } from "./NodeGlyph";
import { oneLineCut, referenceStandIns, useIssueNames, useOneLineBox } from "./one-line";
import { useOutlineReads } from "./outline-reads";
import { authorText, pageChrome } from "./page-structure";
import {
  CONTROL_LABELS,
  GLYPH_TOKENS,
  NODE_TYPE_NAMES,
  sentenceCase,
  VERIFICATION_WORDS,
} from "./page-words";
import { presetView } from "./presets";
import type { SlotProps } from "./slot-props";
import { specSummary } from "./spec-summary";
import {
  type FilterShown,
  FilterShownWords,
  filterShown,
  useOfferedFilter,
  useStateOn,
} from "./view-row-tools";

/**
 * The heading line (design part 5): one line under the view row, which stays at the top of the
 * screen with it, and names the group whose rows are at the top of the column once that group's
 * own first line has scrolled under the row, so the screen always says where it is. At a cold
 * load the first group's first line stands in its own place, and no line repeats it. As the next
 * group's first line comes up under the line, it pushes the line up under the row, and takes its
 * place. Its press brings the group's entry into the Contents pane's view, or opens the Outline
 * sheet at it (`bringEntry`).
 *
 * Each view gives it its groups (`useOfferHeadings`, `HeadingGroups`): Spec its statements,
 * Verification its statements' groups and the checks that serve none, Decisions its parts; and
 * Conversation its first-level nodes, which the line reads off the outline the page draws
 * (`useConversationHeadings`). The later view tasks give it the groups they draw.
 */

/** The group the heading line names now, and how far it is pushed up under the view row. */
export interface HeadingAt {
  readonly id: string;
  /** How far the line stands above its place, in pixels, 0 or less: as far as the next group's
   *  first line has come up under it. */
  readonly push: number;
}

/** How far a group's first line may stand below the row's edge and still count as under it:
 *  each box is laid out to a fraction of a pixel. */
const EDGE_ROUNDING = 1;

/**
 * Which group the heading line names (`HeadingAt`), of `count` groups' first lines in reading
 * order, each at `topAt(index)` in the window and starting group `idAt(index)`: the last whose
 * first line stands at or above `edge`, the view row's lower edge, which is the group whose rows
 * are at the top of the column; undefined where none does, as at a cold load, where the first
 * group's first line stands in its own place under the row. The next group's first line pushes
 * the line, `height` tall, up by as far as it has come up under it. The tops rise in reading
 * order, so the group is found by halves, reading few of them.
 */
export function headingAt({
  count,
  edge,
  height,
  idAt,
  topAt,
}: {
  count: number;
  edge: number;
  height: number;
  idAt: (index: number) => string | undefined;
  topAt: (index: number) => number;
}): HeadingAt | undefined {
  let found = -1;
  let low = 0;
  let high = count - 1;
  while (low <= high) {
    const middle = Math.floor((low + high) / 2);
    if (topAt(middle) <= edge + EDGE_ROUNDING) {
      found = middle;
      low = middle + 1;
    } else {
      high = middle - 1;
    }
  }
  const id = found < 0 ? undefined : idAt(found);
  if (id === undefined) return undefined;
  for (let next = found + 1; next < count; next += 1) {
    if (idAt(next) === id) continue;
    return { id, push: Math.min(0, topAt(next) - edge - height) };
  }
  return { id, push: 0 };
}

/** What holds group heads that are no part of the content column: the Contents pane. */
const NOT_THE_COLUMN = '[data-testid="issue-contents"]';

/** Conversation's groups, its first-level nodes: the outline's rows of the first level. */
const CONVERSATION_HEADS = `[role="tree"][aria-label="${CONTROL_LABELS.tree}"] [data-node-row][aria-level="1"]`;

/** Conversation's groups (design part 5.1): the first-level nodes of the outline the page draws
 *  under it, as the Conversation view leaves the tree with the words filter, each named by its
 *  kind's shape and its first line, or its kind's word where it has no words. Undefined where
 *  Conversation is not on (`on`). */
function useConversationHeadings(
  { issue, route }: SlotProps,
  on: boolean
): HeadingGroups | undefined {
  const { hash, search } = useLocation();
  const specSlug = primarySpec(issue)?.slug ?? "";
  const { filter } = issueAddress(route, search, hash, specSlug);
  const { root } = useOutlineReads(issue);
  return useMemo(() => {
    if (!on) return undefined;
    const summary = specSummary(root, specSlug);
    const view = presetView(root, "conversation", filter, undefined, summary?.id).root;
    return {
      heads: CONVERSATION_HEADS,
      idOf: (head) => head.dataset.nodeId,
      words: new Map(
        view.children.map((node): [string, HeadingWords] => [node.id, nodeWords(node)])
      ),
    };
  }, [filter, on, root, specSlug]);
}

/** A first-level node as the heading line names it: its kind's shape and its first line, or its
 *  kind's word where it has no words. */
function nodeWords(node: TreeNode): HeadingWords {
  const words = lineWordsRaw(node);
  const mark = { token: GLYPH_TOKENS.types[node.type] };
  return words === ""
    ? { counts: [], mark, pageWords: true, words: sentenceCase(NODE_TYPE_NAMES[node.type]) }
    : { counts: [], mark, words };
}

/** How many frames the press waits for the Outline sheet to open and take the focus before it
 *  brings the entry into its view. */
const OPENING_FRAMES = 30;

/** The entries of the pane and the sheet: an index entry by its group's id, a Contents entry by
 *  its node's. */
const ENTRIES = "[data-index-entry], [data-contents-entry]";

/** Scrolls `scroller`, the pane or the sheet, so `entry` stands in the middle of what it shows,
 *  clear of its head and its sticking section heading, setting its own scroll alone, so the page
 *  under it does not move. */
function centre(scroller: HTMLElement, entry: HTMLElement): void {
  const box = scroller.getBoundingClientRect();
  const line = entry.getBoundingClientRect();
  scroller.scrollTop += line.top - box.top - (scroller.clientHeight - line.height) / 2;
}

/**
 * The press of the heading line (design parts 5 and 5.1): it brings the entry of group `id` into
 * the Contents pane's view where the pane stands, and everywhere else opens the Outline sheet, as
 * the Outline control's press does, and brings the entry into the sheet's view with the focus on
 * it, once the sheet has opened and taken the focus. The entry is the view's index line of the
 * group, and in Conversation, whose index is Contents, the nearest Contents entry at or before the
 * group's node in the outline's order (`current-point.ts`'s `entryAtOrBefore`, the rule the
 * current mark stands by).
 */
function bringEntry(id: string, root: TreeNode): void {
  const entryIn = (scroller: HTMLElement): HTMLElement | null => {
    const index = scroller.querySelector<HTMLElement>(`[data-index-entry="${CSS.escape(id)}"]`);
    if (index !== null) return index;
    const contents = new Map(
      [...scroller.querySelectorAll<HTMLElement>("[data-contents-entry]")].map((entry) => [
        entry.dataset.contentsEntry ?? "",
        entry,
      ])
    );
    const nearest = entryAtOrBefore(root, new Set(contents.keys()), id);
    return nearest === undefined ? null : (contents.get(nearest) ?? null);
  };
  const pane = document.querySelector<HTMLElement>(NOT_THE_COLUMN);
  if (pane !== null) {
    const entry = entryIn(pane);
    if (entry !== null) centre(pane, entry);
    return;
  }
  document.querySelector<HTMLElement>(`[${OUTLINE_CONTROL_ATTRIBUTE}]`)?.click();
  const opened = (left: number) => {
    const sheet = document.querySelector<HTMLElement>('[data-testid="issue-outline-sheet"]');
    if (sheet?.contains(document.activeElement) !== true || sheet.querySelector(ENTRIES) === null) {
      if (left > 0) requestAnimationFrame(() => opened(left - 1));
      return;
    }
    const entry = entryIn(sheet);
    if (entry === null) return;
    centre(sheet, entry);
    entry.focus({ preventScroll: true });
  };
  requestAnimationFrame(() => opened(OPENING_FRAMES));
}

/** The pixels the line spends beside its parts: the press's side padding, and the gap between
 *  two parts. */
const LINE_ROW = { gap: 6, padding: 8 };
/** The shape's width. */
const MARK_WIDTH = 12;
/** The type of what the line names and of its counts, in `rem`: 14 and 12 px. */
const WORDS_REM = 0.875;
const COUNTS_REM = 0.75;

/** The filter's words as the line measures them, one run of text. */
function shownText(shown: FilterShown): string {
  return `${shown.count} ${VERIFICATION_WORDS.of} ${shown.total}${shown.unit === undefined ? "" : ` ${shown.unit}`}: ${shown.word}`;
}

/**
 * The heading line, drawn under the view row by its slot (`slots/view-row.tsx`), across the
 * content column alone: beside the Contents pane where it stands, so it covers no part of the
 * pane. It hangs from the row's lower edge and takes no room of the page's, so the rows under it
 * do not move as it comes and goes; a group's first line passing under the row is what brings it
 * (`headingAt`), read again on every scroll, every resize and every change of the page's rows.
 */
export function HeadingLine(props: SlotProps): ReactNode {
  const { issue, route } = props;
  const { hash, search } = useLocation();
  const { preset } = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const { root } = useOutlineReads(issue);
  const conversation = useConversationHeadings(props, preset === "conversation");
  const views = useOfferedHeadings();
  const groups = preset === "conversation" ? conversation : views;
  const shown = filterShown(useOfferedFilter(), useStateOn());
  const pane = usePane();
  const lineNames = useIssueNames(issue.key);
  const hanger = useRef<HTMLDivElement>(null);
  const measure = useRef<HTMLDivElement>(null);
  const box = useOneLineBox(measure);
  const [at, setAt] = useState<HeadingAt | undefined>(undefined);
  useLayoutEffect(() => {
    const page = hanger.current?.closest("[data-issue-page]");
    if (groups === undefined || page === null || page === undefined) {
      setAt(undefined);
      return;
    }
    let heads: readonly HTMLElement[] = [];
    let stale = true;
    let frame = 0;
    const read = () => {
      frame = 0;
      const hung = hanger.current;
      if (hung === null) return;
      if (stale) {
        heads = [...page.querySelectorAll<HTMLElement>(groups.heads)].filter(
          (head) => head.closest(NOT_THE_COLUMN) === null
        );
        stale = false;
      }
      const next = headingAt({
        count: heads.length,
        edge: hung.getBoundingClientRect().top,
        height: hung.querySelector("[data-heading-line]")?.getBoundingClientRect().height ?? 0,
        idAt: (index) => {
          const head = heads[index];
          return head === undefined ? undefined : groups.idOf(head);
        },
        topAt: (index) => heads[index]?.getBoundingClientRect().top ?? Number.POSITIVE_INFINITY,
      });
      setAt((held) => (held?.id === next?.id && held?.push === next?.push ? held : next));
    };
    const later = () => {
      if (frame === 0) frame = requestAnimationFrame(read);
    };
    const changed = () => {
      stale = true;
      later();
    };
    const rows = new MutationObserver(changed);
    rows.observe(page, { childList: true, subtree: true });
    window.addEventListener("scroll", later, { passive: true });
    window.addEventListener("resize", later);
    read();
    return () => {
      cancelAnimationFrame(frame);
      rows.disconnect();
      window.removeEventListener("scroll", later);
      window.removeEventListener("resize", later);
    };
  }, [groups]);
  const words = at === undefined ? undefined : groups?.words.get(at.id);
  // What the line draws of its parts on its one line: its counts, or the filter's words where a
  // state is on, where they fit beside the whole of what it names; else what it names alone, cut
  // at a word where even that does not fit.
  const drawn = useMemo(() => {
    if (words === undefined) return undefined;
    const references = referenceStandIns(lineNames);
    const text = words.pageWords === true ? words.words : references.standIn(words.words);
    const named = (line: string) => (words.pageWords === true ? line : references.named(line));
    const whole = drawnLine(firstLineOf(text));
    if (box === undefined) return { after: true, line: named(whole) };
    const widthOf = (part: string, rem: number, weight?: number) => box.widthOf(part, rem, weight);
    const before =
      (words.mark === undefined ? 0 : MARK_WIDTH + LINE_ROW.gap) +
      (words.lead === undefined ? 0 : widthOf(words.lead, WORDS_REM, 600) + LINE_ROW.gap);
    const after =
      shown === undefined
        ? words.counts.reduce(
            (sum, part) => sum + LINE_ROW.gap + widthOf(part.words, COUNTS_REM, 500),
            0
          )
        : LINE_ROW.gap + widthOf(shownText(shown), COUNTS_REM, 500);
    const room = box.width - LINE_ROW.padding;
    const cutAt = (parts: number) =>
      oneLineCut({
        after: parts,
        before,
        room,
        text,
        widthOf: (line) => widthOf(named(line), WORDS_REM),
      });
    const beside = cutAt(after);
    if (!beside.under && drawnLine(beside) === whole) return { after: true, line: named(whole) };
    return { after: false, line: named(drawnLine(cutAt(0))) };
  }, [box, lineNames, shown, words]);
  return (
    <div
      className="absolute inset-x-0 top-full -mt-px overflow-hidden"
      ref={hanger}
      style={{ left: pane.stands ? pane.width + PANE_WIDTHS.gap : 0 }}
    >
      {/* What the line's parts are measured against: its own width inside the page's inset,
          whether a line is drawn or not. */}
      <div className={PAGE_INSET}>
        <div className="w-full" ref={measure} />
      </div>
      {at === undefined || words === undefined || drawn === undefined ? null : (
        <div
          className={`border-b py-1 ${PAGE_INSET} ${pageLineBorder} ${pagePaperBg}`}
          data-heading-line={at.id}
          style={at.push < 0 ? { transform: `translateY(${at.push}px)` } : undefined}
        >
          <button
            className={`flex w-full min-w-0 items-center gap-1.5 rounded-md px-1 text-left text-sm leading-5 whitespace-nowrap ${pageControlHeight} ${pageControlHitArea} ${pageInkText} ${focusVisibleRing}`}
            data-heading-press=""
            onClick={() => bringEntry(at.id, root)}
            type="button"
          >
            {words.mark === undefined ? null : (
              <span aria-hidden="true" className="inline-flex shrink-0">
                <NodeGlyph
                  className={`size-3 ${words.mark.tone ?? pageQuietText}`}
                  token={words.mark.token}
                />
              </span>
            )}
            {words.lead === undefined ? null : (
              <span className="shrink-0 font-semibold" {...authorText}>
                {words.lead}
              </span>
            )}
            <span
              className="min-w-0 flex-1"
              {...(words.pageWords === true ? pageChrome : authorText)}
            >
              {drawn.line}
            </span>
            {!drawn.after ? null : shown === undefined ? (
              words.counts.map((part) => (
                <span
                  className={`shrink-0 text-xs leading-5 font-medium ${part.tone ?? pageQuietText}`}
                  key={part.key}
                  {...pageChrome}
                >
                  {part.words}
                </span>
              ))
            ) : (
              <span className={`shrink-0 text-xs leading-5 font-medium ${pageQuietText}`}>
                <FilterShownWords shown={shown} />
              </span>
            )}
          </button>
        </div>
      )}
    </div>
  );
}
