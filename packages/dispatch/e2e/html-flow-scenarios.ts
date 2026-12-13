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
import { type CDPSession, expect, type Locator, type Page, type TestInfo } from "@playwright/test";
import type { Plugin } from "vite";
import { BATCH_WINDOW_MS } from "../web/src/api/event-feed";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import type {} from "../web/src/features/doc/editor";
import { baseUrl, createPriority, listPriorities, patchPriority } from "./api";
import { documentEditor, placeCaretIn, selectTextIn } from "./editor";
import type { DispatchProcess } from "./harness-processes";
import { pauseClock } from "./page-clock";
import { sql } from "./psql";
import { engineReadBack } from "./read-back";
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
  blocks?: { id: string; type: string; from: number; to: number }[];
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

export function bothWriters(state: FlowSnapshot): {
  headless: string;
  liveReading: DocumentJSON;
  headlessReading: DocumentJSON;
} {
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
      "drop",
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
    expect(storedAfter, "empty activity changes no stored document or rendering version").toEqual(
      storedBefore
    );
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
  peerTiming: "none" | "empty-redraw" | "redraw-empty" | "empty-redraw-new";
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
      { ending: "cancel", marked: true, text: "Zed", peerTiming: "empty-redraw" },
      { ending: "empty", marked: true, text: "Zed", peerTiming: "empty-redraw" },
      { ending: "cancel", marked: true, text: "Zed", peerTiming: "redraw-empty" },
      { ending: "commit", marked: true, text: "Zed", peerTiming: "empty-redraw-new" }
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

async function emptyNativeWords(page: Page, editor: Locator, text: string): Promise<void> {
  for (let index = 0; index < text.length; index++) await page.keyboard.press("Backspace");
  await expect
    .poll(
      () =>
        editor.evaluate((root) => {
          const handle = window.__dispatchEditorHandles?.get(root);
          if (!handle) throw new Error("the native composition editor disappeared");
          return {
            composing: handle.view.composing,
            words: handle.view.state.selection.$from.parent.textContent,
          };
        }),
      { message: "native deletion must empty the words without ending the IME session" }
    )
    .toEqual({ composing: true, words: "" });
}

export async function nativeCycle(
  page: Page,
  editor: Locator,
  fixture: FlowFixture,
  artifact: string,
  cycle: NativeCycle,
  evidence: FlowEvidence,
  repaired: boolean,
  peer?: { page: Page; editor: Locator }
): Promise<FlowSnapshot[]> {
  await selectHTML(editor, fixture.html);
  if (cycle.marked) await page.keyboard.press("ControlOrMeta+b");
  const before = await evidence.capture(editor, "before native composition");
  const authoredMarks = [
    { type: "strong", attrs: { marker: "*" } },
    { type: "proofAuthored", attrs: { by: "human:alice", id: null } },
  ];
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
    if (repaired && cycle.text) {
      expectFlow(during.doc, fixture, cycle.text);
      expect(
        htmlParagraph(
          during.doc,
          occurrences(during.doc).find((one) => one.value === fixture.html)
        ),
        "the original HTML paragraph, including its identity and marks, is unchanged"
      ).toEqual(original);
      expect(during.from).toBe(during.to);
      const caret = await editor.evaluate((root) => {
        const handle = window.__dispatchEditorHandles?.get(root);
        if (!handle) throw new Error("native caret editor is absent");
        return {
          paragraph: handle.view.state.selection.$from.parent.textContent,
          offset: handle.view.state.selection.$from.parentOffset,
        };
      });
      expect(caret).toEqual({ paragraph: cycle.text, offset: cycle.text.length });
      if (cycle.marked) {
        expect(during.marks, "active native storedMarks").toBeNull();
        expect(during.effectiveMarks, "active native effective marks").toEqual(authoredMarks);
        expect(
          await editor.evaluate((root) => {
            const handle = window.__dispatchEditorHandles?.get(root);
            if (!handle) throw new Error("the native text marks editor disappeared");
            return handle.view.state.selection.$from.parent.content.toJSON();
          }),
          "the actual composed text keeps the complete ordered marks"
        ).toEqual([{ type: "text", text: cycle.text, marks: authoredMarks }]);
      }
    }
    if (peer && cycle.text) {
      await expect
        .poll(async () => JSON.stringify((await flowEditorSnapshot(peer.editor)).doc))
        .toContain(cycle.text);
      const remote = await flowEditorSnapshot(peer.editor);
      evidence.add("actual second client during native composition", remote);
      if (repaired) expectFlow(remote.doc, fixture, cycle.text);
    }
    if (peer && cycle.peerTiming !== "none") {
      if (cycle.peerTiming !== "redraw-empty") await emptyNativeWords(page, editor, cycle.text);
      await expect
        .poll(async () => (await flowEditorSnapshot(editor)).composing, {
          message: "empty native input ended composition before the peer timing under test",
        })
        .toBe(true);
      await peer.editor.evaluate(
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
        },
        fixture.key === "reported" ? "z" : "before"
      );
      await expect(editor).toContainText("peer");
      if (cycle.peerTiming === "redraw-empty") await emptyNativeWords(page, editor, cycle.text);
      if (cycle.peerTiming === "empty-redraw-new")
        await cdp.send("Input.imeSetComposition", {
          text: "New",
          selectionStart: 3,
          selectionEnd: 3,
        });
    }
    if (fixture.child !== undefined || fixture.key === "last") {
      await page.clock.runFor(SAVE_WAIT);
      const words =
        cycle.peerTiming === "none"
          ? cycle.text
          : cycle.peerTiming === "empty-redraw-new"
            ? "New"
            : undefined;
      const saved = await storedDocument(
        page,
        artifact,
        evidence,
        "actual durable save and independent Go reading before native composition ends",
        words ?? "peer",
        words === undefined ? cycle.text : undefined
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
    const endingText = cycle.peerTiming === "empty-redraw-new" ? "New" : cycle.text;
    await endComposition(cdp, cycle.ending, endingText);
    await expect.poll(async () => (await flowEditorSnapshot(editor)).composing).toBe(false);
    const settled = await evidence.capture(editor, "native composition settled");
    if (repaired) {
      expect(
        settled.effectiveMarks,
        "native settlement retains the effective stored marks"
      ).toEqual(before.effectiveMarks);
      expectFlow(
        settled.doc,
        fixture,
        cycle.ending === "commit" && endingText ? endingText : undefined
      );
      if (cycle.ending !== "commit")
        expect(occurrences(settled.doc).find((one) => one.value === fixture.html)?.spread).toBe(
          occurrences(before.doc).find((one) => one.value === fixture.html)?.spread
        );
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
      if (repaired) expectFlow((await flowEditorSnapshot(peer.editor)).doc, fixture);
    }
    return [before, during, settled, undone, redone];
  } finally {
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
  empty?: boolean;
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
      (["commit", "cancel", "pagehide", "disclosure", "virtualized"] as const).flatMap((end) => [
        {
          name: `arrival-${arrival}-${order}-${end}`,
          interleaving: 4 as const,
          fixture: "six" as const,
          end,
          arrival,
          order,
        },
        ...(["A", "B"] as const).map((returnBase) => ({
          name: `O-B-${returnBase}-${arrival}-${order}-${end}`,
          interleaving: 4 as const,
          fixture: "last" as const,
          end,
          arrival,
          order,
          returnBase,
        })),
      ])
    )
  ),
  ...(["six", "last"] as const).flatMap((fixture) =>
    (["pagehide", "disclosure", "virtualized"] as const).flatMap((end) =>
      [false, true].map((empty) => ({
        name: `leave-${fixture}-${end}-${empty ? "empty" : "text"}`,
        interleaving: 5 as const,
        fixture,
        end,
        empty,
      }))
    )
  ),
  ...(["cancel", "pagehide", "disclosure", "virtualized"] as const).map((end) => ({
    name: `empty-due-arrival-${end}`,
    interleaving: 4 as const,
    fixture: "six" as const,
    end,
    empty: true,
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
export async function priorityScenario(
  page: Page,
  scenario: SaveScenario,
  evidence: FlowEvidence,
  repaired: boolean,
  process?: DispatchProcess,
  host?: PriorityHost
): Promise<PriorityObservation> {
  const on = process === undefined ? {} : { process };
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
  await preparePage(page);
  await page.clock.install();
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
  const chromeBefore = await accessChrome(editor);
  const beforeNative = await flowEditorSnapshot(editor);
  const cdp = await compose(page, "Composed");
  const allLocal: string[] = [];
  try {
    if (scenario.empty) await emptyNativeWords(page, editor, "Composed");
    await expect.poll(async () => (await flowEditorSnapshot(editor)).composing).toBe(true);
    const active = await evidence.capture(editor, "composition before saves");
    allLocal.push(active.markdown);
    if (repaired && !scenario.empty && scenario.interleaving !== 3)
      expectFlow(active.doc, fixture, "Composed");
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
      if (repaired && scenario.empty)
        expect(writes.length, "empty preparation must hold the save").toBe(count);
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
    const peer = async (text: string, label: string) => {
      firstPeerAt ??= Date.now();
      await patchPriority(priority.id, { description: text }, { ...on, login: "bob" });
      evidence.add(label, { text, stored: await stored() });
      if (host) {
        const textWhileWaiting = (await flowEditorSnapshot(editor)).doc;
        evidence.add("native input holds the timer while real peer reads arrive", {
          doc: textWhileWaiting,
        });
        for (
          let tick = 0;
          tick < 2 * Math.ceil((MIN_REFETCH_INTERVAL_MS + BATCH_WINDOW_MS) / 100) &&
          observations.at(-1)?.text !== text;
          tick++
        ) {
          if (!scenario.empty) {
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
        if (!scenario.empty)
          await cdp.send("Input.imeSetComposition", {
            text: "Composed",
            selectionStart: 8,
            selectionEnd: 8,
          });
      } else await page.clock.runFor(MIN_REFETCH_INTERVAL_MS + BATCH_WINDOW_MS);
      await expect
        .poll(() => observations.at(-1)?.text, { message: `${label} never arrived at the reader` })
        .toBe(text);
    };
    if (
      scenario.order === "after-timer" ||
      scenario.interleaving === 1 ||
      scenario.interleaving === 3
    )
      await timer();
    if (scenario.order === "after-timer" && scenario.returnBase) holdingWrites = true;
    if (scenario.interleaving === 1 && !scenario.empty) {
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
        await cdp.send("Input.imeSetComposition", {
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
        await page.clock.runFor(MIN_REFETCH_INTERVAL_MS + BATCH_WINDOW_MS);
        if (repaired) await expect.poll(() => observations.at(-1)?.text).toBe(own);
        evidence.add("own write read back during composition", { text: own });
        await cdp.send("Input.imeSetComposition", {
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
    if (scenario.dueEmpty) await page.clock.runFor(SAVE_WAIT);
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
    const settlementEventStart = (await editorEvents(page)).length;
    if (scenario.end === "commit" || scenario.end === "cancel")
      await endComposition(
        cdp,
        scenario.end,
        scenario.empty
          ? ""
          : scenario.returnBase === "B" || scenario.interleaving === 1
            ? "Composed again"
            : "Composed"
      );
    else if (scenario.end === "permission") {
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
    if (repaired && server?.description?.includes(fixture.html.split("\n")[1] ?? "")) {
      const written = bothWriters({ ...active, markdown: server.description });
      expectFlow(written.liveReading, fixture);
    }
    if (
      scenario.end === "pagehide" ||
      scenario.end === "disclosure" ||
      scenario.end === "virtualized" ||
      scenario.end === "permission"
    ) {
      const count = writes.length;
      await endComposition(cdp, "cancel");
      await page.clock.runFor(SAVE_WAIT);
      if (repaired)
        expect(writes.length, "late compositionend must not repeat a leave save").toBe(count);
    }
    if (repaired && (scenario.end === "commit" || scenario.end === "cancel")) {
      const events = (await editorEvents(page)) as { kind: string; at: number; args?: unknown[] }[];
      const draws = events
        .slice(settlementEventStart)
        .filter((event) => event.kind === "setMarkdown" || event.kind === "setDocumentJSON");
      expect(draws.length).toBeLessThanOrEqual(1);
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
    if (repaired && scenario.arrival && (!scenario.returnBase || scenario.end === "permission")) {
      const expectedLocal =
        scenario.end === "cancel" || scenario.empty ? beforeNative.markdown : allLocal.at(-1);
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
      const expectedLocal = scenario.empty ? beforeNative.markdown : allLocal.at(-1);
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
    return {
      beforeArrival: writes
        .filter((write) => firstPeerAt === undefined || write.at < firstPeerAt)
        .map((write) => write.status),
      writes,
      local: allLocal,
      stored: (await stored())?.description,
    };
  } finally {
    releaseAnswer?.();
    releaseWrites();
    evidence.add("final native events", {
      events: await editorEvents(page),
      writes,
      stored: await stored(),
    });
    await cdp.detach();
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
  states.push(await evidence.capture(editor, "native atom drag"));
  expect(occurrences(states.at(-1)!.doc).filter((one) => one.value === value)).toHaveLength(8);
  expect(
    occurrences(states.at(-1)!.doc).some(
      (one) =>
        one.value === value &&
        one.depth === 0 &&
        !one.only &&
        one.before.some((part) => part.text?.includes("Between ordered lists."))
    )
  ).toBe(true);
  await page.keyboard.press("ControlOrMeta+z");
  states.push(await evidence.capture(editor, "Undo atom drag"));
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
    await emptyNativeWords(page, editor, "Zed");
    await expect(peerEditor).not.toContainText("Zed");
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
    await endComposition(cdp, "cancel");
    const cancelled = await evidence.capture(editor, "cancel with a new peer dependency");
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
        name: `permission-${scenario.name}`,
        end: "permission",
      })
    ),
  ...(["six", "last"] as const).flatMap((fixture) =>
    [false, true].map(
      (empty): SaveScenario => ({
        name: `permission-${fixture}-${empty ? "empty" : "text"}`,
        fixture,
        empty,
        end: "permission",
        interleaving: 1,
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
