import { expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";

import { usePanelDismiss } from "./usePanelDismiss";

// The Escape that ends an IME composition is the composition's: the open panel stays open, the
// focus stays where it is, and the key goes on to the view behind. An Escape after the
// composition closes the panel and puts the focus back on its trigger.
test("an Escape that ends an IME composition leaves the open panel open", () => {
  const trigger = document.createElement("button");
  const panel = document.createElement("div");
  const field = document.createElement("input");
  panel.append(field);
  document.body.append(trigger, panel);
  const changes: boolean[] = [];
  const behind: KeyboardEvent[] = [];
  const hearBehind = (event: KeyboardEvent) => behind.push(event);
  window.addEventListener("keydown", hearBehind);
  const view = renderHook(() =>
    usePanelDismiss({
      onOpenChange: (open) => changes.push(open),
      open: true,
      panelRef: { current: panel },
      triggerRef: { current: trigger },
    })
  );
  try {
    field.focus();
    // user-event has no form for a key that ends a composition, so the event is made by hand.
    field.dispatchEvent(
      new KeyboardEvent("keydown", {
        bubbles: true,
        cancelable: true,
        isComposing: true,
        key: "Escape",
      })
    );
    expect(changes, "the Escape that ended a composition closed the panel").toEqual([]);
    expect(document.activeElement, "that Escape moved the focus").toBe(field);
    expect(behind.length, "that Escape stopped short of the view behind").toBe(1);

    field.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Escape" })
    );
    expect(changes).toEqual([false]);
    expect(document.activeElement).toBe(trigger);
    expect(behind.length, "the panel's Escape reached the view behind").toBe(1);
  } finally {
    view.unmount();
    window.removeEventListener("keydown", hearBehind);
    trigger.remove();
    panel.remove();
  }
});

// A panel opened from a control inside the popover - a Snooze's shared list among a phone reading
// view's More controls - is portalled to the body, outside the popover's element. While the hook
// counts it, a press in it is no press outside the popover, which stays open; once it has gone, a
// press where it stood closes the popover as any press outside does.
test("a press in a panel opened from inside the popover leaves it open, and once that panel has gone a press there closes it", () => {
  const trigger = document.createElement("button");
  const panel = document.createElement("div");
  const list = document.createElement("div");
  const option = document.createElement("button");
  list.append(option);
  document.body.append(trigger, panel, list);
  const changes: boolean[] = [];
  const view = renderHook(() =>
    usePanelDismiss({
      onOpenChange: (open) => changes.push(open),
      open: true,
      panelRef: { current: panel },
      triggerRef: { current: trigger },
    })
  );
  try {
    const release = view.result.current(list);
    option.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    expect(changes, "a press in the panel opened from inside closed the popover").toEqual([]);
    release();
    option.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    expect(changes).toEqual([false]);
  } finally {
    view.unmount();
    trigger.remove();
    panel.remove();
    list.remove();
  }
});
