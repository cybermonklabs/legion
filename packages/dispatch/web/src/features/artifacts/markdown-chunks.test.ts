import { expect, test } from "bun:test";

import { chunkLines, markdownChunks } from "./markdown-chunks";

const block = (marker: string) => `## ${marker}\n\n${"word ".repeat(1_000).trim()}\n`;

test("a short file stays one chunk", () => {
  const text = "# One\n\nTwo\n";
  expect(markdownChunks(text)).toEqual([text]);
});

test("a long file splits between blocks and keeps every line", () => {
  const text = Array.from({ length: 12 }, (_, index) => block(`Heading ${index}`)).join("\n");
  const chunks = markdownChunks(text);
  expect(chunks.length).toBeGreaterThan(1);
  expect(chunks.join("\n")).toBe(text);
  for (const chunk of chunks) expect(chunk.startsWith("## Heading")).toBe(true);
});

test("a list, a quote and a table stay whole", () => {
  const filler = `${block("Filler")}\n`;
  const list = `- one\n\n- two\n\n- three\n`;
  const quote = `> said\n\n> again\n`;
  const table = `| a | b |\n| --- | --- |\n\n| 1 | 2 |\n`;
  for (const body of [list, quote, table]) {
    const chunks = markdownChunks(`${filler}${body}`);
    const holder = chunks.find((chunk) => chunk.includes(body.split("\n")[0] ?? ""));
    expect(holder).toBeDefined();
    expect(holder).toContain(body.trimEnd());
  }
});

test("a fenced block keeps its blank lines", () => {
  const fence = "```\nfirst\n\nsecond\n```\n";
  const chunks = markdownChunks(`${block("Filler")}\n${fence}`);
  const holder = chunks.find((chunk) => chunk.includes("```"));
  expect(holder).toContain(fence.trimEnd());
});

test("the line count counts the last line", () => {
  expect(chunkLines("one\ntwo\n")).toBe(3);
  expect(chunkLines("one")).toBe(1);
});

test("a split at every blank line breaks the blocks this one keeps", () => {
  const naive = (text: string) => text.split(/\n\s*\n/u);
  const body = `${block("Filler")}\n- one\n\n- two\n`;
  expect(naive(body).some((chunk) => chunk.includes("- one") && chunk.includes("- two"))).toBe(
    false
  );
  expect(
    markdownChunks(body).some((chunk) => chunk.includes("- one") && chunk.includes("- two"))
  ).toBe(true);
});

test("a paragraph longer than a chunk stays one chunk", () => {
  const line = "a generated line of a text file, numbered at its end: 0000000";
  const text = `${line}\n`.repeat(2_000);
  expect(markdownChunks(text)).toEqual([text]);
});

test("each later chunk carries the file's link definitions", () => {
  const body = Array.from({ length: 12 }, (_, index) => block(`Heading ${index}`)).join("\n");
  const text = `${body}\n[home]: https://example.invalid/home\n\n${block("Last")}`;
  const chunks = markdownChunks(text);
  expect(chunks.length).toBeGreaterThan(1);
  for (const chunk of chunks) expect(chunk).toContain("[home]: https://example.invalid/home");
});
