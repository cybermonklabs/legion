import { focusLost } from "@legion/design/components/focus-place";
import { type RefObject, useLayoutEffect, useRef } from "react";
import { COMPACT_VIEWPORT_QUERY } from "../shell/viewport-queries";
import type { AgentPane } from "./agent-workspace";

export const PANE_ATTRIBUTE = "data-pane";
export const OPEN_AGENT_ATTRIBUTE = "data-open-agent";
export const OPEN_AGENTS_SHEET_ATTRIBUTE = "data-open-agents-sheet";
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

/** A hidden or disabled element can remain active until the browser updates focus. */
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

export function useWorkspaceFocusFallback(
  root: RefObject<HTMLDivElement | null>,
  sheetTrigger: RefObject<HTMLButtonElement | null> | undefined,
  shown: boolean,
  targetFor: (
    lastPane: AgentPane | null,
    source: WorkspaceFocusSource
  ) => HTMLElement | null | typeof FOCUS_PENDING
): void {
  const target = useRef(targetFor);
  const retry = useRef<(() => void) | null>(null);

  useLayoutEffect(() => {
    const region = root.current;
    if (!shown || region === null) return;
    let focused: (WorkspaceFocusSource & { node: Element }) | null = null;
    let lastPane: AgentPane | null = null;

    const clear = () => {
      focused = null;
      retry.current = null;
      observer.disconnect();
    };
    const restore = () => {
      if (
        focused === null ||
        !focusLostFrom(focused.node) ||
        (document.activeElement !== focused.node && workspaceFocusAvailable(focused.node))
      )
        return;
      const next = target.current(lastPane, focused);
      if (next === FOCUS_PENDING) {
        retry.current = restore;
        return;
      }
      clear();
      next?.focus();
    };
    const observe = (node: Element) => {
      observer.disconnect();
      for (let part: Element | null = node; part !== null; part = part.parentElement) {
        // Watch just the focus path, including direct removals of a node on that path.
        observer.observe(part, {
          attributes: true,
          attributeFilter: FOCUS_ATTRIBUTES,
          childList: part !== node,
        });
      }
    };
    const observer = new MutationObserver((records) => {
      restore();
      // A DOM move can leave the same element visible under a new ancestry.
      if (focused?.node.isConnected && records.some((record) => record.removedNodes.length > 0)) {
        observe(focused.node);
      }
    });
    const remember = () => {
      const node = document.activeElement;
      if (node === null || node === document.body) return;
      clear();
      const header = sheetTrigger?.current === node;
      if (!header && !region.contains(node)) return;
      // The workspace owns the Open agents sheet, but not another dialog inside it or a pane.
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
    document.addEventListener("focusin", remember, true);
    document.addEventListener("focusout", forgetOnBlur, true);
    remember();
    return () => {
      document.removeEventListener("focusin", remember, true);
      document.removeEventListener("focusout", forgetOnBlur, true);
      clear();
    };
  }, [root, sheetTrigger, shown]);

  // The next commit can finish a hand-off whose target was not mounted yet.
  useLayoutEffect(() => {
    target.current = targetFor;
    const restore = retry.current;
    // A target in the shell can attach its ref later in the same commit.
    if (restore !== null) {
      queueMicrotask(() => {
        if (retry.current === restore) restore();
      });
    }
  });
}
