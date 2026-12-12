import type { SurfaceLooks } from "@legion/design/components/surface";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import type { PageWords } from "../../components/tooltips";

import { useFollowing } from "./slots/following";

/** The lazy page's facts and attachment operation for the margin's fixed Details body.
 *  The panel stays page-owned; this operation only attaches its existing stage. */
export interface MarginRegistration {
  readonly documentUp: boolean;
  readonly panelHost: (host: HTMLElement) => void | (() => void);
  readonly looks: SurfaceLooks;
  readonly words: PageWords;
}

const MarginRegistrationContext = createContext<MarginRegistration | undefined>(undefined);

/** Registration cleanup releases only the registration that made it. */
const MarginRegistry = createContext<(registration: MarginRegistration) => void | (() => void)>(
  () => {}
);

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

/** Requests that Details reveal a row before its control is focused or pressed. */
export const DETAILS_ROW_REQUEST_EVENT = "details-row-request";

export function MarginSlotProvider({
  children,
  drawer,
  drawsSlot = false,
}: {
  children: ReactNode;
  /** The drawer the margin is on this page, where it is one. */
  drawer?: MarginDrawer;
  /** Whether the margin is keeping a column for the page's panel right now. The shell answers
   *  it, because the shell holds the reader's collapse preference and the width. */
  drawsSlot?: boolean;
}): ReactNode {
  const [registration, setRegistration] = useState<MarginRegistration | undefined>(undefined);
  const current = useRef<object | undefined>(undefined);
  const register = useCallback((next: MarginRegistration) => {
    const entry = {};
    current.current = entry;
    setRegistration(next);
    return () => {
      if (current.current !== entry) return;
      current.current = undefined;
      setRegistration(undefined);
    };
  }, []);
  return (
    <MarginRegistry.Provider value={register}>
      <MarginDrawerContext.Provider value={drawer}>
        <MarginDrawsSlotContext.Provider value={drawsSlot}>
          <MarginRegistrationContext.Provider value={registration}>
            {children}
          </MarginRegistrationContext.Provider>
        </MarginDrawsSlotContext.Provider>
      </MarginDrawerContext.Provider>
    </MarginRegistry.Provider>
  );
}

/** The Details drawer the margin is on this page, or `undefined` where it is a column. */
export function useMarginDrawer(): MarginDrawer | undefined {
  return useContext(MarginDrawerContext);
}

/** Registers the page's data and panel attachment for its lifetime. Keep the data object stable
 *  between changes so unrelated page commits do not register again. */
export function useRegisterMarginSlot(registration: MarginRegistration | undefined): void {
  const register = useContext(MarginRegistry);
  useEffect(() => {
    if (registration !== undefined) return register(registration);
  }, [registration, register]);
}

/** The current page's registration, absent until that page registers or after it leaves. */
export function useMarginRegistration(): MarginRegistration | undefined {
  return useContext(MarginRegistrationContext);
}

/** Whether the margin draws the page's panel. A page draws it in its own column wherever this
 *  is false, so every property is on the screen at every width and with every preference
 *  (R11). */
export function useMarginDrawsSlot(): boolean {
  return useContext(MarginDrawsSlotContext);
}
