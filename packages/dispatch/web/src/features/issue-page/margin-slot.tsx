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

import { useMediaQuery } from "../shell/useDialog";
import { useUserPreference } from "../shell/userPreference";
import { useFollowing } from "./slots/following";

export type MarginFill = (content: ReactNode, recoveredReply: boolean) => ReactNode;

const MarginFillContext = createContext<MarginFill | undefined>(undefined);

const MarginFillRegistry = createContext<(fill: MarginFill | undefined) => void>(() => {});

const MarginDrawsSlotContext = createContext(false);

export type MarginDrawerCause = "reader" | "automatic" | "refusal";

export const DOCKED_DRAWER_QUERY = "(min-width: 1280px)";

export interface MarginDrawer {
  readonly closedByReader: () => boolean;
  readonly open: boolean;
  readonly openedByCall?: boolean;
  readonly page?: MarginDrawerPage;
  readonly setOpen: (open: boolean, cause: MarginDrawerCause) => void;
  readonly setPage: (page: MarginDrawerPage | undefined) => void;
}

export interface MarginDrawerPage {
  readonly chrome: Readonly<Record<string, string>>;
  readonly dock?: HTMLElement | null;
  readonly leaveFocusOnNextOpen: () => void;
  readonly routeItem: (location: {
    readonly hash: string;
    readonly pathname: string;
    readonly search: string;
  }) => { readonly besideDocument: boolean; readonly id: string } | undefined;
  readonly takesLeaveFocus: () => boolean;
  readonly words: { readonly close: string; readonly details: string };
}

interface HeldOpen {
  readonly open: boolean;
  readonly owner: string | undefined;
  readonly wide: boolean;
}

const SHUT = "shut";

export function useMarginDrawerState(owner: string | undefined): MarginDrawer {
  const following = useFollowing();
  const wide = useMediaQuery(DOCKED_DRAWER_QUERY);
  const [shutWhenWide, setShutWhenWide] = useUserPreference(
    "issue.drawer",
    (stored) => stored === SHUT,
    (shut) => (shut ? SHUT : "open")
  );
  const [held, setHeld] = useState<HeldOpen | undefined>(undefined);
  const current =
    held !== undefined && held.owner === owner && held.wide === wide ? held : undefined;
  const [page, setPage] = useState<MarginDrawerPage | undefined>(undefined);
  const [late, setLate] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setLate(true), 1200);
    return () => clearTimeout(timer);
  }, []);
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
  const open =
    owner !== undefined &&
    (current?.open ?? (wide && late && !shutWhenWide && page?.dock !== undefined && page.dock !== null));
  return useMemo(
    () => ({
      closedByReader: () => visit.following === following && visit.closed,
      open,
      openedByCall: current?.open === true,
      page,
      setOpen: (next: boolean, cause: MarginDrawerCause) => {
        if (visit.following !== following || visit.owner !== owner) return;
        if (cause === "automatic" && next && visit.closed) return;
        if (cause === "reader") visit.closed = !next;
        if (cause === "reader" && wide) setShutWhenWide(!next);
        setHeld({ open: next, owner, wide });
      },
      setPage,
    }),
    [current, following, open, owner, page, setShutWhenWide, visit, wide]
  );
}

const MarginDrawerContext = createContext<MarginDrawer | undefined>(undefined);

export const DETAILS_ATTRIBUTE = "data-details";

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
