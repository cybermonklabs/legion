import { describe, expect, test } from "bun:test";
import { render } from "@testing-library/react";

import type { MarkedSentence } from "./open-sentences";
import { SuggestionSentence } from "./SuggestionSentence";

const open = (kind: MarkedSentence["kind"], marked: string): MarkedSentence => ({
  after: ".",
  before: "The deploy runs on ",
  kind,
  marked,
  quoted: marked,
});

function drawn(sentence: MarkedSentence, replaceWith: string) {
  render(
    <SuggestionSentence
      id="sentence"
      sentence={sentence}
      suggestion={{ accepted: null, replace_with: replaceWith }}
    />
  );
  const box = document.getElementById("sentence");
  const words = (selector: string) => [...(box?.querySelectorAll(selector) ?? [])];
  return {
    comes: words("ins").map((ins) => ins.textContent),
    goes: words("del").map((del) => del.textContent),
    text: box?.textContent,
  };
}

test.each([
  {
    comes: ["Monday"],
    goes: ["Friday"],
    kind: "replace",
    marked: "Friday",
    replaceWith: "Monday",
    text: "The deploy runs on removed Friday added Monday.",
  },
  {
    comes: [],
    goes: ["Friday"],
    kind: "delete",
    marked: "Friday",
    replaceWith: "",
    text: "The deploy runs on removed Friday.",
  },
  {
    comes: ["Monday"],
    goes: [],
    kind: "insert",
    marked: "Monday",
    replaceWith: "",
    text: "The deploy runs on added Monday.",
  },
  {
    comes: [],
    goes: ["␣␣white space"],
    kind: "delete",
    marked: "  ",
    replaceWith: "",
    text: "The deploy runs on removed ␣␣white space.",
  },
  {
    comes: ["␣white space"],
    goes: ["␣␣white space"],
    kind: "replace",
    marked: "  ",
    replaceWith: " ",
    text: "The deploy runs on removed ␣␣white space added ␣white space.",
  },
  {
    comes: ["␣␣white space"],
    goes: ["␣␣␣white space"],
    kind: "replace",
    marked: "   ",
    replaceWith: " \n ",
    text: "The deploy runs on removed ␣␣␣white space added ␣␣white space.",
  },
  {
    comes: ["␣white space"],
    goes: ["Friday"],
    kind: "replace",
    marked: "Friday",
    replaceWith: " ",
    text: "The deploy runs on removed Friday added ␣white space.",
  },
  {
    comes: [],
    goes: ["Friday"],
    kind: "replace",
    marked: "Friday",
    replaceWith: "\n",
    text: "The deploy runs on removed Friday.",
  },
  {
    comes: ["␣white space"],
    goes: [],
    kind: "insert",
    marked: " ",
    replaceWith: "",
    text: "The deploy runs on added ␣white space.",
  },
] as const)(
  "$kind with $replaceWith: $text",
  ({ comes, goes, kind, marked, replaceWith, text }) => {
    expect(drawn(open(kind, marked), replaceWith)).toEqual({
      comes: [...comes],
      goes: [...goes],
      text,
    });
  }
);

test.each([
  ["\u200b", "", "removed U+200B"],
  ["\u00ad", "", "removed U+00AD"],
  ["\u00a0", " ", "removed U+00A0 added ␣white space"],
  ["\t", " ", "removed U+0009 added ␣white space"],
  [" ", "\u00a0", "removed ␣white space added U+00A0"],
  ["  \u200b", "", "removed ␣␣white space U+200B"],
  ["\u200b\u200b", "", "removed U+200B U+200B"],
  ["\u{e0061}", "", "removed U+E0061"],
  ["\ufe0f\u034f\u3164", "", "removed U+FE0F U+034F U+3164"],
  ["\u0001", "", "removed U+0001"],
  ["\u2800", "", "removed U+2800"],
  ["\n", " ", "removed U+000A added ␣white space"],
  ["\n", "", "removed U+000A"],
  [" \n\n", "Monday", "removed ␣white space U+000A U+000A added Monday"],
  ["Fri\u00adday", "Fri\u200bday", "removed Fri\u00adday added Fri\u200bday"],
])(
  "the mark %j with the new text %j, in which a character cannot be seen: %s",
  (marked, replaceWith, change) => {
    expect(drawn(open(replaceWith === "" ? "delete" : "replace", marked), replaceWith).text).toBe(
      `The deploy runs on ${change}.`
    );
  }
);

test.each([
  [" ", "The deploy runs on removed Friday."],
  ["Monday", "The deploy runs on removed Friday added Monday."],
  ["\u00a0", "The deploy runs on removed Friday added U+00A0."],
])(
  "at the edge of a block, where the accept drops a space, the card of the new text %j reads %j",
  (replaceWith, text) => {
    expect(drawn({ ...open("replace", "Friday"), atBlockEdge: true }, replaceWith).text).toBe(text);
  }
);

test.each([
  ["rests.\n\nBo reads", "sits. Bo reads", "removed rests. Bo reads added sits. Bo reads"],
  ["every \n Friday", "Monday", "removed every Friday added Monday"],
  ["Friday", "Monday\n\nand  Tuesday", "removed Friday added Monday and  Tuesday"],
  ["Friday", "Monday\n", "removed Friday added Monday"],
  ["Friday", "\nMonday\r\n", "removed Friday added Monday"],
  ["Friday", "Monday \n", "removed Friday added Monday "],
  ["two  three", "two three", "removed two  three added two three"],
])(
  "the mark %j with the new text %j has one space for each line break between words and keeps every other space: %s",
  (marked, replaceWith, change) => {
    expect(drawn(open("replace", marked), replaceWith).text).toBe(`The deploy runs on ${change}.`);
  }
);

test("a line break beside the marked words is one space", () => {
  const sentence = { ...open("replace", "Friday"), after: "\nat  noon.", before: "It runs\n" };
  expect(drawn(sentence, "Monday").text).toBe("It runs removed Friday added Monday at  noon.");
});

test.each([
  ["init", "__init__", "removed init added __init__"],
  ["\n", "", "removed U+000A"],
  ["  ", "\n", "removed ␣␣white space added U+000A"],
  ["\n  ", " ", "removed U+000A ␣␣white space added ␣white space"],
  ["one", "one\ntwo", "removed one added one\ntwo"],
])(
  "in a code block the accept writes each character, and the mark %j with the new text %j reads: %s",
  (marked, replaceWith, change) => {
    const sentence = {
      ...open(replaceWith === "" ? "delete" : "replace", marked),
      inCodeBlock: true,
    } as const;
    expect(drawn(sentence, replaceWith).text).toBe(`The deploy runs on ${change}.`);
  }
);

test.each([
  ["\n", "removed one"],
  ["two\n\n", "removed one added two"],
  [" \n", "removed one added ␣white space"],
])(
  "at the end of a code block, where the accept drops line breaks, the card of the new text %j reads: %s",
  (replaceWith, change) => {
    const sentence = {
      ...open("replace", "one"),
      atBlockEdge: true,
      inCodeBlock: true,
    } as const;
    expect(drawn(sentence, replaceWith).text).toBe(`The deploy runs on ${change}.`);
  }
);

describe.each([
  ["spaces", " "],
  ["full-width stops", "\u3002"],
])("a card with a long run of %s", (_name, sign) => {
  const run = sign.repeat(200_000);

  test.each([
    ["the new text", open("replace", "Friday"), `On${run}Monday`],
    ["the new text of a code block", { ...open("replace", "1"), inCodeBlock: true }, `a${run}b`],
    ["the marked words", open("replace", `On${run}Friday`), "Monday"],
    ["the text beside them", { ...open("replace", "Friday"), after: `${run}today.` }, "Monday"],
  ] as const)("in %s is drawn at once", (_, sentence, comes) => {
    const startedAt = performance.now();
    const { text } = drawn(sentence, comes);
    const took = performance.now() - startedAt;
    expect(text).toContain(run);
    expect(took).toBeLessThan(2_000);
  });
});

test("a long run of a character that nobody can see is drawn at once", () => {
  const startedAt = performance.now();
  const { text } = drawn(open("replace", "Friday"), "\u200b".repeat(200_000));
  const took = performance.now() - startedAt;
  expect(text?.split("U+200B")).toHaveLength(200_001);
  expect(took).toBeLessThan(2_000);
});

test("new words with Markdown stand as they were written, as the old and the new words do", () => {
  expect(drawn(open("replace", "the `old` day"), "**Monday**, see `deploy`")).toEqual({
    comes: ["**Monday**, see `deploy`"],
    goes: ["the `old` day"],
    text: "The deploy runs on removed the `old` day added **Monday**, see `deploy`.",
  });
});
