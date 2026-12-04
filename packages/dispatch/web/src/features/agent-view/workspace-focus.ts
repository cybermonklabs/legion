import { type RefObject, useLayoutEffect, useRef } from "react";

import { focusLost } from "../../components/focus-place";
import type { AgentPane } from "./agent-workspace";

export const PANE_ATTRIBUTE = "data-pane";
const FOCUS_ATTRIBUTES = ["class", "disabled", "hidden", "inert", "open", "style"];

export function paneElement(area: HTMLElement | null, pane: AgentPane): HTMLElement | null {
  return area?.querySelector<HTMLElement>(`[${PANE_ATTRIBUTE}="${pane}"]`) ?? null;
}

export function workspaceFocusVisible(node: Element): boolean {
  if (!node.isConnected || node.closest("[hidden],[inert]") !== null) return false;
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

/** A hidden element can remain active until the browser updates focus on the next frame. */
export function focusLostFrom(node: Element | null): boolean {
  return (
    focusLost() ||
    (node !== null && node === document.activeElement && !workspaceFocusVisible(node))
  );
}

/** `targetFor` returns undefined while a named hand-off is pending, or null to leave focus alone. */
export function useWorkspaceFocusFallback(
  root: RefObject<HTMLDivElement | null>,
  shown: boolean,
  targetFor: (lastPane: AgentPane | null, fromRow: boolean) => HTMLElement | null | undefined
): void {
  const target = useRef(targetFor);
  const retry = useRef<(() => void) | null>(null);

  useLayoutEffect(() => {
    const region = root.current;
    if (!shown || region === null) return;
    let focused: Element | null = null;
    let lastPane: AgentPane | null = null;
    let fromRow = false;

    const clear = () => {
      focused = null;
      retry.current = null;
      observer.disconnect();
    };
    const restore = () => {
      if (
        focused === null ||
        (document.activeElement !== focused && !focusLost()) ||
        (!focused.matches(":disabled") && workspaceFocusVisible(focused))
      )
        return;
      const next = target.current(lastPane, fromRow);
      if (next === undefined) {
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
      if (focused !== null && records.some((record) => record.removedNodes.length > 0)) {
        observe(focused);
      }
    });
    const remember = () => {
      clear();
      const node = document.activeElement;
      if (node === null || !region.contains(node)) return;
      // The sheet has its own focus trap and return target.
      if (node.closest('[role="dialog"][aria-modal="true"]') !== null) return;
      focused = node;
      const pane = node.closest(`[${PANE_ATTRIBUTE}]`)?.getAttribute(PANE_ATTRIBUTE);
      if (pane === "left" || pane === "right") lastPane = pane;
      fromRow = node.closest("[data-open-agent]") !== null;
      observe(node);
    };
    const forgetOnBlur = () => {
      const previous = focused;
      queueMicrotask(() => {
        if (previous === null || focused !== previous || document.activeElement === previous)
          return;
        if (!previous.matches(":disabled") && workspaceFocusVisible(previous)) clear();
        else restore();
      });
    };
    document.addEventListener("focusin", remember, true);
    region.addEventListener("focusout", forgetOnBlur, true);
    remember();
    return () => {
      document.removeEventListener("focusin", remember, true);
      region.removeEventListener("focusout", forgetOnBlur, true);
      clear();
    };
  }, [root, shown]);

  // The next commit can finish a hand-off whose target was not mounted yet.
  useLayoutEffect(() => {
    target.current = targetFor;
    retry.current?.();
  });
}
