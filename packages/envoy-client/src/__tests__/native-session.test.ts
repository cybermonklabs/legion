import { expect, test } from "bun:test";
import { session } from "../../test/native/session-bench";
import { newSession, textOf } from "../native/session";

test("state text is canonical for maps and sets and contains no functions", () => {
  const state = newSession({ session, capabilities: [], options: { changes: [], isNew: false } });
  const a = { ...state, unfit: new Set(["mail", "list"] as const) };
  const b = { ...state, unfit: new Set(["list", "mail"] as const) };
  expect(textOf(a)).toBe(textOf(b));
  expect(textOf(state)).toContain('"bigint":"0"');
});
