import { test } from "bun:test";

import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { MEANING_PAUSE_MS } from "../search/useTieredSearch";
import { REF_PICKER_KIND_NAMES, type RefPickerKind } from "./ref-picker";

export function pickerTestKind(kind: RefPickerKind): string {
  return kind === "person" ? "People" : `${REF_PICKER_KIND_NAMES[kind]}s`;
}

export async function settleRefPickerSearch(): Promise<void> {
  await jump(MEANING_PAUSE_MS);
}

export function refPickerFakeClockTest(name: string, body: () => Promise<void>): void {
  test(name, () =>
    onFakeClock(async () => {
      try {
        await body();
      } finally {
        await settleRefPickerSearch();
      }
    })
  );
}
