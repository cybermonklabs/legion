/** One Markdown parser and one writer, read from the built page against the real server: the
 *  live editor's Milkdown context holds the one assembly's parse and write (`createHeadlessProof`,
 *  `packages/proof-editor/src/lib-headless.ts`), a paste reads through it, a copy and a priority's
 *  save write through it as the server renders the same tree, a surface that parses a text with no
 *  server tree draws it as the server's display tree does, Quote reply writes a selection through
 *  it, and a textarea's list Tab waits for its parser. The built bundle and the two source trees
 *  hold no other parse or write of Markdown. The browser must observe the built chunks: a unit
 *  test's warm engine cannot prove when a cold page downloads its parser.
 *
 *  A seed is the inventory's seed form (`packages/proof-editor/tests/fixtures/
 *  inline-unicode-boundaries.json`): every character of the paragraph a hexadecimal numeric
 *  character reference and each mark's delimiters around its words, so the seed reads as its tree
 *  whatever a writer spells.
 *
 *  @stack real the server's display trees, its rendering of a text
 *  (`POST /api/v1/markdown/round-trip`), the built page's chunks and their resource timing, and the
 *  built bundle's source maps */
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { AGENT_STREAM_PROTOCOL, type AgentStreamFrame } from "@legion/contracts";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import type {} from "../web/src/features/doc/editor";

import { type FakeSession, setLiveSessions } from "./agents";
import {
  createIssue,
  createMessage,
  createPriority,
  createProject,
  endPriority,
  listIssueMessages,
  listPriorities,
  markdownRoundTrip,
  publishAgentStreamFrame,
} from "./api";
import { copyFrom, pasteInto } from "./editor";
import { frontLiveView } from "./live-views";
import { engineDocument, engineDocumentWriting } from "./read-back";
import { type Browser, expect, type Locator, type Page, type Route, test } from "./test";
import { withAlice } from "./users";

/** The headless assembly's entry chunk and the parse worker, as Vite names them after their
 *  source modules. The row requires at least one such request after the first edit, so a build
 *  that renamed them fails here instead of checking an empty set. */
const PARSER_ENTRY = String.raw`/(?:lib-headless|markdown-parse\.worker)-[^/]+\.js(?:\?|$)`;
const FIRST_SCREEN = "one-engine-server-first-screen";
const SERVER_WORDS = "ServerTreeFirstScreen";

/** The parser requests the page made, each with when it started, on the page's own clock. */
function parserRequests(page: Page) {
  return page.evaluate(
    (pattern) =>
      performance
        .getEntriesByType("resource")
        .filter((entry) => new RegExp(pattern).test(entry.name))
        .map(({ name, startTime }) => ({ name, startTime })),
    PARSER_ENTRY
  );
}

test("server-tree first screen precedes parser requests and the first edit loads the parser", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "One Markdown engine", spec: "Spec." });
  // A stored message arrives with the server's display tree: its first screen needs no parser.
  await createMessage(issue.key, { body: `Server **${SERVER_WORDS}** words.` });

  // Before the page loads: keep every resource entry, and mark the first screen two frames after
  // the server tree's strong words are drawn with a size.
  await page.addInitScript(
    ({ mark, words }) => {
      performance.setResourceTimingBufferSize(100_000);
      let scheduled = false;
      const observer = new MutationObserver(() => {
        if (scheduled) return;
        const strong = [...document.querySelectorAll("strong")].find(
          (element) => element.textContent === words && element.getBoundingClientRect().height > 0
        );
        if (strong === undefined) return;
        scheduled = true;
        observer.disconnect();
        requestAnimationFrame(() => requestAnimationFrame(() => performance.mark(mark)));
      });
      observer.observe(document, { childList: true, subtree: true });
    },
    { mark: FIRST_SCREEN, words: SERVER_WORDS }
  );
  await page.goto(`/issues/${issue.key}/conversation`);
  await expect
    .poll(() => page.evaluate((mark) => performance.getEntriesByName(mark).length, FIRST_SCREEN))
    .toBe(1);

  // The first edit loads the parser if the page's idle warm has not yet.
  const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
  await field.focus();
  await expect.poll(async () => (await parserRequests(page)).length).toBeGreaterThan(0);

  const firstScreen = await page.evaluate(
    (mark) => performance.getEntriesByName(mark)[0]?.startTime,
    FIRST_SCREEN
  );
  expect(firstScreen, "the server tree's first screen was never marked").toBeDefined();
  for (const request of await parserRequests(page)) {
    expect(
      request.startTime,
      `${request.name} started before the first screen`
    ).toBeGreaterThanOrEqual(firstScreen as number);
  }

  // The parser that loaded serves the edit: Tab nests the second item under the first.
  await field.fill("- one\n- two");
  await expect
    .poll(async () => {
      await field.press("End");
      await field.press("Tab");
      return field.inputValue();
    })
    .toBe("- one\n  - two");
});

/** The desktop size each row opens its page at: 1440 by 900 px. */
const WIDE = { height: 900, width: 1440 } as const;

/** The header that asks the server for the tree it reads a stored text into. */
const TREES = { "Dispatch-Trees": "1" } as const;

/** Each code point of `text` as a hexadecimal numeric character reference: the seed form. */
function referenced(text: string): string {
  return [...text]
    .map((char) => `&#x${(char.codePointAt(0) ?? 0).toString(16).toUpperCase()};`)
    .join("");
}

/** A paragraph as a reader reads it: its text, a hard break as a line feed, and each mark's
 *  ranges [from, to) over that text in code points, the adjacent runs of one mark joined, ordered
 *  by start and then by name. A top-level block that is not a paragraph names its kind. */
interface Reading {
  readonly block?: string;
  readonly text: string;
  readonly marks: readonly (readonly [string, number, number])[];
}

/** A run of a paragraph's text and the names of the marks over it. */
interface Run {
  readonly text: string;
  readonly marks: readonly string[];
}

/** The reading of `runs`, in order, counted in code points. */
function readingOf(runs: readonly Run[], block = "paragraph"): Reading {
  let text = "";
  const marks: [string, number, number][] = [];
  for (const run of runs) {
    if (run.text === "") continue;
    const from = [...text].length;
    const to = from + [...run.text].length;
    for (const name of run.marks) {
      const open = marks.find(([mark, , end]) => mark === name && end === from);
      if (open === undefined) marks.push([name, from, to]);
      else open[2] = to;
    }
    text += run.text;
  }
  marks.sort(([one, from], [other, start]) => from - start || one.localeCompare(other));
  return block === "paragraph" ? { marks, text } : { block, marks, text };
}

/** The reading of each top-level block of `doc`, a ProseMirror document as JSON: its text nodes in
 *  order, each under its marks' types, inline HTML as its value and a hard break as a line feed. */
function documentReadings(doc: DocumentJSON | undefined): Reading[] {
  return (doc?.content ?? []).map((block) => {
    const runs: Run[] = [];
    const visit = (node: DocumentJSON): void => {
      const text =
        node.type === "html"
          ? String(node.attrs?.value ?? "")
          : node.type === "hardbreak"
            ? "\n"
            : node.text;
      if (text !== undefined) {
        runs.push({ marks: (node.marks ?? []).map(({ type }) => type), text });
      }
      for (const child of node.content ?? []) visit(child);
    };
    visit(block);
    return readingOf(runs, block.type);
  });
}

/** The reading of each element `blocks` matches as the page draws it: its text nodes in order and
 *  each hard break (`br[data-type="hardbreak"]`) as one line feed, each under the marks the
 *  elements up to the block draw (`strong`, `em`, `del`, `s`, `code`, `a`); an element that is no
 *  paragraph names its tag. ProseMirror's own `br` and `img` fillers, text in
 *  `contenteditable="false"` chrome and a span with no mark stand for nothing of the document. */
async function drawnReadings(blocks: Locator): Promise<Reading[]> {
  const drawn = await blocks.evaluateAll((elements) =>
    elements.map((element) => {
      const tags: Record<string, string | undefined> = {
        A: "link",
        CODE: "inlineCode",
        DEL: "strike_through",
        EM: "emphasis",
        S: "strike_through",
        STRONG: "strong",
      };
      const runs: { marks: string[]; text: string }[] = [];
      const walker = document.createTreeWalker(
        element,
        NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT
      );
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const hardBreak = node instanceof HTMLBRElement && node.dataset.type === "hardbreak";
        if (node.nodeType !== Node.TEXT_NODE && !hardBreak) continue;
        const marks: string[] = [];
        let chrome = false;
        for (let at = node.parentElement; at !== null && at !== element; at = at.parentElement) {
          if (at.getAttribute("contenteditable") === "false" && at.dataset.type !== "html") {
            chrome = true;
          }
          const mark = tags[at.tagName];
          if (mark !== undefined) marks.push(mark);
        }
        if (!chrome) runs.push({ marks, text: hardBreak ? "\n" : (node.textContent ?? "") });
      }
      return { block: element.tagName === "P" ? "paragraph" : element.tagName.toLowerCase(), runs };
    })
  );
  return drawn.map(({ block, runs }) => readingOf(runs, block));
}

/** Attaches `body` to the row's report as `name`: text as it is, anything else as JSON. */
async function attach(name: string, body: unknown): Promise<void> {
  await test
    .info()
    .attach(
      name,
      typeof body === "string"
        ? { body, contentType: "text/plain" }
        : { body: JSON.stringify(body, null, 2), contentType: "application/json" }
    );
}

/** The priority `id` as the server answers it, with the tree it reads its description into. */
async function priorityOf(id: string) {
  const { priorities } = await listPriorities({}, { headers: TREES });
  return priorities?.find((one) => one.id === id);
}

/** Writes a priority of alice's whose description is `description`, opens its page signed in as
 *  her at the desktop size with the editor's test handle registered
 *  (`window.__dispatchEditorHandles`, `web/src/features/doc/editor.ts`), and runs `check` with the
 *  page, the description's editor and the priority's id once the editor has its handle. The
 *  priority is retired after, pass or fail. */
async function withDescription(
  browser: Browser,
  title: string,
  description: string,
  check: (page: Page, editor: Locator, id: string) => Promise<void>
): Promise<void> {
  const { id } = await createPriority({ description, owner: "alice", title });
  try {
    await withAlice(browser, async (page) => {
      await page.setViewportSize(WIDE);
      await page.addInitScript(() => {
        window.__dispatchEditorHandles = new WeakMap();
      });
      await page.goto(`/priorities/${id}`);
      const editor = page.getByRole("textbox", { exact: true, name: "Description" });
      await expect
        .poll(() => editor.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) ?? false), {
          message: "the description's editor registers its handle",
        })
        .toBe(true);
      await check(page, editor, id);
    });
  } finally {
    await endPriority(id);
  }
}

/** The tree the description's editor holds, as JSON. */
function heldTree(editor: Locator): Promise<DocumentJSON> {
  return editor.evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the description's editor has no test handle");
    return handle.view.state.doc.toJSON() as DocumentJSON;
  });
}

// Step (1): the live editor's Milkdown context, read from the page through the handle a browser
// check registers: `parserCtx` and `serializerCtx` hold the parse and the write of one assembly
// that createHeadlessProof built with the live options - the editor's own schema, its block
// schema, typed blocks read live and no block id minted - the parse reading a soft break as the
// live editor's paste does (`'inline'`). The handle answers an identity (`markdownAssembly`,
// `packages/proof-editor/src/assembly-identity.ts`): no parse or write is reached through it.
// SLOW(>=2s): a priority written and its page drawn with the editor's handle registered.
test("a priority description's parserCtx and serializerCtx hold the one assembly built with the live options", async ({
  browser,
}) => {
  await withDescription(browser, "One assembly", "", async (_page, editor) => {
    const read = await editor.evaluate((dom) => {
      const handle = window.__dispatchEditorHandles?.get(dom);
      if (handle === undefined) throw new Error("the description's editor has no test handle");
      const markdownAssembly: unknown = Reflect.get(handle, "markdownAssembly");
      if (typeof markdownAssembly !== "function") return null;
      const answer = markdownAssembly.call(handle) as { parser?: unknown; serializer?: unknown };
      const summary = (value: unknown) => {
        if (typeof value !== "object" || value === null) return null;
        const one = value as {
          assembly: number;
          options: Record<string, unknown>;
          softBreaks?: string;
        };
        return {
          assembly: one.assembly,
          blockId:
            one.options.blockId === null
              ? "none minted"
              : one.options.blockId === undefined
                ? "minted"
                : "a generator of its own",
          blockSchema: one.options.blockSchema === undefined ? "none" : "given",
          options: Object.keys(one.options).sort(),
          schema:
            one.options.schema === handle.view.state.schema
              ? "the editor's"
              : one.options.schema === undefined
                ? "its own"
                : "another",
          softBreaks: one.softBreaks ?? null,
          typedBlocks: one.options.typedBlocks ?? null,
        };
      };
      return { parser: summary(answer.parser), serializer: summary(answer.serializer) };
    });
    await attach("the assemblies parserCtx and serializerCtx hold", read);
    expect(
      read,
      "the editor's handle answers the assembly parserCtx and serializerCtx belong to"
    ).not.toBeNull();
    const live = {
      blockId: "none minted",
      blockSchema: "given",
      options: ["blockId", "blockSchema", "schema", "typedBlocks"],
      schema: "the editor's",
      typedBlocks: "live",
    };
    expect(read?.serializer, "the assembly serializerCtx holds the write of").toEqual({
      ...live,
      assembly: expect.any(Number),
      softBreaks: null,
    });
    expect(read?.parser, "the assembly parserCtx holds the parse of").toEqual({
      ...live,
      assembly: read?.serializer?.assembly,
      softBreaks: "inline",
    });
  });
});

/** Plain `see a`, strong `!Zed` and plain ` here`: the paragraph of steps (2) to (4). */
const STRONG_BEFORE = "see a";
const STRONG_WORDS = "!Zed";
const STRONG_AFTER = " here";
const STRONG_SEED = `${referenced(STRONG_BEFORE)}**${referenced(STRONG_WORDS)}**${referenced(STRONG_AFTER)}`;
const STRONG_READING: Reading = {
  marks: [["strong", 5, 9]],
  text: `${STRONG_BEFORE}${STRONG_WORDS}${STRONG_AFTER}`,
};

// Steps (2) to (4): the seed, read as its paragraph by the engine under Bun and by the server
// before anything is written, pasted as plain text into a fresh description, is the tree the
// editor holds; the copy of that paragraph is the one assembly's write of it, by the same writer
// under Bun; and PriorityDescription's own save stores Markdown that the server's rendering
// (`markdownRoundTrip`) gives back byte for byte, as it renders the seed's tree.
// SLOW(>=2s): two priorities written, a paste, a copy, a save, three renderings and two bun runs.
test("a pasted seed of strong punctuation after a letter is the editor's tree, copies as the one assembly writes it and saves as the server renders it", async ({
  browser,
}) => {
  const seedEngine = documentReadings(engineDocument(STRONG_SEED));
  const seedPriority = await createPriority({
    description: STRONG_SEED,
    owner: "alice",
    title: "Strong seed read",
  });
  const seedServer = documentReadings(
    (await priorityOf(seedPriority.id))?.description_tree as DocumentJSON | undefined
  );
  await endPriority(seedPriority.id);
  await attach("the seed and its readings", {
    engine: seedEngine,
    seed: STRONG_SEED,
    server: seedServer,
  });
  expect(seedEngine, "the engine's reading of the seed").toEqual([STRONG_READING]);
  expect(seedServer, "the server's reading of the seed").toEqual([STRONG_READING]);

  await withDescription(browser, "Strong pasted", "", async (page, editor, id) => {
    await editor.focus();
    await pasteInto(editor, { html: "", text: STRONG_SEED });
    await expect
      .poll(async () => documentReadings(await heldTree(editor)), {
        message: "the tree the editor holds once the seed is pasted",
      })
      .toEqual([STRONG_READING]);
    expect(await drawnReadings(editor.locator(":scope > *")), "the editor's drawing").toEqual([
      STRONG_READING,
    ]);
    const held = await heldTree(editor);
    await attach("the tree the editor holds", held);

    await editor.focus();
    await page.keyboard.press("ControlOrMeta+a");
    const copied = (await copyFrom(editor)).text;
    const written = engineDocumentWriting(held);
    await attach("the copy's text/plain and the one assembly's write", { copied, written });
    expect(copied, "the copy's text/plain against the one assembly's write").toBe(written);

    await editor.blur();
    let stored = "";
    await expect
      .poll(async () => (stored = (await priorityOf(id))?.description ?? ""), {
        message: "the description PriorityDescription saves",
      })
      .not.toBe("");
    const rendered = (await markdownRoundTrip({ markdown: stored })).markdown;
    const seedRendered = (await markdownRoundTrip({ markdown: STRONG_SEED })).markdown;
    await attach("the stored description and the server's renderings", {
      rendered,
      seedRendered,
      stored,
    });
    const soft = expect.configure({ soft: true });
    soft(stored, "the stored description against the server's rendering of it").toBe(rendered);
    soft(stored, "the stored description against the server's rendering of the seed").toBe(
      seedRendered
    );
    soft(
      documentReadings((await priorityOf(id))?.description_tree as DocumentJSON | undefined),
      "the server's reading of the stored description"
    ).toEqual([STRONG_READING]);
  });
});

/** The repository's root, from this file's directory (`packages/dispatch/e2e/`). */
const REPOSITORY = fileURLToPath(new URL("../../../", import.meta.url));

/** The built page the harness's server serves, and the source map of each of its chunks. */
const WEB_DIST = join(REPOSITORY, "packages/dispatch/web/dist");

/** The source trees step (5) searches beside the bundle. */
const SEARCHED_TREES = ["packages/proof-editor/src", "packages/dispatch/web/src"];

/** The one module that builds the parse and the write processors. */
const ASSEMBLY = "packages/proof-editor/src/lib-headless.ts";

/** The packages a module imports to build a remark parse or stringify processor. */
const PROCESSOR_PACKAGES: Readonly<Record<string, true>> = {
  remark: true,
  "remark-parse": true,
  "remark-stringify": true,
  unified: true,
};

/** Each package whose own reader or writer a module would call directly, and that function. */
const GRAMMAR_CALLS: Readonly<Record<string, string>> = {
  "mdast-util-from-markdown": "fromMarkdown",
  "mdast-util-to-markdown": "toMarkdown",
  micromark: "micromark",
};

/** Markdown parsers other than the engine's, which the bundle must hold none of. */
const OTHER_PARSERS = [
  "commonmark",
  "markdown-it",
  "marked",
  "remarkable",
  "showdown",
  "snarkdown",
];

/** The browser's readers and writer of Markdown whose grammar an import does not show, each in its
 *  module: each that stands must take its facts from the one engine it is given or loads. */
const HAND_READERS: readonly (readonly [string, string])[] = [
  ["packages/dispatch/web/src/features/decision-card/stored-reading.ts", "parsedReading"],
  ["packages/dispatch/web/src/features/conversation/textarea-list-tab.ts", "listTabEdit"],
  ["packages/dispatch/web/src/features/threads/selection-markdown.ts", "selectionMarkdown"],
  ["packages/dispatch/web/src/features/refs/code-ranges.ts", "codeRanges"],
  ["packages/dispatch/web/src/features/refs/party-references.ts", "readInlineLinks"],
];

/** Every module file under `tree`, a path from the repository's root, tests left out. */
function moduleFiles(tree: string): string[] {
  return readdirSync(join(REPOSITORY, tree), { recursive: true })
    .map((file) => join(tree, String(file)))
    .filter(
      (file) =>
        /\.(?:[cm]?[jt]sx?)$/.test(file) &&
        !/(?:\.test\.|\.stories\.|\/__tests__\/|\/tests\/)/.test(file)
    );
}

/** Each import of `text` that binds a value: the package it names, and the names it binds, a
 *  default as `default`, a namespace as `*`, and a dynamic import as `import()`. */
function valueImports(text: string): { from: string; names: string[] }[] {
  const found: { from: string; names: string[] }[] = [];
  for (const [, typeOnly, clause = "", from = ""] of text.matchAll(
    /^\s*import\s+(type\s+)?([\s\S]*?)\s+from\s+["']([^"']+)["']/gm
  )) {
    if (typeOnly !== undefined) continue;
    const braced = /\{([\s\S]*)\}/.exec(clause)?.[1] ?? "";
    const named = braced
      .split(",")
      .map((item) => item.trim())
      .filter((item) => item !== "" && !item.startsWith("type "))
      .map((item) => item.split(/\s+as\s+/)[0] ?? item);
    const outside = clause
      .replace(/\{[\s\S]*\}/, "")
      .split(",")
      .map((item) => item.trim())
      .filter((item) => item !== "")
      .map((item) => (item.startsWith("*") ? "*" : "default"));
    if (named.length + outside.length > 0) found.push({ from, names: [...outside, ...named] });
  }
  for (const [, from = ""] of text.matchAll(/\bimport\(\s*["']([^"']+)["']\s*\)/g)) {
    found.push({ from, names: ["import()"] });
  }
  return found;
}

/** What `file` holds that parses or writes Markdown outside the one assembly. */
function grammarFindings(file: string): string[] {
  const text = readFileSync(join(REPOSITORY, file), "utf8");
  const findings: string[] = [];
  for (const { from, names } of valueImports(text)) {
    if (PROCESSOR_PACKAGES[from] === true && file !== ASSEMBLY) {
      findings.push(`builds a remark processor: imports ${names.join(", ")} from ${from}`);
    }
    const call = GRAMMAR_CALLS[from];
    if (
      call !== undefined &&
      names.some(
        (name) => name === call || name === "default" || name === "*" || name === "import()"
      )
    ) {
      findings.push(`calls ${call} directly: imports ${names.join(", ")} from ${from}`);
    }
  }
  for (const [reader, name] of HAND_READERS) {
    if (reader !== file) continue;
    const at = text.search(new RegExp(`\\bfunction ${name}\\(`));
    if (at < 0) continue;
    const end = text.indexOf("\n}\n", at);
    const body = text.slice(at, end < 0 ? undefined : end);
    if (!/\bengine\b|\bloadedEngine\s*\(/.test(body)) {
      findings.push(`reads or writes Markdown by hand: ${name} takes nothing from the engine`);
    }
  }
  return findings;
}

/** Each source the built bundle's maps name, as a path from the repository's root, and how many
 *  maps named them. */
function bundledSources(): { maps: number; sources: Set<string> } {
  const directory = join(WEB_DIST, "source-maps");
  const maps = readdirSync(directory, { recursive: true })
    .map(String)
    .filter((file) => file.endsWith(".map"));
  const sources = new Set<string>();
  for (const map of maps) {
    const read = JSON.parse(readFileSync(join(directory, map), "utf8")) as { sources?: string[] };
    for (const source of read.sources ?? []) sources.add(source);
  }
  return { maps: maps.length, sources };
}

// Step (5), the search: the built bundle the server serves (each chunk's source map names the
// modules it holds) and the two source trees hold no module that builds a remark parse or
// stringify processor other than the one assembly, that calls fromMarkdown, toMarkdown or
// micromark directly, or holds one of the browser's readers and writer of Markdown that takes
// nothing from the engine; and the bundle holds no other Markdown parser. The page's own entry
// chunks are files of the dist the row reads, so the bundle searched is the one served. The
// assembly's own imports are found, so the search reads imports at all.
// SLOW(>=2s): the page drawn, the bundle's source maps and both source trees read.
test("the built bundle and the two source trees hold no Markdown parse or write but the one assembly's", async ({
  page,
}) => {
  await page.goto("/");
  const entries = await page.evaluate(() =>
    [...document.querySelectorAll("script[src]")].map((script) => script.getAttribute("src") ?? "")
  );
  const soft = expect.configure({ soft: true });
  soft(entries.length, "the page's entry chunks").toBeGreaterThan(0);
  for (const entry of entries) {
    const file = join(WEB_DIST, new URL(entry, page.url()).pathname);
    soft(() => readFileSync(file), `${entry} is a file of the dist searched`).not.toThrow();
  }

  const { maps, sources } = bundledSources();
  const searched = new Set(SEARCHED_TREES.flatMap(moduleFiles));
  const bundled = [...sources].filter((source) =>
    SEARCHED_TREES.some((tree) => source.startsWith(`${tree}/`))
  );
  const findings = [
    ...[...searched].flatMap((file) =>
      grammarFindings(file).map((finding) => ({ file, finding, where: "source" }))
    ),
    ...bundled
      .filter((file) => !searched.has(file))
      .flatMap((file) =>
        grammarFindings(file).map((finding) => ({ file, finding, where: "bundle" }))
      ),
    ...[...sources].flatMap((source) =>
      OTHER_PARSERS.filter((parser) => source.includes(`/node_modules/${parser}/`)).map(
        (parser) => ({
          file: source,
          finding: `another Markdown parser: ${parser}`,
          where: "bundle",
        })
      )
    ),
  ];
  const bundledFindings = findings.filter(({ file }) => bundled.includes(file));
  await attach("what the search read and found", {
    bundledModules: bundled.length,
    findings,
    findingsInTheBundle: bundledFindings,
    maps,
    searchedModules: searched.size,
  });
  soft(maps, "the bundle's source maps").toBeGreaterThan(0);
  soft(bundled, "the bundle holds the one assembly").toContain(ASSEMBLY);
  soft(
    valueImports(readFileSync(join(REPOSITORY, ASSEMBLY), "utf8")).filter(
      ({ from }) => PROCESSOR_PACKAGES[from] === true
    ).length,
    "the assembly's own processor imports, found by the search"
  ).toBeGreaterThan(0);
  soft(findings, "every module that parses or writes Markdown outside the one assembly").toEqual(
    []
  );
});

/** The session whose live view step (5) draws its samples in. */
const STREAM_SESSION: FakeSession = {
  capabilities: ["steer"],
  machine_id: "one-engine-host",
  session_id: "01a0e0c1-0000-7000-8000-00000000e5e1",
  title: "One engine session",
};

/** The texts of check c-later-line, each as a writer spells it: plain `x`, a hard break, and a line
 *  that opens with a closing tag with a space after its slash; and each line as a paragraph's first
 *  and only line. */
const LATER_LINE_TEXTS = ["</ div>", "</ div> x", "</ div x", "</ meta>", "</ meta> x"].flatMap(
  (line) => [`x\\\n${line}`, line]
);

/** The Markdown the live editor's writer at baseline B, main 33d76c4f, writes for plain `x`,
 *  emphasis over `Zed`, U+0085 and plain `y`, and for plain `x` and U+0085, strong over `d`,
 *  emphasis over `e` and plain `y`: each a delimiter run right beside U+0085, which the two
 *  readers of B read otherwise. */
const BASELINE_WRITER_TEXTS = ["x*Zed*\u0085y", "x\u0085**d***e*y"];

/** The samples step (5) draws, each with its name, U+0085 named so. */
const STREAM_SAMPLES = [...LATER_LINE_TEXTS, ...BASELINE_WRITER_TEXTS].map((text) => ({
  name: JSON.stringify(text).replaceAll("\u0085", "U+0085"),
  text,
}));

/** `text` as a turn the session wrote, numbered `index`. */
function streamTurn(index: number, text: string): AgentStreamFrame {
  return {
    kind: "message",
    message: {
      at: 1_000 + index * 100,
      id: `sample-${index}`,
      parts: [{ text, type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq: index + 2,
    v: 1,
  };
}

/** The display tree the server reads each of `samples` into: each sent as a message of a new
 *  issue, stored, and read back with its body's tree (`Dispatch-Trees: 1`). */
async function serverTrees(
  samples: readonly { readonly text: string }[]
): Promise<(DocumentJSON | undefined)[]> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "Context.", title: "Display samples" });
  const sent: string[] = [];
  for (const { text } of samples) sent.push((await createMessage(issue.key, { body: text })).id);
  const messages = await listIssueMessages(issue.key, { headers: TREES });
  return sent.map(
    (id) =>
      messages.find(({ message }) => message.id === id)?.message.body_tree as
        | DocumentJSON
        | undefined
  );
}

/** Holds what the page drew for the sample `name` to the reading of `tree`, the server's display
 *  tree of the same text, softly, and answers the record of both for the row's report. */
function compareDrawing(
  name: string,
  text: string,
  drawn: readonly Reading[],
  tree: DocumentJSON | undefined,
  surface: string
) {
  const server = documentReadings(tree);
  const soft = expect.configure({ soft: true });
  soft(tree, `${name}: the server's display tree`).toBeDefined();
  soft(drawn, `${name}: ${surface} against the server's display tree`).toEqual(server);
  return { drawn, name, server, text, tree };
}

// Step (5), a surface that parses a text with no server tree: the live view draws each turn the
// session wrote with the page's own parse (`AgentThread.tsx`, `MarkdownText`). Each sample is a
// turn, and the same text sent as a message is stored and read by the server into its display tree
// (`Dispatch-Trees: 1`): the page's drawing of each turn reads as that tree. No sample holds a soft
// break, so the turn's reading of one as a line and the server's as a space never meet.
// SLOW(>=2s): an issue and twelve messages written and read, a replay published, twelve turns drawn.
test("the live view draws each streamed sample as the server's display tree of the same text", async ({
  browser,
}) => {
  const trees = await serverTrees(STREAM_SAMPLES);

  await setLiveSessions([STREAM_SESSION]);
  await publishAgentStreamFrame(
    STREAM_SESSION.session_id,
    {
      conversation: { id: "samples", kind: "conversation", seq: 1, v: AGENT_STREAM_PROTOCOL },
      frames: STREAM_SAMPLES.map(({ text }, index) => streamTurn(index, text)),
      session_id: STREAM_SESSION.session_id,
      v: 1,
    },
    "replay"
  );
  await withAlice(browser, async (page) => {
    await page.setViewportSize(WIDE);
    await page.goto(`/agents/${STREAM_SESSION.session_id}/live`);
    const thread = frontLiveView(page).getByTestId("agent-thread");
    const records = [];
    for (const [index, { name, text }] of STREAM_SAMPLES.entries()) {
      const body = thread
        .locator(`[data-message-id="sample-${index}"]`)
        .locator(".dispatch-markdown:not([data-markdown-pending])")
        .first();
      await body.scrollIntoViewIfNeeded();
      await expect(body).toBeVisible();
      const drawn = await drawnReadings(body.locator(":scope > *"));
      records.push(compareDrawing(name, text, drawn, trees[index], "the live view's drawing"));
    }
    await attach("each sample, its drawing and the server's display tree", records);
  });
});

// Step (5), a send the server has not answered: the live view's composer sends each sample to the
// session, and while the send is held at the network the page draws it with its own parse
// (`PendingSendTurn.tsx`, `agent-send-held`), as the server reads a body (soft breaks as spaces,
// an HTML comment as nothing); that drawing reads as the server's display tree of the same text.
// Each send is then let through to the server before the next.
// SLOW(>=2s): an issue and twelve messages written and read, twelve sends held, drawn, let through.
test("a held send draws each sample as the server's display tree of the same text", async ({
  browser,
}) => {
  const trees = await serverTrees(STREAM_SAMPLES);
  await setLiveSessions([STREAM_SESSION]);
  await publishAgentStreamFrame(
    STREAM_SESSION.session_id,
    {
      conversation: { id: "sends", kind: "conversation", seq: 1, v: AGENT_STREAM_PROTOCOL },
      frames: [streamTurn(0, "Ready for the samples.")],
      session_id: STREAM_SESSION.session_id,
      v: 1,
    },
    "replay"
  );
  await withAlice(browser, async (page) => {
    await page.setViewportSize(WIDE);
    await page.goto(`/agents/${STREAM_SESSION.session_id}/live`);
    const view = frontLiveView(page);
    await expect(view.getByTestId("agent-thread")).toContainText("Ready for the samples.");
    const held: Route[] = [];
    await page.route(`**/api/v1/agents/${STREAM_SESSION.session_id}/messages`, async (route) => {
      if (route.request().method() === "POST") held.push(route);
      else await route.fallback();
    });
    const records = [];
    for (const [index, { name, text }] of STREAM_SAMPLES.entries()) {
      await view.getByTestId("agent-composer").locator("textarea").fill(text);
      await view.getByRole("button", { name: "Send" }).click();
      await expect.poll(() => held.length, { message: `${name}: the send held` }).toBe(index + 1);
      const turn = view.getByTestId("agent-send-held").last();
      await expect(turn.getByRole("status")).toHaveText("Sending…");
      const body = turn.locator(".dispatch-markdown:not([data-markdown-pending])").first();
      await expect(body).toBeVisible();
      const drawn = await drawnReadings(body.locator(":scope > *"));
      records.push(compareDrawing(name, text, drawn, trees[index], "the held send's drawing"));
      const answered = page.waitForResponse(
        (response) => response.request() === held[index]?.request()
      );
      await held[index]?.continue();
      await answered;
      await expect(view.getByTestId("agent-send-held")).toHaveCount(0);
    }
    await attach("each sample, its drawing and the server's display tree", records);
  });
});

/** A paragraph holding strong, emphasis, a link and inline code, which step (6) quotes whole. */
const QUOTED_BODY =
  "Read **the plan**, then *the notes* at [the docs](https://example.com/docs) and run `make check` now.";

/** Selects from the start of `start` to the end of `end` among the text `scope` holds, as a
 *  reader's drag would. */
async function selectWords(scope: Locator, start: string, end: string): Promise<void> {
  await scope.evaluate(
    (root, words) => {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      const texts: Text[] = [];
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        texts.push(node as Text);
      }
      const head = texts.find((node) => node.data.includes(words.start));
      const tail = [...texts].reverse().find((node) => node.data.includes(words.end));
      if (head === undefined || tail === undefined) throw new Error("no text holds the words");
      const range = document.createRange();
      range.setStart(head, head.data.indexOf(words.start));
      range.setEnd(tail, tail.data.lastIndexOf(words.end) + words.end.length);
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
    },
    { end, start }
  );
}

/** `quote`, a box's quote of Markdown (`> ` before each line, `>` alone on a blank one, a blank
 *  line after), as the Markdown it quotes; `undefined` for a value of any other shape. */
function unquoted(quote: string): string | undefined {
  if (!quote.endsWith("\n\n")) return undefined;
  const lines = quote.slice(0, -2).split("\n");
  if (!lines.every((line) => line === ">" || line.startsWith("> "))) return undefined;
  return lines.map((line) => line.slice(2)).join("\n");
}

// Step (6): Quote reply of a message's whole paragraph of strong, emphasis, a link and inline code
// sets the Conversation's composer to the quote of the one serializer's write of that paragraph's
// tree: the tree the server read the message into, written by the same writer under Bun.
// SLOW(>=2s): an issue and a message written and read, the Conversation drawn, a bun run.
test("Quote reply of strong, emphasis, a link and inline code quotes the one serializer's write of the selection", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "Context.", title: "Quoted marks" });
  const message = await createMessage(issue.key, { body: QUOTED_BODY });
  const tree = (await listIssueMessages(issue.key, { headers: TREES })).find(
    (entry) => entry.message.id === message.id
  )?.message.body_tree as DocumentJSON | undefined;
  const paragraph = tree?.content?.[0];
  expect(paragraph?.type, "the server's tree of the message holds its paragraph").toBe("paragraph");
  const written = engineDocumentWriting({
    content: paragraph === undefined ? [] : [paragraph],
    type: "doc",
  }).replace(/\n+$/, "");

  await page.setViewportSize(WIDE);
  await page.goto(`/issues/${issue.key}/conversation`);
  const body = page
    .locator(`[data-turn="message:${message.id}"]`)
    .locator(".dispatch-markdown")
    .first();
  await expect(body).toContainText("make check");
  await selectWords(body, "Read", "now.");
  await expect(
    page.locator('[data-selection-bar] [data-selection-action="Quote reply"]')
  ).toBeVisible();
  await page.keyboard.press("q");
  const box = page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("textbox", { exact: true, name: "Comment" });
  await expect(box).not.toHaveValue("");
  const quote = await box.inputValue();
  await attach("the tree, the one serializer's write and the quote", { quote, tree, written });
  expect(unquoted(quote), "the Markdown the box quotes").toBe(written);
});

// Step (7): a textarea list item's Tab takes the item's place from the one assembly's parser, so
// while the page holds no parser - its chunks held at the network - Tab leaves the text as it is,
// and once they load Tab nests the item and Shift+Tab lifts it back. The held requests are
// counted, so the hold is no hold of nothing.
// SLOW(>=2s): an issue written, the Conversation drawn, its parser chunks held and then let go.
test("a textarea list item's Tab waits for the one assembly's parser, then nests and lifts the item", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "Context.", title: "List Tab" });
  const held: Route[] = [];
  let holding = true;
  const parser = new RegExp(PARSER_ENTRY);
  await page.route(
    (url) => parser.test(url.href),
    async (route) => {
      if (holding) held.push(route);
      else await route.continue();
    }
  );
  await page.setViewportSize(WIDE);
  await page.goto(`/issues/${issue.key}/conversation`);
  const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
  await field.fill("- one\n- two");
  await field.press("End");
  await field.press("Tab");
  expect(await field.inputValue(), "the text after Tab while the parser is held").toBe(
    "- one\n- two"
  );
  await expect.poll(() => held.length, { message: "the parser requests held" }).toBeGreaterThan(0);

  holding = false;
  for (const route of held) await route.continue();
  await expect
    .poll(async () => {
      await field.focus();
      await field.press("End");
      await field.press("Tab");
      return field.inputValue();
    })
    .toBe("- one\n  - two");
  await field.press("Shift+Tab");
  await expect(field).toHaveValue("- one\n- two");
});
