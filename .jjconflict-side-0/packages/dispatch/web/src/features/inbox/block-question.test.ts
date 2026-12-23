import { describe, expect, test } from "bun:test";
import { Buffer } from "node:buffer";

import { fixture } from "../../__tests__/pmdoc-fixtures";
import { blockQuestionMarkdown } from "./block-question";

const QUESTION = "Which transport should we expose?";
const ASKS = [
  "ask",
  "ask-answered",
  "ask-in-list-nested-8-deep",
  "ask-in-list-nested-33-deep",
  "ask-in-quotes-nested-16-deep",
  "ask-in-quotes-nested-60-deep",
] as const;

/** The ask block's range as the server's text route answers it: UTF-8 bytes from its opening
 *  fence, after any container prefix on that line, to the end of its closing fence. */
function blocksOf(markdown: string) {
  const from = markdown.indexOf(":::ask{");
  const to = markdown.lastIndexOf(":::") + 3;
  expect(from).toBeGreaterThanOrEqual(0);
  return [
    {
      from: Buffer.byteLength(markdown.slice(0, from)),
      id: "ask-1",
      to: Buffer.byteLength(markdown.slice(0, to)),
      type: "ask",
    },
  ];
}

function withQuestion(markdown: string, question: string): string {
  const at = markdown.indexOf(QUESTION);
  expect(at).toBeGreaterThanOrEqual(0);
  const prefix = markdown.slice(markdown.lastIndexOf("\n", at - 1) + 1, at);
  const lines = question.trimEnd().split("\n");
  const written = [
    lines[0],
    ...lines.slice(1).map((line) => (line === "" ? prefix.trimEnd() : `${prefix}${line}`)),
  ].join("\n");
  return markdown.replace(QUESTION, written);
}

describe("blockQuestionMarkdown", () => {
  for (const name of ASKS) {
    // The server writes an ask's options with `-`; the corpus and the browser's writer with `*`.
    test.each(["-", "*"])(
      `${name}: leaves the outer containers, the %s options and the closing fence out`,
      (marker) => {
        const markdown = fixture(name).markdown.replaceAll("* ", `${marker} `);
        expect(blockQuestionMarkdown(markdown, blocksOf(markdown), "ask-1")).toBe(QUESTION);
      }
    );
  }

  test.each(["ask", "ask-in-list-nested-8-deep", "ask-in-quotes-nested-16-deep"])(
    "%s: keeps the marks and paragraph breaks the writer gave the question",
    (name) => {
      const question = [
        fixture("emphasis").markdown.trimEnd(),
        fixture("unicode").markdown.trimEnd(),
      ].join("\n\n");
      const markdown = withQuestion(fixture(name).markdown, question);
      expect(blockQuestionMarkdown(markdown, blocksOf(markdown), "ask-1")).toBe(question);
    }
  );

  test("keeps a quote and a list the question writes itself inside the outer quotes", () => {
    const question = fixture("blockquote").markdown.trimEnd();
    const markdown = withQuestion(fixture("ask-in-quotes-nested-16-deep").markdown, question);
    expect(blockQuestionMarkdown(markdown, blocksOf(markdown), "ask-1")).toBe(question);
  });

  test("reads the server's byte range after Unicode text and keeps Unicode in the question", () => {
    const question = fixture("unicode").markdown.trimEnd();
    const markdown = `${fixture("unicode").markdown}\n${withQuestion(
      fixture("ask-in-list-nested-8-deep").markdown,
      question
    )}`;
    const blocks = blocksOf(markdown);
    expect(blocks[0]?.from).toBeGreaterThan(markdown.indexOf(":::ask{"));
    expect(blockQuestionMarkdown(markdown, blocks, "ask-1")).toBe(question);
  });

  test.each(["ask-opening-with-a-list", "footnote-definition-ask-opening-with-a-list"])(
    "%s: an ask of options alone has no question to draw",
    (name) => {
      const markdown = fixture(name).markdown;
      expect(blockQuestionMarkdown(markdown, blocksOf(markdown), "ask-1")).toBeUndefined();
    }
  );

  test("is undefined where the document holds no such decision block", () => {
    const markdown = fixture("ask").markdown;
    expect(blockQuestionMarkdown(markdown, blocksOf(markdown), "other")).toBeUndefined();
    const callout = blocksOf(markdown).map((block) => ({ ...block, type: "callout" }));
    expect(blockQuestionMarkdown(markdown, callout, "ask-1")).toBeUndefined();
  });
});
