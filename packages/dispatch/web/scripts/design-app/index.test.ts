import { expect, test } from "bun:test";
import { mkdtemp, rmdir } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { readCallers, verifyCallers } from "./index";

test("an empty registry cannot certify a page", async () => {
  const empty = await mkdtemp(join(tmpdir(), "dispatch-design-"));
  try {
    await expect(readCallers(empty)).rejects.toThrow("UNKNOWN");
  } finally {
    await rmdir(empty);
  }
});

test("a missing application seed reports the caller and its uncovered state", async () => {
  const entries = await readCallers();
  const caller = entries[0];
  if (!caller) throw new Error("No application callers");
  const drivers = new Map(entries.map(entry => [entry.name, entry.states]));
  verifyCallers(entries, drivers);
  expect(() => verifyCallers([...entries, { ...caller, name: "another row" }], drivers)).toThrow("another row");
  expect(() => verifyCallers([{...caller, states: [...caller.states, "retry refused"]}], drivers)).toThrow("retry refused");
  expect(() => verifyCallers([...entries, caller], drivers)).toThrow("Duplicate caller");
});

test("a removed or repeated driver cannot cover the same caller", async () => {
  const entries = await readCallers();
  const [caller] = entries;
  expect(() => verifyCallers(entries, [])).toThrow(caller.name);
  expect(() => verifyCallers(entries, [
    [caller.name, caller.states],
    [caller.name, caller.states],
  ])).toThrow("Duplicate driver");
});
