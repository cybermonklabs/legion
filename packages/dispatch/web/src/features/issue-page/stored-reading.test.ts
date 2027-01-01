import { beforeAll, expect, test } from "bun:test";
import type { DisplayTree } from "@legion/contracts";
import { pmdocFixtures } from "../../__tests__/pmdoc-fixtures";
import {
  isPlainText,
  parsedReading,
  plainReading,
  storedReading,
} from "../decision-card/stored-reading";
import fixtures from "../refs/__fixtures__/display-trees.json";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { WHOLE_TEXT } from "../refs/task-comments";
import { firstWordedBlock, wordsOf } from "../refs/tree-fragment";
import { projectedNames } from "./projection-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function wordsOfText(markdown: string, holder?: object): string {
  return collapsed(wordsOf(storedReading(markdown, holder)));
}

function firstBlockWords(reading: DisplayTree): string {
  const block = firstWordedBlock(reading);
  return block === undefined ? "" : collapsed(wordsOf(block));
}

test("a stored text of thousands of nested list markers reads to words within the nesting bound", () => {
  expect(wordsOfText(`${"- ".repeat(3000)}x`)).toBe(`${"- ".repeat(2950)}x`);
});

test("a stored list that starts at 3 reads its first item as 3", () => {
  const reading = storedReading("3. Ship it\n4. Then the rest");
  const [list] = (reading.content ?? []) as DisplayTree[];
  expect(list?.type).toBe("ordered_list");
  expect(list?.attrs).toEqual({ order: 3 });
  expect(
    projectedNames(new Map([["stored", { taskComments: WHOLE_TEXT, tree: reading }]])).get("stored")
  ).toBe("3. Ship it 4. Then the rest");
  const [bullets] = (storedReading("- Ship it").content ?? []) as DisplayTree[];
  expect(bullets?.attrs, "a bullet list holds no number").toBeUndefined();
});

test("a stored text read to plain words keeps the author's private-use characters as written", () => {
  const star = "\ue02a";
  const low = "\ue05f";
  for (const [stored, words] of [
    [`an icon ${star} and ${low} here`, `an icon ${star} and ${low} here`],
    [`Run \`a${star}b${low}c\` now`, `Run a${star}b${low}c now`],
    [`\\*${star} and ${low}\\_`, `*${star} and ${low}_`],
    [`${star} \\*not emphasis\\* and \`a*b\``, `${star} *not emphasis* and a*b`],
    ["\ue000\\! and `\ue020!`", "\ue000! and \ue020!"],
  ] as const) {
    expect(wordsOfText(stored), stored).toBe(words);
    const projected = projectedNames(
      new Map([["stored", { taskComments: WHOLE_TEXT, tree: storedReading(stored) }]])
    );
    expect(projected.get("stored"), stored).toBe(words);
  }
});

function plainLine(stored: string): { name: string; words: string } {
  const projected = projectedNames(
    new Map([["stored", { taskComments: WHOLE_TEXT, tree: storedReading(stored) }]])
  );
  return { name: projected.get("stored") ?? "", words: wordsOfText(stored) };
}

test("a stored text read to plain words keeps what markdown reads literally and drops its marks", () => {
  for (const [stored, words, name = words] of [
    ["**1\\. Stand the harness up.** Run it.", "1. Stand the harness up. Run it."],
    ["\\*not emphasis\\*", "*not emphasis*"],
    ["\\# not a heading", "# not a heading"],
    ["\\`not code\\`", "`not code`"],
    ["Run `a * b \\. c` now", "Run a * b \\. c now"],
    ["Run `**not bold**` now", "Run **not bold** now"],
    ["``a `tick` b``", "a `tick` b"],
    ["an `open run", "an `open run"],
    ["see ![diagram](shot.png) here", "see here"],
    ["![diagram](shot.png)", ""],
    ["[the plan](https://example.com/plan)", "the plan"],
    ["<https://example.com/a_b*c*>", "https://example.com/a_b*c*"],
    ["[dispatch://CORE-4][core]\n\n[core]: dispatch://CORE-4", "dispatch://CORE-4", "CORE-4"],
    [
      "see dispatch://CORE-2 and <dispatch://CORE-3>",
      "see dispatch://CORE-2 and dispatch://CORE-3",
      "see CORE-2 and CORE-3",
    ],
    ["see dispatch://CORE-2\\.", "see dispatch://CORE-2.", "see CORE-2."],
    ["Run `dispatch read dispatch://CORE-2` now", "Run dispatch read dispatch://CORE-2 now"],
    [
      "`dispatch://CORE-2` is dispatch://CORE-2",
      "dispatch://CORE-2 is dispatch://CORE-2",
      "dispatch://CORE-2 is CORE-2",
    ],
    ["snake_case_name", "snake_case_name"],
    ["_emphasis_ and __strong__", "emphasis and strong"],
    ["***x***", "x"],
    ["**a *b* c** and ~~gone~~", "a b c and gone"],
    ["2 * 3 * 4", "2 * 3 * 4"],
    ["## Keep it\nKeep the model pure.", "Keep it Keep the model pure."],
    ["   ### Indented", "Indented"],
    ["  one\n\ntwo   three  ", "one two three"],
  ] as const) {
    expect(plainLine(stored), stored).toEqual({ name, words });
  }
});

test("a stored text read to plain words drops the markers of a quote and of a list", () => {
  for (const [stored, words, name = words] of [
    ["- Hold the deploy.\n- Then ship.", "Hold the deploy. Then ship."],
    ["> quoted words\n\nmy reply", "quoted words my reply"],
    ["> > deeper\n>> deepest\n   > indented", "deeper deepest indented"],
    ["1. one\n2. two\n10) ten", "one two ten", "1. one 2. two 10. ten"],
    ["- [x] done\n* [ ] to do\n+ [X] also done", "done to do also done"],
    [
      "- one\n  - nested\n    1. deeper\n\t+ tabbed",
      "one nested deeper tabbed",
      "one nested 1. deeper tabbed",
    ],
    ["> ## Title\n> - item", "Title item"],
    ["1\\. not a list\n\\- nor this", "1. not a list - nor this"],
    [
      "**1\\. Stand the harness up.** Run it.\n**2\\. Then ship.**",
      "1. Stand the harness up. Run it. 2. Then ship.",
    ],
    ["*emphasis* stays a word", "emphasis stays a word"],
  ] as const) {
    expect(plainLine(stored), stored).toEqual({ name, words });
  }
});

test("a stored text of quote markers past the nesting bound reads them as text", () => {
  expect(wordsOfText(`${">".repeat(150)} x`)).toBe(`${">".repeat(50)} x`);
});

test("a stored text's front matter reads as its fenced lines, and an unclosed fence as a rule", () => {
  const text = "---\ntitle: Spec\nowner: me\n---\nBody text.";
  expect(wordsOfText(text)).toBe("--- title: Spec owner: me --- Body text.");
  expect(firstBlockWords(storedReading(text))).toBe("--- title: Spec owner: me ---");
  const unclosed = "---\n\nKeep the model pure.";
  expect(wordsOfText(unclosed)).toBe("Keep the model pure.");
  expect(firstBlockWords(storedReading(unclosed))).toBe("Keep the model pure.");
});

function collapsed(words: string): string {
  return words.replace(/\s+/gu, " ").trim();
}

function readsAsParsed(text: string): boolean {
  const plain = plainReading(text);
  const parsed = parsedReading(text);
  return wordsOf(plain) === wordsOf(parsed) && firstBlockWords(plain) === firstBlockWords(parsed);
}

test("a text holding any family of markup is read by the parse", () => {
  for (const text of [
    "a `b` c",
    "a *b*",
    "a _b_",
    "a \\* b",
    "[x](y)",
    "![i](u)",
    "a [^1] note",
    "- [x] done",
    "<!-- c -->",
    "<https://example.com>",
    "> quote",
    "a &amp; b",
    "a | b",
    "~~x~~",
    "a\0b",
    "\uFEFF# Title",
    "# h",
    "   ## indented heading",
    "- item",
    "+ item",
    "1. one",
    "2) two",
    "a\n---",
    "---",
    "a\n===",
    "---\ntitle: x\n---\nbody",
    "    code",
    "\tcode",
    "  \tcode",
    "a\n    lazy",
  ]) {
    const label = JSON.stringify(text);
    expect(isPlainText(text), label).toBe(false);
    expect(storedReading(text), label).toEqual(parsedReading(text));
  }
});

test("a delimiter row that opens with a colon makes a table, read as the server reads it", () => {
  for (const [text, words] of [
    ["a\n:--", "a"],
    ["Name\n:---:", "Name"],
    ["one\n:-", "one"],
    ["a b\n :--", "a b"],
    ["Total\n:--- more", "Total :--- more"],
  ] as const) {
    expect(wordsOfText(text), text).toBe(words);
    expect(firstBlockWords(storedReading(text)), text).toBe(words);
  }
});

const ASCII_CHARACTERS: readonly string[] = Array.from({ length: 0x80 }, (_, code) =>
  String.fromCharCode(code)
);

const SWEPT_CHARACTERS: readonly string[] = [
  ...ASCII_CHARACTERS,
  "\u00a0",
  "\u2028",
  "\u2029",
  "\u3000",
  "\ufeff",
  "\u200b",
  "\ufffd",
];

const SWEPT_SHAPES: readonly string[] = [
  "X",
  "Xa",
  "X a",
  "aX",
  "aXb",
  "a X b",
  "a XX b",
  "XXX",
  "a\nX",
  "a\nXXX",
  "a\nX-",
  "a\nX--",
  "a\nX-X",
  "a\n Xb",
  "  Xa",
  "a\n\nX",
  "X\na",
  "aX\nb",
  "1X a",
  "a\n1X",
  "XaX",
  "a\nXaX",
  "see dispatch://ACME-12 X",
  "dispatch://ACME-12/spec#b-r1X",
];

test("each character in each short shape the plain path takes reads as the parse reads it", () => {
  const failing: string[] = [];
  const taken = new Set<string>();
  for (const character of SWEPT_CHARACTERS) {
    for (const shape of SWEPT_SHAPES) {
      const text = shape.replaceAll("X", character);
      if (!isPlainText(text)) continue;
      taken.add(character);
      if (!readsAsParsed(text)) failing.push(JSON.stringify(text));
    }
  }
  expect(failing).toEqual([]);
  const letters = ASCII_CHARACTERS.filter((character) => /[A-Za-z]/u.test(character));
  expect(letters.filter((letter) => !taken.has(letter))).toEqual([]);
});

function seededRandom(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), state | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 2 ** 32;
  };
}

const ASCII_MARKS = ASCII_CHARACTERS.filter((mark) => /[\p{P}\p{S}]/u.test(mark));

const RANDOM_ALPHABET: readonly string[] = [
  ..."ab1 \t\n",
  ...ASCII_MARKS,
  "\u00a0",
  "dispatch://ACME-1",
];

test("random short texts the plain path takes read as the parse reads them", () => {
  const random = seededRandom(180);
  const failing: string[] = [];
  for (let drawn = 0; drawn < 3000; drawn += 1) {
    let text = "";
    for (let left = 1 + Math.floor(random() * 14); left > 0; left -= 1) {
      text += RANDOM_ALPHABET[Math.floor(random() * RANDOM_ALPHABET.length)];
    }
    if (isPlainText(text) && !readsAsParsed(text)) failing.push(JSON.stringify(text));
  }
  expect(failing).toEqual([]);
});

test("the parse reads a bare URL, a www address and an email as the words they are written as", () => {
  const text =
    "See https://example.com/a?b=c,\nwww.example.com  and someone@example.com\nbeside dispatch://ACME-12.";
  const reading = parsedReading(text);
  expect(JSON.stringify(reading)).not.toContain('"link"');
  expect(collapsed(wordsOf(reading))).toBe(collapsed(text));
});

interface ServerReading {
  readonly name: string;
  readonly markdown: string;
  readonly latest: DisplayTree;
}

function serverReading(name: string): ServerReading {
  const found = (fixtures as ServerReading[]).find((each) => each.name === name);
  if (found === undefined) throw new Error(`no text named ${name} in the display-tree fixture`);
  return found;
}

function orderedListOf(tree: DisplayTree): DisplayTree | undefined {
  return (tree.content as readonly DisplayTree[] | undefined)?.find(
    (block) => block.type === "ordered_list"
  );
}

function orderOf(list: DisplayTree | undefined): unknown {
  return (list?.attrs as { readonly order?: unknown } | undefined)?.order;
}

test("an ordered list from 3 reads its start as the server's reading does, and one from 1 none", () => {
  const fromThree = "3. Keep the old page.\n4. Then drop it.";
  const server = serverReading("ordered-from-3");
  expect(server.markdown).toBe(`${fromThree}\n`);
  const list = orderedListOf(storedReading(fromThree));
  expect(orderOf(list)).toBe(3);
  expect(orderOf(list)).toBe(orderOf(orderedListOf(server.latest)));
  const fromOne = orderedListOf(storedReading("1. one\n2. two"));
  expect(fromOne?.type).toBe("ordered_list");
  expect(orderOf(fromOne)).toBeUndefined();
});

const TASK_FORM_READINGS = pmdocFixtures.filter(
  ({ name }) =>
    /^task-form-(checked|unchecked|upper|typed|blank|nested-task)-/.test(name) ||
    /^task-(literal-box|after-empty)-/.test(name) ||
    ["task-escaped-box", "task-emptied-go", "task-emptied-browser"].includes(name)
);

function withFenceLines(tree: DisplayTree, markdown: string): DisplayTree {
  const content = (tree.content as readonly DisplayTree[] | undefined)?.map((child) =>
    withFenceLines(child, markdown)
  );
  const opener = markdown
    .split("\n")
    .map((line) => line.trim())
    .find((line) => line.startsWith(`:::${tree.type}{`));
  if (opener === undefined) return content === undefined ? tree : { ...tree, content };
  const fences = [opener, ":::"].map((text) => ({
    content: [{ text, type: "text" }],
    type: "paragraph",
  }));
  return { content: [fences[0], ...(content ?? []), fences[1]], type: "blockquote" };
}

const BOX_THEN_FENCE = /^[ \t]*[-*+] \[[ xX]\][ \t]*\n[ \t]*:::/mu;

test("each task form fixture's stored reading holds the server's words", () => {
  for (const { name, markdown, pm_json } of TASK_FORM_READINGS) {
    const words = collapsed(wordsOf(withFenceLines(pm_json, markdown)));
    const read = BOX_THEN_FENCE.test(markdown) ? words.replace(/^\[[ xX]\] /u, "") : words;
    expect(wordsOfText(markdown), name).toBe(read);
  }
});
