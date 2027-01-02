import { afterEach, describe, expect, test } from "bun:test";
import type { DisplayTree } from "@legion/contracts";
import { renderHook } from "@testing-library/react";
import {
  type MarkdownRendering,
  parsesInTheWorker,
  renderWithEngine,
  useMarkdownHeadline,
  warmMarkdownRenderer,
} from "./markdown-engine";
import { markdownWorkerThreshold } from "./markdown-worker-threshold";
import { flushTasks, installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";
import { cutScope, EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import { COMMENT, formTree, withoutFormComments } from "./task-form-drawing-fixture";

describe("the parse worker's threshold", () => {
  afterEach(restoreParseWorker);

  test("a body of exactly the threshold parses on the page, one character more in the worker", async () => {
    await warmMarkdownRenderer();
    const worker = installFakeParseWorker();
    const atThreshold = "x".repeat(markdownWorkerThreshold);
    const overThreshold = "x".repeat(markdownWorkerThreshold + 1);

    const onThePage: MarkdownRendering[] = [];
    const cancelOnThePage = renderWithEngine(
      atThreshold,
      undefined,
      "space",
      "refuse",
      (rendering) => {
        onThePage.push(rendering);
      }
    );
    try {
      expect(onThePage).toHaveLength(1);
      expect(onThePage[0].pending).toBe(false);
      expect(onThePage[0].engine).toBeDefined();
      expect(onThePage[0].parsed?.textContent).toBe(atThreshold);
      await flushTasks();
      expect(worker.created).toBe(0);
      expect(worker.requests).toHaveLength(0);
    } finally {
      cancelOnThePage();
    }

    const inTheWorker: MarkdownRendering[] = [];
    const cancelInTheWorker = renderWithEngine(
      overThreshold,
      undefined,
      "space",
      "refuse",
      (rendering) => {
        inTheWorker.push(rendering);
      }
    );
    try {
      expect(inTheWorker).toHaveLength(1);
      expect(inTheWorker[0].pending).toBe(true);
      expect(inTheWorker[0].parsed).toBeUndefined();
      expect(inTheWorker[0].engine).toBeDefined();
      await worker.answer(0);
      await flushTasks();
      expect(worker.created).toBe(1);
      expect(worker.requests).toHaveLength(1);
      expect(worker.requests[0].markdown).toBe(overThreshold);
      const answered = inTheWorker.at(-1) as MarkdownRendering;
      expect(inTheWorker.length).toBeGreaterThan(1);
      expect(answered.pending).toBe(false);
      expect(answered.parsed?.textContent).toBe(overThreshold);
    } finally {
      cancelInTheWorker();
    }
  });
});

describe("the answer cache and the raw-HTML policy", () => {
  afterEach(restoreParseWorker);

  test("a body parsed under one raw-HTML policy is never served to a caller that asked for the other", async () => {
    await warmMarkdownRenderer();
    const worker = installFakeParseWorker();
    const words = "The deploy is held. ".repeat(110).trim();
    const body = `${words}\n\n<!-- legion: {"session":"01HQ8F3K2M4N5P6Q7R8S9T0V","phase":"retro"} -->`;
    expect(parsesInTheWorker(body)).toBe(true);

    const asDocument: MarkdownRendering[] = [];
    const cancelAsDocument = renderWithEngine(body, undefined, "space", "refuse", (rendering) => {
      asDocument.push(rendering);
    });
    try {
      await worker.answer(0);
      await flushTasks();
      expect(worker.requests[0].rawHtml).toBe("refuse");
      expect(asDocument.at(-1)?.pending).toBe(false);
      expect(asDocument.at(-1)?.parsed?.textContent).toBe(words);
      expect(asDocument.at(-1)?.parsed?.toString()).toContain("html");
    } finally {
      cancelAsDocument();
    }

    const asBody: MarkdownRendering[] = [];
    const cancelAsBody = renderWithEngine(body, undefined, "space", "text", (rendering) => {
      asBody.push(rendering);
    });
    try {
      await worker.answer(1);
      await flushTasks();
      expect(worker.requests).toHaveLength(2);
      expect(worker.requests[1].rawHtml).toBe("text");
      expect(asBody.at(-1)?.pending).toBe(false);
      expect(asBody.at(-1)?.parsed?.textContent).toBe(words);
    } finally {
      cancelAsBody();
    }
  });
});

async function projected(
  tree: DisplayTree,
  firstLine: boolean,
  taskComments: TaskCommentScope = WHOLE_TEXT
): Promise<{ kept: boolean; text: string | undefined }> {
  await warmMarkdownRenderer();
  const before = structuredClone(tree);
  const { result, unmount } = renderHook(() =>
    useMarkdownHeadline(tree, 400, taskComments, undefined, undefined, firstLine)
  );
  try {
    return { kept: Bun.deepEquals(tree, before, true), text: result.current?.text };
  } finally {
    unmount();
  }
}

describe("the plain words of the task form", () => {
  for (const name of [
    "task-form-ordered-paren",
    "task-form-second-item",
    "task-form-two-blocks",
    "task-form-in-quote",
    "task-form-upper-heading",
  ]) {
    for (const firstLine of [false, true]) {
      test(`${name}: the ${firstLine ? "first line" : "whole text"} reads as the same tree with only the form's comment taken out`, async () => {
        const drawn = await projected(formTree(name), firstLine);
        const reference = await projected(withoutFormComments(formTree(name)), firstLine);
        expect(drawn.text).toBe(reference.text);
        expect(drawn.text).not.toContain("<!--");
        expect(drawn.kept, "the tree reads as it did before").toBe(true);
      });
    }
  }

  test("an ordered task of the form opens on its number before its block's words", async () => {
    const drawn = await projected(formTree("task-form-ordered-paren"), false);
    expect(drawn.text).toMatch(/^1\S* h$/);
  });

  test("a cut reads as nothing the comment it names, and every other comment as written", async () => {
    const paragraph = formTree("inline-drawing-plain-paragraph");
    expect((await projected(paragraph, false)).text, "a whole text").toBe(COMMENT);
    expect((await projected(paragraph, false, EMPTY_CUT)).text, "the empty cut").toBe(COMMENT);
    const named = await projected(paragraph, false, cutScope([0]));
    expect(named.text, "a cut naming it").toBe("");
    expect(named.kept).toBe(true);
    const form = formTree("task-form-checked-heading");
    expect((await projected(form, false, EMPTY_CUT)).text).toBe(`${COMMENT} Heading CHARLIE`);
    expect((await projected(form, false, cutScope([0]))).text).toBe("Heading CHARLIE");
  });
});
