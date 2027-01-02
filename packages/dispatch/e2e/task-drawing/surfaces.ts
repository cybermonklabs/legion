import { randomUUID } from "node:crypto";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { settledValue } from "../settled";
import { expect, type Locator, type Page, type Request, type TestInfo } from "../test";
import { keepDocumentView } from "../unread-caret";
import type { DrawingFixture } from "./fixtures";
import { type FormInput, formInputOf, type HtmlOccurrence } from "./trees";

export interface DrawnHtml {
  readonly position: number;
  readonly value: string;
  readonly shown: boolean;
  readonly mark: DrawnMark | null;
  readonly selected: boolean;
}

export interface DrawnMark {
  readonly width: number;
  readonly height: number;
  readonly color: string;
}

export interface EditorState {
  readonly doc: DocumentJSON;
  readonly selection: { readonly type: string; readonly anchor?: number; readonly head?: number };
  readonly html: readonly DrawnHtml[];
}

export type EditorOf = "document" | "version";

const VERSION_VIEW = "__taskDrawingVersionView";

export const VERSION_EDITOR =
  '[data-testid="version-view"] [role="textbox"][aria-label="Document editor"]';

async function keepVersionView(page: Page): Promise<void> {
  const cdp = await page.context().newCDPSession(page);
  try {
    const { result } = await cdp.send("Runtime.evaluate", {
      expression: "document",
      objectGroup: "task-drawing",
    });
    if (result.objectId === undefined) throw new Error("the page answered no document object");
    const { listeners } = await cdp.send("DOMDebugger.getEventListeners", {
      objectId: result.objectId,
    });
    for (const { originalHandler, type } of listeners) {
      if (type !== "selectionchange" || originalHandler?.objectId === undefined) continue;
      const { internalProperties } = await cdp.send("Runtime.getProperties", {
        objectId: originalHandler.objectId,
        ownProperties: true,
      });
      const bound = internalProperties?.find(({ name }) => name === "[[BoundThis]]")?.value;
      if (bound?.objectId === undefined) continue;
      const { result: kept } = await cdp.send("Runtime.callFunctionOn", {
        arguments: [{ value: VERSION_EDITOR }, { value: VERSION_VIEW }],
        functionDeclaration: `function (selector, key) {
          const editor = document.querySelector(selector);
          if (editor === null || this.view === undefined || this.view.dom !== editor) return false;
          window[key] = this.view;
          return true;
        }`,
        objectId: bound.objectId,
        returnByValue: true,
      });
      if (kept.value === true) return;
    }
    throw new Error("no selectionchange listener of the page is the version view's editor");
  } finally {
    await cdp.detach();
  }
}

export async function keepEditor(page: Page, of: EditorOf): Promise<void> {
  if (of === "document") await keepDocumentView(page);
  else await keepVersionView(page);
}

type PaintedRequest = { readonly read: "text" } | { readonly read: "editor"; readonly key: string };

function paintedReading(root: Element, request: PaintedRequest): string | EditorState {
  const paints = (element: Element, look: CSSStyleDeclaration): boolean => {
    if (look.visibility !== "visible") return false;
    const boxed = look.display !== "inline" && look.display !== "contents";
    const box = element.getBoundingClientRect();
    const left = box.left + Number.parseFloat(look.borderLeftWidth);
    const top = box.top + Number.parseFloat(look.borderTopWidth);
    const right = box.right - Number.parseFloat(look.borderRightWidth);
    const bottom = box.bottom - Number.parseFloat(look.borderBottomWidth);
    const clipsX = boxed && look.overflowX !== "visible";
    const clipsY = boxed && look.overflowY !== "visible";
    const range = document.createRange();
    range.selectNodeContents(element);
    return Array.from(range.getClientRects()).some((glyph) => {
      const width =
        Math.min(glyph.right, clipsX ? right : glyph.right) -
        Math.max(glyph.left, clipsX ? left : glyph.left);
      const height =
        Math.min(glyph.bottom, clipsY ? bottom : glyph.bottom) -
        Math.max(glyph.top, clipsY ? top : glyph.top);
      return width > 0 && height > 0;
    });
  };
  const marked = (element: Element, look: CSSStyleDeclaration): DrawnMark | null => {
    const width = Number.parseFloat(look.outlineWidth);
    const transparent =
      look.outlineColor === "transparent" || /^rgba\((?:[^,]+,){3}\s*0\)$/.test(look.outlineColor);
    if (
      !element.checkVisibility({ opacityProperty: true, visibilityProperty: true }) ||
      look.outlineStyle === "none" ||
      look.outlineStyle === "hidden" ||
      !(width > 0) ||
      transparent
    ) {
      return null;
    }
    const box = element.getBoundingClientRect();
    const outset = width + Number.parseFloat(look.outlineOffset);
    const mark = {
      color: look.outlineColor,
      height: box.height + 2 * outset,
      width: box.width + 2 * outset,
    };
    return mark.width > 0 && mark.height > 0 ? mark : null;
  };

  if (request.read === "editor") {
    type PmNode = { type: { name: string }; attrs: Record<string, unknown> };
    const view = (window as unknown as Record<string, unknown>)[request.key] as
      | {
          state: {
            doc: {
              toJSON(): unknown;
              descendants(visit: (node: PmNode, position: number) => boolean | undefined): void;
            };
            selection: { toJSON(): unknown };
          };
          nodeDOM(position: number): Node | null;
        }
      | undefined;
    if (view === undefined) throw new Error(`no editor view is kept on the page as ${request.key}`);
    const selection = document.getSelection();
    const range = selection !== null && selection.rangeCount > 0 ? selection.getRangeAt(0) : null;
    const selects = (element: Element): boolean => {
      if (range === null) return false;
      const whole = document.createRange();
      whole.selectNode(element);
      return (
        range.compareBoundaryPoints(Range.START_TO_START, whole) <= 0 &&
        range.compareBoundaryPoints(Range.END_TO_END, whole) >= 0
      );
    };
    const html: DrawnHtml[] = [];
    view.state.doc.descendants((node, position) => {
      if (node.type.name !== "html") return true;
      const value = String(node.attrs.value ?? "");
      const dom = view.nodeDOM(position);
      const element = dom instanceof Element ? dom : (dom?.parentElement ?? null);
      if (element === null || !element.isConnected) {
        html.push({ mark: null, position, selected: false, shown: false, value });
        return false;
      }
      const look = getComputedStyle(element);
      html.push({
        mark: marked(element, look),
        position,
        selected: selects(element),
        shown: paints(element, look),
        value,
      });
      return false;
    });
    return {
      doc: view.state.doc.toJSON(),
      html,
      selection: view.state.selection.toJSON(),
    } as EditorState;
  }

  if (!(root instanceof HTMLElement)) throw new Error("the read's root is no HTML element");
  const unpainted: HTMLElement[] = [];
  for (const element of Array.from(root.querySelectorAll("*"))) {
    if (!(element instanceof HTMLElement)) continue;
    if (unpainted.some((outer) => outer.contains(element))) continue;
    const look = getComputedStyle(element);
    if (look.visibility !== "visible") continue;
    if (look.display !== "contents" && element.getClientRects().length === 0) continue;
    if (element.innerText === "") continue;
    if (!paints(element, look)) unpainted.push(element);
  }
  if (unpainted.length === 0) return root.innerText;
  const paths = unpainted.map((element) => {
    const path: number[] = [];
    for (let at: Node = element; at !== root && at.parentNode !== null; at = at.parentNode) {
      path.unshift(Array.prototype.indexOf.call(at.parentNode.childNodes, at));
    }
    return path;
  });
  const copy = root.cloneNode(true) as HTMLElement;
  const copied = paths.map((path) =>
    path.reduce<Node>((at, index) => at.childNodes[index] as Node, copy)
  );
  for (const node of copied) node.parentNode?.removeChild(node);
  root.after(copy);
  try {
    return copy.innerText;
  } finally {
    copy.remove();
  }
}

function editorState(page: Page, of: EditorOf): Promise<EditorState> {
  const request: PaintedRequest = {
    key: of === "document" ? "__unreadCaretView" : VERSION_VIEW,
    read: "editor",
  };
  return page.locator(":root").evaluate(paintedReading, request) as Promise<EditorState>;
}

export function settledEditor(page: Page, of: EditorOf): Promise<EditorState> {
  return settledValue(`the ${of} editor's state`, () => editorState(page, of));
}

export function expectHtmlFollowsPredicate(
  state: EditorState,
  occurrences: readonly HtmlOccurrence[],
  what: string
): void {
  expect(
    state.html.map((node) => ({ shown: node.shown, value: node.value })),
    `${what}: each html node is drawn as the predicate reads the editor's own tree`
  ).toEqual(
    occurrences.map((occurrence) => ({ shown: !occurrence.qualifies, value: occurrence.value }))
  );
}

const CARET_MARK_MAX_WIDTH = 3;

function markExtent(node: DrawnHtml): "none" | "caret-wide" | "wider" {
  if (node.mark === null) return "none";
  return node.mark.width <= CARET_MARK_MAX_WIDTH ? "caret-wide" : "wider";
}

export function expectMarksFollowSelection(
  state: EditorState,
  occurrences: readonly HtmlOccurrence[],
  what: string
): void {
  const { anchor, head = anchor, type } = state.selection;
  const covers = (position: number): boolean => {
    if (type === "all") return true;
    if (anchor === undefined || head === undefined) return false;
    if (type === "node") return anchor === position;
    return (
      type === "text" &&
      Math.min(anchor, head) <= position &&
      position + 1 <= Math.max(anchor, head)
    );
  };
  for (const [index, node] of state.html.entries()) {
    const at = `${what}: the html node at ${node.position}`;
    if (occurrences[index]?.qualifies !== true) {
      expect(markExtent(node), `${at}, which the editor shows, draws no mark`).toBe("none");
    } else if (covers(node.position)) {
      expect(
        { mark: markExtent(node), selected: node.selected },
        `${at}, hidden and covered by the editor's selection, draws a mark the width of a caret, and the page's selection covers its element`
      ).toEqual({ mark: "caret-wide", selected: true });
    } else {
      expect(
        { mark: markExtent(node), selected: node.selected },
        `${at}, hidden and left by the editor's selection, draws no mark, and the page's selection leaves its element`
      ).toEqual({ mark: "none", selected: false });
    }
  }
}

export function shownText(root: Locator, what: string): Promise<string> {
  const request: PaintedRequest = { read: "text" };
  return settledValue(
    `the words ${what} shows`,
    () => root.evaluate(paintedReading, request) as Promise<string>
  );
}

export function markerAbsence(text: string, form: FormInput): string[] {
  const failures: string[] = [];
  if (text.includes("<!--") || text.includes("-->")) {
    failures.push(`the surface shows the comment's characters: ${JSON.stringify(text)}`);
  }
  if (form.block !== null && !text.includes(form.block.text)) {
    failures.push(`the surface shows no ${JSON.stringify(form.block.text)}`);
  }
  return failures;
}

export function expectCommentsShown(text: string, fixture: DrawingFixture, what: string): void {
  let from = 0;
  for (const occurrence of fixture.occurrences) {
    const at = text.indexOf(occurrence.value, from);
    expect(
      at,
      `${what}: ${fixture.name} shows ${occurrence.value} after offset ${from}`
    ).toBeGreaterThanOrEqual(0);
    from = at + occurrence.value.length;
  }
  expect(fixture.occurrences.length, `${what}: ${fixture.name} holds an html node`).toBeGreaterThan(
    0
  );
}

export async function expectBoxAndBlock(root: Locator, form: FormInput): Promise<void> {
  const item = root.locator('li[data-item-type="task"]').first();
  await expect(item).toBeVisible();
  await expect(item).toHaveAttribute("data-checked", String(form.checked));
  const box = item.locator('input[type="checkbox"]').first();
  await expect(box).toBeVisible();
  if (form.checked) await expect(box).toBeChecked();
  else await expect(box).not.toBeChecked();
  if (form.block === null) return;
  const block =
    form.block.type === "heading"
      ? item.locator("h1, h2, h3, h4, h5, h6")
      : form.block.type === "blockquote"
        ? item.locator("blockquote")
        : item;
  await expect(block.filter({ hasText: form.block.text }).first()).toBeVisible();
}

export function formOf(fixture: DrawingFixture): FormInput {
  return formInputOf(fixture.tree, fixture.name);
}

export interface WatchedAnswers {
  readonly answers: {
    readonly path: string;
    readonly query: string;
    readonly requestId: string;
    readonly startedAt: number;
    readonly endedAt: number;
    readonly body: unknown;
  }[];
  settled(): Promise<void>;
  dispose(): void;
}

const requestIds = new WeakMap<Request, string>();

export function watchAnswers(
  page: Page,
  wanted: (path: string, query: URLSearchParams) => boolean
): WatchedAnswers {
  const answers: WatchedAnswers["answers"] = [];
  const reading = new Set<Promise<void>>();
  const listener = (request: Request): void => {
    const url = new URL(request.url());
    const path = url.pathname;
    if (!wanted(path, url.searchParams) || request.method() !== "GET") return;
    const { startTime: startedAt, responseEnd } = request.timing();
    const endedAt = startedAt + responseEnd;
    const requestId = requestIds.get(request) ?? randomUUID();
    requestIds.set(request, requestId);
    const read = request
      .response()
      .then((response) => response?.json())
      .then((body: unknown) => {
        if (body !== undefined) {
          answers.push({ body, endedAt, path, query: url.search, requestId, startedAt });
        }
      })
      .catch(() => undefined)
      .finally(() => reading.delete(read));
    reading.add(read);
  };
  page.on("requestfinished", listener);
  return {
    answers,
    dispose: () => page.off("requestfinished", listener),
    settled: async () => {
      while (reading.size > 0) await Promise.all([...reading]);
    },
  };
}

export function treesOf(body: unknown, id: string, field: string): DocumentJSON[] {
  const found: DocumentJSON[] = [];
  const walk = (value: unknown): void => {
    if (Array.isArray(value)) {
      value.forEach(walk);
      return;
    }
    if (value === null || typeof value !== "object") return;
    const object = value as Record<string, unknown>;
    const tree = object[field];
    if (object.id === id && tree !== null && typeof tree === "object") {
      found.push(tree as DocumentJSON);
    }
    Object.values(object).forEach(walk);
  };
  walk(body);
  return found;
}

const running = new Map<TestInfo, RowEvidence>();

export class RowEvidence {
  private readonly entries: Record<string, unknown>[] = [];
  private attached = false;

  constructor(
    private readonly testInfo: TestInfo,
    private readonly row: string
  ) {
    running.set(testInfo, this);
  }

  add(entry: Record<string, unknown>): void {
    this.entries.push(entry);
  }

  async attach(): Promise<void> {
    if (this.attached) return;
    this.attached = true;
    running.delete(this.testInfo);
    await this.testInfo.attach(`${this.row}.json`, {
      body: JSON.stringify(
        { entries: this.entries, row: this.row, status: this.testInfo.status },
        null,
        2
      ),
      contentType: "application/json",
    });
  }
}

export async function attachRowEvidence(testInfo: TestInfo): Promise<void> {
  await running.get(testInfo)?.attach();
}
