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

let handBack: AbortController | undefined;

function handBackOnEscape(trigger: HTMLElement): void {
  const from = document.activeElement;
  handBack?.abort();
  const watch = new AbortController();
  handBack = watch;
  let escaped = false;
  const noteAct = (event: Event) => {
    escaped = event instanceof KeyboardEvent && event.key === "Escape";
  };
  const acts = { capture: true, signal: watch.signal };
  window.addEventListener("keydown", noteAct, acts);
  window.addEventListener("pointerdown", noteAct, acts);
  trigger.addEventListener(
    "focus",
    () => {
      watch.abort();
      if (!escaped) return;
      if (from === null || from === document.body) trigger.blur();
      else if (from instanceof HTMLElement && from.isConnected) from.focus();
    },
    { signal: watch.signal }
  );
}

export function openRowControl(row: Element, name: ControlName): boolean {
  const trigger = controlIn(row, name);
  if (trigger === null) return false;
  handBackOnEscape(trigger);
  if (trigger.getAttribute("aria-expanded") !== "true") {
    trigger.click();
    return true;
  }
  const panel = panelOf(trigger);
  if (panel !== null) (firstFocusableIn(panel, () => true) ?? panel).focus();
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
      if (row === null || controlIn(row, name) === null) return false;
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
