import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { headRefs } from "./head-refs";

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

test("closing a cut code span steps back over a lone low surrogate without dropping its neighbor", () => {
  expect(headRefs("`ab\uDC00cd` and more", 5, "…")).toBe("`ab`…");
});
