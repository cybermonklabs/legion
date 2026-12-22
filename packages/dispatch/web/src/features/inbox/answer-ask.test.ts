import { expect, test } from "bun:test";

import { answerAskInput } from "./answer-ask";

test("builds an answer with its reviewed revision and its text as written", () => {
  expect(
    answerAskInput({ edited_at: "2026-09-12T10:00:00Z" }, ["Ship"], "  Ready to release.  ")
  ).toEqual({
    expected_edited_at: "2026-09-12T10:00:00Z",
    selected: ["Ship"],
    text: "  Ready to release.  ",
  });
  expect(answerAskInput({ edited_at: null }, [], " \n\t\n ")).toEqual({
    expected_edited_at: null,
    selected: [],
  });
});

// An indent at the start makes indented code or nests a list, so the text keeps its whitespace.
test("keeps the whitespace around a text that opens with indented code or an indented list", () => {
  for (const text of ["\n    code\n1) b  \n", "   - a\n   - b"]) {
    expect(answerAskInput({ edited_at: null }, [], text).text).toBe(text);
  }
});

test("serializes answer fields in the established request order", () => {
  expect(
    JSON.stringify(
      answerAskInput({ edited_at: "2026-09-12T10:00:00Z" }, ["Ship"], "Ready to release.")
    )
  ).toBe(
    '{"selected":["Ship"],"text":"Ready to release.","expected_edited_at":"2026-09-12T10:00:00Z"}'
  );
});
