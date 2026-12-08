import { test } from "bun:test";
import { jump } from "@legion/design/testing/fake-clock";
import { act } from "@testing-library/react";
import { MEANING_PAUSE_MS } from "../search/useTieredSearch";
import { REF_PICKER_KIND_NAMES, type RefPickerKind } from "./ref-picker";

/** The labels used by row assertions, independent of the popover's layout. */
export function pickerTestKind(kind: RefPickerKind): string {
  return kind === "person" ? "People" : `${REF_PICKER_KIND_NAMES[kind]}s`;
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
 * assert a state that does not wait for the debounce's copy of the query. A timer still set when
 * a body ends fires in the turn Bun gives the event loop between the body and its `afterEach`,
 * outside act, and the preload's act rule fails the row on the update React reports
 * (`__tests__/setup.ts`); a wait in an `afterEach` comes too late, since that turn lies before
 * it. It shows only under CPU load, where the body ends before the timer fires.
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
