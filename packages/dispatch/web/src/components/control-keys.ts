import type { RefObject } from "react";

import { type KeyBinding, useKeymap } from "../features/shell/keymap";
import { CONTROL, type ControlName, controlIn } from "./control-names";
import { firstFocusableIn } from "./focus-place";
import { panelOf } from "./panel-nesting";

export type ControlRowScope = "agents" | "board" | "dialog" | "inbox" | "project";

const ROW_ACTIONS: Record<ControlRowScope, { readonly display?: string; readonly filter: string }> =
  {
    agents: { filter: "agents.filter" },
    board: { filter: "board.filter" },
    dialog: { display: "inbox.display", filter: "inbox.filter" },
    inbox: { display: "inbox.display", filter: "inbox.filter" },
    project: { display: "project.display", filter: "project.filter" },
  };

const MODAL = '[aria-modal="true"]';

export const DISPLAY_IN_MORE = "data-display-in-more";

let handBack: AbortController | undefined;

function handBackOnEscape(
  trigger: HTMLElement,
  from: Element | null,
  more?: HTMLElement
): AbortSignal {
  handBack?.abort();
  const watch = new AbortController();
  handBack = watch;
  const { signal } = watch;
  const closed = new MutationObserver(() => {
    if (trigger.getAttribute("aria-expanded") !== "true") watch.abort();
  });
  closed.observe(trigger, { attributeFilter: ["aria-expanded"] });
  signal.addEventListener("abort", () => closed.disconnect());
  let escaped = false;
  const noteAct = (event: Event) => {
    escaped = event instanceof KeyboardEvent && event.key === "Escape";
  };
  window.addEventListener("keydown", noteAct, { capture: true, signal });
  window.addEventListener("pointerdown", noteAct, { capture: true, signal });
  trigger.addEventListener(
    "focus",
    () => {
      watch.abort();
      if (!escaped) return;
      more?.click();
      if (from === null || from === document.body) (more ?? trigger).blur();
      else if (from instanceof HTMLElement && from.isConnected) from.focus();
    },
    { signal }
  );
  return signal;
}

function openPanel(trigger: HTMLElement, from: Element | null, more?: HTMLElement): AbortSignal {
  const watched = handBackOnEscape(trigger, from, more);
  if (trigger.getAttribute("aria-expanded") !== "true") {
    trigger.click();
    return watched;
  }
  const panel = panelOf(trigger);
  if (panel !== null) (firstFocusableIn(panel, () => true) ?? panel).focus();
  return watched;
}

function moreHolding(row: Element, name: ControlName): HTMLElement | null {
  const held = name === CONTROL.displayMenu && row.hasAttribute(DISPLAY_IN_MORE);
  return held ? controlIn(row, CONTROL.moreMenu) : null;
}

function openInMore(more: HTMLElement, name: ControlName): void {
  const from = document.activeElement;
  const watched = openPanel(more, from);
  const pressItem = () => {
    const item = document.querySelector<HTMLElement>(`[role="menuitem"][data-control="${name}"]`);
    if (item !== null) openPanel(item, from, more);
  };
  const drawn = new MutationObserver(pressItem);
  drawn.observe(document.body, { childList: true, subtree: true });
  watched.addEventListener("abort", () => drawn.disconnect());
  pressItem();
}

export function openRowControl(row: Element, name: ControlName): boolean {
  const trigger = controlIn(row, name);
  if (trigger !== null) {
    openPanel(trigger, document.activeElement);
    return true;
  }
  const more = moreHolding(row, name);
  if (more === null) return false;
  openInMore(more, name);
  return true;
}

export function useControlRowKeys(
  scope: ControlRowScope | undefined,
  rowRef: RefObject<HTMLElement | null>
): void {
  const binding = (id: string, keys: string, label: string, name: ControlName): KeyBinding => ({
    effect: "moves the reader",
    id,
    keys,
    label,
    run: () => {
      if (rowRef.current !== null) openRowControl(rowRef.current, name);
    },
    suppressRepeat: true,
    when: () => {
      const row = rowRef.current;
      if (row === null || (controlIn(row, name) ?? moreHolding(row, name)) === null) return false;
      if (scope !== "dialog") return true;
      return [...document.querySelectorAll(MODAL)].every((dialog) => dialog.contains(row));
    },
  });
  const bindings: KeyBinding[] = [];
  if (scope !== undefined) {
    const { display, filter } = ROW_ACTIONS[scope];
    bindings.push(binding(filter, "Shift+F", "Open the filter panel", CONTROL.panelTrigger));
    if (display !== undefined) {
      bindings.push(binding(display, "Shift+V", "Open the display menu", CONTROL.displayMenu));
    }
  }
  useKeymap(scope ?? "global", bindings);
}
