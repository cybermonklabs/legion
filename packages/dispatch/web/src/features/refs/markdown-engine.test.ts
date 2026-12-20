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
  warmMarkdownRenderer,
} from "./markdown-engine";
import { useMarkdownHeadline } from "./markdown-headline";
import { markdownWorkerThreshold } from "./markdown-worker-threshold";
import { flushTasks, installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";
import { cutScope, EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import { COMMENT, formTree, withoutFormComments } from "./task-form-drawing-fixture";

/** Renders `markdown` through the shared engine as a surface would, under `rawHtml` (`"refuse"`,
 *  as a document takes it, by default), and answers the parsed document, or `undefined` where the
 *  engine answered nothing for it. */
function parsedThroughSharedEngine(
  markdown: string,
  rawHtml: RawHtml = "refuse"
): Promise<ProseMirrorNode | undefined> {
  const { promise, resolve } = Promise.withResolvers<ProseMirrorNode | undefined>();
  // A text Dispatch does not store carries no tree, so this is the parsing path.
  renderWithEngine(markdown, undefined, "space", rawHtml, ({ engine }) => {
    resolve(engine?.parse(markdown, "space", rawHtml));
  });
  return promise;
}

/** The plain text of `markdown` parsed through the shared engine under `rawHtml`, or `undefined`
 *  where the engine answered nothing for it. */
async function parseThroughSharedEngine(
  markdown: string,
  rawHtml: RawHtml = "refuse"
): Promise<string | undefined> {
  const doc = await parsedThroughSharedEngine(markdown, rawHtml);
  return doc === undefined ? undefined : doc.textBetween(0, doc.content.size, " ", " ");
}

// During a release the process that answers the page can be of the other build, and its schema
// route names that build's manifest. The engine parses with the manifest this page was built
// with, so a typed block that manifest declares reads as that block whatever the route would say,
// and the engine asks no server for a schema.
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

/**
 * What `parseThroughSharedEngine` must answer for `entry`, derived from the table's own reading
 * rather than written out again here. The helper joins the document's blocks with a space and
 * writes a space for every leaf; a paragraph's stored reading is that paragraph's own text with
 * runs of whitespace collapsed. For a document whose every block is a paragraph - a list item's
 * and a table cell's paragraph among them - and which holds no inline leaf, the two are the same
 * string, which is why the shapes below are the families' paragraph-only documents. The shapes
 * that hold a heading, a code block or a leaf are read against the table in
 * `fixture-table-readings.test.ts`, where a DOM says what each paragraph reads as.
 */
function wholeText(entry: PmdocFixture): string {
  return entry.reading.paragraphs.map((paragraph) => paragraph.text).join(" ");
}

/** The bodies the parses after a refused one carry: eight documents of the fixture table, one
 *  for each markdown shape this engine must keep reading, and two for the addresses - a list
 *  (`lists`), the tilde-beside-emphasis shapes (`emphasis-beside-a-tilde`), the spelling a
 *  writer's backslash forces (`writer-spells-a-flanked-letter-after-a-backslash`), the
 *  addresses two linkifiers argue over (`email-autolinks-in-a-spec`,
 *  `bare-addresses-each-with-its-own-host`), text shaped like a directive this schema has no
 *  block for (`directive-like-text`), the mark spans a document carries (`marks`) and text
 *  outside ASCII (`unicode`). */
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

// LEGION-540. A body the schema has no node for throws, and that body falls back to its literal
// text. The throw must stop there: the next bodies through the same engine, on the same page,
// are unrelated text someone else wrote, and they render formatted. Before the headless editor
// dropped its refused parser, the one or two parses after a throw threw too, so a numbered list
// under a raw-HTML or mark-span turn in the live transcript read as `1. **Stop** …`. A span of a
// mark kind this schema does not carry still throws (reference-style links now resolve, so they
// no longer do), so it drives the recovery this test guards; removing the drop-on-throw in
// `@legion/proof-editor`'s headless parser fails the assertions after the refused parse.
test("a parse the engine refuses leaves the next parses of unrelated text intact", async () => {
  const warm = fixture("emphasis");
  expect(await parseThroughSharedEngine(warm.markdown)).toBe(wholeText(warm));
  // A span of a mark kind this schema has no parser for: the parser throws mid-paragraph.
  expect(
    await parseThroughSharedEngine('see <span data-dispatch="bogus">this</span> now')
  ).toBeUndefined();
  for (const entry of unrelatedBodies) {
    expect(await parseThroughSharedEngine(entry.markdown), entry.name).toBe(wholeText(entry));
  }
});

// The boundary the browser rows measure (`e2e/heavy-bodies.e2e.ts`, whose two shortest rows sit
// one character under it): a body of exactly `markdownWorkerThreshold` characters is parsed
// where every body always was, on the page's own thread, and one character more is parsed in the
// worker (sjawhar/legion#2519).
describe("the parse worker's threshold", () => {
  afterEach(restoreParseWorker);

  test("a body of exactly the threshold parses on the page, one character more in the worker", async () => {
    await warmMarkdownRenderer();
    const worker = installFakeParseWorker();
    // One paragraph of one word, so each body is exactly as long as the count under test.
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
      // The engine is loaded, so this body is answered in the caller's own commit, parsed, the
      // way every body was before the worker: nothing about it is pending.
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
      // One character more, and the body is answered at once as pending, with no document: the
      // literal text is what a surface paints until the worker answers.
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

// The cache names a body's answer by both parse policies and the source. Were the raw-HTML
// policy left out of that name, the document's reading of a body holding the `<!-- legion: … -->`
// footer - the footer drawn as the characters its author wrote - would be served to the comment
// that asked for `text`, which draws it as nothing, and that comment would show the footer for as
// long as the answer is kept. The worker's test double reads the request's own fields, so only
// the cache can show this.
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
      // A document's policy draws the footer as the text it is, which is what the cache holds.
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
      // The second policy is a parse of its own: `answer(1)` names a request the engine sends
      // only where the cache told the two apart.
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

/** The headline the plain-words projection (`useMarkdownHeadline`) reads of `tree` - the whole
 *  text, or its first line - under `taskComments`, and whether the tree reads as it did before. */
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

// The task form's comment (`task-comments.ts`) in the plain-words projection: its paragraph is
// passed over at its own visit, so the projection of each form - an ordered item, a later item,
// two blocks, a quote around the task - reads as the same tree with only that comment taken out of
// its JSON, its whole text and its first line alike, and an ordered item still opens on its number.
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
