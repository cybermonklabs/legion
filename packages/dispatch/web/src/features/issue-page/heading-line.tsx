import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";

import { pageControlHeight, pageControlHitArea, pagePaperBg } from "../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageLineBorder,
  pageQuietText,
} from "../../theme/shell-classes";
import { OUTLINE_CONTROL_ATTRIBUTE, PAGE_INSET, PANE_WIDTHS, usePane } from "./contents-frame";
import { entryAtOrBefore } from "./current-point";
import { type HeadingGroups, publishHeadingGroup, useOfferedHeadings } from "./heading-groups";
import { CONTENTS_ENTRIES, CONTENTS_PANE, OUTLINE_SHEET } from "./IssueContents";
import { HEADING_LINE_HEIGHT_PROPERTY, publishHeadingHeads } from "./identity-block";
import type { TreeNode } from "./issue-tree";
import { NodeGlyph } from "./NodeGlyph";
import { EDITOR_BOX_ATTRIBUTE } from "./node-caret";
import { headingLineCut, statedLine, useIssueNames, useOneLineBox } from "./one-line";
import { authorText, pageChrome } from "./page-structure";
import type { SlotProps } from "./slot-props";
import { COUNT_SEPARATOR, CountsRun } from "./stated-parts";

/**
 * The heading line (design part 5): one line under the view row, which stays at the top of the
 * screen with it, and names the group whose rows are at the top of the column once that group's
 * own first line has scrolled under the row, so the screen always says where it is. At a cold
 * load the first group's first line stands in its own place, and no line repeats it. As the next
 * group's first line comes up under the line, it pushes the line up under the row, and takes its
 * place. Its press brings the group's entry into the Contents pane's view, or opens the Outline
 * sheet at it (`bringEntry`). The group it names is published (`heading-groups.ts`'s
 * `useHeadingGroup`): under a view with an index, its index line is the reader's place, which the
 * pane and the sheet mark and open at (the architect's ruling 1).
 *
 * Each view gives it its groups (`useOfferHeadings`, `HeadingGroups`): Spec its statements,
 * Verification its statements' groups and the checks that serve none, Decisions its parts,
 * Conversation its first-level nodes, which the outline offers (`IssueTree.tsx`,
 * `conversationHeadings`), and Plan's Steps its steps (`PlanFilterBody.tsx`).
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
 * Where the view row's foot is, and how far above it the line `hanger` hangs. The foot is the
 * row's own lower edge, the place a group brought to the top of the column stands
 * (`placeInView` under the page's `scroll-padding-top`, which the page keeps equal to the band's
 * height, `identity-block.ts`), so a group landed there is the group the line names. The hanger
 * is not at that edge: it hangs from the row's padding box, which ends above the row's 1 px rule,
 * and stands 1 px over it (`-mt-px`), so it begins 2 px above the foot. Read from the hanger
 * alone, the edge named no group whose first line stood at the foot, 2 px under it, which is
 * where a press on a part's link in Decisions' header, and on a line of a view's index, leaves a
 * group.
 */
export function lineFoot(hanger: HTMLElement): { readonly foot: number; readonly hang: number } {
  const foot = (hanger.parentElement ?? hanger).getBoundingClientRect().bottom;
  return { foot, hang: Math.max(0, foot - hanger.getBoundingClientRect().top) };
}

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

/** The box a row's editor draws its document in (`StagedDocument.tsx`'s `EditorBox`). */
const EDITOR_BOX = `[${EDITOR_BOX_ATTRIBUTE}]`;

/**
 * Whether any of `records`, the changes the page's rows saw, can change which elements are the
 * heads of the groups (`HeadingGroups.heads`), so that the page is searched for them again. A
 * change inside the Contents pane cannot: the pane holds no head of the content column. Nor can
 * one inside the box of a row's editor: the editor draws its document there, block by block as
 * it builds a long one (`@legion/proof-editor`'s `progressive-build.ts`), and no view's head is
 * drawn in that document - each is a row, statement or group the page itself draws
 * (`heads` of `heading-groups.ts`, `SpecFilterBody.tsx`, `PlanFilterBody.tsx`,
 * `VerificationFilterBody.tsx`, `DecisionsFilterBody.tsx`). A search of the whole page after each
 * batch of blocks read every element of it, a frame at a time. Where the heads stand is read
 * again after such a change as after any other, since the box grows with the blocks and moves
 * the rows below it.
 */
export function changesHeads(records: readonly Pick<MutationRecord, "target">[]): boolean {
  let previous: Node | undefined;
  for (const { target } of records) {
    // A batch is many records of one parent.
    if (target === previous) continue;
    previous = target;
    if (
      !(target instanceof Element) ||
      (target.closest(CONTENTS_PANE) === null && target.closest(EDITOR_BOX) === null)
    ) {
      return true;
    }
  }
  return false;
}

/** How many frames the press waits for the Outline sheet to open and take the focus before it
 *  brings the entry into its view. */
const OPENING_FRAMES = 30;

/** Scrolls `scroller`, the pane or the sheet, so `entry` stands in the middle of what it shows,
 *  clear of its head and its sticking section heading, setting its own scroll alone, so the page
 *  under it does not move. */
function centre(scroller: HTMLElement, entry: HTMLElement): void {
  const box = scroller.getBoundingClientRect();
  const line = entry.getBoundingClientRect();
  // The pane's or the sheet's own scroll box, not the page: the entry centred in it.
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
  const pane = document.querySelector<HTMLElement>(CONTENTS_PANE);
  if (pane !== null) {
    const entry = entryIn(pane);
    if (entry !== null) centre(pane, entry);
    return;
  }
  // The sheet gives the focus back to what held it as it opened, and part 3.3 closes it with the
  // focus on the Outline control, whatever opened it: so the control holds the focus as the press
  // opens the sheet, as the reader's own press on it would. A row given the focus back instead,
  // off the screen at the page's middle, scrolled the page to it as the sheet closed.
  const control = document.querySelector<HTMLElement>(`[${OUTLINE_CONTROL_ATTRIBUTE}]`);
  control?.focus({ preventScroll: true });
  control?.click();
  const opened = (left: number) => {
    const sheet = document.querySelector<HTMLElement>(OUTLINE_SHEET);
    if (
      sheet?.contains(document.activeElement) !== true ||
      sheet.querySelector(CONTENTS_ENTRIES) === null
    ) {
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

/** The pixels the line spends on its sides: the press's side padding. */
const LINE_PADDING = 8;

/** The line's box above and below its press: its rule at its foot, and 4 px above and below its
 *  press, 8 px above it by touch. */
const LINE_BOX = "border-b py-1 any-pointer-coarse:pt-2";

/**
 * The heading line, drawn under the view row by its slot (`slots/view-row.tsx`), across the
 * content column alone: beside the Contents pane where it stands, so it covers no part of the
 * pane. It hangs from the row's lower edge and takes no room of the page's, so the rows under it
 * do not move as it comes and goes; a group's first line passing under the row is what brings it
 * (`headingAt`), read again on every scroll, every resize and every change of the page's rows.
 *
 * By touch its press stands 8 px under the row's edge, as two controls one above the other stand
 * (design part 4): from 1280 px the row's toggles end at that edge, and their 44 px hit areas,
 * which the row draws over the line (`IssuePresets.tsx`), reach 4 px under it, where the press's
 * own begins. `root` is the page's tree, which the view row's slot holds and the press reads.
 */
export function HeadingLine({
  issue,
  root,
}: {
  readonly issue: SlotProps["issue"];
  readonly root: TreeNode;
}): ReactNode {
  const groups = useOfferedHeadings();
  const pane = usePane();
  const lineNames = useIssueNames(issue.key);
  const hanger = useRef<HTMLDivElement>(null);
  const measure = useRef<HTMLDivElement>(null);
  const sizer = useRef<HTMLDivElement>(null);
  const box = useOneLineBox(measure);
  // How far the line reaches below the band whether it is drawn or not
  // (`HEADING_LINE_HEIGHT_PROPERTY`), so the page's one rule places a row clear of it
  // (`identity-block.ts`'s `bringOnScreen`): the sizer's box, drawn as the line is, less the
  // pixel the line stands over the row's lower edge (`-mt-px`).
  useLayoutEffect(() => {
    const drawn = sizer.current;
    if (drawn === null) return;
    const root = document.documentElement;
    const publish = () => {
      const height = Math.max(0, Math.round(drawn.getBoundingClientRect().height) - 1);
      root.style.setProperty(HEADING_LINE_HEIGHT_PROPERTY, `${height}px`);
    };
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(publish);
    sizes?.observe(drawn);
    publish();
    return () => {
      sizes?.disconnect();
      root.style.removeProperty(HEADING_LINE_HEIGHT_PROPERTY);
    };
  }, []);
  const [at, setAt] = useState<HeadingAt | undefined>(undefined);
  // The groups the watch's callbacks read, held so that a view handing over new groups with the
  // same heads - its decisions, asks or names read again - reads the heads and the line again
  // without setting the watch up anew; and the groups the last reading read.
  const offered = useRef(groups);
  offered.current = groups;
  const readWith = useRef<HeadingGroups | undefined>(undefined);
  const reread = useRef<(() => void) | undefined>(undefined);
  const heads = groups?.heads;
  useLayoutEffect(() => {
    const page = hanger.current?.closest("[data-issue-page]");
    if (heads === undefined || page === null || page === undefined) {
      setAt(undefined);
      publishHeadingGroup(undefined);
      publishHeadingHeads(undefined);
      return;
    }
    publishHeadingHeads(heads);
    let found: readonly HTMLElement[] = [];
    let stale = true;
    let frame = 0;
    const read = () => {
      frame = 0;
      const hung = hanger.current;
      if (hung === null) return;
      readWith.current = offered.current;
      if (stale) {
        // The pane holds no group head of the content column.
        found = [...page.querySelectorAll<HTMLElement>(heads)].filter(
          (head) => head.closest(CONTENTS_PANE) === null
        );
        stale = false;
      }
      // The line reaches its height less what it hangs above the foot below the foot.
      const { foot, hang } = lineFoot(hung);
      const line = hung.querySelector("[data-heading-line]")?.getBoundingClientRect().height ?? 0;
      const next = headingAt({
        count: found.length,
        edge: foot,
        height: line === 0 ? 0 : Math.max(0, line - hang),
        idAt: (index) => {
          const head = found[index];
          return head === undefined ? undefined : offered.current?.idOf(head);
        },
        topAt: (index) => found[index]?.getBoundingClientRect().top ?? Number.POSITIVE_INFINITY,
      });
      setAt((held) => (held?.id === next?.id && held?.push === next?.push ? held : next));
      publishHeadingGroup(next?.id);
    };
    const later = () => {
      if (frame === 0) frame = requestAnimationFrame(read);
    };
    // A change inside the pane changes no head of the column, and no place of one; a change
    // inside a row's editor box changes no head either (`changesHeads`).
    const rows = new MutationObserver((records) => {
      if (changesHeads(records)) {
        stale = true;
        later();
      }
    });
    rows.observe(page, { childList: true, subtree: true });
    window.addEventListener("scroll", later, { passive: true });
    window.addEventListener("resize", later);
    reread.current = () => {
      cancelAnimationFrame(frame);
      stale = true;
      read();
    };
    // The first reading is made in the next frame, after every write of this commit: made here
    // it measured the line and the heads with the rows of a long conversation just inserted, the
    // browser calculated the page's style and laid it out for it (about 60 ms of the first
    // draw), and every later write of the commit made it do both again. The groups it reads are
    // the ones held now (`readWith`), so the effect below reads nothing more.
    readWith.current = offered.current;
    later();
    return () => {
      cancelAnimationFrame(frame);
      rows.disconnect();
      window.removeEventListener("scroll", later);
      window.removeEventListener("resize", later);
      reread.current = undefined;
      publishHeadingGroup(undefined);
      publishHeadingHeads(undefined);
    };
  }, [heads]);
  // New groups with the same heads: the heads and the line are read again in this commit.
  useLayoutEffect(() => {
    if (groups !== readWith.current) reread.current?.();
  }, [groups]);
  const words = at === undefined ? undefined : groups?.words.get(at.id);
  // What the line draws of its parts on its one line. A Verification statement's line says its
  // counts before what it names, each whole, and gives them way from the end to leave what it
  // names a third of the line (`statedLine`); every other line draws its counts where they fit
  // beside the whole of what it names, else what it names alone, cut at a word where even that
  // does not fit (design part 5). No line repeats the Filter's words (the architect's ruling 8).
  const drawn = useMemo(() => {
    if (words === undefined) return undefined;
    const common = {
      box,
      lead: words.lead,
      lineNames,
      marked: words.mark !== undefined,
      padding: LINE_PADDING,
      pageWords: words.pageWords === true,
      words: words.words,
    };
    if (words.stated === true) {
      const stated = statedLine({
        ...common,
        parts: words.counts,
        separator: COUNT_SEPARATOR,
      });
      return { counts: stated.parts, line: stated.line };
    }
    const cut = headingLineCut({ ...common, parts: words.counts.map((part) => part.words) });
    return { counts: cut.after ? words.counts.length : 0, line: cut.line };
  }, [box, lineNames, words]);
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
      {/* How tall the line is drawn, whether it is drawn or not: a box of its own, laid out as
          the line is and never painted, which the hanger's overflow clips away. */}
      <div
        aria-hidden="true"
        className={`invisible absolute inset-x-0 top-0 ${LINE_BOX}`}
        ref={sizer}
      >
        <div className={pageControlHeight} />
      </div>
      {at === undefined || words === undefined || drawn === undefined ? null : (
        <div
          className={`${LINE_BOX} ${PAGE_INSET} ${pageLineBorder} ${pagePaperBg}`}
          data-heading-line={at.id}
          style={at.push < 0 ? { transform: `translateY(${at.push}px)` } : undefined}
        >
          <button
            className={`flex w-full min-w-0 items-center gap-1.5 rounded-md px-1 text-left text-sm leading-5 whitespace-nowrap ${pageControlHeight} ${pageControlHitArea} ${pageInkText} ${focusVisibleRing}`}
            data-heading-press=""
            onClick={() => bringEntry(at.id, root)}
            // The press leaves the focus where it is, as a check's line of earlier results does:
            // it scrolls the pane alone, or opens the sheet, which takes the focus itself. The
            // focus a press put on the line left the outline's row, which lets go of its body and
            // acts as the focus leaves the tree (`IssueTree.tsx`'s `useReleaseFocus`), so the page
            // under the line grew shorter by them and scrolled 84 px with a mouse and 150 px by
            // touch (design part 5.1: the press opens the sheet, or scrolls the pane, and nothing
            // else).
            onMouseDown={(event) => event.preventDefault()}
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
            {words.stated === true && words.counts.length > 0 ? (
              <span
                className={`shrink-0 text-xs leading-5 font-medium whitespace-nowrap ${pageQuietText}`}
                data-heading-counts=""
              >
                <CountsRun
                  drawn={drawn.counts}
                  parts={words.counts.map((part) => ({
                    key: part.key,
                    node: <span {...pageChrome}>{part.words}</span>,
                    ...(part.tone === undefined ? {} : { tone: part.tone }),
                  }))}
                />
              </span>
            ) : null}
            <span
              className="min-w-0 flex-1"
              data-heading-words=""
              {...(words.pageWords === true ? pageChrome : authorText)}
            >
              {drawn.line}
            </span>
            {words.stated === true
              ? null
              : words.counts.slice(0, drawn.counts).map((part) => (
                  <span
                    className={`shrink-0 text-xs leading-5 font-medium ${part.tone ?? pageQuietText}`}
                    key={part.key}
                    {...pageChrome}
                  >
                    {part.words}
                  </span>
                ))}
          </button>
        </div>
      )}
    </div>
  );
}
