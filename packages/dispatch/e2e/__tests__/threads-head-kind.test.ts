import { expect, test } from "bun:test";

import { HEAD_KIND_LINE, headKindLine, KIND_LINE, KIND_WORDS } from "../threads-design";

/**
 * How the browser rows read a frame head's kind (dispatch://INFRA-6935, content REC-1: "the kind
 * mark and word"). The ask card draws its kind's mark inside the kind, before the word
 * (`inbox/AskFrameHead.tsx`'s `KindLabel`), so its head reads "?Question"; Threads' own head
 * draws the word alone. The reading takes the exact word with the kind's own mark before it, and
 * still refuses another word, no word, a mark alone and another kind's mark.
 */

test("an ask's head reads its kind word, after the card's mark of that kind or alone", () => {
  for (const [word, mark] of [
    [KIND_WORDS.question, "?"],
    [KIND_WORDS.approval, "✓"],
    [KIND_WORDS.decision, "◆"],
  ] as const) {
    expect(`${mark}${word}`).toMatch(headKindLine(word));
    expect(word).toMatch(headKindLine(word));
    expect(mark).not.toMatch(headKindLine(word));
    expect("").not.toMatch(headKindLine(word));
    expect(`${mark}${word}s`).not.toMatch(headKindLine(word));
    expect(`${mark}${mark}${word}`).not.toMatch(headKindLine(word));
  }
  expect(`✓${KIND_WORDS.question}`).not.toMatch(headKindLine(KIND_WORDS.question));
  expect(`?${KIND_WORDS.approval}`).not.toMatch(headKindLine(KIND_WORDS.question));
});

test("Threads' own head reads its word alone, and a message to an agent names the agent", () => {
  expect(KIND_WORDS.note).toMatch(headKindLine(KIND_WORDS.note));
  expect(`?${KIND_WORDS.note}`).not.toMatch(headKindLine(KIND_WORDS.note));
  expect(`${KIND_WORDS.message} Planner`).toMatch(headKindLine(KIND_WORDS.message));
  expect(KIND_WORDS.message).not.toMatch(headKindLine(KIND_WORDS.message));
});

test("any head's kind reads as one kind of the head's; a row's kind still takes no mark", () => {
  for (const line of [
    `?${KIND_WORDS.question}`,
    `◆${KIND_WORDS.decision}`,
    KIND_WORDS.text,
    "Message",
    `${KIND_WORDS.message} Planner`,
  ]) {
    expect(line).toMatch(HEAD_KIND_LINE);
  }
  for (const line of ["", "?", "Questions", `✓${KIND_WORDS.note}`, `?${KIND_WORDS.question} x`]) {
    expect(line).not.toMatch(HEAD_KIND_LINE);
  }
  expect(`?${KIND_WORDS.question}`).not.toMatch(KIND_LINE);
});
