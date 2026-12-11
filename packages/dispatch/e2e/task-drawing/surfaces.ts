/** What the task-comment drawing rows read of a page: an editor's own tree, selection and the
 *  drawing of each of its `html` nodes, a drawn body's box and following block, the words a
 *  surface shows a reader, and the JSON of the responses a page read. Every read is scoped to the
 *  production mount the row names, never `body.textContent`: a page holds other drawings, and the
 *  source panes and negative fixtures hold the comment's characters on purpose. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { settledValue } from "../settled";
import { expect, type Locator, type Page, type Request, type TestInfo } from "../test";
import { keepDocumentView } from "../unread-caret";
import type { DrawingFixture } from "./fixtures";
import { type FormInput, formInputOf, type HtmlOccurrence } from "./trees";

/** One `html` node of an editor's document, with whether the page draws it where a reader sees
 *  it: whether its element paints a glyph of its text (`paintedReading`), the mark its element
 *  draws around its box, and whether the page's selection covers that element. */
export interface DrawnHtml {
  readonly position: number;
  readonly value: string;
  readonly shown: boolean;
  /** The outline the element draws around its box, or `null` where it draws none. */
  readonly mark: DrawnMark | null;
  /** Whether the page's selection, its DOM range, covers the element whole. */
  readonly selected: boolean;
}

/** An outline an element draws around its box, as the live editor marks a hidden comment the
 *  selection covers (`.dispatch-task-form-comment-selected` in `@legion/proof-editor`'s
 *  `lib.css`): the extent it covers, the element's border box outset on each side by the
 *  outline's width and offset, and its colour as the page computes it. */
export interface DrawnMark {
  readonly width: number;
  readonly height: number;
  readonly color: string;
}

/** An editor's state: its document, its selection as ProseMirror writes it, and each `html` node
 *  of the document with how it is drawn. */
export interface EditorState {
  readonly doc: DocumentJSON;
  readonly selection: { readonly type: string; readonly anchor?: number; readonly head?: number };
  readonly html: readonly DrawnHtml[];
}

/** Which of a page's editors a read names: the live document's, kept by `keepDocumentView`
 *  (`e2e/unread-caret.ts`), or a past version's read-only one (`VersionView`), which a page of a
 *  version holds beside the hidden live one and which that helper cannot tell apart. */
export type EditorOf = "document" | "version";

/** Where the version's editor is kept on the page's window. */
const VERSION_VIEW = "__taskDrawingVersionView";

/** The version view's editor, the one `keepVersionView` keeps. */
export const VERSION_EDITOR =
  '[data-testid="version-view"] [role="textbox"][aria-label="Document editor"]';

/** Keeps the version view's ProseMirror `EditorView` on the page's window, read as
 *  `keepDocumentView` reads the live editor's: through Chromium's DevTools protocol, from the
 *  `this` its `DOMObserver` binds its `selectionchange` listener to, choosing the listener whose
 *  view's root is the version view's editor. */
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

/** Keeps the editor `of` names on the page's window. */
export async function keepEditor(page: Page, of: EditorOf): Promise<void> {
  if (of === "document") await keepDocumentView(page);
  else await keepVersionView(page);
}

/** What a read of the page asks `paintedReading` for: the words `root` shows, or the state of the
 *  editor kept on the page's window as `key`. */
type PaintedRequest = { readonly read: "text" } | { readonly read: "editor"; readonly key: string };

/**
 * Runs in the page and answers what a person sees: the words `root` shows, or the kept editor's
 * state with whether each `html` node's element paints a glyph of its text. One function serves
 * both reads, so the words and the drawing are judged by one measure. An editor's read finds its
 * editor on the page's window by `key` and leaves `root` unused.
 *
 * An element paints a glyph where a rect of its contents has an area above zero inside its own
 * clip: its padding box, where its display makes it a box and its overflow is not `visible`. An
 * element that is not rendered, or whose visibility is not `visible`, paints none. A comment a
 * browser draws as text paints its glyphs; one drawn as a box of zero width that clips its text,
 * or taken out of the layout, paints none.
 *
 * The words are the browser's layout of `root` (`innerText`) without the text of each element
 * that paints none of it. `innerText` already leaves out an element that is not rendered or not
 * visible, but keeps the text of a rendered box that clips it all away; such an element is taken
 * out of a copy of `root`, laid out beside `root` for that one read and removed in the same task,
 * so the page's own elements are never changed.
 *
 * An editor's read also gives each `html` node's element the outline it draws around its box
 * (`DrawnMark`): one whose style is neither `none` nor `hidden`, whose width is above zero and
 * whose colour is not wholly transparent, on a visible element whose effective opacity is above
 * zero, where the box it outsets has an area above zero. The effective opacity is the element's
 * computed `opacity` multiplied by each ancestor's up to the document element: an element at
 * opacity 0, or inside an ancestor at opacity 0, draws its outline wholly transparent, though its
 * own visibility and outline colour say nothing of it. The live editor draws the mark of a
 * selected hidden comment as an outline, which changes no layout and leaves the comment's glyphs
 * clipped. It gives each element, too, whether the page's selection covers it: whether the DOM
 * range the browser selects starts at or before the element and ends at or after it, as a
 * reader's drag or ProseMirror's own selection leaves it.
 */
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
  const opacity = (element: Element, look: CSSStyleDeclaration): number => {
    let product = Number.parseFloat(look.opacity);
    for (let at = element.parentElement; at !== null; at = at.parentElement) {
      product *= Number.parseFloat(getComputedStyle(at).opacity);
    }
    return product;
  };
  const marked = (element: Element, look: CSSStyleDeclaration): DrawnMark | null => {
    const width = Number.parseFloat(look.outlineWidth);
    const transparent =
      look.outlineColor === "transparent" || /^rgba\((?:[^,]+,){3}\s*0\)$/.test(look.outlineColor);
    if (
      look.visibility !== "visible" ||
      look.outlineStyle === "none" ||
      look.outlineStyle === "hidden" ||
      !(width > 0) ||
      transparent ||
      !(opacity(element, look) > 0)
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
  // An element whose visibility is not `visible` is left to `innerText`, which already leaves out
  // its own text and keeps the text of a visible element inside it. So is an element that is not
  // rendered, whose text `root.innerText` leaves out too: one with no rect whose display is not
  // `contents` (a `contents` element has no box of its own, but its children are drawn).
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
  // Each element's place in `root` as the child indexes that lead to it, read before the copy
  // loses any node.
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

/** The kept editor's state now (`EditorState`). */
function editorState(page: Page, of: EditorOf): Promise<EditorState> {
  const request: PaintedRequest = {
    key: of === "document" ? "__unreadCaretView" : VERSION_VIEW,
    read: "editor",
  };
  return page.locator(":root").evaluate(paintedReading, request) as Promise<EditorState>;
}

/** The editor's state once two reads a poll apart agree. */
export function settledEditor(page: Page, of: EditorOf): Promise<EditorState> {
  return settledValue(`the ${of} editor's state`, () => editorState(page, of));
}

/** Asserts that each `html` node the editor draws is drawn as the predicate says: hidden where
 *  the tree's own occurrence at that place is the form's comment, shown otherwise. The tree's
 *  occurrences are read off the editor's document itself, so the rule follows every transition. */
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

/** The widest a selected hidden comment's mark may be and still be the width of a caret: the
 *  live editor's mark is a 1 px outline on each side of a box of zero width, 2 px in all, and a
 *  browser draws its caret 1 or 2 px wide. */
export const CARET_MARK_MAX_WIDTH = 3;

/** How an `html` node's element draws its mark: none, one no wider than a caret, or a wider one. */
function markExtent(node: DrawnHtml): "none" | "caret-wide" | "wider" {
  if (node.mark === null) return "none";
  return node.mark.width <= CARET_MARK_MAX_WIDTH ? "caret-wide" : "wider";
}

/** Asserts that each `html` node the editor hides draws a mark the width of a caret, and that the
 *  page's selection, its DOM range, covers the node's element, exactly while the editor's own
 *  selection covers the node whole - a node selection of it, or a text or whole-document
 *  selection across it - as the live editor marks it, and that no other `html` node draws one.
 *  A node is hidden where the tree's own occurrence at that place is the form's comment
 *  (`expectHtmlFollowsPredicate`, which also holds that a hidden node paints no glyph). Each
 *  node is asserted on its own, so a failure names the node, and whether the editor's selection
 *  covered it. */
export function expectMarksFollowSelection(
  state: EditorState,
  occurrences: readonly HtmlOccurrence[],
  what: string
): void {
  const { anchor, head = anchor, type } = state.selection;
  // An `html` node is a leaf of size one.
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

/** The words of `root` a person sees, as the browser lays them out, without the text of any
 *  element that paints none of it (`paintedReading`), read until two reads a poll apart agree. */
export function shownText(root: Locator, what: string): Promise<string> {
  const request: PaintedRequest = { read: "text" };
  return settledValue(
    `the words ${what} shows`,
    () => root.evaluate(paintedReading, request) as Promise<string>
  );
}

/** Asserts `text`, the words a form's surface shows, hold no character of the form's comment and
 *  hold the block after it, and answers the sentences of what failed rather than throwing, so a
 *  row can hold pinned main to failing it. */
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

/** Asserts a surface of a negative fixture shows every one of its comments as pinned main draws
 *  it: the value of each `html` node, in document order. */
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

/** Asserts `root`, a full drawing of a task form, shows the form's box ticked as its task is and
 *  the block after its comment: an editor's task item draws its box as an input
 *  (`task-checkboxes` of the editor), a body's as `input[data-markdown-task-checkbox]`
 *  (`drawTaskCheckboxes`). */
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

/** The form of `fixture`'s own tree: its comment, its box and its block. */
export function formOf(fixture: DrawingFixture): FormInput {
  return formInputOf(fixture.tree, fixture.name);
}

/** The JSON answers a page read, each with its path, its query and when its request started
 *  (milliseconds since the epoch, `Request.timing`), in arrival order (`watchAnswers`). A body
 *  is read once its request has finished, so a reader waits on `settled` first; `dispose` stops
 *  the watch, as a row moves on to its next fixture. */
export interface WatchedAnswers {
  readonly answers: {
    readonly path: string;
    readonly query: string;
    readonly startedAt: number;
    readonly body: unknown;
  }[];
  settled(): Promise<void>;
  dispose(): void;
}

/** Every JSON answer `page` reads with a GET from a path `wanted` takes, from now on. Each body
 *  is read on `requestfinished`, once the browser holds all of it: a response whose body never
 *  finishes (a request the page dropped, or one still open when the row ends) is no answer the
 *  page drew from, and reading it at `response` would leave `settled` waiting until the page
 *  closes, which only the row's own teardown, after `settled`, does. */
export function watchAnswers(page: Page, wanted: (path: string) => boolean): WatchedAnswers {
  const answers: { path: string; query: string; startedAt: number; body: unknown }[] = [];
  const reading = new Set<Promise<void>>();
  const listener = (request: Request): void => {
    const url = new URL(request.url());
    const path = url.pathname;
    if (!wanted(path) || request.method() !== "GET") return;
    const startedAt = request.timing().startTime;
    const read = request
      .response()
      .then((response) => response?.json())
      .then((body: unknown) => {
        if (body !== undefined) answers.push({ body, path, query: url.search, startedAt });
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

/** Every value of a `<field>` member of an object whose `id` is `id`, anywhere in `body`. */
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

/** The evidence of each row still running, so a row that fails attaches what it recorded
 *  (`attachRowEvidence`). */
const running = new Map<TestInfo, RowEvidence>();

/** The evidence one row records, entry by entry, and attaches once, when it ends: each
 *  fixture's mount, input mode, tree and policy, its completed render state, the words it
 *  showed, its projected words and its source evidence. */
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

/** Attaches the evidence of the row `testInfo` names where the row did not attach it itself, as
 *  a row that failed part-way does: each spec file calls it from its `afterEach`. */
export async function attachRowEvidence(testInfo: TestInfo): Promise<void> {
  await running.get(testInfo)?.attach();
}
