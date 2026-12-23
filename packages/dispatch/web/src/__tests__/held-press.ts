import { expect } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";

/** The name when `control` holds the focus, else the focused element's tag, so a failure prints
 *  `BODY` when the focus drops to the page body. */
export function focusedName(control: Element, name: string): string | undefined {
  return document.activeElement === control ? name : document.activeElement?.tagName;
}

export async function pressHeld(
  user: UserEvent,
  pressed: HTMLElement,
  {
    name,
    press = "{Enter}",
    sent,
    start = pressed,
  }: { name: string; press?: string; sent: () => number; start?: HTMLElement }
): Promise<void> {
  const takesText =
    pressed.matches("textarea, input") && !pressed.matches('[type="checkbox"], [type="radio"]');
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    act(() => start.focus());
    await user.keyboard(press);
    await waitFor(() => expect(sent()).toBe(1));
    if (start !== pressed) act(() => pressed.focus());
    expect(focusedName(pressed, name) ?? "nothing").toBe(name);
    expect(pressed.getAttribute("aria-disabled")).toBe("true");

    await user.keyboard(press);
    if (!takesText) await user.click(pressed);
    expect(sent()).toBe(1);
    expect(focusedName(pressed, name) ?? "nothing").toBe(name);
  } finally {
    stopFocusFixup();
  }
}

export function heldNotDisabled(
  control: Element & { readonly disabled: boolean },
  name: string
): boolean {
  if (control.disabled) throw new Error(`${name} is disabled, not held`);
  return control.getAttribute("aria-disabled") === "true";
}
