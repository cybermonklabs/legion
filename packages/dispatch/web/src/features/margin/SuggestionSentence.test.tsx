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
    kind: "replace",
    marked: "Friday",
    replaceWith: "",
    text: "The deploy runs on removed Friday.",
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

test("new words with Markdown stand as they were written, as the old and the new words do", () => {
  expect(drawn(open("replace", "the `old` day"), "**Monday**, see `deploy`")).toEqual({
    comes: ["**Monday**, see `deploy`"],
    goes: ["the `old` day"],
    text: "The deploy runs on removed the `old` day added **Monday**, see `deploy`.",
  });
});
