import { expect, test } from "bun:test";

import { heldWords } from "./held-text";

test("a heading, a quote and a list item lose their marks and keep their words and the item's indent", () => {
  expect(
    heldWords(
      [
        "## Why notes/ is skipped ##",
        "> a quote",
        "> > nested",
        "- one",
        "  * two",
        "+ three",
        "- [ ] to do",
        "- [x] done",
        "1. first",
      ].join("\n")
    )
  ).toBe(
    [
      "Why notes/ is skipped",
      "a quote",
      "nested",
      "one",
      "  two",
      "three",
      "to do",
      "done",
      "1. first",
    ].join("\n")
  );
});

test("code keeps its own characters: inline code loses its backticks and a fenced block its fences", () => {
  expect(
    heldWords(
      [
        "Run `walk()` with ``a ` tick``.",
        "",
        "```ts",
        "# not a heading",
        "- not an item **as written**",
        "~~~",
        "```",
        "after",
        "~~~",
        "`kept` [here](x)",
        "~~~",
      ].join("\n")
    )
  ).toBe(
    [
      "Run walk() with a ` tick.",
      "",
      "# not a heading",
      "- not an item **as written**",
      "~~~",
      "after",
      "`kept` [here](x)",
    ].join("\n")
  );
});

test("emphasis, links, pictures, escapes and a one-line comment lose their marks, and their words stay", () => {
  expect(
    heldWords(
      '**Bold**, __strong__, *em* and 2*3*4, [the notes](https://example.com/notes "t"), ![a chart](c.png), <https://example.com>, \\*star\\* <!-- legion: footer -->'
    )
  ).toBe("Bold, strong, em and 234, the notes, a chart, https://example.com, *star* ");
});

test("marks inside a code span are the code's own characters", () => {
  expect(heldWords("`**a**` and `[b](c)` and `\\*`")).toBe("**a** and [b](c) and \\*");
});

test("a comment over several lines draws none of its words, which the formatted body never shows", () => {
  expect(
    heldWords(["Before <!-- legion:", "session: hidden", "--> after", "next"].join("\n"))
  ).toBe(["Before ", "", " after", "next"].join("\n"));
});

test("a rule and a heading's underline draw no words, and a lone mark that opens nothing stays", () => {
  expect(
    heldWords(["Title", "=====", "text", "---", "* * *", "a * b and a ` tick"].join("\n"))
  ).toBe(["Title", "", "text", "", "", "a * b and a ` tick"].join("\n"));
});

test("plain prose and its line breaks are kept as written", () => {
  const prose = "First line.\n\nSecond line,\n  indented.\n";
  expect(heldWords(prose)).toBe(prose);
});
