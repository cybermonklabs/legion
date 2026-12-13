import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { headRefs } from "./head-refs";
import { warmMarkdownRenderer } from "./markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** One cut the server's `mentions.HeadRefs` and this twin are both held to: `text` cut at `limit`
 *  characters with `ellipsis`, read against the deployment at `origin` (none known where it is
 *  absent), gives `head`. */
interface HeadRow {
  readonly name: string;
  readonly text: string;
  readonly limit: number;
  readonly ellipsis: string;
  readonly origin?: string;
  readonly head: string;
}

/** The one table of those cuts, read from where the server's tests read it
 *  (`TestHeadRefsMatchesTheSharedHeadTable` in `text/mentions/runes_test.go`), so the two copies of the
 *  rule cannot drift apart: a row either copy cuts otherwise fails here or there. */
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

/** The rows of the server's table whose head is not the one the one parser and the one
 *  serializer give, with that head, by the row's name. Three rows held goldmark's link reading
 *  (`pmdoc`'s link parser): the engine reads `[x](https://example.com/a,[y](… "T")` as no link at
 *  `[x]`, whose `(` never closes, and `[y](…)` as a link of its own, and reads
 *  `[x](a (T [y](…))` as one link to `a` whose title runs to the first `)`. Three rows held the
 *  closing a hand writer wrote: the serializer writes a cut code span with the fewest backticks
 *  its content allows, so `#q` fits where the source's two-backtick run left no room, and it
 *  escapes a bracket the cut words leave open, so a link whose words lose their `]` closes as a
 *  link rather than falling back to the cut by length. */
const ENGINE_HEADS: Readonly<Record<string, string>> = {
  "a cut in the words of a bracket an unbalanced address holds":
    "see [x](https://example.com/a,[y…",
  "a code span opening the text whose content has no room beside its closing backticks keeps only its opening ones":
    "  `#q`",
  "a link opening the text whose cut words would leave a bracket open keeps its rune cut":
    "[@Alice \\[](dispatch://agent/s1)…",
  "a link whose address opens a parenthesis it does not close before its title crossing the cut":
    "see [x](https://exa…",
  "a text opening with a double-backtick span past the bound closes it with two":
    "`dispatch://CORE-1 holds`…",
  "a title in parentheses that opens another is no title, so the link inside it is one of its own":
    "see…",
};

test("every row of the server's head table is cut as the one parser reads its links", () => {
  expect(HEAD_ROWS.length).toBeGreaterThan(0);
  const differing = HEAD_ROWS.flatMap((row) => {
    const head = headRefs(
      row.text,
      row.limit,
      row.ellipsis,
      row.origin === undefined ? [] : [row.origin]
    );
    const want = ENGINE_HEADS[row.name] ?? row.head;
    return head === want ? [] : [{ got: head, name: row.name, want }];
  });
  expect(differing).toEqual([]);
  expect(
    HEAD_ROWS.filter((row) => ENGINE_HEADS[row.name] !== undefined)
      .map((row) => row.name)
      .sort()
  ).toEqual(Object.keys(ENGINE_HEADS).sort());
});

// A head drawn as its characters must not end in half a reference: a cut inside one moves back
// to where it starts, the inline link around it taken whole, and drops the spaces before it.
test("a cut inside a mention moves back to the link's start", () => {
  const text = "ask [@Planner](dispatch://agent/planner-session) about it";
  expect(headRefs(text, 20, "…")).toBe("ask…");
  // The cut in the mention's words, and in its address, are both inside the one link.
  expect(headRefs(text, 9, "…")).toBe("ask…");
  expect(headRefs(text, 40, "…")).toBe("ask…");
});

test("a cut inside an address moves back to the address's start", () => {
  expect(headRefs("see dispatch://CORE-1/spec now", 20, "…")).toBe("see…");
  // A link worded by its author is taken whole as well.
  expect(headRefs("see [the plan](dispatch://CORE-1/spec) now", 30, "…")).toBe("see…");
});

test("a cut inside a bare key moves back to the key's start", () => {
  expect(headRefs("fix it in CORE-1234 today", 15, "…")).toBe("fix it in…");
});

// The head with the ellipsis after it must not read a reference the text does not write:
// `CORE-12` of `CORE-12x4`, which is no key, would read as a working link to another issue.
test("a head that would read a reference the text does not write moves back", () => {
  expect(headRefs("see CORE-12x4 now", 12, "…")).toBe("see…");
});

test("a text with no reference is cut by length, as a text at or under the bound is left whole", () => {
  expect(headRefs("plain words that run on and on", 10, "…")).toBe("plain wor…");
  expect(headRefs("plain words", 11, "…")).toBe("plain words");
  // A reference that ends before the cut is no reason to move it.
  expect(headRefs("CORE-1 and plain words after it", 15, "…")).toBe("CORE-1 and pla…");
});

// A head of nothing tells a reader less than half a reference does.
test("a text that opens with a reference longer than the bound keeps the cut by length", () => {
  expect(headRefs("dispatch://CORE-1/spec#b-abc and more", 10, "…")).toBe("dispatch:…");
});

// A code span is the one parser's reading of the whole text, never of a window of it: after the
// 1,028 x's the text writes a run of two backticks, which closes no span the run of one before
// them opened, so the text holds no code span and the cut by length stands.
test("a code span is the parser's reading of the whole text, past the window", () => {
  expect(headRefs(`See \`${"x".repeat(1028)}\`\` and more`, 10, "…")).toBe("See `xxxx…");
  // A span the whole text closes past the window crosses the cut, which moves back to its run.
  expect(headRefs(`See \`${"x".repeat(1028)}\` and more`, 10, "…")).toBe("See…");
});

test("the bound counts characters, so no cut splits one", () => {
  expect(headRefs("😀😀😀😀 words", 4, "…")).toBe("😀😀😀…");
});

test("closing a cut code span steps back over a lone low surrogate without dropping its neighbor", () => {
  expect(headRefs("`ab\uDC00cd` and more", 5, "…")).toBe("`ab`…");
});
