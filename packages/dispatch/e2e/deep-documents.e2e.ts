/** @stack real the server stores each deep document and reads it back: the trees a numbered
 *  version and a priority's description are drawn from are its Go reader's, the text the
 *  editor's writing would be stored as is its round trip, and a cold load opens the document
 *  through its live socket, none of which a recording answers for a new document */

import { writeFileSync } from "node:fs";

import type { ProseMirrorNode } from "@legion/proof-editor/display";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { fixture, type PmdocFixture } from "../web/src/__tests__/pmdoc-fixtures";
import type {} from "../web/src/features/doc/editor";
import {
  createIssue,
  createNamedVersion,
  createPriority,
  createProject,
  getArtifact,
  getArtifactText,
  markdownRoundTrip,
} from "./api";
import { connectedDot, documentEditor, documentTransport, focusEditable, openSpec } from "./editor";
import { evaluateAsJsonText } from "./json-text";
import { shapeDifferences as drawnDifferences, drawnShape, shapeOf } from "./nesting-layout";
import { type DocumentShape, engineReadBack, engineShapes } from "./read-back";
import { settledState } from "./settled";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type TestInfo,
  test,
} from "./test";
import { signIn } from "./users";

const DOCUMENTS = [
  "list-items-chained-50-deep",
  "list-nested-33-deep",
  "list-nested-49-deep-with-blank-lines",
  "quotes-nested-100-deep",
  "typed-blocks-nested-32-deep",
] as const;

function deepSampleCount(): number {
  const requested = process.env.DISPATCH_E2E_DEEP_SAMPLES;
  if (requested === undefined || requested === "") return 1;
  if (/^[0-9]+$/.test(requested) && Number(requested) >= 1) return Number(requested);
  throw new Error(
    "DISPATCH_E2E_DEEP_SAMPLES must be a whole number above 0 written in digits alone, such as " +
      `20, or unset, not ${JSON.stringify(requested)}. Leave it unset for one sample a step, or ` +
      "set it to the number of fresh pages, cold loads and presses each row makes."
  );
}

const SAMPLES = deepSampleCount();
const MEASURED_SAMPLES = 20;
const MEASURED = SAMPLES >= MEASURED_SAMPLES;

const CALL_BOUND_MS = 1_000;
const FIRST_SCREEN_P90_MS = 2_500;
const KEY_TO_DISPLAY_P90_MS = 200;

const CALL_MS = 10_000;
const LOAD_MS = 30_000;
const CLOSE_MS = 30_000;
const SERVER_MS = 30_000;
const ENGINE_MS = 60_000;

const ROW_BUDGET_MS =
  2 * SERVER_MS +
  SAMPLES * (LOAD_MS + CALL_MS + CLOSE_MS) +
  ENGINE_MS +
  CALL_MS +
  CLOSE_MS +
  SERVER_MS +
  ENGINE_MS +
  3 * SERVER_MS +
  2 * (2 * LOAD_MS + 3 * CALL_MS + CLOSE_MS) +
  2 * LOAD_MS +
  4 * CALL_MS +
  CLOSE_MS +
  ENGINE_MS +
  SAMPLES * (2 * LOAD_MS + CALL_MS + CLOSE_MS) +
  LOAD_MS +
  (5 + 2 * SAMPLES + 3) * CALL_MS +
  CLOSE_MS +
  SERVER_MS +
  ENGINE_MS +
  2 * CLOSE_MS +
  60_000;

const PROJECT = "DEEP";
const SEED_TEXT = "Seed paragraph.";
const SEED_TITLE = "Seed paragraph";
const TYPED = "q";

const VERSION_REFUSALS = [
  "This version could not be rendered",
  "Could not load this document version.",
] as const;
const DESCRIPTION_REFUSALS = ["This description could not be drawn"] as const;
const FALLBACK_LINES = [
  "This document could not load",
  "Dispatch cannot read this description as markdown",
] as const;

type Ms = number | null;

type FirstScreen = { drawnAt?: number };

type TypingRecord = { readonly pressed: number[]; readonly shown: number[] };

type Deepest = { readonly depth: number; readonly end: number; readonly text: string };

type Drawing = {
  readonly blocks: number;
  readonly misplaced: string[];
  readonly tree: DocumentJSON;
};

type StoredPage = "version" | "description";

declare global {
  interface Window {
    __deepFirstScreen?: FirstScreen;
    __deepTyping?: TypingRecord;
  }
}

interface Session {
  readonly context: BrowserContext;
  readonly page: Page;
  readonly pageErrors: string[];
  readonly answeredAsReader: () => number;
}

interface Evidence {
  readonly document: string;
  readonly samples: number;
  readonly percentilesAsserted: boolean;
  readonly boundsMs: Readonly<Record<string, number>>;
  readonly deadlinesMs: Readonly<Record<string, number>>;
  readonly load: { setDocumentJSONMs: Ms[]; p90Ms: Ms; differences: (string[] | null)[] };
  readonly write: {
    getMarkdownMs: Ms;
    roundTrip: string | null;
    differences: string[] | null;
    negativeControl: { removed: string; differences: string[] } | null;
  };
  readonly stored: {
    versionPath: string | null;
    priorityPath: string | null;
    pages: Partial<
      Record<StoredPage, { blocks: number; misplaced: string[]; differences: string[] | null }>
    >;
  };
  readonly coldLoads: { firstScreenMs: Ms[]; p90Ms: Ms };
  readonly typing: {
    keyToDisplayMs: Ms[];
    p90Ms: Ms;
    getMarkdownMs: Ms;
    roundTrip: string | null;
    differences: string[] | null;
  };
  readonly failures: string[];
  readonly unclosed: string[];
}

const PAST = Symbol("past its deadline");

async function within<T>(ms: number, work: Promise<T>): Promise<T | typeof PAST> {
  const deadline = Promise.withResolvers<typeof PAST>();
  const timer = setTimeout(() => deadline.resolve(PAST), ms);
  try {
    return await Promise.race([work, deadline.promise]);
  } finally {
    clearTimeout(timer);
  }
}

function seconds(ms: number): string {
  return `${ms / 1000} s`;
}

function shownMs(ms: Ms): string {
  return ms === null ? "past its deadline" : `${ms.toFixed(1)} ms`;
}

function percentile90(samples: readonly Ms[]): Ms {
  const sorted = samples.map((ms) => ms ?? Number.POSITIVE_INFINITY).sort((a, b) => a - b);
  const value = sorted[Math.ceil(sorted.length * 0.9) - 1];
  return value === undefined || !Number.isFinite(value) ? null : value;
}

function shapeDifferences(want: DocumentShape, got: DocumentShape, at = "doc"): string[] {
  if (want.type !== got.type) return [`${at}: a ${got.type} where a ${want.type} was`];
  const differences: string[] = [];
  const names = new Set([...Object.keys(want.attrs ?? {}), ...Object.keys(got.attrs ?? {})]);
  for (const name of [...names].sort()) {
    const before = JSON.stringify(want.attrs?.[name]) ?? "absent";
    const after = JSON.stringify(got.attrs?.[name]) ?? "absent";
    if (before !== after) differences.push(`${at}: attribute ${name} ${after} where ${before} was`);
  }
  if (want.text !== got.text) {
    differences.push(
      `${at}: text ${JSON.stringify(got.text)} where ${JSON.stringify(want.text)} was`
    );
  }
  const wantMarks = JSON.stringify(want.marks ?? []);
  const gotMarks = JSON.stringify(got.marks ?? []);
  if (wantMarks !== gotMarks) differences.push(`${at}: marks ${gotMarks} where ${wantMarks} were`);
  const wanted = want.content ?? [];
  const gotten = got.content ?? [];
  for (let index = 0; index < Math.max(wanted.length, gotten.length); index += 1) {
    const wantChild = wanted[index];
    const gotChild = gotten[index];
    if (wantChild === undefined) {
      differences.push(`${at}/${index}: a ${gotChild?.type} where nothing was`);
    } else if (gotChild === undefined) {
      differences.push(`${at}/${index}: nothing where a ${wantChild.type} was`);
    } else {
      differences.push(
        ...shapeDifferences(wantChild, gotChild, `${at}/${index}:${wantChild.type}`)
      );
    }
  }
  return differences;
}

function withoutDeepestTextBlock(
  shape: DocumentShape
): { at: string; removed: string; shape: DocumentShape } | undefined {
  let deepest: { at: string; indices: readonly number[]; removed: string } | undefined;
  const visit = (node: DocumentShape, indices: readonly number[], at: string, path: string) => {
    const content = node.content ?? [];
    if (
      indices.length > (deepest?.indices.length ?? 0) &&
      content.some(({ type }) => type === "text")
    ) {
      deepest = { at, indices, removed: path };
    }
    content.forEach((child, index) => {
      visit(child, [...indices, index], `${path}/${index}`, `${path}/${index}:${child.type}`);
    });
  };
  visit(shape, [], "doc", "doc");
  if (deepest === undefined) return undefined;
  const without = (node: DocumentShape, [index, ...below]: readonly number[]): DocumentShape => {
    const content = node.content ?? [];
    return {
      ...node,
      content:
        below.length === 0
          ? content.filter((_child, at) => at !== index)
          : content.map((child, at) => (at === index ? without(child, below) : child)),
    };
  };
  return { at: deepest.at, removed: deepest.removed, shape: without(shape, deepest.indices) };
}

function recordEditorHandles(): void {
  window.__dispatchEditorHandles = new WeakMap();
}

function recordFirstScreen(): void {
  const record: FirstScreen = {};
  window.__deepFirstScreen = record;
  const drawn = 'article[aria-label="Document"][data-document-drawn="true"]';
  const observer = new MutationObserver(() => {
    if (document.querySelector(drawn) === null) return;
    record.drawnAt = performance.now();
    observer.disconnect();
  });
  observer.observe(document, {
    attributeFilter: ["data-document-drawn"],
    attributes: true,
    childList: true,
    subtree: true,
  });
}

/**
 *
 *
 */
async function readerWithoutWrite(context: BrowserContext): Promise<() => number> {
  let answered = 0;
  await context.route("**/auth/whoami", async (route) => {
    const response = await route.fetch();
    if (!response.ok()) {
      await route.fulfill({ response });
      return;
    }
    answered += 1;
    await route.fulfill({ json: { ...(await response.json()), kind: "agent" }, response });
  });
  return () => answered;
}

async function expectHandle(editor: Locator, timeout?: number): Promise<void> {
  await expect
    .poll(
      () => editor.evaluate((dom) => window.__dispatchEditorHandles?.get(dom)?.view.dom === dom),
      { message: "the page's editor has a handle that draws it", timeout }
    )
    .toBe(true);
}

function loadTree(
  editor: Locator,
  tree: DocumentJSON
): Promise<{ ms: number; tree: DocumentJSON }> {
  return evaluateAsJsonText(
    editor,
    (dom, text) => {
      const handle = window.__dispatchEditorHandles?.get(dom);
      if (handle === undefined || handle.view.dom !== dom) {
        throw new Error("the page's editor has no handle that draws it");
      }
      const input = JSON.parse(text) as DocumentJSON;
      const started = performance.now();
      handle.setDocumentJSON(input);
      const ms = performance.now() - started;
      return JSON.stringify({ ms, tree: handle.view.state.doc.toJSON() });
    },
    tree
  );
}

function writeDocument(
  editor: Locator
): Promise<{ markdown: string; ms: number; tree: DocumentJSON }> {
  return evaluateAsJsonText(editor, (dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined || handle.view.dom !== dom) {
      throw new Error("the page's editor has no handle that draws it");
    }
    const started = performance.now();
    const markdown = handle.getMarkdown();
    const ms = performance.now() - started;
    return JSON.stringify({ markdown, ms, tree: handle.view.state.doc.toJSON() });
  });
}

function drawnBlocks(editor: Locator): Promise<Drawing> {
  return evaluateAsJsonText(editor, (dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined || handle.view.dom !== dom) {
      throw new Error("the page's editor has no handle that draws it");
    }
    const { view } = handle;
    const placed: { at: string; drawn: Node | null; parent: Node | null }[] = [];
    const visit = (node: ProseMirrorNode, start: number, parent: Node | null, at: string) => {
      node.forEach((child, offset, index) => {
        if (!child.isBlock) return;
        const position = start + offset;
        const drawn = view.nodeDOM(position);
        const where = `${at}/${index}:${child.type.name}`;
        placed.push({ at: where, drawn, parent });
        visit(child, position + 1, drawn, where);
      });
    };
    visit(view.state.doc, 0, view.dom, "doc");
    const blockElements = new Set(placed.flatMap(({ drawn }) => (drawn === null ? [] : [drawn])));
    const misplaced: string[] = [];
    for (const { at, drawn, parent } of placed) {
      if (!(drawn instanceof Element) || !drawn.isConnected || !view.dom.contains(drawn)) {
        misplaced.push(`${at}: not drawn in the editor`);
        continue;
      }
      let around = drawn.parentElement;
      while (around !== null && around !== view.dom && !blockElements.has(around)) {
        around = around.parentElement;
      }
      if (parent === null) {
        misplaced.push(`${at}: its parent block is not drawn`);
      } else if (around !== parent) {
        const name = around === null ? "no element of the editor" : `a ${around.tagName}`;
        misplaced.push(`${at}: drawn inside ${name}, not inside its parent block's element`);
      }
    }
    return JSON.stringify({ blocks: placed.length, misplaced, tree: view.state.doc.toJSON() });
  });
}

function deepestBlock(editor: Locator, placeCaret: boolean): Promise<Deepest> {
  return editor.evaluate((dom, place) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined || handle.view.dom !== dom) {
      throw new Error("the page's editor has no handle that draws it");
    }
    const { view } = handle;
    let deepest: Deepest | undefined;
    view.state.doc.descendants((node, position) => {
      if (!node.isTextblock) return true;
      const depth = view.state.doc.resolve(position).depth;
      if (deepest === undefined || depth > deepest.depth) {
        deepest = { depth, end: position + node.nodeSize - 1, text: node.textContent };
      }
      return false;
    });
    if (deepest === undefined) throw new Error("the editor's document holds no text block");
    if (place) {
      const at = view.domAtPos(deepest.end);
      const range = document.createRange();
      range.setStart(at.node, at.offset);
      range.collapse(true);
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
    }
    return deepest;
  }, placeCaret);
}

function recordTyping(editor: Locator, typed: string): Promise<void> {
  return editor.evaluate((dom, character) => {
    const count = () => (dom.textContent ?? "").split(character).length - 1;
    const before = count();
    let landed = 0;
    const record: TypingRecord = { pressed: [], shown: [] };
    window.__deepTyping = record;
    window.addEventListener(
      "keydown",
      (event) => {
        if (event.key === character) record.pressed.push(event.timeStamp);
      },
      { capture: true }
    );
    new MutationObserver(() => {
      const counted = count() - before;
      while (landed < counted) {
        const press = landed;
        landed += 1;
        requestAnimationFrame(() =>
          setTimeout(() => {
            record.shown[press] = performance.now();
          }, 0)
        );
      }
    }).observe(dom, { characterData: true, childList: true, subtree: true });
  }, typed);
}

class DeepRow {
  private readonly name: string;
  private readonly browser: Browser;
  private readonly testInfo: TestInfo;
  private readonly fixture: PmdocFixture;
  private readonly open = new Set<BrowserContext>();
  private seedKey: string | undefined;
  private firstPage: { session: Session; tree: DocumentJSON } | undefined;
  private stored: { key: string; priorityPath: string; versionPath: string } | undefined;
  private typingPage: Session | undefined;
  private readonly evidence: Evidence;

  constructor(name: string, browser: Browser, testInfo: TestInfo) {
    this.name = name;
    this.browser = browser;
    this.testInfo = testInfo;
    this.fixture = fixture(name);
    this.evidence = {
      boundsMs: {
        call: CALL_BOUND_MS,
        firstScreenP90: FIRST_SCREEN_P90_MS,
        keyToDisplayP90: KEY_TO_DISPLAY_P90_MS,
      },
      coldLoads: { firstScreenMs: Array<Ms>(SAMPLES).fill(null), p90Ms: null },
      deadlinesMs: {
        call: CALL_MS,
        close: CLOSE_MS,
        engine: ENGINE_MS,
        load: LOAD_MS,
        server: SERVER_MS,
      },
      document: name,
      failures: [],
      load: {
        differences: Array<string[] | null>(SAMPLES).fill(null),
        p90Ms: null,
        setDocumentJSONMs: Array<Ms>(SAMPLES).fill(null),
      },
      percentilesAsserted: MEASURED,
      samples: SAMPLES,
      stored: { pages: {}, priorityPath: null, versionPath: null },
      typing: {
        differences: null,
        getMarkdownMs: null,
        keyToDisplayMs: Array<Ms>(SAMPLES).fill(null),
        p90Ms: null,
        roundTrip: null,
      },
      unclosed: [],
      write: { differences: null, getMarkdownMs: null, negativeControl: null, roundTrip: null },
    };
  }

  private fail(label: string, why: string): void {
    this.evidence.failures.push(`${label}: ${why}`);
    expect.soft(why, `${this.name}, ${label}`).toBeUndefined();
  }

  private async attempt(label: string, body: () => Promise<void>): Promise<void> {
    const before = new Set(this.open);
    try {
      await body();
    } catch (error) {
      this.fail(label, error instanceof Error ? error.message : String(error));
      for (const context of [...this.open]) {
        if (!before.has(context)) await this.closeContext(context, label);
      }
    }
  }

  private async bounded<T>(ms: number, what: string, work: Promise<T>): Promise<T> {
    const answer = await within(ms, work);
    if (answer === PAST)
      throw new Error(`${what} gave no answer within its ${seconds(ms)} deadline`);
    return answer;
  }

  private server<T>(what: string, work: Promise<T>): Promise<T> {
    return this.bounded(SERVER_MS, what, work);
  }

  private engine<T>(what: string, run: (timeout: number) => T): T {
    try {
      return run(ENGINE_MS);
    } catch (error) {
      if (error instanceof Error && "code" in error && error.code === "ETIMEDOUT") {
        throw new Error(`${what} gave no answer within its ${seconds(ENGINE_MS)} deadline`);
      }
      throw error;
    }
  }

  private async openSession(
    login: "alice" | "bob",
    { cold = false, reader = false }: { cold?: boolean; reader?: boolean } = {}
  ): Promise<Session> {
    const context = await this.browser.newContext();
    this.open.add(context);
    await signIn(context, login);
    await context.addInitScript(recordEditorHandles);
    if (cold) await context.addInitScript(recordFirstScreen);
    const answeredAsReader = reader ? await readerWithoutWrite(context) : () => 0;
    const page = await context.newPage();
    const pageErrors: string[] = [];
    page.on("pageerror", (error) => {
      pageErrors.push(`${error.name}: ${error.message}`);
    });
    if (cold) {
      const cdp = await context.newCDPSession(page);
      await cdp.send("Network.setCacheDisabled", { cacheDisabled: true });
    }
    return { answeredAsReader, context, page, pageErrors };
  }

  private async closeContext(context: BrowserContext, what: string): Promise<boolean> {
    if (!this.open.delete(context)) return false;
    const closing = (async () => {
      await context.unrouteAll({ behavior: "ignoreErrors" });
      await context.close();
    })().catch((error: unknown) => {
      const line = `${this.name}: closing the context of ${what} threw ${String(error)}`;
      console.log(line);
      return line;
    });
    const answer = await within(CLOSE_MS, closing);
    if (answer === PAST) {
      const line = `${this.name}: the context of ${what} did not close within its ${seconds(CLOSE_MS)} deadline`;
      console.log(line);
      this.evidence.unclosed.push(line);
      this.fail(what, line);
      return false;
    } else if (typeof answer === "string") {
      this.fail(what, answer);
      return false;
    }
    return true;
  }

  private close(session: Session, what: string): Promise<boolean> {
    return this.closeContext(session.context, what);
  }

  private async keep(name: string, value: unknown): Promise<void> {
    const markdown = typeof value === "string";
    const path = this.testInfo.outputPath(name);
    writeFileSync(path, markdown ? value : `${JSON.stringify(value, null, 2)}\n`);
    await this.testInfo.attach(name, {
      contentType: markdown ? "text/markdown" : "application/json",
      path,
    });
  }

  private async readBack(
    markdown: string,
    tree: DocumentJSON
  ): Promise<{
    differences: string[];
    read: DocumentShape;
    roundTrip: string;
    written: DocumentShape;
  }> {
    const { markdown: roundTrip } = await this.server(
      "Dispatch's round trip of the writing",
      markdownRoundTrip({ markdown })
    );
    const [written, read] = this.engine(
      "the shapes of the written document and of the round trip's parse",
      (timeout) => engineReadBack(tree, roundTrip, timeout)
    );
    return { differences: shapeDifferences(written, read), read, roundTrip, written };
  }

  async seed(): Promise<void> {
    await this.attempt("the seed", async () => {
      await this.server("creating the project", createProject({ key: PROJECT, name: "Deep" }));
      const seeded = await this.server(
        "creating the seeded spec",
        createIssue({ project: PROJECT, spec: `${SEED_TEXT}\n`, title: SEED_TITLE })
      );
      this.seedKey = seeded.key;
    });
  }

  private async offlineSpec(seedKey: string): Promise<Session> {
    const session = await this.openSession("alice");
    const { page } = session;
    const transport = await documentTransport(page);
    await openSpec(page, seedKey, SEED_TEXT);
    await expectHandle(documentEditor(page));
    transport.hold();
    await transport.sever();
    await expect(connectedDot(page)).toHaveCount(0);
    return session;
  }

  async load(): Promise<void> {
    const loaded: { sample: number; tree: DocumentJSON }[] = [];
    for (let sample = 1; sample <= SAMPLES; sample += 1) {
      const label = `step (1), page ${sample} of ${SAMPLES}`;
      await this.attempt(label, async () => {
        if (this.seedKey === undefined) throw new Error("the seed wrote no spec to open");
        const session = await this.bounded(
          LOAD_MS,
          "the seeded spec, opened with its document socket cut,",
          this.offlineSpec(this.seedKey)
        );
        const answer = await this.bounded(
          CALL_MS,
          "setDocumentJSON",
          loadTree(documentEditor(session.page), this.fixture.pm_json)
        );
        this.evidence.load.setDocumentJSONMs[sample - 1] = answer.ms;
        expect
          .soft(answer.ms, `${this.name}, ${label}: setDocumentJSON returns within its bound (ms)`)
          .toBeLessThanOrEqual(CALL_BOUND_MS);
        loaded.push({ sample, tree: answer.tree });
        if (sample === 1) this.firstPage = { session, tree: answer.tree };
        else await this.close(session, label);
      });
    }
    this.evidence.load.p90Ms = percentile90(this.evidence.load.setDocumentJSONMs);
    if (loaded.length === 0) return;
    await this.attempt("step (1), the loaded documents' shapes", async () => {
      const [input, ...shapes] = this.engine("the shapes of the loaded documents", (timeout) =>
        engineShapes([this.fixture.pm_json, ...loaded.map(({ tree }) => tree)], timeout)
      );
      for (const [index, { sample }] of loaded.entries()) {
        const shape = shapes[index];
        const differences = shape === undefined ? ["no shape"] : shapeDifferences(input, shape);
        this.evidence.load.differences[sample - 1] = differences;
        expect
          .soft(
            differences,
            `${this.name}, step (1), page ${sample}: the editor's document holds the input's nodes in their order and nesting`
          )
          .toEqual([]);
      }
    });
  }

  async write(): Promise<void> {
    const first = this.firstPage;
    this.firstPage = undefined;
    await this.attempt("step (2)", async () => {
      if (first === undefined) {
        throw new Error("step (1)'s first page holds no loaded document, so nothing was written");
      }
      const written = await this.bounded(
        CALL_MS,
        "getMarkdown",
        writeDocument(documentEditor(first.session.page))
      ).finally(() => this.close(first.session, "step (2)"));
      this.evidence.write.getMarkdownMs = written.ms;
      expect
        .soft(written.ms, `${this.name}, step (2): getMarkdown returns within its bound (ms)`)
        .toBeLessThanOrEqual(CALL_BOUND_MS);
      await this.keep(`${this.name}-unedited.md`, written.markdown);
      const {
        differences,
        read,
        roundTrip,
        written: loaded,
      } = await this.readBack(written.markdown, first.tree);
      this.evidence.write.differences = differences;
      this.evidence.write.roundTrip = roundTrip;
      await this.keep(`${this.name}-unedited-read-back.json`, { differences, roundTrip });
      expect
        .soft(
          differences,
          `${this.name}, step (2): the round trip of the unedited writing reads as the loaded document`
        )
        .toEqual([]);
      const control = withoutDeepestTextBlock(read);
      if (control === undefined) {
        throw new Error("the round trip's parse holds no text block for the negative control");
      }
      const missing = shapeDifferences(loaded, control.shape);
      this.evidence.write.negativeControl = { differences: missing, removed: control.removed };
      const at = `${this.name}, step (2), the negative control`;
      expect
        .soft(
          missing,
          `${at}: the read-back without ${control.removed} differs from the loaded document`
        )
        .not.toEqual([]);
      expect
        .soft(
          missing.filter((line) => line.startsWith(`${control.at}:`)),
          `${at}: a difference names ${control.removed}, the text block removed`
        )
        .not.toEqual([]);
    });
  }

  async store(): Promise<void> {
    await this.attempt("step (3), storing the document", async () => {
      const issue = await this.server(
        "storing the corpus file as an issue's spec",
        createIssue({ project: PROJECT, spec: this.fixture.markdown, title: this.name })
      );
      const [stored, storable] = await Promise.all([
        this.server("reading the stored spec back", getArtifactText(issue.primary_artifact_id)),
        this.server(
          "Dispatch's round trip of the corpus file",
          markdownRoundTrip({ markdown: this.fixture.markdown })
        ),
      ]);
      expect
        .soft(
          stored.markdown,
          `${this.name}, step (3): the stored spec reads back as the text Dispatch stores for the corpus file`
        )
        .toBe(storable.markdown);
      const [version, { slug }, priority] = await Promise.all([
        this.server(
          "naming a version of the spec",
          createNamedVersion(issue.primary_artifact_id, "The deep document as stored")
        ),
        this.server("reading the spec's address", getArtifact(issue.primary_artifact_id)),
        this.server(
          "writing a priority whose description is the corpus file",
          createPriority({ description: this.fixture.markdown, owner: "alice", title: this.name })
        ),
      ]);
      this.stored = {
        key: issue.key,
        priorityPath: `/priorities/${priority.id}`,
        versionPath: `/issues/${issue.key}/artifacts/${slug}?v=${version.number}`,
      };
      this.evidence.stored.versionPath = this.stored.versionPath;
      this.evidence.stored.priorityPath = this.stored.priorityPath;
    });
    const stored = this.stored;
    const drawn: { drawing: Drawing; kind: StoredPage; label: string }[] = [];
    let readerClosed = false;
    for (const kind of ["version", "description"] as const) {
      const label =
        kind === "version"
          ? "step (3), the numbered version's page"
          : "step (3), the priority reader";
      await this.attempt(label, async () => {
        if (stored === undefined) throw new Error("step (3) stored no document to open");
        const path = kind === "version" ? stored.versionPath : stored.priorityPath;
        const { drawing, closed } = await this.storedPage(label, kind, path);
        if (drawing !== undefined) drawn.push({ drawing, kind, label });
        if (kind === "description") readerClosed = closed;
      });
    }
    if (readerClosed && stored !== undefined) {
      const writer = "step (3), the priority writer";
      await this.attempt(writer, async () => {
        const drawing = await this.priorityDrawing(writer, stored.priorityPath);
        drawn.push({ drawing, kind: "description", label: writer });
      });
    }
    if (drawn.length === 0) return;
    await this.attempt("step (3), the drawn documents' shapes", async () => {
      const [want, ...shapes] = this.engine(
        "the shapes of the fixture and the drawn documents",
        (timeout) =>
          engineShapes([this.fixture.pm_json, ...drawn.map(({ drawing }) => drawing.tree)], timeout)
      );
      for (const [index, { drawing, kind, label }] of drawn.entries()) {
        const shape = shapes[index];
        const differences = shape === undefined ? ["no shape"] : shapeDifferences(want, shape);
        this.evidence.stored.pages[kind] = {
          blocks: drawing.blocks,
          differences,
          misplaced: drawing.misplaced,
        };
        expect
          .soft(differences, `${this.name}, ${label}: the drawn document has the fixture's shape`)
          .toEqual([]);
      }
    });
  }

  private async storedPage(
    label: string,
    kind: StoredPage,
    path: string
  ): Promise<{ drawing: Drawing | undefined; closed: boolean }> {
    const session = await this.bounded(
      LOAD_MS,
      "a reader's context",
      this.openSession("bob", { reader: true })
    );
    const { page } = session;
    const editor =
      kind === "version"
        ? page.getByTestId("version-view").getByRole("textbox", { name: "Document editor" })
        : page.getByRole("textbox", { exact: true, name: "Description" });
    const refusals = kind === "version" ? VERSION_REFUSALS : DESCRIPTION_REFUSALS;
    const failures: (readonly [string, Locator])[] = [
      ["the error boundary", page.getByTestId("error-boundary")],
      ...refusals.map((line) => [line, page.getByText(line)] as const),
    ];
    const states: (readonly [string, Locator])[] = [...failures, ["drawn", editor]];
    let drawing: Drawing | undefined;
    let closed: boolean;
    try {
      const shown = await this.bounded(
        LOAD_MS,
        `the load of ${path}`,
        (async () => {
          await page.goto(path);
          const any = states.map(([, locator]) => locator).reduce((one, other) => one.or(other));
          await expect(any.first()).toBeVisible({ timeout: LOAD_MS });
          return settledState(`the page at ${path}`, states);
        })()
      );
      if (shown !== "drawn") throw new Error(`${path} drew "${shown}" in place of the document`);
      const at = `${this.name}, ${label}`;
      expect.soft(session.pageErrors, `${at}: the page throws no error`).toEqual([]);
      expect
        .soft(session.answeredAsReader(), `${at}: the page reads its reader as no person`)
        .toBeGreaterThan(0);
      await this.bounded(
        CALL_MS,
        "the page's render-error and read-only checks",
        (async () => {
          for (const [name, locator] of failures) {
            await expect.soft(locator, `${at}: no ${name}`).toHaveCount(0, { timeout: CALL_MS });
          }
          for (const line of FALLBACK_LINES) {
            await expect
              .soft(page.getByText(line), `${at}: no "${line}"`)
              .toHaveCount(0, { timeout: CALL_MS });
          }
          if (kind === "description") {
            await expect.soft(editor, `${at}: the description takes no edit`).not.toBeEditable({
              timeout: CALL_MS,
            });
            await expect
              .soft(editor, `${at}: the description says it is read-only`)
              .toHaveAttribute("aria-readonly", "true", { timeout: CALL_MS });
          } else {
            await expect
              .soft(editor, `${at}: the editor takes no edit`)
              .toHaveAttribute("contenteditable", "false", { timeout: CALL_MS });
          }
        })()
      );
      if (kind === "description") {
        const wanted = shapeOf(this.fixture.pm_json);
        await expect
          .poll(
            async () => drawnDifferences("the priority preview", wanted, await drawnShape(editor)),
            { message: `${at}: all blocks are drawn inside their parent blocks`, timeout: CALL_MS }
          )
          .toEqual([]);
      } else {
        await this.bounded(CALL_MS, "the editor's handle", expectHandle(editor, CALL_MS));
        drawing = await this.bounded(
          CALL_MS,
          "the reading of each drawn block",
          drawnBlocks(editor)
        );
        expect
          .soft(drawing.misplaced, `${at}: each block is drawn inside its parent block's element`)
          .toEqual([]);
      }
    } finally {
      closed = await this.close(session, label);
    }
    return { drawing, closed };
  }

  private async priorityDrawing(label: string, path: string): Promise<Drawing> {
    const session = await this.bounded(
      LOAD_MS,
      "the priority writer's context",
      this.openSession("alice")
    );
    const { page } = session;
    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    try {
      await page.goto(path, { timeout: LOAD_MS });
      await focusEditable(editor, CALL_MS);
      await expectHandle(editor, CALL_MS);
      const drawing = await this.bounded(
        CALL_MS,
        "the reading of each drawn block in the priority editor",
        drawnBlocks(editor)
      );
      const at = `${this.name}, ${label}`;
      expect.soft(session.pageErrors, `${at}: the editor throws no error`).toEqual([]);
      expect
        .soft(drawing.misplaced, `${at}: each block is drawn inside its parent block's element`)
        .toEqual([]);
      return drawing;
    } finally {
      await this.close(session, label);
    }
  }

  async coldLoads(): Promise<void> {
    const stored = this.stored;
    for (let sample = 1; sample <= SAMPLES; sample += 1) {
      const label = `step (4), cold load ${sample} of ${SAMPLES}`;
      await this.attempt(label, async () => {
        if (stored === undefined) throw new Error("step (3) stored no document page to load");
        const path = `/issues/${stored.key}/spec`;
        const session = await this.bounded(
          LOAD_MS,
          "a cold load's context",
          this.openSession("alice", { cold: true })
        );
        const { page } = session;
        await this.bounded(
          LOAD_MS,
          `the cold load of ${path} to its drawn mark`,
          (async () => {
            await page.goto(path, { waitUntil: "commit" });
            await page.waitForFunction(
              () => window.__deepFirstScreen?.drawnAt !== undefined,
              undefined,
              { timeout: LOAD_MS }
            );
          })()
        );
        const reading = page.evaluate(() => window.__deepFirstScreen?.drawnAt ?? null);
        const drawnAt = await this.bounded(CALL_MS, "the first screen's record", reading);
        this.evidence.coldLoads.firstScreenMs[sample - 1] = drawnAt;
        expect
          .soft(session.pageErrors, `${this.name}, ${label}: the page throws no error`)
          .toEqual([]);
        if (sample === SAMPLES) this.typingPage = session;
        else await this.close(session, label);
      });
    }
    const p90 = percentile90(this.evidence.coldLoads.firstScreenMs);
    this.evidence.coldLoads.p90Ms = p90;
    if (MEASURED) {
      expect
        .soft(
          p90 ?? Number.POSITIVE_INFINITY,
          `${this.name}, step (4): the 90th percentile of the first screen (ms) over ${SAMPLES} cold loads`
        )
        .toBeLessThanOrEqual(FIRST_SCREEN_P90_MS);
    }
  }

  async typing(): Promise<void> {
    const session = this.typingPage;
    this.typingPage = undefined;
    await this.attempt("step (5)", async () => {
      if (session === undefined) {
        throw new Error(
          "no cold load of step (4) drew the document, so there is no page to type in"
        );
      }
      const { page } = session;
      const editor = documentEditor(page);
      const written = await (async () => {
        await this.bounded(
          LOAD_MS,
          "the document socket's connection",
          expect(connectedDot(page)).toHaveText("connected", { timeout: LOAD_MS })
        );
        await this.bounded(CALL_MS, "the editor's handle", expectHandle(editor, CALL_MS));
        await this.bounded(CALL_MS, "the editor's focus", editor.focus());
        const deepest = await this.bounded(
          CALL_MS,
          "the caret's placing at the end of the deepest text block",
          deepestBlock(editor, true)
        );
        await this.bounded(
          CALL_MS,
          "the editor's taking the caret",
          expect
            .poll(
              () =>
                editor.evaluate((dom) => {
                  const selection = window.__dispatchEditorHandles?.get(dom)?.view.state.selection;
                  return selection === undefined || !selection.empty ? null : selection.from;
                }),
              { message: "the caret at the end of the deepest text block", timeout: CALL_MS }
            )
            .toBe(deepest.end)
        );
        await this.bounded(CALL_MS, "the typing recorder", recordTyping(editor, TYPED));
        for (let press = 1; press <= SAMPLES; press += 1) {
          await this.bounded(CALL_MS, `press ${press}`, page.keyboard.press(TYPED));
          await this.bounded(
            CALL_MS,
            `the display of press ${press}`,
            page.waitForFunction(
              (index) => window.__deepTyping?.shown[index] !== undefined,
              press - 1,
              { polling: "raf", timeout: CALL_MS }
            )
          );
        }
        const record = await this.bounded(
          CALL_MS,
          "the typing record",
          evaluateAsJsonText<TypingRecord | null>(editor, () =>
            JSON.stringify(window.__deepTyping ?? null)
          )
        );
        for (let press = 0; press < SAMPLES; press += 1) {
          const pressed = record?.pressed[press];
          const shown = record?.shown[press];
          this.evidence.typing.keyToDisplayMs[press] =
            typeof pressed === "number" && typeof shown === "number" ? shown - pressed : null;
        }
        await this.bounded(
          CALL_MS,
          "the deepest text block's holding every typed character",
          expect
            .poll(() => deepestBlock(editor, false).then(({ text }) => text), { timeout: CALL_MS })
            .toMatch(new RegExp(`${TYPED}{${SAMPLES}}$`))
        );
        return this.bounded(CALL_MS, "getMarkdown after the typing", writeDocument(editor));
      })().finally(() => this.close(session, "step (5)"));
      this.evidence.typing.getMarkdownMs = written.ms;
      expect
        .soft(written.ms, `${this.name}, step (5): getMarkdown returns within its bound (ms)`)
        .toBeLessThanOrEqual(CALL_BOUND_MS);
      await this.keep(`${this.name}-edited.md`, written.markdown);
      const { differences, roundTrip } = await this.readBack(written.markdown, written.tree);
      this.evidence.typing.differences = differences;
      this.evidence.typing.roundTrip = roundTrip;
      await this.keep(`${this.name}-edited-read-back.json`, { differences, roundTrip });
      expect
        .soft(
          differences,
          `${this.name}, step (5): the round trip of the edited writing reads as the edited document`
        )
        .toEqual([]);
    });
    const p90 = percentile90(this.evidence.typing.keyToDisplayMs);
    this.evidence.typing.p90Ms = p90;
    if (MEASURED) {
      expect
        .soft(
          p90 ?? Number.POSITIVE_INFINITY,
          `${this.name}, step (5): the 90th percentile of a press to its display (ms) over ${SAMPLES} presses`
        )
        .toBeLessThanOrEqual(KEY_TO_DISPLAY_P90_MS);
    }
  }

  async finish(): Promise<void> {
    for (const context of [...this.open]) await this.closeContext(context, "a step left open");
    const recorded = MEASURED ? "asserted" : `recorded, asserted from ${MEASURED_SAMPLES} samples`;
    this.testInfo.annotations.push(
      {
        description: `${this.name}: ${shownMs(this.evidence.load.p90Ms)} over ${SAMPLES} calls`,
        type: "setDocumentJSON p90",
      },
      {
        description: `${this.name}: ${shownMs(this.evidence.coldLoads.p90Ms)} over ${SAMPLES} cold loads, ${recorded}`,
        type: "first-screen p90",
      },
      {
        description: `${this.name}: ${shownMs(this.evidence.typing.p90Ms)} over ${SAMPLES} presses, ${recorded}`,
        type: "key-to-display p90",
      }
    );
    await this.keep(`${this.name}-samples.json`, this.evidence);
  }
}

for (const name of DOCUMENTS) {
  // SLOW(>=2s): DISPATCH_E2E_DEEP_SAMPLES fresh pages, cold loads and presses over a deep
  test(`${name}: the live editor loads and writes it, its stored pages draw it, and a cold load draws it and takes typing`, async ({
    browser,
  }, testInfo) => {
    test.setTimeout(ROW_BUDGET_MS);
    const row = new DeepRow(name, browser, testInfo);
    try {
      await test.step("the seed", () => row.seed());
      await test.step("(1) setDocumentJSON in fresh pages", () => row.load());
      await test.step("(2) getMarkdown before an edit, and its read-back", () => row.write());
      await test.step("(3) the stored version's and priority's pages", () => row.store());
      await test.step("(4) cold loads of the spec page", () => row.coldLoads());
      await test.step("(5) typing, and the edited writing's read-back", () => row.typing());
    } finally {
      await row.finish();
    }
  });
}
