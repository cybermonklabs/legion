import { type RefObject, useLayoutEffect, useRef } from "react";
import { COMPACT_VIEWPORT_QUERY } from "../../hooks/useDialog";
import { focusLost } from "../../lib/focus-loss";
import { pressMadeIn, resolveHeldControlLoss } from "../../lib/reader-press";
import type { AgentPane, AgentWorkspace } from "./agent-workspace";

export const PANE_ATTRIBUTE = "data-pane";
export const OPEN_AGENT_ATTRIBUTE = "data-open-agent";
export const OPEN_AGENTS_SHEET_ATTRIBUTE = "data-open-agents-sheet";

export function openAgentsSheet(): HTMLElement | null {
  return document.querySelector<HTMLElement>(`[${OPEN_AGENTS_SHEET_ATTRIBUTE}]`);
}

const FOCUS_ATTRIBUTES = ["class", "disabled", "hidden", "inert", "open", "style"];

export function isCompactWorkspaceViewport(): boolean {
  return window.matchMedia(COMPACT_VIEWPORT_QUERY).matches;
}

export function paneElement(area: HTMLElement | null, pane: AgentPane): HTMLElement | null {
  return area?.querySelector<HTMLElement>(`[${PANE_ATTRIBUTE}="${pane}"]`) ?? null;
}

export function workspaceFocusAvailable(node: Element): boolean {
  if (node.matches(":disabled") || !node.isConnected || node.closest("[hidden],[inert]") !== null)
    return false;
  if (typeof node.checkVisibility === "function") {
    return node.checkVisibility({ checkVisibilityCSS: true, visibilityProperty: true });
  }
  const { visibility } = getComputedStyle(node);
  if (visibility === "hidden" || visibility === "collapse") return false;
  for (let parent: Element | null = node; parent !== null; parent = parent.parentElement) {
    if (getComputedStyle(parent).display === "none") return false;
  }
  return true;
}

export function focusLostFrom(node: Element | null = document.activeElement): boolean {
  return (
    focusLost() ||
    (node !== null && node === document.activeElement && !workspaceFocusAvailable(node))
  );
}

interface WorkspaceFocusSource {
  readonly surface: "workspace" | "sheet" | "header";
  readonly row: string | null;
}

export const FOCUS_PENDING = "pending";

const NO_CAUSE = () => false;

export function useWorkspaceFocusFallback(
  root: RefObject<HTMLDivElement | null>,
  sheetTrigger: RefObject<HTMLButtonElement | null> | undefined,
  {
    area,
    areaWidth,
    focusOnNarrowing,
    shown,
  }: Pick<AgentWorkspace, "area" | "areaWidth" | "focusOnNarrowing" | "shown">,
  targetFor: (
    lastPane: AgentPane | null,
    source: WorkspaceFocusSource
  ) => HTMLElement | null | typeof FOCUS_PENDING
): void {
  const target = useRef(targetFor);
  const retry = useRef<(() => void) | null>(null);
  const committedWidth = useRef(areaWidth);
  const settle = useRef<(() => void) | null>(null);
  const caused = useRef(NO_CAUSE);
  const layoutCaused = useRef(NO_CAUSE);

  useLayoutEffect(() => {
    const region = root.current;
    if (!shown || region === null) return;
    let focused: (WorkspaceFocusSource & { node: Element }) | null = null;
    let lastPane: AgentPane | null = null;
    let width = window.innerWidth;
    let height = window.innerHeight;
    let resizing: ResizeObserver | null = null;
    const pressedHere = () => {
      const sheet = openAgentsSheet();
      return pressMadeIn(region) || (sheet !== null && pressMadeIn(sheet));
    };
    const geometryCaused = () =>
      pressedHere() ||
      resizing !== null ||
      window.innerWidth !== width ||
      window.innerHeight !== height;
    const lossCaused = () => retry.current !== null || geometryCaused();
    caused.current = lossCaused;
    layoutCaused.current = geometryCaused;

    const finishResize = () => {
      resizing?.disconnect();
      resizing = null;
      settle.current = null;
    };
    const clear = () => {
      focused = null;
      retry.current = null;
      finishResize();
      observer.disconnect();
    };
    const lostFocus = (node: Element) =>
      focusLostFrom(node) && (document.activeElement === node || !workspaceFocusAvailable(node));
    const restore = () => {
      if (focused === null || !lostFocus(focused.node)) return;
      if (!lossCaused()) {
        clear();
        return;
      }
      const source = focused;
      const next = target.current(lastPane, source);
      if (next === FOCUS_PENDING) {
        retry.current = restore;
        return;
      }
      const heldLoss = resolveHeldControlLoss(source.node);
      if (focused !== source || heldLoss === "pending") return;
      if (heldLoss !== "unhandled" || !lostFocus(source.node)) {
        clear();
        return;
      }
      clear();
      next?.focus({ preventScroll: true });
    };
    const observe = (node: Element) => {
      observer.disconnect();
      for (let part: Element | null = node; part !== null; part = part.parentElement) {
        observer.observe(part, {
          attributes: true,
          attributeFilter: FOCUS_ATTRIBUTES,
          childList: part !== node,
        });
      }
    };
    const observer = new MutationObserver((records) => {
      restore();
      if (focused?.node.isConnected && records.some((record) => record.removedNodes.length > 0)) {
        observe(focused.node);
      }
    });
    const remember = () => {
      const node = document.activeElement;
      if (node === null || node === document.body) return;
      clear();
      const header = sheetTrigger?.current === node;
      if (!header && !region.contains(node) && openAgentsSheet()?.contains(node) !== true) return;
      const dialog = node.closest('[role="dialog"],dialog');
      if (dialog !== null && !dialog.hasAttribute(OPEN_AGENTS_SHEET_ATTRIBUTE)) return;
      focused = {
        node,
        surface: header ? "header" : dialog === null ? "workspace" : "sheet",
        row: node.closest(`[${OPEN_AGENT_ATTRIBUTE}]`)?.getAttribute(OPEN_AGENT_ATTRIBUTE) ?? null,
      };
      const pane = node.closest(`[${PANE_ATTRIBUTE}]`)?.getAttribute(PANE_ATTRIBUTE);
      if (pane === "left" || pane === "right") lastPane = pane;
      observe(node);
    };
    const forgetOnBlur = (event: FocusEvent) => {
      const previous = focused;
      if (previous === null || event.target !== previous.node) return;
      queueMicrotask(() => {
        if (focused !== previous) return;
        if (document.activeElement !== previous.node && workspaceFocusAvailable(previous.node))
          clear();
        else restore();
      });
    };
    const onResize = () => {
      const nextWidth = window.innerWidth;
      const nextHeight = window.innerHeight;
      if (nextWidth === width && nextHeight === height) return;
      width = nextWidth;
      height = nextHeight;
      finishResize();
      const box = area.current;
      if (box === null) return;
      const watch = new ResizeObserver(() => {
        restore();
        if (resizing !== watch) return;
        const measured = box.getBoundingClientRect().width;
        if (measured === committedWidth.current) {
          finishResize();
          return;
        }
        settle.current = () => {
          if (committedWidth.current !== measured) return;
          restore();
          if (resizing === watch) finishResize();
        };
      });
      resizing = watch;
      watch.observe(box);
      restore();
    };
    window.addEventListener("resize", onResize);
    document.addEventListener("focusin", remember, true);
    document.addEventListener("focusout", forgetOnBlur, true);
    remember();
    return () => {
      window.removeEventListener("resize", onResize);
      document.removeEventListener("focusin", remember, true);
      document.removeEventListener("focusout", forgetOnBlur, true);
      clear();
      caused.current = NO_CAUSE;
      layoutCaused.current = NO_CAUSE;
    };
  }, [area, root, sheetTrigger, shown]);

  useLayoutEffect(() => {
    target.current = targetFor;
    committedWidth.current = areaWidth;
    focusOnNarrowing(caused.current, layoutCaused.current);
    const restore = retry.current;
    const settled = settle.current;
    if (restore === null && settled === null) return;
    queueMicrotask(() => {
      if (restore !== null && retry.current === restore) restore();
      if (settled !== null && settle.current === settled) settled();
    });
  });
}
