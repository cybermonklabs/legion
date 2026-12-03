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

import { buildAgentLivePath, parseAgentLivePath } from "../refs/page-routes";
import type { AgentWorkspaceLinkState } from "../refs/WorkspaceLink";
import { useLiveViews } from "./live-views";
import { DEFAULT_PANE_SHARE, fitsTwoPanes, PANE_GAP, paneWidths } from "./workspace-width";

export type AgentPane = "left" | "right";
export const SPLIT_UNAVAILABLE = "The window is too narrow for two views.";

export interface AgentWorkspace {
  active: AgentPane;
  activeSession: string | null;
  area: RefObject<HTMLDivElement | null>;
  areaWidth: number | null;
  canSplit: boolean;
  close: (sessionId: string) => void;
  focusPane: (pane: AgentPane) => void;
  left: string | null;
  navigation: AgentWorkspaceLinkState | null;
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
  const left = route?.left ?? null;
  const requestedRight = route?.right ?? null;
  const area = useRef<HTMLDivElement>(null);
  const [areaWidth, setAreaWidth] = useState<number | null>(null);
  const [selected, setSelected] = useState<string | null>(null);
  const shareKey = `dispatch.agents.pane-share:${login}`;
  const [share, setShare] = useState(() => {
    try {
      const stored = window.sessionStorage.getItem(shareKey);
      const value = stored === null ? DEFAULT_PANE_SHARE : Number(stored);
      return value > 0 && value < 1 ? value : DEFAULT_PANE_SHARE;
    } catch {
      return DEFAULT_PANE_SHARE;
    }
  });
  const canSplit = !compact && areaWidth !== null && fitsTwoPanes(areaWidth);
  const right = canSplit ? requestedRight : null;
  const active = right !== null && selected === right ? "right" : "left";
  const activeSession = active === "right" ? right : left;
  const views = useLiveViews();
  const opened = useSyncExternalStore(views.subscribe, views.opened);
  const focusAfterClose = useRef<string | null | undefined>(undefined);

  useLayoutEffect(() => {
    const box = area.current;
    if (!shown || box === null) {
      setAreaWidth(null);
      setSelected(null);
      return;
    }
    const measure = () => setAreaWidth(box.getBoundingClientRect().width);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(box);
    return () => observer.disconnect();
  }, [shown]);

  useLayoutEffect(() => {
    views.restore(login);
    views.show(left, right);
    if (requestedRight !== null && right === null) views.keepOpen(requestedRight);
  }, [left, login, requestedRight, right, views]);

  useLayoutEffect(() => {
    if (!shown || !new URLSearchParams(location.search).has("beside")) return;
    // Keep a valid split address until the pane area's first measurement. Compact mode never splits.
    if (requestedRight !== null && (canSplit || (!compact && areaWidth === null))) return;
    void navigate(buildAgentLivePath({ left, right: null }), { replace: true });
  }, [areaWidth, canSplit, compact, left, location.search, navigate, requestedRight, shown]);

  const paneOf = useCallback(
    (sessionId: string): AgentPane | undefined =>
      sessionId === left ? "left" : sessionId === right ? "right" : undefined,
    [left, right]
  );
  const focusPane = useCallback(
    (pane: AgentPane) => {
      const session = pane === "left" ? left : right;
      if (session === null) return;
      setSelected(session);
      area.current
        ?.querySelector<HTMLElement>(`[data-pane="${pane}"]`)
        ?.focus({ preventScroll: true });
    },
    [left, right]
  );
  useLayoutEffect(() => {
    if (focusAfterClose.current === undefined || focusAfterClose.current !== left || right !== null)
      return;
    focusAfterClose.current = undefined;
    const box = area.current;
    (box?.querySelector<HTMLElement>('[data-pane="left"]') ?? box)?.focus({
      preventScroll: true,
    });
  }, [left, right]);

  const openAt = useCallback(
    (sessionId: string, pane: AgentPane, move = false) => {
      const source = paneOf(sessionId);
      if (source !== undefined && !move) {
        focusPane(source);
        return;
      }
      if (pane === "right" && (!canSplit || left === null)) return;
      setSelected(sessionId);
      if (source === pane) return;
      const current = pane === "left" ? left : right;
      const other = pane === "left" ? right : left;
      // An occupied source pane keeps the target's previous session on a move (a swap).
      // With only one pane, the address always names it on the left.
      if (source !== undefined && current === null) return;
      const nextOther = source === undefined ? other : current;
      const path = buildAgentLivePath(
        pane === "left"
          ? { left: sessionId, right: nextOther }
          : { left: nextOther, right: sessionId }
      );
      void navigate(path, { replace: true });
    },
    [canSplit, focusPane, left, navigate, paneOf, right]
  );
  const navigation = useMemo(
    () =>
      shown
        ? {
            activeSession,
            open: (sessionId: string) => openAt(sessionId, active),
          }
        : null,
    [active, activeSession, openAt, shown]
  );

  const close = (sessionId: string) => {
    const pane = paneOf(sessionId);
    if (pane !== undefined) {
      const remaining = pane === "left" ? right : left;
      if (area.current?.contains(document.activeElement)) focusAfterClose.current = remaining;
      setSelected(remaining);
      void navigate(buildAgentLivePath({ left: remaining, right: null }), { replace: true });
    }
    views.close(sessionId);
  };
  const resizePanes = (width: number) => {
    if (areaWidth === null || !canSplit) return;
    const available = areaWidth - PANE_GAP;
    const next = paneWidths(areaWidth, width / available).left / available;
    setShare(next);
    try {
      window.sessionStorage.setItem(shareKey, String(next));
    } catch {
      // The handle still works in memory when storage is unavailable.
    }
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
    canSplit,
    close,
    focusPane,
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
