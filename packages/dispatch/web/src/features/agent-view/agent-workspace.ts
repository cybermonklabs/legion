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
  focusOnEntry: () => void;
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
  const last = views.lastAssignment(login);
  const requestedLeft = restore ? (last?.left ?? opened[0] ?? null) : (route?.left ?? null);
  const requestedRight = restore ? (last?.right ?? null) : (route?.right ?? null);
  const area = useRef<HTMLDivElement>(null);
  const [areaWidth, setAreaWidth] = useState<number | null>(null);
  // Keep the split mounted until layout can read which pane holds focus at the compact boundary.
  const [measuredCompact, setMeasuredCompact] = useState(compact);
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
  const canSplit = !measuredCompact && areaWidth !== null && fitsTwoPanes(areaWidth);
  const settling = requestedRight !== null && areaWidth === null;
  const right = canSplit ? requestedRight : null;
  const focusAfterClose = useRef<string | null | undefined>(undefined);
  const focusAfterNarrowing = useRef(false);
  const entering = useRef<string | null>(null);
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
      focusAfterNarrowing.current = false;
      return;
    }
    const measure = () => {
      const width = box.getBoundingClientRect().width;
      if (
        (compact || !fitsTwoPanes(width)) &&
        box.querySelector('[data-pane="right"]')?.contains(document.activeElement)
      ) {
        focusAfterNarrowing.current = true;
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
    views.show(left, right, selected, invalid !== null);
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
  useLayoutEffect(() => {
    if (!focusAfterNarrowing.current || right !== null || left === null) return;
    focusAfterNarrowing.current = false;
    focusPane("left");
  }, [focusPane, left, right]);

  const focusOnEntry = () => {
    if (settling || entering.current === null) return;
    const pane = paneOf(entering.current);
    if (pane === undefined || !area.current?.querySelector(`[data-pane="${pane}"]`)) return;
    entering.current = null;
    focusPane(pane);
  };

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
    () => ({
      activeSession,
      open: (sessionId: string) => {
        if (shown) {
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
    [active, activeSession, login, navigate, openAt, selected, shown, views]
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
    focusOnEntry,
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
