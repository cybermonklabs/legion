import { execFileSync, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { createRequire } from "node:module";
import { join, relative, resolve, sep } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import {
  type CDPSession,
  type ElementHandle,
  expect,
  type Locator,
  type Page,
  type TestInfo,
} from "@playwright/test";
import type { Plugin } from "vite";
import { BATCH_WINDOW_MS } from "../web/src/api/event-feed";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import type {} from "../web/src/features/doc/editor";
import { baseUrl, createPriority, listPriorities, patchPriority } from "./api";
import { documentEditor, placeCaretIn, selectTextIn } from "./editor";
import type { DispatchProcess } from "./harness-processes";
import { watchFrameTexts } from "./live-socket-watch";
import { pauseClock } from "./page-clock";
import {
  attachPriorityConsumer,
  CONSUMER_EFFECTS,
  CONSUMER_RECEIPT,
  type ConsumerInput,
  type ConsumptionRecord,
  consumerProps,
  deliveryRecords,
  isConsumption,
  isReceipt,
  observePriorityDelivery,
  PAGE_CONSUMPTION,
  PRIORITY_WRITE_ANSWER,
  type ReceiptRecord,
  sameInput,
  savePathCalls,
} from "./priority-delivery";
import { sql } from "./psql";
import { type DocumentShape, engineReadBack } from "./read-back";
import { spendPageClock } from "./round-trips";

export const HTML_FLOW_MAIN = "2a5eadb3a7f3ad2ebe366222dd3cd577d55c2e9b";
export const SAVE_WAIT = 600;
/** Yjs's UndoManager default `captureTimeout`, which the editor's shared Undo manager keeps. */
const YJS_CAPTURE_TIMEOUT_MS = 500;
export const UNREADABLE = "Dispatch cannot read this description as markdown";

export interface HtmlFlowArtifactBinding {
  commit: string;
  binarySha256: string;
  indexSha256: string;
  assetsSha256: string;
  rendererVersion: number;
  displayTreeVersion: number;
}
export interface HtmlFlowReleaseBinding {
  nativePrerequisiteMerge: string;
  uiRepairCommit: string;
  repair: HtmlFlowArtifactBinding;
  predecessor: HtmlFlowArtifactBinding & { releaseTag: string };
}
export function readHtmlFlowReleaseBinding(): HtmlFlowReleaseBinding | undefined {
  const path = process.env.DISPATCH_E2E_HTML_FLOW_BUILD_BINDING;
  return path === undefined || path === ""
    ? undefined
    : (JSON.parse(readFileSync(path, "utf8")) as HtmlFlowReleaseBinding);
}

export interface ServiceText {
  markdown: string;
  markdown_tree?: unknown;
  token?: string;
  version?: number;
  unsettled?: boolean;
  blocks?: { id: string; type: string; from: number; to: number; embedding?: string }[];
}

export interface DurableRenderWitness {
  number: number;
  rendererVersion: number;
  markdown: string;
  documentToken: string | null;
  headVersion: number | null;
  updateRow: string | null;
}

export async function recordRenderingWitness(
  page: Page,
  id: string,
  version: number,
  text: ServiceText,
  evidence: FlowEvidence,
  when: string
): Promise<DurableRenderWitness> {
  const artifact = id.replaceAll("'", "''");
  expect(Number.isInteger(version) && version > 0).toBe(true);
  const durable: DurableRenderWitness = JSON.parse(
    await sql(`
    select jsonb_build_object(
      'number', number, 'rendererVersion', renderer_version, 'markdown', markdown,
      'documentToken', document_token, 'headVersion', head_version, 'updateRow', doc_update_row)
    from artifact_versions where artifact_id = '${artifact}'::uuid and number = ${version}
  `)
  );
  expect(durable.number).toBe(version);
  expect(Number.isInteger(durable.rendererVersion) && durable.rendererVersion > 0).toBe(true);
  expect(durable.markdown).toBe(text.markdown);
  const sum = createHash("sha256").update(text.markdown).digest("hex");
  let display: { mode: number; version: number; tree: unknown }[] = [];
  if (text.markdown_tree !== undefined) {
    await expect
      .poll(
        async () => {
          display = JSON.parse(
            await sql(`
        select coalesce(jsonb_agg(jsonb_build_object(
          'mode', mode, 'version', version, 'tree', convert_from(tree, 'UTF8')::jsonb)
          order by mode, version), '[]'::jsonb)
        from text_trees where sum = decode('${sum}', 'hex')
      `)
          );
          return display.some((row) => row.mode === 0);
        },
        {
          message:
            "the actual document display read never recorded its independent display version",
        }
      )
      .toBe(true);
    expect(display.filter((row) => row.mode === 0).map((row) => row.tree)).toContainEqual(
      text.markdown_tree
    );
  }
  const health = await page.request.get("/healthz");
  expect(health.status()).toBe(200);
  const runtime = (await health.json()) as { commit?: string };
  const registered = JSON.parse(
    await sql(`
    select coalesce(jsonb_agg(jsonb_build_object(
      'instance', instance, 'commit', commit, 'dashboardBuild', dashboard_build,
      'heartbeatAt', heartbeat_at) order by instance), '[]'::jsonb) from server_processes
  `)
  );
  const binding = readHtmlFlowReleaseBinding();
  const expected =
    runtime.commit === HTML_FLOW_MAIN
      ? { rendererVersion: 9, displayTreeVersion: 8 }
      : binding === undefined
        ? undefined
        : runtime.commit === binding.repair.commit
          ? binding.repair
          : runtime.commit === binding.predecessor.commit
            ? binding.predecessor
            : undefined;
  if (expected !== undefined) {
    expect(Number.isInteger(expected.rendererVersion) && expected.rendererVersion > 0).toBe(true);
    if (runtime.commit === HTML_FLOW_MAIN)
      expect(durable.rendererVersion).toBe(expected.rendererVersion);
    expect(Number.isInteger(expected.displayTreeVersion) && expected.displayTreeVersion > 0).toBe(
      true
    );
    if (text.markdown_tree !== undefined) {
      expect(
        display
          .filter((row) => row.mode === 0 && row.version === expected.displayTreeVersion)
          .map((row) => row.tree),
        "the read must have a cache entry under this serving build's independent display version"
      ).toContainEqual(text.markdown_tree);
    }
  }
  let nativeAncestry: { merge: string; contains: boolean } | undefined;
  if (binding !== undefined) {
    expect(binding.nativePrerequisiteMerge).toMatch(/^[0-9a-f]{40}$/);
    expect(runtime.commit).toMatch(/^[0-9a-f]{40}$/);
    const ancestor = spawnSync(
      "git",
      ["merge-base", "--is-ancestor", binding.nativePrerequisiteMerge, runtime.commit!],
      {
        cwd: fileURLToPath(new URL("../../../", import.meta.url)),
        encoding: "utf8",
      }
    );
    expect(
      [0, 1],
      "the runner needs ancestry-complete source for the recorded native merge"
    ).toContain(ancestor.status);
    if (runtime.commit !== HTML_FLOW_MAIN)
      expect(
        ancestor.status,
        "the repair's actual serving producer contains its native prerequisite merge"
      ).toBe(0);
    nativeAncestry = { merge: binding.nativePrerequisiteMerge, contains: ancestor.status === 0 };
  }
  evidence.add(when, {
    caller:
      "current /text with blocks and Dispatch-Trees, durable artifact_versions and text_trees",
    durable,
    displayVersions: display.map(({ mode, version }) => ({ mode, version })),
    currentServingBuild: runtime,
    registeredProcesses: registered,
    boundRendererVersion: expected?.rendererVersion,
    boundDisplayTreeVersion: expected?.displayTreeVersion,
    nativeAncestry: nativeAncestry ?? {
      verified: false,
      reason:
        "No approved native-prerequisite binding was supplied; ancestry remains an integration-owner obligation.",
    },
  });
  return durable;
}
export const sources = {
  reported: readFileSync(new URL("./fixtures/html-block-in-an-item.md", import.meta.url), "utf8"),
  six: readFileSync(
    new URL("./fixtures/html-flow-kind-6-before-sublist.md", import.meta.url),
    "utf8"
  ),
  seven: readFileSync(
    new URL("./fixtures/html-flow-kind-7-before-sublist.md", import.meta.url),
    "utf8"
  ),
  last: readFileSync(
    new URL("./fixtures/html-flow-kind-7-last-in-item.md", import.meta.url),
    "utf8"
  ),
  minimal: readFileSync(new URL("./fixtures/html-flow-minimal-item.md", import.meta.url), "utf8"),
  holders: readFileSync(
    new URL("./fixtures/html-flow-holder-correspondence.md", import.meta.url),
    "utf8"
  ),
  nonOpening: readFileSync(
    new URL("./fixtures/html-flow-non-opening-line.md", import.meta.url),
    "utf8"
  ),
  inline: readFileSync(
    new URL("./fixtures/html-inline-multiline-controls.md", import.meta.url),
    "utf8"
  ),
  kinds: readFileSync(new URL("./fixtures/html-flow-remaining-kinds.md", import.meta.url), "utf8"),
  words: readFileSync(new URL("./fixtures/html-flow-word-paste.md", import.meta.url), "utf8"),
  wordsHTML: readFileSync(new URL("./fixtures/html-flow-word-paste.html", import.meta.url), "utf8"),
  readable: readFileSync(new URL("./fixtures/html-flow-peer-readable.md", import.meta.url), "utf8"),
  unreadable: readFileSync(
    new URL("./fixtures/html-flow-peer-unreadable.md", import.meta.url),
    "utf8"
  ),
  plain: readFileSync(new URL("./fixtures/html-flow-plain.md", import.meta.url), "utf8"),
  siblings: readFileSync(new URL("./fixtures/html-flow-siblings.md", import.meta.url), "utf8"),
  single: readFileSync(
    new URL("./fixtures/html-flow-single-line-controls.md", import.meta.url),
    "utf8"
  ),
  inlineReaders: readFileSync(
    new URL("./fixtures/html-flow-inline-and-reader-controls.md", import.meta.url),
    "utf8"
  ),
  unknownHTML: readFileSync(
    new URL("./fixtures/html-flow-non-opening-line.html", import.meta.url),
    "utf8"
  ),
  whitespaceHTML: readFileSync(
    new URL("./fixtures/html-flow-leading-whitespace.html", import.meta.url),
    "utf8"
  ),
  sinkSix: readFileSync(new URL("./fixtures/html-flow-sink-kind-6.md", import.meta.url), "utf8"),
  sinkSeven: readFileSync(new URL("./fixtures/html-flow-sink-kind-7.md", import.meta.url), "utf8"),
  matrix: readFileSync(
    new URL("./fixtures/html-flow-kind-holder-matrix.md", import.meta.url),
    "utf8"
  ),
  tasks: readFileSync(new URL("./fixtures/html-flow-task-holders.md", import.meta.url), "utf8"),
} as const;

export interface FlowFixture {
  key: "reported" | "six" | "seven" | "last" | "minimal";
  html: string;
  depth: number;
  child?: string;
}
export const flowFixtures = [
  { key: "reported", html: "<pre>\ncode\n</pre>", depth: 2 },
  { key: "six", html: "<div>\nblock six\n</div>", depth: 1, child: "child six" },
  { key: "seven", html: "<custom>\nblock seven\n</custom>", depth: 1, child: "child seven" },
  { key: "last", html: "<custom>\nlast seven\n</custom>", depth: 1 },
  { key: "minimal", html: "<pre>\ncode\n</pre>", depth: 1 },
] as const;
export type FlowSnapshot = {
  doc: DocumentJSON;
  markdown: string;
  composing: boolean;
  from: number;
  to: number;
  marks: unknown;
  effectiveMarks: unknown;
};
export type FlowEvent = { at: number; kind: string; [name: string]: unknown };

export class FlowEvidence {
  readonly events: FlowEvent[] = [];
  constructor(
    readonly page: Page,
    readonly info: TestInfo,
    readonly name: string
  ) {
    void page.exposeFunction("__htmlFlowRecord", (event: Record<string, unknown>) =>
      this.add("editor observation", event)
    );
    page.on("websocket", (socket) => {
      if (!socket.url().includes("/ws/doc/")) return;
      const record =
        (direction: "framesent" | "framereceived") =>
        ({ payload }: { payload: string | Buffer }) =>
          this.add(direction, {
            url: socket.url(),
            frame: typeof payload === "string" ? payload : payload.toString("base64"),
          });
      socket.on("framesent", record("framesent"));
      socket.on("framereceived", record("framereceived"));
    });
  }
  add(kind: string, value: Record<string, unknown> = {}): void {
    this.events.push({
      ...value,
      pageAt: value.at,
      at: Date.now(),
      kind: typeof value.kind === "string" ? value.kind : kind,
    });
  }
  async capture(editor: Locator, when: string): Promise<FlowSnapshot> {
    const state = await flowEditorSnapshot(editor);
    this.add(when, { ...state, chrome: await accessChrome(editor) });
    return state;
  }
  async finish(): Promise<void> {
    const timeline = this.info.outputPath(`${this.name}-timeline.json`);
    writeFileSync(timeline, JSON.stringify(this.events, null, 2));
    await this.info.attach(`${this.name} timeline`, {
      path: timeline,
      contentType: "application/json",
    });
    if (!this.page.isClosed()) {
      const screenshot = this.info.outputPath(`${this.name}-result.png`);
      await this.page.screenshot({ path: screenshot, fullPage: true });
      await this.info.attach(`${this.name} page`, { path: screenshot, contentType: "image/png" });
    }
  }
}

export async function preparePage(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.__dispatchEditorHandles = new WeakMap();
  });
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.setViewportSize({ width: 1440, height: 900 });
}

export async function heldEditor(editor: Locator): Promise<void> {
  await expect(editor).toBeVisible();
  await expect
    .poll(() => editor.evaluate((root) => window.__dispatchEditorHandles?.has(root)))
    .toBe(true);
}

/** Yjs joins every change made within its capture window of the last, by `Date.now`, into one
 *  Undo step, and a paused page clock holds `Date.now` still. Without spending that window a paste
 *  and the edit after it would be undone together, where a person's later edit is its own step.
 *  It fires the page's timers due inside the window, so no row calls it with a save held armed. */
export async function closeUndoCapture(page: Page): Promise<void> {
  await page.clock.runFor(YJS_CAPTURE_TIMEOUT_MS);
}

export function flowEditorSnapshot(editor: Locator): Promise<FlowSnapshot> {
  return editor.evaluate((root) => {
    const handle = window.__dispatchEditorHandles?.get(root);
    if (!handle) throw new Error("the real editor has no test handle");
    const state = handle.view.state;
    const before = state.doc.toJSON();
    const markdown = handle.getMarkdown();
    if (
      handle.view.state !== state ||
      JSON.stringify(handle.view.state.doc.toJSON()) !== JSON.stringify(before)
    ) {
      throw new Error(
        "serialization changed the live document, its identities or its history state"
      );
    }
    return {
      doc: before as DocumentJSON,
      markdown,
      composing: handle.view.composing,
      from: state.selection.from,
      to: state.selection.to,
      marks: state.storedMarks?.map((mark) => mark.toJSON()) ?? null,
      effectiveMarks: (state.storedMarks ?? state.selection.$from.marks()).map((mark) =>
        mark.toJSON()
      ),
    };
  });
}

export async function accessChrome(editor: Locator) {
  return editor.evaluate((root) => {
    const shell = root.closest("[data-read-only]");
    const described = root.getAttribute("aria-describedby");
    return {
      readOnly: shell?.getAttribute("data-read-only"),
      ariaReadOnly: root.getAttribute("aria-readonly"),
      describedBy: described,
      notice: described ? document.getElementById(described)?.textContent : null,
      editable: root.getAttribute("contenteditable"),
      picker: [...document.querySelectorAll('[role="listbox"]')].map((node) => ({
        label: node.getAttribute("aria-label"),
        text: node.textContent,
      })),
    };
  });
}

export async function nativePaste(
  page: Page,
  editor: Locator,
  text: string,
  html?: string
): Promise<void> {
  await editor.focus();
  await page.evaluate(
    async ({ text, html }) => {
      if (html === undefined) await navigator.clipboard.writeText(text);
      else
        await navigator.clipboard.write([
          new ClipboardItem({
            "text/plain": new Blob([text], { type: "text/plain" }),
            "text/html": new Blob([html], { type: "text/html" }),
          }),
        ]);
    },
    { text, html }
  );
  await page.keyboard.press("ControlOrMeta+v");
}

export async function selectHTML(editor: Locator, value: string, occurrence = 0): Promise<void> {
  await editor.focus();
  await editor.evaluate(
    (root, { value, occurrence }) => {
      const handle = window.__dispatchEditorHandles?.get(root);
      if (!handle) throw new Error("the real editor has no test handle");
      const { view } = handle;
      let found: number | undefined;
      let seen = 0;
      view.state.doc.descendants((node, pos) => {
        if (node.type.name === "html" && node.attrs.value === value && seen++ === occurrence)
          found = pos;
      });
      if (found === undefined) throw new Error(`HTML occurrence ${occurrence} not found: ${value}`);
      // The page holds the editor's own Selection class; this file bundles no editor stack.
      const Selection = view.state.selection.constructor as unknown as {
        near(
          position: typeof view.state.selection.$from,
          bias?: number
        ): typeof view.state.selection;
      };
      view.dispatch(view.state.tr.setSelection(Selection.near(view.state.doc.resolve(found), 1)));
    },
    { value, occurrence }
  );
  await expect.poll(async () => (await flowEditorSnapshot(editor)).from).toBeGreaterThan(0);
}

export async function setItemSpread(
  editor: Locator,
  value: string,
  spread: boolean
): Promise<void> {
  await editor.evaluate(
    (root, { value, spread }) => {
      const handle = window.__dispatchEditorHandles?.get(root);
      if (!handle) throw new Error("the real editor has no test handle");
      const { view } = handle;
      let at: number | undefined;
      view.state.doc.descendants((node, pos) => {
        if (node.type.name !== "html" || node.attrs.value !== value) return;
        const resolved = view.state.doc.resolve(pos);
        for (let depth = resolved.depth; depth > 0; depth--) {
          if (resolved.node(depth).type.name === "list_item") {
            at = resolved.before(depth);
            break;
          }
        }
      });
      if (at === undefined) throw new Error("flow paragraph has no semantic item");
      const item = view.state.doc.nodeAt(at);
      if (!item) throw new Error("flow item disappeared");
      view.dispatch(view.state.tr.setNodeMarkup(at, undefined, { ...item.attrs, spread }));
    },
    { value, spread }
  );
}

export type HtmlOccurrence = {
  path: number[];
  holder: string[];
  depth: number;
  value: string;
  only: boolean;
  before: DocumentJSON[];
  after: DocumentJSON[];
  spread?: unknown;
};
export function occurrences(doc: DocumentJSON): HtmlOccurrence[] {
  const result: HtmlOccurrence[] = [];
  const visit = (
    node: DocumentJSON,
    path: number[],
    holders: string[],
    depth: number,
    item?: DocumentJSON
  ) => {
    const owner = [
      ...holders,
      `${node.type}:${String(node.attrs?.identifier ?? node.attrs?.blockId ?? "")}`,
    ];
    const children = node.content ?? [];
    children.forEach((child, index) => {
      if (child.type === "html")
        result.push({
          path: [...path, index],
          holder: holders,
          depth,
          value: String(child.attrs?.value),
          only: children.length === 1,
          before: children.slice(0, index),
          after: children.slice(index + 1),
          spread: item?.attrs?.spread,
        });
      else
        visit(
          child,
          [...path, index],
          owner,
          depth + (child.type === "list_item" ? 1 : 0),
          child.type === "list_item" ? child : item
        );
    });
  };
  visit(doc, [], [], 0);
  return result;
}

export function htmlParagraph(
  doc: DocumentJSON,
  occurrence: HtmlOccurrence | undefined
): DocumentJSON {
  if (occurrence === undefined) throw new Error("the HTML occurrence disappeared");
  let paragraph = doc;
  for (const index of occurrence.path.slice(0, -1)) {
    const child = paragraph.content?.[index];
    if (child === undefined) throw new Error("the HTML paragraph disappeared");
    paragraph = child;
  }
  return paragraph;
}

export function withoutBlockIds(node: DocumentJSON): DocumentJSON {
  const attrs = { ...node.attrs };
  if (
    ![
      "callout",
      "ask",
      "requirement",
      "plan_task",
      "check",
      "decision",
      "reading",
      "plan_role",
      "footnote_definition",
    ].includes(node.type)
  )
    delete attrs.blockId;
  return {
    ...node,
    ...(node.attrs === undefined ? {} : { attrs }),
    ...(node.content === undefined ? {} : { content: node.content.map(withoutBlockIds) }),
  };
}

export function expectFlow(doc: DocumentJSON, fixture: FlowFixture, words?: string): void {
  const html = occurrences(doc).filter((one) => one.value === fixture.html);
  expect(html).toHaveLength(1);
  expect(html[0]?.only, "HTML must occupy its original ordinary paragraph alone").toBe(true);
  expect(html[0]?.depth).toBe(fixture.depth);
  if (words !== undefined) {
    const path = html[0]?.path.slice(0, -2) ?? [];
    let holder = doc;
    for (const index of path) holder = holder.content?.[index] ?? { type: "missing" };
    const index = html[0]?.path.at(-2) ?? -1;
    const previous = holder.content?.[index - 1];
    expect(previous?.type).toBe("paragraph");
    expect((previous?.content ?? []).map((part) => part.text ?? "").join("")).toBe(words);
  }
  if (fixture.child !== undefined) {
    const path = html[0]?.path.slice(0, -2) ?? [];
    let holder = doc;
    for (const index of path) holder = holder.content?.[index] ?? { type: "missing" };
    const child = fixture.child;
    expect(
      holder.content?.some(
        (node) => node.type === "bullet_list" && JSON.stringify(node).includes(child)
      )
    ).toBe(true);
  }
}

export type WriterReadings = {
  headless: string;
  liveReading: DocumentJSON;
  headlessReading: DocumentJSON;
};

export function bothWriters(state: FlowSnapshot): WriterReadings {
  return JSON.parse(
    execFileSync("bun", [fileURLToPath(import.meta.url), "--html-flow-headless"], {
      encoding: "utf8",
      input: JSON.stringify(state),
      timeout: 30_000,
    })
  );
}

export async function assertWriters(
  editor: Locator,
  fixture: FlowFixture,
  evidence: FlowEvidence,
  when: string,
  words?: string
): Promise<void> {
  const state = await evidence.capture(editor, when);
  const written = bothWriters(state);
  evidence.add(`${when}:writers`, written);
  expectFlow(state.doc, fixture, words);
  expectFlow(written.liveReading, fixture, words);
  expectFlow(written.headlessReading, fixture, words);
  const [liveExpected, liveRead] = engineReadBack(state.doc, state.markdown);
  const [headlessExpected, headlessRead] = engineReadBack(state.doc, written.headless);
  evidence.add(`${when}:canonical comparison`, {
    liveExpected,
    liveRead,
    headlessExpected,
    headlessRead,
  });
  expect(liveRead, "the existing complete canonical live-writer comparison").toEqual(liveExpected);
  expect(headlessRead, "the existing complete canonical headless-writer comparison").toEqual(
    headlessExpected
  );
}

type NativeDropInput = "text" | "html";
type NativeDropCheckpoint = "drop" | "redo";

const NATIVE_DROP_MAIN: {
  head: string;
  paragraphs: Record<NativeDropInput, ShapeNode[]>;
  cases: Record<
    FlowFixture["key"],
    {
      loaded: { markdown: string; readBack?: [DocumentShape, DocumentShape] };
      drops: Record<
        NativeDropInput,
        {
          markdown?: string;
          selection: Record<
            NativeDropCheckpoint,
            Pick<FlowSnapshot, "from" | "to" | "marks" | "effectiveMarks">
          >;
        }
      >;
    }
  >;
} = JSON.parse(
  readFileSync(new URL("./fixtures/html-flow-native-drop-main.json", import.meta.url), "utf8")
);

type ShapeNode = { type?: string; attrs?: Record<string, unknown>; content?: ShapeNode[] };

/** The native text slice's one empty paragraph is omitted by both writers. */
function withoutDroppedEmpty(expected: DocumentShape, path: number[], at: number): DocumentShape {
  const copy = structuredClone(expected) as ShapeNode;
  let holder = copy;
  for (const index of path) holder = holder.content?.[index] ?? {};
  expect(holder.content?.[at], "the slice's empty paragraph in the canonical live model").toEqual({
    type: "paragraph",
  });
  holder.content?.splice(at, 1);
  return copy as DocumentShape;
}

export function expectDropRestoration(
  state: FlowSnapshot,
  fixture: FlowFixture,
  evidence: FlowEvidence,
  when: string
): void {
  const baseline = NATIVE_DROP_MAIN.cases[fixture.key].loaded;
  const written = bothWriters(state);
  const live = engineReadBack(state.doc, state.markdown);
  const headless = engineReadBack(state.doc, written.headless);
  evidence.add(`${when}:loaded baseline`, {
    head: NATIVE_DROP_MAIN.head,
    attribution: "exact restoration, not a repaired flow boundary",
    ...state,
    ...written,
    live,
    headless,
  });
  expect(state.markdown, `${when}: immutable main's loaded live bytes`).toBe(baseline.markdown);
  expect(written.headless, `${when}: immutable main's loaded headless bytes`).toBe(
    baseline.markdown
  );
  if (baseline.readBack !== undefined) {
    expect(live, `${when}: immutable main's loaded model and live reading`).toEqual(
      baseline.readBack
    );
    expect(headless, `${when}: immutable main's loaded model and headless reading`).toEqual(
      baseline.readBack
    );
  } else {
    expect(live[1], `${when}: the complete live-writer comparison`).toEqual(live[0]);
    expect(headless[1], `${when}: the complete headless-writer comparison`).toEqual(headless[0]);
  }
}

export async function expectOriginalDrop(
  editor: Locator,
  fixture: FlowFixture,
  evidence: FlowEvidence,
  before: FlowSnapshot,
  when: string,
  input: NativeDropInput,
  checkpoint: NativeDropCheckpoint
): Promise<FlowSnapshot> {
  const state = await evidence.capture(editor, when);
  const written = bothWriters(state);
  evidence.add(`${when}:writers`, written);
  const html = occurrences(before.doc).find((one) => one.value === fixture.html);
  if (html === undefined) throw new Error("the HTML occurrence disappeared");
  const path = html.path.slice(0, -2);
  const at = html.path.at(-2) ?? 0;
  const holderAt = (doc: DocumentJSON) => {
    let holder = doc;
    for (const index of path) holder = holder.content?.[index] ?? { type: "missing" };
    return holder;
  };
  const paragraphs = NATIVE_DROP_MAIN.paragraphs[input];
  const added = (holderAt(state.doc).content ?? [])
    .slice(at, at + paragraphs.length)
    .map((node) => node.attrs?.blockId);
  const known = new Set(blockIds(before.doc));
  expect(
    new Set(added.filter((id) => typeof id === "string" && !known.has(id))).size,
    `${when}: the dropped paragraphs carry new block ids of their own`
  ).toBe(paragraphs.length);
  const expected = structuredClone(before.doc) as unknown as ShapeNode;
  let holder = expected;
  for (const index of path) holder = holder.content?.[index] ?? {};
  holder.attrs = { ...holder.attrs, spread: true };
  holder.content?.splice(
    at,
    0,
    ...paragraphs.map((paragraph, index) => ({
      ...paragraph,
      attrs: { ...paragraph.attrs, blockId: added[index] },
    }))
  );
  expect(
    state.doc,
    `${when}: the dropped paragraphs precede the unchanged HTML paragraph; only their item's spread changes`
  ).toEqual(expected);
  const baseline = NATIVE_DROP_MAIN.cases[fixture.key].drops[input];
  if (baseline.markdown !== undefined) {
    expect(state.markdown, `${when}: immutable main's live bytes`).toBe(baseline.markdown);
    expect(written.headless, `${when}: immutable main's headless bytes`).toBe(baseline.markdown);
  }
  expect(
    { from: state.from, to: state.to, marks: state.marks, effectiveMarks: state.effectiveMarks },
    `${when}: immutable main's selection and marks at this checkpoint`
  ).toEqual(baseline.selection[checkpoint]);
  const [liveExpected, liveRead] = engineReadBack(state.doc, state.markdown);
  const [headlessExpected, headlessRead] = engineReadBack(state.doc, written.headless);
  evidence.add(`${when}:canonical comparison`, {
    liveExpected,
    liveRead,
    headlessExpected,
    headlessRead,
  });
  expect(liveRead, `${when}: the live reading`).toEqual(
    input === "text" ? withoutDroppedEmpty(liveExpected, path, at + 2) : liveExpected
  );
  expect(headlessRead, `${when}: the headless reading`).toEqual(
    input === "text" ? withoutDroppedEmpty(headlessExpected, path, at + 2) : headlessExpected
  );
  return state;
}

export async function nativeDrop(
  page: Page,
  editor: Locator,
  text: string,
  html?: string
): Promise<void> {
  const point = await editor.evaluate((root) => {
    const handle = window.__dispatchEditorHandles?.get(root);
    if (!handle) throw new Error("the real editor has no test handle");
    const box = handle.view.coordsAtPos(handle.view.state.selection.from);
    return { x: box.left, y: (box.top + box.bottom) / 2 };
  });
  const cdp = await page.context().newCDPSession(page);
  try {
    const items = [{ mimeType: "text/plain", data: text }];
    if (html !== undefined) items.push({ mimeType: "text/html", data: html });
    await page.mouse.move(point.x, point.y);
    for (const type of ["dragEnter", "dragOver", "drop"] as const) {
      await cdp.send("Input.dispatchDragEvent", {
        type,
        ...point,
        data: { items, dragOperationsMask: 1 },
      });
    }
  } finally {
    await cdp.detach();
  }
}

export async function compose(page: Page, text: string): Promise<CDPSession> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Input.imeSetComposition", {
    text,
    selectionStart: text.length,
    selectionEnd: text.length,
  });
  return cdp;
}

export async function endComposition(
  cdp: CDPSession,
  ending: "commit" | "cancel" | "empty",
  text = "Zed"
): Promise<void> {
  if (ending === "cancel")
    await cdp.send("Input.imeSetComposition", { text: "", selectionStart: 0, selectionEnd: 0 });
  else await cdp.send("Input.insertText", { text: ending === "empty" ? "" : text });
}

export async function observeEditor(editor: Locator): Promise<void> {
  await editor.evaluate((root) => {
    const handle = window.__dispatchEditorHandles?.get(root);
    if (!handle) throw new Error("the real editor has no test handle");
    const events: unknown[] = [];
    const target = window as typeof window & {
      __htmlFlowEvents?: unknown[];
      __htmlFlowRecord?: (event: unknown) => Promise<void>;
    };
    target.__htmlFlowEvents = events;
    const record = (event: unknown) => {
      events.push(event);
      void target.__htmlFlowRecord?.(event);
    };
    for (const name of [
      "setMarkdown",
      "setDocumentJSON",
      "setAccess",
      "setReferencePicker",
      "settleCompositionNow",
    ] as const) {
      const original = handle[name] as (...args: unknown[]) => unknown;
      if (typeof original !== "function") continue;
      Object.assign(handle, {
        [name]: (...args: unknown[]) => {
          const value = original.apply(handle, args);
          record({
            kind: name,
            at: Date.now(),
            args,
            doc: handle.view.state.doc.toJSON(),
            markdown: handle.getMarkdown(),
            from: handle.view.state.selection.from,
            to: handle.view.state.selection.to,
            composing: handle.view.composing,
            storedMarks: handle.view.state.storedMarks?.map((mark) => mark.toJSON()) ?? null,
            effectiveMarks: (
              handle.view.state.storedMarks ?? handle.view.state.selection.$from.marks()
            ).map((mark) => mark.toJSON()),
          });
          return value;
        },
      });
    }
    for (const plugin of handle.view.state.plugins) {
      const state = plugin.getState(handle.view.state) as
        | { doc?: { on(name: string, listener: (update: Uint8Array) => void): void } }
        | undefined;
      state?.doc?.on("update", (update) =>
        record({
          kind: "yjs-update",
          at: Date.now(),
          update: [...update],
          doc: handle.view.state.doc.toJSON(),
        })
      );
    }
    for (const type of [
      "compositionstart",
      "compositionupdate",
      "compositionend",
      "beforeinput",
      "input",
      "copy",
      "cut",
      "paste",
      "dragstart",
      "drop",
      "dragend",
    ]) {
      root.addEventListener(type, (event) => {
        const transfer =
          (event as ClipboardEvent).clipboardData ?? (event as DragEvent).dataTransfer;
        record({
          kind: type,
          at: Date.now(),
          trusted: event.isTrusted,
          data: (event as InputEvent).data,
          inputType: (event as InputEvent).inputType,
          composing: handle.view.composing,
          doc: handle.view.state.doc.toJSON(),
          dom: root.innerHTML,
          selection: handle.view.state.selection.toJSON(),
          storedMarks: handle.view.state.storedMarks?.map((mark) => mark.toJSON()) ?? null,
          effectiveMarks: (
            handle.view.state.storedMarks ?? handle.view.state.selection.$from.marks()
          ).map((mark) => mark.toJSON()),
          dragging: handle.view.dragging
            ? { move: handle.view.dragging.move, slice: handle.view.dragging.slice.toJSON() }
            : null,
          clipboard:
            transfer === null || transfer === undefined
              ? undefined
              : Object.fromEntries(
                  [...transfer.types].map((mime) => [mime, transfer.getData(mime)])
                ),
        });
      });
    }
  });
}

export async function editorEvents(page: Page): Promise<unknown[]> {
  return page.evaluate(
    () => (window as typeof window & { __htmlFlowEvents?: unknown[] }).__htmlFlowEvents ?? []
  );
}

export async function controlledEmptyCompositionScenario(
  page: Page,
  editor: Locator,
  artifact: string,
  evidence: FlowEvidence
): Promise<void> {
  const fixture = flowFixtures[4];
  await produceNativeHistoryState(page, editor, fixture);
  await page.clock.runFor(SAVE_WAIT);
  const storedBefore = await storedDocument(
    page,
    artifact,
    evidence,
    "settled fixture before supplementary controlled empty events"
  );
  await selectHTML(editor, fixture.html);
  const before = await evidence.capture(editor, "before supplementary controlled empty events");
  expect(before.composing).toBe(false);
  const writtenBefore = bothWriters(before);
  const eventStart = (await editorEvents(page)).length;
  const probe = await editor.evaluateHandle((root) => {
    const handle = window.__dispatchEditorHandles?.get(root);
    if (!handle) throw new Error("the controlled empty-event editor disappeared");
    type ObservedDoc = {
      on(name: "update", listener: (update: Uint8Array) => void): void;
      off(name: "update", listener: (update: Uint8Array) => void): void;
    };
    type ObservedState = {
      doc?: ObservedDoc;
      undoManager?: { undoStack: unknown[]; redoStack: unknown[] };
      done?: { eventCount: number };
      undone?: { eventCount: number };
    };
    const docs = new Set<ObservedDoc>();
    const histories: (() => unknown)[] = [];
    for (const plugin of handle.view.state.plugins) {
      const initial = plugin.getState(handle.view.state) as ObservedState | undefined;
      if (!initial || typeof initial !== "object") continue;
      if (initial.doc) docs.add(initial.doc);
      if (initial.undoManager) {
        const undo = [...initial.undoManager.undoStack];
        const redo = [...initial.undoManager.redoStack];
        histories.push(() => {
          const current = plugin.getState(handle.view.state) as ObservedState | undefined;
          const manager = current?.undoManager;
          return {
            kind: "shared",
            undo: manager?.undoStack.length,
            redo: manager?.redoStack.length,
            retainedUndo:
              manager?.undoStack.length === undo.length &&
              undo.every((item, index) => manager?.undoStack[index] === item),
            retainedRedo:
              manager?.redoStack.length === redo.length &&
              redo.every((item, index) => manager?.redoStack[index] === item),
          };
        });
      } else if (initial.done && initial.undone) {
        histories.push(() => {
          const history = plugin.getState(handle.view.state) as ObservedState | undefined;
          return {
            kind: "local",
            undo: history?.done?.eventCount,
            redo: history?.undone?.eventCount,
            retainedUndo: history?.done === initial.done,
            retainedRedo: history?.undone === initial.undone,
          };
        });
      }
    }
    const updates: number[][] = [];
    const updated = (update: Uint8Array) => updates.push([...update]);
    for (const doc of docs) doc.on("update", updated);
    let compositionResolved = false;
    return {
      read: () => ({
        history: histories.map((read) => read()),
        observedYDocs: docs.size,
        updates: [...updates],
        compositionLifecycle:
          typeof handle.whenCompositionEnds === "function"
            ? handle.whenCompositionEnds() === undefined
              ? "idle"
              : "pending"
            : "unavailable",
        emptyPreparationLifecycle:
          typeof handle.whenEmptyPreparationEnds === "function"
            ? handle.whenEmptyPreparationEnds() === undefined
              ? "idle"
              : "pending"
            : "unavailable",
        compositionResolved,
      }),
      dispatch: (type: "compositionstart" | "beforeinput" | "compositionend") => {
        const event =
          type === "beforeinput"
            ? new InputEvent(type, {
                bubbles: true,
                cancelable: true,
                inputType: "insertCompositionText",
                data: "",
                isComposing: true,
              })
            : new CompositionEvent(type, { bubbles: true, data: "" });
        const accepted = root.dispatchEvent(event);
        if (type === "compositionstart" && typeof handle.whenCompositionEnds === "function")
          handle.whenCompositionEnds()?.then(() => {
            compositionResolved = true;
          });
        return {
          type,
          data: event.data,
          inputType: event instanceof InputEvent ? event.inputType : undefined,
          trusted: event.isTrusted,
          defaultPrevented: event.defaultPrevented,
          accepted,
        };
      },
      stop: () => {
        for (const doc of docs) doc.off("update", updated);
      },
    };
  });
  try {
    // This settled editor instance cannot gain or lose its public lifecycle methods.
    const initial = await probe.evaluate((observation) => observation.read());
    expect(initial.history.length, "the settled fixture has an actual history").toBeGreaterThan(0);
    expect(initial.observedYDocs, "the settled fixture has an actual Yjs binding").toBeGreaterThan(
      0
    );
    if (initial.compositionLifecycle !== "unavailable")
      expect(initial.compositionLifecycle, "the fixture has no pending public composition").toBe(
        "idle"
      );
    if (initial.emptyPreparationLifecycle !== "unavailable")
      expect(
        initial.emptyPreparationLifecycle,
        "the fixture has no pending empty preparation"
      ).toBe("idle");
    evidence.add("SUPPLEMENTARY controlled empty-event production-path check, not native", {
      actuator: "page-script DOM dispatch to the actual editor handlers",
      nativeNeverNonemptyLifecycle: "UNOBSERVED",
      initial,
      writtenBefore,
    });
    const capture = async (when: string, composing: boolean) => {
      const state = await evidence.capture(editor, when);
      const observation = await probe.evaluate((observed) => observed.read());
      const written = bothWriters(state);
      evidence.add(`${when}: controlled observation`, { observation, written });
      expect(state, "empty events retain every document, identity, caret and marks field").toEqual({
        ...before,
        composing,
      });
      expect(observation.history, "no existing history entry is added or replaced").toEqual(
        initial.history
      );
      expect(observation.updates, "empty activity emits no Yjs document edit").toEqual([]);
      expect(written.headless, "empty activity leaves no headless-writer filler").toBe(
        writtenBefore.headless
      );
      for (const writer of ["liveReading", "headlessReading"] as const)
        expect(withoutBlockIds(written[writer]), `${writer} retains the complete reading`).toEqual(
          withoutBlockIds(writtenBefore[writer])
        );
      if (initial.compositionLifecycle !== "unavailable")
        expect(observation.compositionLifecycle).toBe(composing ? "pending" : "idle");
      if (initial.emptyPreparationLifecycle !== "unavailable")
        expect(observation.emptyPreparationLifecycle).toBe("idle");
      return observation;
    };
    for (const type of ["compositionstart", "beforeinput"] as const) {
      evidence.add(
        "actual supplementary controlled DOM event",
        await probe.evaluate((observation, type) => observation.dispatch(type), type)
      );
      await capture(`supplementary controlled ${type} with no characters`, true);
    }
    evidence.add(
      "actual supplementary controlled DOM event",
      await probe.evaluate((observation) => observation.dispatch("compositionend"))
    );
    await spendPageClock(
      page,
      SAVE_WAIT,
      async () => (await flowEditorSnapshot(editor)).composing,
      false,
      "the controlled empty-event handlers settle without native input"
    );
    const settled = await capture("supplementary controlled empty events settled", false);
    if (initial.compositionLifecycle !== "unavailable")
      expect(settled.compositionResolved, "the actual public lifecycle promise resolves").toBe(
        true
      );
    const storedAfter = await storedDocument(
      page,
      artifact,
      evidence,
      "durable state after supplementary controlled empty events"
    );
    const content = (stored: typeof storedBefore) => ({
      ...stored,
      // Embedding status belongs to background indexing, not the document or its rendering.
      blocks: stored.blocks?.map(({ embedding: _embedding, ...block }) => block),
    });
    expect(
      content(storedAfter),
      "empty activity changes no durable content, block identity, offsets, tree or version"
    ).toEqual(content(storedBefore));
    await assertWriters(
      editor,
      fixture,
      evidence,
      "writers after supplementary controlled empty events"
    );
    evidence.add("supplementary controlled event sequence, not a native lifecycle", {
      events: (await editorEvents(page)).slice(eventStart),
    });
  } finally {
    await probe.evaluate((observation) => observation.stop());
    await probe.dispose();
  }
}

export type NativeCycle = {
  ending: "commit" | "cancel" | "empty";
  marked: boolean;
  text: string;
  /** `redraw-shorten`: while the native composition is active, the second client writes, its
   *  redraw reaches this editor, and a native composition update shortens the words without
   *  emptying them before the end command. */
  peerTiming: "none" | "redraw-shorten";
};

export function nativeCycles(fixture: FlowFixture): NativeCycle[] {
  const cycles = (["commit", "cancel", "empty"] as const).map(
    (ending): NativeCycle => ({
      ending,
      marked: true,
      text: "Zed",
      peerTiming: "none",
    })
  );
  if (fixture.key === "six")
    cycles.push(
      { ending: "cancel", marked: true, text: "Zed", peerTiming: "redraw-shorten" },
      { ending: "empty", marked: true, text: "Zed", peerTiming: "redraw-shorten" }
    );
  return cycles;
}

export async function produceNativeHistoryState(
  page: Page,
  editor: Locator,
  fixture: FlowFixture
): Promise<void> {
  const ePair = fixture.key === "six" || fixture.key === "seven";
  await nativePaste(page, editor, sources[fixture.key]);
  await closeUndoCapture(page);
  if (ePair)
    expect(
      occurrences((await flowEditorSnapshot(editor)).doc).find((one) => one.value === fixture.html)
        ?.spread,
      "E needs the actual loaded true spread"
    ).toBe(true);
  if (fixture.key !== "minimal") {
    await placeCaretIn(editor, "after", fixture.key === "reported" ? "z" : "before");
    await page.keyboard.type(" F");
    await closeUndoCapture(page);
  }
  if (ePair) await setItemSpread(editor, fixture.html, false);
}

const AUTHORED_MARKS = [
  { type: "strong", attrs: { marker: "*" } },
  { type: "proofAuthored", attrs: { by: "human:alice", id: null } },
];

// A peer edit moves absolute positions without moving the caret relative to this HTML block.
export type CaretPlace = {
  empty: boolean;
  sameHolder: boolean;
  blocksBeforeHtml: number;
  offset: number;
  parentSize: number;
};

function caretBesideHtml(editor: Locator, value: string): Promise<CaretPlace> {
  return editor.evaluate((root, value) => {
    const handle = window.__dispatchEditorHandles?.get(root);
    if (!handle) throw new Error("the caret editor has no test handle");
    const { state } = handle.view;
    let html: number | undefined;
    state.doc.descendants((node, pos) => {
      if (html === undefined && node.type.name === "html" && node.attrs.value === value) html = pos;
    });
    if (html === undefined) throw new Error(`the HTML value disappeared: ${value}`);
    const $html = state.doc.resolve(html);
    const { $from, empty } = state.selection;
    return {
      empty,
      sameHolder: $from.depth === $html.depth && $from.node(-1) === $html.node(-1),
      blocksBeforeHtml: $html.index(-1) - $from.index(-1),
      offset: $from.parentOffset,
      parentSize: $from.parent.content.size,
    };
  }, value);
}

export type PublicLifecycle = "unavailable" | "idle" | "pending";

function publicLifecycle(
  editor: Locator
): Promise<{ composition: PublicLifecycle; emptyPreparation: PublicLifecycle }> {
  return editor.evaluate((root) => {
    const handle = window.__dispatchEditorHandles?.get(root);
    if (!handle) throw new Error("the lifecycle editor has no test handle");
    const read = (method: (() => Promise<void> | undefined) | undefined): PublicLifecycle =>
      typeof method !== "function"
        ? "unavailable"
        : method.call(handle) === undefined
          ? "idle"
          : "pending";
    return {
      composition: read(handle.whenCompositionEnds),
      emptyPreparation: read(handle.whenEmptyPreparationEnds),
    };
  });
}

/** The HTML's holder: the node whose child is the HTML's paragraph. */
function htmlHolder(doc: DocumentJSON, fixture: FlowFixture): { holder: DocumentJSON; at: number } {
  const html = occurrences(doc).find((one) => one.value === fixture.html);
  if (html === undefined) throw new Error("the HTML occurrence disappeared");
  let holder = doc;
  for (const index of html.path.slice(0, -2))
    holder = holder.content?.[index] ?? { type: "missing" };
  return { holder, at: html.path.at(-2) ?? 0 };
}

function blockBeforeHtml(doc: DocumentJSON, fixture: FlowFixture): DocumentJSON | undefined {
  const { holder, at } = htmlHolder(doc, fixture);
  return holder.content?.[at - 1];
}

function emptyParagraphBeforeHtml(doc: DocumentJSON, fixture: FlowFixture): DocumentJSON | null {
  const block = blockBeforeHtml(doc, fixture);
  return block?.type === "paragraph" && !block.content?.length ? block : null;
}

/** The block ids of each list beside the HTML in its holder: a sublist fixture's child list. */
function childLists(doc: DocumentJSON, fixture: FlowFixture): unknown[][] {
  return (htmlHolder(doc, fixture).holder.content ?? [])
    .filter((node) => node.type === "bullet_list")
    .map(blockIds);
}

function expectNoNewEmptyFiller(
  doc: DocumentJSON,
  before: DocumentJSON,
  fixture: FlowFixture,
  when: string
): void {
  expect(
    emptyParagraphBeforeHtml(doc, fixture),
    `${when}: no new empty paragraph stands before the HTML in its holder`
  ).toEqual(emptyParagraphBeforeHtml(before, fixture));
}

function blockIds(node: DocumentJSON): unknown[] {
  return [node.attrs?.blockId, ...(node.content ?? []).flatMap(blockIds)];
}

function expectOwnedEmptyPreparation(
  doc: DocumentJSON,
  before: DocumentJSON,
  fixture: FlowFixture,
  when: string
): void {
  const prepared = emptyParagraphBeforeHtml(doc, fixture);
  expect(prepared?.type, `${when}: an empty paragraph stands before the HTML`).toBe("paragraph");
  expect(blockIds(before), `${when}: that empty paragraph is new`).not.toContain(
    prepared?.attrs?.blockId
  );
}

/** The repair makes its paragraph while it handles the first nonempty `insertCompositionText`
 *  `beforeinput`, before the browser puts the candidate in the page. `observeEditor` listens after
 *  the editor's own handlers, so the state it records for that event is the one the candidate
 *  lands in. */
function expectPreparedBeforeCandidate(
  events: unknown[],
  before: FlowSnapshot,
  fixture: FlowFixture
): void {
  const recorded = events as {
    kind: string;
    inputType?: string;
    data?: string | null;
    doc?: DocumentJSON;
  }[];
  const first = recorded.find(
    (event) =>
      event.kind === "beforeinput" && event.inputType === "insertCompositionText" && !!event.data
  );
  if (first?.doc === undefined)
    throw new Error("no nonempty native insertCompositionText beforeinput was observed");
  expectOwnedEmptyPreparation(first.doc, before.doc, fixture, "the first nonempty beforeinput");
}

async function expectPreparedNativeWords(
  editor: Locator,
  state: FlowSnapshot,
  fixture: FlowFixture,
  original: DocumentJSON,
  text: string,
  marked: boolean
): Promise<void> {
  expectFlow(state.doc, fixture, text);
  expect(
    htmlParagraph(
      state.doc,
      occurrences(state.doc).find((one) => one.value === fixture.html)
    ),
    "the original HTML paragraph, including its identity and marks, is unchanged"
  ).toEqual(original);
  expect(state.from).toBe(state.to);
  const caret = await editor.evaluate((root) => {
    const handle = window.__dispatchEditorHandles?.get(root);
    if (!handle) throw new Error("native caret editor is absent");
    return {
      paragraph: handle.view.state.selection.$from.parent.textContent,
      offset: handle.view.state.selection.$from.parentOffset,
    };
  });
  expect(caret).toEqual({ paragraph: text, offset: text.length });
  if (marked) {
    expect(state.marks, "active native storedMarks").toBeNull();
    expect(state.effectiveMarks, "active native effective marks").toEqual(AUTHORED_MARKS);
    expect(
      await editor.evaluate((root) => {
        const handle = window.__dispatchEditorHandles?.get(root);
        if (!handle) throw new Error("the native text marks editor disappeared");
        return handle.view.state.selection.$from.parent.content.toJSON();
      }),
      "the actual composed text keeps the complete ordered marks"
    ).toEqual([{ type: "text", text, marks: AUTHORED_MARKS }]);
  }
}

async function activeNativeBoundary(
  editor: Locator,
  fixture: FlowFixture,
  evidence: FlowEvidence,
  when: string,
  words: string,
  repaired: boolean,
  original: DocumentJSON
): Promise<FlowSnapshot> {
  const state = await evidence.capture(editor, when);
  expect(state.composing, `${when}: the native composition is still active`).toBe(true);
  if (repaired) {
    expectFlow(state.doc, fixture, words);
    expect(
      htmlParagraph(
        state.doc,
        occurrences(state.doc).find((one) => one.value === fixture.html)
      ),
      `${when}: the original HTML paragraph is unchanged`
    ).toEqual(original);
  }
  return state;
}

function writeUnrelatedPeerWords(peerEditor: Locator, fixture: FlowFixture): Promise<DocumentJSON> {
  return peerEditor.evaluate(
    (root, word) => {
      const handle = window.__dispatchEditorHandles?.get(root);
      if (!handle) throw new Error("the unrelated peer editor disappeared");
      const { view } = handle;
      let insert: number | undefined;
      view.state.doc.descendants((node, pos) => {
        if (insert === undefined && node.isText && node.text?.includes(word))
          insert = pos + node.text.indexOf(word) + word.length;
      });
      if (insert === undefined) throw new Error("the unrelated peer word disappeared");
      view.dispatch(view.state.tr.insertText(" peer", insert));
      return view.state.doc.toJSON() as DocumentJSON;
    },
    fixture.key === "reported" ? "z" : "before"
  );
}

const EMPTY_NATIVE_MAIN_MARKS = {
  before: {
    marks: [{ type: "strong", attrs: { marker: "*" } }],
    effectiveMarks: [{ type: "strong", attrs: { marker: "*" } }],
  },
  settled: { marks: AUTHORED_MARKS, effectiveMarks: AUTHORED_MARKS },
};

// Native settlement can retain candidate authorship that was absent before input.
function expectMainSettledMarks(
  states: { before: FlowSnapshot; settled: FlowSnapshot },
  reference: { before: FlowSnapshot; settled: FlowSnapshot } | undefined,
  sequence: string
): void {
  const expected = reference ?? EMPTY_NATIVE_MAIN_MARKS;
  expect(
    states.before.marks,
    `${sequence}: the main reference's pre-input raw storedMarks`
  ).toEqual(expected.before.marks);
  expect(
    states.before.effectiveMarks,
    `${sequence}: the main reference's pre-input effective marks`
  ).toEqual(expected.before.effectiveMarks);
  expect(states.settled.marks, `${sequence}: main's settled raw storedMarks`).toEqual(
    expected.settled.marks
  );
  expect(states.settled.effectiveMarks, `${sequence}: main's settled effective marks`).toEqual(
    expected.settled.effectiveMarks
  );
}

export interface NativeCycleStates {
  before: FlowSnapshot;
  beforeCaret: CaretPlace;
  during: FlowSnapshot;
  beforePeer: FlowSnapshot | undefined;
  afterRedraw: FlowSnapshot | undefined;
  beforeEnd: FlowSnapshot | undefined;
  settled: FlowSnapshot;
  settledCaret: CaretPlace;
  undone: FlowSnapshot;
  redone: FlowSnapshot;
}

export async function nativeCycle(
  page: Page,
  editor: Locator,
  fixture: FlowFixture,
  artifact: string,
  cycle: NativeCycle,
  evidence: FlowEvidence,
  repaired: boolean,
  peer?: { page: Page; editor: Locator },
  reference?: NativeCycleStates
): Promise<NativeCycleStates> {
  await selectHTML(editor, fixture.html);
  if (cycle.marked) await page.keyboard.press("ControlOrMeta+b");
  const before = await evidence.capture(editor, "before native composition");
  const beforeCaret = await caretBesideHtml(editor, fixture.html);
  const original = htmlParagraph(
    before.doc,
    occurrences(before.doc).find((one) => one.value === fixture.html)
  );
  const nativeEventStart = (await editorEvents(page)).length;
  const cdp = await compose(page, cycle.text);
  try {
    evidence.add("actual native browser runtime", { ...(await cdp.send("Browser.getVersion")) });
    await expect
      .poll(async () => (await flowEditorSnapshot(editor)).composing, {
        message:
          cycle.text === ""
            ? "Empty CDP text cancels composition; no native composition start was observed."
            : "The native IME actuator did not leave composition active.",
      })
      .toBe(true);
    const started = (await editorEvents(page)).slice(nativeEventStart) as {
      kind: string;
      trusted?: boolean;
    }[];
    expect(
      started.some((event) => event.kind === "compositionstart" && event.trusted),
      "native IME needs a trusted browser compositionstart"
    ).toBe(true);
    if (cycle.text)
      await expect
        .poll(async () => JSON.stringify((await flowEditorSnapshot(editor)).doc))
        .toContain(cycle.text);
    const during = await evidence.capture(editor, "native composition active");
    if (repaired && cycle.text)
      await expectPreparedNativeWords(editor, during, fixture, original, cycle.text, cycle.marked);
    if (peer && cycle.text) {
      await expect
        .poll(async () => JSON.stringify((await flowEditorSnapshot(peer.editor)).doc))
        .toContain(cycle.text);
      const remote = await flowEditorSnapshot(peer.editor);
      evidence.add("actual second client during native composition", remote);
      if (repaired) expectFlow(remote.doc, fixture, cycle.text);
    }
    const words = cycle.peerTiming === "none" ? cycle.text : cycle.text.slice(0, 1);
    let beforePeer: FlowSnapshot | undefined;
    let afterRedraw: FlowSnapshot | undefined;
    let beforeEnd: FlowSnapshot | undefined;
    if (peer && cycle.peerTiming === "redraw-shorten") {
      if (repaired)
        expectPreparedBeforeCandidate(
          (await editorEvents(page)).slice(nativeEventStart),
          before,
          fixture
        );
      beforePeer = await activeNativeBoundary(
        editor,
        fixture,
        evidence,
        "native composition before the peer edit",
        cycle.text,
        repaired,
        original
      );
      await writeUnrelatedPeerWords(peer.editor, fixture);
      await expect(editor).toContainText("peer");
      afterRedraw = await activeNativeBoundary(
        editor,
        fixture,
        evidence,
        "native composition after the peer redraw",
        cycle.text,
        repaired,
        original
      );
      await cdp.send("Input.imeSetComposition", {
        text: words,
        selectionStart: words.length,
        selectionEnd: words.length,
      });
      evidence.add("actual native shortening update", {
        method: "Input.imeSetComposition",
        text: words,
      });
      await expect
        .poll(async () => JSON.stringify((await flowEditorSnapshot(editor)).doc), {
          message: "the native composition update did not shorten the composed words",
        })
        .not.toContain(cycle.text);
    }
    if (fixture.child !== undefined || fixture.key === "last") {
      await page.clock.runFor(SAVE_WAIT);
      const saved = await storedDocument(
        page,
        artifact,
        evidence,
        "actual durable save and independent Go reading before native composition ends",
        cycle.peerTiming === "none" ? words : "peer",
        cycle.peerTiming === "none" ? undefined : cycle.text
      );
      if (repaired) {
        if (saved.markdown_tree === undefined)
          throw new Error("the pre-commit real document read omitted its independent Go tree");
        expectFlow(saved.markdown_tree as DocumentJSON, fixture, words);
        expect(
          (await flowEditorSnapshot(editor)).composing,
          "the actual service read and timeout must not end native composition"
        ).toBe(true);
      }
    }
    if (peer && cycle.peerTiming === "redraw-shorten")
      beforeEnd = await activeNativeBoundary(
        editor,
        fixture,
        evidence,
        "native composition immediately before its end command",
        words,
        repaired,
        original
      );
    evidence.add("actual native end command", {
      ending: cycle.ending,
      method: cycle.ending === "cancel" ? "Input.imeSetComposition" : "Input.insertText",
      text: cycle.ending === "commit" ? words : "",
    });
    await endComposition(cdp, cycle.ending, words);
    await expect.poll(async () => (await flowEditorSnapshot(editor)).composing).toBe(false);
    const settled = await evidence.capture(editor, "native composition settled");
    const settledCaret = await caretBesideHtml(editor, fixture.html);
    if (repaired) {
      if (cycle.marked && cycle.peerTiming === "none") {
        expect(
          settled.marks,
          "settled raw storedMarks of immutable main's same native sequence"
        ).toEqual(cycle.ending === "commit" ? null : AUTHORED_MARKS);
        expect(
          settled.effectiveMarks,
          "settled effective marks of immutable main's same native sequence"
        ).toEqual(AUTHORED_MARKS);
      }
      expectFlow(settled.doc, fixture, cycle.ending === "commit" && words ? words : undefined);
      if (cycle.ending !== "commit")
        expect(occurrences(settled.doc).find((one) => one.value === fixture.html)?.spread).toBe(
          occurrences(before.doc).find((one) => one.value === fixture.html)?.spread
        );
      if (cycle.peerTiming !== "none") {
        expectNoNewEmptyFiller(settled.doc, before.doc, fixture, "settlement after the peer edit");
        expect(settledCaret, "the caret returns to its place before the HTML").toEqual(beforeCaret);
      }
    }
    await page.keyboard.press("ControlOrMeta+z");
    const undone = await evidence.capture(editor, "first native Undo");
    await page.keyboard.press("ControlOrMeta+Shift+z");
    const redone = await evidence.capture(editor, "first native Redo");
    if (repaired) {
      expectFlow(undone.doc, fixture);
      expectFlow(redone.doc, fixture);
    }
    if (peer && cycle.peerTiming !== "none") {
      for (const state of [settled, undone, redone])
        expect(JSON.stringify(state.doc)).toContain("peer");
      await expect(peer.editor).toContainText("peer");
      if (repaired) {
        const remote = await flowEditorSnapshot(peer.editor);
        expectFlow(remote.doc, fixture);
        expectNoNewEmptyFiller(undone.doc, before.doc, fixture, "first native Undo");
        expectNoNewEmptyFiller(redone.doc, before.doc, fixture, "first native Redo");
        expectNoNewEmptyFiller(remote.doc, before.doc, fixture, "the second client");
      }
    }
    const states = {
      before,
      beforeCaret,
      during,
      beforePeer,
      afterRedraw,
      beforeEnd,
      settled,
      settledCaret,
      undone,
      redone,
    };
    if (repaired && cycle.peerTiming !== "none")
      expectMainSettledMarks(states, reference, `native ${cycle.ending} after a peer redraw`);
    return states;
  } finally {
    await cdp.detach();
  }
}

export interface NativeDeleteToEmptyStates {
  before: FlowSnapshot;
  beforeCaret: CaretPlace;
  during: FlowSnapshot;
  backspaces: FlowSnapshot[];
  settled: FlowSnapshot;
  settledCaret: CaretPlace;
  settledLifecycle: SettlementObservation;
  afterPeer: FlowSnapshot;
  afterPeerLifecycle: SettlementObservation;
  undone: FlowSnapshot;
  undoneCaret: CaretPlace;
  redone: FlowSnapshot;
  redoneCaret: CaretPlace;
  peer: FlowSnapshot;
  writers: { when: string; state: FlowSnapshot; written: WriterReadings }[];
  stored: { when: string; text: ServiceText }[];
  events: unknown[];
}

export interface SettlementObservation {
  syncBindingFound: boolean;
  updates: { update: number[]; local: boolean; composing: boolean; doc: DocumentJSON }[];
  compositionWasPending: boolean;
  compositionResolved: boolean;
  composition: PublicLifecycle;
  emptyPreparation: PublicLifecycle;
}

// Keyboard deletion can end ProseMirror composition without compositionend; observe settlement
// rather than inventing a native cancel or commit event.
export async function nativeDeleteToEmptyScenario(
  page: Page,
  editor: Locator,
  fixture: FlowFixture,
  artifact: string,
  evidence: FlowEvidence,
  repaired: boolean,
  peer: { page: Page; editor: Locator },
  reference?: NativeDeleteToEmptyStates
): Promise<NativeDeleteToEmptyStates> {
  await selectHTML(editor, fixture.html);
  await page.keyboard.press("ControlOrMeta+b");
  const before = await evidence.capture(editor, "before native keyboard deletion composition");
  const beforeCaret = await caretBesideHtml(editor, fixture.html);
  const original = htmlParagraph(
    before.doc,
    occurrences(before.doc).find((one) => one.value === fixture.html)
  );
  const place = (doc: DocumentJSON) => {
    const html = occurrences(doc).find((one) => one.value === fixture.html);
    return { holder: html?.holder, path: html?.path, spread: html?.spread };
  };
  const eventStart = (await editorEvents(page)).length;
  const probe = await editor.evaluateHandle((root) => {
    const handle = window.__dispatchEditorHandles?.get(root);
    if (!handle) throw new Error("the native deletion editor disappeared");
    type ObservedDoc = {
      on(name: "update", listener: (update: Uint8Array, origin: unknown) => void): void;
      off(name: "update", listener: (update: Uint8Array, origin: unknown) => void): void;
    };
    const { view } = handle;
    const docs = new Set<ObservedDoc>();
    // The sync plugin key distinguishes local binding writes from peer updates.
    let syncKey: unknown;
    for (const plugin of view.state.plugins) {
      const value = plugin.getState(view.state) as { doc?: ObservedDoc } | undefined;
      if (!value?.doc) continue;
      docs.add(value.doc);
      syncKey = plugin.spec.key;
    }
    const updates: SettlementObservation["updates"] = [];
    const updated = (update: Uint8Array, origin: unknown) =>
      updates.push({
        update: [...update],
        local: syncKey !== undefined && origin === syncKey,
        composing: view.composing,
        doc: view.state.doc.toJSON() as DocumentJSON,
      });
    for (const doc of docs) doc.on("update", updated);
    const lifecycle = (method: (() => Promise<void> | undefined) | undefined): PublicLifecycle =>
      typeof method !== "function"
        ? "unavailable"
        : method.call(handle) === undefined
          ? "idle"
          : "pending";
    let compositionWasPending = false;
    let compositionResolved = false;
    return {
      watch: () => {
        const pending =
          typeof handle.whenCompositionEnds === "function"
            ? handle.whenCompositionEnds()
            : undefined;
        compositionWasPending = pending !== undefined;
        void pending?.then(() => {
          compositionResolved = true;
        });
      },
      read: (): SettlementObservation => ({
        syncBindingFound: syncKey !== undefined && docs.size > 0,
        updates: [...updates],
        compositionWasPending,
        compositionResolved,
        composition: lifecycle(handle.whenCompositionEnds),
        emptyPreparation: lifecycle(handle.whenEmptyPreparationEnds),
      }),
      stop: () => {
        for (const doc of docs) doc.off("update", updated);
      },
    };
  });
  const cdp = await compose(page, "Zed");
  try {
    evidence.add("native keyboard deletion runtime and commands", {
      ...(await cdp.send("Browser.getVersion")),
      start: { method: "Input.imeSetComposition", text: "Zed" },
      deletion: ["Backspace", "Backspace", "Backspace"],
      endCommand: null,
      peerEditBeforeDepletion: false,
    });
    await expect.poll(async () => (await flowEditorSnapshot(editor)).composing).toBe(true);
    await expect
      .poll(async () => JSON.stringify((await flowEditorSnapshot(editor)).doc))
      .toContain("Zed");
    const during = await evidence.capture(editor, "native keyboard deletion composition active");
    const started = (await editorEvents(page)).slice(eventStart) as {
      kind: string;
      trusted?: boolean;
    }[];
    expect(
      started.some((event) => event.kind === "compositionstart" && event.trusted),
      "native IME needs a trusted browser compositionstart"
    ).toBe(true);
    if (repaired) {
      expectPreparedBeforeCandidate(started, before, fixture);
      await expectPreparedNativeWords(editor, during, fixture, original, "Zed", true);
    }
    await probe.evaluate((observation) => observation.watch());
    const active = await probe.evaluate((observation) => observation.read());
    evidence.add("native keyboard deletion lifecycle while composing", { ...active });
    expect(active.syncBindingFound, "the editor's actual Yjs sync binding is observed").toBe(true);
    const backspaces: FlowSnapshot[] = [];
    for (const count of [1, 2, 3]) {
      evidence.add("actual native keyboard command", { key: "Backspace", count });
      await page.keyboard.press("Backspace");
      backspaces.push(await evidence.capture(editor, `after native Backspace ${count}`));
    }
    await spendPageClock(
      page,
      SAVE_WAIT,
      async () => (await flowEditorSnapshot(editor)).composing,
      false,
      "ProseMirror still composes after the third native Backspace, so this is not the observed keyboard deletion end"
    );
    if (repaired)
      await expect
        .poll(() => publicLifecycle(editor), {
          message: "the public lifecycle never finished after the native deletion ended composing",
        })
        .toEqual({ composition: "idle", emptyPreparation: "idle" });
    const settled = await evidence.capture(editor, "native keyboard deletion settled");
    const settledCaret = await caretBesideHtml(editor, fixture.html);
    const settledLifecycle = await probe.evaluate((observation) => observation.read());
    evidence.add("native keyboard deletion settled update and lifecycle", {
      ...settledLifecycle,
      settledCaret,
    });
    expect(
      settledLifecycle.updates.length,
      "the deletion reaches the editor's actual Yjs state"
    ).toBeGreaterThan(active.updates.length);
    if (repaired) {
      expect(settledLifecycle.compositionWasPending, "the lifecycle held the composition").toBe(
        true
      );
      expect(settledLifecycle.compositionResolved, "the lifecycle promise resolved").toBe(true);
      expectFlow(settled.doc, fixture);
      expectNoNewEmptyFiller(settled.doc, before.doc, fixture, "native deletion settled");
      expect(
        place(settled.doc),
        "the HTML keeps its item, its place and the item's spacing"
      ).toEqual(place(before.doc));
      expect(
        htmlParagraph(
          settled.doc,
          occurrences(settled.doc).find((one) => one.value === fixture.html)
        ),
        "the original HTML paragraph, including its identity and marks, is unchanged"
      ).toEqual(original);
      expect(JSON.stringify(settled.doc), "the deleted words stay deleted").not.toContain("Zed");
      expect(settledCaret, "the caret returns to its place before the HTML").toEqual(beforeCaret);
    }
    const writers: NativeDeleteToEmptyStates["writers"] = [];
    const stored: NativeDeleteToEmptyStates["stored"] = [];
    const readResults = async (
      when: string,
      state: FlowSnapshot,
      expected: "boundary" | "baseline",
      words?: string
    ) => {
      const written = bothWriters(state);
      writers.push({ when, state, written });
      evidence.add(`${when}: writers`, { ...written });
      // Restoring an empty pending preparation also restores prior tight spacing, whose
      // unchanged browser reading already absorbs the child list.
      if (repaired && expected === "baseline") {
        const baseline = bothWriters(before);
        evidence.add(`${when}: pre-edit baseline writers`, {
          attribution: "the unchanged pre-edit reading, not a repaired boundary",
          ...baseline,
        });
        expect(state.doc, `${when}: the complete pre-edit model, identities included`).toEqual(
          before.doc
        );
        expect(state.markdown, `${when}: the exact pre-edit live bytes`).toBe(before.markdown);
        expect(written.headless, `${when}: the exact pre-edit headless bytes`).toBe(
          baseline.headless
        );
        for (const writer of ["liveReading", "headlessReading"] as const)
          expect(
            withoutBlockIds(written[writer]),
            `${when}: the pre-edit ${writer}, apart from the reader's new block ids`
          ).toEqual(withoutBlockIds(baseline[writer]));
      } else if (repaired) await assertWriters(editor, fixture, evidence, when);
      const text = await storedDocument(page, artifact, evidence, `${when}: stored`, words, "Zed");
      stored.push({ when, text });
      if (repaired) {
        if (text.markdown_tree === undefined)
          throw new Error("the native deletion's stored read omitted its independent Go tree");
        expectFlow(text.markdown_tree as DocumentJSON, fixture);
        expectFlow(bothWriters({ ...state, markdown: text.markdown }).liveReading, fixture);
      }
    };
    await readResults("native deletion settled before any peer edit", settled, "baseline");
    await expect
      .poll(async () => (await flowEditorSnapshot(peer.editor)).doc, {
        message: "the settled deletion never reached the second client before its later write",
      })
      .toEqual(settled.doc);
    const beforePeerWrite = await probe.evaluate((observation) => observation.read());
    const peerWritten = await writeUnrelatedPeerWords(peer.editor, fixture);
    evidence.add("the second client's later unrelated write", { doc: peerWritten });
    await expect(editor).toContainText("peer");
    await page.clock.runFor(SAVE_WAIT);
    const afterPeer = await evidence.capture(editor, "after the later peer redraw");
    const afterPeerLifecycle = await probe.evaluate((observation) => observation.read());
    evidence.add("updates after the later peer redraw", { ...afterPeerLifecycle });
    if (repaired) {
      expect(afterPeer.doc, "the later peer write neither resurrects nor normalizes").toEqual(
        peerWritten
      );
      expect(
        afterPeerLifecycle.updates
          .slice(beforePeerWrite.updates.length)
          .filter((update) => update.local),
        "the editor writes nothing of its own in answer to the later peer write"
      ).toEqual([]);
      expect(afterPeerLifecycle.emptyPreparation).toBe("idle");
    }
    await readResults("native deletion after the later peer write", afterPeer, "boundary", "peer");
    await page.keyboard.press("ControlOrMeta+z");
    const undone = await evidence.capture(editor, "first native Undo after native deletion");
    const undoneCaret = await caretBesideHtml(editor, fixture.html);
    if (repaired) await assertWriters(editor, fixture, evidence, "native deletion Undo writers");
    await page.keyboard.press("ControlOrMeta+Shift+z");
    const redone = await evidence.capture(editor, "first native Redo after native deletion");
    const redoneCaret = await caretBesideHtml(editor, fixture.html);
    if (repaired) await assertWriters(editor, fixture, evidence, "native deletion Redo writers");
    evidence.add("native deletion history carets", { undoneCaret, redoneCaret });
    await expect(peer.editor).toContainText("peer");
    const remote = await evidence.capture(
      peer.editor,
      "second client after native deletion history"
    );
    if (repaired)
      for (const [when, state] of [
        ["first native Undo", undone],
        ["first native Redo", redone],
        ["the second client", remote],
      ] as const) {
        expectFlow(state.doc, fixture);
        expectNoNewEmptyFiller(state.doc, before.doc, fixture, when);
        expect(place(state.doc).holder, `${when}: the HTML keeps its item`).toEqual(
          place(before.doc).holder
        );
        expect(JSON.stringify(state.doc), `${when}: the peer's write stays`).toContain(" peer");
      }
    const events = (await editorEvents(page)).slice(eventStart);
    evidence.add("native deletion events, with no end classified", { events });
    const states = {
      before,
      beforeCaret,
      during,
      backspaces,
      settled,
      settledCaret,
      settledLifecycle,
      afterPeer,
      afterPeerLifecycle,
      undone,
      undoneCaret,
      redone,
      redoneCaret,
      peer: remote,
      writers,
      stored,
      events,
    };
    if (repaired)
      expectMainSettledMarks(states, reference, "native marked keyboard deletion to empty");
    return states;
  } finally {
    await probe.evaluate((observation) => observation.stop());
    await probe.dispose();
    await cdp.detach();
  }
}

export type SaveEnd =
  | "commit"
  | "cancel"
  | "pagehide"
  | "disclosure"
  | "virtualized"
  | "permission";
export type SaveScenario = {
  name: string;
  interleaving: 1 | 2 | 3 | 4 | 5;
  fixture: "six" | "seven" | "last";
  end: SaveEnd;
  /** Absent: unmarked native composition. `native-marked`: native composition after bold is on.
   *  `controlled-empty`: SUPPLEMENTARY page-script events make the repair's preparation and leave
   *  it empty (`startControlledEmptyPreparation`); never native input. */
  input?: "native-marked" | "controlled-empty";
  arrival?: "readable" | "unreadable";
  order?: "before-timer" | "after-timer";
  returnBase?: "A" | "B";
  newerPeer?: boolean;
  dueEmpty?: boolean;
};
export const saveScenarios: SaveScenario[] = [
  ...(["six", "seven", "last"] as const).flatMap((fixture) =>
    (["commit", "cancel"] as const).flatMap((end) => [
      { name: `boundary-${fixture}-${end}`, interleaving: 1 as const, fixture, end },
      { name: `inexact-answer-${fixture}-${end}`, interleaving: 2 as const, fixture, end },
      { name: `other-item-${fixture}-${end}`, interleaving: 3 as const, fixture, end },
    ])
  ),
  ...(["readable", "unreadable"] as const).flatMap((arrival) =>
    (["before-timer", "after-timer"] as const).flatMap((order) =>
      (["commit", "cancel", "pagehide", "disclosure", "virtualized"] as const).flatMap((end) => {
        const leave = end !== "commit" && end !== "cancel";
        return [
          {
            name: `arrival-${arrival}-${order}-${end}${leave ? "-marked" : ""}`,
            interleaving: 4 as const,
            fixture: "six" as const,
            end,
            arrival,
            order,
            ...(leave ? { input: "native-marked" as const } : {}),
          },
          ...(["A", "B"] as const).map((returnBase) => ({
            name: `O-B-${returnBase}-${arrival}-${order}-${end}${leave ? "-marked" : ""}`,
            interleaving: 4 as const,
            fixture: "last" as const,
            end,
            arrival,
            order,
            returnBase,
            ...(leave ? { input: "native-marked" as const } : {}),
          })),
        ];
      })
    )
  ),
  ...(["six", "last"] as const).flatMap((fixture) =>
    (["pagehide", "disclosure", "virtualized"] as const).flatMap((end) =>
      (["native-marked", "controlled-empty"] as const).map((input) => ({
        name:
          input === "controlled-empty"
            ? `supplementary-controlled-empty-leave-${fixture}-${end}`
            : `leave-${fixture}-${end}-marked`,
        interleaving: 5 as const,
        fixture,
        end,
        input,
      }))
    )
  ),
  ...(["cancel", "pagehide", "disclosure", "virtualized"] as const).map((end) => ({
    name: `supplementary-controlled-empty-due-arrival-${end}`,
    interleaving: 4 as const,
    fixture: "six" as const,
    end,
    input: "controlled-empty" as const,
    dueEmpty: true,
    arrival: "readable" as const,
    order: "before-timer" as const,
  })),
  {
    name: "O-B-own-then-newer-peer",
    interleaving: 4,
    fixture: "last",
    end: "commit",
    returnBase: "B",
    arrival: "readable",
    order: "before-timer",
    newerPeer: true,
  },
];

export type SaveWrite = {
  text: string;
  expected: string[];
  at: number;
  key: string | null;
  status?: number;
  answeredAt?: number;
  failure?: string;
};
export interface PriorityObservation {
  beforeArrival: (number | undefined)[];
  writes: SaveWrite[];
  local: string[];
  stored: string | undefined;
}
export interface PriorityHost {
  open(page: Page, id: string): Promise<void>;
}

/** One record of the page's event log (`observeEditor`, and the delivery observer of
 *  `e2e/priority-delivery.ts`), with the fields this file reads. */
type RecordedEvent = Partial<ConsumerInput> & {
  kind: string;
  at?: number;
  args?: unknown[];
  doc?: DocumentJSON;
  markdown?: string;
  from?: number;
  to?: number;
  selection?: { anchor: number; head: number };
  storedMarks?: unknown;
  effectiveMarks?: unknown;
  composing?: boolean;
  trusted?: boolean;
  data?: string | null;
  inputType?: string;
  text?: unknown;
};

const DRAWS = new Set(["setMarkdown", "setDocumentJSON"]);
/** What may not happen between a server text's receipt and the end command while the editor
 *  composes: a redraw, applied access, settlement or the composition's end. */
const INTERRUPTIONS = new Set([...DRAWS, "setAccess", "settleCompositionNow", "compositionend"]);
/** The page records the restored cancellation's order evidence keeps. */
const ORDERED = new Set([...INTERRUPTIONS, CONSUMER_RECEIPT, CONSUMER_EFFECTS, PAGE_CONSUMPTION]);
/** The read `spendPageClock` makes after its jump (`requestRoundTrip` of `e2e/round-trips.ts`). */
const ROUND_TRIP_READ = "/api/v1/me/state";

/** Whether a frame of the page's live socket is the `priority.updated` of priority `id` that a
 *  write of `login` appended: the Go server appends one to each write it answers 200
 *  (`priorityEvent`, `internal/dispatch/api/priorities.go`), and the page reads the priorities
 *  again on it through a batch timer of its own clock (`BATCH_WINDOW_MS`). */
function priorityUpdateBy(frame: string, id: string, login: string): boolean {
  let parsed: unknown;
  try {
    parsed = JSON.parse(frame);
  } catch {
    return false;
  }
  if (typeof parsed !== "object" || parsed === null) return false;
  const { type, event } = parsed as {
    type?: unknown;
    event?: { type?: unknown; actor?: { id?: unknown }; payload?: { id?: unknown } };
  };
  return (
    type === "event" &&
    event?.type === "priority.updated" &&
    event.payload?.id === id &&
    event.actor?.id === login
  );
}

function caretOf(event: RecordedEvent): { from: number; to: number } | undefined {
  const { from, to, selection } = event;
  if (from !== undefined && to !== undefined) return { from, to };
  if (selection === undefined) return undefined;
  return {
    from: Math.min(selection.anchor, selection.head),
    to: Math.max(selection.anchor, selection.head),
  };
}

interface RestoredCancellation {
  settle: number;
  access: number;
  ended: number;
  preparation: { id: unknown; texts: string[] };
  restoredWriters: WriterReadings;
}

/** The six/seven/last cancellation whose restoration is compared with the pre-edit state,
 *  witnessed in the log rather than chosen by the row's name: one repair-owned preparation stands
 *  before the HTML from its first update until the trusted empty composition input empties it
 *  while the editor composes, and nothing else comes before settlement removes it - no
 *  composition end, no input but composition text, no draw and no access - while the HTML
 *  paragraph and its child list keep their identities. A timer save that lands meanwhile persists
 *  text and ends no composition. The restored state the cleanup, its applied access and the
 *  compositionend log, before any later draw or received text, is then the complete pre-edit
 *  state. */
function expectRestoredCancellation(
  log: RecordedEvent[],
  start: number,
  settlementStart: number,
  before: FlowSnapshot,
  baseline: WriterReadings,
  fixture: FlowFixture
): RestoredCancellation {
  const settle = log.findIndex(
    (event, index) => index >= settlementStart && event.kind === "settleCompositionNow"
  );
  expect(settle, "the editor's cleanup runs after the native cancel").toBeGreaterThanOrEqual(0);
  const composing = log.slice(start, settle);
  const html = (doc: DocumentJSON) => occurrences(doc).find((one) => one.value === fixture.html);
  const original = htmlParagraph(before.doc, html(before.doc));
  const lists = childLists(before.doc, fixture);
  const known = new Set(blockIds(before.doc));
  const states: {
    index: number;
    kind: string;
    id: unknown;
    text: string;
    doc: DocumentJSON;
  }[] = [];
  composing.forEach((event, offset) => {
    if (event.doc === undefined) return;
    const block = blockBeforeHtml(event.doc, fixture);
    if (block?.type !== "paragraph" || known.has(block.attrs?.blockId)) return;
    states.push({
      index: start + offset,
      kind: event.kind,
      id: block.attrs?.blockId,
      text: (block.content ?? []).map((part) => part.text ?? "").join(""),
      doc: event.doc,
    });
  });
  const texts = states
    .map((state) => state.text)
    .filter((text, index, all) => index === 0 || text !== all[index - 1]);
  expect(
    new Set(states.map((state) => state.id)).size,
    "one repair-owned preparation stands before the HTML from its first update to settlement"
  ).toBe(1);
  expect(texts, "the preparation runs empty, Composed, Composed again, then empty").toEqual([
    "",
    "Composed",
    "Composed again",
    "",
  ]);
  for (const state of states) {
    const when = `${state.kind} ${state.index}`;
    expect(
      htmlParagraph(state.doc, html(state.doc)),
      `${when}: the original HTML paragraph is unchanged`
    ).toEqual(original);
    expect(childLists(state.doc, fixture), `${when}: the child list keeps its identities`).toEqual(
      lists
    );
  }
  const emptied = log.findIndex(
    (event, index) =>
      index >= settlementStart &&
      index < settle &&
      event.kind === "beforeinput" &&
      event.inputType === "insertCompositionText" &&
      event.data === "" &&
      event.trusted === true &&
      event.composing === true
  );
  expect(
    emptied,
    "the native cancel reaches the editor as a trusted empty composition input while it composes"
  ).toBeGreaterThanOrEqual(settlementStart);
  const emptiedTexts = states.filter((state) => state.index > emptied).map((state) => state.text);
  expect(
    [...new Set(emptiedTexts)],
    "the preparation is empty from that input until settlement"
  ).toEqual([""]);
  expect(
    composing.filter((event) => event.composing === false).map((event) => event.kind),
    "the editor composes until settlement"
  ).toEqual([]);
  expect(
    composing.filter((event) => INTERRUPTIONS.has(event.kind)).map((event) => event.kind),
    "no composition end, draw, access or cleanup comes before settlement"
  ).toEqual([]);
  const inputs = composing.filter(
    (event) => event.kind === "beforeinput" || event.kind === "input"
  );
  expect(
    inputs
      .filter((event) => event.inputType !== "insertCompositionText")
      .map((event) => event.kind),
    "only composition text is input before settlement, so no editor commit is made"
  ).toEqual([]);
  const later = log.findIndex(
    (event, index) => index > settle && (DRAWS.has(event.kind) || event.kind === CONSUMER_RECEIPT)
  );
  const until = later === -1 ? log.length : later;
  const access = log.findIndex(
    (event, index) => index > settle && index < until && event.kind === "setAccess"
  );
  const ended = log.findIndex(
    (event, index) => index > settle && index < until && event.kind === "compositionend"
  );
  expect(
    access,
    "the restored state's applied access is logged before any later draw or received text"
  ).toBeGreaterThan(settle);
  expect(
    ended,
    "the restored state's compositionend is logged before any later draw or received text"
  ).toBeGreaterThan(settle);
  const caret = { from: before.from, to: before.to };
  for (const index of [settle, access, ended]) {
    const event = log[index];
    const when = `${event.kind} at the restored state`;
    expect(event.doc, `${when}: the complete pre-edit model, identities included`).toEqual(
      before.doc
    );
    if (event.doc === undefined) throw new Error(`${when}: the record holds no document`);
    expectFlow(event.doc, fixture);
    expect(
      htmlParagraph(event.doc, html(event.doc)),
      `${when}: the original HTML paragraph`
    ).toEqual(original);
    expect(html(event.doc)?.holder, `${when}: the HTML's original holder`).toEqual(
      html(before.doc)?.holder
    );
    expect(childLists(event.doc, fixture), `${when}: the separate child list`).toEqual(lists);
    expect(caretOf(event), `${when}: the pre-edit caret`).toEqual(caret);
    expect(event.storedMarks, `${when}: the pre-edit raw storedMarks`).toEqual(before.marks);
    expect(event.effectiveMarks, `${when}: the pre-edit effective marks`).toEqual(
      before.effectiveMarks
    );
    if (event.kind !== "compositionend")
      expect(event.markdown, `${when}: the exact pre-edit live bytes`).toBe(before.markdown);
  }
  const cleanup = log[settle];
  if (cleanup.doc === undefined || cleanup.markdown === undefined)
    throw new Error("the cleanup's record holds no document");
  const restoredWriters = bothWriters({ ...before, doc: cleanup.doc, markdown: cleanup.markdown });
  expect(restoredWriters.headless, "the exact pre-edit headless bytes").toBe(baseline.headless);
  for (const writer of ["liveReading", "headlessReading"] as const)
    expect(
      withoutBlockIds(restoredWriters[writer]),
      `the restored ${writer} is the pre-edit one, apart from the reader's new block ids`
    ).toEqual(withoutBlockIds(baseline[writer]));
  return { settle, access, ended, preparation: { id: states[0]?.id, texts }, restoredWriters };
}

/** SUPPLEMENTARY, never native input: a page-script `compositionstart`, then a page-script
 *  `insertCompositionText` `beforeinput` holding `Composed`, reach the editor's production
 *  handlers, which make the repair's preparation. A script event has no default action, so no
 *  text lands and the preparation stays empty while ProseMirror keeps the composition open. */
async function startControlledEmptyPreparation(
  editor: Locator,
  evidence: FlowEvidence
): Promise<void> {
  const dispatched = await editor.evaluate(async (root) => {
    const start = new CompositionEvent("compositionstart", { bubbles: true, data: "" });
    const startAccepted = root.dispatchEvent(start);
    // Browser-dispatched events reach the editor with a microtask checkpoint between them.
    await Promise.resolve();
    const input = new InputEvent("beforeinput", {
      bubbles: true,
      cancelable: true,
      inputType: "insertCompositionText",
      data: "Composed",
      isComposing: true,
    });
    const inputAccepted = root.dispatchEvent(input);
    return [
      {
        type: start.type,
        data: start.data,
        trusted: start.isTrusted,
        defaultPrevented: start.defaultPrevented,
        accepted: startAccepted,
      },
      {
        type: input.type,
        data: input.data,
        inputType: input.inputType,
        trusted: input.isTrusted,
        defaultPrevented: input.defaultPrevented,
        accepted: inputAccepted,
      },
    ];
  });
  evidence.add("SUPPLEMENTARY controlled DOM events through the production handlers", {
    actuator: "page-script dispatchEvent, not native input",
    events: dispatched,
  });
  expect(
    dispatched.map((event) => event.trusted),
    "the controlled events are script events"
  ).toEqual([false, false]);
}

/** SUPPLEMENTARY, never native input: a page-script `compositionend` with no data, dispatched on
 *  the editor root held from before the end, which may have left the page since. */
async function dispatchControlledEnd(
  root: ElementHandle<HTMLElement | SVGElement> | undefined,
  evidence: FlowEvidence,
  when: string
): Promise<void> {
  if (root === undefined) throw new Error("the controlled end has no held editor root");
  evidence.add(
    `SUPPLEMENTARY controlled ${when}, not native input`,
    await root.evaluate((node) => {
      const event = new CompositionEvent("compositionend", { bubbles: true, data: "" });
      const accepted = node.dispatchEvent(event);
      return {
        type: event.type,
        data: event.data,
        trusted: event.isTrusted,
        accepted,
        connected: node.isConnected,
      };
    })
  );
}
export async function priorityScenario(
  page: Page,
  scenario: SaveScenario,
  evidence: FlowEvidence,
  repaired: boolean,
  process?: DispatchProcess,
  host?: PriorityHost
): Promise<PriorityObservation> {
  const on = process === undefined ? {} : { process };
  const timingA = repaired && scenario.name === "O-B-A-readable-before-timer-commit";
  let timingAOwn: SaveWrite | undefined;
  let timingAEnd = -1;
  const fixture = flowFixtures.find((one) => one.key === scenario.fixture);
  let firstPeerAt: number | undefined;
  let holdingWrites = scenario.order === "before-timer";
  const heldWrites = Promise.withResolvers<void>();
  const releaseWrites = () => {
    holdingWrites = false;
    heldWrites.resolve();
  };
  if (!fixture) throw new Error("missing flow fixture");
  const priority = await createPriority({ owner: "alice", title: `Flow ${scenario.name}` }, on);
  const stored = async () =>
    (await listPriorities({}, { ...on, headers: { "Dispatch-Trees": "1" } })).priorities?.find(
      (one) => one.id === priority.id
    );
  if (scenario.arrival && host === undefined)
    await page.route(`**/api/v1/priorities/${priority.id}`, async (route) => {
      if (route.request().method() === "PATCH" && holdingWrites) await heldWrites.promise;
      await route.fallback();
    });
  const writes: SaveWrite[] = [];
  const observations: { text: string; exact: unknown; at: number }[] = [];
  const pending = new Map<object, SaveWrite>();
  const requests: { method: string; path: string; nodeAt: number }[] = [];
  page.on("request", (request) => {
    const { pathname, search } = new URL(request.url());
    const read =
      request.method() === "GET" &&
      (pathname === "/api/v1/priorities" || pathname === ROUND_TRIP_READ);
    const write = request.method() === "PATCH" && pathname === `/api/v1/priorities/${priority.id}`;
    if (read || write)
      requests.push({ method: request.method(), path: `${pathname}${search}`, nodeAt: Date.now() });
  });
  page.on("request", (request) => {
    if (
      request.method() !== "PATCH" ||
      !request.url().endsWith(`/api/v1/priorities/${priority.id}`)
    )
      return;
    const input = request.postDataJSON() as {
      description?: string;
      expected?: { description?: string | string[] };
    };
    if (input.description === undefined) return;
    const expected = input.expected?.description;
    const write: SaveWrite = {
      text: input.description,
      expected: expected === undefined ? [] : typeof expected === "string" ? [expected] : expected,
      key: request.headers()["idempotency-key"] ?? null,
      at: Date.now(),
    };
    writes.push(write);
    pending.set(request, write);
    evidence.add("save sent", write);
  });
  page.on("requestfailed", (request) => {
    const write = pending.get(request);
    if (write) {
      write.failure = request.failure()?.errorText ?? "request failed";
      evidence.add("save transport failure", { ...write });
    }
  });
  page.on("response", (response) => {
    const write = pending.get(response.request());
    if (write) {
      write.status = response.status();
      write.answeredAt = Date.now();
      evidence.add("save answer", { ...write });
    }
    if (write)
      void response
        .text()
        .then((body) =>
          evidence.add("actual save response body", { status: response.status(), body })
        );
    if (
      response.request().method() === "GET" &&
      new URL(response.url()).pathname === "/api/v1/priorities"
    ) {
      void response
        .json()
        .then(
          (body: {
            priorities?: { id: string; description: string; description_tree_exact?: boolean }[];
          }) => {
            const priorityRead = body.priorities?.find((one) => one.id === priority.id);
            if (priorityRead) {
              const observation = {
                text: priorityRead.description,
                exact: priorityRead.description_tree_exact,
                at: Date.now(),
              };
              observations.push(observation);
              evidence.add("server text delivered", { ...observation, body: priorityRead });
            }
          }
        );
    }
  });
  // The feed starts at the page's own event head (`whoami`), so each such frame is the event of a
  // write made once the page is open; a jump of the page's clock before a write's event reaches
  // the page fires none of the read that event schedules.
  const frames = watchFrameTexts(page);
  const hear = (login: string, count: number, label: string) =>
    expect
      .poll(() => frames.filter((frame) => priorityUpdateBy(frame, priority.id, login)).length, {
        message: `${label}: the live event of the write never reached the page`,
      })
      .toBeGreaterThanOrEqual(count);
  await preparePage(page);
  await page.clock.install();
  await observePriorityDelivery(page, priority.id, timingA);
  const inRow = scenario.end === "disclosure" || scenario.end === "virtualized";
  if (scenario.end === "virtualized")
    for (let index = 0; index < 45; index++)
      await createPriority(
        { owner: "alice", title: `Scroll flow ${index}`, description: sources.plain },
        on
      );
  if (host) await host.open(page, priority.id);
  else await page.goto(inRow ? "/priorities" : `/priorities/${priority.id}`);
  if (inRow)
    await page.getByRole("button", { name: `Open #1 Flow ${scenario.name}`, exact: true }).click();
  const editor = page.getByRole("textbox", {
    name: inRow ? "Description of #1" : "Description",
    exact: true,
  });
  await heldEditor(editor);
  await pauseClock(page);
  if (host) await page.clock.runFor(MIN_REFETCH_INTERVAL_MS + BATCH_WINDOW_MS);
  await observeEditor(editor);
  const attached = await attachPriorityConsumer(editor);
  evidence.add("actual PriorityDescription consumer of the server text", {
    clock: "page",
    ...attached,
  });
  expect(attached.hook, "React finds the observer's developer-tools hook as it loads").toBe(
    "installed"
  );
  expect(
    attached.input?.identified,
    "the nearest function component above the editor's box carries PriorityDescription's props"
  ).toBe(true);
  if (fixture.key === "six" || fixture.key === "seven")
    await sinkFollowingItem(page, editor, fixture);
  else await nativePaste(page, editor, sources[scenario.fixture]);
  await expect(editor).toContainText(fixture.html.split("\n")[1] ?? "");
  const base = (await stored())?.description ?? "";
  evidence.add("pre-arrival base B", { text: base });
  if (scenario.interleaving === 3 || scenario.interleaving === 2) {
    await selectHTML(editor, fixture.html);
    await page.keyboard.type("Zed");
  }
  let releaseAnswer: (() => void) | undefined;
  if (scenario.interleaving === 2) {
    const ready = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    releaseAnswer = release.resolve;
    await page.route(
      `**/api/v1/priorities/${priority.id}`,
      async (route) => {
        if (route.request().method() !== "PATCH") return route.fallback();
        const answer = await route.fetch();
        ready.resolve();
        await release.promise;
        await route.fulfill({ response: answer });
      },
      { times: 1 }
    );
    await page.clock.runFor(SAVE_WAIT);
    await ready.promise;
  }
  if (scenario.interleaving === 3) await placeCaretIn(editor, "after", "before");
  else await selectHTML(editor, fixture.html);
  if (scenario.input === "native-marked") await page.keyboard.press("ControlOrMeta+b");
  const controlled = scenario.input === "controlled-empty";
  const chromeBefore = await accessChrome(editor);
  const beforeNative = await flowEditorSnapshot(editor);
  const startEvents = (await editorEvents(page)).length;
  const restoring =
    scenario.interleaving === 1 && scenario.end === "cancel" && scenario.input === undefined;
  const baseline = restoring ? bothWriters(beforeNative) : undefined;
  if (baseline !== undefined)
    evidence.add("actual pre-input live state and its baseline writers", {
      state: beforeNative,
      chrome: chromeBefore,
      ...baseline,
    });
  const cdp = controlled ? undefined : await compose(page, "Composed");
  const nativeIme = (): CDPSession => {
    if (cdp === undefined)
      throw new Error("a SUPPLEMENTARY controlled preparation has no native composition to update");
    return cdp;
  };
  const allLocal: string[] = [];
  try {
    if (controlled) await startControlledEmptyPreparation(editor, evidence);
    await expect.poll(async () => (await flowEditorSnapshot(editor)).composing).toBe(true);
    const starts = (await editorEvents(page)).slice(startEvents) as {
      kind: string;
      trusted?: boolean;
    }[];
    expect(
      starts.filter((event) => event.kind === "compositionstart").map((event) => event.trusted),
      controlled
        ? "the SUPPLEMENTARY start is one page-script event, never native input"
        : "native IME starts with one trusted browser compositionstart"
    ).toEqual([!controlled]);
    const active = await evidence.capture(
      editor,
      controlled
        ? "SUPPLEMENTARY controlled empty preparation before saves"
        : "composition before saves"
    );
    allLocal.push(active.markdown);
    if (repaired && controlled) {
      expectOwnedEmptyPreparation(
        active.doc,
        beforeNative.doc,
        fixture,
        "SUPPLEMENTARY controlled preparation"
      );
      expect(
        await caretBesideHtml(editor, fixture.html),
        "the caret stands in the owned empty preparation"
      ).toEqual({ empty: true, sameHolder: true, blocksBeforeHtml: 1, offset: 0, parentSize: 0 });
      expect(
        await publicLifecycle(editor),
        "the public lifecycle holds the composition and its empty preparation"
      ).toEqual({ composition: "pending", emptyPreparation: "pending" });
    } else if (repaired && scenario.interleaving !== 3) expectFlow(active.doc, fixture, "Composed");
    releaseAnswer?.();
    const timer = async () => {
      const count = writes.length;
      const pendingWrite = writes.some(
        (write) => write.status === undefined && write.failure === undefined
      );
      await spendPageClock(
        page,
        SAVE_WAIT,
        () =>
          writes.filter((write) => write.status === undefined && write.failure === undefined)
            .length,
        0,
        "the timer's actual requests settle"
      );
      if (repaired && controlled)
        expect(writes.length, "the owned empty preparation holds the save").toBe(count);
      else if (repaired) {
        await expect
          .poll(() => writes.length)
          .toBeGreaterThanOrEqual(pendingWrite ? count : count + 1);
        await expect.poll(() => writes.at(-1)?.status).toBe(200);
        const state = await flowEditorSnapshot(editor);
        expectFlow(
          bothWriters({ ...state, markdown: writes.at(-1)?.text ?? "" }).liveReading,
          fixture
        );
      }
    };
    const deliveryState = async () => ({
      snapshot: await flowEditorSnapshot(editor),
      chrome: await accessChrome(editor),
      requests: requests.length,
      savePath: await savePathCalls(page),
      events: (await editorEvents(page)).length,
    });
    const receipts: { label: string; text: string; input: ReceiptRecord }[] = [];
    /** Waits for the page to parse the read that carries `text`, then for the description's own
     *  component to receive that text, reading and exactness. The query client tells its
     *  subscribers through a zero-delay timer, which the paused page clock holds, so a receipt not
     *  yet made gets at most two bounded steps of the page's clock: 0 ms, which runs a zero-delay
     *  timer set outside a jump, then 1 ms, since Playwright 1.64.1's clock dates a zero-delay
     *  timer set while a jump runs the page's timers one tick later. A step is an actuator and
     *  proves nothing: the page's own records are the witness, and the step must start no request,
     *  run no save path and change neither the composition nor access. */
    const deliver = async (text: string, label: string, from: number) => {
      let parsed: ConsumptionRecord | undefined;
      await expect
        .poll(
          async () => {
            parsed = (await deliveryRecords(page, from))
              .filter(isConsumption)
              .find((one) => one.text === text);
            return parsed !== undefined;
          },
          { message: `${label}: the page never parsed a priorities answer carrying this text` }
        )
        .toBe(true);
      if (parsed === undefined) throw new Error(`${label}: the page parsed no answer`);
      const consumption = parsed;
      const receive = async () =>
        (await deliveryRecords(page, consumption.position + 1))
          .filter(isReceipt)
          .find((one) => sameInput(one, consumption));
      // The log only grows, so a receipt recorded by now stays recorded; one not made yet is what
      // the bounded page-clock steps below are for.
      let receipt = await receive();
      let step: "none" | 0 | 1 = "none";
      if (receipt === undefined) {
        // `spendPageClock`'s read round trip (`requestRoundTrip` of `e2e/round-trips.ts`), made
        // with no jump, so every request the page started before the step is in the watch.
        await page.evaluate(async (path) => {
          await (await fetch(path)).text();
        }, ROUND_TRIP_READ);
        const before = await deliveryState();
        for (const ms of [0, 1] as const) {
          step = ms;
          const sent = requests.length;
          // Resetting the date behind the last fetch makes query-refresh count a later event as
          // already answered. This bounded delivery step keeps the page's date moving forward.
          await page.clock.runFor(ms);
          await page.evaluate(async (path) => {
            await (await fetch(path)).text();
          }, ROUND_TRIP_READ);
          await expect
            .poll(() => requests.slice(sent).some((one) => one.path === ROUND_TRIP_READ), {
              message: `${label}: the read round trip after the ${ms} ms step never reached the request watch`,
            })
            .toBe(true);
          receipt = await receive();
          if (receipt !== undefined) break;
        }
        const after = await deliveryState();
        const stepEvents = ((await editorEvents(page)) as RecordedEvent[]).slice(before.events);
        const stepRequests = requests
          .slice(before.requests)
          .filter((one) => one.path !== ROUND_TRIP_READ);
        evidence.add(`${label}: bounded page-clock delivery step`, {
          step,
          clocks: "page for the step and the editor's records; node for the request watch",
          requests: stepRequests,
          savePath: { calls: after.savePath - before.savePath, counted: attached.savePath },
          events: stepEvents.map((event) => event.kind),
          before: { composing: before.snapshot.composing, chrome: before.chrome },
          after: { composing: after.snapshot.composing, chrome: after.chrome },
        });
        if (repaired) {
          expect(
            stepRequests,
            `${label}: the delivery step sends no write and no priorities read`
          ).toEqual([]);
          expect(
            after.savePath - before.savePath,
            `${label}: no save path runs in the delivery step`
          ).toBe(0);
          expect(
            after.snapshot,
            `${label}: the delivery step leaves the composition as it was`
          ).toEqual(before.snapshot);
          expect(after.chrome, `${label}: the delivery step leaves access as it was`).toEqual(
            before.chrome
          );
          expect(
            stepEvents.filter((event) => INTERRUPTIONS.has(event.kind)).map((event) => event.kind),
            `${label}: the delivery step neither redraws nor applies access nor settles`
          ).toEqual([]);
        }
      }
      const latest = await consumerProps(page);
      evidence.add(`${label}: PriorityDescription delivery`, {
        clocks: "node for this process's read of the answer; page for the parse and the receipt",
        node: observations.at(-1),
        page: { parsed: consumption, receipt: receipt ?? null, latest },
        step,
      });
      if (receipt === undefined)
        throw new Error(`${label}: no PriorityDescription commit received the parsed answer`);
      expect(receipt.order, `${label}: the receipt is in the event log`).toBeGreaterThanOrEqual(0);
      receipts.push({ label, text, input: receipt });
      if (repaired) {
        await expect
          .poll(() => accessChrome(editor), { message: `${label}: access is unchanged at receipt` })
          .toEqual(chromeBefore);
        expect(
          (await flowEditorSnapshot(editor)).composing,
          `${label}: the editor composes at its receipt`
        ).toBe(true);
      }
    };
    let peerWrites = 0;
    const peer = async (text: string, label: string) => {
      firstPeerAt ??= Date.now();
      const from = (await deliveryRecords(page)).length;
      await patchPriority(priority.id, { description: text }, { ...on, login: "bob" });
      peerWrites += 1;
      await hear("bob", peerWrites, label);
      evidence.add(label, { text, stored: await stored() });
      if (host) {
        const textWhileWaiting = (await flowEditorSnapshot(editor)).doc;
        evidence.add(
          controlled
            ? "the SUPPLEMENTARY controlled preparation holds the timer while real peer reads arrive"
            : "native input holds the timer while real peer reads arrive",
          { doc: textWhileWaiting }
        );
        for (
          let tick = 0;
          tick < 2 * Math.ceil((MIN_REFETCH_INTERVAL_MS + BATCH_WINDOW_MS) / 100) &&
          observations.at(-1)?.text !== text;
          tick++
        ) {
          if (cdp) {
            const composingText = tick % 2 === 0 ? "Composed " : "Composed";
            await cdp.send("Input.imeSetComposition", {
              text: composingText,
              selectionStart: composingText.length,
              selectionEnd: composingText.length,
            });
          }
          await page.clock.runFor(100);
          await page.evaluate(() => Promise.resolve());
        }
        if (cdp)
          await cdp.send("Input.imeSetComposition", {
            text: "Composed",
            selectionStart: 8,
            selectionEnd: 8,
          });
      } else await page.clock.runFor(MIN_REFETCH_INTERVAL_MS + BATCH_WINDOW_MS);
      await expect
        .poll(() => observations.at(-1)?.text, { message: `${label} never arrived at the reader` })
        .toBe(text);
      await deliver(text, label, from);
    };
    if (
      scenario.order === "after-timer" ||
      scenario.interleaving === 1 ||
      scenario.interleaving === 3
    )
      await timer();
    if (scenario.order === "after-timer" && scenario.returnBase) holdingWrites = true;
    if (scenario.interleaving === 1 && cdp) {
      const landed = (await stored())?.description;
      await cdp.send("Input.imeSetComposition", {
        text: "Composed again",
        selectionStart: 14,
        selectionEnd: 14,
      });
      await timer();
      if (repaired) expect(writes.at(-1)?.expected).toContain(landed);
    }
    if (scenario.arrival) {
      await peer(sources[scenario.arrival], "peer O saved");
      if (repaired) {
        await expect.poll(() => accessChrome(editor)).toEqual(chromeBefore);
        expect((await flowEditorSnapshot(editor)).composing).toBe(true);
      }
      if (scenario.returnBase) await peer(base, "peer B saved after O");
      if (scenario.returnBase !== "A") releaseWrites();
      if (scenario.returnBase === "B") {
        const ime = nativeIme();
        await ime.send("Input.imeSetComposition", {
          text: "Composed own",
          selectionStart: 12,
          selectionEnd: 12,
        });
        const ownText = (await flowEditorSnapshot(editor)).markdown;
        await timer();
        if (repaired)
          await expect
            .poll(() => writes.some((write) => write.text === ownText && write.status === 200))
            .toBe(true);
        const own = (await stored())?.description;
        await hear(
          "alice",
          writes.filter((write) => write.status === 200).length,
          "own write read back during composition"
        );
        await page.clock.runFor(MIN_REFETCH_INTERVAL_MS + BATCH_WINDOW_MS);
        if (repaired) await expect.poll(() => observations.at(-1)?.text).toBe(own);
        evidence.add("own write read back during composition", { text: own });
        await ime.send("Input.imeSetComposition", {
          text: "Composed again",
          selectionStart: 14,
          selectionEnd: 14,
        });
        await timer();
        if (repaired) expect(writes.at(-1)?.expected).toContain(own);
        if (scenario.newerPeer) await peer(sources.unreadable, "newer peer after own write");
      } else if (
        scenario.order === "before-timer" &&
        !scenario.dueEmpty &&
        scenario.returnBase !== "A"
      ) {
        await page.clock.runFor(SAVE_WAIT);
        if (repaired) {
          await expect.poll(() => writes.length).toBeGreaterThanOrEqual(1);
          await expect.poll(() => writes.at(-1)?.status).toBe(409);
        }
      }
    }
    if (scenario.dueEmpty) {
      const count = writes.length;
      await page.clock.runFor(SAVE_WAIT);
      if (repaired)
        expect(writes.length, "the owned empty preparation holds the due timer save").toBe(count);
    }
    if (repaired)
      expect(
        (await flowEditorSnapshot(editor)).composing,
        "access, answers and waiting arrivals must not interrupt native composition"
      ).toBe(true);
    if (repaired) {
      const native = (await editorEvents(page)) as { kind: string }[];
      expect(
        native.filter((event) => event.kind === "compositionstart"),
        "composition must not be silently restarted while replies arrive"
      ).toHaveLength(1);
      expect(
        native.filter((event) => event.kind === "compositionend"),
        "no native end precedes the chosen settlement event"
      ).toHaveLength(0);
    }
    allLocal.push((await flowEditorSnapshot(editor)).markdown);
    evidence.add("before settlement", {
      writes: [...writes],
      events: await editorEvents(page),
      chrome: await accessChrome(editor),
      stored: await stored(),
    });
    const inputs = (await deliveryRecords(page)).filter(isReceipt);
    // Receipts are witnessed already; this snapshot binds the input at the immediately following end command.
    const beforeEnd = await consumerProps(page);
    evidence.add("PriorityDescription input immediately before the end command", {
      clock: "page",
      latest: beforeEnd,
      received: inputs,
      witnessed: receipts.map(({ label, input }) => ({ label, order: input.order })),
    });
    if (repaired && receipts.length > 0) {
      const recorded = (await editorEvents(page)) as RecordedEvent[];
      for (const { label, input } of receipts) {
        const since = recorded.slice(input.order);
        expect(
          since.filter((event) => INTERRUPTIONS.has(event.kind)).map((event) => event.kind),
          `${label}: from its receipt to the end command nothing redraws, applies access or settles`
        ).toEqual([]);
        expect(
          since.filter((event) => event.composing === false).map((event) => event.kind),
          `${label}: the editor composes from its receipt to the end command`
        ).toEqual([]);
      }
      await expect
        .poll(() => accessChrome(editor), {
          message: "access is unchanged from the receipts to the end command",
        })
        .toEqual(chromeBefore);
      if (scenario.newerPeer) {
        const newer = receipts.at(-1)?.input;
        expect(
          [beforeEnd?.description, beforeEnd?.descriptionTree, beforeEnd?.descriptionTreeExact],
          "the newer peer's text, reading and exactness are the latest input at the end command"
        ).toEqual([newer?.description, newer?.descriptionTree, newer?.descriptionTreeExact]);
      }
    }
    if (timingA) {
      const receivedB = receipts.at(-1)?.input;
      expect(
        receipts.map(({ label }) => label),
        "Timing A witnesses O then B"
      ).toEqual(["peer O saved", "peer B saved after O"]);
      expect(receivedB?.description, "Timing A receives the original B").toBe(base);
      expect(
        [beforeEnd?.description, beforeEnd?.descriptionTree, beforeEnd?.descriptionTreeExact],
        "B's text, reading and exactness are the latest input at the end command"
      ).toEqual([
        receivedB?.description,
        receivedB?.descriptionTree,
        receivedB?.descriptionTreeExact,
      ]);
      expect(
        inputs.filter((input) => writes.some((write) => write.text === input.description)),
        "no newer own server text reached the component before the end command"
      ).toEqual([]);
      const own = [...pending.values()].filter((write) => write.text === allLocal.at(-1));
      expect(own, "Timing A has one already-sent own write").toHaveLength(1);
      timingAOwn = own[0];
      expect(timingAOwn?.key, "the held own write has its request's idempotency key").toEqual(
        expect.any(String)
      );
      expect(timingAOwn?.text, "the held own text is distinct from B").not.toBe(base);
      expect(holdingWrites, "Timing A keeps its existing own-write gate closed").toBe(true);
    }
    // Every event before the end command is logged by now, so this count is where settlement starts.
    const settlementEventStart = (await editorEvents(page)).length;
    const heldRoot = controlled ? await editor.elementHandle() : undefined;
    if (scenario.end === "commit" || scenario.end === "cancel") {
      if (scenario.end === "cancel" && controlled)
        await dispatchControlledEnd(heldRoot, evidence, "cancellation");
      else
        await endComposition(
          nativeIme(),
          scenario.end,
          scenario.returnBase === "B" || scenario.interleaving === 1 ? "Composed again" : "Composed"
        );
    } else if (scenario.end === "permission") {
      const button = page.getByRole("button", { name: "Set canWrite false", exact: true });
      await button.evaluate((node) => {
        node.addEventListener(
          "click",
          () => {
            const root = document.querySelector('[role="textbox"][aria-label="Description"]');
            const handle = root === null ? undefined : window.__dispatchEditorHandles?.get(root);
            const target = window as typeof window & { __htmlFlowEvents?: unknown[] };
            target.__htmlFlowEvents?.push({
              kind: "public permission click",
              composing: handle?.view.composing,
            });
          },
          { capture: true, once: true }
        );
      });
      await button.click();
      const click = ((await editorEvents(page)) as { kind: string; composing?: boolean }[]).find(
        (event) => event.kind === "public permission click"
      );
      expect(
        click?.composing,
        "the public permission input must change during native composition, not after a focus-induced commit"
      ).toBe(true);
      await expect(page.locator('output[aria-label="Public canWrite"]')).toHaveText("false");
    } else if (scenario.end === "pagehide") await page.goto("/priorities");
    else if (scenario.end === "disclosure")
      await page
        .getByRole("button", { name: `Close #1 Flow ${scenario.name}`, exact: true })
        .click();
    else {
      const scroll = page.getByTestId("priorities-table-scroll");
      await scroll.evaluate((node) => {
        node.scrollTop = node.scrollHeight;
      });
      await expect(editor).toHaveCount(0);
    }
    if (timingA) {
      await expect
        .poll(
          async () =>
            ((await editorEvents(page)) as RecordedEvent[])
              .slice(settlementEventStart)
              .some((event) => event.kind === "compositionend"),
          { message: "Timing A observes compositionend before releasing the held own write" }
        )
        .toBe(true);
      // The native end was observed; entries through it cannot change while the own write remains held.
      const events = (await editorEvents(page)) as RecordedEvent[];
      timingAEnd = events.findIndex(
        (event, index) => index >= settlementEventStart && event.kind === "compositionend"
      );
      const settling = events.slice(settlementEventStart, timingAEnd + 1);
      const draws = settling.filter((event) => DRAWS.has(event.kind));
      const access = settling.findIndex((event) => event.kind === "setAccess");
      const drawn = settling.findIndex((event) => DRAWS.has(event.kind));
      // Only receipts through the observed native end are considered; later entries cannot change that prefix.
      const received = (await deliveryRecords(page))
        .filter(isReceipt)
        .filter((input) => input.order <= timingAEnd);
      const receivedB = receipts.at(-1)?.input;
      const unreadable =
        beforeEnd?.descriptionTree !== undefined && beforeEnd?.descriptionTreeExact === false;
      evidence.add("Timing A: native-end checkpoint with own write still held", {
        clock: "page event order; no Node/page timestamp comparison",
        settlementEventStart,
        compositionend: { index: timingAEnd, event: events[timingAEnd] },
        endCommand: { method: "Input.insertText", text: "Composed" },
        inputAtEndCommand: beforeEnd,
        latestReceipt: received.at(-1),
        heldOwnWrite: timingAOwn === undefined ? null : { ...timingAOwn },
        gateClosed: holdingWrites,
        events: events.map((event, index) => ({ index, event })).slice(settlementEventStart),
      });
      expect(holdingWrites, "the own write remains held through observed compositionend").toBe(
        true
      );
      expect(
        timingAOwn?.status,
        "the held own write has not answered at native end"
      ).toBeUndefined();
      expect(
        timingAOwn?.failure,
        "the held own write has not failed at native end"
      ).toBeUndefined();
      expect(
        (await deliveryRecords(page)).filter((record) => record.kind === PRIORITY_WRITE_ANSWER),
        "the page received no own answer before the native-end checkpoint"
      ).toEqual([]);
      expect(
        draws,
        "Timing A has exactly one B settlement draw through compositionend"
      ).toHaveLength(1);
      expect(draws[0]?.kind, "settlement draws B in its received form").toBe(
        unreadable ? "setDocumentJSON" : "setMarkdown"
      );
      expect(draws[0]?.args?.[0], "the settlement draw has B's received argument").toEqual(
        unreadable ? beforeEnd?.descriptionTree : beforeEnd?.description
      );
      expect(access, "settlement applies B's access").toBeGreaterThanOrEqual(0);
      expect(settling[access]?.args?.[0], "access follows B's received exactness").toBe(
        beforeEnd?.canWrite === true && !unreadable ? "edit" : "read"
      );
      expect(drawn, "B is drawn after access is applied").toBeGreaterThan(access);
      expect(timingAEnd - settlementEventStart, "B is drawn before compositionend").toBeGreaterThan(
        drawn
      );
      expect(events[timingAEnd]?.composing, "the observed end leaves composition").toBe(false);
      if (receivedB === undefined) throw new Error("Timing A has no witnessed B receipt");
      for (const input of received.filter((input) => input.order >= receivedB.order))
        expect(
          [input.description, input.descriptionTree, input.descriptionTreeExact],
          "B remains the latest component input through the complete native-end interval"
        ).toEqual([
          receivedB.description,
          receivedB.descriptionTree,
          receivedB.descriptionTreeExact,
        ]);
      expect(
        events.slice(timingAEnd + 1).filter((event) => DRAWS.has(event.kind)),
        "no delayed settlement draw precedes release of the own-write gate"
      ).toEqual([]);
    }
    releaseWrites();
    await page.clock.runFor(SAVE_WAIT);
    await expect
      .poll(
        () =>
          writes.filter((write) => write.status === undefined && write.failure === undefined)
            .length,
        { message: "every write the page sent answers before the stored read" }
      )
      .toBe(0);
    // Every write the page sent has answered just above, so this is the server's settled text.
    const server = await stored();
    evidence.add("after settlement", {
      stored: server,
      writes,
      events: await editorEvents(page),
      allLocal,
    });
    if (repaired && ((scenario.arrival && !scenario.returnBase) || scenario.newerPeer)) {
      expect(server?.description).toBe(
        sources[scenario.newerPeer ? "unreadable" : (scenario.arrival ?? "readable")]
      );
      for (const write of writes.filter((one) => one.status === 200))
        expect(write.expected).not.toContain(sources[scenario.arrival ?? "readable"]);
    }
    let restored: RestoredCancellation | undefined;
    if (repaired && baseline !== undefined) {
      const restoredLog = (await editorEvents(page)) as RecordedEvent[];
      restored = expectRestoredCancellation(
        restoredLog,
        startEvents,
        settlementEventStart,
        beforeNative,
        baseline,
        fixture
      );
      evidence.add("restored cancellation checkpoint", {
        attribution: "the conditional empty-restoration checkpoint, not repaired R1 success",
        records: {
          settleCompositionNow: restored.settle,
          setAccess: restored.access,
          compositionend: restored.ended,
        },
        preparation: restored.preparation,
        restoredWriters: restored.restoredWriters,
      });
      expect(server?.description, "the final stored answer is the exact pre-edit live bytes").toBe(
        beforeNative.markdown
      );
      expect(writes.at(-1)?.text, "the final save carries the exact pre-edit live bytes").toBe(
        beforeNative.markdown
      );
    }
    if (repaired && server?.description?.includes(fixture.html.split("\n")[1] ?? "")) {
      const written = bothWriters({ ...active, markdown: server.description });
      // Restoring the pending preparation restores the pre-edit tight spacing too, whose unchanged
      // reading already takes a following child list into the HTML.
      if (restored !== undefined && baseline !== undefined && "child" in fixture) {
        evidence.add("stored answer read as the unchanged pre-edit baseline", {
          attribution: "the unchanged pre-edit reading, not a repaired boundary",
          written,
          baseline,
        });
        for (const writer of ["liveReading", "headlessReading"] as const)
          expect(
            withoutBlockIds(written.liveReading),
            `the stored answer reads as the pre-edit ${writer}, apart from new block ids`
          ).toEqual(withoutBlockIds(baseline[writer]));
      } else expectFlow(written.liveReading, fixture);
    }
    if (repaired && scenario.input !== undefined && scenario.interleaving === 5)
      expect(
        server?.description,
        controlled
          ? "the leave write stores the description without the owned preparation or its spacing"
          : "the leave write stores the composed marked words"
      ).toBe(controlled ? beforeNative.markdown : allLocal.at(-1));
    if (
      scenario.end === "pagehide" ||
      scenario.end === "disclosure" ||
      scenario.end === "virtualized" ||
      scenario.end === "permission"
    ) {
      const count = writes.length;
      if (cdp) await endComposition(cdp, "cancel");
      else if (scenario.end !== "pagehide")
        await dispatchControlledEnd(heldRoot, evidence, "late compositionend after the end");
      else
        evidence.add("SUPPLEMENTARY late controlled compositionend not sent", {
          reason: "pagehide replaced the document that held the editor",
        });
      await page.clock.runFor(SAVE_WAIT);
      if (repaired)
        expect(writes.length, "late compositionend must not repeat a leave save").toBe(count);
    }
    if (repaired && (scenario.end === "commit" || scenario.end === "cancel")) {
      // All sent writes have answered; this fixes the complete log examined by the final draw assertions.
      const events = (await editorEvents(page)) as RecordedEvent[];
      const draws = events
        .slice(settlementEventStart)
        .filter((event) => event.kind === "setMarkdown" || event.kind === "setDocumentJSON");
      if (!timingA) expect(draws.length).toBeLessThanOrEqual(1);
      if (scenario.newerPeer) {
        const unreadable =
          beforeEnd?.descriptionTree !== undefined && beforeEnd?.descriptionTreeExact === false;
        const settling = events.slice(settlementEventStart);
        const access = settling.findIndex((event) => event.kind === "setAccess");
        const drawn = settling.findIndex((event) => DRAWS.has(event.kind));
        const ended = settling.findIndex((event) => event.kind === "compositionend");
        expect(draws, "the newer peer's input is the sole settlement draw").toHaveLength(1);
        expect(draws[0]?.kind, "the newer peer's input is drawn in its received form").toBe(
          unreadable ? "setDocumentJSON" : "setMarkdown"
        );
        expect(
          draws[0]?.args?.[0],
          "the settlement draw is the newer peer's received input"
        ).toEqual(unreadable ? beforeEnd?.descriptionTree : beforeEnd?.description);
        expect(settling[access]?.args?.[0], "settlement applies the newer peer's access").toBe(
          unreadable ? "read" : "edit"
        );
        expect(access, "settlement applies access").toBeGreaterThanOrEqual(0);
        expect(drawn, "the newer peer's input is drawn after access").toBeGreaterThan(access);
        expect(ended, "the newer peer's input is drawn before compositionend").toBeGreaterThan(
          drawn
        );
      }
      if (restored !== undefined && baseline !== undefined) {
        const settled = restored.settle;
        const drawAt = events.findIndex((event, index) => index > settled && DRAWS.has(event.kind));
        // The answer's arrival path may draw the server's reading of the restored bytes. Every
        // write the page sent has answered and the stored read returned before this log was read.
        const baselineDraw = drawAt === -1 ? undefined : events[drawAt];
        if (baselineDraw !== undefined) {
          expect(baselineDraw.markdown, "the later draw's live bytes are the baseline bytes").toBe(
            beforeNative.markdown
          );
          for (const writer of ["liveReading", "headlessReading"] as const)
            expect(
              withoutBlockIds(baselineDraw.doc ?? { type: "missing" }),
              `the later draw is the baseline ${writer}, apart from the reader's new block ids`
            ).toEqual(withoutBlockIds(baseline[writer]));
          const received = events
            .slice(0, drawAt)
            .filter((event) => event.kind === CONSUMER_RECEIPT);
          // Before any change of its props, the component holds those it held at the attach.
          const input = received.at(-1) ?? attached.input;
          const unreadable =
            input?.descriptionTree !== undefined && input?.descriptionTreeExact === false;
          const writable = input?.canWrite === true && !unreadable;
          evidence.add("later draw of the unchanged baseline reading", {
            attribution: "the unchanged pre-edit baseline reading, not a repaired child list",
            draw: { index: drawAt, kind: baselineDraw.kind, markdown: baselineDraw.markdown },
            input,
            access: writable ? "edit" : "read",
          });
          await expect
            .poll(async () => (await accessChrome(editor)).readOnly, {
              message: "the later draw's access follows the exactness received with its text",
            })
            .toBe(String(!writable));
          if (writable) await expect(editor).not.toHaveAttribute("aria-readonly", "true");
          else await expect(editor).toHaveAttribute("aria-readonly", "true");
          if (unreadable) await expect(page.getByText(UNREADABLE, { exact: false })).toBeVisible();
        }
      }
      if (repaired && scenario.arrival && !scenario.returnBase) expect(draws).toHaveLength(1);
      if (scenario.returnBase && !scenario.newerPeer) {
        expect(
          draws.filter(
            (event) =>
              event.kind === "setMarkdown" &&
              event.args?.[0] === sources[scenario.arrival ?? "readable"]
          )
        ).toEqual([]);
      }
      if (scenario.arrival && !scenario.returnBase) {
        if (scenario.arrival === "unreadable") {
          await expect(editor).toHaveAttribute("aria-readonly", "true");
          await expect(page.getByText(UNREADABLE, { exact: false })).toBeVisible();
          expect((await accessChrome(editor)).readOnly).toBe("true");
        }
      }
    }
    if (baseline !== undefined) {
      const orderLog = (await editorEvents(page)) as RecordedEvent[];
      evidence.add("restored cancellation order", {
        clocks: "page: the page's event log order and clock; node: the request watch's clock",
        crossClockOrder: "none claimed",
        page: orderLog
          .map((event, index) => ({ event, index }))
          .filter(({ event, index }) => index >= settlementEventStart && ORDERED.has(event.kind))
          .map(({ event, index }) => ({
            index,
            kind: event.kind,
            pageAt: event.at,
            access: event.kind === "setAccess" ? event.args?.[0] : undefined,
            text: event.description ?? event.text,
            trusted: event.trusted,
          })),
        node: writes.map(({ text, status, at, answeredAt }) => ({
          text,
          status,
          nodeSentAt: at,
          nodeAnsweredAt: answeredAt,
        })),
        nativeCommands: ["Composed", "Composed again", ""].map((text) => ({
          method: "Input.imeSetComposition",
          text,
        })),
        nativeEvents: orderLog
          .slice(startEvents)
          .filter((event) => event.trusted !== undefined)
          .map(({ kind, inputType, data, trusted, composing }) => ({
            kind,
            inputType,
            data,
            trusted,
            composing,
          })),
      });
    }
    if (repaired && scenario.arrival && (!scenario.returnBase || scenario.end === "permission")) {
      const expectedLocal =
        scenario.end === "cancel" || controlled ? beforeNative.markdown : allLocal.at(-1);
      if (
        expectedLocal !== undefined &&
        !writes.some((write) => write.status === 200 && write.text === expectedLocal)
      ) {
        if (
          scenario.end === "pagehide" ||
          scenario.end === "disclosure" ||
          scenario.end === "virtualized"
        ) {
          if (scenario.end === "virtualized")
            await page.getByTestId("priorities-table-scroll").evaluate((node) => {
              node.scrollTop = 0;
            });
          await page
            .getByRole("button", { name: `Open #1 Flow ${scenario.name}`, exact: true })
            .click();
          await heldEditor(page.getByRole("textbox", { name: "Description of #1", exact: true }));
        }
        const notice = page.getByRole("alert", { name: /Description.*changed by another person/ });
        await expect
          .poll(() => notice.locator(".whitespace-pre-wrap").allTextContents(), {
            message: "the full unwritten settlement text must remain beside the editor",
          })
          .toContain(expectedLocal);
        evidence.add("actual beside-editor recovery text", {
          texts: await notice.locator(".whitespace-pre-wrap").allTextContents(),
        });
      }
    }
    if (repaired && scenario.end === "permission") {
      const settlement = ((await editorEvents(page)) as { kind: string; args?: unknown[] }[]).slice(
        settlementEventStart
      );
      const cleanup = settlement.findIndex((event) => event.kind === "settleCompositionNow");
      const access = settlement.findIndex(
        (event) => event.kind === "setAccess" && event.args?.[0] === "read"
      );
      const redraw = settlement.findIndex(
        (event) => event.kind === "setMarkdown" || event.kind === "setDocumentJSON"
      );
      expect(
        cleanup,
        "the permission transition must finish native cleanup synchronously"
      ).toBeGreaterThanOrEqual(0);
      expect(access, "read access follows cleanup").toBeGreaterThan(cleanup);
      if (redraw !== -1)
        expect(redraw, "the latest arrival is drawn only after access is applied").toBeGreaterThan(
          access
        );
      await expect
        .poll(
          () =>
            writes.filter((write) => write.status === undefined && write.failure === undefined)
              .length,
          { message: "every write the page sent answers before the stored read" }
        )
        .toBe(0);
      // Every write the page sent has answered just above, so this is the server's settled text.
      const current = await stored();
      if (current?.description.trim()) {
        await heldEditor(editor);
        await expect(editor).toHaveAttribute("aria-readonly", "true");
        expect((await accessChrome(editor)).readOnly).toBe("true");
      }
      evidence.add("public permission outcome, not backend authorization", {
        stored: current,
        writes,
        events: await editorEvents(page),
      });
      const expectedLocal = controlled ? beforeNative.markdown : allLocal.at(-1);
      const needsRecovery =
        expectedLocal !== undefined &&
        !writes.some((write) => write.status === 200 && write.text === expectedLocal);
      const address = new URL(page.url());
      address.searchParams.set("writable", "false");
      await page.goto(address.href);
      await expect(
        page.getByRole("button", { name: "Set canWrite true", exact: true })
      ).toBeVisible();
      if (needsRecovery) {
        const notice = page.getByRole("alert", { name: /Description.*changed by another person/ });
        await expect
          .poll(() => notice.locator(".whitespace-pre-wrap").allTextContents())
          .toContain(expectedLocal);
      }
      evidence.add("instrumented host remount recovery", {
        recovery: await page
          .getByRole("alert", { name: /Description.*changed by another person/ })
          .allTextContents(),
        stored: await stored(),
      });
    }
    await expect
      .poll(() =>
        writes.every((write) => write.status !== undefined || write.failure !== undefined)
      )
      .toBe(true);
    const final = (await stored())?.description;
    if (repaired && scenario.newerPeer)
      expect(final, "the final independent read keeps the newer peer's text").toBe(
        sources.unreadable
      );
    if (timingA) {
      if (timingAOwn === undefined || timingAEnd < 0 || beforeEnd === null)
        throw new Error("Timing A has no held-own-write/native-end checkpoint");
      const own = timingAOwn;
      expect(own.status, "the held own request succeeds after release").toBe(200);
      expect(own.failure, "the held own request has no transport failure").toBeUndefined();
      expect(final, "Timing A's final stored text is the own composed text").toBe(own.text);
      await expect
        .poll(
          async () =>
            (await deliveryRecords(page)).some(
              (record) =>
                isConsumption(record) &&
                record.order > timingAEnd &&
                record.status === 200 &&
                record.text === own.text
            ),
          { message: "the page parses the held own write's later server observation" }
        )
        .toBe(true);
      const receivedOwn = async () =>
        (await deliveryRecords(page)).some(
          (record) =>
            isReceipt(record) && record.order > timingAEnd && record.description === own.text
        );
      // The parse is complete; query notification may still await the paused page clock.
      let received = await receivedOwn();
      for (const ms of [0, 1] as const) {
        if (received) break;
        const sent = requests.length;
        const ownWrites = writes.length;
        await page.clock.runFor(ms);
        await page.evaluate(async (path) => {
          await (await fetch(path)).text();
        }, ROUND_TRIP_READ);
        await expect
          .poll(() => requests.slice(sent).some((request) => request.path === ROUND_TRIP_READ))
          .toBe(true);
        const traffic = requests.slice(sent).filter((request) => request.path !== ROUND_TRIP_READ);
        evidence.add("Timing A: post-end own-observation notification step", {
          ms,
          traffic,
          writes: writes.length - ownWrites,
          records: await deliveryRecords(page),
        });
        expect(traffic, "the notification step starts no priority read or write").toEqual([]);
        expect(writes.length, "the notification step sends no additional own write").toBe(
          ownWrites
        );
        // Receipts only accumulate; once the matching commit exists, later entries cannot erase it.
        received = await receivedOwn();
      }
      await expect
        .poll(receivedOwn, {
          message: "the component receives the held own write's later server observation",
        })
        .toBe(true);
      // The own receipt was observed; no further writer changes this isolated priority during these checks.
      const latest = await consumerProps(page);
      if (latest === null) throw new Error("Timing A lost the PriorityDescription consumer");
      const unreadable =
        latest.descriptionTree !== undefined && latest.descriptionTreeExact === false;
      const writable = latest.canWrite === true && !unreadable;
      await expect
        .poll(() => accessChrome(editor), {
          message: "the later observation's access follows its received reading and exactness",
        })
        .toMatchObject({ readOnly: String(!writable), editable: String(writable) });
      if (writable) await expect(editor).not.toHaveAttribute("aria-readonly", "true");
      else await expect(editor).toHaveAttribute("aria-readonly", "true");
      if (unreadable) await expect(page.getByText(UNREADABLE, { exact: false })).toBeVisible();
      // The own input and resulting access have settled; no further writer is active in this isolated row.
      const events = (await editorEvents(page)) as RecordedEvent[];
      const records = (await deliveryRecords(page)).filter(
        (record) => record.order < events.length
      );
      const answers = records.filter(
        (record) => record.kind === PRIORITY_WRITE_ANSWER && record.key === own.key
      );
      const answer = answers[0];
      const parses = records
        .filter(isConsumption)
        .filter(
          (record) =>
            record.order > (answer?.order ?? events.length) &&
            record.status === 200 &&
            record.text === own.text
        );
      const inputs = records.filter(isReceipt);
      const ownInput = inputs.find(
        (input) =>
          input.order > timingAEnd &&
          parses.some((parsed) => parsed.order < input.order && sameInput(input, parsed))
      );
      const laterDraws = events
        .map((event, index) => ({ event, index }))
        .filter(({ event, index }) => index > timingAEnd && DRAWS.has(event.kind));
      evidence.add("Timing A: complete post-composition observation checkpoint", {
        clock: "page event order; write identity comes from the pending request's idempotency key",
        compositionend: timingAEnd,
        ownWrite: { ...own },
        answers,
        parses,
        firstDistinctOwnReceipt: ownInput ?? null,
        latest,
        laterDraws,
        stored: final,
        events: events.map((event, index) => ({ index, event })).slice(timingAEnd + 1),
      });
      expect(answers, "one page-observed answer belongs to the held own request").toHaveLength(1);
      if (answer?.kind !== PRIORITY_WRITE_ANSWER)
        throw new Error("Timing A has no page-observed own answer");
      expect(answer.status, "the page receives the held request's successful answer").toBe(200);
      expect(new URL(answer.url).pathname, "the answer belongs to this priority").toBe(
        `/api/v1/priorities/${priority.id}`
      );
      expect(answer.order, "the own answer follows observed compositionend").toBeGreaterThan(
        timingAEnd
      );
      expect(
        parses.length,
        "the page parses the own text after that successful answer"
      ).toBeGreaterThan(0);
      expect(ownInput, "the page parse reaches a distinct PriorityDescription input").toBeDefined();
      if (ownInput === undefined) throw new Error("Timing A has no distinct own-text receipt");
      expect(ownInput.description, "the later received text is distinct from B").not.toBe(
        beforeEnd.description
      );
      expect(latest.description, "the final component input holds the newer own text").toBe(
        own.text
      );
      expect(
        laterDraws.filter(({ index }) => index <= ownInput.order),
        "no draw is permitted between compositionend and the distinct newer component input"
      ).toEqual([]);
      expect(
        laterDraws.length,
        "at most one later draw is allowed; duplicate receipts grant no additional draw"
      ).toBeLessThanOrEqual(1);
      for (const { event, index } of laterDraws) {
        const input = inputs.filter((input) => input.order < index).at(-1);
        if (input === undefined) throw new Error("Timing A's later draw has no component receipt");
        const parsed = parses.find(
          (parsed) => parsed.order < input.order && sameInput(input, parsed)
        );
        expect(
          parsed,
          "the draw follows a matching page parse and component receipt"
        ).toBeDefined();
        expect(input.description, "B cannot be replayed over the newer own text").toBe(own.text);
        const inexact = input.descriptionTree !== undefined && input.descriptionTreeExact === false;
        expect(event.kind, "the later draw follows the latest input's exactness").toBe(
          inexact ? "setDocumentJSON" : "setMarkdown"
        );
        expect(event.args?.[0], "the later draw uses the actual latest received argument").toEqual(
          inexact ? input.descriptionTree : input.description
        );
        const effects = records.find(
          (record) => record.kind === CONSUMER_EFFECTS && record.order > input.order
        );
        expect(effects, "the received input's passive effects finish").toBeDefined();
        const access = events
          .slice(input.order + 1, (effects?.order ?? events.length - 1) + 1)
          .filter((event) => event.kind === "setAccess");
        expect(
          access.map((event) => event.args?.[0]),
          "the later reading receives only the access its input permits"
        ).toEqual([input.canWrite === true && !inexact ? "edit" : "read"]);
      }
      const receivedO = receipts[0]?.input;
      for (const event of events.filter((event) => DRAWS.has(event.kind))) {
        expect(event.args?.[0], "O is never drawn, including on the later refetch").not.toEqual(
          receivedO?.description
        );
        if (receivedO?.descriptionTree !== undefined)
          expect(event.args?.[0], "O's server reading is never drawn").not.toEqual(
            receivedO.descriptionTree
          );
      }
    }
    return {
      beforeArrival: writes
        .filter((write) => firstPeerAt === undefined || write.at < firstPeerAt)
        .map((write) => write.status),
      writes,
      local: allLocal,
      stored: final,
    };
  } finally {
    releaseAnswer?.();
    releaseWrites();
    evidence.add("final native events", {
      events: await editorEvents(page),
      writes,
      stored: await stored(),
    });
    await cdp?.detach();
  }
}

export async function storedDocument(
  page: Page,
  id: string,
  evidence: FlowEvidence,
  when: string,
  words?: string,
  absent?: string
) {
  let answer: ServiceText | undefined;
  await expect
    .poll(
      async () => {
        const response = await page.request.get(`/api/v1/artifacts/${id}/text?blocks=true`, {
          headers: { "Dispatch-Asks": "1", "Dispatch-Trees": "1" },
        });
        expect(response.status()).toBe(200);
        answer = await response.json();
        return (
          answer !== undefined &&
          answer.unsettled === false &&
          (answer.version ?? 0) > 0 &&
          (words === undefined || answer.markdown.includes(words)) &&
          (absent === undefined || !answer.markdown.includes(absent))
        );
      },
      { timeout: 30_000, message: "the room did not durably settle and render this edit" }
    )
    .toBe(true);
  if (!answer) throw new Error("the room returned no text");
  evidence.add(when, { ...answer });
  expect(answer.token).toEqual(expect.any(String));
  expect(answer.blocks?.length).toBeGreaterThan(0);
  const rendering = await recordRenderingWitness(
    page,
    id,
    answer.version ?? 0,
    answer,
    evidence,
    `${when}: actual stored renderer and display versions`
  );
  return { ...answer, rendering };
}

export async function strictVersionRead(
  page: Page,
  id: string,
  version: number,
  evidence: FlowEvidence,
  when: string
): Promise<void> {
  const response = await page.request.get(
    `/api/v1/artifacts/${id}/versions/${version}?blocks=true`
  );
  const body = await response.json();
  evidence.add(when, {
    caller: "GET /api/v1/artifacts/{id}/versions/{number}?blocks=true",
    reader: "the tested server's strict VersionBlocks reader",
    policy: "strict; HTML acceptance unchanged",
    status: response.status(),
    body,
  });
  expect(response.status(), "a display reading is not strict HTML acceptance").toBe(409);
  expect(body).toMatchObject({ code: "DOC_SCHEMA" });
}

export async function reopenDocumentScenario(
  page: Page,
  id: string,
  path: string,
  fixture: FlowFixture,
  evidence: FlowEvidence,
  producer: Awaited<ReturnType<typeof storedDocument>>
): Promise<void> {
  if (producer.version === undefined)
    throw new Error("the actual B producer omitted its durable version");
  evidence.add("frozen B-produced version before any A read or repair", producer);
  await preparePage(page);
  await page.goto(path);
  const editor = documentEditor(page);
  await heldEditor(editor);
  await expect(editor).toContainText(fixture.html.split("\n")[1] ?? "");
  const current = await page.request.get(`/api/v1/artifacts/${id}/text?blocks=true`, {
    headers: { "Dispatch-Asks": "1", "Dispatch-Trees": "1" },
  });
  expect(current.status()).toBe(200);
  const base = (await current.json()) as ServiceText;
  expect(base.version).toEqual(expect.any(Number));
  const cached = await page.request.get(`/api/v1/artifacts/${id}/text`, {
    headers: { "Dispatch-Asks": "1", "Dispatch-Trees": "1" },
  });
  expect(cached.status()).toBe(200);
  const cachedBase = (await cached.json()) as ServiceText;
  expect(
    cachedBase.markdown,
    "the current cached-read route must not serve stale renderer bytes"
  ).toBe(base.markdown);
  expectFlow(
    bothWriters({ ...(await flowEditorSnapshot(editor)), markdown: base.markdown }).liveReading,
    fixture
  );
  const history = await page.request.get(`/api/v1/artifacts/${id}/versions/${producer.version}`, {
    headers: { "Dispatch-Trees": "1" },
  });
  expect(history.status()).toBe(200);
  const historical = (await history.json()) as { markdown: string; markdown_tree?: unknown };
  const oldStamp: { rendererVersion: number; markdown: string } = JSON.parse(
    await sql(`
    select jsonb_build_object('rendererVersion', renderer_version, 'markdown', markdown)
    from artifact_versions where artifact_id = '${id.replaceAll("'", "''")}'::uuid and number = ${producer.version}
  `)
  );
  expect(oldStamp.rendererVersion, "the historical stamp remains the actual B-produced stamp").toBe(
    producer.rendering.rendererVersion
  );
  expect(
    oldStamp.markdown,
    "A's first current read must not rewrite the B-produced numbered version"
  ).toBe(producer.markdown);
  expect(historical.markdown).toBe(oldStamp.markdown);
  expect(
    base.markdown,
    "the stale historical renderer must not select the current rendering"
  ).not.toBe(historical.markdown);
  evidence.add("current and immutable historical reads are different contracts", {
    current: base,
    cachedCurrent: cachedBase,
    historical,
    historicalRendererVersion: oldStamp.rendererVersion,
    producer: "actual immutable-main editor and drained resident room writer",
  });
  const strictCurrent = await page.request.post("/api/v1/markdown/round-trip", {
    data: { markdown: base.markdown, new_document: true },
  });
  evidence.add("intact current block strict read after renderer upgrade", {
    caller: "POST /api/v1/markdown/round-trip",
    policy: "strict new_document",
    status: strictCurrent.status(),
    body: await strictCurrent.json(),
  });
  expect(strictCurrent.status()).toBe(400);
  await strictVersionRead(
    page,
    id,
    producer.version,
    evidence,
    "pre-repair numbered-version strict result"
  );
  await selectHTML(editor, fixture.html);
  await page.keyboard.type("Zed");
  await assertWriters(editor, fixture, evidence, "repair of actual B-persisted state", "Zed");
  const saved = await storedDocument(
    page,
    id,
    evidence,
    "A service write of B-persisted state",
    "Zed"
  );
  const live = await flowEditorSnapshot(editor);
  const newStamp = saved.rendering;
  expect(
    newStamp.rendererVersion,
    "the native output correction must use a newer renderer stamp than the historical producer"
  ).toBeGreaterThan(oldStamp.rendererVersion);
  expectFlow(bothWriters({ ...live, markdown: saved.markdown }).liveReading, fixture, "Zed");
  const words = saved.blocks?.find(
    (block) =>
      saved.markdown.slice(block.from, block.to).includes("Zed") &&
      !saved.markdown.slice(block.from, block.to).includes("<")
  );
  const html = saved.blocks?.find(
    (block) =>
      saved.markdown.slice(block.from, block.to).includes("<pre>") &&
      !saved.markdown.slice(block.from, block.to).includes("Zed")
  );
  expect(words).toBeDefined();
  expect(html).toBeDefined();
  expect(words?.id).not.toBe(html?.id);
  await strictVersionRead(
    page,
    id,
    saved.version ?? 0,
    evidence,
    "repaired durable strict refusal"
  );
  const fresh = await page.context().newPage();
  try {
    await preparePage(fresh);
    await fresh.goto(path);
    const restored = documentEditor(fresh);
    await heldEditor(restored);
    await expect(restored).toContainText("Zed");
    expectFlow((await flowEditorSnapshot(restored)).doc, fixture, "Zed");
    await placeCaretIn(restored, "after", "Zed");
    await fresh.keyboard.type(" again");
    await storedDocument(fresh, id, evidence, "fresh A second save", "Zed again");
    await selectTextIn(fresh, restored, "Zed again");
    await fresh.keyboard.press("Backspace");
    const empty = await storedDocument(
      fresh,
      id,
      evidence,
      "fresh A deleted words save",
      undefined,
      "Zed"
    );
    expectFlow(
      bothWriters({ ...(await flowEditorSnapshot(restored)), markdown: empty.markdown })
        .liveReading,
      fixture
    );
    const historicalAgain = await fresh.request.get(
      `/api/v1/artifacts/${id}/versions/${producer.version}`,
      { headers: { "Dispatch-Trees": "1" } }
    );
    expect(historicalAgain.status()).toBe(200);
    const retained = (await historicalAgain.json()) as { markdown: string };
    expect(retained.markdown, "later repair saves never rewrite numbered historical bytes").toBe(
      historical.markdown
    );
    evidence.add("historical numbered bytes retained after repair and fresh reopen", {
      version: producer.version,
      markdown: retained.markdown,
    });
  } finally {
    await fresh.close();
  }
}

export async function sinkFollowingItem(
  page: Page,
  editor: Locator,
  fixture: FlowFixture
): Promise<void> {
  if (fixture.key !== "six" && fixture.key !== "seven")
    throw new Error("the sink producer requires a sublist fixture");
  await nativePaste(page, editor, fixture.key === "six" ? sources.sinkSix : sources.sinkSeven);
  expect(
    occurrences((await flowEditorSnapshot(editor)).doc).find((one) => one.value === fixture.html)
      ?.only
  ).toBe(true);
  await placeCaretIn(editor, "before", fixture.child ?? "");
  await page.keyboard.press("Tab");
  const result = await flowEditorSnapshot(editor);
  expectFlow(result.doc, fixture);
  expect(occurrences(result.doc).find((one) => one.value === fixture.html)?.spread).toBe(false);
}

export async function interactionScenario(
  page: Page,
  editor: Locator,
  evidence: FlowEvidence,
  repaired: boolean
): Promise<FlowSnapshot[]> {
  await nativePaste(page, editor, sources.holders);
  await closeUndoCapture(page);
  const value = "<!--\nequal value\n-->";
  const before = await evidence.capture(editor, "main-producible holder state");
  const states = [before];
  await placeCaretIn(editor, "after", "first ordered holder");
  await page.keyboard.press("Delete");
  states.push(await evidence.capture(editor, "join forward"));
  expect(
    occurrences(states.at(-1)!.doc)[0]?.only,
    "Delete must really join the words paragraph and HTML paragraph"
  ).toBe(false);
  await page.keyboard.press("ControlOrMeta+z");
  states.push(await evidence.capture(editor, "Undo join forward"));
  await selectHTML(editor, value);
  await page.keyboard.press("Backspace");
  states.push(await evidence.capture(editor, "join backward"));
  expect(
    occurrences(states.at(-1)!.doc)[0]?.only,
    "Backspace must really join the HTML paragraph into its preceding words"
  ).toBe(false);
  await page.keyboard.press("ControlOrMeta+z");
  states.push(await evidence.capture(editor, "Undo join backward"));
  const atom = editor.locator('span[data-type="html"]').filter({ hasText: "equal value" }).first();
  await expect(atom).toBeVisible();
  const target = editor
    .locator("p")
    .filter({ hasText: /^Between ordered lists\.$/ })
    .first();
  await expect(target).toBeVisible();
  // Native node selection activates the draggable affordance before the held-pointer move.
  await atom.click();
  await expect(atom).toHaveClass(/ProseMirror-selectednode/);
  await expect(atom).toHaveAttribute("draggable", "true");
  const selected = await evidence.capture(editor, "source selected before native drag");
  expect(selected.doc, "selecting the source does not change its document or IDs").toEqual(
    states.at(-1)?.doc
  );
  const dragEventStart = (await editorEvents(page)).length;
  // The pointer act needs the visible target's current coordinates, not a choice between UI states.
  const to = await target.boundingBox();
  // The pointer act needs the visible atom's current coordinates, not a choice between UI states.
  const from = await atom.boundingBox();
  if (!to || !from) throw new Error("the real atom or its target has no pointer box");
  await page.mouse.move(from.x + from.width / 2, from.y + from.height / 2);
  await page.mouse.down();
  await page.mouse.move(from.x + from.width / 2 + 8, from.y + 4, { steps: 4 });
  await page.mouse.move(to.x + to.width - 3, to.y + to.height / 2, { steps: 15 });
  await page.mouse.up();
  const dropped = await evidence.capture(editor, "native atom drag");
  states.push(dropped);
  const dragEvents = (await editorEvents(page)).slice(dragEventStart) as {
    kind: string;
    trusted?: boolean;
    dragging?: { move: boolean } | null;
  }[];
  expect(
    dragEvents.some((event) => event.kind === "dragstart" && event.trusted),
    "Undo needs an actual native dragstart, not an older pasted fixture"
  ).toBe(true);
  expect(
    dragEvents.some((event) => event.kind === "drop" && event.trusted),
    "the selected source must reach the editor through a native drop"
  ).toBe(true);
  expect(
    dragEvents.some((event) => event.dragging?.move),
    "ProseMirror must handle a move rather than a copied slice"
  ).toBe(true);
  expect(dropped.doc, "a native drop actually changes the document").not.toEqual(selected.doc);
  expect(occurrences(dropped.doc).filter((one) => one.value === value)).toHaveLength(8);
  await page.keyboard.press("ControlOrMeta+z");
  states.push(await evidence.capture(editor, "Undo atom drag"));
  const moved = occurrences(dropped.doc).find(
    (one) => one.value === value && one.path.length === 2
  );
  expect(moved?.only, "main places the moved atom in its own root paragraph").toBe(true);
  const movedIndex = moved?.path[0];
  if (movedIndex === undefined) throw new Error("the native move has no root HTML paragraph");
  expect(
    dropped.doc.content?.[movedIndex + 1]?.content,
    "the original target words follow the moved HTML paragraph, as on main"
  ).toEqual([{ type: "text", text: "Between ordered lists." }]);
  await selectHTML(editor, value);
  await page.keyboard.type("Zed");
  const typed = await evidence.capture(editor, "typing before restored atom");
  states.push(typed);
  if (repaired)
    expect(occurrences(typed.doc).filter((one) => one.value === value)[0]?.only).toBe(true);
  else expect(occurrences(typed.doc).filter((one) => one.value === value)[0]?.only).toBe(false);
  return states;
}

export type BaselineControl = "single" | "inlineReaders" | "unknownHTML" | "whitespaceHTML";
export interface ControlObservation {
  loaded: FlowSnapshot;
  edited: FlowSnapshot[];
  writer: string;
  strict: { status: number; body: unknown };
}

export async function baselineControlScenario(
  page: Page,
  editor: Locator,
  source: BaselineControl,
  evidence: FlowEvidence
): Promise<ControlObservation> {
  const html = source === "unknownHTML" || source === "whitespaceHTML";
  await nativePaste(
    page,
    editor,
    html ? sources.nonOpening : sources[source],
    html ? sources[source] : undefined
  );
  await closeUndoCapture(page);
  const loaded = await evidence.capture(editor, `baseline control ${source}`);
  expect(occurrences(loaded.doc).length).toBeGreaterThan(0);
  const writer = bothWriters(loaded).headless;
  const response = await page.request.post("/api/v1/markdown/round-trip", {
    data: { markdown: loaded.markdown, new_document: true },
  });
  const strict = { status: response.status(), body: await response.json() };
  evidence.add("actual strict reader result", {
    caller: "POST /api/v1/markdown/round-trip",
    policy: "new_document strict, unchanged",
    ...strict,
  });
  const edited: FlowSnapshot[] = [];
  const found = occurrences(loaded.doc);
  let undoExpected = loaded.doc;
  for (const [index, occurrence] of found.entries()) {
    await selectHTML(
      editor,
      occurrence.value,
      found.slice(0, index).filter((one) => one.value === occurrence.value).length
    );
    await page.keyboard.type("Zed");
    edited.push(await evidence.capture(editor, `baseline control ${source} edit ${index}`));
    await page.keyboard.press("ControlOrMeta+z");
    if (source === "inlineReaders" && htmlParagraph(loaded.doc, occurrence).type === "heading") {
      const heading = htmlParagraph(undoExpected, occurrence);
      expect(occurrence.value).toBe("<kbd>");
      expect(htmlParagraph(loaded.doc, occurrence).attrs?.id).toBe("");
      expect(heading.attrs?.level).toBe(2);
      expect(occurrence.path).toEqual([2, 0]);
      undoExpected = {
        ...undoExpected,
        content: undoExpected.content?.map((node, index) =>
          index === 2 ? { ...node, attrs: { ...node.attrs, id: "zed" } } : node
        ),
      };
    }
    await expect
      .poll(async () => (await flowEditorSnapshot(editor)).doc, {
        message: `Undo of baseline control ${source} edit ${index} must restore the loaded control`,
      })
      .toEqual(undoExpected);
  }
  if (source === "unknownHTML") {
    expect(found).toHaveLength(1);
    expect(found[0]?.only).toBe(true);
    expect(occurrences(edited[0]!.doc)[0]?.only).toBe(false);
  }
  return { loaded, edited, writer, strict };
}

export async function dependencyHistoryScenario(
  page: Page,
  editor: Locator,
  peer: Page,
  peerEditor: Locator,
  evidence: FlowEvidence,
  repaired: boolean
): Promise<void> {
  const fixture: FlowFixture = {
    key: "seven",
    html: "<custom>\nsibling block\n</custom>",
    depth: 1,
    child: "child sibling",
  };
  await nativePaste(page, editor, sources.siblings);
  await expect(peerEditor).toContainText("sibling block");
  await closeUndoCapture(page);
  await placeCaretIn(editor, "after", "Unrelated F.");
  await page.keyboard.type(" F-event");
  await page.clock.runFor(SAVE_WAIT);
  await setItemSpread(editor, fixture.html, true);
  const reconfigure = async () =>
    editor.evaluate((root) => {
      const handle = window.__dispatchEditorHandles?.get(root);
      if (!handle) throw new Error("native history editor is absent");
      const { view } = handle;
      view.updateState(view.state.reconfigure({ plugins: [...view.state.plugins] }));
    });
  await reconfigure();
  await setItemSpread(editor, fixture.html, false);
  await evidence.capture(editor, "E attribute-only spread true to false after reconfigure");
  await page.clock.runFor(SAVE_WAIT);
  await placeCaretIn(editor, "after", "Unrelated G.");
  await page.keyboard.type(" G-event");
  await page.clock.runFor(SAVE_WAIT);
  await placeCaretIn(editor, "after", "other item");
  await page.keyboard.type(" H-event");
  await page.keyboard.press("ControlOrMeta+z");
  await expect(editor).not.toContainText("H-event");
  await reconfigure();
  await selectHTML(editor, fixture.html);
  const cdp = await compose(page, "Zed");
  try {
    await expect.poll(async () => (await flowEditorSnapshot(editor)).composing).toBe(true);
    if (repaired) expectFlow((await flowEditorSnapshot(editor)).doc, fixture, "Zed");
    await expect(peerEditor).toContainText("Zed");
    await expect
      .poll(async () => (await flowEditorSnapshot(editor)).composing, {
        message: "the peer dependency must arrive during an active native composition",
      })
      .toBe(true);
    await peerEditor.evaluate((root, value) => {
      const handle = window.__dispatchEditorHandles?.get(root);
      if (!handle) throw new Error("native history peer is absent");
      const { view } = handle;
      let insert: number | undefined;
      view.state.doc.descendants((node, pos) => {
        if (node.type.name !== "html" || node.attrs.value !== value) return;
        const at = view.state.doc.resolve(pos);
        insert = at.before(at.depth);
      });
      if (insert === undefined) throw new Error("the corresponding HTML holder disappeared");
      const words = view.state.schema.nodes.paragraph?.create(
        { blockId: crypto.randomUUID() },
        view.state.schema.text("Peer words")
      );
      if (!words) throw new Error("the peer cannot create an ordinary words paragraph");
      view.dispatch(view.state.tr.insert(insert, words));
    }, fixture.html);
    await expect(editor).toContainText("Peer words");
    await expect
      .poll(async () => (await flowEditorSnapshot(editor)).composing, {
        message: "the peer redraw must retain the active nonempty native composition",
      })
      .toBe(true);
    await evidence.capture(editor, "native peer dependency before cancellation");
    await endComposition(cdp, "cancel");
    const cancelled = await evidence.capture(editor, "cancel with a new peer dependency");
    expect(JSON.stringify(cancelled.doc)).not.toContain("Zed");
    expect(JSON.stringify(cancelled.doc)).toContain("F-event");
    expect(JSON.stringify(cancelled.doc)).toContain("G-event");
    if (repaired) expectFlow(cancelled.doc, fixture);
    for (const command of [
      "ControlOrMeta+z",
      "ControlOrMeta+Shift+z",
      "ControlOrMeta+z",
      "ControlOrMeta+z",
      "ControlOrMeta+z",
      "ControlOrMeta+Shift+z",
      "ControlOrMeta+Shift+z",
      "ControlOrMeta+Shift+z",
    ]) {
      await page.keyboard.press(command);
      const state = await evidence.capture(editor, `dependent native history ${command}`);
      expect(JSON.stringify(state.doc)).toContain("Peer words");
      expect(JSON.stringify(state.doc)).not.toContain("H-event");
      if (repaired) expectFlow(state.doc, fixture);
    }
  } finally {
    await cdp.detach();
  }
}

export interface HtmlFlowHostBundle {
  directory: string;
  prefix: string;
  entry: string;
  css: string[];
  sourceCommit: string;
  hostSha256: string;
  bundleSha256: string;
  files: Record<string, string>;
  modules: Record<string, string>;
}

export function buildHtmlFlowHost(
  info: TestInfo,
  name: string,
  componentRoot = fileURLToPath(new URL("../../../", import.meta.url)),
  expectedCommit = ""
): HtmlFlowHostBundle {
  const directory = info.outputPath(`${name}-bundle`);
  mkdirSync(directory, { recursive: true });
  const result = spawnSync(
    "bun",
    [
      fileURLToPath(import.meta.url),
      "--html-flow-host-build",
      componentRoot,
      directory,
      expectedCommit,
    ],
    {
      cwd: join(componentRoot, "packages/dispatch"),
      encoding: "utf8",
      timeout: 180_000,
      maxBuffer: 16 * 1024 * 1024,
    }
  );
  writeFileSync(
    info.outputPath(`${name}-build.log`),
    `${result.stdout ?? ""}\n${result.stderr ?? ""}`
  );
  if (result.error) throw result.error;
  if (result.status !== 0)
    throw new Error(
      `the supplemental host build ended ${result.status ?? result.signal}; see ${name}-build.log`
    );
  return JSON.parse(readFileSync(join(directory, "host-build.json"), "utf8")) as HtmlFlowHostBundle;
}

export async function mountHtmlFlowHost(
  page: Page,
  bundle: HtmlFlowHostBundle,
  id: string,
  evidence: FlowEvidence
): Promise<void> {
  const intercepted: string[] = [];
  const backend: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (path.startsWith("/api/") || path.startsWith("/auth/")) backend.push(path);
  });
  await page.route(`${new URL(baseUrl).origin}${bundle.prefix}**`, async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== new URL(baseUrl).origin || !url.pathname.startsWith(bundle.prefix))
      throw new Error("a supplemental host route escaped its unique asset prefix");
    if (/^\/(?:api|auth|ws|assets)(?:\/|$)/u.test(url.pathname))
      throw new Error("a supplemental host route tried to replace production traffic");
    intercepted.push(url.pathname);
    const name = decodeURIComponent(url.pathname.slice(bundle.prefix.length));
    const path = resolve(bundle.directory, name);
    if (!path.startsWith(`${resolve(bundle.directory)}${sep}`))
      throw new Error("a supplemental host asset escaped its bundle");
    if (!existsSync(path)) throw new Error(`the test-built host has no asset ${name}`);
    await route.fulfill({ path, headers: { "cache-control": "no-store" } });
  });
  evidence.add("INSTRUMENTED component source control, not a shipped build", { ...bundle });
  await page.goto(`${bundle.prefix}index.html?priority=${encodeURIComponent(id)}`);
  await heldEditor(page.getByRole("textbox", { name: "Description", exact: true }));
  expect(intercepted.length).toBeGreaterThan(0);
  expect(
    intercepted.every(
      (path) => path.startsWith(bundle.prefix) && !/^\/(?:api|auth|ws|assets)(?:\/|$)/u.test(path)
    )
  ).toBe(true);
  expect(backend.some((path) => path === "/auth/whoami")).toBe(true);
  expect(backend.some((path) => path === "/api/v1/priorities")).toBe(true);
  evidence.add("test-only route isolation assertion", {
    intercepted,
    backend,
    prefix: bundle.prefix,
  });
}

export const permissionScenarios: SaveScenario[] = [
  ...saveScenarios
    .filter((scenario) => scenario.interleaving === 4 && scenario.end === "commit")
    .map(
      (scenario): SaveScenario => ({
        ...scenario,
        name: `permission-${scenario.name}-marked`,
        end: "permission",
        input: "native-marked",
      })
    ),
  ...(["six", "last"] as const).flatMap((fixture) =>
    (["native-marked", "controlled-empty"] as const).map(
      (input): SaveScenario => ({
        name:
          input === "controlled-empty"
            ? `supplementary-controlled-empty-permission-${fixture}`
            : `permission-${fixture}-marked`,
        fixture,
        end: "permission",
        interleaving: 1,
        input,
      })
    )
  ),
];

if (process.argv[2] === "--html-flow-host-build") {
  const componentRoot = resolve(process.argv[3] ?? "");
  const directory = resolve(process.argv[4] ?? "");
  const expected = process.argv[5];
  const temporaryRoot = resolve(process.env.TMPDIR ?? "/tmp");
  if (
    !directory.startsWith(`${temporaryRoot}${sep}`) ||
    directory.startsWith(`${join(componentRoot, "packages/dispatch/web")}${sep}`)
  ) {
    throw new Error(
      "the supplementary host output must stay under TMPDIR and outside production web assets"
    );
  }
  const sourceCommit = execFileSync("git", ["-C", componentRoot, "rev-parse", "HEAD"], {
    encoding: "utf8",
  }).trim();
  if (!/^[0-9a-f]{40}$/u.test(sourceCommit) || (expected && expected !== sourceCommit))
    throw new Error("the component source is not the requested immutable commit");
  const dirty = execFileSync(
    "git",
    [
      "-C",
      componentRoot,
      "status",
      "--porcelain",
      "--untracked-files=no",
      "--",
      "packages/dispatch/web",
      "packages/proof-editor",
      "packages/contracts",
      "bun.lock",
    ],
    { encoding: "utf8" }
  );
  if (dirty !== "") throw new Error(`the component source is not frozen:\n${dirty}`);
  const original = fileURLToPath(new URL("./html-flow-host.tsx", import.meta.url));
  const entry = join(componentRoot, "packages/dispatch/e2e/html-flow-host.tsx");
  if (resolve(original) !== resolve(entry)) {
    if (!entry.startsWith(`${temporaryRoot}${sep}`))
      throw new Error("the historical component source copy must stay under TMPDIR");
    if (existsSync(entry) && !readFileSync(entry).equals(readFileSync(original)))
      throw new Error("the control source already holds a different test host");
    if (!existsSync(entry)) copyFileSync(original, entry);
  }
  const config = join(componentRoot, "packages/dispatch/web/vite.config.ts");
  const vitePath = createRequire(config).resolve("vite");
  const vite = await import(pathToFileURL(vitePath).href);
  const modules: Record<string, string> = {};
  const capture: Plugin = {
    name: "html-flow-component-source-record",
    generateBundle(_options, bundle) {
      for (const output of Object.values(bundle)) {
        if (output.type !== "chunk") continue;
        for (const id of Object.keys(output.modules)) {
          const path = id.split("?", 1)[0];
          if (path && path.startsWith("/") && existsSync(path))
            modules[relative(componentRoot, path)] = createHash("sha256")
              .update(readFileSync(path))
              .digest("hex");
        }
      }
    },
  };
  const prefix = `/__html-flow-component/${sourceCommit.slice(0, 12)}/`;
  await vite.build({
    configFile: config,
    root: join(componentRoot, "packages/dispatch/web"),
    base: prefix,
    logLevel: "info",
    cacheDir: join(directory, "vite-cache"),
    plugins: [capture],
    define: { __DISPATCH_BUILD__: JSON.stringify(sourceCommit) },
    build: {
      outDir: directory,
      emptyOutDir: true,
      manifest: true,
      rollupOptions: { input: entry },
    },
  });
  const manifest = JSON.parse(
    readFileSync(join(directory, ".vite/manifest.json"), "utf8")
  ) as Record<string, { file: string; css?: string[]; isEntry?: boolean }>;
  const built = Object.values(manifest).find((item) => item.isEntry);
  if (!built) throw new Error("the supplemental component build has no entry chunk");
  const css = built.css ?? [];
  writeFileSync(
    join(directory, "index.html"),
    `<!doctype html><html><head><meta charset="utf-8">${css.map((file) => `<link rel="stylesheet" href="${prefix}${file}">`).join("")}<script type="module" src="${prefix}${built.file}"></script></head><body><div id="root"></div></body></html>`
  );
  const files: Record<string, string> = {};
  for (const file of readdirSync(directory, { recursive: true, withFileTypes: true })) {
    if (!file.isFile() || /\.(?:map|br|gz)$/u.test(file.name)) continue;
    const path = join(file.parentPath, file.name);
    files[relative(directory, path)] = createHash("sha256")
      .update(readFileSync(path))
      .digest("hex");
  }
  const aggregate = createHash("sha256");
  for (const [name, digest] of Object.entries(files).sort(([a], [b]) => a.localeCompare(b)))
    aggregate.update(`${name}\0${digest}\0`);
  const result: HtmlFlowHostBundle = {
    directory,
    prefix,
    entry: built.file,
    css,
    sourceCommit,
    modules,
    files,
    hostSha256: createHash("sha256").update(readFileSync(original)).digest("hex"),
    bundleSha256: aggregate.digest("hex"),
  };
  writeFileSync(join(directory, "host-build.json"), JSON.stringify(result, null, 2));
}

if (process.argv.at(-1) === "--html-flow-headless") {
  // Playwright runs under Node, which cannot load the engine's TypeScript dependencies; only this Bun entry loads them.
  const { createHeadlessProof } = await import("@legion/proof-editor/headless");
  const { documentFromJSON } = await import("@legion/proof-editor/document-json");
  const blockSchema = JSON.parse(
    readFileSync(
      new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
      "utf8"
    )
  );
  const engine = await createHeadlessProof({ blockSchema });
  const state: FlowSnapshot = JSON.parse(readFileSync(0, "utf8"));
  const headless = engine.serializeMarkdown(documentFromJSON(engine.schema, state.doc));
  process.stdout.write(
    JSON.stringify({
      headless,
      liveReading: engine.parseMarkdown(state.markdown).toJSON(),
      headlessReading: engine.parseMarkdown(headless).toJSON(),
    })
  );
}
