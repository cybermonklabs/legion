import { expect } from "bun:test";
import { onlineManager } from "@tanstack/react-query";
import { act, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { SECOND_PRESS_MS } from "../features/writes/second-press";
import { afterFrameAndTasks } from "./frames";

export function focusedName(control: Element, name: string): string | undefined {
  return document.activeElement === control ? name : document.activeElement?.tagName;
}

/** How far past SECOND_PRESS_MS, on the real clock, outlastTheWriteHold lets a control stay held:
 *  room for waitFor's polls and a busy machine, well short of a second hold. */
export const WRITE_HOLD_MARGIN_MS = 250;

/** Waits, on the real clock, until control loses `mark`, and fails if it still has it
 *  WRITE_HOLD_MARGIN_MS past SECOND_PRESS_MS from the call: for SECOND_PRESS_MS after a write of a
 *  card settles, the card holds the controls of its other actions busy (AskSubmitGuard.holds).
 *  Call it once the write has settled; watch aria-busy where a refusal of its own may keep the
 *  control disabled. */
export async function outlastTheWriteHold(
  control: () => Element,
  mark: "aria-busy" | "aria-disabled" = "aria-disabled"
): Promise<void> {
  await waitFor(() => expect(control()).not.toHaveAttribute(mark), {
    timeout: SECOND_PRESS_MS + WRITE_HOLD_MARGIN_MS,
  });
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

export async function pressWithoutConnection(
  user: UserEvent,
  pressed: HTMLElement,
  name: string,
  presses = 1
): Promise<void> {
  const online = onlineManager.isOnline();
  try {
    act(() => {
      pressed.focus();
      onlineManager.setOnline(false);
    });
    for (let press = 1; press <= presses; press += 1) {
      await user.keyboard("{Enter}");
      await afterFrameAndTasks();
      expect(focusedName(pressed, name) ?? "nothing").toBe(name);
    }
  } finally {
    await act(async () => onlineManager.setOnline(online));
  }
}

export async function tabComesBackTo(user: UserEvent, control: HTMLElement): Promise<boolean> {
  act(() => control.focus());
  if (document.activeElement !== control) throw new Error("The control did not take the focus");
  await user.tab();
  if (document.activeElement === control) throw new Error("Tab did not leave the control");
  await user.tab({ shift: true });
  return document.activeElement === control;
}

export function heldNotDisabled(
  control: Element & { readonly disabled: boolean },
  name: string
): boolean {
  if (control.disabled) throw new Error(`${name} is disabled, not held`);
  return control.getAttribute("aria-disabled") === "true";
}

export const SECOND_PRESSES = [
  "in the same tick",
  "while the first is out",
  "as a key repeat",
] as const;

export async function pressSendTwice(
  user: UserEvent,
  target: HTMLElement,
  second: (typeof SECOND_PRESSES)[number],
  sent: () => number
): Promise<void> {
  const send = { bubbles: true, cancelable: true, code: "Enter", ctrlKey: true, key: "Enter" };
  if (second === "in the same tick") {
    act(() => {
      target.dispatchEvent(new KeyboardEvent("keydown", send));
      target.dispatchEvent(new KeyboardEvent("keydown", send));
    });
  } else if (second === "while the first is out") {
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(sent()).toBe(1));
    await user.keyboard("{Control>}{Enter}{/Control}");
  } else {
    await user.keyboard("{Control>}{Enter>}");
    await waitFor(() => expect(sent()).toBe(1));
    act(() => {
      (document.activeElement ?? target).dispatchEvent(
        new KeyboardEvent("keydown", { ...send, repeat: true })
      );
    });
    await user.keyboard("{/Enter}{/Control}");
  }
  await act(async () => {
    await new Promise((settle) => setTimeout(settle, 50));
  });
}
