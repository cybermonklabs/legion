import { expect } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";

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
  const focused = () =>
    document.activeElement === pressed ? name : (document.activeElement?.tagName ?? "nothing");
  const takesText =
    pressed.matches("textarea, input") && !pressed.matches('[type="checkbox"], [type="radio"]');
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    act(() => start.focus());
    await user.keyboard(press);
    await waitFor(() => expect(sent()).toBe(1));
    if (start !== pressed) act(() => pressed.focus());
    expect(focused()).toBe(name);
    expect(pressed.getAttribute("aria-disabled")).toBe("true");

    await user.keyboard(press);
    if (!takesText) await user.click(pressed);
    expect(sent()).toBe(1);
    expect(focused()).toBe(name);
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
