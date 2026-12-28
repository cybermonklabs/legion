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

export type MarginFill = (content: ReactNode) => ReactNode;

const MarginFillContext = createContext<MarginFill | undefined>(undefined);

const MarginFillRegistry = createContext<(fill: MarginFill | undefined) => void>(() => {});

const MarginDrawsSlotContext = createContext(false);

export type MarginDrawerCause = "reader" | "automatic";

export interface MarginDrawer {
  readonly closedByReader: () => boolean;
  readonly open: boolean;
  readonly page?: MarginDrawerPage;
  readonly setOpen: (open: boolean, cause: MarginDrawerCause) => void;
  readonly setPage: (page: MarginDrawerPage | undefined) => void;
}

export interface MarginDrawerPage {
  readonly chrome: Readonly<Record<string, string>>;
  readonly leaveFocusOnNextOpen: () => void;
  readonly routeItem: (location: {
    readonly hash: string;
    readonly pathname: string;
    readonly search: string;
  }) => { readonly besideDocument: boolean; readonly id: string } | undefined;
  readonly takesLeaveFocus: () => boolean;
  readonly words: { readonly close: string; readonly details: string };
}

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
  drawer?: MarginDrawer;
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

export function useMarginSidebarBox(): HTMLElement | null {
  return useContext(MarginSidebarBoxContext);
}

export function useMarginSidebarBoxRef(): (box: HTMLElement | null) => void {
  return useContext(MarginSidebarBoxRegistry);
}

export function useMarginSidebarComing(): boolean {
  return useContext(MarginSidebarComingContext);
}

export function MarginCodeComing(): ReactNode {
  const register = useContext(MarginCodeComingRegistry);
  useLayoutEffect(() => {
    register(true);
    return () => register(false);
  }, [register]);
  return null;
}

export function useMarginDrawer(): MarginDrawer | undefined {
  return useContext(MarginDrawerContext);
}

export function useFillMarginSlot(fill: MarginFill | undefined): void {
  const register = useContext(MarginFillRegistry);
  useEffect(() => {
    register(fill);
    return () => register(undefined);
  }, [fill, register]);
}

export function useMarginSlotFill(): MarginFill | undefined {
  return useContext(MarginFillContext);
}

export function useMarginDrawsSlot(): boolean {
  return useContext(MarginDrawsSlotContext);
}

export function FilledMarginSlot({
  children,
  fill,
}: {
  children: ReactNode;
  fill: MarginFill | undefined;
}): ReactNode {
  return <>{fill === undefined ? children : fill(children)}</>;
}
