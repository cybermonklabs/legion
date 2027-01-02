import { innermostModal } from "@legion/design/ui";
import { type RefObject, useLayoutEffect } from "react";

import { type ActionBinding, useKeymap } from "../hooks/keymap";
import type { KeymapActionId } from "../hooks/keymap-catalogue";
import { focusOnDocument } from "../lib/roving";
import { CONTROL, controlIn } from "./control-names";
import { firstFocusableIn } from "./focus-place";
import { panelOf } from "./panel-nesting";

export type ControlRowScope = "agents" | "board" | "dialog" | "inbox" | "project";

type KeyedControl = typeof CONTROL.panelTrigger | typeof CONTROL.displayMenu;

interface RowAction {
  readonly action: KeymapActionId;
}

const ROW_ACTIONS: Record<
  ControlRowScope,
  { readonly display?: RowAction; readonly filter: RowAction }
> = {
  agents: { filter: { action: "agents.filter" } },
  board: { filter: { action: "board.filter" } },
  dialog: { display: { action: "inbox.display" }, filter: { action: "inbox.filter" } },
  inbox: { display: { action: "inbox.display" }, filter: { action: "inbox.filter" } },
  project: { display: { action: "project.display" }, filter: { action: "project.filter" } },
};

export const DISPLAY_IN_MORE = "data-display-in-more";

interface HandBack {
  readonly from: Element | null;
  readonly row: Element;
  readonly trigger: HTMLElement;
  readonly watch: AbortController;
}

let handBack: HandBack | undefined;

function giveBack(from: Element | null, holder: HTMLElement): void {
  if (from === null || from === document.body) holder.blur();
  else if (from instanceof HTMLElement && from.isConnected) from.focus();
}

function handBackOnEscape(
  row: Element,
  trigger: HTMLElement,
  from: Element | null,
  more?: HTMLElement
): AbortSignal {
  handBack?.watch.abort();
  const watch = new AbortController();
  handBack = { from, row, trigger, watch };
  const { signal } = watch;
  const openers = more === undefined ? [trigger] : [trigger, more];
  const closed = new MutationObserver(() => {
    if (openers.some((opener) => opener.getAttribute("aria-expanded") !== "true")) watch.abort();
  });
  for (const opener of openers) closed.observe(opener, { attributeFilter: ["aria-expanded"] });
  signal.addEventListener("abort", () => {
    closed.disconnect();
    handBack = undefined;
  });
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
      giveBack(from, more ?? trigger);
    },
    { signal }
  );
  return signal;
}

export function keepHandBack(row: Element): boolean {
  if (handBack?.row !== row || handBack.trigger.isConnected) return false;
  const { from, trigger, watch } = handBack;
  const moved = controlIn(row, CONTROL.displayMenu);
  if (moved !== null) handBackOnEscape(row, moved, from);
  else {
    watch.abort();
    if (focusOnDocument()) giveBack(from, trigger);
  }
  return moved !== null || from === null || from.isConnected;
}

function openPanel(
  row: Element,
  trigger: HTMLElement,
  from: Element | null,
  more?: HTMLElement
): AbortSignal {
  const watched = handBackOnEscape(row, trigger, from, more);
  if (trigger.getAttribute("aria-expanded") !== "true") {
    trigger.click();
    return watched;
  }
  const panel = panelOf(trigger);
  if (panel !== null) (firstFocusableIn(panel, () => true) ?? panel).focus();
  return watched;
}

function moreHolding(row: Element, name: KeyedControl): HTMLElement | null {
  const held = name === CONTROL.displayMenu && row.hasAttribute(DISPLAY_IN_MORE);
  return held ? controlIn(row, CONTROL.moreMenu) : null;
}

function openInMore(row: Element, more: HTMLElement, name: KeyedControl): void {
  const from = document.activeElement;
  const watched = openPanel(row, more, from);
  const pressItem = () => {
    const panel = panelOf(more);
    const item = panel === null ? null : controlIn(panel, name);
    if (item !== null) openPanel(row, item, from, more);
  };
  const drawn = new MutationObserver(pressItem);
  drawn.observe(document.body, { childList: true, subtree: true });
  watched.addEventListener("abort", () => drawn.disconnect());
  pressItem();
}

export function openRowControl(row: Element, name: KeyedControl): boolean {
  const trigger = controlIn(row, name);
  if (trigger !== null) {
    openPanel(row, trigger, document.activeElement);
    return true;
  }
  const more = moreHolding(row, name);
  if (more === null) return false;
  openInMore(row, more, name);
  return true;
}

export function useControlRowKeys(
  scope: ControlRowScope | undefined,
  rowRef: RefObject<HTMLElement | null>
): void {
  useLayoutEffect(() => {
    const row = rowRef.current;
    return () => {
      if (handBack?.row !== row) return;
      const { from, trigger, watch } = handBack;
      watch.abort();
      queueMicrotask(() => {
        if (focusOnDocument()) giveBack(from, trigger);
      });
    };
  }, [rowRef]);
  const binding = ({ action }: RowAction, name: KeyedControl): ActionBinding => ({
    action,
    effect: "moves the reader",
    run: () => {
      if (rowRef.current !== null) openRowControl(rowRef.current, name);
    },
    suppressRepeat: true,
    when: () => {
      const row = rowRef.current;
      if (row === null || (controlIn(row, name) ?? moreHolding(row, name)) === null) return false;
      return scope !== "dialog" || innermostModal()?.contains(row) === true;
    },
  });
  const bindings: ActionBinding[] = [];
  if (scope !== undefined) {
    const { display, filter } = ROW_ACTIONS[scope];
    bindings.push(binding(filter, CONTROL.panelTrigger));
    if (display !== undefined) bindings.push(binding(display, CONTROL.displayMenu));
  }
  useKeymap(scope ?? "global", bindings);
}
