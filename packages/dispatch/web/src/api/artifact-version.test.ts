import { expect, test } from "bun:test";

import { comparedTexts } from "./artifact-version";

type Side = Parameters<typeof comparedTexts>[0];

const pending: Side = { data: undefined, replaced: false };

const failed: Side = { data: undefined, replaced: true };

function text(markdown: string, replaced = false): Side {
  return {
    data: {
      authors: [],
      created_at: "2026-09-09T00:00:00Z",
      markdown,
      named: false,
      number: 1,
      summary: null,
    },
    replaced,
  };
}

test("a side whose error takes its place fails the compare, on either side", () => {
  for (const gone of [failed, text("Before\n", true)]) {
    expect(comparedTexts(gone, text("After\n"))).toBe("failed");
    expect(comparedTexts(text("Before\n"), gone)).toBe("failed");
    expect(comparedTexts(gone, pending)).toBe("failed");
    expect(comparedTexts(pending, gone)).toBe("failed");
  }
});

test("the compare is loading while a read is out and neither side has failed", () => {
  expect(comparedTexts(pending, pending)).toBe("loading");
  expect(comparedTexts(pending, text("After\n"))).toBe("loading");
  expect(comparedTexts(text("Before\n"), pending)).toBe("loading");
});

test("two texts are the compare's, an empty text included", () => {
  expect(comparedTexts(text("Before\n"), text("After\n"))).toEqual({
    after: "After\n",
    before: "Before\n",
  });
  expect(comparedTexts(text(""), text("After\n"))).toEqual({ after: "After\n", before: "" });
  expect(comparedTexts(text("Before\n"), text(""))).toEqual({ after: "", before: "Before\n" });
  expect(comparedTexts(text(""), text(""))).toEqual({ after: "", before: "" });
});
