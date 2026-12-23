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

test("a cut inside a mention moves back to the link's start", () => {
  const text = "ask [@Planner](dispatch://agent/planner-session) about it";
  expect(headRefs(text, 20, "…")).toBe("ask…");
  expect(headRefs(text, 9, "…")).toBe("ask…");
  expect(headRefs(text, 40, "…")).toBe("ask…");
});

test("a cut inside an address moves back to the address's start", () => {
  expect(headRefs("see dispatch://CORE-1/spec now", 20, "…")).toBe("see…");
  expect(headRefs("see [the plan](dispatch://CORE-1/spec) now", 30, "…")).toBe("see…");
});

test("a cut inside a bare key moves back to the key's start", () => {
  expect(headRefs("fix it in CORE-1234 today", 15, "…")).toBe("fix it in…");
});

test("a head that would read a reference the text does not write moves back", () => {
  expect(headRefs("see CORE-12x4 now", 12, "…")).toBe("see…");
});

test("a text with no reference is cut by length, as a text at or under the bound is left whole", () => {
  expect(headRefs("plain words that run on and on", 10, "…")).toBe("plain wor…");
  expect(headRefs("plain words", 11, "…")).toBe("plain words");
  expect(headRefs("CORE-1 and plain words after it", 15, "…")).toBe("CORE-1 and pla…");
});

test("a text that opens with a reference longer than the bound keeps the cut by length", () => {
  expect(headRefs("dispatch://CORE-1/spec#b-abc and more", 10, "…")).toBe("dispatch:…");
});

test("a code span whose closing backtick ends the window counts as crossing the cut", () => {
  expect(headRefs(`See \`${"x".repeat(1028)}\`\` and more`, 10, "…")).toBe("See…");
});

test("the bound counts characters, so no cut splits one", () => {
  expect(headRefs("😀😀😀😀 words", 4, "…")).toBe("😀😀😀…");
});

test("closing a cut code span steps back over a lone low surrogate without dropping its neighbor", () => {
  expect(headRefs("`ab\uDC00cd` and more", 5, "…")).toBe("`ab`…");
});
