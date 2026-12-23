import { afterEach, describe, expect, test } from "bun:test";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { renderHook } from "@testing-library/react";

import manifest from "../../../../../envoy/internal/dispatch/pmdoc/schema/blocks.json";
import { fixture, type PmdocFixture } from "../../__tests__/pmdoc-fixtures";
import type { DisplayTree } from "../../api/types";
import {
  type MarkdownRendering,
  parsesInTheWorker,
  type RawHtml,
  renderWithEngine,
  useMarkdownHeadline,
  warmMarkdownRenderer,
} from "./markdown-engine";
import { markdownWorkerThreshold } from "./markdown-worker-threshold";
import { flushTasks, installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";
import { cutScope, EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import { COMMENT, formTree, withoutFormComments } from "./task-form-drawing-fixture";

function parsedThroughSharedEngine(
  markdown: string,
  rawHtml: RawHtml = "refuse"
): Promise<ProseMirrorNode | undefined> {
  const { promise, resolve } = Promise.withResolvers<ProseMirrorNode | undefined>();
  renderWithEngine(markdown, undefined, "space", rawHtml, ({ engine }) => {
    resolve(engine?.parse(markdown, "space", rawHtml));
  });
  return promise;
}

async function parseThroughSharedEngine(
  markdown: string,
  rawHtml: RawHtml = "refuse"
): Promise<string | undefined> {
  const doc = await parsedThroughSharedEngine(markdown, rawHtml);
  return doc === undefined ? undefined : doc.textBetween(0, doc.content.size, " ", " ");
}

test("the engine parses with the manifest the page was built with and reads none from the server", async () => {
  const realFetch = globalThis.fetch;
  const schemaReads: string[] = [];
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = input.toString();
    if (path.startsWith("/api/v1/schema/blocks")) {
      schemaReads.push(path);
      return Response.json({ ...manifest, types: [], version: manifest.version + 1 });
    }
    return realFetch(input, init);
  }) as unknown as typeof fetch;

  try {
    const doc = await parsedThroughSharedEngine(':::callout{kind="warning"}\nRead this.\n:::\n');
    expect(doc?.firstChild?.type.name).toBe("callout");
    expect(doc?.firstChild?.attrs.kind).toBe("warning");
    expect(doc?.textContent).toBe("Read this.");
    expect(schemaReads).toEqual([]);
  } finally {
    globalThis.fetch = realFetch;
  }
});

function wholeText(entry: PmdocFixture): string {
  return entry.reading.paragraphs.map((paragraph) => paragraph.text).join(" ");
}

const unrelatedBodies = [
  "lists",
  "emphasis-beside-a-tilde",
  "writer-spells-a-flanked-letter-after-a-backslash",
  "email-autolinks-in-a-spec",
  "bare-addresses-each-with-its-own-host",
  "directive-like-text",
  "marks",
  "unicode",
].map(fixture);

test("a parse the engine refuses leaves the next parses of unrelated text intact", async () => {
  const warm = fixture("emphasis");
  expect(await parseThroughSharedEngine(warm.markdown)).toBe(wholeText(warm));
  expect(
    await parseThroughSharedEngine('see <span data-dispatch="bogus">this</span> now')
  ).toBeUndefined();
  for (const entry of unrelatedBodies) {
    expect(await parseThroughSharedEngine(entry.markdown), entry.name).toBe(wholeText(entry));
  }
});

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
