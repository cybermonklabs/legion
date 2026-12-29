import { expect, test } from "bun:test";
import { watch } from "../native/standstill";

test("a watch keeps its caller's identity and payload, and names the next deadline", () => {
  const gravest = { what: "disk", since: 40, detail: { path: "one" } };
  const first = { what: "network", since: 10, detail: { path: "two" } };
  const waits = [gravest, first];
  expect(watch(undefined, waits, 100).at).toBe(120_010);
  const starting = watch(undefined, waits, 120_010);
  expect(starting.still).toBe(first);
  expect(starting.news).toEqual({ kind: "stands", of: first });
  expect(starting.at).toBe(120_040);
  const continuing = watch(first, [gravest, { ...first, since: 0 }], 120_010);
  expect(continuing.still).toBe(first);
  expect(continuing.news).toBeUndefined();
  expect(watch(first, waits, 120_040).news).toEqual({ kind: "turns", of: gravest });
  expect(watch(first, [], 120_040).news).toEqual({ kind: "moves", of: first });
});
