/** The seeds, page readers and verdicts of the browser rows that hold a nested document to the
 *  room its column leaves (`e2e/deep-layout.e2e.ts`, `e2e/shallow-layout.e2e.ts`).
 *
 *  A list item, a quote and a decision block indent their content while the box that holds them
 *  leaves room for that indent and twenty zeros of the widest font of the text they hold, and
 *  indent no further past that point (`nesting-room.css` and `nesting-room.ts` in
 *  `@legion/proof-editor`, and the document rules of `web/src/styles.css`, which this file calls
 *  the nesting gates). The deep rows draw the seven deep documents (`DEEP_DOCUMENTS`) on each page
 *  that draws a document; the shallow rows draw every other corpus document as a stored version
 *  and hold each of its blocks to the box the base draws it in.
 *
 *  THE BASE. `DISPATCH_E2E_LAYOUT_BASE_WEB_DIST` names the web dist of the build the rows compare
 *  against: the `web/` directory that `packages/envoy/scripts/build-dispatch-build.sh --web-only`
 *  writes, with the `COMMIT` it writes beside it, which the rows record. The rows then open each
 *  page a second time, in a context whose document, scripts and stylesheets come from that dist and
 *  whose API is this run's server (`routeLegacyDist`), read the base's boxes there, and hold that
 *  page to holding none of the nesting gates. Without the variable the base is this build's own
 *  page with the nesting gates taken out of its stylesheets (`nestingGates`): the page this build
 *  draws without them. Either base reads each level's indent for the deep rows and every block's
 *  box for the shallow rows, so a gate that opens where the text has its room fails both.
 *
 *  Every reading crosses into this process as JSON text and is parsed here, and no argument carries
 *  a tree: a document a hundred levels deep nests deeper than Chromium's protocol carries an object
 *  in an argument.
 */
import { execFile } from "node:child_process";
import { writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type { JSHandle } from "@playwright/test";
import type {} from "../web/src/features/doc/editor";

import {
  createIssue,
  createPriority,
  createProject,
  dashboardOrigin,
  getArtifactText,
  getArtifactVersion,
  listPriorities,
} from "./api";
import { documentEditor } from "./editor";
import { nextFrames } from "./frames";
import { functionInPage } from "./function-in-page";
import { pinFontFaces } from "./layout-check";
import type { LayoutReading } from "./layout-measure";
import { routeLegacyDist } from "./legacy-web-dist";
import { type Bounded, settledValue, settlesWithin } from "./settled";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type TestInfo,
  test,
} from "./test";
import { type Dist, distCommit, readDist } from "./two-builds-pair";
import { asUser } from "./users";

/** The window the deep rows draw at, and the two the shallow rows draw at. */
export const WINDOW = { height: 720, width: 1280 } as const;
export const PHONE = { height: 844, width: 390 } as const;
export type Viewport = { readonly height: number; readonly width: number };

/** The deep documents: the five deepest of the corpus, and two of them with a first-level and
 *  then a second-level heading before the text of their deepest level, so every level above the
 *  headings must leave room in the headings' fonts. Each is given with the depth of its deepest
 *  level: a list and its item count as one level, and so do a quote and a typed block. */
export const DEEP_DOCUMENTS = [
  { deepest: 33, name: "list-nested-33-deep" },
  { deepest: 49, name: "list-nested-49-deep-with-blank-lines" },
  { deepest: 50, name: "list-items-chained-50-deep" },
  { deepest: 100, name: "quotes-nested-100-deep" },
  { deepest: 32, name: "typed-blocks-nested-32-deep" },
  { deepest: 33, name: "list-nested-33-deep-with-headings" },
  { deepest: 100, name: "quotes-nested-100-deep-with-headings" },
] as const;

/** The corpus document of one paragraph, whose page the deep rows read the chrome of. */
export const ONE_PARAGRAPH = "emphasis";

/** The pages that draw a document: an issue's spec, which takes typing; a stored version of it;
 *  and a priority's description. */
export type View = "editable" | "version" | "description";
export const VIEWS: readonly View[] = ["editable", "version", "description"];

/** How far two boxes may part and still be the same box. */
const TOLERANCE_PX = 1;

/** Where an indent and twenty zeros fit their holder within this, the deep rows take either
 *  indent: the gate reads the editor's own drawing of twenty zeros, or `20ch`, and the row reads
 *  twenty zeros drawn in a probe, which a layout unit's rounding can part by less than this. */
const BOUNDARY_PX = 0.5;

/** The nesting gates a page of this build holds: the library's item and quote gates and the
 *  document's item and decision-block gates. */
export const NESTING_GATE_RULES = 4;

const PROJECT = "CORE";
const TREES = { headers: { "Dispatch-Trees": "1" } } as const;

/** What the rows compare against: another build's web dist, or this build's own page with the
 *  nesting gates taken out. */
export type BaseSource =
  | { readonly kind: "build"; readonly commit: string; readonly dist: Dist }
  | { readonly kind: "gates-removed" };

const LAYOUT_BASE_ENV = "DISPATCH_E2E_LAYOUT_BASE_WEB_DIST";

let cachedBase: BaseSource | undefined;

/** The base the environment names, read once a process: another build's dist is read whole. A
 *  dist with no `COMMIT` beside it is refused: a base nobody can name proves nothing about the
 *  commit it stands for. */
export function baseSource(): BaseSource {
  cachedBase ??= readBaseSource();
  return cachedBase;
}

function readBaseSource(): BaseSource {
  const dir = process.env[LAYOUT_BASE_ENV];
  if (dir === undefined || dir === "") return { kind: "gates-removed" };
  const commit = distCommit(dir);
  if (commit === undefined) {
    throw new Error(
      `${LAYOUT_BASE_ENV}=${dir} is no web/ directory with a COMMIT beside it: build it with ` +
        "packages/envoy/scripts/build-dispatch-build.sh --commit <base> --web-only --out <dir>"
    );
  }
  return { commit, dist: readDist(dir), kind: "build" };
}

/** How a record names a base. */
export function baseName(base: BaseSource): string {
  return base.kind === "build" ? `build ${base.commit}` : "this build without its nesting gates";
}

// ------------------------------------------------------------------------------------------------
// Steps under a deadline the row holds.

/** One step a row ran: its name, how long it took, and why it failed where it did. */
export interface StepRecord {
  readonly step: string;
  readonly ms: number;
  readonly error?: string;
}

type Outcome<Value> =
  | { readonly ok: true; readonly value: Value }
  | { readonly ok: false; readonly error: string };

function outcomeOf<Value>(bounded: Bounded<Value>, ms: number): Outcome<Value> {
  switch (bounded.state) {
    case "finished":
      return { ok: true, value: bounded.value };
    case "failed":
      return {
        error: bounded.error instanceof Error ? bounded.error.message : String(bounded.error),
        ok: false,
      };
    case "timed-out":
      return { error: `no answer within ${ms} ms`, ok: false };
  }
}

/** Runs `body` as the test step `name` and ends it at `ms`, whatever the page does: a renderer that
 *  stops answering, or an evaluate that never returns, fails that step alone, and the row goes on
 *  to its next step, which has a deadline of its own. The step's outcome is recorded in `steps`. */
export async function deadlineStep<Value>(
  steps: StepRecord[],
  name: string,
  ms: number,
  body: () => Promise<Value>
): Promise<Outcome<Value>> {
  return test.step(name, async () => {
    const started = performance.now();
    // The row's own deadline: it ends a step whose page stopped answering, which no wait of
    // Playwright's inside the step is sure to reach, so the row records it and goes on.
    const outcome = outcomeOf(await settlesWithin(body(), ms), ms);
    const took = Math.round(performance.now() - started);
    steps.push(
      outcome.ok ? { ms: took, step: name } : { error: outcome.error, ms: took, step: name }
    );
    return outcome;
  });
}

// ------------------------------------------------------------------------------------------------
// Records.

function fileName(name: string): string {
  return name.replace(/[^a-z0-9.-]+/gi, "-").toLowerCase();
}

/** Writes `value` as JSON under the row's output directory and attaches it by path, so a passing
 *  row keeps it as a failing one does. */
export async function attachRecord(
  testInfo: TestInfo,
  name: string,
  value: unknown
): Promise<void> {
  const path = testInfo.outputPath(`${fileName(name)}.json`);
  writeFileSync(path, `${JSON.stringify(value, null, 2)}\n`);
  await testInfo.attach(name, { contentType: "application/json", path });
}

/** A screenshot of what the window shows, under the row's output directory and attached. */
export async function attachScreenshot(
  page: Page,
  testInfo: TestInfo,
  name: string
): Promise<void> {
  const path = testInfo.outputPath(`${fileName(name)}.png`);
  await page.screenshot({ path });
  await testInfo.attach(name, { contentType: "image/png", path });
}

// ------------------------------------------------------------------------------------------------
// Seeds and pages.

export async function seedProject(): Promise<void> {
  await createProject({ key: PROJECT, name: "Core" });
}

/** A document stored for one page: the page's path, and the tree the server stores for what that
 *  page draws. */
export interface SeededView {
  readonly view: View;
  readonly path: string;
  readonly stored: () => Promise<DocumentJSON | undefined>;
}

function treeOf(value: unknown): DocumentJSON | undefined {
  return typeof value === "object" && value !== null && "type" in value
    ? (value as DocumentJSON)
    : undefined;
}

/** Stores `markdown` through the API for `view`: as a new issue's spec, whose live text the
 *  editable page draws and whose version 1 the version page draws, or as a new priority's
 *  description. */
export async function seedView(view: View, markdown: string, title: string): Promise<SeededView> {
  if (view === "description") {
    const priority = await createPriority({ description: markdown, owner: "alice", title });
    return {
      path: `/priorities/${priority.id}`,
      stored: async () => {
        const { priorities } = await listPriorities({}, TREES);
        return treeOf(priorities?.find((one) => one.id === priority.id)?.description_tree);
      },
      view,
    };
  }
  // Forced past the server's near-copy refusal: the rows store similar documents under similar
  // titles on purpose, such as a corpus document and the one-paragraph one titled after it.
  const issue = await createIssue({ force: true, project: PROJECT, spec: markdown, title });
  const id = issue.primary_artifact_id;
  if (view === "editable") {
    return {
      path: `/issues/${issue.key}/spec`,
      stored: async () => treeOf((await getArtifactText(id, TREES))?.markdown_tree),
      view,
    };
  }
  return {
    path: `/issues/${issue.key}/artifacts/spec?v=1`,
    stored: async () => treeOf((await getArtifactVersion(id, 1, TREES))?.markdown_tree),
    view,
  };
}

/** A signed-in page the rows read, of this build or of the base's dist. */
export interface LayoutPage {
  readonly context: BrowserContext;
  readonly page: Page;
}

/** Opens a page of alice's at `viewport`, whose document, scripts and stylesheets come from `base`
 *  where one is given and from this run's server otherwise. */
export async function openLayoutPage(
  browser: Browser,
  viewport: Viewport,
  base?: Dist
): Promise<LayoutPage> {
  const context = await asUser(browser, "alice", { viewport });
  const page = await context.newPage();
  // The rows reach each editor's handle through this map, which a page fills only where a check
  // made it before the page loaded (`web/src/features/doc/editor.ts`).
  await page.addInitScript(() => {
    window.__dispatchEditorHandles = new WeakMap();
  });
  if (base !== undefined) await routeLegacyDist(page, base, dashboardOrigin);
  return { context, page };
}

/** Opens `path` and draws its text in the pinned faces (`pinFontFaces`), so a width read off it is
 *  the same width on every machine and in both builds. */
export async function visit(page: Page, path: string): Promise<void> {
  await page.goto(path);
  await pinFontFaces(page);
}

/** The editor `view` draws its document in. */
export function editorOf(page: Page, view: View): Locator {
  if (view === "description") {
    return page.getByRole("textbox", { exact: true, name: "Description" });
  }
  if (view === "version") {
    return page.getByTestId("version-view").getByRole("textbox", { name: "Document editor" });
  }
  return documentEditor(page);
}

/** The editor `view` draws its document in shows, the check's handle on it is set (which
 *  `createEditor` does once the editor is built), and on the editable page the document is marked
 *  drawn. A row then waits for what the editor draws to hold still (`awaitDrawn`,
 *  `settledBlocks`). */
export async function awaitEditor(page: Page, view: View, timeout: number): Promise<void> {
  const editor = editorOf(page, view);
  await expect(editor).toBeVisible({ timeout });
  if (view === "editable") {
    await expect(page.getByRole("article", { exact: true, name: "Document" })).toHaveAttribute(
      "data-document-drawn",
      "true",
      { timeout }
    );
  }
  await expect
    .poll(() => editor.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) === true), {
      message: "the editor has no test handle",
      timeout,
    })
    .toBe(true);
}

/** The editor shows (`awaitEditor`), and the text of what it draws, read twice a quarter of a
 *  second apart, agrees. */
export async function awaitDrawn(page: Page, view: View, timeout: number): Promise<void> {
  await awaitEditor(page, view, timeout);
  await settledValue(
    "what the editor draws",
    () => {
      const editor = editorOf(page, view);
      return readDOMSnapshot(editor, (exposure) =>
        editor.evaluate(readDOMShape, { argument: "drawn" as const, exposure })
      );
    },
    { intervals: [250], timeout }
  );
}

// ------------------------------------------------------------------------------------------------
// The document a page draws, against the one the server stores.

/** One text block of a document: the kinds of the blocks above it, outermost first, its own kind
 *  last, its text, and its level. */
interface TextBlock {
  readonly path: string;
  readonly text: string;
  readonly level: number;
}

/** A document as the deep rows hold it: its text blocks in order, its deepest level, and its
 *  structure. The structure opens and closes each list, item, quote and typed block around the
 *  kinds of the text blocks it holds, in document order, so two sibling items each holding a
 *  paragraph part from one item holding both, whose text blocks have the same kinds, text and
 *  level. A heading's kind carries its level, in a text block's path and in the structure. */
export interface DocumentShape {
  readonly blocks: readonly TextBlock[];
  readonly deepest: number;
  readonly structure: readonly string[];
}

const TEXT_BLOCKS: Readonly<Record<string, true>> = {
  code_block: true,
  heading: true,
  paragraph: true,
};
const LISTS: Readonly<Record<string, true>> = { bullet_list: true, ordered_list: true };

function nodeText(node: DocumentJSON): string {
  return node.type === "text" ? (node.text ?? "") : (node.content ?? []).map(nodeText).join("");
}

/** A node's kind, a heading's with its level. The server's tree leaves out a level of 1, the
 *  schema's default, which the editor's own tree writes. */
function kindOf(node: DocumentJSON): string {
  return node.type === "heading" ? `heading ${String(node.attrs?.level ?? 1)}` : node.type;
}

function shapeOfBlocks(blocks: readonly TextBlock[], structure: readonly string[]): DocumentShape {
  let deepest = 0;
  for (const block of blocks) deepest = Math.max(deepest, block.level);
  return { blocks, deepest, structure };
}

/** The shape of a tree as ProseMirror writes it as JSON. A list and its item are one level, a
 *  quote and a typed block are one each, and a block of any other kind that holds blocks is read
 *  as a typed block: the deep documents hold lists, quotes, callouts, headings and paragraphs
 *  alone. */
export function shapeOf(tree: DocumentJSON): DocumentShape {
  const blocks: TextBlock[] = [];
  const structure: string[] = [];
  const walk = (node: DocumentJSON, path: readonly string[], level: number): void => {
    for (const child of node.content ?? []) {
      if (TEXT_BLOCKS[child.type] === true) {
        const kind = kindOf(child);
        structure.push(kind);
        blocks.push({ level, path: [...path, kind].join(">"), text: nodeText(child) });
      } else if (child.type !== "text") {
        structure.push(`open ${child.type}`);
        walk(child, [...path, child.type], level + (LISTS[child.type] === true ? 0 : 1));
        structure.push(`close ${child.type}`);
      }
    }
  };
  walk(tree, [], 0);
  return shapeOfBlocks(blocks, structure);
}

interface DOMExposureState {
  readonly box: boolean;
  readonly contents: boolean;
  readonly visible: boolean;
}

interface DOMExposedContent {
  readonly drawn: boolean;
  readonly rects: readonly DOMRect[];
  readonly text: string;
}

interface DOMExposure {
  readonly content: (element: Element) => DOMExposedContent;
  readonly state: (element: Element) => DOMExposureState;
}

interface DOMSnapshotArgument<Argument> {
  readonly argument: Argument;
  readonly exposure: () => DOMExposure;
}

function browserExposure(): DOMExposure {
  const states = new WeakMap<Element, DOMExposureState>();
  const contents = new WeakMap<Element, DOMExposedContent>();
  const options = { contentVisibilityAuto: false };
  const state = (element: Element): DOMExposureState => {
    const known = states.get(element);
    if (known !== undefined) return known;
    const style = getComputedStyle(element);
    // Hidden or transparent boxes can still take space from a text line.
    const box = element.checkVisibility(options);
    let container: Element | null = element;
    while (container !== null && getComputedStyle(container).display === "contents") {
      container = container.parentElement;
    }
    const value = {
      box,
      contents:
        container !== null &&
        (container === element ? box : container.checkVisibility(options)) &&
        getComputedStyle(container).contentVisibility !== "hidden",
      visible: style.visibility === "visible",
    };
    states.set(element, value);
    return value;
  };
  const content = (element: Element): DOMExposedContent => {
    const known = contents.get(element);
    if (known !== undefined) return known;
    const exposed = state(element);
    let drawn = exposed.contents && exposed.visible && exposed.box;
    let text = "";
    const rects: DOMRect[] = [];
    if (exposed.contents) {
      for (const child of element.childNodes) {
        if (child.nodeType === Node.TEXT_NODE && exposed.visible) {
          const range = document.createRange();
          range.selectNode(child);
          const boxes = [...range.getClientRects()];
          if (boxes.length > 0) {
            drawn = true;
            text += child.textContent ?? "";
            rects.push(...boxes);
          }
        } else if (child instanceof Element) {
          // ProseMirror's chrome markers cannot change during this synchronous snapshot.
          const nonEditable = child.getAttribute("contenteditable") === "false";
          if (nonEditable || child.classList.value.includes("collab-cursor")) continue;
          const nested = content(child);
          drawn ||= nested.drawn;
          text += nested.text;
          rects.push(...nested.rects);
        }
      }
    }
    const value = { drawn, rects, text };
    contents.set(element, value);
    return value;
  };
  return { content, state };
}

async function readDOMSnapshot(
  editor: Locator,
  read: (exposure: JSHandle<() => DOMExposure>) => Promise<string>
): Promise<string> {
  const exposure = await functionInPage(editor.page(), browserExposure);
  try {
    return await read(exposure);
  } finally {
    await exposure.dispose();
  }
}

/** The shape the editor draws, read off its DOM, in the terms `shapeOf` reads a tree in: an `ul`
 *  or an `ol` is a list, an `li` its item, a `blockquote` a quote, a `section` that names a block
 *  type that typed block, and a `p`, a heading of its level or a `pre` a text block, whose text is
 *  its text but for what the editor draws that is not the document's (`contenteditable="false"`,
 *  a collaborator's caret). In drawn mode only visible text and boxes count. Boxless wrappers
 *  can still draw text, and visibility can be restored below a hidden ancestor, so neither
 *  discards a subtree. Other wrappers open no level and part no siblings. Runs in the page. */
function readDOMShape(
  root: Element,
  { argument: mode, exposure: makeExposure }: DOMSnapshotArgument<"drawn" | "structural">
): string {
  const exposure = makeExposure();
  const kinds: Record<string, string> = {
    BLOCKQUOTE: "blockquote",
    LI: "list_item",
    OL: "ordered_list",
    UL: "bullet_list",
  };
  const texts: Record<string, string> = {
    H1: "heading 1",
    H2: "heading 2",
    H3: "heading 3",
    H4: "heading 4",
    H5: "heading 5",
    H6: "heading 6",
    P: "paragraph",
    PRE: "code_block",
  };
  const chrome = (element: Element): boolean => {
    // ProseMirror's chrome markers stay fixed throughout this synchronous DOM snapshot.
    const nonEditable = element.getAttribute("contenteditable") === "false";
    return nonEditable || element.classList.value.includes("collab-cursor");
  };
  const textOf = (element: Element): { drawn: boolean; text: string } => {
    if (mode === "drawn") return exposure.content(element);
    let text = "";
    for (const child of element.childNodes) {
      if (child.nodeType === Node.TEXT_NODE) text += child.textContent ?? "";
      else if (child instanceof Element && !chrome(child)) text += textOf(child).text;
    }
    return { drawn: true, text };
  };
  const blocks: { level: number; path: string; text: string }[] = [];
  const structure: string[] = [];
  const walk = (element: Element, path: readonly string[], level: number): boolean => {
    const exposed = mode === "drawn" ? exposure.state(element) : undefined;
    if (exposed !== undefined && !exposed.contents) return false;
    let drawn = mode === "structural" || (exposed?.visible === true && exposed.box);
    for (const child of element.children) {
      if (chrome(child)) continue;
      const text = texts[child.tagName];
      if (text !== undefined) {
        const contents = textOf(child);
        if (!contents.drawn) continue;
        structure.push(text);
        blocks.push({ level, path: [...path, text].join(">"), text: contents.text });
        drawn = true;
        continue;
      }
      // The node type marker stays fixed throughout this synchronous DOM snapshot.
      const kind = kinds[child.tagName] ?? child.getAttribute("data-proof-block-type");
      if (kind === undefined || kind === null) {
        drawn = walk(child, path, level) || drawn;
      } else {
        const list = kind === "bullet_list" || kind === "ordered_list";
        const opening = structure.length;
        structure.push(`open ${kind}`);
        if (walk(child, [...path, kind], level + (list ? 0 : 1))) {
          structure.push(`close ${kind}`);
          drawn = true;
        } else {
          structure.length = opening;
        }
      }
    }
    return drawn;
  };
  walk(root, [], 0);
  return JSON.stringify({ blocks, structure });
}

async function shapeFromDOM(editor: Locator, mode: "drawn" | "structural"): Promise<DocumentShape> {
  const text = await readDOMSnapshot(editor, (exposure) =>
    editor.evaluate(readDOMShape, { argument: mode, exposure })
  );
  const { blocks, structure } = JSON.parse(text) as {
    blocks: TextBlock[];
    structure: string[];
  };
  return shapeOfBlocks(blocks, structure);
}

/** Only drawn blocks count here: a hidden required block must part the page from its stored tree. */
export function drawnShape(editor: Locator): Promise<DocumentShape> {
  return shapeFromDOM(editor, "drawn");
}

/** A closed ask renders its options in card rows, not in the authored list. Its full source DOM
 *  must still agree with the stored tree independently of the editor's own model. */
export function structuralDOMShape(editor: Locator): Promise<DocumentShape> {
  return shapeFromDOM(editor, "structural");
}

/** The editor's own document, as ProseMirror writes it as JSON, read as text through the check's
 *  handle and parsed here. */
export async function editorTree(editor: Locator): Promise<DocumentJSON> {
  const text = await editor.evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the editor has no test handle");
    return JSON.stringify(handle.view.state.doc.toJSON());
  });
  return JSON.parse(text) as DocumentJSON;
}

/** The editor's own document, as ProseMirror writes it as JSON, and its `getMarkdown()`, read as
 *  text through the check's handle and parsed here. */
export async function editorState(
  editor: Locator
): Promise<{ readonly markdown: string; readonly tree: DocumentJSON }> {
  const text = await editor.evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the editor has no test handle");
    return JSON.stringify({ markdown: handle.getMarkdown(), tree: handle.view.state.doc.toJSON() });
  });
  return JSON.parse(text) as { markdown: string; tree: DocumentJSON };
}

const execFileAsync = promisify(execFile);

/** engine-reading.ts, which runs the headless engine under bun. */
const ENGINE_SCRIPT = fileURLToPath(new URL("./engine-reading.ts", import.meta.url));

/** The headless engine's parse of `markdown`, from engine-reading.ts, as `ProseMirrorNode.toJSON()`
 *  writes it. This process waits for the engine without blocking, so the deadline of the step
 *  that reads it can still end that step, and the engine is killed after `timeout` ms. */
export async function engineDocumentWithin(
  markdown: string,
  timeout: number
): Promise<DocumentJSON> {
  const run = execFileAsync("bun", [ENGINE_SCRIPT, "document"], {
    encoding: "utf8",
    killSignal: "SIGKILL",
    timeout,
  });
  // EPIPE on an engine that has already exited is an exit `run` reports, not an unhandled error
  // that would take the Playwright worker with it.
  run.child.stdin?.on("error", () => {});
  run.child.stdin?.end(markdown);
  const { stdout } = await run;
  return JSON.parse(stdout) as DocumentJSON;
}

function cut(text: string): string {
  return text.length > 160 ? `${text.slice(0, 77)}…${text.slice(-80)}` : text;
}

/** How `actual`, a shape `what` names, parts from `expected`: its count of text blocks, its deepest
 *  level, the first item of its structure that differs and the first text block whose kinds or
 *  text differ. Empty where they agree. */
export function shapeDifferences(
  what: string,
  expected: DocumentShape,
  actual: DocumentShape | undefined
): string[] {
  if (actual === undefined) return [`${what}: no document`];
  const differences: string[] = [];
  if (actual.blocks.length !== expected.blocks.length) {
    differences.push(
      `${what}: ${actual.blocks.length} text blocks where the corpus file holds ` +
        `${expected.blocks.length}`
    );
  }
  if (actual.deepest !== expected.deepest) {
    differences.push(
      `${what}: its deepest level is ${actual.deepest} where the corpus file's is ` +
        `${expected.deepest}`
    );
  }
  const items = Math.max(actual.structure.length, expected.structure.length);
  for (let index = 0; index < items; index += 1) {
    if (actual.structure[index] !== expected.structure[index]) {
      differences.push(
        `${what}: its structure differs from the corpus file's at item ${index}: ` +
          `${JSON.stringify(actual.structure.slice(Math.max(0, index - 2), index + 3))} ` +
          "where the corpus file holds " +
          JSON.stringify(expected.structure.slice(Math.max(0, index - 2), index + 3))
      );
      break;
    }
  }
  const count = Math.max(actual.blocks.length, expected.blocks.length);
  for (let index = 0; index < count; index += 1) {
    const mine = actual.blocks[index];
    const theirs = expected.blocks[index];
    if (mine?.path !== theirs?.path || mine?.text !== theirs?.text) {
      differences.push(
        `${what}: text block ${index} is ${cut(JSON.stringify(mine ?? null))} where the corpus ` +
          `file holds ${cut(JSON.stringify(theirs ?? null))}`
      );
      break;
    }
  }
  return differences;
}

/** `shape` with `typed` after the text of the last block at its deepest level: what typing at the
 *  end of that block leaves, with every other block and the structure as they were. */
export function typedAtDeepest(shape: DocumentShape, typed: string): DocumentShape {
  let last = -1;
  shape.blocks.forEach((block, index) => {
    if (block.level === shape.deepest) last = index;
  });
  return shapeOfBlocks(
    shape.blocks.map((block, index) =>
      index === last ? { ...block, text: `${block.text}${typed}` } : block
    ),
    shape.structure
  );
}

// ------------------------------------------------------------------------------------------------
// Geometry.

/** One list, quote or typed-block level: the inline start of its content box from the content box
 *  of the level that holds it, that holder's content width, its own content width, and the widest
 *  twenty zeros among the fonts of the text blocks it holds, its nested levels' included, or in
 *  its own font where it holds none. A list's level is its item's `li`, a typed block's its
 *  content hole; the editor's root holds the top level. */
interface LevelBox {
  readonly kind: "list" | "quote" | "typed";
  readonly depth: number;
  readonly offset: number;
  readonly holderWidth: number;
  readonly width: number;
  readonly twenty: number;
}

/** One text block the page draws, which a range over its contents finds a client rectangle for:
 *  its level, how it is laid out, the room its text has, the width of twenty zeros in its font,
 *  and the start of its text. A block laid out as a block has its content box's width. One drawn
 *  inline (`inline`, `contents`), such as a task's paragraph beside its checkbox,
 *  has the width its text can wrap into on its first line: from where its text starts to the
 *  nearest end of that line, the content edge of the block that lays out its lines or a drawn box
 *  beside it on that line, whichever is nearer. */
export interface TextBox {
  readonly depth: number;
  readonly layout: "block" | "inline";
  readonly width: number;
  readonly twenty: number;
  readonly text: string;
}

export interface Geometry {
  readonly rootWidth: number;
  readonly levels: readonly LevelBox[];
  readonly texts: readonly TextBox[];
}

/** What the in-page readers take for a level (a list's item, a quote, a typed block's content
 *  hole) and for a text block. `readGeometry` and `deepestEnd` read them, so the depth step 5
 *  clicks at is the depth steps 3 and 4 read. */
const SELECTORS = {
  levels: "li, blockquote, [data-proof-block-content]",
  texts: "p, h1, h2, h3, h4, h5, h6, pre",
} as const;

/** Reads the levels and the text blocks of the document drawn under `root`, in document order.
 *  Twenty zeros are drawn in a probe on the body in each font a box uses, never inside the
 *  editor, whose DOM the editor owns. A text block the page draws nothing of, such as an ask's
 *  options its card folds, is no text box, but each level's twenty zeros still take its font. The
 *  boxes that can end an inline text block's line include page chrome, but exclude the block
 *  itself, its descendants and its ancestors.
 *  Runs in the page. */
function readGeometry(
  root: Element,
  { argument: selectors, exposure: makeExposure }: DOMSnapshotArgument<typeof SELECTORS>
): string {
  const exposure = makeExposure();
  const chrome = (element: Element): boolean => {
    for (let at: Element | null = element; at !== null && at !== root; at = at.parentElement) {
      // Chrome markers cannot change during this synchronous geometry read.
      if (at.getAttribute("contenteditable") === "false") return true;
    }
    return false;
  };
  const content = (element: Element): { left: number; width: number } => {
    const box = element.getBoundingClientRect();
    const style = getComputedStyle(element);
    const start = Number.parseFloat(style.borderLeftWidth) + Number.parseFloat(style.paddingLeft);
    const end = Number.parseFloat(style.borderRightWidth) + Number.parseFloat(style.paddingRight);
    return { left: box.left + start, width: Math.max(0, box.width - start - end) };
  };
  const widths = new Map<string, number>();
  const fontProperties = [
    "font-family",
    "font-feature-settings",
    "font-kerning",
    "font-optical-sizing",
    "font-size",
    "font-stretch",
    "font-style",
    "font-variant",
    "font-variation-settings",
    "font-weight",
    "letter-spacing",
    "text-rendering",
  ];
  const twentyOf = (element: Element): number => {
    const style = getComputedStyle(element);
    const font = fontProperties.map((property) => style.getPropertyValue(property));
    const key = font.join("|");
    const known = widths.get(key);
    if (known !== undefined) return known;
    const probe = document.createElement("span");
    probe.textContent = "0".repeat(20);
    fontProperties.forEach((property, index) => {
      probe.style.setProperty(property, font[index] ?? "");
    });
    probe.style.setProperty("position", "fixed");
    probe.style.setProperty("left", "0");
    probe.style.setProperty("top", "0");
    probe.style.setProperty("visibility", "hidden");
    probe.style.setProperty("white-space", "pre");
    document.body.append(probe);
    const width = probe.getBoundingClientRect().width;
    probe.remove();
    widths.set(key, width);
    return width;
  };
  const levels = [...root.querySelectorAll(selectors.levels)].filter((element) => !chrome(element));
  const isLevel = new Set<Element>(levels);
  const holderOf = (element: Element): Element => {
    for (let at = element.parentElement; at !== null && at !== root; at = at.parentElement) {
      if (isLevel.has(at)) return at;
    }
    return root;
  };
  const depthOf = (element: Element): number => {
    let depth = 0;
    for (let at = element.parentElement; at !== null && at !== root; at = at.parentElement) {
      if (isLevel.has(at)) depth += 1;
    }
    return depth;
  };
  const rootBox = content(root);
  const blocks = [...root.querySelectorAll(selectors.texts)].filter((element) => !chrome(element));
  // The room a level must leave is for every text block it holds, at any depth, an empty one too:
  // the reader types into it next.
  const widest = new Map<Element, number>();
  for (const block of blocks) {
    const twenty = twentyOf(block);
    for (let at = block.parentElement; at !== null && at !== root; at = at.parentElement) {
      if (isLevel.has(at)) widest.set(at, Math.max(widest.get(at) ?? 0, twenty));
    }
  }
  const levelBoxes = levels.map((element) => {
    const own = content(element);
    const holder = content(holderOf(element));
    const kind =
      element.tagName === "LI" ? "list" : element.tagName === "BLOCKQUOTE" ? "quote" : "typed";
    return {
      depth: depthOf(element) + 1,
      holderWidth: holder.width,
      kind,
      offset: own.left - holder.left,
      twenty: widest.get(element) ?? twentyOf(element),
      width: own.width,
    };
  });
  let drawn: { readonly element: Element; readonly rects: readonly DOMRect[] }[] | undefined;
  const lineRoom = (element: Element, line: DOMRect): number => {
    let holder = element.parentElement ?? root;
    while (holder !== root) {
      const display = getComputedStyle(holder).display;
      if (display !== "inline" && display !== "contents") break;
      holder = holder.parentElement ?? root;
    }
    const edge = content(holder);
    const rtl = getComputedStyle(element).direction === "rtl";
    const start = rtl ? line.right : line.left;
    let end = rtl ? edge.left : edge.left + edge.width;
    drawn ??= [...document.querySelectorAll("*")]
      .filter((other) => exposure.state(other).box)
      .map((other) => ({ element: other, rects: [...other.getClientRects()] }));
    for (const other of drawn) {
      if (element.contains(other.element) || other.element.contains(element)) continue;
      for (const rect of other.rects) {
        const beside =
          rect.width > 0 &&
          rect.height > 0 &&
          rect.top < line.bottom &&
          rect.bottom > line.top &&
          (rtl ? rect.right < start : rect.left > start);
        if (beside) end = rtl ? Math.max(end, rect.right) : Math.min(end, rect.left);
      }
    }
    return Math.max(0, rtl ? start - end : end - start);
  };
  const textBoxes = blocks.flatMap((element) => {
    const drawn = exposure.content(element);
    const [firstRect] = drawn.rects;
    if (firstRect === undefined) return [];
    const display = getComputedStyle(element).display;
    const drawnInline = display === "contents" || display === "inline";
    return [
      {
        depth: depthOf(element),
        layout: drawnInline ? "inline" : "block",
        text: drawn.text.slice(0, 40),
        twenty: twentyOf(element),
        width: drawnInline ? lineRoom(element, firstRect) : content(element).width,
      },
    ];
  });
  return JSON.stringify({ levels: levelBoxes, rootWidth: rootBox.width, texts: textBoxes });
}

/** The levels and text blocks of the drawn document. The row calls it once `awaitDrawn` has read
 *  the drawing still and the frames after any change of the page's styles have run. */
export async function readLevels(editor: Locator): Promise<Geometry> {
  const text = await readDOMSnapshot(editor, (exposure) =>
    editor.evaluate(readGeometry, { argument: SELECTORS, exposure })
  );
  return JSON.parse(text) as Geometry;
}

/** The text blocks of `geometry` whose room is narrower than twenty zeros of their font. A layout
 *  unit's rounding is no breach, so room short by less than a hundredth of a pixel holds. */
export function narrowTexts(geometry: Geometry): TextBox[] {
  return geometry.texts.filter((text) => text.width < text.twenty - 0.01);
}

/** The verdict on each level of the head's drawing against the base's: where the base's indent
 *  and twenty zeros of the widest font of the text the level holds at the head fit the holder's
 *  content width at the head, the head keeps the base's indent; where they do not, the head's
 *  content starts where its holder's starts. */
interface LevelVerdict {
  readonly index: number;
  readonly kind: LevelBox["kind"];
  readonly depth: number;
  readonly fits: boolean | "boundary";
  readonly baseOffset: number;
  readonly headOffset: number;
  readonly holderWidth: number;
  readonly twenty: number;
  readonly holds: boolean;
}

export function levelVerdicts(
  head: Geometry,
  base: Geometry
): { readonly verdicts: LevelVerdict[]; readonly problems: string[] } {
  const problems: string[] = [];
  if (head.levels.length !== base.levels.length) {
    problems.push(
      `the head draws ${head.levels.length} levels where the base draws ${base.levels.length}`
    );
  }
  const verdicts: LevelVerdict[] = [];
  head.levels.forEach((level, index) => {
    const theirs = base.levels[index];
    if (theirs === undefined) return;
    if (theirs.kind !== level.kind || theirs.depth !== level.depth) {
      problems.push(
        `level ${index} is a ${level.kind} at depth ${level.depth} where the base draws a ` +
          `${theirs.kind} at depth ${theirs.depth}`
      );
      return;
    }
    const room = level.holderWidth - (theirs.offset + level.twenty);
    const fits = Math.abs(room) <= BOUNDARY_PX ? "boundary" : room > 0;
    const keeps = Math.abs(level.offset - theirs.offset) <= TOLERANCE_PX;
    const stops = Math.abs(level.offset) <= TOLERANCE_PX;
    const holds = fits === "boundary" ? keeps || stops : fits ? keeps : stops;
    verdicts.push({
      baseOffset: theirs.offset,
      depth: level.depth,
      fits,
      headOffset: level.offset,
      holderWidth: level.holderWidth,
      holds,
      index,
      kind: level.kind,
      twenty: level.twenty,
    });
    if (!holds) {
      problems.push(
        `the ${level.kind} level at depth ${level.depth} (level ${index}) starts ` +
          `${level.offset.toFixed(2)} px into its holder, whose content is ` +
          `${level.holderWidth.toFixed(2)} px wide, where the base indents it ` +
          `${theirs.offset.toFixed(2)} px and twenty zeros of its widest text take ` +
          `${level.twenty.toFixed(2)} px: ` +
          (fits === "boundary"
            ? "it is at the boundary, so it keeps the base's indent or starts at 0"
            : fits
              ? "it fits, so it keeps the base's indent"
              : "it does not fit, so it starts at 0")
      );
    }
  });
  return { problems, verdicts };
}

/** The breaches of a reading, one line each. */
export function breachLines(reading: LayoutReading): string[] {
  return reading.breaches.map(
    (breach) => `${breach.kind} at ${breach.locator}: ${breach.detail} (${breach.text})`
  );
}

// ------------------------------------------------------------------------------------------------
// The page's chrome.

/** A box: its left and top edges, its width and its height, in CSS pixels. */
interface Box {
  readonly left: number;
  readonly top: number;
  readonly width: number;
  readonly height: number;
}

/** The chrome the deep rows hold in place, read with the window at its top-left corner. The outer
 *  columns, `sidebar`, `commentsRail` and `priorityMargin`, are read in the document's
 *  coordinates; they stretch to the page's height, so their height follows the document's: it is
 *  recorded, and only their left edge, top edge and width are compared. `priorityRow` is the row
 *  that holds the priority's margin, whose height the margin's must equal. `sidebarPanel` and
 *  `commentsPanel`, the sticky panels the sidebar and the comments column hold, are read in the
 *  window's coordinates and compared whole: they are what a reader sees of the two columns
 *  wherever the page is scrolled. */
interface Chrome {
  readonly sidebar: Box | null;
  readonly sidebarPanel: Box | null;
  readonly commentsRail: Box | null;
  readonly commentsPanel: Box | null;
  readonly priorityMargin: Box | null;
  readonly priorityRow: Box | null;
}

type OuterColumn = "sidebar" | "commentsRail" | "priorityMargin";
type StickyPanel = "sidebarPanel" | "commentsPanel";

/** The chrome as step 2 reads it: every box at the top of the page, and the sticky panels again
 *  once the window has scrolled down `CHROME_SCROLL_PX`, or to the page's bottom where that is
 *  nearer, with how far it scrolled; `scrolled` is null where the page does not scroll down. */
export interface ChromeReading {
  readonly top: Chrome;
  readonly scrolled: ({ readonly by: number } & Record<StickyPanel, Box | null>) | null;
}

/** How far step 2 scrolls the page down to read the sticky panels a second time. */
const CHROME_SCROLL_PX = 720;

/** Where the chrome is. The sidebar is the shell's navigation column, or the rail that stands for
 *  it where it is collapsed, and its sticky panel is its own `div`. */
const CHROME_SELECTORS = {
  commentsPanel: "#review-margin",
  commentsRail: '[data-testid="desktop-margin-shell"]',
  priorityMargin: '[data-testid="priority-margin"]',
  sidebar: 'aside[aria-label="Navigation"]:not([role="dialog"])',
  sidebarPanel: ":scope > div",
  sidebarRail: '[data-testid="sidebar-rail"], [data-testid="icon-rail"]',
} as const;

/** Reads the chrome with the window at its top-left corner, then the sticky panels again `scroll`
 *  px further down, or at the page's bottom where that is nearer, and puts the window back where
 *  it stood. A read after a scroll waits two frames, so the page's own answer to the scroll has
 *  run; `getBoundingClientRect` lays the page out before it answers. Runs in the page. */
async function readChromeBoxes({
  scroll,
  selectors,
}: {
  scroll: number;
  selectors: typeof CHROME_SELECTORS;
}): Promise<string> {
  const scrollDownTo = async (top: number): Promise<void> => {
    if (window.scrollX === 0 && window.scrollY === top) return;
    window.scrollTo(0, top);
    const frames = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
    await frames.promise;
  };
  const inDocument = (element: Element | null) => {
    if (element === null) return null;
    const box = element.getBoundingClientRect();
    return {
      height: box.height,
      left: box.left + window.scrollX,
      top: box.top + window.scrollY,
      width: box.width,
    };
  };
  const inWindow = (element: Element | null) => {
    if (element === null) return null;
    const box = element.getBoundingClientRect();
    return { height: box.height, left: box.left, top: box.top, width: box.width };
  };
  const sidebar =
    document.querySelector(selectors.sidebar) ?? document.querySelector(selectors.sidebarRail);
  const margin = document.querySelector(selectors.priorityMargin);
  const panels = () => ({
    commentsPanel: inWindow(document.querySelector(selectors.commentsPanel)),
    sidebarPanel: inWindow(sidebar?.querySelector(selectors.sidebarPanel) ?? null),
  });
  const stood = { left: window.scrollX, top: window.scrollY };
  try {
    await scrollDownTo(0);
    const top = {
      ...panels(),
      commentsRail: inDocument(document.querySelector(selectors.commentsRail)),
      priorityMargin: inDocument(margin),
      priorityRow: inDocument(margin?.parentElement ?? null),
      sidebar: inDocument(sidebar),
    };
    const page = document.scrollingElement ?? document.documentElement;
    const room = page.scrollHeight - page.clientHeight;
    if (room < 1) return JSON.stringify({ scrolled: null, top });
    await scrollDownTo(Math.min(scroll, room));
    return JSON.stringify({ scrolled: { by: window.scrollY, ...panels() }, top });
  } finally {
    window.scrollTo(stood.left, stood.top);
  }
}

/** The outer columns and the sticky panels `view` must hold: the sidebar's on every page, the
 *  comments column's on a document's page and the priority's margin on a description's. */
const OUTER_OF: Record<View, readonly OuterColumn[]> = {
  description: ["sidebar", "priorityMargin"],
  editable: ["sidebar", "commentsRail"],
  version: ["sidebar", "commentsRail"],
};
const PANELS_OF: Record<View, readonly StickyPanel[]> = {
  description: ["sidebarPanel"],
  editable: ["sidebarPanel", "commentsPanel"],
  version: ["sidebarPanel", "commentsPanel"],
};

const EDGES: readonly (keyof Box)[] = ["left", "top", "width"];
const WHOLE: readonly (keyof Box)[] = ["left", "top", "width", "height"];

export async function readChrome(page: Page): Promise<ChromeReading> {
  const text = await page.evaluate(readChromeBoxes, {
    scroll: CHROME_SCROLL_PX,
    selectors: CHROME_SELECTORS,
  });
  return JSON.parse(text) as ChromeReading;
}

/** How `now` parts from `reference` on `view`, one line for each box that is missing or parts past
 *  the tolerance: each outer column by its left edge, top edge and width; the priority's margin by
 *  its height against its row's; and each sticky panel whole, at the top of the page and again
 *  where `now` scrolled, against the reference's at its top. */
export function chromeDifferences(
  view: View,
  reference: ChromeReading,
  now: ChromeReading
): string[] {
  const differences: string[] = [];
  const compare = (
    name: string,
    fields: readonly (keyof Box)[],
    theirs: Box | null,
    mine: Box | null
  ): void => {
    if (theirs === null || mine === null) {
      differences.push(
        `${name}: ${theirs === null ? "the one-paragraph page draws none" : "the page draws none"}`
      );
      return;
    }
    const moved = fields.filter((field) => Math.abs(mine[field] - theirs[field]) > TOLERANCE_PX);
    if (moved.length > 0) {
      const parts = moved.map(
        (field) =>
          `${field} ${mine[field].toFixed(1)} where the one-paragraph page has ` +
          theirs[field].toFixed(1)
      );
      differences.push(`${name}: ${parts.join(", ")}`);
    }
  };
  for (const name of OUTER_OF[view]) compare(name, EDGES, reference.top[name], now.top[name]);
  const { priorityMargin: margin, priorityRow: row } = now.top;
  if (view === "description" && margin !== null) {
    if (row === null) {
      differences.push("priorityMargin: no row holds it");
    } else if (Math.abs(margin.height - row.height) > TOLERANCE_PX) {
      differences.push(
        `priorityMargin: height ${margin.height.toFixed(1)} where its row is ` +
          `${row.height.toFixed(1)} tall`
      );
    }
  }
  for (const name of PANELS_OF[view]) {
    compare(name, WHOLE, reference.top[name], now.top[name]);
    if (now.scrolled !== null) {
      compare(
        `${name} after a ${Math.round(now.scrolled.by)} px scroll`,
        WHOLE,
        reference.top[name],
        now.scrolled[name]
      );
    }
  }
  return differences;
}

/** The changes of the chrome the chrome control makes, each of which step 2 must report: the
 *  sidebar's outer column moved 2 px right, the priority's margin 2 px shorter, the sidebar's
 *  sticky panel 2 px shorter, and that panel no longer sticky, so it scrolls with the page. */
export type ChromeNudge = "column moved" | "margin shorter" | "panel shorter" | "panel scrolls";

/** Makes `nudge` on the page with a style sheet of its own, or takes it off where `nudge` is null.
 *  It writes nothing into the editor's DOM. Step 2's reader lays the page out as it reads, so a
 *  read after this one needs no frames of its own. */
export async function nudgeChrome(page: Page, nudge: ChromeNudge | null): Promise<void> {
  await page.evaluate(
    ({ change, selectors }) => {
      const id = "nesting-layout-chrome-nudge";
      document.getElementById(id)?.remove();
      if (change === null) return;
      const panel = `${selectors.sidebar} > div`;
      const shorter = (selector: string): string => {
        const element = document.querySelector(selector);
        if (element === null) throw new Error(`the page draws no ${selector} to shorten`);
        const height = element.getBoundingClientRect().height - 2;
        return (
          `${selector} { box-sizing: border-box !important; height: ${height}px !important; ` +
          "min-height: 0 !important; max-height: none !important; }"
        );
      };
      const style = document.createElement("style");
      style.id = id;
      style.textContent =
        change === "column moved"
          ? `${selectors.sidebar} { left: 2px !important; }`
          : change === "margin shorter"
            ? shorter(selectors.priorityMargin)
            : change === "panel shorter"
              ? shorter(panel)
              : `${panel} { position: static !important; }`;
      document.head.append(style);
    },
    { change: nudge, selectors: CHROME_SELECTORS }
  );
}

// ------------------------------------------------------------------------------------------------
// The nesting gates.

/** What `nestingGates` found: how many rules, and their selectors. */
export interface GateCount {
  readonly count: number;
  readonly selectors: readonly string[];
}

/** Counts the nesting gates of the page's stylesheets, takes them out, or puts back the ones it
 *  took out. A gate is a style rule whose inline-start margin or padding reads both a percentage
 *  and `ch`: the room its level keeps (`--proof-nesting-room`, or `20ch` where the editor gives the
 *  level none) measured against the containing block. No other rule of the app's stylesheets
 *  does. Runs in the page. */
function nestingGates(mode: "count" | "remove" | "restore"): string {
  type Owner = CSSStyleSheet | CSSGroupingRule;
  type Taken = { owner: Owner; index: number; text: string; selector: string };
  const store = window as unknown as { __nestingGatesTaken?: Taken[] };
  if (mode === "restore") {
    const taken = store.__nestingGatesTaken ?? [];
    for (const { index, owner, text } of [...taken].reverse()) owner.insertRule(text, index);
    store.__nestingGatesTaken = [];
    return JSON.stringify({ count: taken.length, selectors: taken.map((one) => one.selector) });
  }
  const sides = ["margin-left", "margin-inline-start", "padding-left", "padding-inline-start"];
  const isGate = (rule: CSSRule): rule is CSSStyleRule =>
    rule instanceof CSSStyleRule &&
    sides.some((side) => {
      const value = rule.style.getPropertyValue(side);
      return value.includes("%") && value.includes("ch");
    });
  const found: Taken[] = [];
  const read = (owner: Owner): void => {
    for (let index = owner.cssRules.length - 1; index >= 0; index -= 1) {
      const rule = owner.cssRules[index];
      if (rule === undefined) continue;
      if (isGate(rule)) {
        found.push({ index, owner, selector: rule.selectorText, text: rule.cssText });
        if (mode === "remove") owner.deleteRule(index);
      } else if (rule instanceof CSSImportRule) {
        if (rule.styleSheet !== null) read(rule.styleSheet);
      } else if (rule instanceof CSSGroupingRule) {
        read(rule);
      }
    }
  };
  for (const sheet of document.styleSheets) {
    if (sheet.href === null || new URL(sheet.href).origin === location.origin) read(sheet);
  }
  if (mode === "remove") store.__nestingGatesTaken = found;
  return JSON.stringify({ count: found.length, selectors: found.map((one) => one.selector) });
}

/** Counts, takes out or puts back the page's nesting gates (`nestingGates`). Taking them out waits
 *  for the frames that lay the page out again, since a read of the page without them follows.
 *  Putting them back waits for none: a row reads the page again only after another change and its
 *  frames, after a settle (`settledBlocks`) or through a reader that lays the page out itself. */
export async function setNestingGates(
  page: Page,
  mode: "count" | "remove" | "restore"
): Promise<GateCount> {
  const found = JSON.parse(await page.evaluate(nestingGates, mode)) as GateCount;
  if (mode === "remove") await nextFrames(page);
  return found;
}

/** What is wrong with `gates`, the nesting gates found on `page`, where the page should hold
 *  `expected`: nothing where it holds that many. A base holds none, so a gate on it makes it no
 *  base. */
export function gateProblems(page: string, gates: GateCount, expected: number): string[] {
  if (gates.count === expected) return [];
  const selectors = gates.selectors.join(" | ");
  return [
    expected === 0
      ? `${page} holds ${gates.count} nesting gates, so it is no base: ${selectors}`
      : `${page} holds ${gates.count} nesting gates where it should hold ${expected}: ${selectors}`,
  ];
}

// ------------------------------------------------------------------------------------------------
// Block boxes, for the shallow rows.

/** The drawn bit distinguishes hidden blocks from drawn `display: contents` blocks: both have
 *  a zero element box, but only the latter has drawn contents. All coordinates remain paired. */
type BlockBox = readonly [
  type: string,
  left: number,
  top: number,
  width: number,
  height: number,
  drawn: boolean,
];

/** Every block node of the editor's document, in document order, with the box of the DOM the
 *  editor draws it as (`view.nodeDOM`), and whether the drawing holds a list or a quote that
 *  shows. Runs in the page. */
function readBlockBoxes(
  dom: Element,
  { exposure: makeExposure }: DOMSnapshotArgument<undefined>
): string {
  const exposure = makeExposure();
  const handle = window.__dispatchEditorHandles?.get(dom);
  if (handle === undefined) throw new Error("the editor has no test handle");
  const round = (value: number): number => Math.round(value * 100) / 100;
  const boxes: BlockBox[] = [];
  handle.view.state.doc.descendants((node, pos) => {
    if (!node.isBlock) return false;
    const drawn = handle.view.nodeDOM(pos);
    const box = drawn instanceof Element ? drawn.getBoundingClientRect() : new DOMRect(0, 0, 0, 0);
    const visible = drawn instanceof Element && exposure.content(drawn).drawn;
    boxes.push([
      node.type.name,
      round(box.left + window.scrollX),
      round(box.top + window.scrollY),
      round(box.width),
      round(box.height),
      visible,
    ]);
    return true;
  });
  const shows = (element: Element): boolean =>
    element.closest('[contenteditable="false"]:not(.ProseMirror)') === null &&
    exposure.content(element).drawn;
  const nested = [...dom.querySelectorAll("li, blockquote > *")].some(shows);
  return JSON.stringify({ boxes, nested });
}

export interface BlockReading {
  readonly boxes: readonly BlockBox[];
  /** Whether the drawing holds a list item or a quote's block that shows: a 2 px change of a list's
   *  or a quote's indent moves such a block. */
  readonly nested: boolean;
}

/** How many of `dom`'s pictures can still change size: an `img` that has neither loaded nor failed
 *  and that the browser loads now, an eager one or a lazy one inside the window. A lazy picture
 *  outside the window waits for a scroll or a resize, and the read after either settles again.
 *  Runs in the page. */
function loadingPictures(dom: Element): number {
  return [...dom.querySelectorAll("img")].filter((img) => {
    if (img.complete) return false;
    if (img.loading !== "lazy") return true;
    const box = img.getBoundingClientRect();
    return (
      box.bottom > 0 &&
      box.right > 0 &&
      box.top < window.innerHeight &&
      box.left < window.innerWidth
    );
  }).length;
}

// Node and mark types understood by this version of the stored-version editor. A new view or
// mark must not inherit the fast path without checking whether it can change layout.
const KNOWN_LAYOUT_NODES: Record<string, true> = {
  ask: true,
  blockquote: true,
  bullet_list: true,
  callout: true,
  check: true,
  code_block: true,
  decision: true,
  doc: true,
  footnote_definition: true,
  footnote_reference: true,
  frontmatter: true,
  hardbreak: true,
  heading: true,
  hr: true,
  image: true,
  list_item: true,
  ordered_list: true,
  paragraph: true,
  plan_role: true,
  plan_task: true,
  reading: true,
  requirement: true,
  table: true,
  table_cell: true,
  table_header: true,
  table_header_row: true,
  table_row: true,
  text: true,
};
const KNOWN_LAYOUT_MARKS: Record<string, true> = {
  dispatchAsk: true,
  emphasis: true,
  inlineCode: true,
  link: true,
  proofComment: true,
  proofSuggestion: true,
  strike_through: true,
  strong: true,
};

/** Proves from the stored inputs (not the DOM) that the native image wait covers the resources
 * this build can still draw. A named code language can start highlighting or draw Mermaid.
 * A Dispatch picture can start as a link, a GitHub link can gain a snippet, and an unknown
 * node, mark or address gives us no proof. Keep the old sampling wait for all of these. */
function hasKnownLayoutResources(node: DocumentJSON): boolean {
  if (!Object.hasOwn(KNOWN_LAYOUT_NODES, node.type)) return false;
  if (node.type === "code_block" && (node.attrs?.language ?? "") !== "") return false;
  try {
    if (node.type === "image") {
      const src = node.attrs?.src;
      if (typeof src !== "string") return false;
      const { protocol } = new URL(src, "https://layout.invalid");
      if (protocol !== "https:" && protocol !== "http:") return false;
    }
    for (const mark of node.marks ?? []) {
      if (!Object.hasOwn(KNOWN_LAYOUT_MARKS, mark.type)) return false;
      if (mark.type !== "link") continue;
      const href = mark.attrs?.href;
      if (
        typeof href !== "string" ||
        new URL(href, "https://layout.invalid").hostname === "github.com"
      )
        return false;
    }
  } catch {
    return false;
  }
  return node.content?.every(hasKnownLayoutResources) ?? true;
}

/** After the caller's width, font and editor hand-off, wait for the pictures that can load now.
 * For a known stored tree on this build, read after the native frames that apply the editor's
 * nesting-room decorations. Without that proof, keep the existing two samples 250 ms apart. */
export async function settledBlocks(
  editor: Locator,
  timeout: number,
  stored?: DocumentJSON
): Promise<BlockReading> {
  await expect
    .poll(() => editor.evaluate(loadingPictures), {
      intervals: [100, 250],
      message: "the document's pictures: one never finished loading or failing",
      timeout,
    })
    .toBe(0);
  if (stored !== undefined && hasKnownLayoutResources(stored)) {
    const result = await settlesWithin(
      nextFrames(editor.page()).then(() => readBlocks(editor)),
      timeout
    );
    if (result.state === "finished") return result.value;
    if (result.state === "failed") throw result.error;
    throw new Error(`the document's blocks did not settle after the native frames in ${timeout} ms`);
  }
  const text = await settledValue(
    "the document's blocks",
    () =>
      readDOMSnapshot(editor, (exposure) =>
        editor.evaluate(readBlockBoxes, { argument: undefined, exposure })
      ),
    { intervals: [250], timeout }
  );
  return JSON.parse(text) as BlockReading;
}

/** The boxes of the document's blocks, read once, on a page `settledBlocks` read still that has
 *  since taken a change of its styles and the frames after it (`setNestingGates`, `nudgeIndents`):
 *  `getBoundingClientRect` lays the page out before it answers. */
export async function readBlocks(editor: Locator): Promise<BlockReading> {
  const text = await readDOMSnapshot(editor, (exposure) =>
    editor.evaluate(readBlockBoxes, { argument: undefined, exposure })
  );
  return JSON.parse(text) as BlockReading;
}

/** Missing, undrawn and geometrically changed blocks are differences, never eligibility reasons. */
export function boxDifferences(head: readonly BlockBox[], base: readonly BlockBox[]): string[] {
  if (head.length !== base.length) {
    return [`the head draws ${head.length} blocks where the base draws ${base.length}`];
  }
  const differences: string[] = [];
  head.forEach((mine, index) => {
    const theirs = base[index];
    if (theirs === undefined) return;
    if (mine[0] !== theirs[0]) {
      differences.push(`block ${index} is a ${mine[0]} where the base draws a ${theirs[0]}`);
      return;
    }
    if (mine[5] !== theirs[5]) {
      differences.push(
        `block ${index} (${mine[0]}) is ${mine[5] ? "drawn" : "undrawn"} where the base ` +
          `is ${theirs[5] ? "drawn" : "undrawn"}`
      );
    }
    const parted = [1, 2, 3, 4].some(
      (field) => Math.abs(Number(mine[field]) - Number(theirs[field])) > TOLERANCE_PX
    );
    if (parted) {
      differences.push(
        `block ${index} (${mine[0]}) is at [${mine.slice(1, 5).join(", ")}] where the base draws ` +
          `it at [${theirs.slice(1, 5).join(", ")}] (left, top, width, height)`
      );
    }
  });
  return differences;
}

/** The node types of `tree` in document order, each after its depth and a heading with its level,
 *  with the text of each text node: what the editor's document must hold for a version page to
 *  have drawn the stored one. The depths keep where one sibling ends and the next starts. */
export function treeSignature(tree: DocumentJSON): string[] {
  const out: string[] = [];
  const walk = (node: DocumentJSON, depth: number): void => {
    out.push(
      node.type === "text" ? `${depth} text ${node.text ?? ""}` : `${depth} ${kindOf(node)}`
    );
    for (const child of node.content ?? []) walk(child, depth + 1);
  };
  walk(tree, 0);
  return out;
}

/** The 2 px change of a list's and a quote's indent that the shallow rows' control applies to the
 *  head's page, or takes off it. Putting it on waits for the frames that lay the page out again,
 *  since a read of the nudged page follows; taking it off waits for none, as putting the nesting
 *  gates back does (`setNestingGates`). */
export async function nudgeIndents(page: Page, on: boolean): Promise<void> {
  await page.evaluate((add) => {
    const id = "nesting-layout-nudge";
    document.getElementById(id)?.remove();
    if (!add) return;
    const style = document.createElement("style");
    style.id = id;
    style.textContent =
      ".milkdown .editor :is(ul, ol) { padding-left: calc(1.5em + 2px) !important; }\n" +
      ".milkdown .editor blockquote { padding-left: 18px !important; }";
    document.head.append(style);
  }, on);
  if (on) await nextFrames(page);
}

// ------------------------------------------------------------------------------------------------
// Typing at the end of the last block of the deepest level.

/** The text of the last text block of the deepest level, the document position its content
 *  starts at, and the point at the end of its last line, inside its content box, after it is
 *  scrolled to the middle of the window. Runs in the page. */
function deepestEnd(
  root: Element,
  { argument: selectors, exposure: makeExposure }: DOMSnapshotArgument<typeof SELECTORS>
): string {
  const exposure = makeExposure();
  const levels = new Set(root.querySelectorAll(selectors.levels));
  const chrome = (element: Element): boolean => {
    for (let at: Element | null = element; at !== null && at !== root; at = at.parentElement) {
      // Chrome markers cannot change during this synchronous click-target selection.
      if (at.getAttribute("contenteditable") === "false") return true;
    }
    return false;
  };
  let deepest: Element | undefined;
  let depth = -1;
  for (const block of root.querySelectorAll(selectors.texts)) {
    if (chrome(block)) continue;
    let mine = 0;
    for (let at = block.parentElement; at !== null && at !== root; at = at.parentElement) {
      if (levels.has(at)) mine += 1;
    }
    if (mine >= depth) {
      deepest = block;
      depth = mine;
    }
  }
  if (deepest === undefined) throw new Error("the document draws no text block");
  if (!exposure.content(deepest).drawn) {
    throw new Error("the last text block of the deepest level is not drawn");
  }
  const handle = window.__dispatchEditorHandles?.get(root);
  if (handle === undefined) throw new Error("the editor has no test handle");
  const start = handle.view.state.doc.resolve(handle.view.posAtDOM(deepest, 0)).start();
  deepest.scrollIntoView({ block: "center", inline: "nearest" });
  const box = deepest.getBoundingClientRect();
  const style = getComputedStyle(deepest);
  const contentRight =
    box.right - Number.parseFloat(style.paddingRight) - Number.parseFloat(style.borderRightWidth);
  const range = document.createRange();
  range.selectNodeContents(deepest);
  const lines = range.getClientRects();
  const last = lines.item(lines.length - 1) ?? box;
  return JSON.stringify({
    depth,
    start,
    text: deepest.textContent ?? "",
    x: Math.min(last.right + 8, contentRight - 1),
    y: last.top + last.height / 2,
  });
}

interface TypingTarget {
  readonly depth: number;
  readonly start: number;
  readonly text: string;
}

/** Clicks at the end of the last text block of the deepest level and types `typed` with the page's
 *  keyboard, and answers that block as it stood before the click. Its position is read before the
 *  click, so a caret that typing or a later move takes to another block is read against it. */
export async function typeAtDeepestEnd(
  page: Page,
  editor: Locator,
  typed: string
): Promise<TypingTarget> {
  const text = await readDOMSnapshot(editor, (exposure) =>
    editor.evaluate(deepestEnd, { argument: SELECTORS, exposure })
  );
  const end = JSON.parse(text) as {
    depth: number;
    start: number;
    text: string;
    x: number;
    y: number;
  };
  await page.mouse.click(end.x, end.y);
  await page.keyboard.type(typed);
  return { depth: end.depth, start: end.start, text: end.text };
}

interface CaretReading {
  readonly caret: Box | null;
  readonly column: Box;
  readonly diagnostics: unknown;
  readonly inside: boolean;
  readonly problems: readonly string[];
}

/** The caret after typing at the end of `target`, whose text now holds what was typed, read through
 *  the check's handle. The editor must hold the focus, the page's selection must be one collapsed
 *  range inside `target`'s block at the editor's own collapsed selection, and that selection must
 *  stand at the block's end. The editor's model position alone survives a blur and a page
 *  selection moved elsewhere, so only the DOM range's own visible rectangle is measured. */
export async function caretPlace(editor: Locator, target: TypingTarget): Promise<CaretReading> {
  const text = await readDOMSnapshot(editor, (exposure) =>
    editor.evaluate(
      (dom, { argument: wanted, exposure: makeExposure }) => {
        const exposure = makeExposure();
        const handle = window.__dispatchEditorHandles?.get(dom);
        if (handle === undefined) throw new Error("the editor has no test handle");
        const { view } = handle;
        const model = view.state.selection;
        const resolved = view.state.doc.resolve(wanted.start);
        const block = resolved.parent;
        const end = resolved.end();
        const targetDOM = resolved.depth > 0 ? view.nodeDOM(resolved.before()) : null;
        const selection = window.getSelection();
        const anchor = selection?.anchorNode ?? null;
        const focus = selection?.focusNode ?? null;
        const focused = view.hasFocus();
        const inTarget =
          targetDOM instanceof Element &&
          anchor !== null &&
          focus !== null &&
          targetDOM.contains(anchor) &&
          targetDOM.contains(focus);
        const mappingErrors: string[] = [];
        const positionOf = (node: Node | null, offset: number): number | null => {
          if (node === null || !view.dom.contains(node)) return null;
          try {
            return view.posAtDOM(node, offset);
          } catch (error) {
            mappingErrors.push(error instanceof Error ? error.message : String(error));
            return null;
          }
        };
        const anchorPos = positionOf(anchor, selection?.anchorOffset ?? 0);
        const focusPos = positionOf(focus, selection?.focusOffset ?? 0);
        const problems: string[] = [];
        if (!focused) problems.push("the editor does not have focus");
        if (selection?.rangeCount !== 1 || selection.isCollapsed !== true) {
          problems.push("the DOM selection is not one collapsed range");
        }
        if (!inTarget) problems.push("the DOM selection is outside the last/deepest target block");
        if (!model.empty || anchorPos !== model.head || focusPos !== model.head) {
          problems.push("the DOM selection does not equal the collapsed model selection");
        }
        if (
          !block.isTextblock ||
          resolved.start() !== wanted.start ||
          block.textContent !== wanted.text
        ) {
          problems.push("the target block does not hold the text typing should leave");
        }
        if (model.head !== end) {
          problems.push("the model selection is not at the end of the last/deepest target block");
        }
        const range =
          selection?.rangeCount === 1 && selection.isCollapsed ? selection.getRangeAt(0) : null;
        const element = anchor instanceof Element ? anchor : anchor?.parentElement;
        const visible =
          element !== undefined &&
          element !== null &&
          exposure.state(element).contents &&
          exposure.state(element).visible;
        const rects = range === null ? [] : [...range.getClientRects()];
        const valid = (rect: DOMRect): boolean =>
          [rect.left, rect.right, rect.top, rect.bottom, rect.width, rect.height].every(
            Number.isFinite
          ) &&
          rect.width >= 0 &&
          rect.height > 0 &&
          rect.right >= rect.left &&
          rect.bottom > rect.top;
        let at = visible ? rects.find(valid) : undefined;
        if (at === undefined && range !== null && visible) {
          const bounds = range.getBoundingClientRect();
          if (valid(bounds)) at = bounds;
        }
        if (at === undefined) problems.push("the DOM selection has no visible caret rectangle");
        const column = dom.getBoundingClientRect();
        const top = Math.max(column.top, 0);
        const bottom = Math.min(column.bottom, window.innerHeight);
        const left = Math.max(column.left, 0);
        const right = Math.min(column.right, window.innerWidth);
        return JSON.stringify({
          caret:
            at === undefined
              ? null
              : { height: at.height, left: at.left, top: at.top, width: at.width },
          column: { height: bottom - top, left, top, width: right - left },
          diagnostics: {
            activeElement: {
              className: document.activeElement?.className ?? null,
              id: document.activeElement?.id ?? null,
              tag: document.activeElement?.tagName ?? null,
            },
            dom: {
              anchorNode: anchor?.nodeName ?? null,
              anchorOffset: selection?.anchorOffset ?? null,
              anchorPos,
              collapsed: selection?.isCollapsed ?? false,
              focusNode: focus?.nodeName ?? null,
              focusOffset: selection?.focusOffset ?? null,
              focusPos,
              inTarget,
              mappingErrors,
              ranges: selection?.rangeCount ?? 0,
              rectangles: rects.map((rect) => ({
                height: rect.height,
                left: rect.left,
                top: rect.top,
                width: rect.width,
              })),
              visible,
            },
            focused,
            model: { anchor: model.anchor, empty: model.empty, head: model.head },
            target: { ...wanted, actualText: block.textContent, end },
          },
          problems,
        });
      },
      { argument: target, exposure }
    )
  );
  const reading = JSON.parse(text) as Omit<CaretReading, "inside">;
  const { caret, column } = reading;
  const inside =
    caret !== null &&
    caret.left >= column.left - TOLERANCE_PX &&
    caret.left + caret.width <= column.left + column.width + TOLERANCE_PX &&
    caret.top >= column.top - TOLERANCE_PX &&
    caret.top + caret.height <= column.top + column.height + TOLERANCE_PX;
  return { ...reading, inside };
}
