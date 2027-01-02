import { createContext, type ReactNode, useCallback, useContext, useEffect, useState } from "react";
import { PHONE_THREAD_ATTRIBUTE } from "../../lib/timing-contract";
import { DETAILS_ATTRIBUTE } from "./details-attribute";

export type MarginFill = (content: ReactNode, recoveredReply: boolean) => ReactNode;

const MarginFillContext = createContext<MarginFill | undefined>(undefined);

const MarginFillRegistry = createContext<(fill: MarginFill | undefined) => void>(() => {});

const MarginDrawsSlotContext = createContext(false);

export type MarginDrawerCause = "reader" | "automatic" | "refusal";

export const DOCKED_DRAWER_QUERY = "(min-width: 1280px)";

export const DOCK_TOP_PROPERTY = "--issue-dock-top";

export const DOCKED_DRAWER_HEIGHT = `max(0px, calc(100dvh - max(var(--issue-identity-height, 0px), var(${DOCK_TOP_PROPERTY}, 0px))))`;

export const OPEN_UNSEEN_MS = 350;

export const DETAILS_KEY = "Shift+M";

export const DETAILS_CONTROL = `button[${DETAILS_ATTRIBUTE}]`;

export interface MarginDrawer {
  readonly closedByReader: () => boolean;
  readonly docks?: boolean;
  readonly dockWidth?: number;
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

export function pressOpens(drawer: MarginDrawer): boolean {
  return !drawer.open || drawer.openUnseen?.() === true;
}

const MarginDrawerContext = createContext<MarginDrawer | undefined>(undefined);

const openingControls = new WeakMap<MarginDrawerPage, HTMLElement>();

export function noteOpeningControl(page: MarginDrawerPage, control: HTMLElement): void {
  openingControls.set(page, control);
}

export function takeOpeningControl(page: MarginDrawerPage | undefined): HTMLElement | null {
  if (page === undefined) return null;
  const control = openingControls.get(page) ?? null;
  openingControls.delete(page);
  return control;
}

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
