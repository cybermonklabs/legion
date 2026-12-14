import { test } from "bun:test";
import { cleanup } from "@testing-library/react";

import { jump } from "../../__tests__/fake-clock";
import { MEANING_PAUSE_MS } from "../search/useTieredSearch";
import { REF_PICKER_KIND_NAMES, type RefPickerKind } from "./ref-picker";

/** The labels used by row assertions, independent of the popover's layout. */
export function pickerTestKind(kind: RefPickerKind): string {
  return kind === "person" ? "People" : `${REF_PICKER_KIND_NAMES[kind]}s`;
}

/** Moves both picker timers on the fake clock, inside act. */
export async function settleRefPickerSearch(): Promise<void> {
  await jump(MEANING_PAUSE_MS);
}

/** Unmounts the picker before Bun gives the event loop a turn between the row and `afterEach`.
 *  Rows that need the search itself move the fake clock. */
export function refPickerTest(name: string, body: () => Promise<void>): void {
  test(name, async () => {
    try {
      await body();
    } finally {
      cleanup();
    }
  });
}
