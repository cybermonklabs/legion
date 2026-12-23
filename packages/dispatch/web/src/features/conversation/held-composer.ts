import type { KeyboardEvent } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";

export const MOVING_KEYS: Readonly<Record<string, true>> = {
  ArrowDown: true,
  ArrowLeft: true,
  ArrowRight: true,
  ArrowUp: true,
  End: true,
  Home: true,
  PageDown: true,
  PageUp: true,
  Tab: true,
};

export function heldFromBrowser(event: KeyboardEvent): boolean {
  const { key } = event;
  if (key === "Enter" || key === "Escape") return true;
  if (event.ctrlKey || event.metaKey) return key.toLowerCase() === "k";
  return key.length === 1 || key === "Backspace" || key === "Delete";
}

export function sendOnEnter(
  event: KeyboardEvent<HTMLTextAreaElement>,
  pickerOpen: boolean,
  send: () => void
): void {
  if (inputMethodKey(event)) return;
  if (event.key !== "Enter" || event.shiftKey) return;
  if (pickerOpen && !event.ctrlKey && !event.metaKey) return;
  event.preventDefault();
  send();
}
