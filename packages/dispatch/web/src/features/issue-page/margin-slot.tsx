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
import { READER_ACTS } from "../../components/reader-acts";
import { useMediaQuery } from "../../hooks/useDialog";
import { useUserPreference } from "../../hooks/userPreference";
import { MODIFIER_KEYS } from "../../lib/modifier-keys";
import { PHONE_THREAD_ATTRIBUTE } from "../../lib/timing-contract";
import { DETAILS_ATTRIBUTE } from "./details-attribute";
import { useFollowing } from "./slots/following";

export type MarginFill = (content: ReactNode, recoveredReply: boolean) => ReactNode;

const MarginFillContext = createContext<MarginFill | undefined>(undefined);

const MarginFillRegistry = createContext<(fill: MarginFill | undefined) => void>(() => {});

const MarginDrawsSlotContext = createContext(false);

export type MarginDrawerCause = "reader" | "automatic" | "refusal";

export const DOCKED_DRAWER_QUERY = "(min-width: 1280px)";

export const OPEN_UNSEEN_MS = 350;

export const DETAILS_CONTROL = `button[${DETAILS_ATTRIBUTE}]`;

export interface MarginDrawer {
  readonly closedByReader: () => boolean;
  readonly open: boolean;
  readonly openUnseen?: () => boolean;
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
  readonly openedUnseen?: symbol;
  readonly owner: string | undefined;
  readonly wide: boolean;
}

function watchUnseenOpen(): AbortController {
  const unseen = new AbortController();
  const seen = () => unseen.abort();
  const acted = (event: Event) => {
    if (event instanceof KeyboardEvent && MODIFIER_KEYS[event.key] === true) return;
    if (event.target instanceof Element && event.target.closest(DETAILS_CONTROL) !== null) return;
    window.setTimeout(seen);
  };
  for (const type of READER_ACTS) {
    window.addEventListener(type, acted, { capture: true, signal: unseen.signal });
  }
  const timer = window.setTimeout(seen, OPEN_UNSEEN_MS);
  unseen.signal.addEventListener("abort", () => window.clearTimeout(timer), { once: true });
  return unseen;
}

export function pressOpens(drawer: MarginDrawer): boolean {
  return !drawer.open || drawer.openUnseen?.() === true;
}

const SHUT = "shut";

export function useDetailsShutBeside() {
  return useUserPreference(
    "issue.drawer",
    (stored) => stored === SHUT,
    (shut) => (shut ? SHUT : "open")
  );
}

export function useMarginDrawerState(owner: string | undefined): MarginDrawer {
  const following = useFollowing();
  const wide = useMediaQuery(DOCKED_DRAWER_QUERY);
  const [shutWhenWide, setShutWhenWide] = useDetailsShutBeside();
  const [held, setHeld] = useState<HeldOpen | undefined>(undefined);
  const current =
    held !== undefined && held.owner === owner && held.wide === wide ? held : undefined;
  const openedUnseen = current?.openedUnseen;
  const unseen = useRef<AbortController | undefined>(undefined);
  useLayoutEffect(() => {
    if (openedUnseen === undefined) return;
    const watching = watchUnseenOpen();
    unseen.current = watching;
    return () => watching.abort();
  }, [openedUnseen]);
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
  const open =
    owner !== undefined &&
    (current?.open ?? (wide && !shutWhenWide && page?.dock !== undefined && page.dock !== null));
  return useMemo(
    () => ({
      closedByReader: () => visit.following === following && visit.closed,
      open,
      openUnseen: () =>
        open && openedUnseen !== undefined && unseen.current?.signal.aborted === false,
      openedByCall: current?.open === true,
      page,
      setOpen: (next: boolean, cause: MarginDrawerCause) => {
        if (visit.following !== following || visit.owner !== owner) return;
        if (cause === "automatic" && next && visit.closed) return;
        if (cause === "reader") visit.closed = !next;
        if (cause === "reader" && wide) setShutWhenWide(!next);
        setHeld((before) => {
          const kept =
            before !== undefined && before.owner === owner && before.wide === wide
              ? before
              : undefined;
          const wasOpen = kept?.open ?? open;
          const openedUnseen =
            cause !== "automatic" || !next
              ? undefined
              : wasOpen
                ? kept?.openedUnseen
                : Symbol(owner);
          return { open: next, openedUnseen, owner, wide };
        });
      },
      setPage,
    }),
    [current, following, open, openedUnseen, owner, page, setShutWhenWide, visit, wide]
  );
}

const MarginDrawerContext = createContext<MarginDrawer | undefined>(undefined);

export { DETAILS_ATTRIBUTE };

export const DETAILS_OR_PHONE_THREAD = `[${DETAILS_ATTRIBUTE}], [${PHONE_THREAD_ATTRIBUTE}]`;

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
