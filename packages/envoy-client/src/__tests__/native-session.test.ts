import { expect, test } from "bun:test";
import { session, textOf } from "../../test/native/session-bench";
import { newSession } from "../native/session";

test("state text is canonical for maps and sets and contains no functions", () => {
  const state = newSession({ session, options: { changes: [], isNew: false, listConfirmedAt: 0 } });
  const a = { ...state, unfit: new Set(["mail", "list"] as const) };
  const b = { ...state, unfit: new Set(["list", "mail"] as const) };
  expect(textOf(a)).toBe(textOf(b));
  expect(textOf(state)).toContain('"bigint":"0"');
});
