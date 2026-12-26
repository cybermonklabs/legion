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
  getIssue,
  listIssueAsks,
  listPriorities,
} from "./api";
import { documentEditor } from "./editor";
import { nextFrames } from "./frames";
import { functionInPage } from "./function-in-page";
import { expectPinnedFaces, pinFontFaces } from "./layout-check";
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
import { activityAfterFrames } from "./traffic";
import { type Dist, distCommit, readDist } from "./two-builds-pair";
import { asUser } from "./users";

export const WINDOW = { height: 720, width: 1280 } as const;
export const PHONE = { height: 844, width: 390 } as const;
export type Viewport = { readonly height: number; readonly width: number };

export const DEEP_DOCUMENTS = [
  { deepest: 33, name: "list-nested-33-deep" },
  { deepest: 49, name: "list-nested-49-deep-with-blank-lines" },
  { deepest: 50, name: "list-items-chained-50-deep" },
  { deepest: 100, name: "quotes-nested-100-deep" },
  { deepest: 32, name: "typed-blocks-nested-32-deep" },
  { deepest: 33, name: "list-nested-33-deep-with-headings" },
  { deepest: 100, name: "quotes-nested-100-deep-with-headings" },
] as const;

export const ONE_PARAGRAPH = "emphasis";

export type View = "editable" | "version" | "description";
export const VIEWS: readonly View[] = ["editable", "version", "description"];

const TOLERANCE_PX = 1;

const BOUNDARY_PX = 0.5;

export const NESTING_GATE_RULES = 4;

const PROJECT = "CORE";
const TREES = { headers: { "Dispatch-Trees": "1" } } as const;

export type BaseSource =
  | { readonly kind: "build"; readonly commit: string; readonly dist: Dist }
  | { readonly kind: "gates-removed" };

const LAYOUT_BASE_ENV = "DISPATCH_E2E_LAYOUT_BASE_WEB_DIST";

let cachedBase: BaseSource | undefined;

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

export function baseName(base: BaseSource): string {
  return base.kind === "build" ? `build ${base.commit}` : "this build without its nesting gates";
}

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

export async function deadlineStep<Value>(
  steps: StepRecord[],
  name: string,
  ms: number,
  body: () => Promise<Value>
): Promise<Outcome<Value>> {
  return test.step(name, async () => {
    const started = performance.now();
    const outcome = outcomeOf(await settlesWithin(body(), ms), ms);
    const took = Math.round(performance.now() - started);
    steps.push(
      outcome.ok ? { ms: took, step: name } : { error: outcome.error, ms: took, step: name }
    );
    return outcome;
  });
}

function fileName(name: string): string {
  return name.replace(/[^a-z0-9.-]+/gi, "-").toLowerCase();
}

export async function attachRecord(
  testInfo: TestInfo,
  name: string,
  value: unknown
): Promise<void> {
  const path = testInfo.outputPath(`${fileName(name)}.json`);
  writeFileSync(path, `${JSON.stringify(value, null, 2)}\n`);
  await testInfo.attach(name, { contentType: "application/json", path });
}

export async function attachScreenshot(
  page: Page,
  testInfo: TestInfo,
  name: string
): Promise<void> {
  const path = testInfo.outputPath(`${fileName(name)}.png`);
  await page.screenshot({ path });
  await testInfo.attach(name, { contentType: "image/png", path });
}

export async function seedProject(): Promise<void> {
  await createProject({ key: PROJECT, name: "Core" });
}

export interface SeededView {
  readonly view: View;
  readonly path: string;
  readonly stored: () => Promise<DocumentJSON | undefined>;
}

export interface SeededVersion extends SeededView {
  readonly view: "version";
  readonly issueKey: string;
  readonly artifactId: string;
}

export async function awaitSeededAsks(
  version: SeededVersion,
  stored: DocumentJSON | undefined,
  timeout: number
): Promise<void> {
  const expected = new Set<string>();
  const collect = (node: DocumentJSON): void => {
    if (node.type === "ask" && !node.attrs?.copied_from) {
      const id = node.attrs?.blockId;
      if (typeof id !== "string" || id === "") throw new Error("the stored ask has no block id");
      expected.add(id);
    }
    for (const child of node.content ?? []) collect(child);
  };
  if (stored !== undefined) collect(stored);
  if (expected.size === 0) return;

  await expect
    .poll(
      async () => {
        const indexed = new Set(
          (await listIssueAsks(version.issueKey))
            .filter((ask) => ask.block_artifact?.id === version.artifactId)
            .map((ask) => ask.block_id)
        );
        return [...expected].filter((id) => !indexed.has(id));
      },
      { intervals: [50, 50, 100, 200, 500], message: "the seeded spec's indexed asks", timeout }
    )
    .toEqual([]);
}

function treeOf(value: unknown): DocumentJSON | undefined {
  return typeof value === "object" && value !== null && "type" in value
    ? (value as DocumentJSON)
    : undefined;
}

export function seedView(
  view: "version",
  markdown: string,
  title: string,
  options?: { readonly waitForOpenAsk?: boolean }
): Promise<SeededVersion>;
export function seedView(
  view: View,
  markdown: string,
  title: string,
  options?: { readonly waitForOpenAsk?: boolean }
): Promise<SeededView>;
export async function seedView(
  view: View,
  markdown: string,
  title: string,
  { waitForOpenAsk = false }: { readonly waitForOpenAsk?: boolean } = {}
): Promise<SeededView> {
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
  const issue = await createIssue({ force: true, project: PROJECT, spec: markdown, title });
  if (waitForOpenAsk) {
    await expect
      .poll(
        async () =>
          ((await getIssue(issue.key)).open_asks ?? []).some(
            (ask) => ask.state === "open" && ask.waiting_on !== undefined
          ),
        { message: `${issue.key}: settlement opened the seeded ask and the issue knows its turn` }
      )
      .toBe(true);
  }
  const id = issue.primary_artifact_id;
  if (view === "editable") {
    return {
      path: `/issues/${issue.key}/spec`,
      stored: async () => treeOf((await getArtifactText(id, TREES))?.markdown_tree),
      view,
    };
  }
  const seeded: SeededVersion = {
    artifactId: id,
    issueKey: issue.key,
    path: `/issues/${issue.key}/artifacts/spec?v=1`,
    stored: async () => treeOf((await getArtifactVersion(id, 1, TREES))?.markdown_tree),
    view,
  };
  return seeded;
}

export interface LayoutPage {
  readonly context: BrowserContext;
  readonly page: Page;
}

export async function openLayoutPage(
  browser: Browser,
  viewport: Viewport,
  base?: Dist
): Promise<LayoutPage> {
  const context = await asUser(browser, "alice", { viewport });
  const page = await context.newPage();
  await page.addInitScript(() => {
    window.__dispatchEditorHandles = new WeakMap();
  });
  if (base !== undefined) await routeLegacyDist(page, base, dashboardOrigin);
  return { context, page };
}

export async function visit(page: Page, path: string): Promise<void> {
  await pinFontFaces(page);
  await page.goto(path);
  await expectPinnedFaces(page);
}

export function editorOf(page: Page, view: View): Locator {
  if (view === "description") {
    return page.getByRole("textbox", { exact: true, name: "Description" });
  }
  if (view === "version") {
    return page.getByTestId("version-view").getByRole("textbox", { name: "Document editor" });
  }
  return documentEditor(page);
}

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

interface TextBlock {
  readonly path: string;
  readonly text: string;
  readonly level: number;
}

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

function kindOf(node: DocumentJSON): string {
  return node.type === "heading" ? `heading ${String(node.attrs?.level ?? 1)}` : node.type;
}

function shapeOfBlocks(blocks: readonly TextBlock[], structure: readonly string[]): DocumentShape {
  let deepest = 0;
  for (const block of blocks) deepest = Math.max(deepest, block.level);
  return { blocks, deepest, structure };
}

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

export function drawnShape(editor: Locator): Promise<DocumentShape> {
  return shapeFromDOM(editor, "drawn");
}

export function structuralDOMShape(editor: Locator): Promise<DocumentShape> {
  return shapeFromDOM(editor, "structural");
}

export async function editorTree(editor: Locator): Promise<DocumentJSON> {
  const text = await editor.evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the editor has no test handle");
    return JSON.stringify(handle.view.state.doc.toJSON());
  });
  return JSON.parse(text) as DocumentJSON;
}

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

const ENGINE_SCRIPT = fileURLToPath(new URL("./engine-reading.ts", import.meta.url));

export async function engineDocumentWithin(
  markdown: string,
  timeout: number
): Promise<DocumentJSON> {
  const run = execFileAsync("bun", [ENGINE_SCRIPT, "document"], {
    encoding: "utf8",
    killSignal: "SIGKILL",
    timeout,
  });
  run.child.stdin?.on("error", () => {});
  run.child.stdin?.end(markdown);
  const { stdout } = await run;
  return JSON.parse(stdout) as DocumentJSON;
}

function cut(text: string): string {
  return text.length > 160 ? `${text.slice(0, 77)}…${text.slice(-80)}` : text;
}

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

interface LevelBox {
  readonly kind: "list" | "quote" | "typed";
  readonly depth: number;
  readonly offset: number;
  readonly holderWidth: number;
  readonly width: number;
  readonly twenty: number;
}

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

const SELECTORS = {
  levels: "li, blockquote, [data-proof-block-content]",
  texts: "p, h1, h2, h3, h4, h5, h6, pre",
} as const;

function readGeometry(
  root: Element,
  { argument: selectors, exposure: makeExposure }: DOMSnapshotArgument<typeof SELECTORS>
): string {
  const exposure = makeExposure();
  const chrome = (element: Element): boolean => {
    for (let at: Element | null = element; at !== null && at !== root; at = at.parentElement) {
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

export async function readLevels(editor: Locator): Promise<Geometry> {
  const text = await readDOMSnapshot(editor, (exposure) =>
    editor.evaluate(readGeometry, { argument: SELECTORS, exposure })
  );
  return JSON.parse(text) as Geometry;
}

export function narrowTexts(geometry: Geometry): TextBox[] {
  return geometry.texts.filter((text) => text.width < text.twenty - 0.01);
}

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

export function breachLines(reading: LayoutReading): string[] {
  return reading.breaches.map(
    (breach) => `${breach.kind} at ${breach.locator}: ${breach.detail} (${breach.text})`
  );
}

interface Box {
  readonly left: number;
  readonly top: number;
  readonly width: number;
  readonly height: number;
}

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

export interface ChromeReading {
  readonly top: Chrome;
  readonly scrolled: ({ readonly by: number } & Record<StickyPanel, Box | null>) | null;
}

const CHROME_SCROLL_PX = 720;

const CHROME_SELECTORS = {
  commentsPanel: "#review-margin",
  commentsRail: '[data-testid="desktop-margin-shell"]',
  priorityMargin: '[data-testid="priority-margin"]',
  sidebar: 'aside[aria-label="Navigation"]:not([role="dialog"])',
  sidebarPanel: ":scope > div",
  sidebarRail: '[data-testid="sidebar-rail"], [data-testid="icon-rail"]',
} as const;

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

export type ChromeNudge = "column moved" | "margin shorter" | "panel shorter" | "panel scrolls";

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

export interface GateCount {
  readonly count: number;
  readonly selectors: readonly string[];
}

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

export async function setNestingGates(
  page: Page,
  mode: "count" | "remove" | "restore"
): Promise<GateCount> {
  const found = JSON.parse(await page.evaluate(nestingGates, mode)) as GateCount;
  if (mode === "remove") await nextFrames(page);
  return found;
}

export function gateProblems(page: string, gates: GateCount, expected: number): string[] {
  if (gates.count === expected) return [];
  const selectors = gates.selectors.join(" | ");
  return [
    expected === 0
      ? `${page} holds ${gates.count} nesting gates, so it is no base: ${selectors}`
      : `${page} holds ${gates.count} nesting gates where it should hold ${expected}: ${selectors}`,
  ];
}

type BlockBox = readonly [
  type: string,
  left: number,
  top: number,
  width: number,
  height: number,
  drawn: boolean,
];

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
  readonly nested: boolean;
}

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

export async function settledBlocks(editor: Locator, timeout: number): Promise<BlockReading> {
  await expect
    .poll(() => editor.evaluate(loadingPictures), {
      intervals: [100, 250],
      message: "the document's pictures: one never finished loading or failing",
      timeout,
    })
    .toBe(0);
  if ((await activityAfterFrames(editor.page())) === null) {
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
  const failure =
    "the document's blocks: the page's reads never all ended with two reads a frame apart agreeing";
  let previous: string | undefined;
  let settled: string | undefined;
  await expect
    .poll(
      async () => {
        const activity = await activityAfterFrames(editor.page());
        const blocks = await readDOMSnapshot(editor, (exposure) =>
          editor.evaluate(readBlockBoxes, { argument: undefined, exposure })
        );
        const quiet = activity !== null && Object.values(activity).every((count) => count === 0);
        settled = quiet && blocks === previous ? blocks : undefined;
        previous = blocks;
        return settled !== undefined;
      },
      { intervals: [0], message: failure, timeout }
    )
    .toBe(true);
  if (settled === undefined) throw new Error(failure);
  return JSON.parse(settled) as BlockReading;
}

export async function readBlocks(editor: Locator): Promise<BlockReading> {
  const text = await readDOMSnapshot(editor, (exposure) =>
    editor.evaluate(readBlockBoxes, { argument: undefined, exposure })
  );
  return JSON.parse(text) as BlockReading;
}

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

function deepestEnd(
  root: Element,
  { argument: selectors, exposure: makeExposure }: DOMSnapshotArgument<typeof SELECTORS>
): string {
  const exposure = makeExposure();
  const levels = new Set(root.querySelectorAll(selectors.levels));
  const chrome = (element: Element): boolean => {
    for (let at: Element | null = element; at !== null && at !== root; at = at.parentElement) {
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
