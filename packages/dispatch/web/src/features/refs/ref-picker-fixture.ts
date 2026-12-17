import { test } from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { jump } from "../../__tests__/fake-clock";
import { MEANING_PAUSE_MS } from "../search/useTieredSearch";
import { REF_PICKER_KIND_NAMES, type RefPickerKind } from "./ref-picker";

/** The labels used by row assertions, independent of the popover's layout. */
export function pickerTestKind(kind: RefPickerKind): string {
  return kind === "person" ? "People" : `${REF_PICKER_KIND_NAMES[kind]}s`;
}

/** The choices of an open reference picker, not its informational rows. Only a choice carries
 * `aria-selected` (`PickerGridRow`). With no open picker there are no choices. */
export function pickerTestRows(): HTMLElement[] {
  const grid = screen.queryByRole("grid", { name: "References" });
  return grid === null
    ? []
    : within(grid)
        .queryAllByRole("row")
        .filter((row) => row.hasAttribute("aria-selected"));
}

/** Drain both picker timers inside act. */
export async function settleRefPickerSearch(clock: "real" | "fake" = "real"): Promise<void> {
  if (clock === "fake") {
    await jump(MEANING_PAUSE_MS);
    return;
  }
  await act(async () => {
    await Bun.sleep(MEANING_PAUSE_MS);
  });
}

/**
 * A row of a file that mounts the reference picker: `bun:test`'s own, but its body ends by
 * letting the picker's search debounce run out inside act (`settleRefPickerSearch`). Most rows
 * assert a state that does not wait for the debounce's copy of the query. A timer still set and due
 * by the event-loop pass that ends the body runs in that pass, before `afterEach`, outside act
 * (docs/testing/the-act-rule-of-a-dispatch-unit-test.md), and the preload's act rule fails the row
 * on the update React reports (`__tests__/setup.ts`); a wait in an `afterEach` comes too late,
 * since that pass lies before it. It shows only under CPU load, where that pass comes late.
 */
export function refPickerTest(name: string, body: () => Promise<void>): void {
  test(name, async () => {
    try {
      await body();
    } finally {
      await settleRefPickerSearch();
    }
  });
}
