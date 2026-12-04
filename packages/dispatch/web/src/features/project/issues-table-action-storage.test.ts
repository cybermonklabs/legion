import { expect, test } from "bun:test";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { setPeriodForTests } from "../../lib/periods";
import { readTableAction, type TableAction, writeTableAction } from "./issues-table-action-storage";

test("a kept action is dropped once its injected lifetime passes, not before", async () => {
  const lifetimeMs = 79;
  setPeriodForTests("actionLifetime", lifetimeMs);
  await onFakeClock(async () => {
    const project = "ACTION-LIFETIME";
    const action: TableAction = {
      id: "started-1",
      keys: ["CORE-1"],
      kind: "startNext",
      project,
      startedAt: Date.now(),
      writes: {},
    };
    writeTableAction(project, action);
    try {
      await jump(lifetimeMs - 2);
      expect(readTableAction(project)).toEqual(action);
      await jump(0);
      expect(readTableAction(project)).toBeUndefined();
    } finally {
      writeTableAction(project, undefined);
    }
  });
});
