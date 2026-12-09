import { useQuery } from "@tanstack/react-query";
import {
  type ContextType,
  memo,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { createPortal } from "react-dom";
import {
  type Location,
  UNSAFE_LocationContext,
  UNSAFE_RouteContext,
  useLocation,
  useNavigationType,
} from "react-router-dom";

import { primarySpec } from "../../api/issue-cache";
import { whoAmIQuery } from "../../api/queries";
import { ISSUE_LAYER_MARK } from "../../components/issue-layer";
import {
  detailsBackdrop25,
  pageControlHeight,
  pageControlHitArea,
  pageHairBorder,
  pagePaneBg,
  pagePaperBg,
} from "../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageLineBorder,
  pageMutedText,
} from "../../theme/shell-classes";
import type { IssueRoute } from "../refs/page-routes";
import { NO_HOVER_PREVIEW_ATTRIBUTE } from "../refs/ref-preview-card";
import { EVENT_FRESH } from "../refs/reference-target";
import { useDialog, useMediaQuery } from "../shell/useDialog";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { ContentsChosen } from "./contents-chosen";
import {
  CONTENTS_HEAD_ATTRIBUTE,
  CONTENTS_HEAD_LINE,
  CONTENTS_SCROLLER_ATTRIBUTE,
  PLACE_LINE,
} from "./IssueContents";
import { rowLayerControl } from "./IssuePresets";
import { briefCounts, IssueThreeThings } from "./IssueThreeThings";
import { FILTER_ROW_ATTRIBUTE } from "./identity-block";
import { issueAddress } from "./issue-address";
import { DETAILS_ATTRIBUTE, useMarginDrawer } from "./margin-slot";
import { useIssueNames } from "./one-line";
import { useOutlineReads } from "./outline-reads";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS, type Preset } from "./page-words";
import { PaneShown, usePaneShownSignal } from "./pane-shown";
import { isFilter } from "./presets";
import { abortOnReaderAct } from "./reader-acts";
import { CONTENTS_PANE } from "./reader-place-node";
import type { SlotProps } from "./slot-props";
import { ContentsSentences, ContentsSlot } from "./slots/contents";
import { useFirstFrame } from "./slots/first-frame";
import { useFollowing } from "./slots/following";
import { specSummary } from "./spec-summary";

/** The width the Contents pane may stand beside the content column from (R8, R14, design part
 *  3): 1024 px, in `rem` so it switches with Tailwind's `lg:` at any default font size. */
const CONTENTS_PANE_QUERY = "(min-width: 64rem)";

/** The page's inset from the edges of its column, the prototype's: 28 px from the phone's width
 *  up, 14 px below it. The view row takes it, and so does the frame around the box every view
 *  draws its content in (`IssueOutlinePage.tsx`), so the Contents pane stands inside it too. */
export const PAGE_INSET = "px-3.5 md:px-7";

/**
 * The frame's widths from 1024 px (design part 3), in CSS pixels: the pane is `share` of the
 * window, at least `least` and at most `most`, and `least` while Details is open; it stands
 * while the content column beside it keeps at least `column`, reckoned from the window less the
 * navigation rail (`rail`, `IconRail.tsx`), the page's inset at each side (`inset`, `PAGE_INSET`),
 * the room between the pane and the column (`gap`) and Details' width. With Details at its
 * default 384 px that is below 1404 px.
 */
export const PANE_WIDTHS = {
  column: 600,
  gap: 28,
  inset: 28,
  least: 280,
  most: 420,
  rail: 56,
  share: 0.25,
} as const;

/** How the pane stands at a window `window` px wide with Details `details` px wide, 0 where it
 *  is closed: its width, and whether the content column beside it keeps its least width
 *  (`PANE_WIDTHS`). */
export interface PaneFit {
  readonly stands: boolean;
  readonly width: number;
}

export function paneFit(window: number, details: number): PaneFit {
  const { column, gap, inset, least, most, rail, share } = PANE_WIDTHS;
  const width = details > 0 ? least : Math.min(most, Math.max(least, Math.round(window * share)));
  return { stands: window - rail - 2 * inset - width - gap - details >= column, width };
}

/** Whether the view `preset` draws the Contents list (part T's R13, design part 3): the pane
 *  from 1024 px, else the Outline control and its sheet. So Conversation and each filter, the
 *  views whose page holds the outline's read, and neither Dashboard nor Threads, which draw no
 *  outline (root R14). */
export function drawsContents(preset: Preset): boolean {
  return preset === "conversation" || isFilter(preset);
}

/** Details' own box: the drawer, and not the control that opens it, which carries the same
 *  mark. */
const DETAILS_BOX = `aside[${DETAILS_ATTRIBUTE}]`;

/** How the pane stands, which every reader of the frame shares, read once for the page and
 *  replaced only where it stands otherwise or at another width, so a resize that moves neither
 *  draws no reader again. */
let frameFit: PaneFit | undefined;
const widthListeners = new Set<() => void>();
let detailsBox: Element | null = null;
let detailsSizes: ResizeObserver | undefined;

/** How the pane stands at the window's width now and Details' box's, `box`, 0 while it is
 *  closed (`hidden`) or not drawn. */
function measuredFit(box: Element | null): PaneFit {
  return paneFit(
    window.innerWidth,
    box === null ? 0 : Math.round(box.getBoundingClientRect().width)
  );
}

/** Watches Details' box where it has changed - the margin's code loads after the page's first
 *  paint - and answers it. Reads no size, so it makes the browser lay nothing out. */
function watchDetailsBox(): Element | null {
  const box = document.querySelector(DETAILS_BOX);
  if (box !== detailsBox) {
    detailsSizes?.disconnect();
    detailsBox = box;
    detailsSizes = undefined;
    if (box !== null && typeof ResizeObserver !== "undefined") {
      detailsSizes = new ResizeObserver(readFrameWidths);
      detailsSizes.observe(box);
    }
  }
  return box;
}

/** Reads the widths again, watches Details' box where it has changed, and tells every reader
 *  where the pane's fit moved. */
function readFrameWidths(): void {
  const next = measuredFit(watchDetailsBox());
  if (next.stands === frameFit?.stands && next.width === frameFit.width) return;
  frameFit = next;
  for (const listener of widthListeners) listener();
}

/** Adds a reader. The first reads the widths. One that comes while others stand finds them read
 *  and kept current - by the window's resize, and by the observer of Details' box - so it reads
 *  them again only where Details' box is another one: a reading measures Details' box, which
 *  makes the browser lay the whole page out, and the readers that mount in the commit that draws
 *  the rows of a conversation (the Outline control's) did so with every row just inserted. */
function subscribeFrameWidths(listener: () => void): () => void {
  widthListeners.add(listener);
  const first = widthListeners.size === 1;
  if (first) window.addEventListener("resize", readFrameWidths);
  if (first || document.querySelector(DETAILS_BOX) !== detailsBox) readFrameWidths();
  return () => {
    widthListeners.delete(listener);
    if (widthListeners.size > 0) return;
    window.removeEventListener("resize", readFrameWidths);
    detailsSizes?.disconnect();
    detailsSizes = undefined;
    detailsBox = null;
  };
}

function currentFrameFit(): PaneFit {
  frameFit ??= measuredFit(document.querySelector(DETAILS_BOX));
  return frameFit;
}

/** Whether the pane fits beside the content column as the frame reads it now, for a reader that
 *  draws again only when that flips. */
function currentFrameFits(): boolean {
  return currentFrameFit().stands;
}

/** Every caller of `usePaneHidden` mounted now, each told when the stored choice may have
 *  changed, as `choice.ts`'s callers are. */
const hiddenListeners = new Set<() => void>();

function notifyHidden(): void {
  for (const listener of hiddenListeners) listener();
}

/** Adds a caller. While any caller is mounted the window's `storage` event tells them all, which
 *  is how a choice made in another tab of this browser reaches this one. */
function subscribeHidden(listener: () => void): () => void {
  if (hiddenListeners.size === 0) window.addEventListener("storage", notifyHidden);
  hiddenListeners.add(listener);
  return () => {
    hiddenListeners.delete(listener);
    if (hiddenListeners.size === 0) window.removeEventListener("storage", notifyHidden);
  };
}

/** Whether `login` hid the pane: nobody signed in, nothing stored and any other word read as
 *  shown. */
function storedHidden(login: string | undefined): boolean {
  return (
    login !== undefined &&
    window.localStorage.getItem(userPreferenceStorageKey(login, "issue.contents-pane")) === "hidden"
  );
}

/**
 * Whether the reader hid the Contents pane, and the one way to change it: the reader's own
 * preference (`userPreference.ts`'s `issue.contents-pane`), kept in this browser for the
 * signed-in login as `hidden` or `shown`, written by the pane's Hide and by the Outline control's
 * press, read by the pane and the view row (design parts 3, 3.3). Every caller reads one store, a
 * write tells every caller at once, and another tab's write arrives by the `storage` event, as
 * `useUserPreference`'s callers are told (`choice.ts`). It is not `useUserPreference` for three
 * reasons: who is signed in is read as the tree reads it (`EVENT_FRESH`), so the pane drawn later
 * asks for nothing again; a write the browser refuses changes nothing, where that hook throws; and
 * with nobody signed in the pane is shown and a write changes nothing, where that hook still
 * updates the readers in this tab.
 */
export function usePaneHidden(): [boolean, (hidden: boolean) => void] {
  // Read as the tree reads it (`EVENT_FRESH`), so the pane drawn later asks for nothing again.
  const login = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const hidden = useSyncExternalStore(subscribeHidden, () => storedHidden(login));
  const setHidden = useCallback(
    (next: boolean) => {
      if (login === undefined) return;
      try {
        window.localStorage.setItem(
          userPreferenceStorageKey(login, "issue.contents-pane"),
          next ? "hidden" : "shown"
        );
      } catch {
        // The browser kept nothing, so every caller keeps the pane as it stands.
        return;
      }
      notifyHidden();
    },
    [login]
  );
  return [hidden, setHidden];
}

/** Where the Contents pane stands now (`usePane`). */
export interface PaneState {
  /** Whether the pane fits beside the content column: from 1024 px, while the column keeps its
   *  least width with Details' width taken from it (`paneFit`). */
  readonly fits: boolean;
  /** Whether the reader hid it (`usePaneHidden`). */
  readonly hidden: boolean;
  readonly setHidden: (hidden: boolean) => void;
  /** Whether it stands: it fits, and the reader did not hide it. */
  readonly stands: boolean;
  /** Its width where it stands (`paneFit`). */
  readonly width: number;
}

/** The shell opening or closing Details, which the frame's widths are read again at, before the
 *  browser paints. A caller that mounts reads none: the subscription that goes with it reads
 *  them (`subscribeFrameWidths`), where they have not been read. */
function useDetailsToggleRead(): void {
  const detailsOpen = useMarginDrawer()?.open;
  const seen = useRef(detailsOpen);
  useLayoutEffect(() => {
    if (detailsOpen === seen.current) return;
    seen.current = detailsOpen;
    if (detailsOpen !== undefined) readFrameWidths();
  }, [detailsOpen]);
}

/**
 * Where the Contents pane stands on the page now (design part 3): beside the content column from
 * 1024 px (`CONTENTS_PANE_QUERY`), 25 % of the window within 280 and 420 px, 280 px while Details
 * is open, giving way while the column would keep less than 600 px (`paneFit`), and gone where
 * the reader hid it. The window's and Details' widths are read for the whole page once
 * (`readFrameWidths`), again on every resize of either, and when the shell opens or closes
 * Details, before the browser paints; a caller draws again where the pane's fit changes, not at
 * every pixel of a resize.
 */
export function usePane(): PaneState {
  const paned = useMediaQuery(CONTENTS_PANE_QUERY);
  const fit = useSyncExternalStore(subscribeFrameWidths, currentFrameFit);
  useDetailsToggleRead();
  const [hidden, setHidden] = usePaneHidden();
  const fits = paned && fit.stands;
  return { fits, hidden, setHidden, stands: fits && !hidden, width: fit.width };
}

/** Whether the Contents pane stands (`usePane`'s `stands`), for a caller that reads nothing else
 *  of it and so draws again only where that flips: the Spec view's first group and the three
 *  sentences above a view, which the pane holds where it stands. */
export function usePaneStands(): boolean {
  const paned = useMediaQuery(CONTENTS_PANE_QUERY);
  const fits = useSyncExternalStore(subscribeFrameWidths, currentFrameFits);
  useDetailsToggleRead();
  const [hidden] = usePaneHidden();
  return paned && fits && !hidden;
}

/** The marks of the Outline control and of the pane's Hide, each of which takes the focus from
 *  the other as the pane is hidden and shown again: the control the reader pressed goes, and the
 *  one that stands in its place takes the focus, so it is handed on inside the view row's and the
 *  pane's region rather than dropped on the page (decision 645). The heading line presses the
 *  Outline control by its mark to open the sheet at a group's entry (`heading-line.tsx`). */
export const OUTLINE_CONTROL_ATTRIBUTE = "data-outline-control";
const HIDE_ATTRIBUTE = "data-pane-hide";

/** Puts the focus on the element `mark` names once the page has drawn the next frame, where
 *  the control that takes it stands by then. */
function focusNextFrame(mark: string): void {
  requestAnimationFrame(() =>
    document.querySelector<HTMLElement>(`[${mark}]`)?.focus({ preventScroll: true })
  );
}

/** The Contents pane where it stands on the page, for a reader that finds it by a search of the
 *  whole document: its element, else null where no pane is drawn or where the pane is hidden, as
 *  it stays in the document, `inert`, under a view that draws none once it has stood
 *  (`IssueContentsPane`), so such a reader acts on a hidden pane as on no pane. */
export function standingPane(): HTMLElement | null {
  const pane = document.querySelector<HTMLElement>(CONTENTS_PANE);
  return pane === null || pane.inert ? null : pane;
}

/**
 * Puts the focus on the pane's line of the reader's place (`PLACE_LINE`) once the page has drawn
 * the pane, else on its Hide, and keeps it on the line of that place as the place moves, until the
 * reader's first act (`abortOnReaderAct`) or a focus this did not give. The pane takes the focus
 * there only when the reader opens it (the Outline control showing a hidden pane, or Details
 * closing after the pane gave way to it), and never at a load, where the focus is where the view
 * puts it (the architect's answer,
 * dispatch://INFRA-6968/comment/05007e3d-cae8-44c9-9d4e-74adc528a151; root R7). The line already
 * stands in the pane's view, which opens at it and keeps it there (`IssueContents.tsx`'s
 * `useScrollerPlace`).
 *
 * The place can move after that first frame: the pane drawn narrows the content column and takes
 * In short from above the view's first row, so the rows move, and the watch of the reader's place
 * reads the row at the column's top only once the browser has laid them out again
 * (`current-point.ts`'s `useWatchReaderPlace`). Where the row that stood there left the screen,
 * the mark went on to another line and the focus stayed on the one it left (the views rows' third
 * run at 76aa3845). So each move of the mark takes the focus to the line it reaches, while the
 * focus is still where this put it, or fell to the page with a line that went.
 */
export function focusPaneLine(): void {
  const hold = abortOnReaderAct();
  let given: HTMLElement | undefined;
  const give = (line: HTMLElement) => {
    line.focus({ preventScroll: true });
    given = line;
  };
  const frame = requestAnimationFrame(() => {
    const pane = standingPane();
    const first =
      pane?.querySelector<HTMLElement>(PLACE_LINE) ??
      pane?.querySelector<HTMLElement>(`[${HIDE_ATTRIBUTE}]`) ??
      null;
    if (pane === null || first === null) {
      hold.abort();
      return;
    }
    give(first);
    const marks = new MutationObserver(() => {
      if (given?.isConnected === true && document.activeElement !== given) {
        hold.abort();
        return;
      }
      const line = pane.querySelector<HTMLElement>(PLACE_LINE);
      if (line !== null && line !== given) give(line);
    });
    // The mark moves from line to line by these attributes, and a line drawn anew carries it.
    marks.observe(pane, {
      attributeFilter: ["aria-current", "aria-selected"],
      childList: true,
      subtree: true,
    });
    hold.signal.addEventListener("abort", () => marks.disconnect());
  });
  hold.signal.addEventListener("abort", () => cancelAnimationFrame(frame));
}

/** The heading control of the pane's and the sheet's head: Close and Hide, at the page's control
 *  height with its hit area by touch (design part 4). */
const HEAD_CONTROL = `inline-flex shrink-0 items-center rounded-[7px] border px-3 text-sm font-medium ${pageControlHeight} ${pageControlHitArea} ${pageHairBorder} ${pagePaperBg} ${pageMutedText} ${focusVisibleRing}`;

/** The pane's top on the screen, on the pane's own element, which its height is the window
 *  less (`usePaneOnScreen`); until it is read, the band's height stands for it. */
const PANE_TOP_PROPERTY = "--issue-pane-top";

/** Where the pane stands while the view draws it: stuck under the band that stays at the top of
 *  the screen, beside the content column. */
const STANDING_PANE = "sticky top-[var(--issue-identity-height,0px)]";

/** The pane hidden under a view that draws none (`IssueContentsPane`): absolute with no inset, so
 *  it is out of the content column's flow and keeps its place at the frame's left edge and its
 *  width, and the column takes its room; `content-visibility: hidden`, so the browser skips the
 *  rendering of what it holds and keeps its layout and its scroll; and `visibility: hidden`, so
 *  its own box, border and background draw nothing. */
const HIDDEN_PANE = "absolute invisible [content-visibility:hidden]";

/** What stands above the pane and changes its place as it changes size: the header, and the
 *  view row under it. */
const ABOVE_THE_PANE = `[data-issue-header], [${FILTER_ROW_ATTRIBUTE}]`;

/**
 * Keeps the foot of the pane `pane` at the screen's foot while it is drawn (design part 3: the
 * pane stands from under the band that stays at the top of the screen to the screen's foot, and
 * part 3.2's counts of entries it shows). It sticks under that band, but at the page's top it
 * stands under the whole header, lower than the band by the properties line that scrolls away,
 * so a height of the window less the band ran its foot 34 px past the screen's, where its last
 * entries were in its view and not on the screen. So its height is the window less its own top
 * on the screen (`PANE_TOP_PROPERTY`), read again at each scroll and resize of the window and
 * each change of size of what stands above it, and written only where that top moved: past the
 * first screen it stands stuck and moves no more.
 */
function usePaneOnScreen(pane: RefObject<HTMLElement | null>, drawn: boolean): void {
  useLayoutEffect(() => {
    const box = pane.current;
    if (!drawn || box === null) return;
    let held: number | undefined;
    const read = () => {
      const top = Math.max(0, Math.round(box.getBoundingClientRect().top));
      if (top === held) return;
      held = top;
      box.style.setProperty(PANE_TOP_PROPERTY, `${top}px`);
    };
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(read);
    for (const above of document.querySelectorAll(ABOVE_THE_PANE)) sizes?.observe(above);
    window.addEventListener("scroll", read, { passive: true });
    window.addEventListener("resize", read);
    read();
    return () => {
      sizes?.disconnect();
      window.removeEventListener("scroll", read);
      window.removeEventListener("resize", read);
    };
  }, [drawn, pane]);
}

/** The address the Contents pane last stood at: the router's location, the route the page read
 *  from it (`IssueOutlinePage.tsx`'s `parseIssuePath`), and the router's own two contexts as
 *  they stood then, which every reader of the address inside the pane reads (`IssueContentsPane`). */
interface StoodAt {
  readonly location: Location;
  readonly route: IssueRoute;
  /** The router's location context: the location, and how the page came to it. */
  readonly at: ContextType<typeof UNSAFE_LocationContext>;
  /** The router's route context: the routes the page is drawn in, which a move of the router
   *  resolves its address against (`useNavigate`). */
  readonly matched: ContextType<typeof UNSAFE_RouteContext>;
}

/**
 * The address the pane last stood at (`drawn`), undefined until it first stands in this page's
 * life: in a render in which it stands, the address the page holds then, kept as it was for the
 * renders in which it does not. Kept as react.dev's "Storing information from previous renders"
 * keeps a value, by a state set while the component draws, so the render in which the pane stops
 * standing reads the address of the one before it. The route and the router's contexts are read
 * with the location, so the same location object holds the same route: the router gives a new one
 * only at a move.
 */
function useStoodAt(drawn: boolean, location: Location, route: IssueRoute): StoodAt | undefined {
  const at = useContext(UNSAFE_LocationContext);
  const matched = useContext(UNSAFE_RouteContext);
  const [stood, setStood] = useState<StoodAt | undefined>(undefined);
  if (drawn && stood?.location !== location) {
    const now = { at, location, matched, route };
    setStood(now);
    return now;
  }
  return stood;
}

/**
 * What the pane holds, which a render of the page draws again only while the pane is shown:
 * hidden under a view that draws none, it keeps what it drew as the pane hid, and neither the
 * render that hides the pane nor one while it stays hidden draws any of it again. The render that
 * shows the pane again draws it once, with what the page holds then. It draws again only for a
 * render of the page, so it holds no store and no context of its own: each reader inside the pane
 * hears its own (`PaneShown`).
 */
const HeldWhileHidden = memo(
  function HeldWhileHidden({
    children,
  }: {
    readonly children: ReactNode;
    /** Whether the pane is shown: its props are the same while it is not. */
    readonly shown: boolean;
  }): ReactNode {
    return children;
  },
  (_held, next) => !next.shown
);

/**
 * The Contents pane at the left of the content column (R14, R8, part T's R13, design parts 3 and
 * 3.2, the prototype's `#left`), beside Conversation and each filter (`drawsContents`) from
 * 1024 px, wherever it stands (`usePane`): as wide as `paneFit` says, under the band that stays at
 * the top of the screen (`identity-block.ts`'s `--issue-identity-height`, the identity block and
 * the view row), from its top on the screen to the screen's foot (`usePaneOnScreen`), 28 px from
 * the column, which ends at the box's right edge, where every view's content ends (`pageColumn`,
 * which `IssueOutlinePage.tsx` draws). It is one scroller from its head to its foot
 * (`CONTENTS_SCROLLER_ATTRIBUTE`): its head, Hide at the right, stays at its top, and under it
 * `slots/contents.tsx`'s sections, In short first, each under a heading line that sticks under
 * the head. Its box - its width, its border and its foot - stands from the first paint, and its
 * head and sections draw at the page's first frame (`useFirstFrame`), so the gate's opening
 * changes no box of the page's frame.
 *
 * Where the view draws no pane (Threads and Dashboard, `drawsContents`) once the pane has stood
 * in this page's life, it stays in the document, hidden (`HIDDEN_PANE`) and `inert`, so a press
 * of Threads takes out none of its lines and a press back shows it again with its scroll and its
 * folds as they were (design part 3.2; the architect's ruling,
 * dispatch://INFRA-6968/comment/628a5274-fb23-465f-976e-66813d2c6595). It is hidden by
 * `content-visibility: hidden` because the browser then keeps the layout of what it holds and
 * only skips drawing it, where a pane taken out of the layout cost the press of Threads 2,666 ms
 * of style recalculation at 1440 px (the architect's ruling,
 * dispatch://INFRA-6968/comment/7442a22c-0a98-4168-8a6d-c6d58c0d217a). While hidden, what it
 * holds draws nothing again, from the hide on (the architect's ruling,
 * dispatch://INFRA-6968/comment/1abef78c-6c52-498e-93de-e3b3dccdd366): no render of the page draws
 * it again (`HeldWhileHidden`), the stores it reads hear no change, and the hooks inside it that
 * observe, listen or schedule work do none (`PaneShown`, which hides and shows with no render of
 * its own). Its sections read the address it last stood at (`useStoodAt`): the router's own
 * location and route contexts as they stood then, provided again around them, as
 * `new-page-parameter.tsx` provides the router's navigation context again. React Router's
 * `<Routes location>`, which gave them that address before, reads the page's router itself and
 * gives every reader of the address under it a new location at each of its renders, so each move
 * of the page, the press of Threads among them, drew every section of the hidden pane again. A
 * section that a read's new answer draws again while the pane is hidden draws the address it
 * stood at, and not the one the page holds now; shown again, they draw once, at the address then.
 * It is drawn hidden only once it has stood: a cold load of either view draws none. The reader's
 * Hide, the pane giving way to Details and a window below 1024 px take it away as before: where it
 * does not stand (`usePane`), under any view, it is not drawn.
 *
 * Hide takes it away for the reader (`usePaneHidden`) and hands the focus to the Outline control
 * that stands in its place; that control shows it again (`OutlineSheet`), with the focus on its
 * line of the reader's place (`focusPaneLine`), as Details closing does where the pane gave way to
 * it. At a load it opens with that line in its view and takes no focus. The reader's place its
 * current mark stands on is watched by the view row's slot (`slots/view-row.tsx`), for the whole
 * page, whether the pane stands or not; under a view that draws no pane it is not watched.
 */
export function IssueContentsPane({ issue, route }: SlotProps): ReactNode {
  const location = useLocation();
  const address = issueAddress(route, location.search, location.hash, primarySpec(issue)?.slug);
  const pane = usePane();
  const drawn = drawsContents(address.preset) && pane.stands;
  const stood = useStoodAt(drawn, location, route);
  // The pane's box - its width, its border, its foot - stands from the first paint, as the page's
  // frame holds it, and what it holds draws at the page's first frame (`useFirstFrame`), the frame
  // in which the view's rows first draw: the open view's own index, with In short's counts and
  // sentences, and its Hide, which hands the focus to a control of the view row that draws in that
  // frame too. The whole pane drawn only then took its 280 to 420 px from the content column at
  // once, and every box beside it moved: the column narrowed and Details moved. Its content drawn
  // before the frame stood 283 to 400 ms before the column under Spec, its first list
  // Conversation's Contents with the Focus branch control, and became Statements, with In short's
  // counts and sentences, once the reads that give them had answered.
  const firstFrame = useFirstFrame();
  const box = useRef<HTMLElement>(null);
  usePaneOnScreen(box, drawn);
  const shown = usePaneShownSignal(drawn);
  // Whether the pane gave way to Details while it stands open: its closing then draws the pane
  // again, which the reader's close opened, with the focus on its line.
  const detailsOpen = useMarginDrawer()?.open === true;
  const gaveWay = useRef(false);
  useEffect(() => {
    if (!drawn) {
      if (detailsOpen && !pane.fits) gaveWay.current = true;
      return;
    }
    if (gaveWay.current && !detailsOpen) focusPaneLine();
    gaveWay.current = false;
  }, [detailsOpen, drawn, pane.fits]);
  if (!pane.stands || stood === undefined) return null;
  return (
    <PaneShown.Provider value={shown}>
      <aside
        aria-label={CONTROL_LABELS.contents}
        className={`${drawn ? STANDING_PANE : HIDDEN_PANE} mr-7 flex h-[calc(100dvh-var(--issue-pane-top,var(--issue-identity-height,0px)))] shrink-0 flex-col overflow-y-auto overscroll-contain border-r ${pageLineBorder} ${pagePaneBg}`}
        data-testid="issue-contents"
        inert={!drawn}
        ref={box}
        style={{ width: `${pane.width}px` }}
        {...{ [CONTENTS_SCROLLER_ATTRIBUTE]: "" }}
      >
        {firstFrame ? (
          <UNSAFE_LocationContext.Provider value={stood.at}>
            <UNSAFE_RouteContext.Provider value={stood.matched}>
              <HeldWhileHidden shown={drawn}>
                <div
                  className={`sticky top-0 z-[2] flex shrink-0 items-center justify-end gap-2 px-2 ${CONTENTS_HEAD_LINE} ${pagePaneBg}`}
                  {...{ [CONTENTS_HEAD_ATTRIBUTE]: "" }}
                >
                  <button
                    className={HEAD_CONTROL}
                    onClick={() => {
                      pane.setHidden(true);
                      focusNextFrame(OUTLINE_CONTROL_ATTRIBUTE);
                    }}
                    {...{ [HIDE_ATTRIBUTE]: "" }}
                    type="button"
                    {...pageChrome}
                  >
                    {CONTROL_LABELS.hide}
                  </button>
                </div>
                <ContentsSlot issue={issue} route={stood.route} />
              </HeldWhileHidden>
            </UNSAFE_RouteContext.Provider>
          </UNSAFE_LocationContext.Provider>
        ) : null}
      </aside>
    </PaneShown.Provider>
  );
}

/** The Outline control's list icon, 16 px square, in the control's colour. The word beside it
 *  names the control, so the shape is hidden from assistive technology. */
function ListIcon(): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="size-4 shrink-0"
      fill="none"
      focusable="false"
      stroke="currentColor"
      strokeLinecap="round"
      strokeWidth="1.5"
      viewBox="0 0 16 16"
    >
      <path d="M5.5 4h8M5.5 8h8M5.5 12h8" />
      <circle cx="2.5" cy="4" fill="currentColor" r="0.75" stroke="none" />
      <circle cx="2.5" cy="8" fill="currentColor" r="0.75" stroke="none" />
      <circle cx="2.5" cy="12" fill="currentColor" r="0.75" stroke="none" />
    </svg>
  );
}

/**
 * The Outline control and the Outline sheet it opens (R14, design parts 3.1 and 3.2, the
 * prototype's `#viewbar .ob` and `#sheet`). The view row draws the control first, at its left,
 * wherever the Contents pane does not stand under a view that draws the Contents list
 * (`slots/view-row.tsx`): its 16 px list icon, 4 px, and the word "Outline", about 96 px wide as
 * design part 5 measures it: at 1440 px with the pane hidden the row of seven, the Filter
 * control's icon form and Keys leave it about 98 px, where a 6 px space gave its word away. It
 * stands at the page's control height with its hit area by touch (part 4). Where even the view
 * row's other controls in their icon form leave it no room for its word, below about 312 px, the
 * view row draws it in its icon form (`compact`, design part 5): the icon alone in a square box,
 * named "Outline".
 *
 * Its press shows the pane again where the reader hid it and it fits (`usePane`), which stores
 * the preference as shown; everywhere else it opens the sheet: the whole screen below 600 px, and
 * from 600 px a side sheet from the left edge, 400 px wide (the window less 56 px where that is
 * less), over a shade whose press closes it; both from the top of the screen to its foot, so no
 * part of the page stands behind its head (K5). The sheet is one scroller, as the pane is: its
 * head stays at its top, with Close at its right - the words box is the view row's Filter
 * menu's - and under it `slots/contents.tsx`'s sections, In short not among them
 * (`ContentsSentences`): wherever the sheet stands the view draws them above its first row. It
 * opens with the line of the reader's place in view (`IssueContents.tsx`'s `openingScroll`) and
 * the focus on it (`PLACE_LINE`: under a view with an index, its index line; the architect's
 * ruling 1), else on the first line it shows, so no words box takes the caret and no phone's
 * keyboard rises over the list; a chosen entry or index line closes it
 * (`contents-chosen.ts`'s `useContentsChosen`), and so do Escape, Close and the shade, which give
 * the focus back to the control (`useDialog`). Opening it writes no entry of the reader's history.
 *
 * The browser's Back or Forward closes it in the render that draws the entry it comes to (the
 * architect's ruling 3, dispatch://INFRA-6968/comment/34642418-8cf1-488a-82f7-5cb18f5e8f18): the
 * place the reader left by a press in the sheet is one with the sheet closed, so the sheet's own
 * close - its focus given back to the control, its hold on the page's scroll let go - comes before
 * the row that entry records lands at its place with the focus (`readers-row-landing.ts`), and no
 * row behind an open sheet takes the focus. A move the page makes in place, by a replace, leaves
 * it open.
 */
export function OutlineSheet({
  compact = false,
  slot,
}: {
  /** Whether the control is drawn in its icon form, the word kept as its accessible name. */
  compact?: boolean;
  /** The page's slot props, which the sheet hands `slots/contents.tsx`. */
  slot: SlotProps;
}): ReactNode {
  const pane = usePane();
  const following = useFollowing();
  const move = useNavigationType();
  // The following of the address the sheet stands open at (`useFollowing`, which tells an entry
  // of the reader's history from another); undefined while it is closed.
  const [openAt, setOpenAt] = useState<string | undefined>(undefined);
  const open = openAt !== undefined && !(move === "POP" && following !== openAt);
  if (openAt !== undefined && !open) setOpenAt(undefined);
  const close = useCallback(() => setOpenAt(undefined), []);
  const closeButton = useRef<HTMLButtonElement>(null);
  // Read a frame after the sheet opens, once the list has drawn and placed its entries.
  const firstFocus = useMemo<RefObject<HTMLElement | null>>(
    () => ({
      get current() {
        const scroller = closeButton.current?.closest<HTMLElement>(
          `[${CONTENTS_SCROLLER_ATTRIBUTE}]`
        );
        return (
          scroller?.querySelector<HTMLElement>(PLACE_LINE) ??
          scroller?.querySelector<HTMLElement>(
            '[data-index-entry], [role="tree"] [data-contents-entry][tabindex="0"]'
          ) ??
          closeButton.current
        );
      },
    }),
    []
  );
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: firstFocus, onClose: close, open });
  // Hidden by the reader where it would stand: the press shows it again, and opens no sheet.
  const shows = pane.hidden && pane.fits;
  return (
    <>
      <button
        aria-expanded={shows ? undefined : open}
        aria-haspopup={shows ? undefined : "dialog"}
        aria-label={compact ? CONTROL_LABELS.outline : undefined}
        className={rowLayerControl(compact)}
        onClick={(event) => {
          if (pane.hidden) pane.setHidden(false);
          if (shows) {
            focusPaneLine();
            return;
          }
          // The sheet gives the focus back to what held it as it opened. Safari focuses no button
          // a pointer presses, and a press here that closed the view chooser's menu took the
          // focus off the menu to the body: so the control takes it first, and Escape and Close
          // come back to it.
          event.currentTarget.focus();
          setOpenAt(following);
        }}
        type="button"
        {...{ [OUTLINE_CONTROL_ATTRIBUTE]: "" }}
        {...pageChrome}
      >
        <ListIcon />
        {compact ? null : CONTROL_LABELS.outline}
      </button>
      {/* Drawn in the body, not in the view row, which is sticky and so a stacking context of
          its own: there the sheet would stand under the shell's status corner. Out of `<main>`,
          it carries the frame's mark itself, so its references open no card on hover, and the
          page's layer mark, so its controls take the page's heights (`styles.css`). */}
      {open
        ? createPortal(
            <>
              <div
                aria-hidden="true"
                className={`fixed inset-0 z-50 hidden min-[600px]:block ${detailsBackdrop25}`}
                data-testid="issue-outline-shade"
                onClick={close}
              />
              <div
                aria-label={CONTROL_LABELS.contents}
                aria-modal="true"
                className={`fixed inset-y-0 left-0 z-50 flex w-full flex-col overflow-y-auto overscroll-contain min-[600px]:w-[min(400px,calc(100vw-56px))] min-[600px]:shadow-[10px_0_30px_var(--color-contents-shadow)] ${pagePaneBg} ${pageInkText}`}
                data-testid="issue-outline-sheet"
                ref={dialog.containerRef}
                role="dialog"
                {...{ [CONTENTS_SCROLLER_ATTRIBUTE]: "", [NO_HOVER_PREVIEW_ATTRIBUTE]: "" }}
                {...ISSUE_LAYER_MARK}
              >
                <div
                  className={`sticky top-0 z-[2] flex shrink-0 items-center justify-end gap-2 px-3.5 ${CONTENTS_HEAD_LINE} ${pagePaneBg}`}
                  {...{ [CONTENTS_HEAD_ATTRIBUTE]: "" }}
                >
                  <button
                    className={HEAD_CONTROL}
                    onClick={close}
                    ref={closeButton}
                    type="button"
                    {...pageChrome}
                  >
                    {CONTROL_LABELS.close}
                  </button>
                </div>
                <ContentsChosen.Provider value={close}>
                  <ContentsSentences.Provider value={false}>
                    <ContentsSlot {...slot} />
                  </ContentsSentences.Provider>
                </ContentsChosen.Provider>
              </div>
            </>,
            document.body
          )
        : null}
    </>
  );
}

/**
 * The issue's three sentences and the two rows under them above the view's first row, wherever
 * no Contents pane stands to hold them - below 1024 px, where the reader hid it, where it gave
 * way to Details - so root R8 draws them once (part T's R13, design part 3.2): `IssueThreeThings`
 * in the page's column, as the Spec view draws its first group (`look="spec"`), under its own
 * heading line, which folds them for the load. The stage draws it above the slot it chooses
 * (`slots/stage.tsx`). The Spec view draws the sentences as its own first group, so this draws
 * none while the stage draws the Spec view (`view`); where it draws the outline in that view's
 * place, the sentences stand here. A view that draws no Contents list (`drawsContents`) draws
 * none.
 */
export function ThreeThingsAbove({
  view,
  ...props
}: SlotProps & {
  /** Whether the stage draws the view's own slot, and not the outline in its place. */
  readonly view: boolean;
}): ReactNode {
  const { hash, search } = useLocation();
  const { filter, preset } = issueAddress(
    props.route,
    search,
    hash,
    primarySpec(props.issue)?.slug
  );
  const stands = usePaneStands();
  // Nothing above the view's first row before the page's first frame, the frame in which its
  // rows first draw: In short's sentences came after it and pushed the first row down.
  const firstFrame = useFirstFrame();
  if (!firstFrame || stands || !drawsContents(preset) || (preset === "spec" && view)) return null;
  return <ThreeThingsOf filter={filter} issue={props.issue} />;
}

/** The three sentences and the two rows under them as the Contents slot reads them
 *  (`slots/contents.tsx`): the spec's summary node of the tree the page holds, each reference it
 *  cites by the page's name for it, and the rows' counts over that tree and the words filter the
 *  view row counts its signals over (`filter`, `briefCounts`). Its reads are the page's own, so
 *  it sends none. */
function ThreeThingsOf({
  filter,
  issue,
}: {
  readonly filter: string;
  readonly issue: SlotProps["issue"];
}): ReactNode {
  const specSlug = primarySpec(issue)?.slug ?? "";
  const { namesHeld, readsHeld, root } = useOutlineReads(issue);
  const summary = useMemo(() => specSummary(root, specSlug), [root, specSlug]);
  const counts = useMemo(
    () => briefCounts({ namesHeld, readsHeld, root }, filter),
    [filter, namesHeld, readsHeld, root]
  );
  const lineNames = useIssueNames(issue.key);
  return (
    <IssueThreeThings
      counts={counts}
      issueKey={issue.key}
      lineNames={lineNames}
      look="spec"
      summary={summary}
    />
  );
}
