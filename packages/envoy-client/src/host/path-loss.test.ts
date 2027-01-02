import { expect, test } from "bun:test";
import { tellsPathLoss } from "./path-loss";
import { T0 } from "./records-test-fixtures";
import { World } from "./session-mail-host-test-fixtures";

test("without the native path's servers the number is saved once the agent has the line, and the line comes once in a program", async () => {
  const world = new World({ kind: "native-session", payload: { connectedAt: T0 } });
  const shown: string[] = [];
  const failures: unknown[] = [];
  let isShown = false;
  let isOpen = false;
  const onPath = tellsPathLoss({
    record: async () => (isOpen ? world.openRecord() : undefined),
    show: async (text) => {
      shown.push(text);
      return isShown;
    },
    failed: (error) => failures.push(error),
  });
  const saved = async (place: number | null) => {
    onPath("relay", place);
    await world.settle();
    return (await world.view()).native.pathAnswer;
  };
  expect([await saved(0), shown.length]).toEqual([undefined, 0]);
  isOpen = true;
  expect([await saved(null), shown.length]).toEqual([undefined, 0]);
  expect([await saved(0), shown.length]).toEqual([undefined, 1]);
  isShown = true;
  expect([await saved(0), shown.length]).toEqual([{ path: "relay", place: 0 }, 2]);
  expect([await saved(0), shown.length]).toEqual([{ path: "relay", place: 0 }, 2]);
  expect(shown[0]).toContain("Messages to this session since");
  expect(failures).toEqual([]);
});
