/**
 * The newline key's split inside marks on the module's own interface (`markSplit`): for a text and
 * a caret, the bytes each side's choices write, the split item's words with their closing
 * delimiters and the new item's opening delimiters with its words, and what GFM reads of each side
 * (`markdownBlocks`), which must keep every mark the person's words had there.
 */

import { expect, test } from "bun:test";

import { editedText } from "./textarea-list-edits";
import { type Mark, splitMarks } from "./textarea-list-inline";
import { markSplit, STATE_BOUND } from "./textarea-list-newline-mark-split";
import { paragraphRuns } from "./textarea-list-pairing";
import { type Inline, markdownBlocks } from "./textarea-list-reading";

/** The words of the first paragraph of the first list item of `markdown`. */
function itemWords(markdown: string): readonly Inline[] {
  const list = markdownBlocks(markdown)[0];
  const paragraph = list?.type === "list" ? list.children[0]?.children[0] : undefined;
  return paragraph?.type === "paragraph" ? paragraph.children : [];
}

const KINDS: Readonly<Record<string, string>> = {
  delete: "d",
  emphasis: "e",
  link: "link",
  linkReference: "r",
  strong: "s",
};

/** The words `nodes` as text with each mark around its words: `«e|…»` emphasis, `«s|…»` strong,
 *  `«d|…»` strikethrough, `«r|…»` a link reference. */
function reading(nodes: readonly Inline[]): string {
  return nodes
    .map((node) => {
      if (node.type === "text") return node.value;
      if (node.type === "inlineCode") return `«code|${node.value}»`;
      if ("children" in node) return `«${KINDS[node.type] ?? node.type}|${reading(node.children)}»`;
      return `«${node.type}»`;
    })
    .join("");
}

/** The module's choices for the split of `text` at `caret` (`markSplit`), with the marks the cut
 *  stands in and where the two sides' words end and start. The split item's words end before the
 *  blanks before the caret inside a mark and the new item's words start past those after it,
 *  unless `cut` and `resume` say where. */
function decide(
  text: string,
  caret: number,
  place: { cut?: number; resume?: number; openingEscaped?: boolean } = {}
) {
  const words = itemWords(text);
  const { marks, place: at } = splitMarks(text, words, caret);
  const inner = marks.at(-1);
  const cut =
    place.cut ??
    (inner?.kind === "flanking"
      ? inner.wordsStart + text.slice(inner.wordsStart, at).trimEnd().length
      : at);
  const resume = place.resume ?? at + (/^[ \t]*/.exec(text.slice(at))?.[0].length ?? 0);
  const openingEscaped = place.openingEscaped ?? false;
  const result = markSplit(text, words, paragraphRuns(text, words), {
    after: "",
    before: "",
    cut,
    innerAfter: "]",
    innerBefore: "[",
    marks,
    openingEscaped,
    resume,
  });
  return { cut, marks, openingEscaped, result, resume, words };
}

/** The two sides of the split of `text` at `caret`, as the module's choices write them (`decide`),
 *  and what GFM reads of each, with the text's definitions after it. Where the new item's words
 *  open block syntax (`openingEscaped`), the escape pass's backslash goes before them unless the
 *  module escaped them. */
function split(
  text: string,
  caret: number,
  place: { cut?: number; resume?: number; openingEscaped?: boolean } = {}
) {
  const { cut, marks, openingEscaped, result, resume, words } = decide(text, caret, place);
  const written = (mark: Mark, closing: boolean) => {
    const spell = (closing ? result.left : result.right).get(mark.start);
    const delimiters = closing ? mark.close : mark.open;
    return spell === "none"
      ? ""
      : spell === undefined
        ? delimiters
        : delimiters.replace(/[*_~]/g, spell);
  };
  const from = words[0]?.position?.start.offset ?? 0;
  const to = words.at(-1)?.position?.end.offset ?? text.length;
  const escaped = result.rightEdits.some(
    (edit) => edit.start === resume && edit.text.startsWith("\\")
  );
  const left = `${editedText(text, result.leftEdits, from, cut)}${[...marks]
    .reverse()
    .map((mark) => written(mark, true))
    .join("")}`;
  const right = `${marks.map((mark) => written(mark, false)).join("")}${openingEscaped && !escaped ? "\\" : ""}${editedText(text, result.rightEdits, resume, to)}`;
  const definitions = text.includes("\n\n") ? text.slice(text.indexOf("\n\n")) : "";
  return {
    left,
    leftReads: reading(itemWords(`- ${left}${definitions}`)),
    right,
    rightReads: reading(itemWords(`- ${right}${definitions}`)),
  };
}

/** A row: the text, the caret, each side's bytes and what GFM reads of each. */
type Row = readonly [string, number, string, string, string, string];

const expectRows = (rows: readonly Row[], place: Parameters<typeof split>[2] = {}) => {
  for (const [text, caret, left, right, leftReads, rightReads] of rows) {
    expect({ caret, text, ...split(text, caret, place) }).toEqual({
      caret,
      left,
      leftReads,
      right,
      rightReads,
      text,
    });
  }
};

// Where GFM pairs the person's own delimiters with those the key writes as the person's marks, each
// side keeps them as written: `***` holding an emphasis and a strong pairs with the key's `***` in
// either nesting, and a literal `_` beside the cut keeps its neighbour `*` able to open, which a
// backslash before it would take away.
test("the split keeps the person's spelling where GFM pairs it as the person's marks", () => {
  expectRows([
    ["- ***w *x y* z***", 6, "***w***", "****x y* z***", "«e|«s|w»»", "«e|«s|«e|x y» z»»"],
    ["- *__*c d*__*", 11, "*__*c d*_*", "*_*", "«e|__»c d«e|_»", "«e|_»"],
    ["- ~~w ~~x y~~ z~~", 10, "~~w x~~", "~~y z~~", "«d|w x»", "«d|y z»"],
  ]);
});

// Where the person's spelling would read as other marks, as two emphases glued at both ends read as
// a strong, or a third segment of the key's block closes its first, the side takes the spelling with
// the fewest respelled marks, the person's character on the outer marks first; a reference, a
// footnote call or a picture after the marks is read with the text's definitions, as the box reads
// the whole text.
test("the split respells the fewest marks where the person's spelling reads otherwise", () => {
  const definitions = "\n\n[1]: /u\n[r]: /v\n[^1]: n";
  expectRows([
    ...(
      [
        ["[r][1]", "«r|r»"],
        ["[r]", "«r|r»"],
        ["[r][]", "«r|r»"],
        ["[^1]", "«footnoteReference»"],
        ["![i][1]", "«imageReference»"],
      ] as const
    ).map(
      ([after, reads]): Row => [
        `- **x * a* y** b ${after}${definitions}`,
        5,
        "*_x_*",
        `**\\* a* y** b ${after}`,
        "«e|«e|x»»",
        `«e|«e|* a» y»* b ${reads}`,
      ]
    ),
    ["- ******x***y***", 10, "_*****x*****_", "***y***", "«e|«e|«s|«s|x»»»»", "«e|«s|y»»"],
    [
      "- *a _b *c _d *e x y* d_ c* b_ a*",
      18,
      "*a _b *c _d *e x*_*_*",
      "*____y_ d_ c_ b_ a*",
      "«e|a «e|b «e|c «e|d «e|e x»»»»»",
      "«e|«e|«e|«e|«e|y» d» c» b» a»",
    ],
    [
      "- *a _b *c _d *e _f *g x y* f_ e* d_ c* b_ a*",
      24,
      "*a _b *c _d *e _f *g x*_*_*_*",
      "*****_*y* f_ e* d* c* b* a*",
      "«e|a «e|b «e|c «e|d «e|e «e|f «e|g x»»»»»»»",
      "«e|«e|«e|«e|«e|«e|«e|y» f» e» d» c» b» a»",
    ],
  ]);
});

// At a line's end the new item's words are the next line's, and a mark that closes right at the
// cut stands beside the key's closing delimiters there as inside the words.
test("the split at a line's end decides the delimiters as inside the words", () => {
  expectRows([["- **x * a*\n  y** b", 10, "*_x * a_*", "*y** b", "«e|«e|x * a»»", "«e|y»* b"]], {
    cut: 10,
    resume: 13,
  });
});

// GFM reads no run of three or more tildes, so a strikethrough right inside one, whose delimiters
// would stand beside the outer one's on a side, loses its own there.
test("the split drops a strikethrough's delimiters beside its outer strikethrough's", () => {
  expectRows([["- ~~w ~~x y~~ z~~", 5, "~~w~~", "~~x y z~~", "«d|w»", "«d|x y z»"]]);
});

// Only where no spelling keeps every mark does a side leave out the fewest emphases or strongs whose
// kind a mark over the same characters still gives them, the parent or one further out; every
// character keeps each kind of mark it had. Emphasis and strong alternating seven deep with their
// closers glued keep all seven at every caret by respelling, the person's closers included.
test("the split drops an emphasis or strong only where no spelling exists", () => {
  expectRows([
    [
      "- *a _b *c _d x y_*_*",
      15,
      "*a _b *c _d x_*_*",
      "_*_y_*_",
      "«e|a «e|b «e|c «e|d x»»»»",
      "«e|«e|«e|y»»»",
    ],
    [
      "- *a **b *c **z *x .y*******",
      18,
      "*a **b *c **z *x*******",
      "*****_.y_*****",
      "«e|a «s|b «e|c «s|z «e|x»»»»»",
      "«e|«s|«s|«e|.y»»»»",
    ],
  ]);
  const deep = "- a *w0 __w1 *w2 __w3 *w4 __w5 *w6 k*__*__*__* b";
  expectRows([
    [
      deep,
      34,
      "a *w0 __w1 *w2 __w3 *w4 __w5 *w6*__*__*__*",
      "*___*****_k_*****___* b",
      "a «e|w0 «s|w1 «e|w2 «s|w3 «e|w4 «s|w5 «e|w6»»»»»»»",
      "«e|«e|«s|«e|«s|«s|«e|k»»»»»»» b",
    ],
  ]);
  for (const caret of [30, 31, 32, 33, 34, 35]) {
    const { leftReads, rightReads } = split(deep, caret);
    expect({
      caret,
      left: leftReads.split("«").length - 1,
      right: rightReads.split("«").length - 1,
    }).toEqual({
      caret,
      left: caret <= 32 ? 6 : 7,
      right: 7,
    });
  }
});

// A footnote call is a construct of its own the split keeps whole: inside a strong or a link its
// brackets are punctuation beside the runs next to it, and it goes with the side it stands on.
test("the split keeps a footnote call whole on its side", () => {
  const strong = "- **x [^1] y**\n\n[^1]: n";
  const link = "- [a [^1] b](u)\n\n[^1]: n";
  const call = "«footnoteReference»";
  expectRows([
    [strong, 5, "**x**", "**[^1] y**", "«s|x»", `«s|${call} y»`],
    [strong, 6, "**x**", "**[^1] y**", "«s|x»", `«s|${call} y»`],
    [strong, 10, "**x [^1]**", "**y**", `«s|x ${call}»`, "«s|y»"],
    [strong, 11, "**x [^1]**", "**y**", `«s|x ${call}»`, "«s|y»"],
    [link, 4, "[a](u)", "[[^1] b](u)", "«link|a»", `«link|${call} b»`],
    [link, 5, "[a ](u)", "[[^1] b](u)", "«link|a »", `«link|${call} b»`],
    [link, 9, "[a [^1]](u)", "[b](u)", `«link|a ${call}»`, "«link|b»"],
    [link, 10, "[a [^1] ](u)", "[b](u)", `«link|a ${call} »`, "«link|b»"],
  ]);
});

// A literal run beside the key's delimiters takes backslashes, all of its characters on that side,
// only where leaving them out changes GFM's reading: at the edge it would join or block the key's
// run, a trail on the right or a lead on the left would pair by the rule of three, and a part of a
// backtick string the cut divides would open or close a code span.
test("the split escapes a literal run only where leaving it out changes the reading", () => {
  expectRows([
    ["- a_b_c d", 5, "a_b", "_c d", "a_b", "_c d"],
    ["- ~~x y e f ~~ a~~", 13, "~~x y e f \\~~~", "~~\\~ a~~", "«d|x y e f ~»", "«d|~ a»"],
    ["- *d *** x y* b", 6, "*d \\**", "*\\*\\* x y* b", "«e|d *»", "«e|** x y» b"],
    [
      "- __w **x * a* y** z__",
      15,
      "__w *_x * a_*__",
      "__*y*\\* z__",
      "«s|w «e|«e|x * a»»»",
      "«s|«e|y»* z»",
    ],
    ["- *a b** c", 4, "*a*", "*b** c", "«e|a»", "«e|b»* c"],
    [
      "- [*x ** a** y*](u) b",
      6,
      "[*x*](u)",
      "[*\\*\\* a*\\* y*](u) b",
      "«link|«e|x»»",
      "«link|«e|** a»* y*» b",
    ],
    [
      "- [*x ** a** y*](u) b",
      14,
      "[*x ** a** y](u)",
      "[*](u) b",
      "«link|«e|x ** a»* y»",
      "«link|*» b",
    ],
    [
      "- _b c **~~~ d d* _ a_",
      12,
      "_b c \\**~~~*_",
      "_*d d* _ a_",
      "«e|b c *«e|~~~»»",
      "«e|«e|d d» _ a»",
    ],
    ["- **a b* c", 5, "**a*", "*b* c", "*«e|a»", "«e|b» c"],
    ["- a ``x` y", 5, "a `", "\\`x` y", "a `", "`x` y"],
    ["- a ``x y", 5, "a `", "`x y", "a `", "`x y"],
    ["- a ```x`` y", 5, "a `", "\\`\\`x`` y", "a `", "``x`` y"],
    ["- `x ``y z", 6, "\\`x `", "`y z", "`x `", "`y z"],
    ["- x ``y z", 5, "x `", "`y z", "x `", "`y z"],
  ]);
});

// micromark resolves a link's words strikethrough first, and a paragraph's words in the order they
// first use each construct, a link's words included; a crossing of strikethrough and emphasis
// pairs only as that order makes it, so the split writes no escape for it.
test("the split reads micromark's resolver order, a link's words and those before them included", () => {
  expectRows([
    [
      "- [a *b ~c d* e~ f](u)",
      4,
      "[a](u)",
      "[*b ~c d* e~ f](u)",
      "«link|a»",
      "«link|*b «d|c d* e» f»",
    ],
    [
      "- [a *b ~c d* e~ f](u)",
      13,
      "[a *b ~c d*~](u)",
      "[~e~ f](u)",
      "«link|a *b «d|c d*»»",
      "«link|«d|e» f»",
    ],
    [
      "- [*a ~b c* d~ e](u) g",
      11,
      "[*a ~b c*~](u)",
      "[~d~ e](u) g",
      "«link|*a «d|b c*»»",
      "«link|«d|d» e» g",
    ],
    ...[19, 20].map(
      (caret): Row => [
        "- [~x~](u) *a ~b c* d~ e",
        caret,
        "[~x~](u) *a ~b c*~",
        "~d~ e",
        "«link|«d|x»» *a «d|b c*»",
        "«d|d» e",
      ]
    ),
    ...[19, 20].map(
      (caret): Row => [
        "- [_x_](u) ~a *b c~ d* e",
        caret,
        "[_x_](u) ~a *b c~*",
        "*d* e",
        "«link|«e|x»» ~a «e|b c~»",
        "«e|d» e",
      ]
    ),
    ...[23, 24].map(
      (caret): Row => [
        "- `k` [~x~](u) *a ~b c* d~ e",
        caret,
        "`k` [~x~](u) *a ~b c*~",
        "~d~ e",
        "«code|k» «link|«d|x»» *a «d|b c*»",
        "«d|d» e",
      ]
    ),
    [
      "- [a ~b *c d~ e* f](u)",
      13,
      "[a ~b *c d~](u)",
      "[e* f](u)",
      "«link|a «d|b *c d»»",
      "«link|e* f»",
    ],
  ]);
});

// A fixed mark whose closer the rule of three skips while the placed delimiters glued after it
// lengthen its run pairs on micromark's second pass inside the outer mark's pair, once the
// segment took those delimiters; the split takes those spellings as it takes any other.
test("the split reads a fixed mark that pairs only inside the outer mark's pair", () => {
  expectRows([
    [
      "- f g ~~ _*_____******_____x y_ e__ f g__ f g** a** b**_____ c d*_",
      28,
      "f g ~~ _*_____********___x___******_",
      "_**_______y_ e__ f g__ f g__ a** b**_____ c d*_",
      "f g ~~ «e|«e|_____»*«s|«s|«s|«e|«s|x»»»»»»",
      "«e|«s|«s|«s|«s|«e|y» e» f g» f g» a» b**»____ c d*_",
    ],
    [
      "- e ~~ __***_*_********_x y_********_*_***__ [r][1]\n\n[1]: /u\n[^1]: n",
      25,
      "e ~~ __***_*_*******x***__",
      "__**___y___******_*_***__ [r][1]",
      "e ~~ «s|«s|«e|_»_»**«e|«s|x»»»",
      "«s|«s|«e|«s|y»»»«e|«s|«e|_»_»»» «r|r»",
    ],
  ]);
});

// A word typed before a literal run the new item's words open with can unpair the mark after it
// (`Zed**x y*` reads no emphasis). Only backslashes keep it, which cost bytes the reading does not
// need; no spelling of the same cost holds both ways, so the split writes the literal run as is.
test("the split writes no backslash against a word typed before the new item's literal run", () => {
  expectRows([
    ["- ****x y*", 4, "**", "**x y*", "**", "*«e|x y»"],
    ["- _x ___y z_", 5, "_x ", "___y z_", "_x", "__«e|y z»"],
    ["- *x ***y z* b", 6, "*x *", "**y z* b", "*x *", "*«e|y z» b"],
    ["- ____x y__ b", 3, "_", "___x y__ b", "_", "_«s|x y» b"],
  ]);
});

// Where the escape pass puts a backslash before the new item's first character, as a code fence
// would open there, a run of tildes whose rest would still strike takes one before each tilde.
test("the split escapes the whole run the new item's words open with where one backslash leaves it striking", () => {
  expectRows(
    [
      ["- a ~~~x y~~ z~", 3, "a", "\\~\\~\\~x y~~ z~", "a", "~~~x y~~ z~"],
      ["- a ~~~x y z", 3, "a", "\\~~~x y z", "a", "~~~x y z"],
    ],
    { openingEscaped: true }
  );
});

const letter = (level: number) => String.fromCharCode(97 + (level % 26));

/** A nest of `n` marks whose openers `a` and `b` alternate with a word after each, and whose
 *  closers stand glued, innermost first, with the caret inside the innermost. */
function alternating(n: number, a: string, b: string): [string, number] {
  const open = Array.from({ length: n }, (_, i) => `${i % 2 === 0 ? a : b}w${i} `).join("");
  const close = Array.from({ length: n }, (_, i) => (i % 2 === 0 ? a : b))
    .reverse()
    .join("");
  const head = `- a ${open}k`;
  return [`${head} m${close} b`, head.length];
}

/** `n` strongs glued at both ends. */
function glued(n: number): [string, number] {
  return [`- ${"**".repeat(n)}x y${"**".repeat(n)}`, 2 + 2 * n + 1];
}

/** `n` worded levels alternating `*` and `_` over four emphases glued at the right side's start,
 *  whose split needs drops where `n` is not 1 more than a multiple of 3. */
function drop(n: number): [string, number] {
  const outer = Array.from({ length: n }, (_, i) => `${i % 2 === 0 ? "*" : "_"}${letter(i)} `);
  const closers = Array.from({ length: n }, (_, i) => ` ${letter(i)}${i % 2 === 0 ? "*" : "_"}`);
  const head = `- ${outer.join("")}*k _l *m _n x`;
  return [`${head} y_*_*${closers.reverse().join("")}`, head.length];
}

/** How each side spells the marks, outermost first: the character, or `0` for none. */
function spelled(spells: ReadonlyMap<number, string>): string {
  return [...spells.values()].map((spell) => (spell === "none" ? "0" : spell)).join("");
}

// A wider key, or a step that grows with the depth again, fails these rows: the widest step is the
// same at both depths, under a ceiling far below the bound. The drop shape's depths share their
// remainder by 3, which decides whether its split needs drops at all.
test("the pass's widest step grows with neither the depth nor the glue", () => {
  for (const [shape, shallow, deep] of [
    [(n: number) => alternating(n, "*", "__"), 40, 200],
    [(n: number) => alternating(n, "**", "_"), 40, 200],
    [glued, 32, 128],
    [drop, 12, 102],
  ] as const) {
    const widest = shape(shallow);
    const deeper = shape(deep);
    const first = decide(...widest).result.widest;
    const second = decide(...deeper).result.widest;
    expect({ text: deeper[0].slice(0, 40), widest: second }).toEqual({
      text: deeper[0].slice(0, 40),
      widest: first,
    });
    expect(second).toBeLessThanOrEqual(1000);
    expect(second).toBeLessThanOrEqual(STATE_BOUND);
  }
});

// Nests of about a thousand marks of the shapes whose deepest nests the browser Job times: each
// side's spelling, outermost first. The depth shares its remainder by 6 with the deepest drop shape
// the box admits (5,329), which decides the innermost spellings.
const LEVELS = 1003;
const NESTS: readonly [
  string,
  (n: number) => [string, number],
  (n: number) => [string, string],
][] = [
  [
    "*/__",
    (n) => alternating(n, "*", "__"),
    (n) => ["*_".repeat(n).slice(0, n), `__0_*___0_**0*__${"0_".repeat(n)}`.slice(0, n)],
  ],
  [
    "**/_",
    (n) => alternating(n, "**", "_"),
    (n) => {
      // The innermost marks' spelling turns with the depth's remainder by 6.
      const inner = ["__0_0", "__0_0_", "_", "__", "__0", "__0_"][n % 6];
      return [
        "*_".repeat(n).slice(0, n),
        `___**0*_***0*${"0*".repeat(n)}`.slice(0, n - inner.length) + inner,
      ];
    },
  ],
  ["*/*", (n) => alternating(n, "*", "*"), (n) => ["*".repeat(n), `_*_${"0".repeat(n - 3)}`]],
  ["**/**", (n) => alternating(n, "**", "**"), (n) => ["*".repeat(n), "*".repeat(n)]],
  ["drop", drop, (n) => [`${"*_".repeat(n).slice(0, n)}____`, `${"*".repeat(n + 1)}_*_`]],
];

for (const [name, shape, expected] of NESTS) {
  test(`the split spells a nest of ${LEVELS} ${name}`, () => {
    const { result } = decide(...shape(LEVELS));
    const [left, right] = expected(LEVELS);
    expect({ left: spelled(result.left), right: spelled(result.right) }).toEqual({ left, right });
  });
}
