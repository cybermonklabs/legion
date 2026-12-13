import { afterEach, describe, expect, test } from "bun:test";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { refusalsWhileTextRefused } from "@legion/proof-editor/testing";

import manifest from "../../../../../envoy/internal/dispatch/pmdoc/schema/blocks.json";
import { fixture, type PmdocFixture } from "../../__tests__/pmdoc-fixtures";
import { loadedEngine } from "./engine-state";
import {
  type MarkdownRendering,
  parsesInTheWorker,
  type RawHtml,
  renderWithEngine,
  warmMarkdownRenderer,
} from "./markdown-engine";
import { markdownWorkerThreshold } from "./markdown-worker-threshold";
import { flushTasks, installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";

/** Renders `markdown` through the shared engine as a surface would, under `rawHtml` (`"refuse"`,
 *  as a document takes it, by default), and answers the parsed document, or `undefined` where the
 *  engine answered nothing for it. */
function parsedThroughSharedEngine(
  markdown: string,
  rawHtml: RawHtml = "refuse"
): Promise<ProseMirrorNode | undefined> {
  const { promise, resolve } = Promise.withResolvers<ProseMirrorNode | undefined>();
  // A text Dispatch does not store carries no tree, so this is the parsing path; the render
  // answers once the one parser has loaded.
  renderWithEngine(markdown, undefined, "space", rawHtml, ({ engine }) => {
    resolve(engine === undefined ? undefined : loadedEngine()?.parse(markdown, "space", rawHtml));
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

test("a server tree draws with display-only operations, while a missing tree loads the parser", async () => {
  const { promise, resolve } = Promise.withResolvers<MarkdownRendering>();
  renderWithEngine(
    "**not the server's words**",
    {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [{ type: "text", text: "Server words", marks: [{ type: "strong" }] }],
        },
      ],
    },
    "space",
    "refuse",
    resolve
  );
  const rendered = await promise;
  expect(rendered.parsed?.textContent).toBe("Server words");
  expect(rendered.parsed?.firstChild?.firstChild?.marks[0]?.type.name).toBe("strong");
  expect(rendered.pending).toBe(false);
  expect(rendered.openMermaidFence).toBe(false);
  expect(rendered.engine).toBeDefined();
  expect("parse" in (rendered.engine ?? {})).toBe(false);
  expect(await parseThroughSharedEngine("**Parsed words**")).toBe("Parsed words");
  expect(loadedEngine()).toBeDefined();
});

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

// A body the parser refuses falls back to its literal text. The throw must stop there: the next
// bodies through the same engine, on the same page, are unrelated text someone else wrote, and
// they render formatted. A parse that throws once it has opened the document leaves its parser's
// stack open, so `@legion/proof-editor`'s headless parser drops that parser and the next parse
// builds a fresh one; removing that drop fails the assertions after the refused parse. The throw
// comes from a text runner of the loaded engine's own schema, put back before the next bodies.
const REFUSED = "The host refuses this body.";

test("a parse the engine refuses leaves the next parses of unrelated text intact", async () => {
  const warm = fixture("emphasis");
  expect(await parseThroughSharedEngine(warm.markdown)).toBe(wholeText(warm));
  const engine = loadedEngine();
  if (engine === undefined) throw new Error("the shared engine did not load");
  let refused: string | undefined = "";
  expect(
    await refusalsWhileTextRefused(engine.schema, REFUSED, async () => {
      refused = await parseThroughSharedEngine(REFUSED);
    }),
    "the shared parse reaches the engine schema's refusing runner"
  ).toBeGreaterThan(0);
  expect(refused).toBeUndefined();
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
