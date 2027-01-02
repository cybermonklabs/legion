import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { blockHead, headRefs } from "./head-refs";

interface HeadRow {
  readonly name: string;
  readonly text: string;
  readonly limit: number;
  readonly ellipsis: string;
  readonly origin?: string;
  readonly head: string;
}

const HEAD_ROWS: readonly HeadRow[] = JSON.parse(
  readFileSync(
    fileURLToPath(
      new URL(
        "../../../../../envoy/internal/dispatch/text/testdata/head-refs.json",
        import.meta.url
      )
    ),
    "utf8"
  )
);

test("every row of the server's head table is cut as the server cuts it", () => {
  expect(HEAD_ROWS.length).toBeGreaterThan(0);
  const differing = HEAD_ROWS.flatMap((row) => {
    const head = headRefs(
      row.text,
      row.limit,
      row.ellipsis,
      row.origin === undefined ? [] : [row.origin]
    );
    return head === row.head ? [] : [{ got: head, name: row.name, want: row.head }];
  });
  expect(differing).toEqual([]);
});

test("the bound counts characters, so no cut splits one", () => {
  expect(headRefs("😀😀😀😀 words", 4, "…")).toBe("😀😀😀…");
});

test("a block is named by its first 480 characters, and never by half of a reference", () => {
  const reference = "dispatch://CORE-1/spec#b-store";
  const whole = "😀".repeat(480);
  expect(blockHead(whole)).toBe(whole);
  expect(blockHead(`${whole}😀`)).toBe(whole);
  const fits = `${"x".repeat(479 - reference.length)} ${reference}`;
  expect(blockHead(`${fits} and more`)).toBe(fits);
  const words = "x".repeat(470);
  expect(blockHead(`${words} ${reference} and more`)).toBe(words);
  expect(blockHead(`${words} [the store of the notices](${reference})`)).toBe(words);
  expect(blockHead(`${"x".repeat(473)} CORE-12345 and more`)).toBe("x".repeat(473));
  expect(blockHead(`${words} \`${reference}\` and more`)).toBe(words);
});

test("closing a cut code span steps back over a lone low surrogate without dropping its neighbor", () => {
  expect(headRefs("`ab\uDC00cd` and more", 5, "…")).toBe("`ab`…");
});
