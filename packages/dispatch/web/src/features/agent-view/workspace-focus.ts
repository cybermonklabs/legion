import { focusLost, pressMadeIn } from "@legion/design/components/focus-place";
import { type RefObject, useLayoutEffect, useRef } from "react";
import { COMPACT_VIEWPORT_QUERY } from "../shell/viewport-queries";
import type { AgentPane, AgentWorkspace } from "./agent-workspace";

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

const NO_CAUSE = () => false;

/**
 * Hands the workspace's focus on (`targetFor`) when the element holding it goes, is hidden or is
 * disabled with no focus event, and only for a loss the reader caused: a press or key made in the
 * workspace is still armed (`pressMadeIn`), or the window is answering an actual viewport resize.
 * A loss found while the viewport differs from the size the `resize` listener last answered is
 * the window's too: layout and its observers can see the new size before the event is delivered.
 * From that event on, the resize lasts until the workspace commits the pane area measured at
 * the new size (`onResize`). A surviving focus consumes it there, even if the area kept its
 * size. A loss found during the resize keeps its cause while its target mounts (`FOCUS_PENDING`).
 * A box resize alone proves nothing: another tab's sidebar preference or a live update can change
 * the pane area's width too. A sidebar folded or shown in another tab is no act of this tab's
 * reader's, even where the pane area it narrows takes the focused right pane away. Those changes
 * leave an unsolicited loss on the body with no scroll.
 *
 * The workspace's own hand-off of a focus the pane area's narrowing took (`focusOnNarrowing`)
 * runs at each commit with this same test of a cause, read for the loss found then, so that
 * hand-off and this one answer to the one cause.
 */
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
  ) => HTMLElement | null | typeof FOCUS_PENDING,
  sheet?: RefObject<HTMLDivElement | null>
): void {
  const target = useRef(targetFor);
  const retry = useRef<(() => void) | null>(null);
  // The pane area's width as the workspace last committed it (`useAgentWorkspace`'s measure), and
  // what a resize runs after each commit while it waits for the width it measured there.
  const committedWidth = useRef(areaWidth);
  const settle = useRef<(() => void) | null>(null);
  // The test of a cause the shown workspace reads (`lossCaused`); none while it is not shown.
  const caused = useRef(NO_CAUSE);

  useLayoutEffect(() => {
    const region = root.current;
    if (!shown || region === null) return;
    let focused: (WorkspaceFocusSource & { node: Element }) | null = null;
    let lastPane: AgentPane | null = null;
    // The viewport the `resize` listener last answered.
    let width = window.innerWidth;
    let height = window.innerHeight;
    // The resize being answered: its watch on the pane area (`onResize`), until it ends.
    let resizing: ResizeObserver | null = null;
    // Whether the loss found now is the reader's or the window's. A loss already accepted
    // and waiting for its target (`FOCUS_PENDING`) keeps its cause after the press or the
    // resize ends.
    const lossCaused = () =>
      retry.current !== null ||
      pressMadeIn(region) ||
      resizing !== null ||
      // A viewport the `resize` listener has not answered yet is a resize whose event is still
      // to come, not the absence of one.
      window.innerWidth !== width ||
      window.innerHeight !== height;
    caused.current = lossCaused;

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
    // A focus that went, hid or was disabled with nothing else taking it: what restore answers.
    const lostFocus = (node: Element) =>
      focusLostFrom(node) && (document.activeElement === node || !workspaceFocusAvailable(node));
    const restore = () => {
      if (focused === null || !lostFocus(focused.node)) return;
      if (!lossCaused()) {
        clear();
        return;
      }
      const next = target.current(lastPane, focused);
      if (next === FOCUS_PENDING) {
        retry.current = restore;
        return;
      }
      clear();
      next?.focus({ preventScroll: true });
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
      // The workspace owns the Open agents sheet, but not another dialog inside it or a pane.
      const dialog = node.closest('[role="dialog"],dialog');
      // A foundation dialog portals the sheet outside the workspace's DOM subtree.
      const ownedSheet = sheet?.current?.contains(node) === true;
      if (!header && !region.contains(node) && !ownedSheet) return;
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
      if (focused === null || box === null) return;
      // A new observation reports the pane area once it is laid out at the new size, even when the
      // open column absorbed the whole resize and the area kept its width. The resize ends there
      // if the workspace has committed that width already, else once the commit that brings it
      // has been read: React commits the workspace's own measure in a task of its scheduler, which
      // can come after any frame or task counted from this event.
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
    };
  }, [area, root, sheet, sheetTrigger, shown]);

  // A target in the shell can attach its ref later in the same commit, and a layout effect's own
  // update commits again before the task ends. The narrowing's hand-off reads this commit, with
  // the fallback's own test of a cause. Only a pending hand-off, or a resize waiting for the pane
  // area's width it measured (`settle`), needs another read.
  useLayoutEffect(() => {
    target.current = targetFor;
    committedWidth.current = areaWidth;
    focusOnNarrowing(caused.current);
    const restore = retry.current;
    const settled = settle.current;
    if (restore === null && settled === null) return;
    queueMicrotask(() => {
      if (restore !== null && retry.current === restore) restore();
      if (settled !== null && settle.current === settled) settled();
    });
  });
}
