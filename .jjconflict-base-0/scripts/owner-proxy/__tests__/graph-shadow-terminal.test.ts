import { beforeEach, expect, test } from "bun:test";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { GraphEntry } from "../graph/entry.ts";
import { main } from "../graph/shadow.ts";
import { A, CLOSE, fenced, harness, openItem, readEntries } from "./fixtures/shadow-harness.ts";

const scratch = temporaryDirectories("graph-shadow-terminal");
let state: string;
beforeEach(() => {
  state = scratch();
});

function entries(): GraphEntry[] {
  return readEntries(state);
}

test("the wake and the report print a judge's text with no terminal escape codes", async () => {
  const reason = "Settled.\u001b[2J\u001b]0;owned\u0007 Done.\u009b31m";
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced({ ...CLOSE, reason }) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  await main(["report", "--state", state], h.deps);
  // C0 controls but tab and line feed, DEL and the C1 controls, by code point.
  const control = (code: number) =>
    (code < 0x20 && code !== 0x09 && code !== 0x0a) || (code >= 0x7f && code <= 0x9f);
  const printed = h.output.join("\n");
  expect([...printed].filter((c) => control(c.charCodeAt(0)))).toEqual([]);
  // Control: the same check finds each code the judge's text held.
  expect([...reason].filter((c) => control(c.charCodeAt(0)))).toHaveLength(4);
  expect(h.output.filter((line) => line.includes("Settled.[2J]0;owned Done.31m"))).toHaveLength(2);
  // The log keeps the judge's words as they came.
  expect(entries().at(-1)?.reason).toBe(reason);
});

test("the wake and the report print a judge's text with no bidirectional format character, and keep its tab and line feed", async () => {
  // The Arabic letter mark, the two directional marks, the embeddings, overrides and their pop,
  // and the isolates and their pop: each can reorder the text printed after it.
  const bidi = [
    "\u061c",
    "\u200e",
    "\u200f",
    "\u202a",
    "\u202b",
    "\u202c",
    "\u202d",
    "\u202e",
    "\u2066",
    "\u2067",
    "\u2068",
    "\u2069",
  ];
  const reason = `Settled\t${bidi.join("x")} by\nthe owner.`;
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced({ ...CLOSE, reason }) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const wakeOutput = h.output.join("\n");
  h.output.length = 0;
  await main(["report", "--state", state], h.deps);
  for (const printed of [wakeOutput, h.output.join("\n")]) {
    expect(bidi.filter((c) => printed.includes(c))).toEqual([]);
    // Each did print the judge's text.
    expect(printed).toContain("xxxxxxxxxxx by");
  }
  // Control: the judge's text held each of them.
  expect(bidi.filter((c) => reason.includes(c))).toEqual(bidi);
  // The report prints the reason as it came, less those characters.
  expect(
    h.output.filter((line) => line.endsWith("Settled\txxxxxxxxxxx by\nthe owner."))
  ).toHaveLength(1);
  expect(entries().at(-1)?.reason).toBe(reason);
});
