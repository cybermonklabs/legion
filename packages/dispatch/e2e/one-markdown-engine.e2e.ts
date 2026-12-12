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
import { isDeepStrictEqual } from "node:util";

import { AGENT_STREAM_PROTOCOL, type AgentStreamFrame } from "@legion/contracts";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { pmdocFixtures } from "../web/src/__tests__/pmdoc-fixtures";
import type {} from "../web/src/features/doc/editor";

import { type FakeSession, setLiveSessions } from "./agents";
import {
  baseUrl,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createPriority,
  createProject,
  editArtifact,
  endPriority,
  getIssueDecisions,
  listIssueMessages,
  listPriorities,
  markdownRoundTrip,
  publishAgentStreamFrame,
  userHeaders,
} from "./api";
import { copyFrom, openSpec, pasteInto } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { specBlockRef } from "./issue-layout-seed-text";
import { frontLiveView } from "./live-views";
import { engineDocument, engineDocumentWriting } from "./read-back";
import { settledValue } from "./settled";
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
  // The poll above waited for the parser to load; this reads every request that started.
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
 *  order, each under its marks' types, inline HTML as its value, a hard break as a line feed, and
 *  each footnote reference or definition's label, which the schema draws in `<sup>` or `<dt>`
 *  (`@milkdown/preset-gfm`'s `toDOM`). A code textblock's words are code, which the page draws in
 *  `<code>` as it draws a code span: they read under `inlineCode`, the name `drawnReadings` gives
 *  that element. */
function documentReadings(doc: DocumentJSON | undefined): Reading[] {
  return (doc?.content ?? []).map((block) => {
    const runs: Run[] = [];
    const visit = (node: DocumentJSON, code: boolean): void => {
      const text =
        node.type === "html"
          ? String(node.attrs?.value ?? "")
          : node.type === "hardbreak"
            ? "\n"
            : node.type === "footnote_reference" || node.type === "footnote_definition"
              ? String(node.attrs?.label ?? "")
              : node.text;
      if (text !== undefined) {
        const marks = (node.marks ?? []).map(({ type }) => type);
        runs.push({ marks: code ? ["inlineCode", ...marks] : marks, text });
      }
      for (const child of node.content ?? [])
        visit(child, code || CODE_TEXTBLOCKS[node.type] === true);
    };
    visit(block, false);
    return readingOf(runs, block.type);
  });
}

/** A rule `drawnReadings` reads the page's drawing by to reach the parse's tree, which a control
 *  drops to show the rule decides its sample:
 *  - `proof marks`: a Proof or dispatch mark's span (`span[data-proof]`, `span[data-dispatch]`,
 *    drawn by `proof-marks.ts` and `dispatch-marks.ts`) is that mark.
 *  - `bare references`: an address the page's link pass wrapped in a link after the paint
 *    (`[data-dispatch-bare]`, `referenceLink` in `RefLink.tsx`, an `a`, or the span a control
 *    host's `inertLinks` puts in its place) is the plain words the parse left,
 *    the address itself where the portal drew the target's name in its place.
 *  - `missing references`: a link whose target the page found missing
 *    (`[data-dispatch-missing]`, `unlinkMissingReference`) is the link the parse drew, even where a
 *    control host's inert span lost its link marker with it. */
type ReaderRule = "proof marks" | "bare references" | "missing references";

/** The reading of each element `blocks` matches as the parse drew it, before the page's
 *  reference pass (`ReaderRule`): its text nodes in order and each hard break
 *  (`br[data-type="hardbreak"]`) as one line feed, each under the marks the elements up to the
 *  block draw (`strong`, `em`, `del`, `s`, `code`, `a`, the span a host that takes no link of its
 *  own draws a link's words in, `span[data-markdown-link]`, `inertLinks` in
 *  `useRenderedMarkdown.tsx`, and the mark spans); an element that is no paragraph names its tag.
 *  ProseMirror's own `br` and `img` fillers, text in `contenteditable="false"` chrome, in a button,
 *  in an SVG or hidden from the reader, and a span with no mark stand for nothing of the document.
 *  `without` drops one rule, for a control. */
async function drawnReadings(blocks: Locator, without?: ReaderRule): Promise<Reading[]> {
  const drawn = await blocks.evaluateAll((elements, dropped) => {
    const tags: Record<string, string | undefined> = {
      A: "link",
      CODE: "inlineCode",
      DEL: "strike_through",
      EM: "emphasis",
      S: "strike_through",
      STRONG: "strong",
    };
    const proofMarks: Record<string, string | undefined> = {
      approved: "proofApproved",
      authored: "proofAuthored",
      comment: "proofComment",
      flagged: "proofFlagged",
      suggestion: "proofSuggestion",
    };
    const markOf = (at: Element): string | undefined => {
      if (dropped !== "proof marks") {
        const proof = at.getAttribute("data-proof");
        if (proof !== null) return proofMarks[proof];
        if (at.getAttribute("data-dispatch") === "ask") return "dispatchAsk";
      }
      if (at.hasAttribute("data-markdown-link")) return "link";
      const tag = tags[at.tagName];
      if (tag !== undefined) return tag;
      if (dropped !== "missing references" && at.hasAttribute("data-dispatch-missing")) {
        return "link";
      }
      return undefined;
    };
    return elements.map((element) => {
      const runs: { marks: string[]; text: string }[] = [];
      const above = (node: Node): { marks: string[]; chrome: boolean } => {
        const marks: string[] = [];
        let chrome = false;
        for (let at = node.parentElement; at !== null && at !== element; at = at.parentElement) {
          if (
            at.tagName === "BUTTON" ||
            at instanceof SVGElement ||
            at.getAttribute("aria-hidden") === "true" ||
            (at.getAttribute("contenteditable") === "false" && at.dataset.type !== "html")
          ) {
            chrome = true;
          }
          const mark = markOf(at);
          if (mark !== undefined) marks.push(mark);
        }
        return { chrome, marks };
      };
      const bareOf = (node: Node): Element | null => {
        if (dropped === "bare references") return null;
        const bare = node.parentElement?.closest("[data-dispatch-bare]") ?? null;
        return bare !== null && bare !== element && element.contains(bare) ? bare : null;
      };
      const walker = document.createTreeWalker(
        element,
        NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT
      );
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        if (
          dropped !== "bare references" &&
          node instanceof Element &&
          node.matches("[data-dispatch-bare]")
        ) {
          const { chrome, marks } = above(node);
          const address =
            node.getAttribute("data-dispatch-ref") ?? node.getAttribute("data-dispatch-missing");
          // An address's words are the address; another form's portal draws the words it reads.
          const words = [...node.querySelectorAll("*")]
            .filter(
              (inner) => inner instanceof SVGElement || inner.getAttribute("aria-hidden") === "true"
            )
            .reduce(
              (text, chromeNode) => text.replace(chromeNode.textContent ?? "", ""),
              node.textContent ?? ""
            );
          const text =
            node.getAttribute("data-dispatch-bare") === "address" && address !== null
              ? address
              : words;
          if (!chrome) runs.push({ marks, text });
          continue;
        }
        if (bareOf(node) !== null) continue;
        const hardBreak = node instanceof HTMLBRElement && node.dataset.type === "hardbreak";
        if (node.nodeType !== Node.TEXT_NODE && !hardBreak) continue;
        const { chrome, marks } = above(node);
        if (!chrome) runs.push({ marks, text: hardBreak ? "\n" : (node.textContent ?? "") });
      }
      return { block: element.tagName === "P" ? "paragraph" : element.tagName.toLowerCase(), runs };
    });
  }, without);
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
  // The entry scripts are in the served HTML, which goto's load event has already parsed.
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

/** The session whose live view and composer step (5) draws its samples in. */
const STREAM_SESSION: FakeSession = {
  capabilities: ["steer"],
  machine_id: "one-engine-host",
  session_id: "01a0e0c1-0000-7000-8000-00000000e5e1",
  title: "One engine session",
};

/** A text step (5) draws, and the name a failure gives it. */
interface Sample {
  readonly name: string;
  readonly text: string;
}

/** The texts of check c-later-line, each as a writer spells it: plain `x`, a hard break, and a line
 *  that opens with a closing tag with a space after its slash; and each line as a paragraph's first
 *  and only line. */
const LATER_LINE_TEXTS = ["</ div>", "</ div> x", "</ div x", "</ meta>", "</ meta> x"].flatMap(
  (line) => [`x\\\n${line}`, line]
);

/** The Markdown the live editor's writer at baseline B, main 33d76c4f, writes for plain `x`,
 *  emphasis over `Zed`, U+0085 and plain `y`, and for plain `x` and U+0085, strong over `d`,
 *  emphasis over `e` and plain `y`: each a delimiter run right beside U+0085. */
const BASELINE_WRITER_TEXTS = ["x*Zed*\u0085y", "x\u0085**d***e*y"];

/** The samples the negative control names, each named by its text, U+0085 named so. */
const NAMED_SAMPLES: readonly Sample[] = [...LATER_LINE_TEXTS, ...BASELINE_WRITER_TEXTS].map(
  (text) => ({ name: JSON.stringify(text).replaceAll("\u0085", "U+0085"), text })
);

/** Every input of pmdoc's corpus files, from the fixture table generated from them. A file of no
 *  text is no body Dispatch stores or a composer sends, and Dispatch stores no text that holds
 *  U+0000 (`NUL_CHARACTER`), so those inputs are left out. */
const CORPUS_SAMPLES: readonly Sample[] = pmdocFixtures
  .filter(({ markdown }) => markdown.trim() !== "" && !markdown.includes("\u0000"))
  .map(({ markdown, name }) => ({ name: `corpus ${name}`, text: markdown }));

/** The directory of the inventories of plan task one-engine. */
const INVENTORIES = new URL("../../proof-editor/tests/fixtures/", import.meta.url);

/** A run of an inventory tree's paragraph: its text and its marks, a strong or emphasis mark with
 *  the marker it is held with. */
interface TreeRun {
  readonly text: string;
  readonly marks: readonly { readonly type: string; readonly marker?: "_" | "*" }[];
}

/** An inventory tree: one paragraph of runs, in a quote or a bullet list's one item where it names
 *  one. */
interface InventoryTree {
  readonly block?: "blockquote" | "list_item";
  readonly runs: readonly TreeRun[];
}

/** The nodes around a tree's paragraph, outermost first. */
const BLOCK_PATH: Readonly<Record<"blockquote" | "list_item", readonly string[]>> = {
  blockquote: ["blockquote"],
  list_item: ["bullet_list", "list_item"],
};

/** `trees` as one document's JSON, each tree's paragraph in the block it stands in. */
function treesDocument(trees: readonly InventoryTree[]): DocumentJSON {
  return {
    content: trees.map(({ block, runs }) =>
      (block === undefined ? [] : BLOCK_PATH[block]).reduceRight(
        (inner: DocumentJSON, type): DocumentJSON => ({ content: [inner], type }),
        {
          content: runs.map(({ marks, text }) =>
            marks.length === 0
              ? { text, type: "text" }
              : {
                  marks: marks.map(({ marker, type }) =>
                    marker === undefined ? { type } : { attrs: { marker }, type }
                  ),
                  text,
                  type: "text",
                }
          ),
          type: "paragraph",
        }
      )
    ),
    type: "doc",
  };
}

/** `items` in groups of at most `size`, in order. */
function groups<T>(items: readonly T[], size: number): T[][] {
  const out: T[][] = [];
  for (let at = 0; at < items.length; at += size) out.push(items.slice(at, at + size));
  return out;
}

/** Every tree of the inventories as text, a group of trees to a text: the unicode-boundary
 *  members' seeds, which both readers read as the members, joined by blank lines; and each other
 *  inventory's trees as the one writer of this commit writes them (`engineDocumentWriting`). A
 *  group the writer cannot write is answered beside the samples, never dropped in silence. */
function inventorySamples(): { samples: Sample[]; unwritten: { name: string; error: string }[] } {
  const read = (file: string): unknown =>
    JSON.parse(readFileSync(new URL(file, INVENTORIES), "utf8"));
  const { fixtures: members } = read("inline-unicode-boundaries.json") as {
    fixtures: { seed: string }[];
  };
  const writerTrees = read("inline-writer-trees.json") as Record<string, unknown>;
  const touching = read("inline-touching-edges.json") as InventoryTree[];
  const samples: Sample[] = groups(members, 48).map((group, at) => ({
    name: `unicode boundary seeds, group ${at + 1}`,
    text: `${group.map(({ seed }) => seed).join("\n\n")}\n`,
  }));
  const unwritten: { name: string; error: string }[] = [];
  const tree = [
    ...Object.entries(writerTrees).flatMap(([set, trees]) =>
      Array.isArray(trees) ? [{ name: `writer trees ${set}`, trees: trees as InventoryTree[] }] : []
    ),
    ...groups(touching, 100).map((trees, at) => ({
      name: `touching edges, group ${at + 1}`,
      trees,
    })),
  ];
  for (const { name, trees } of tree) {
    try {
      samples.push({ name, text: engineDocumentWriting(treesDocument(trees)) });
    } catch (error) {
      unwritten.push({ error: error instanceof Error ? error.message : String(error), name });
    }
  }
  return { samples, unwritten };
}

/** Step (5)'s sample set, which every surface that parses a text with no server tree draws: the
 *  named samples, every storable corpus input and every inventory tree. Each inventory group the
 *  writer could not write fails the row, and the count of each part is in the row's report. */
async function sampleSet(): Promise<Sample[]> {
  const inventory = inventorySamples();
  await attach("inventory groups the writer could not write", inventory.unwritten);
  expect(inventory.unwritten, "every inventory group written").toEqual([]);
  await attach("the samples this surface draws", {
    corpus: CORPUS_SAMPLES.length,
    inventory: inventory.samples.length,
    named: NAMED_SAMPLES.length,
  });
  return [...NAMED_SAMPLES, ...CORPUS_SAMPLES, ...inventory.samples];
}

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

/** One sample as Dispatch stored it: the issue whose message it is, the message, and the display
 *  tree the server read its body into; or the server's refusal of it. */
interface Stored {
  readonly issue: string;
  readonly id?: string;
  readonly tree?: DocumentJSON;
  readonly refused?: string;
}

/** Each of `samples` sent as a message, forty to an issue, stored, and read back with its body's
 *  display tree (`Dispatch-Trees: 1`). The project `CORE` must exist. */
async function storeSamples(samples: readonly Sample[]): Promise<Stored[]> {
  const stored: Stored[] = [];
  for (const [at, group] of groups(samples, 40).entries()) {
    const issue = await createIssue({
      force: true,
      project: "CORE",
      spec: "Context.",
      title: `Display samples ${at + 1}`,
    });
    const sent: { id?: string; refused?: string }[] = [];
    for (const { text } of group) {
      try {
        sent.push({ id: (await createMessage(issue.key, { body: text })).id });
      } catch (error) {
        sent.push({ refused: error instanceof Error ? error.message : String(error) });
      }
    }
    const messages = await listIssueMessages(issue.key, { headers: TREES });
    for (const { id, refused } of sent) {
      const tree = messages.find(({ message }) => message.id === id)?.message.body_tree as
        | DocumentJSON
        | undefined;
      stored.push({ id, issue: issue.key, refused, tree });
    }
  }
  return stored;
}

/** A drawn element as the comparison reads it: its tag, the attributes that carry what a node
 *  holds, and its children, text merged; or a text. */
type Shape = string | readonly [string, Readonly<Record<string, string>>, ...Shape[]];

/** The attribute a drawn reference's resolved page stands in, where the shapes carry it apart from
 *  the Markdown destination (`data-dispatch-ref`): whether and where a reference opens is what the
 *  page learns of its target, not what the text writes. */
const RESOLVED = "resolved-href";

/** What each element `roots` matches draws, as `Shape`s: a span with none of the kept attributes
 *  is read through, as are the classes, ids, block ids and styles of every element, since a
 *  drawing of a document carries them by its paint and not by its tree; a button, an SVG, an
 *  element hidden from the reader and `contenteditable="false"` chrome are left out. A reference's
 *  `href` is kept as `RESOLVED` beside its destination, and a reference whose target the page found
 *  missing (`data-dispatch-missing`, the `missing references` rule of `ReaderRule`) keeps its
 *  destination with no resolved page; `without` drops that rule, for a control. */
function drawnStructures(roots: Locator, without?: "missing references"): Promise<Shape[][]> {
  return roots.evaluateAll(
    (elements, { dropped, resolved }) => {
      const keep = [
        "align",
        "alt",
        "checked",
        "colspan",
        "data-dispatch-ref",
        "data-type",
        "href",
        "rowspan",
        "src",
        "start",
        "title",
        "type",
      ];
      type Drawn = string | [string, Record<string, string>, ...Drawn[]];
      const add = (out: Drawn[], piece: Drawn) => {
        const last = out.at(-1);
        if (typeof piece === "string" && typeof last === "string")
          out[out.length - 1] = last + piece;
        else out.push(piece);
      };
      const read = (node: Node): Drawn[] => {
        const out: Drawn[] = [];
        for (const child of node.childNodes) {
          if (child.nodeType === Node.TEXT_NODE) {
            if ((child.textContent ?? "") !== "") add(out, child.textContent ?? "");
            continue;
          }
          if (!(child instanceof Element)) continue;
          const tag = child.tagName.toLowerCase();
          if (
            tag === "button" ||
            tag === "svg" ||
            child.getAttribute("aria-hidden") === "true" ||
            child.getAttribute("contenteditable") === "false"
          ) {
            continue;
          }
          const attrs: Record<string, string> = {};
          for (const name of keep) {
            const value = child.getAttribute(name);
            if (value !== null) attrs[name] = value;
          }
          const missing = child.getAttribute("data-dispatch-missing");
          if (dropped !== "missing references" && missing !== null) {
            attrs["data-dispatch-ref"] ??= missing;
          }
          if (attrs["data-dispatch-ref"] !== undefined && attrs.href !== undefined) {
            attrs[resolved] = attrs.href;
            delete attrs.href;
          }
          if (tag === "span" && Object.keys(attrs).length === 0) {
            for (const piece of read(child)) add(out, piece);
          } else {
            out.push([tag, attrs, ...read(child)]);
          }
        }
        return out;
      };
      return elements.map(read);
    },
    { dropped: without, resolved: RESOLVED }
  );
}

/** The drawing of each of `stored` on the issue Conversation tab, from the display tree the server
 *  read its body into: the page's own drawing of the server's tree, by the renderer every body
 *  takes. A sample the server refused is drawn as nothing. `control` names one sample drawn again
 *  without the `missing references` rule, as `controlShape`. */
async function storedStructures(
  page: Page,
  stored: readonly Stored[],
  control: number
): Promise<{ shapes: Shape[][]; controlShape: Shape[] }> {
  const shapes: Shape[][] = [];
  let controlShape: Shape[] = [];
  let open: string | undefined;
  for (const [at, { id, issue }] of stored.entries()) {
    if (id === undefined) {
      shapes.push([]);
      continue;
    }
    if (issue !== open) {
      await page.goto(`/issues/${issue}/conversation`);
      open = issue;
    }
    const body = page
      .locator(`[data-turn="message:${id}"]`)
      .locator(".dispatch-markdown:not([data-markdown-pending])")
      .first();
    await body.scrollIntoViewIfNeeded();
    await expect(body).toBeVisible();
    const [shape = []] = await drawnStructures(body);
    shapes.push(shape);
    if (at === control) {
      await expect(body.locator("[data-dispatch-missing]").first()).toBeAttached();
      [controlShape = []] = await drawnStructures(body, "missing references");
    }
  }
  return { controlShape, shapes };
}

/** Holds what the page drew for the sample `name` to the reading of `tree`, the server's display
 *  tree of the same text, as `read` reads it, softly, and answers the record of both for the row's
 *  report. */
function compareDrawing(
  name: string,
  text: string,
  drawn: readonly Reading[],
  tree: DocumentJSON | undefined,
  surface: string,
  read: (tree: DocumentJSON | undefined) => Reading[] = documentReadings
) {
  const server = read(tree);
  const soft = expect.configure({ soft: true });
  soft(tree, `${name}: the server's display tree`).toBeDefined();
  soft(drawn, `${name}: ${surface} against the server's display tree`).toEqual(server);
  return { drawn, name, server, text, tree };
}

/** The node types whose content the inline painter draws as one block of words, beside any node
 *  that holds an inline node (`INLINE_NODES`): ProseMirror's textblocks. */
const TEXTBLOCKS: Readonly<Record<string, true>> = {
  code_block: true,
  frontmatter: true,
  heading: true,
  paragraph: true,
};
/** The textblocks whose schema says `code: true`, which the painter draws inside `<code>`
 *  (`paint-inline-markdown.ts`); frontmatter's is upstream's `editor/schema/frontmatter.ts`. */
const CODE_TEXTBLOCKS: Readonly<Record<string, true>> = {
  code_block: true,
  frontmatter: true,
};
const INLINE_NODES: Readonly<Record<string, true>> = {
  footnote_reference: true,
  hardbreak: true,
  html: true,
  image: true,
  text: true,
};

/** The reading an inline painter (`paint-inline-markdown.ts`) draws of `tree`: one run of text in
 *  the one element it paints, empty where no textblock holds words. Each non-empty textblock is in
 *  document order, one space before each but the first, a hard break a space, a picture no words,
 *  a footnote reference its label (as `documentReadings` reads it), and a code textblock's words
 *  in the `<code>` it is drawn in. */
function paintedReading(tree: DocumentJSON | undefined): Reading[] {
  const runs: Run[] = [];
  let first = true;
  const visit = (node: DocumentJSON): void => {
    const content = node.content ?? [];
    const textblock =
      TEXTBLOCKS[node.type] === true || content.some(({ type }) => INLINE_NODES[type] === true);
    if (!textblock) {
      for (const child of content) visit(child);
      return;
    }
    if (content.length === 0) return;
    if (!first) runs.push({ marks: [], text: " " });
    first = false;
    const code = CODE_TEXTBLOCKS[node.type] === true ? ["inlineCode"] : [];
    for (const child of content) {
      const text =
        child.type === "hardbreak"
          ? " "
          : child.type === "html"
            ? String(child.attrs?.value ?? "")
            : child.type === "footnote_reference"
              ? String(child.attrs?.label ?? "")
              : child.text;
      if (text !== undefined) {
        runs.push({ marks: [...code, ...(child.marks ?? []).map(({ type }) => type)], text });
      }
    }
  };
  if (tree !== undefined) visit(tree);
  return inlineReadings([readingOf(runs)]);
}

/** A drawing of one inline run of text, as a preview or a diff draws a paragraph: its text and
 *  marks, under no block. */
function inlineReadings(readings: readonly Reading[]): Reading[] {
  return readings.map(({ marks, text }) => ({ marks, text }));
}

/** `shape` with each reference's resolved page (`RESOLVED`) left out: what the text writes. */
function written(shape: Shape): Shape {
  if (typeof shape === "string") return shape;
  const [tag, attrs, ...children] = shape;
  const kept = Object.fromEntries(Object.entries(attrs).filter(([name]) => name !== RESOLVED));
  return [tag, kept, ...children.map(written)];
}

/** Each reference `shapes` draw, in order: the destination its text writes and the page the
 *  drawing resolved it to, `null` where it opens none. */
function drawnReferences(
  shapes: readonly Shape[]
): { destination: string; resolved: string | null }[] {
  const found: { destination: string; resolved: string | null }[] = [];
  const visit = (shape: Shape): void => {
    if (typeof shape === "string") return;
    const [, attrs, ...children] = shape;
    const destination = attrs["data-dispatch-ref"];
    if (destination !== undefined) found.push({ destination, resolved: attrs[RESOLVED] ?? null });
    for (const child of children) visit(child);
  };
  for (const shape of shapes) visit(shape);
  return found;
}

/** Holds each stored sample's drawing on a surface, `drawn`, to the page's drawing of the server's
 *  tree of the same text, `served`, softly, as the text writes it: each reference's destination
 *  compared, and the page it resolved to apart, since that is what the page learns of the target,
 *  not what either reader reads. A sample the server refused to store has no drawing of either
 *  kind (`bodyTrees`). Answers each pair that differs as written, and each sample whose
 *  references resolved apart, with both sides, for the row's report. */
function compareStructures(
  samples: readonly Sample[],
  stored: readonly Stored[],
  drawn: readonly Shape[][],
  served: readonly Shape[][],
  surface: string
) {
  const soft = expect.configure({ soft: true });
  const differing = [];
  const resolved = [];
  for (const [at, { name, text }] of samples.entries()) {
    if (stored[at]?.refused !== undefined) continue;
    const own = (drawn[at] ?? []).map(written);
    const server = (served[at] ?? []).map(written);
    soft(own, `${name}: ${surface} against the page's drawing of the server's tree`).toEqual(
      server
    );
    if (!isDeepStrictEqual(own, server)) {
      differing.push({ drawn: own, name, served: server, text, tree: stored[at]?.tree });
    }
    const references = {
      drawn: drawnReferences(drawn[at] ?? []),
      served: drawnReferences(served[at] ?? []),
    };
    if (!isDeepStrictEqual(references.drawn, references.served))
      resolved.push({ name, references, text });
  }
  return { differing, resolved };
}

/** A sample the server refused to store as a message: the code of its refusal, and the display-tree
 *  hook's reading of its text as a body, or the hook's own refusal on a server that has none. */
interface Unstorable {
  readonly name: string;
  readonly code?: string;
  readonly refused: string;
  readonly tree?: DocumentJSON;
  readonly hook?: string;
}

/** The server's display tree of each of `samples` read as a body: its stored message's tree, or,
 *  for a text the server refuses to store as a message, the display-tree hook's tree of it, each
 *  such sample answered in `unstorable` beside it. */
async function bodyTrees(
  samples: readonly Sample[],
  stored: readonly Stored[]
): Promise<{ trees: (DocumentJSON | undefined)[]; unstorable: Unstorable[] }> {
  const trees: (DocumentJSON | undefined)[] = [];
  const unstorable: Unstorable[] = [];
  for (const [at, { name, text }] of samples.entries()) {
    const { refused, tree } = stored[at] ?? {};
    if (refused === undefined) {
      trees.push(tree);
      continue;
    }
    const code = /"code":"([A-Z_]+)"/.exec(refused)?.[1];
    try {
      const read = await serverDisplayTree(text, "space");
      trees.push(read);
      unstorable.push({ code, name, refused, tree: read });
    } catch (error) {
      trees.push(undefined);
      unstorable.push({
        code,
        hook: error instanceof Error ? error.message : String(error),
        name,
        refused,
      });
    }
  }
  return { trees, unstorable };
}

/** The corpus samples that hold an ask block, which a message body refuses with
 *  `DECISION_BLOCK_IN_BODY`. The byte-order-mark sample came with `main`'s reading of a leading
 *  byte order mark (LINUX-3422), so a baseline older than that has no such sample. */
const DECISION_BLOCK_SAMPLES = [
  "corpus ask",
  "corpus ask-answer-holding-a-backslash-escape",
  "corpus ask-answered",
  "corpus ask-opening-with-a-list",
  "corpus byte-order-mark-before-an-ask-block",
  "corpus footnote-definition-ask-opening-with-a-list",
  "corpus typed-block-with-a-server-attribute",
  "corpus typed-blocks-of-every-type",
] as const;

/** Records `unstorable` and how many there are, and asserts refusal parity: of `samples`, exactly
 *  the expected ones are refused as messages, each with `DECISION_BLOCK_IN_BODY`. */
async function expectUnstorable(
  unstorable: readonly Unstorable[],
  samples: readonly Sample[],
  expected: readonly string[] = DECISION_BLOCK_SAMPLES
): Promise<void> {
  await attach(
    "each sample not storable as a message, its refusal and the server's tree",
    unstorable
  );
  await attach("the number of samples not storable as a message", unstorable.length);
  const drawn = new Set(samples.map(({ name }) => name));
  expect
    .soft(
      unstorable
        .map(({ code, name }) => ({ code, name }))
        .sort((left, right) => left.name.localeCompare(right.name)),
      "the samples refused as messages and their refusal codes"
    )
    .toEqual(
      expected
        .filter((name) => drawn.has(name))
        .map((name) => ({ code: "DECISION_BLOCK_IN_BODY", name }))
    );
}

/** The sample of the live view each rule of `drawnReadings` decides: a control reads it without
 *  that rule, where its reading must differ from the server's. */
const LIVE_VIEW_CONTROLS: Readonly<Record<string, ReaderRule>> = {
  "corpus marks": "proof marks",
  "corpus mention": "bare references",
};

/** The sample of the GitHub card each host-side rule of `drawnReadings` decides: a missing target
 *  under the card's inert links, and a bare address whose portal drew the target's name. */
const GITHUB_CARD_CONTROLS: Readonly<Record<string, ReaderRule>> = {
  "corpus links-followed-by-a-word-or-an-email": "missing references",
  "corpus markdown-surfaces-fixture": "bare references",
};

/** The sample whose bare address names an issue that does not exist, which the page drawing the
 *  server's tree finds missing: the control of `drawnStructures`' `missing references` rule. */
const MISSING_REFERENCE_CONTROL = "corpus link-addresses-after-a-bracket-no-link-opens";

/** The body's display tree the real server's engine reads `markdown` into, with soft breaks as
 *  `softBreaks` says. The authenticated test hook is mounted only when the harness enables the
 *  server's test hooks; a response without a tree, or a refused call, is an error, not a fallback
 *  to another reader. */
async function serverDisplayTree(
  markdown: string,
  softBreaks: "line" | "space"
): Promise<DocumentJSON> {
  const response = await fetch(new URL("/api/v1/markdown/_test/display-tree", baseUrl), {
    body: JSON.stringify({ markdown, soft_breaks: softBreaks }),
    headers: { ...(await userHeaders()), "Content-Type": "application/json" },
    method: "POST",
  });
  if (!response.ok) {
    throw new Error(`server display-tree ${response.status}: ${await response.text()}`);
  }
  const answer = (await response.json()) as { tree?: DocumentJSON };
  if (answer.tree === undefined) throw new Error("the display-tree hook answered no tree");
  return answer.tree;
}

// Step (5), a surface that parses a text with no server tree: the live view draws each turn the
// session wrote with the page's own parse (`AgentThread.tsx`, `MarkdownText`). The real server's
// display-tree test hook reads the same text in the same mode, with soft breaks as lines. Each
// drawn top-level block's text and mark ranges equal that tree's. The samples hold the named
// inputs, every nonempty corpus input and every inventory tree.
// SLOW(>=2s): each sample read by the server, the samples replayed and drawn in the live view.
test("the live view draws each streamed sample as the server's display tree of the same text", async ({
  browser,
}) => {
  test.setTimeout(20 * 60_000);
  const samples = await sampleSet();
  const trees: DocumentJSON[] = [];
  for (const { text } of samples) trees.push(await serverDisplayTree(text, "line"));
  await setLiveSessions([STREAM_SESSION]);
  await publishAgentStreamFrame(
    STREAM_SESSION.session_id,
    {
      conversation: { id: "samples", kind: "conversation", seq: 1, v: AGENT_STREAM_PROTOCOL },
      frames: samples.map(({ text }, index) => streamTurn(index, text)),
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
    const soft = expect.configure({ soft: true });
    const controlled: string[] = [];
    for (const [index, { name, text }] of samples.entries()) {
      const body = thread
        .locator(`[data-message-id="sample-${index}"]`)
        .locator(".dispatch-markdown:not([data-markdown-pending])")
        .first();
      await body.scrollIntoViewIfNeeded();
      await expect(body).toBeVisible();
      const drawn = inlineReadings(await drawnReadings(body.locator(":scope > *")));
      const server = inlineReadings(documentReadings(trees[index]));
      records.push({ drawn, name, server, text, tree: trees[index] });
      soft(drawn, `${name}: the live view against the server's tree in line mode`).toEqual(server);
      const rule = LIVE_VIEW_CONTROLS[name];
      if (rule !== undefined) {
        soft(
          inlineReadings(await drawnReadings(body.locator(":scope > *"), rule)),
          `${name}: the live view read without the ${rule} rule differs from the server's tree`
        ).not.toEqual(server);
        controlled.push(name);
      }
    }
    soft(controlled.sort(), "the live view's control samples, each read").toEqual(
      Object.keys(LIVE_VIEW_CONTROLS).sort()
    );
    await attach("every sample, its drawing and the server's tree in line mode", records);
    await attach("the number of samples the live view drew", records.length);
  });
});

// Step (5), a send the server has not answered: the live view's composer sends each sample to the
// session, and while the send is held at the network the page draws it with its own parse in the
// live view's mode, each soft break a line break (`AgentThread.tsx`, `softBreaks="line"`,
// `agent-send-held`). The body the held request posts is the composer's sample as its caller
// writes it: the box's text trimmed (`onNew`, `AgentRuntimeThread.tsx`), less any delivery command
// it opens with (`agentMessage`, `send-request.ts`), which no sample does. Each drawing reads as the
// server's display tree of that posted body in the same mode (the display-tree hook, soft breaks
// as lines). The samples are the named ones, every corpus input and every inventory tree. Each
// send is then let through to the server before the next.
// SLOW(>=2s): each sample sent, held, drawn, read by the server and let through.
test("a held send draws each sample as the server's display tree of the same text", async ({
  browser,
}) => {
  test.setTimeout(30 * 60_000);
  const samples = await sampleSet();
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
    const soft = expect.configure({ soft: true });
    const records = [];
    const refusals: { name: string; status: number }[] = [];
    for (const [index, { name, text }] of samples.entries()) {
      await view.getByTestId("agent-composer").locator("textarea").fill(text);
      await view.getByRole("button", { name: "Send" }).click();
      await expect.poll(() => held.length, { message: `${name}: the send held` }).toBe(index + 1);
      // The request's JSON is the agent message's create input; only its body is read.
      const sent = held[index]?.request().postDataJSON() as { body?: unknown } | undefined;
      const posted = typeof sent?.body === "string" ? sent.body : undefined;
      soft(posted, `${name}: the body the composer posts, its text trimmed`).toBe(text.trim());
      const turn = view.getByTestId("agent-send-held").last();
      await expect(turn.getByRole("status")).toHaveText("Sending…");
      const body = turn.locator(".dispatch-markdown:not([data-markdown-pending])").first();
      await expect(body).toBeVisible();
      const drawn = inlineReadings(await drawnReadings(body.locator(":scope > *")));
      const tree = await serverDisplayTree(posted ?? text, "line");
      const server = inlineReadings(documentReadings(tree));
      records.push({ drawn, name, posted, server, text, tree });
      soft(drawn, `${name}: the held send against the server's tree in line mode`).toEqual(server);
      const answered = page.waitForResponse(
        (response) => response.request() === held[index]?.request()
      );
      await held[index]?.continue();
      const response = await answered;
      if (!response.ok()) refusals.push({ name, status: response.status() });
      await expect(view.getByTestId("agent-send-held")).toHaveCount(refusals.length);
    }
    await attach(
      "each sample, the body posted, its drawing and the server's tree in line mode",
      records
    );
    await attach("each send the server refused, which the drawing preceded", refusals);
    await attach("the number of samples the held sends drew", records.length);
  });
});

// Step (5), a GitHub card: a body that is one GitHub pull request's address alone draws the pull
// request's card under it, and the card draws the body GitHub answers with the page's own parse
// (`Unfurl.tsx`, `github-reference-card`): GitHub's body is no text Dispatch stores, so it carries
// no tree. The harness's GitHub answers each sample as a pull request's body; the card's drawing,
// a preview of one run of text, reads as the server's display tree of the same text sent as a
// message, or, for a text the server refuses to store, the display-tree hook's tree of it
// (`bodyTrees`). The card stands inside a link, so it draws a link's words in a span that opens
// nothing (`inertLinks`), which reads as the link it is. Each group of forty cards is read on a
// Conversation of its own.
// SLOW(>=2s): every corpus and inventory sample stored, seeded as a pull request and drawn.
test("a GitHub card draws each sample as the server's display tree of the same text", async ({
  page,
}) => {
  test.setTimeout(30 * 60_000);
  const samples = await sampleSet();
  await createProject({ key: "CORE", name: "Core" });
  const stored = await storeSamples(samples);
  const { trees, unstorable } = await bodyTrees(samples, stored);
  await seedFakeGithub({
    "acme/widgets": {
      contents: "read",
      installation_id: 301,
      pull_requests: "read",
      pulls: Object.fromEntries(
        samples.map(({ text }, index) => [
          String(index + 1),
          { body: text, head_sha: "a".repeat(40), state: "open", title: `Sample ${index + 1}` },
        ])
      ),
    },
  });
  const cards = await storeSamples(
    samples.map(({ name }, index) => ({
      name,
      text: `https://github.com/acme/widgets/pull/${index + 1}`,
    }))
  );
  await page.setViewportSize(WIDE);
  const soft = expect.configure({ soft: true });
  const records = [];
  const controlled: string[] = [];
  let open: string | undefined;
  for (const [index, { name, text }] of samples.entries()) {
    const { id, issue, refused } = cards[index] ?? {};
    soft(
      refused,
      `${name}: the link that draws the card is stored with no refusal`
    ).toBeUndefined();
    if (id === undefined) continue;
    if (issue !== open) {
      await page.goto(`/issues/${issue}/conversation`);
      open = issue;
    }
    const turn = page.locator(`[data-turn="message:${id}"]`);
    await turn.scrollIntoViewIfNeeded();
    const preview = turn.locator(".dispatch-markdown:not([data-markdown-pending])").nth(1);
    // A body whose textblocks are all empty paints nothing, so its preview stands with no size.
    await soft(preview, `${name}: the GitHub card's body`).toBeAttached();
    // The soft attachment wait above has passed or failed, so zero here means it never drew.
    if ((await preview.count()) === 0) continue;
    const read = inlineReadings(await drawnReadings(preview));
    records.push(
      compareDrawing(name, text, read, trees[index], "the card's drawing", paintedReading)
    );
    const rule = GITHUB_CARD_CONTROLS[name];
    if (rule !== undefined) {
      if (rule === "missing references") {
        await expect(preview.locator("[data-dispatch-missing]").first()).toBeAttached();
      } else if (rule === "bare references") {
        await expect(preview.locator('[data-dispatch-bare="address"]').first()).not.toHaveText(
          /^dispatch:\/\//
        );
      }
      soft(
        inlineReadings(await drawnReadings(preview, rule)),
        `${name}: the card read without the ${rule} rule differs from the server's tree`
      ).not.toEqual(paintedReading(trees[index]));
      controlled.push(name);
    }
  }
  soft(controlled.sort(), "the GitHub card's control samples, each read").toEqual(
    Object.keys(GITHUB_CARD_CONTROLS).sort()
  );
  await attach("each sample, the card's drawing and the server's display tree", records);
  await attach("the number of samples the GitHub cards drew", records.length);
  await expectUnstorable(unstorable, samples);
});

// Step (5), a suggestion: a suggestion's card in the document's margin draws its replacement inside
// a diff (`ThreadCard.tsx`, `ReferenceHostIs host="diff"`), where `MarkdownBody` draws the
// characters it is handed and parses nothing (`hostDrawsMarkup`), so no grammar reads the text
// there, the one assembly's or another. Each named sample is a suggestion's replacement, stored
// with no refusal, and the card's `<ins>` holds the sample's exact characters, no renderer's
// element and no mark. The server's display tree of the same text sent as a message is recorded
// beside each drawing.
// SLOW(>=2s): the samples stored and read, twelve suggestions written, the document's margin drawn.
test("a suggestion's replacement draws each sample's characters and parses none of them", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const stored = await storeSamples(NAMED_SAMPLES);
  const anchors = NAMED_SAMPLES.map((_, index) => `Anchor${String.fromCharCode(65 + index)}x`);
  const issue = await createIssue({
    project: "CORE",
    spec: `${anchors.join(" ")}.\n`,
    title: "Suggested samples",
  });
  const suggestions: { id?: string; mark?: string; refused?: string }[] = [];
  for (const [index, { text }] of NAMED_SAMPLES.entries()) {
    try {
      const comment = await createComment(issue.key, {
        anchor: { artifact: "spec", quote: anchors[index] },
        body: "Suggested.",
        suggestion: { replace_with: text },
      });
      suggestions.push({ id: comment.id, mark: comment.anchor?.mark_id });
    } catch (error) {
      suggestions.push({ refused: error instanceof Error ? error.message : String(error) });
    }
  }
  await attach("each suggestion and what the server answered", suggestions);
  await page.setViewportSize(WIDE);
  await openSpec(page, issue.key, anchors[0] ?? "");
  const soft = expect.configure({ soft: true });
  const records = [];
  for (const [index, { name, text }] of NAMED_SAMPLES.entries()) {
    const { id, mark, refused } = suggestions[index] ?? {};
    soft(refused, `${name}: the suggestion is stored with no refusal`).toBeUndefined();
    soft(mark, `${name}: the suggestion holds a mark in the spec`).toBeDefined();
    if (id === undefined) continue;
    // ThreadCard names its card by the thread's key, the root comment's id.
    const replacement = page.locator(`[data-margin-item="${id}"]`).locator("ins").first();
    await replacement.scrollIntoViewIfNeeded();
    await expect(replacement, `${name}: the suggestion's replacement`).toBeVisible();
    const drawn = await replacement.evaluate((element) => ({
      html: element.outerHTML,
      marks: element.querySelectorAll("a, b, br, code, del, em, i, s, strong").length,
      rendered: element.querySelectorAll(".dispatch-markdown").length,
      text: element.textContent,
    }));
    records.push({ drawn, name, server: paintedReading(stored[index]?.tree), text });
    soft(drawn.text, `${name}: the replacement's characters`).toBe(text);
    soft(drawn.rendered, `${name}: renderer elements in the replacement`).toBe(0);
    soft(drawn.marks, `${name}: mark elements in the replacement`).toBe(0);
  }
  await attach("each sample, the replacement's DOM and the server's display tree", records);
});

/** Sends each of `page`'s API requests without its `Dispatch-Trees` header, to the real server,
 *  which then answers with no tree, and answers the record of each API answer the page reads:
 *  its address and whether it carried a tree. */
async function withoutTrees(page: Page): Promise<{ url: string; tree: boolean }[]> {
  await page.route("**/api/**", async (route) => {
    const headers = { ...route.request().headers() };
    delete headers["dispatch-trees"];
    await route.continue({ headers });
  });
  const answers: { url: string; tree: boolean }[] = [];
  page.on("response", async (response) => {
    if (!response.url().includes("/api/")) return;
    const body = await response.text().catch(() => "");
    answers.push({ tree: body.includes('_tree"'), url: response.url() });
  });
  return answers;
}

/** Holds `answers` (`withoutTrees`) to some answer read and none carrying a tree, softly, and
 *  attaches them to the row's report. */
async function expectNoTrees(answers: readonly { url: string; tree: boolean }[]): Promise<void> {
  await attach("each answer the page read, and whether it carried a tree", answers);
  const soft = expect.configure({ soft: true });
  soft(answers.length, "the answers the page read").toBeGreaterThan(0);
  soft(
    answers.filter(({ tree }) => tree).map(({ url }) => url),
    "the answers that carried a tree"
  ).toEqual([]);
}

// Step (5), a missing-tree fallback: a stored text whose answer carries no display tree is drawn
// from the page's own parse (`MarkdownBody`, `useRenderedMarkdown` with no tree), as every reader
// draws the answer of a server that sends none. Every sample is stored as a message, and each the
// server refuses to store is recorded with its refusal and the display-tree hook's tree of it,
// and counted (`bodyTrees`). The Conversation drawn from the server's trees is read first; drawn
// again with its requests asking for no tree (`withoutTrees`), and no answer the page reads
// carrying one, each message's drawing is the drawing of the server's tree as its text writes it,
// each reference's resolved page reported apart, and each named sample's reads as that tree.
// SLOW(>=2s): every corpus and inventory sample stored, and the Conversations drawn twice.
test("a message whose answer carries no tree draws each sample as the server's display tree of the same text", async ({
  browser,
}) => {
  test.setTimeout(30 * 60_000);
  const samples = await sampleSet();
  await createProject({ key: "CORE", name: "Core" });
  const stored = await storeSamples(samples);
  const { unstorable } = await bodyTrees(samples, stored);
  const control = samples.findIndex(({ name }) => name === MISSING_REFERENCE_CONTROL);
  let served: Shape[][] = [];
  let controlShape: Shape[] = [];
  await withAlice(browser, async (page) => {
    await page.setViewportSize(WIDE);
    ({ controlShape, shapes: served } = await storedStructures(page, stored, control));
  });
  await withAlice(browser, async (page) => {
    const answers = await withoutTrees(page);
    await page.setViewportSize(WIDE);
    const records = [];
    const drawn: Shape[][] = [];
    let open: string | undefined;
    for (const [index, { name, text }] of samples.entries()) {
      const { id, issue } = stored[index] ?? {};
      if (id === undefined) {
        drawn.push([]);
        continue;
      }
      if (issue !== open) {
        await page.goto(`/issues/${issue}/conversation`);
        open = issue;
      }
      const body = page
        .locator(`[data-turn="message:${id}"]`)
        .locator(".dispatch-markdown:not([data-markdown-pending])")
        .first();
      await body.scrollIntoViewIfNeeded();
      await expect(body, `${name}: the message's body`).toBeVisible();
      const [shape = []] = await drawnStructures(body);
      drawn.push(shape);
      if (index < NAMED_SAMPLES.length) {
        const read = await drawnReadings(body.locator(":scope > *"));
        records.push(
          compareDrawing(name, text, read, stored[index]?.tree, "the fallback's drawing")
        );
      }
    }
    await attach(
      "each named sample, the fallback's drawing and the server's display tree",
      records
    );
    const compared = compareStructures(samples, stored, drawn, served, "the fallback's drawing");
    expect
      .soft(control, `${MISSING_REFERENCE_CONTROL}: the control sample is in the set`)
      .not.toBe(-1);
    expect
      .soft(
        controlShape.map(written),
        `${MISSING_REFERENCE_CONTROL}: the server's drawing read without the missing references rule differs from the fallback's`
      )
      .not.toEqual((drawn[control] ?? []).map(written));
    await attach(
      "each sample whose fallback drawing differs from the server's tree drawn",
      compared.differing
    );
    await attach("each sample whose references the two drawings resolved apart", compared.resolved);
    await attach(
      "the number of samples the fallback drew",
      stored.filter(({ id }) => id !== undefined).length
    );
    await expectUnstorable(unstorable, samples);
    await expectNoTrees(answers);
  });
});

/** The words of the first run of the link to `href` in the server's tree, as a pill reads a link
 *  (`linkWordsAt`, `markdown-engine.ts`): from the first text node under the link, each text node
 *  under it and each hard break between two of them as a space, up to the first node that is
 *  neither, the link mark left out. */
function linkReading(tree: DocumentJSON | undefined, href: string): Reading[] {
  const linked = (node: DocumentJSON | undefined) =>
    (node?.marks ?? []).some(({ attrs, type }) => type === "link" && attrs?.href === href);
  const firstRun = (node: DocumentJSON): Run[] | undefined => {
    const children = node.content ?? [];
    const start = children.findIndex((child) => linked(child) && child.text !== undefined);
    if (start < 0) {
      for (const child of children) {
        const run = firstRun(child);
        if (run !== undefined) return run;
      }
      return undefined;
    }
    const runs: Run[] = [];
    for (let at = start; at < children.length; at += 1) {
      const child = children[at];
      if (child !== undefined && linked(child) && child.text !== undefined) {
        const marks = (child.marks ?? []).filter(({ type }) => type !== "link");
        runs.push({ marks: marks.map(({ type }) => type), text: child.text });
      } else if (child?.type === "hardbreak" && linked(children[at + 1])) {
        runs.push({ marks: [], text: " " });
      } else {
        break;
      }
    }
    return runs;
  };
  const runs = tree === undefined ? undefined : firstRun(tree);
  return runs === undefined || runs.length === 0 ? [] : inlineReadings([readingOf(runs)]);
}

/** Whether `tree` holds the address `href` in a text node outside code: a reference of its own,
 *  which every reader links, where no Markdown link holds it. */
function bareAddress(tree: DocumentJSON | undefined, href: string): boolean {
  const address = new RegExp(`${href.replace(/[.*+?^${}()|[\]\\/]/g, "\\$&")}(?![0-9A-Za-z])`);
  const visit = (node: DocumentJSON): boolean =>
    node.type !== "code_block" &&
    ((node.text !== undefined &&
      !(node.marks ?? []).some(({ type }) => type === "inlineCode") &&
      address.test(node.text)) ||
      (node.content ?? []).some(visit));
  return tree !== undefined && visit(tree);
}

/** A reading's text with each run of whitespace one space and its ends trimmed, and the names of
 *  its marks: what a one-line pill and a reading of the same words share. */
function lineWords(readings: readonly Reading[]): { text: string; marks: string[] } {
  return {
    marks: [...new Set(readings.flatMap(({ marks }) => marks.map(([mark]) => mark)))].sort(),
    text: readings
      .map(({ text }) => text)
      .join(" ")
      .replace(/\s+/g, " ")
      .trim(),
  };
}

// Step (5), a draft's reference pills: under a draft the composer draws a pill for each reference
// the draft writes, read through the page's own parse (`draft-pills.tsx`, `draftReading`), on one
// line. Each sample is written as a link's words to the issue `PILL-1`, and the same text is
// stored. Where the server's display tree of it holds the link, the draft draws one pill to that
// issue with the words of the link's first run (`linkReading`); a pill draws those words as plain
// text (`DraftReading.words`, `parsed-references.ts`), so their marks are recorded, not compared.
// Where it holds none, as for a sample of more than one paragraph, the address stands as bare
// words, a reference of its own outside code, and the draft draws one pill to that issue; where it
// holds neither, the draft draws none. Each named sample's tree holds the link.
// SLOW(>=2s): every corpus and inventory sample stored, and a draft typed and its pills settled.
test("a draft's reference pill reads each sample's words as the server's display tree of the same text does", async ({
  page,
}) => {
  test.setTimeout(30 * 60_000);
  const samples = await sampleSet();
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "PILL", name: "Pill" });
  const target = await createIssue({ project: "PILL", spec: "Context.", title: "Pill target" });
  const href = `dispatch://${target.key}`;
  const toTarget = new RegExp(`/issues/${target.key}(?:[/?#]|$)`);
  const drafts: Sample[] = samples.map(({ name, text }) => ({ name, text: `[${text}](${href})` }));
  const stored = await storeSamples(drafts);
  const { trees, unstorable } = await bodyTrees(drafts, stored);
  await page.setViewportSize(WIDE);
  await page.goto(`/issues/${target.key}/conversation`);
  const composer = page.getByRole("form", { name: "Comment composer" });
  const field = composer.getByLabel("Comment");
  const pills = composer.locator('section[aria-label="References"] a');
  const soft = expect.configure({ soft: true });
  const records = [];
  for (const [index, { name, text }] of drafts.entries()) {
    await field.fill(text);
    const drawn = await settledValue(
      `${name}: the draft's pills to ${target.key}`,
      async () => {
        // settledValue reads this list again until two reads agree, so one read decides nothing.
        const shown = await pills.evaluateAll((links) =>
          links.map((link, at) => ({ at, href: link.getAttribute("href") ?? "" }))
        );
        const words = [];
        for (const { at, href: address } of shown) {
          if (!toTarget.test(address)) continue;
          words.push({ address, words: lineWords(await drawnReadings(pills.nth(at))) });
        }
        return words;
      },
      { intervals: [1000] }
    );
    const server = linkReading(trees[index], href);
    const bare = server.length === 0 && bareAddress(trees[index], href);
    records.push({ bare, drawn, name, server, text, tree: trees[index] });
    soft(trees[index], `${name}: the server's display tree`).toBeDefined();
    if (index < NAMED_SAMPLES.length) {
      soft(server, `${name}: the server's display tree holds the link over the words`).not.toEqual(
        []
      );
    }
    if (server.length > 0) {
      soft(
        drawn.map(({ words }) => words.text),
        `${name}: the pill against the server's link words`
      ).toEqual([lineWords(server).text]);
    } else {
      soft(
        drawn.length,
        bare
          ? `${name}: pills to ${target.key}, whose address the server's tree holds as bare words`
          : `${name}: pills to ${target.key}, which the server's tree holds neither as a link nor as bare words`
      ).toBe(bare ? 1 : 0);
    }
    await field.fill("");
  }
  await attach("each draft, its pills and the server's tree", records);
  await attach("the number of samples the draft's pills drew", records.length);
  await expectUnstorable(unstorable, samples, []);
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

/** A text that writes one party reference to each of eight sessions, each in another code
 *  context: plain text, a code span, a fenced code block, an indented code block, a code span
 *  whose backtick run holds a backtick, a backtick no run closes, a fence line inside a block of
 *  HTML, and the line after a hard break that opens with a closing tag with a space after its
 *  slash. `PARTY-n` is replaced by the nth session's address. */
const CODE_CONTEXTS = [
  "Plain text names PARTY-1 here.",
  "A span `PARTY-2` here.",
  "```text\nPARTY-3\n```",
  "    PARTY-4 indented",
  "A wider span `` a ` PARTY-5 `` here.",
  "A lone ` backtick before PARTY-6 here.",
  "<div>\n```\nPARTY-7\n```\n</div>",
  "x\\\n</ div> PARTY-8",
].join("\n\n");

/** The eight live sessions `CODE_CONTEXTS` names, one to a context. */
const CODE_CONTEXT_SESSIONS: readonly FakeSession[] = Array.from({ length: 8 }, (_, at) => ({
  capabilities: ["btw"],
  machine_id: "one-engine-host",
  session_id: `019a1c0e-6d4b-7e8f-9a10-0000000000c${at + 1}`,
  title: `Context ${at + 1}`,
}));

// Step (8), a reference's code context: a draft's parties are read from where the one parser says
// the text writes code (`draftParties`, `code-ranges.ts`), and the composer lists each party
// written outside code under its box ("Mention targets"). The server reads the same text's code
// contexts from its engine's syntax tree (`text.ReadSyntax`, `Located.InCode`), and a comment
// names only the parties written outside code (`readBodyParties`); its reference index keeps the
// references in code too, so it holds no code context to compare. The text holds a party in each
// of eight contexts; once the page has loaded its parser, the parties the box lists are the
// parties the server's comment of the same text names.
// SLOW(>=2s): eight sessions seeded, a comment written, the composer drawn with its parser loaded.
test("a draft's parties outside code are the parties the server's comment of the same text names", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await setLiveSessions([...CODE_CONTEXT_SESSIONS]);
  const text = CODE_CONTEXTS.replace(
    /PARTY-(\d)/g,
    (_, at: string) => `dispatch://agent/${CODE_CONTEXT_SESSIONS[Number(at) - 1]?.session_id}`
  );
  const issue = await createIssue({ project: "CORE", spec: "Context.", title: "Code contexts" });
  const comment = await createComment(issue.key, { body: text });
  const named = (comment.mentions ?? []).map(({ target }) => target).sort();

  await page.addInitScript(() => performance.setResourceTimingBufferSize(100_000));
  await page.setViewportSize(WIDE);
  await page.goto(`/issues/${issue.key}/conversation`);
  const composer = page.getByRole("form", { name: "Comment composer" });
  await composer.getByLabel("Comment").fill(text);
  // The list is read again once the parser has loaded, which says where the text writes code.
  await expect
    .poll(async () => (await parserRequests(page)).length, { message: "the parser requests" })
    .toBeGreaterThan(0);
  const listed = await settledValue(
    "the parties the box lists",
    async () =>
      (
        await composer
          .getByRole("list", { name: "Mention targets" })
          .locator("li")
          .allTextContents()
      ).sort(),
    { intervals: [1000] }
  );
  await attach("the text, the parties the box lists and the parties the server's comment names", {
    listed,
    named,
    text,
  });
  expect(named, "the parties the server's comment names").not.toEqual([]);
  expect(
    listed,
    "the parties the box lists against the parties the server's comment names"
  ).toEqual(named);
});

/** The session step (8)'s decisions are written as: an agent's decision tied to a statement waits
 *  for a person's review, so the Decisions tab draws it. */
const DECISION_WRITER = {
  actor: { id: "one-engine-decisions", kind: "session" },
  as: "agent",
} as const;

/** A `decision` block of id `id` that shapes `shaped`, headed `heading` and holding `words`. */
function decisionBlock(id: string, shaped: string, heading: string, words: string): string {
  return `:::decision{#${id} shaped="${shaped}"}\n### ${heading}\n\n${words}\n:::`;
}

/** What each renderer element under `scope` draws, once none of them waits for the worker's parse
 *  (`data-markdown-pending`). */
async function renderedIn(scope: Locator): Promise<Shape[][]> {
  await expect(scope.locator("[data-markdown-pending]")).toHaveCount(0);
  return drawnStructures(scope.locator(".dispatch-markdown"));
}

// Step (8), a decision card's stored reading: the Decisions tab draws an agent's decision from the
// tree the server read its text into, and where the answer carries none from the one engine's
// reading of its stored text (`storedReading`, `decisionName`, `blocksBelowHeading`). Each named
// sample is the words of a decision of its own. The tab drawn with no tree (`withoutTrees`) draws
// each card's heading, words and statement as the tab drawn from the server's trees of the same
// texts, which are recorded beside each drawing.
// SLOW(>=2s): twelve decisions written and indexed, the Decisions tab drawn twice.
test("a decision card's stored reading draws each sample as the server's reading of the same text", async ({
  browser,
}) => {
  test.setTimeout(5 * 60_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: ":::requirement{#r1}\nThe page draws every decision.\n:::\n",
    title: "Decided samples",
  });
  const shaped = specBlockRef(issue.key, "r1");
  const written: { id: string; refused?: string }[] = [];
  for (const [index, { text }] of NAMED_SAMPLES.entries()) {
    const id = `d-sample-${index + 1}`;
    const markdown = decisionBlock(id, shaped, `Decision ${index + 1}`, text);
    try {
      await editArtifact(
        issue.primary_artifact_id ?? "",
        { ops: [{ after: "end", markdown, op: "insert" }] },
        DECISION_WRITER
      );
      written.push({ id });
    } catch (error) {
      written.push({ id, refused: error instanceof Error ? error.message : String(error) });
    }
  }
  await attach("each decision write and what the server answered", written);
  const ids = written.filter(({ refused }) => refused === undefined).map(({ id }) => id);
  await expect
    .poll(
      async () => {
        const held = new Set(
          ((await getIssueDecisions(issue.key)).entries ?? []).map(
            (entry) => entry.document?.block_id
          )
        );
        return ids.filter((id) => !held.has(id));
      },
      { message: "the decisions the server's read does not hold yet", timeout: 20_000 }
    )
    .toEqual([]);
  const trees = (await getIssueDecisions(issue.key, { headers: TREES })).entries ?? [];

  const served = new Map<string, Shape[][]>();
  await withAlice(browser, async (page) => {
    await page.setViewportSize(WIDE);
    await page.goto(`/issues/${issue.key}/decisions`);
    for (const id of ids) {
      const card = page.locator(`li[data-decision="${id}"]`);
      await card.scrollIntoViewIfNeeded();
      await expect(card, `${id}: the card drawn from the server's tree`).toBeVisible();
      // The statement's words arrive in a read of their own, after the card is drawn.
      const drawn = await settledValue(
        `${id}: the card drawn from the server's tree`,
        () => renderedIn(card),
        { intervals: [1000] }
      );
      served.set(id, drawn);
    }
  });

  const soft = expect.configure({ soft: true });
  const records: {
    drawn: Shape[][];
    name: string;
    served: Shape[][];
    text: string;
    tree: unknown;
  }[] = [];
  await withAlice(browser, async (page) => {
    const answers = await withoutTrees(page);
    await page.setViewportSize(WIDE);
    await page.goto(`/issues/${issue.key}/decisions`);
    for (const [index, { name, text }] of NAMED_SAMPLES.entries()) {
      const { id = "", refused } = written[index] ?? {};
      soft(refused, `${name}: the decision is stored with no refusal`).toBeUndefined();
      if (refused !== undefined) continue;
      const fromTree = served.get(id) ?? [];
      soft(
        fromTree.length,
        `${name}: renderer elements of the card drawn from the server's tree`
      ).toBeGreaterThan(0);
      const card = page.locator(`li[data-decision="${id}"]`);
      await card.scrollIntoViewIfNeeded();
      await expect(card, `${name}: the card drawn from the stored text`).toBeVisible();
      let drawn: Shape[][] = [];
      await soft
        .poll(async () => (drawn = await renderedIn(card)), {
          message: `${name}: the card drawn from its stored text against the card drawn from the server's tree`,
        })
        .toEqual(fromTree);
      const entry = trees.find((one) => one.document?.block_id === id);
      records.push({ drawn, name, served: fromTree, text, tree: entry?.text_tree });
    }
    await expectNoTrees(answers);
  });
  await attach("each sample, its card from the stored text and from the server's tree", records);
});

// Step (8), an excerpt in the page: a document's Referenced by panel draws the head of each body
// that cites the document from the tree the server read that head into, and where the answer
// carries none with the page's own parse of the head (`ReferencedBy.tsx`, `Excerpt`). Each named
// sample opens a message that cites the document. The panel drawn with no tree (`withoutTrees`)
// draws each excerpt as the panel drawn from the server's trees of the same heads, which are
// recorded beside each drawing.
// SLOW(>=2s): twelve messages written and indexed, the document's page drawn twice.
test("an excerpt draws each sample as the server's reading of the same head", async ({
  browser,
}) => {
  test.setTimeout(5 * 60_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "Context.", title: "Cited samples" });
  await createIssueArtifact(issue.key, { content: "# Cited\n", name: "cited.md" });
  const cited = `dispatch://${issue.key}/artifact/cited-md`;
  const sent: { id?: string; refused?: string }[] = [];
  for (const { text } of NAMED_SAMPLES) {
    try {
      sent.push({
        id: (await createMessage(issue.key, { body: `${text}\n\nCites ${cited} here.` })).id,
      });
    } catch (error) {
      sent.push({ refused: error instanceof Error ? error.message : String(error) });
    }
  }
  await attach("each message and what the server answered", sent);
  const ids = sent.flatMap(({ id }) => (id === undefined ? [] : [id]));
  let edges: unknown[] = [];
  await expect
    .poll(
      async () => {
        const response = await fetch(
          new URL(`/api/v1/references?to=${encodeURIComponent(cited)}`, baseUrl),
          { headers: { ...(await userHeaders()), ...TREES } }
        );
        // Only the edges are read, each matched by the message id its JSON holds.
        const answer = (await response.json()) as { edges?: unknown[] | null };
        edges = answer.edges ?? [];
        return ids.filter((id) => !edges.some((edge) => JSON.stringify(edge).includes(id)));
      },
      {
        message: "the messages the server's index does not link to the document yet",
        timeout: 20_000,
      }
    )
    .toEqual([]);

  /** Each excerpt the panel draws, by the message whose row links it: the links of the excerpt's
   *  own row outside the excerpt, and those of its source's label, which names the message where
   *  the source holds one node (`groupBySource`). */
  const excerptsOf = async (page: Page): Promise<Record<string, Shape[]>> => {
    const panel = page.getByRole("region", { name: "Referenced by" });
    const excerpts = panel.locator(".dispatch-markdown");
    await expect(excerpts, "the excerpts the panel draws").toHaveCount(ids.length);
    const shapes = await renderedIn(panel);
    const links = await excerpts.evaluateAll((elements) =>
      elements.map((element) => {
        const row = element.closest("li");
        const source = row?.parentElement?.closest("li");
        return [
          ...(row?.querySelectorAll("a[href]") ?? []),
          ...(source?.querySelectorAll(":scope > div a[href]") ?? []),
        ]
          .filter((link) => link.closest(".dispatch-markdown") === null)
          .map((link) => link.getAttribute("href") ?? "");
      })
    );
    const drawn: Record<string, Shape[]> = {};
    for (const id of ids) {
      drawn[id] = shapes[links.findIndex((hrefs) => hrefs.some((href) => href.includes(id)))] ?? [];
    }
    return drawn;
  };
  let served: Record<string, Shape[]> = {};
  await withAlice(browser, async (page) => {
    await page.setViewportSize(WIDE);
    await page.goto(`/issues/${issue.key}/artifacts/cited-md`);
    served = await settledValue(
      "the excerpts drawn from the server's trees",
      () => excerptsOf(page),
      {
        intervals: [1000],
      }
    );
  });

  const soft = expect.configure({ soft: true });
  const records: { drawn: Shape[]; edge: unknown; name: string; served: Shape[]; text: string }[] =
    [];
  await withAlice(browser, async (page) => {
    const answers = await withoutTrees(page);
    await page.setViewportSize(WIDE);
    await page.goto(`/issues/${issue.key}/artifacts/cited-md`);
    for (const [index, { name, text }] of NAMED_SAMPLES.entries()) {
      const { id, refused } = sent[index] ?? {};
      soft(refused, `${name}: the message is stored with no refusal`).toBeUndefined();
      if (id === undefined) continue;
      const fromTree = served[id] ?? [];
      soft(fromTree, `${name}: the excerpt drawn from the server's tree`).not.toEqual([]);
      let drawn: Shape[] = [];
      await soft
        .poll(async () => (drawn = (await excerptsOf(page))[id] ?? []), {
          message: `${name}: the excerpt drawn from its head against the excerpt drawn from the server's tree`,
        })
        .toEqual(fromTree);
      const edge = edges.find((one) => JSON.stringify(one).includes(id));
      records.push({ drawn, edge, name, served: fromTree, text });
    }
    await expectNoTrees(answers);
  });
  await attach("each sample, its excerpt from the head and from the server's tree", records);
});
