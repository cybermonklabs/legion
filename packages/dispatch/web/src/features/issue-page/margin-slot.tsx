import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { useFollowing } from "./slots/following";

/**
 * The slot a page fills in the shell's margin.
 *
 * The margin is mounted once beside the router and every page shares it, so the margin must not
 * know which page is showing: it offers this slot and draws whatever the page put in it. A page
 * that fills nothing leaves the margin exactly as it was, which is every page but the issue
 * page's own (`IssueMargin.tsx`).
 *
 * A fill takes the margin's own content and answers what the margin draws in its place, so the
 * page wraps the conversation rather than sitting beside it: the issue page's panel is the
 * properties, the facts of the focused node and that conversation, in one panel (R12).
 */
export type MarginFill = (content: ReactNode) => ReactNode;

/** What the page put in the slot, read by the margin. */
const MarginFillContext = createContext<MarginFill | undefined>(undefined);

/** Where a page registers its fill. A page outside the provider - a test's bare margin, a
 *  component rendered on its own - registers with nobody and draws no panel of its own. */
const MarginFillRegistry = createContext<(fill: MarginFill | undefined) => void>(() => {});

/** Whether the shell's margin has a column of its own at this width that draws what the page
 *  put in the slot. False outside the provider, and false while the margin is collapsed to its
 *  rail or is the phone sheet, so a page that draws a panel draws it itself rather than
 *  handing it to a margin that is not there. */
const MarginDrawsSlotContext = createContext(false);

/** An explicit reader command, or a change observed from an owner or an address. */
export type MarginDrawerCause = "reader" | "automatic";

/**
 * The margin as a drawer: on the issue page the panel opens over the right of the page, the
 * Details drawer, instead of keeping a column of its own, so the page's own column is the window
 * less the navigation rail. The shell holds whether it is open, as it holds every other
 * preference of the margin's, and a page reads it to draw the control that opens it. Undefined
 * wherever the margin is a column, which is every other page.
 */
export interface MarginDrawer {
  /** The live explicit-close choice of this following, including before the page's read answers. */
  readonly closedByReader: () => boolean;
  readonly open: boolean;
  /** The new page's words and its address rule, where its root has set them (`setPage`):
   *  undefined until then, and on every page that is not the new one. */
  readonly page?: MarginDrawerPage;
  readonly setOpen: (open: boolean, cause: MarginDrawerCause) => void;
  /** Sets `page`, and with `undefined` takes it away again when the new page goes. */
  readonly setPage: (page: MarginDrawerPage | undefined) => void;
}

/**
 * What the new issue page hands the shell through the drawer, so that the shell draws the page's
 * words and follows its address rule with no import of the page's word list or its model: the
 * page's lazy root sets it. While it is not set, Details draws no head words and the margin
 * names no item.
 */
export interface MarginDrawerPage {
  /** The attributes that mark the drawer's own words as the page's own. */
  readonly chrome: Readonly<Record<string, string>>;
  /** Asks the drawer's next open from the phone's width up to leave the focus where it is rather
   *  than put it on the drawer's Close: the new page's Details control calls it right before
   *  `setOpen(true)`, since Details follows the focus there and the node the reader stands on
   *  keeps it (`IssueIdentityRow.tsx`). Consumed once by `takesLeaveFocus`, and cleared when the
   *  drawer closes so an unconsumed request never reaches a later open. */
  readonly leaveFocusOnNextOpen: () => void;
  /** The item the address names, by its id, and whether it stands beside the document the
   *  address opens (`?mark=`, or an item at a pinned version) rather than as a node of the
   *  outline; `undefined` where the address names no item. */
  readonly routeItem: (location: {
    readonly hash: string;
    readonly pathname: string;
    readonly search: string;
  }) => { readonly besideDocument: boolean; readonly id: string } | undefined;
  /** Reads and clears whether the drawer's open asked to leave the focus where it is
   *  (`leaveFocusOnNextOpen`). False, the drawer puts the focus on its Close, as on `main`
   *  (#4189); the drawer's `page` itself is absent on every page but the new one, so those pages
   *  focus Close too. */
  readonly takesLeaveFocus: () => boolean;
  /** The drawer's head words: its name, and the name of the control that closes it. */
  readonly words: { readonly close: string; readonly details: string };
}

/**
 * The shell's drawer state, above the lazy page and its issue read. Only the current following's
 * reader-close choice is kept; an automatic continuation shares it, and a new following resets
 * it. Owner invalidation closes the drawer without recording a reader close.
 */
export function useMarginDrawerState(owner: string | undefined): MarginDrawer {
  const following = useFollowing();
  const [openedFor, setOpenedFor] = useState<string | undefined>(undefined);
  if (openedFor !== undefined && openedFor !== owner) setOpenedFor(undefined);
  const [page, setPage] = useState<MarginDrawerPage | undefined>(undefined);
  const readerClose = useRef<{
    closed: boolean;
    following: string;
    owner: string | undefined;
  } | null>(null);
  if (readerClose.current === null) readerClose.current = { closed: false, following, owner };
  const visit = readerClose.current;
  if (visit.following !== following) {
    visit.following = following;
    visit.closed = false;
  }
  visit.owner = owner;
  return useMemo(
    () => ({
      closedByReader: () => visit.following === following && visit.closed,
      open: openedFor !== undefined && openedFor === owner,
      page,
      setOpen: (open: boolean, cause: MarginDrawerCause) => {
        if (visit.following !== following || visit.owner !== owner) return;
        if (cause === "automatic" && open && visit.closed) return;
        if (cause === "reader") visit.closed = !open;
        setOpenedFor(open ? owner : undefined);
      },
      setPage,
    }),
    [following, openedFor, owner, page, visit]
  );
}

const MarginDrawerContext = createContext<MarginDrawer | undefined>(undefined);

/** The attribute the Details drawer and the control that opens it carry, so the outline can tell
 *  the focus moving to Details - where the facts of the node it leaves are read - from the focus
 *  leaving for the rest of the page (`IssueTree.tsx`'s `releaseFocus`). */
export const DETAILS_ATTRIBUTE = "data-details";

/** The box at the head of the margin's column that today's issue page draws its sidebar's
 *  groups into (at a desktop width the sidebar stands in the right column, above Comments and
 *  Pinned, as the design's right column draws it, and never between the header and the body).
 *  Null while the margin keeps no column of its own: below `xl`, collapsed to its rail, under a
 *  phone's margin thread, and as the new page's Details. */
const MarginSidebarBoxContext = createContext<HTMLElement | null>(null);

/** Where the margin registers that box, as the ref of the element it draws. */
const MarginSidebarBoxRegistry = createContext<(box: HTMLElement | null) => void>(() => {});

/** Whether the box the margin offers today's issue page's sidebar is still coming: the margin
 *  keeps the column whose head holds it, and the margin's own code - that box with it - has not
 *  arrived yet (`MarginCodeComing`). False everywhere the margin keeps no such column, and
 *  false the moment the box is there. */
const MarginSidebarComingContext = createContext(false);

/** Where the shell's margin says its own code is still coming (`MarginCodeComing`). */
const MarginCodeComingRegistry = createContext<(coming: boolean) => void>(() => {});

export function MarginSlotProvider({
  children,
  drawer,
  drawsSlot = false,
  keepsSidebar = false,
}: {
  children: ReactNode;
  /** The drawer the margin is on this page, where it is one. */
  drawer?: MarginDrawer;
  /** Whether the margin is keeping a column for the page's panel right now. The shell answers
   *  it, because the shell holds the reader's collapse preference and the width. */
  drawsSlot?: boolean;
  /** Whether the margin keeps the column whose head holds today's issue page's sidebar once its
   *  own code is there. The shell answers it, from the same route, preference and width the
   *  margin itself reads; a page waits on it only to not draw a sidebar the margin is about to
   *  take, so an answer that says yes where the margin draws no box costs that page the frames
   *  the code takes to arrive and nothing else. */
  keepsSidebar?: boolean;
}): ReactNode {
  const [fill, setFill] = useState<MarginFill | undefined>(undefined);
  const [sidebarBox, setSidebarBox] = useState<HTMLElement | null>(null);
  const [codeComing, setCodeComing] = useState(false);
  // A fill is a function, and React reads a function handed to a setter as an updater, so a
  // registration always wraps it in one.
  const register = useCallback((next: MarginFill | undefined) => setFill(() => next), []);
  return (
    <MarginFillRegistry.Provider value={register}>
      <MarginDrawerContext.Provider value={drawer}>
        <MarginDrawsSlotContext.Provider value={drawsSlot}>
          <MarginCodeComingRegistry.Provider value={setCodeComing}>
            <MarginSidebarBoxRegistry.Provider value={setSidebarBox}>
              <MarginSidebarComingContext.Provider
                value={keepsSidebar && codeComing && sidebarBox === null}
              >
                <MarginSidebarBoxContext.Provider value={sidebarBox}>
                  <MarginFillContext.Provider value={fill}>{children}</MarginFillContext.Provider>
                </MarginSidebarBoxContext.Provider>
              </MarginSidebarComingContext.Provider>
            </MarginSidebarBoxRegistry.Provider>
          </MarginCodeComingRegistry.Provider>
        </MarginDrawsSlotContext.Provider>
      </MarginDrawerContext.Provider>
    </MarginFillRegistry.Provider>
  );
}

/** The margin's column box for today's issue page's sidebar, or null where the margin keeps no
 *  column: the page then places the sidebar in its own column (`IssuePage`). */
export function useMarginSidebarBox(): HTMLElement | null {
  return useContext(MarginSidebarBoxContext);
}

/** The ref the margin's column puts on the box it offers today's issue page's sidebar. */
export function useMarginSidebarBoxRef(): (box: HTMLElement | null) => void {
  return useContext(MarginSidebarBoxRegistry);
}

/**
 * Whether the box the margin offers today's issue page's sidebar is still coming, which is the
 * page's word to draw no sidebar at all yet (`IssuePage`).
 *
 * The margin's own code is fetched after the first paint (`features/margin/MarginColumn.tsx`),
 * and the box at the head of its column comes with it. A sidebar drawn in the page's own column
 * before then is one the margin takes into its own the moment that code lands, and every
 * property in it moves - the approval's state, Approve and Request changes among them.
 * Row 26 of Verification checks that these stay in place after a reload.
 *
 * The wait ends on the margin's own answer rather than on a clock: the box arrives, or the code
 * cannot be fetched, which throws where the shell's boundary around the margin catches it and
 * unmounts this wait with it, and the page draws the sidebar in its own column as it does with
 * the margin collapsed.
 */
export function useMarginSidebarComing(): boolean {
  return useContext(MarginSidebarComingContext);
}

/**
 * Says, for as long as it is drawn, that the margin's own code is still coming: the shell draws
 * it in the margin's place over the frames that code takes to arrive (`MarginColumn`), and it
 * draws nothing itself, which is what the margin draws on the route the reader lands on.
 *
 * A layout effect, so a page waiting on it has the answer in the commit the shell mounted it
 * in, before the browser draws that commit's frame.
 */
export function MarginCodeComing(): ReactNode {
  const register = useContext(MarginCodeComingRegistry);
  useLayoutEffect(() => {
    register(true);
    return () => register(false);
  }, [register]);
  return null;
}

/** The Details drawer the margin is on this page, or `undefined` where it is a column. */
export function useMarginDrawer(): MarginDrawer | undefined {
  return useContext(MarginDrawerContext);
}

/**
 * Fills the margin's slot with `fill` for as long as the calling page is mounted, and empties it
 * again when the reader leaves. `fill` must be stable across renders (`useCallback`): the slot
 * holds it in state, so a fresh function every render would register on every commit.
 */
export function useFillMarginSlot(fill: MarginFill | undefined): void {
  const register = useContext(MarginFillRegistry);
  useEffect(() => {
    register(fill);
    return () => register(undefined);
  }, [fill, register]);
}

/** What the page filling the slot draws, or `undefined` while no page fills it. */
export function useMarginSlotFill(): MarginFill | undefined {
  return useContext(MarginFillContext);
}

/** Whether the margin draws the page's panel. A page draws it in its own column wherever this
 *  is false, so every property is on the screen at every width and with every preference
 *  (R11). */
export function useMarginDrawsSlot(): boolean {
  return useContext(MarginDrawsSlotContext);
}

/** The margin's own content, drawn inside whatever the page filling the slot wraps it in, and
 *  drawn plain while `fill` is undefined: the margin hands its content over rather than asking
 *  which page it belongs to. */
export function FilledMarginSlot({
  children,
  fill,
}: {
  children: ReactNode;
  fill: MarginFill | undefined;
}): ReactNode {
  return <>{fill === undefined ? children : fill(children)}</>;
}
