import {
  type RefObject,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { focusLost } from "../../components/focus-place";
import { buildAgentLivePath, parseAgentLivePath } from "../refs/page-routes";
import type { AgentWorkspaceLinkState } from "../refs/WorkspaceLink";
import { useLiveViews } from "./live-views";
import { focusLostFrom, PANE_ATTRIBUTE, paneElement } from "./workspace-focus";
import { fitsTwoPanes, PANE_GAP, paneWidths } from "./workspace-width";

export type AgentPane = "left" | "right";
export const PANE_LABELS = { left: "Left pane", right: "Right pane" } as const;

export function otherPane(pane: AgentPane): AgentPane {
  return pane === "left" ? "right" : "left";
}

export function hasPaneFocus(): boolean {
  return document.activeElement?.closest(`[${PANE_ATTRIBUTE}]`) != null;
}

export interface AgentWorkspace {
  active: AgentPane;
  activeSession: string | null;
  area: RefObject<HTMLDivElement | null>;
  areaWidth: number | null;
  awaitingPaneFocus: () => boolean;
  besideUnavailable: (sessionId: string | undefined) => string | undefined;
  canSplit: boolean;
  close: (sessionId: string) => void;
  focusOnClose: () => void;
  focusOnEntry: () => void;
  focusOnNarrowing: () => void;
  focusPane: (pane: AgentPane) => void;
  invalid: string | null;
  left: string | null;
  navigation: AgentWorkspaceLinkState;
  nextAgent: string | undefined;
  openAt: (sessionId: string, pane: AgentPane, move?: boolean) => void;
  opened: readonly string[];
  paneOf: (sessionId: string) => AgentPane | undefined;
  reorder: (sessionId: string, index: number) => void;
  resizePanes: (width: number) => void;
  right: string | null;
  select: (sessionId: string) => void;
  share: number;
  shown: boolean;
}

/** The address decides the visible sessions. Focus and viewport measurements belong to the shell. */
export function useAgentWorkspace(login: string, compact: boolean): AgentWorkspace {
  const location = useLocation();
  const navigate = useNavigate();
  const route = parseAgentLivePath(location.pathname, location.search);
  const shown = route !== undefined;
  const invalid = route !== undefined && "invalid" in route ? route.invalid : null;
  const restore = shown && invalid === null && route.left === null;
  const views = useLiveViews();
  const opened = useSyncExternalStore(views.subscribe, () => views.opened(login));
  const share = useSyncExternalStore(views.subscribe, () => views.paneShare(login));
  const last = views.lastAssignment(login);
  const requestedLeft = restore ? (last?.left ?? opened[0] ?? null) : (route?.left ?? null);
  const requestedRight = restore ? (last?.right ?? null) : (route?.right ?? null);
  const area = useRef<HTMLDivElement>(null);
  const [areaWidth, setAreaWidth] = useState<number | null>(null);
  // Keep the split mounted until layout can read which pane holds focus at the compact boundary.
  const [measuredCompact, setMeasuredCompact] = useState(compact);
  const [selected, setSelected] = useState<string | null>(null);
  const canSplit = !measuredCompact && areaWidth !== null && fitsTwoPanes(areaWidth);
  const settling = requestedRight !== null && areaWidth === null;
  const right = canSplit ? requestedRight : null;
  const closeFocus = useRef<{ from: string; login: string; path: string } | null>(null);
  const focusAfterNarrowing = useRef<Element | null>(null);
  const entering = useRef<string | null>(null);
  const following = useRef<{
    focused: Element | null;
    from: string;
    sessionId: string;
    source: HTMLElement;
  } | null>(null);
  // An ordinary link from another page still opens its target when the old split no longer fits.
  const left =
    !settling && requestedRight !== null && right === null && entering.current === requestedRight
      ? requestedRight
      : requestedLeft;
  const active = right !== null && selected === right ? "right" : "left";
  const activeSession = active === "right" ? right : (left ?? invalid);

  useLayoutEffect(() => {
    const box = area.current;
    if (!shown || box === null) {
      setAreaWidth(null);
      focusAfterNarrowing.current = null;
      return;
    }
    const measure = () => {
      const width = box.getBoundingClientRect().width;
      const focused = document.activeElement;
      if (
        (compact || !fitsTwoPanes(width)) &&
        paneElement(box, "right") !== null &&
        focused !== null &&
        box.contains(focused) &&
        !paneElement(box, "left")?.contains(focused)
      ) {
        focusAfterNarrowing.current = focused;
      }
      setAreaWidth(width);
    };
    setMeasuredCompact(compact);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(box);
    return () => observer.disconnect();
  }, [compact, shown]);

  useLayoutEffect(() => {
    views.restore(login);
    if (settling) return;
    if (invalid !== null) {
      views.sleepAll();
      return;
    }
    views.show(left, right, selected);
    if (requestedRight !== null && right === null) views.keepOpen(requestedRight);
  }, [invalid, left, login, requestedRight, right, selected, settling, views]);

  useLayoutEffect(() => {
    if (!shown || invalid !== null || settling || left === null) return;
    if (restore || (right === null && new URLSearchParams(location.search).has("beside"))) {
      void navigate(buildAgentLivePath({ left, right }), { replace: true });
    }
  }, [invalid, left, location.search, navigate, restore, right, settling, shown]);

  const paneOf = useCallback(
    (sessionId: string): AgentPane | undefined =>
      sessionId === (left ?? invalid) ? "left" : sessionId === right ? "right" : undefined,
    [invalid, left, right]
  );
  const sessionAt = useCallback(
    (pane: AgentPane) => (pane === "left" ? left : right),
    [left, right]
  );
  const focusPane = useCallback(
    (pane: AgentPane) => {
      const session = sessionAt(pane);
      if (session === null) return;
      setSelected(session);
      paneElement(area.current, pane)?.focus({ preventScroll: true });
    },
    [sessionAt]
  );
  const focusOnNarrowing = () => {
    const focused = focusAfterNarrowing.current;
    if (focused === null || right !== null || paneElement(area.current, "left") === null) return;
    focusAfterNarrowing.current = null;
    if (focusLostFrom(focused)) focusPane("left");
  };

  const focusOnClose = () => {
    const request = closeFocus.current;
    if (request === null || (request.login === login && request.from === location.key)) return;
    if (
      request.login !== login ||
      request.path !== `${location.pathname}${location.search}${location.hash}`
    ) {
      closeFocus.current = null;
      return;
    }
    // A sleeping row's pane appears on the mount update after the route changes.
    const target = left === null ? area.current : paneElement(area.current, "left");
    if (target === null) return;
    closeFocus.current = null;
    if (focusLost()) target.focus({ preventScroll: true });
  };

  const focusOnEntry = () => {
    const link = following.current;
    if (link !== null && location.key !== link.from) {
      const pane = paneOf(link.sessionId);
      if (pane === undefined) {
        following.current = null;
      } else if (paneElement(area.current, pane) !== null) {
        following.current = null;
        if (link.source.contains(document.activeElement) || focusLostFrom(link.focused)) {
          focusPane(pane);
        }
      }
    }
    if (settling || entering.current === null) return;
    const pane = paneOf(entering.current);
    if (pane === undefined || paneElement(area.current, pane) === null) return;
    entering.current = null;
    focusPane(pane);
  };

  const besideUnavailable = useCallback(
    (sessionId: string | undefined): string | undefined => {
      if (!canSplit) return "The window is too narrow for two views.";
      if (left === null) return "Open an agent in the first pane.";
      if (sessionId === undefined) return "Open another agent first.";
      if (right === null && sessionId === left) return "Open a second pane first.";
      return undefined;
    },
    [canSplit, left, right]
  );
  const openAt = useCallback(
    (sessionId: string, pane: AgentPane, move = false) => {
      const source = paneOf(sessionId);
      if (source !== undefined && !move) {
        focusPane(source);
        return;
      }
      if (pane === "right" && besideUnavailable(sessionId) !== undefined) return;
      setSelected(sessionId);
      if (source === pane) return;
      // An occupied source pane keeps the target's previous session on a move (a swap).
      const nextOther = sessionAt(source === undefined ? otherPane(pane) : pane);
      const path = buildAgentLivePath(
        pane === "left"
          ? { left: sessionId, right: nextOther }
          : { left: nextOther, right: sessionId }
      );
      void navigate(path, { replace: true });
    },
    [besideUnavailable, focusPane, navigate, paneOf, sessionAt]
  );
  const navigation = useMemo(
    () => ({
      activeSession,
      open: (sessionId: string, source: HTMLAnchorElement) => {
        if (shown) {
          if (area.current?.contains(source) && source.closest(`[${PANE_ATTRIBUTE}]`) !== null) {
            const pane = paneOf(sessionId);
            if (pane !== undefined) {
              if (source.contains(document.activeElement) || focusLost()) focusPane(pane);
              return true;
            }
            following.current = {
              focused: document.activeElement,
              from: location.key,
              sessionId,
              source,
            };
          }
          openAt(sessionId, active);
          return true;
        }
        const last = views.lastAssignment(login);
        if (last?.right == null) return false;
        const { left, right } = last;
        const existing = sessionId === left || sessionId === right;
        const next = existing
          ? last
          : selected === right
            ? { left, right: sessionId }
            : { left: sessionId, right };
        entering.current = sessionId;
        setSelected(sessionId);
        void navigate(buildAgentLivePath(next));
        return true;
      },
      shown,
    }),
    [
      active,
      activeSession,
      focusPane,
      location.key,
      login,
      navigate,
      openAt,
      paneOf,
      selected,
      shown,
      views,
    ]
  );

  const close = (sessionId: string) => {
    const pane = paneOf(sessionId);
    if (pane !== undefined) {
      const other = sessionAt(otherPane(pane));
      const remaining =
        other ?? (invalid === null ? opened.find((id) => id !== sessionId) : undefined) ?? null;
      const path = buildAgentLivePath({ left: remaining, right: null });
      closeFocus.current =
        invalid === null && area.current?.contains(document.activeElement)
          ? { from: location.key, login, path }
          : null;
      setSelected(remaining);
      void navigate(path, { replace: true });
    }
    views.close(sessionId);
  };
  const resizePanes = (width: number) => {
    if (areaWidth === null || !canSplit) return;
    const available = areaWidth - PANE_GAP;
    const next = paneWidths(areaWidth, width / available).left / available;
    views.setPaneShare(login, next);
  };
  // Only the single pane offers this control. Wrap at the end of the open order.
  const nextAgent =
    left === null || right !== null || opened.length < 2
      ? undefined
      : opened[(opened.indexOf(left) + 1) % opened.length];

  return {
    active,
    activeSession,
    area,
    areaWidth,
    awaitingPaneFocus: () =>
      closeFocus.current !== null ||
      entering.current !== null ||
      focusAfterNarrowing.current !== null ||
      following.current !== null,
    besideUnavailable,
    canSplit,
    close,
    focusOnClose,
    focusOnEntry,
    focusOnNarrowing,
    focusPane,
    invalid,
    left,
    navigation,
    nextAgent,
    openAt,
    opened,
    paneOf,
    reorder: (sessionId, index) => views.reorder(sessionId, index),
    resizePanes,
    right,
    select: setSelected,
    share,
    shown,
  };
}
