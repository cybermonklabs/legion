import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import type { MarkedSentence } from "./open-sentences";
import { SuggestionSentence } from "./SuggestionSentence";

const open = (kind: MarkedSentence["kind"], marked: string): MarkedSentence => ({
  after: ".",
  before: "The deploy runs on ",
  kind,
  marked,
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
    marked: " \t ",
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
  [" ", "The deploy runs on removed Friday."],
  ["Monday", "The deploy runs on removed Friday added Monday."],
  ["\u00a0", "The deploy runs on removed Friday added ␣white space."],
])(
  "at the edge of a block, where the accept drops a space, the card of the new text %j reads %j",
  (replaceWith, text) => {
    expect(drawn({ ...open("replace", "Friday"), atBlockEdge: true }, replaceWith).text).toBe(text);
  }
);

test("new words with Markdown stand as they were written, as the old and the new words do", () => {
  expect(drawn(open("replace", "the `old` day"), "**Monday**, see `deploy`")).toEqual({
    comes: ["**Monday**, see `deploy`"],
    goes: ["the `old` day"],
    text: "The deploy runs on removed the `old` day added **Monday**, see `deploy`.",
  });
});
