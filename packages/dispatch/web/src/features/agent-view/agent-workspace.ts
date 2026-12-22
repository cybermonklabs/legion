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

import { holdHandOff } from "../../components/focus-place";
import { buildAgentLivePath, parseAgentLivePath } from "../refs/page-routes";
import type { AgentWorkspaceLinkState } from "../refs/WorkspaceLink";
import { type ComposerNarrowingRoom, measuredComposerRoom } from "./composer-narrowing-room";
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

interface PaneFocusRequests {
  paneClose: { from: string; login: string; path: string } | null;
  paneEntry: string | null;
  paneFollow: {
    focused: Element | null;
    from: string;
    sessionId: string;
    source: HTMLElement;
  } | null;
  /** The element that held the focus in the pane area, outside the left pane, as the area
   *  narrowed below two panes' room (`measure`). Once the left pane is the only pane, the left
   *  pane takes that focus where it was lost, but only for a loss this tab's reader or viewport
   *  caused (`focusOnNarrowing`). */
  narrowing: Element | null;
}

export interface AgentWorkspace {
  active: AgentPane;
  activeSession: string | null;
  area: RefObject<HTMLDivElement | null>;
  areaWidth: number | null;
  besideUnavailable: (sessionId: string | undefined) => string | undefined;
  canSplit: boolean;
  close: (sessionId: string) => void;
  focusOnClose: () => void;
  focusOnEntry: () => void;
  focusOnNarrowing: (caused: () => boolean, layoutCaused: () => boolean) => void;
  focusPane: (pane: AgentPane) => void;
  invalid: string | null;
  left: string | null;
  navigation: AgentWorkspaceLinkState;
  nextAgent: string | undefined;
  openAt: (sessionId: string, pane: AgentPane, move?: boolean) => void;
  openFromSheet: (sessionId: string) => void;
  opened: readonly string[];
  paneOf: (sessionId: string) => AgentPane | undefined;
  pendingPaneFocus: Readonly<PaneFocusRequests>;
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
  const paneFocus = useRef<PaneFocusRequests | null>(null);
  if (paneFocus.current === null) {
    paneFocus.current = { paneClose: null, paneEntry: null, paneFollow: null, narrowing: null };
  }
  const pendingPaneFocus = paneFocus.current;
  // What lets go of the reader's press that the pane area's narrowing holds (`measure`).
  const narrowingHold = useRef(() => {});
  const narrowingRoom = useRef<ComposerNarrowingRoom | null>(null);
  // An ordinary link from another page still opens its target when the old split no longer fits.
  const left =
    !settling &&
    requestedRight !== null &&
    right === null &&
    pendingPaneFocus.paneEntry === requestedRight
      ? requestedRight
      : requestedLeft;
  const active = right !== null && selected === right ? "right" : "left";
  const activeSession = active === "right" ? right : (left ?? invalid);

  useLayoutEffect(
    () => () => {
      narrowingRoom.current?.release();
      narrowingRoom.current = null;
    },
    [left, login, shown]
  );

  useLayoutEffect(() => {
    const box = area.current;
    if (!shown || box === null) {
      setAreaWidth(null);
      pendingPaneFocus.narrowing = null;
      narrowingHold.current();
      return;
    }
    // The width this effect last measured. A measure that finds the same width commits nothing.
    let measured: number | null = null;
    const measure = () => {
      const width = box.getBoundingClientRect().width;
      const changed = width !== measured;
      measured = width;
      const focused = document.activeElement;
      const narrow = compact || !fitsTwoPanes(width);
      narrowingRoom.current = measuredComposerRoom(narrowingRoom.current, box, narrow, changed);
      if (
        narrow &&
        paneElement(box, "right") !== null &&
        focused !== null &&
        box.contains(focused) &&
        !paneElement(box, "left")?.contains(focused)
      ) {
        pendingPaneFocus.narrowing = focused;
      }
      // Keeps a live narrowing press through React's deferred width commit, covering both panes
      // and their shared controls. An unchanged-width measurement needs no hold (see
      // `components/focus-place.ts`).
      if (narrow && changed && box.parentElement?.contains(focused)) {
        narrowingHold.current();
        narrowingHold.current = holdHandOff();
      }
      setAreaWidth(width);
    };
    setMeasuredCompact(compact);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(box);
    return () => observer.disconnect();
  }, [compact, pendingPaneFocus, shown]);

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
    (pane: AgentPane, target?: HTMLElement) => {
      const session = sessionAt(pane);
      if (session === null) return;
      setSelected(session);
      (target ?? paneElement(area.current, pane))?.focus({ preventScroll: true });
    },
    [sessionAt]
  );
  // The left pane takes a focus the pane area's narrowing took (`narrowing`) once it is the only
  // pane, and only where `caused`, the shell's focus fallback's one test of a cause
  // (`useWorkspaceFocusFallback`), says this tab's reader or viewport caused the loss. A sidebar
  // shown in another tab, or a live update, narrows the area as much at a fixed
  // viewport and is no act of this tab's reader's: its loss stays on the body, with no scroll.
  const focusOnNarrowing = (caused: () => boolean, layoutCaused: () => boolean) => {
    if (right === null) narrowingRoom.current?.commit(layoutCaused());
    narrowingHold.current();
    const focused = pendingPaneFocus.narrowing;
    if (focused === null || right !== null || paneElement(area.current, "left") === null) return;
    pendingPaneFocus.narrowing = null;
    if (focusLostFrom(focused) && caused()) focusPane("left");
  };

  const focusOnClose = () => {
    const request = pendingPaneFocus.paneClose;
    if (request === null || (request.login === login && request.from === location.key)) return;
    if (
      request.login !== login ||
      request.path !== `${location.pathname}${location.search}${location.hash}`
    ) {
      pendingPaneFocus.paneClose = null;
      return;
    }
    // A sleeping row's pane appears on the mount update after the route changes.
    const target = left === null ? area.current : paneElement(area.current, "left");
    if (target === null) return;
    pendingPaneFocus.paneClose = null;
    if (focusLostFrom()) target.focus({ preventScroll: true });
  };

  const focusOnEntry = () => {
    const link = pendingPaneFocus.paneFollow;
    if (link !== null && location.key !== link.from) {
      const pane = paneOf(link.sessionId);
      if (pane === undefined) {
        pendingPaneFocus.paneFollow = null;
      } else if (paneElement(area.current, pane) !== null) {
        pendingPaneFocus.paneFollow = null;
        if (link.source.contains(document.activeElement) || focusLostFrom(link.focused)) {
          focusPane(pane);
        }
      }
    }
    const entry = pendingPaneFocus.paneEntry;
    if (settling || entry === null) return;
    const pane = paneOf(entry);
    if (pane === undefined) return;
    const target = paneElement(area.current, pane);
    if (target === null) return;
    pendingPaneFocus.paneEntry = null;
    focusPane(pane, target);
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
  const openFromSheet = (sessionId: string) => {
    // The sheet closes in this update. Its destination can mount in a later commit.
    pendingPaneFocus.paneEntry = sessionId;
    if (paneOf(sessionId) === undefined) openAt(sessionId, active);
  };
  const navigation = useMemo(
    () => ({
      activeSession,
      open: (sessionId: string, source: HTMLAnchorElement) => {
        if (shown) {
          const sourcePane = area.current?.contains(source)
            ? source.closest(`[${PANE_ATTRIBUTE}]`)?.getAttribute(PANE_ATTRIBUTE)
            : null;
          if (sourcePane === "left" || sourcePane === "right") {
            const pane = paneOf(sessionId);
            if (pane !== undefined) {
              if (pane !== sourcePane || source.contains(document.activeElement) || focusLostFrom())
                focusPane(pane);
              return true;
            }
            pendingPaneFocus.paneFollow = {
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
        pendingPaneFocus.paneEntry = sessionId;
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
      pendingPaneFocus,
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
      pendingPaneFocus.paneClose =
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
    openFromSheet,
    opened,
    paneOf,
    pendingPaneFocus,
    reorder: (sessionId, index) => views.reorder(sessionId, index),
    resizePanes,
    right,
    // An empty selection is the left pane's to every reader of it (`active`, `views.show`, a
    // link's choice of pane), so a focus into the left pane leaves it empty: the first focus into
    // the only pane, as the page's first press on a control in it, draws the shell no further.
    select: (sessionId) =>
      setSelected((current) => (current === null && sessionId === left ? current : sessionId)),
    share,
    shown,
  };
}
