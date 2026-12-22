import { describe, expect, test } from "bun:test";

import { relatedCheckModeWords } from "./related-forms";

describe("how a related-item check's forms word the way it searched", () => {
  test("meaning and keywords carries the server's note of what the meaning half left out", () => {
    const note =
      "the moved posts of a large project were left out of the meaning half until their index is built";
    expect(
      relatedCheckModeWords({
        outcome: "found",
        related: [],
        search: "meaning_and_keywords",
        search_note: note,
      })
    ).toBe(`meaning and keywords: ${note}`);
    expect(
      relatedCheckModeWords({ outcome: "found", related: [], search: "meaning_and_keywords" })
    ).toBe("meaning and keywords");
  });

  test("keywords only carries the server's note of why", () => {
    expect(
      relatedCheckModeWords({
        outcome: "none",
        related: [],
        search: "keywords_only",
        search_note: "meaning search failed",
      })
    ).toBe("keywords only: meaning search failed");
  });
});
