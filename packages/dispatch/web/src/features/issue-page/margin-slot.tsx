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

import { PHONE_THREAD_ATTRIBUTE } from "../../lib/browser-timing-draws";
import { useFollowing } from "./slots/following";

export type MarginFill = (content: ReactNode, recoveredReply: boolean) => ReactNode;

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

export const DETAILS_OR_ITS_THREAD = `[${DETAILS_ATTRIBUTE}], [${PHONE_THREAD_ATTRIBUTE}]`;

export function MarginSlotProvider({
  children,
  drawer,
  drawsSlot = false,
}: {
  children: ReactNode;
  drawer?: MarginDrawer;
  drawsSlot?: boolean;
}): ReactNode {
  const [fill, setFill] = useState<MarginFill | undefined>(undefined);
  const register = useCallback((next: MarginFill | undefined) => setFill(() => next), []);
  return (
    <MarginFillRegistry.Provider value={register}>
      <MarginDrawerContext.Provider value={drawer}>
        <MarginDrawsSlotContext.Provider value={drawsSlot}>
          <MarginFillContext.Provider value={fill}>{children}</MarginFillContext.Provider>
        </MarginDrawsSlotContext.Provider>
      </MarginDrawerContext.Provider>
    </MarginFillRegistry.Provider>
  );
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
  return <>{fill === undefined ? children : fill(children, false)}</>;
}
