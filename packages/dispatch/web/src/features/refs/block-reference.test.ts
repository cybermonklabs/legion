import { beforeAll, expect, test } from "bun:test";
import type { DisplayTree } from "@legion/contracts";
import { displayTree } from "../../__tests__/display-trees";
import { compiledBlockSchema } from "../doc/schema";
import { blockExcerpt, blockStatement, blockWords } from "./block-reference";
import { warmMarkdownRenderer } from "./markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const KINDS = compiledBlockSchema.types.map((type) => {
  const written = Object.entries(type.attributes).filter(
    ([name, definition]) => definition.server !== true && name !== "title"
  );
  const attributes = written.map(([name]) => ` ${name}="set by hand"`).join("");
  const titled = "title" in type.attributes;
  return {
    name: type.name,
    opener: `:::${type.name}{#b1${attributes}${titled ? ' title="Watch the &quot;relay&quot;"' : ""}}`,
    titled,
  };
});

test("the schema gives a title to the callout alone", () => {
  expect(KINDS.filter((kind) => kind.titled).map((kind) => kind.name)).toEqual(["callout"]);
});

test.each(KINDS)("a $name block's words keep its title and drop its other attributes", (kind) => {
  const title = kind.titled ? 'Watch the "relay"' : undefined;
  const words = [title, "Ship it on Friday."].filter((part) => part !== undefined);
  expect(blockWords(`${kind.opener}\nShip it on Friday.\n:::`)).toBe(words.join("\n\n"));
  expect(blockWords(kind.opener)).toBe(title ?? "");
});

test.each([
  ["inside its title", ':::callout{#b1 kind="note" title="Watch the re', "Watch the re"],
  [
    "right after its title",
    ':::callout{#b1 kind="note" title="Watch the relay"',
    "Watch the relay",
  ],
  ["inside another attribute", ':::callout{#b1 kind="no', ""],
  ["inside its id", ":::callout{#b1-and-more", ""],
  ["before a title's value", ":::callout{#b1 title=", ""],
] as const)("a callout opener cut %s keeps what is left of its title", (_, text, words) => {
  expect(blockWords(text)).toBe(words);
});

test("text that opens with no directive is its own words", () => {
  expect(blockWords("::: not a directive\nwords")).toBe("::: not a directive\nwords");
  expect(blockWords("Ship it on Friday.")).toBe("Ship it on Friday.");
});

test.each([
  ["a whole callout", ':::callout{#b1 title="Watch the relay"}\nShip it.\n:::', undefined, true],
  ["a callout cut inside its title", ':::callout{#b1 title="Watch the re', undefined, false],
  [
    "a plan task cut inside its opener",
    `:::plan_task{#b1 serves="${"CORE-1 ".repeat(90)}`,
    undefined,
    false,
  ],
  [
    "a plan task cut inside its opener, whose body opens with literal colons",
    `:::plan_task{#b1 serves="${"CORE-1 ".repeat(90)}`,
    "\\:::plan_task{unfinished. See dispatch://RR-1.",
    true,
  ],
  [
    "a plan task the engine refuses",
    ':::plan_task{#b1 serves=" CORE-1"}\nShip it.',
    undefined,
    true,
  ],
  ["a plan task with its body's tree", ":::plan_task{#b1}\nShip it.\n:::", "Ship it.", true],
  [
    "a callout with its body's tree",
    ':::callout{#b1 title="Watch it"}\nShip it.\n:::',
    "Ship it.",
    true,
  ],
] as const)(
  "%s keeps its tree unless the tree draws its own cut opener",
  (_, text, body, drawn) => {
    const tree = displayTree(body ?? text);
    const shown = blockExcerpt({ text, text_tree: tree });
    expect(shown).toEqual(
      drawn
        ? { markdown: text, tree, words: blockWords(text) }
        : { markdown: blockWords(text), tree: undefined, words: blockWords(text) }
    );
    expect(blockExcerpt({ text })).toEqual({
      markdown: blockWords(text),
      tree: undefined,
      words: blockWords(text),
    });
  }
);

test.each([":::plan_task{#t1}", ':::callout{#t1 title="Watch it"}\nShip it.\n:::'])(
  "text that is not a block's keeps its words and its tree: %s",
  (text) => {
    const tree = displayTree(text);
    expect(blockExcerpt({ text, text_tree: tree }, false)).toEqual({
      markdown: text,
      tree,
      words: text,
    });
    expect(blockExcerpt({ text }, false)).toEqual({ markdown: text, tree: undefined, words: text });
  }
);

test.each([
  ":::literal-probe remains visible. See dispatch://RR-1.",
  ':::plan_task{#t1 serves="x"} is what the Plan tab drew. See dispatch://RR-1.',
  ':::plan_task{#t1 serves="x"} and more\nSecond line.',
])("text whose first line is not a whole opener keeps its words and its tree: %s", (text) => {
  const tree = displayTree(text);
  expect(blockWords(text)).toBe(text);
  expect(blockExcerpt({ text, text_tree: tree })).toEqual({ markdown: text, tree, words: text });
  expect(blockStatement({ text, text_tree: tree })).toEqual({ text, text_tree: tree });
});

test.each([
  [
    "a title that holds a brace",
    ':::callout{#b1 title="a } b"}\nShip it.\n:::',
    "a } b\n\nShip it.",
  ],
  ["an opener with a space after it", ":::plan_task{#b1} \nShip it.\n:::", "Ship it."],
  ["an opener cut inside a quoted brace", ':::callout{#b1 title="a } b', "a } b"],
] as const)("%s is read as an opener", (_, text, words) => {
  expect(blockWords(text)).toBe(words);
});

function drawnText(node: DisplayTree | undefined): string {
  if (node === undefined) return "";
  if (typeof node.text === "string") return node.text;
  const content = Array.isArray(node.content) ? (node.content as DisplayTree[]) : [];
  return content.map(drawnText).join(node.type === "doc" ? "\n" : "");
}

const MARKED = ':::callout{#b1 title="Keep *markers* and [square]"}\nTitle punctuation.\n:::';

test.each([
  ["with its body", MARKED, "Keep *markers* and [square]\nTitle punctuation."],
  ["alone", ':::callout{#b1 title="Keep *markers* and [square]"}', "Keep *markers* and [square]"],
  ["cut inside it", ':::callout{#b1 title="Keep *markers* and [squ', "Keep *markers* and [squ"],
  [
    "that starts like a heading",
    ':::callout{#b1 title="# Scope"}\nShip it.\n:::',
    "# Scope\nShip it.",
  ],
  ["that starts like a list item", ':::callout{#b1 title="1. Scope"}', "1. Scope"],
  ["that starts like a quote", ':::callout{#b1 title="> Scope"}', "> Scope"],
  ["that is a rule", ':::callout{#b1 title="---"}', "---"],
] as const)("a callout's title %s is drawn as literal words without a tree", (_, text, drawn) => {
  const shown = blockExcerpt({ text });
  expect(shown.words).toBe(drawn.replace("\n", "\n\n"));
  expect(drawnText(displayTree(shown.markdown))).toBe(drawn);
});

test.each([
  ["a callout", MARKED, undefined, "Title punctuation.", false],
  ["a callout with its body's tree", MARKED, "Title punctuation.", "Title punctuation.", true],
  ["a callout with its whole tree", MARKED, MARKED, "Title punctuation.", true],
  [
    "a callout whose title starts its body",
    ':::callout{#b1 title="Extra words"}\nStart of the callout. See dispatch://RR-1.\n\nMore.\n:::',
    undefined,
    "Start of the callout. See dispatch://RR-1.\n\nMore.",
    false,
  ],
  [
    "a callout with no body",
    ':::callout{#b1 title="Keep *markers*"}',
    undefined,
    "Keep \\*markers\\*",
    false,
  ],
  ["a plan task", ":::plan_task{#b1}\nShip it.\n:::", "Ship it.", "Ship it.", true],
  ["a plan task with no words", ":::plan_task{#b1}", undefined, "", false],
  [
    "a plan task cut inside its opener",
    `:::plan_task{#b1 serves="${"CORE-1 ".repeat(90)}`,
    undefined,
    "",
    false,
  ],
  [
    "a plan task cut inside its opener, with its body's tree",
    `:::plan_task{#b1 serves="${"CORE-1 ".repeat(90)}`,
    "Ship it on Friday.",
    "",
    true,
  ],
  [
    "a plan task cut inside its opener, whose body opens with literal colons",
    `:::plan_task{#b1 serves="${"CORE-1 ".repeat(90)}`,
    "\\:::plan_task{unfinished. See dispatch://RR-1.",
    "",
    true,
  ],
  [
    "a plan task cut inside its opener, with the tree of that cut opener",
    `:::plan_task{#b1 serves="${"CORE-1 ".repeat(90)}`,
    `:::plan_task{#b1 serves="${"CORE-1 ".repeat(90)}`,
    "",
    false,
  ],
  [
    "a callout cut inside its title, with its body's tree",
    ':::callout{#b1 title="Watch the re',
    "Start of the callout.",
    "",
    true,
  ],
  [
    "a callout with a heading title and no body",
    ':::callout{#b1 title="# Scope"}',
    undefined,
    "\\# Scope",
    false,
  ],
] as const)("a statement of %s reads its body first", (_, text, drawn, statement, kept) => {
  const tree = drawn === undefined ? undefined : displayTree(drawn);
  expect(blockStatement({ text, text_tree: tree })).toEqual({
    text: statement,
    text_tree: kept ? tree : undefined,
  });
});

const SERVED = Array.from({ length: 16 }, (_, n) => `dispatch://CORE-1/spec#b-r${n}`).join(" ");

const SERVER_CUT = `:::plan_task{#p1 serves="${SERVED} `;

test("a name cut inside its opener keeps a body tree whose first paragraph is the start of that opener", () => {
  const tree = displayTree("\\:::plan_task{#p1\n\nThe second paragraph.");
  const paragraphs = (tree?.content ?? []) as DisplayTree[];
  expect(paragraphs.map((child) => child.type)).toEqual(["paragraph", "paragraph"]);
  expect(SERVER_CUT.startsWith(drawnText(paragraphs[0]))).toBe(true);
  expect(blockExcerpt({ text: SERVER_CUT, text_tree: tree })).toEqual({
    markdown: SERVER_CUT,
    tree,
    words: "",
  });
  expect(blockStatement({ text: SERVER_CUT, text_tree: tree })).toEqual({
    text: "",
    text_tree: tree,
  });
});

test("a name cut inside its opener loses a tree that is one paragraph of that cut name", () => {
  const tree = displayTree(SERVER_CUT);
  expect(((tree?.content ?? []) as DisplayTree[]).map((child) => child.type)).toEqual([
    "paragraph",
  ]);
  expect(blockExcerpt({ text: SERVER_CUT, text_tree: tree })).toEqual({
    markdown: "",
    tree: undefined,
    words: "",
  });
  expect(blockStatement({ text: SERVER_CUT, text_tree: tree })).toEqual({
    text: "",
    text_tree: undefined,
  });
});
