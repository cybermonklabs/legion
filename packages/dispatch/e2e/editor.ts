import type { Ask } from "@legion/contracts";
import type { ParagraphReading } from "@legion/proof-editor/reading";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import {
  type Browser,
  expect,
  type JSHandle,
  type Locator,
  type Page,
  type Route,
  type WebSocketRoute,
} from "@playwright/test";
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import type { EditorHandle } from "../web/src/features/doc/editor";

import { createIssue, createProject, getArtifactBlocks, getArtifactText, getIssue } from "./api";
import {
  type ClientClockRange,
  carriesClocks,
  type DocumentFrame,
  documentFrame,
  updateClocks,
} from "./document-frames";
import { untilRoutesSeeRequests } from "./held-press";
import { clickWithRendererDiagnosis, setExpanded, settledState } from "./settled";
import { asUser } from "./users";

export interface PageReading {
  readonly behindDialog?: boolean;
}

export function documentEditor(page: Page, { behindDialog = false }: PageReading = {}): Locator {
  return page.getByRole("textbox", { includeHidden: behindDialog, name: "Document editor" });
}

export interface EditorModel {
  readonly markdown: string;
  readonly selection: { readonly from: number; readonly to: number; readonly empty: boolean };
}

export async function editorDocument(scope: Locator): Promise<EditorModel> {
  let read: EditorModel | "no map" | undefined;
  await expect
    .poll(async () => {
      read = await scope.evaluate((element): EditorModel | "no map" | undefined => {
        const handles = window.__dispatchEditorHandles;
        if (handles === undefined) return "no map";
        const root = element.matches(".ProseMirror")
          ? element
          : element.querySelector(".ProseMirror");
        const handle = root === null ? undefined : handles.get(root);
        if (handle === undefined || handle.view.isDestroyed) return undefined;
        const { from, to, empty } = handle.view.state.selection;
        return { markdown: handle.getMarkdown(), selection: { from, to, empty } };
      });
      return read !== undefined;
    }, "the editor's whole model is available")
    .toBe(true);
  if (read === "no map") {
    throw new Error(
      "the page has no window.__dispatchEditorHandles: the spec must install it with installEditorHandles before the page loads"
    );
  }
  if (read === undefined) throw new Error("the editor's whole model is unavailable");
  return read;
}

export async function installEditorHandles(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.__dispatchEditorHandles = new WeakMap();
  });
}

export function documentTexts(nodes: Locator): Promise<string[]> {
  return nodes.evaluateAll((elements) =>
    elements.map((element) => {
      const copy = element.cloneNode(true) as Element;
      for (const chrome of copy.querySelectorAll('[contenteditable="false"]')) chrome.remove();
      return copy.textContent ?? "";
    })
  );
}

function authorshipIn(target: Element | Element[]): [string, string | null][][] {
  return (Array.isArray(target) ? target : [target]).map((root) => {
    const runs: [string, string | null][] = [];
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const text = node.textContent ?? "";
      if (node.parentElement?.isContentEditable !== true || text === "") continue;
      const by =
        node.parentElement.closest('[data-proof="authored"]')?.getAttribute("data-by") ?? null;
      const last = runs.at(-1);
      if (last !== undefined && last[1] === by) last[0] += text;
      else runs.push([text, by]);
    }
    return runs;
  });
}

export async function authorship(block: Locator): Promise<[string, string | null][]> {
  const [runs] = await block.evaluate(authorshipIn);
  return runs;
}

export function authorships(blocks: Locator): Promise<[string, string | null][][]> {
  return blocks.evaluateAll(authorshipIn);
}

export function connectedDot(
  scope: Page | Locator,
  { behindDialog = false }: PageReading = {}
): Locator {
  return scope.getByRole("status", { includeHidden: behindDialog, name: "connected" });
}

export async function openSpec(
  page: Page,
  issueKey: string,
  text: string,
  options?: Parameters<Page["goto"]>[1]
): Promise<void> {
  await page.goto(`/issues/${issueKey}/spec`, options);
  await expect(documentEditor(page)).toContainText(text);
  await expect(connectedDot(page)).toHaveText("connected");
}

export async function openSpecAndAwaitHeadingIds(
  page: Page,
  issueKey: string,
  artifactId: string,
  text: string
): Promise<string | undefined> {
  const before = (await getArtifactText(artifactId)).token;
  await page.goto(`/issues/${issueKey}/spec`);
  await expect(documentEditor(page)).toContainText(text);
  let after = before;
  await expect
    .poll(async () => {
      after = (await getArtifactText(artifactId)).token;
      return after;
    })
    .not.toBe(before);
  return after;
}

export async function openVersions(page: Page): Promise<Locator> {
  await clickWithRendererDiagnosis(
    "the document's Version control",
    page.getByRole("button", { name: /^Version(?: |$)/ })
  );
  return page.getByRole("listbox", { name: "Version options" });
}

export async function pickVersion(page: Page, version: number | null): Promise<void> {
  const versions = await openVersions(page);
  await versions
    .getByRole("option", {
      name: version === null ? /^Current\b/ : new RegExp(`^Version ${version}(?: — |$)`),
    })
    .click();
}

export function actionBar(page: Page): Locator {
  return page.locator(".dispatch-action-bar");
}

export async function barAction(
  page: Page,
  label: "Comment" | "Suggest" | "Ask",
  { behindDialog = false }: PageReading = {}
): Promise<void> {
  await expect(actionBar(page)).toBeInViewport();
  await actionBar(page)
    .getByRole("button", { exact: true, includeHidden: behindDialog, name: label })
    .click();
}

export async function openFromSidebar(page: Page, name: "Agents" | "Inbox"): Promise<void> {
  await page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: new RegExp(`^${name}`) })
    .click();
  await expect(page.getByRole("heading", { exact: true, level: 1, name })).toBeVisible();
}

export function composer(page: Page): Locator {
  return page.getByRole("form", { name: "Comment composer" });
}

export function markSpan(page: Page, markId: string, reading?: PageReading): Locator {
  return documentEditor(page, reading).locator(`[data-id="${markId}"]`);
}

export function markTexts(spans: Locator): Promise<Record<string, string>> {
  return spans.evaluateAll((elements) => {
    const texts: Record<string, string> = {};
    for (const element of elements) {
      const id = element.getAttribute("data-id") ?? "";
      const copy = element.cloneNode(true) as Element;
      // Another reader's caret in the marked text draws their name inside the mark.
      for (const cursor of copy.querySelectorAll(".proof-collab-cursor")) cursor.remove();
      texts[id] = (texts[id] ?? "") + (copy.textContent ?? "");
    }
    return texts;
  });
}

export async function expectMark(page: Page, markId: string, quote: string): Promise<void> {
  const spans = markSpan(page, markId);
  await expect(spans.first()).toBeVisible();
  await expect.poll(async () => (await markTexts(spans))[markId] ?? "").toBe(quote);
}

export function cursorLabel(page: Page, name: string): Locator {
  return page.locator(".proof-collab-cursor__label", { hasText: name });
}

export async function selectEditorText(
  page: Page,
  quote: string,
  reading?: PageReading
): Promise<void> {
  await setEditorRange(documentEditor(page, reading), { extent: "whole", quote });
  await actionBar(page).waitFor({ state: "visible" });
}

export function selectEditorQuote(page: Page, quote: string): Promise<void> {
  return setEditorRange(documentEditor(page), { anyText: true, extent: "whole", quote });
}

export function placeCaret(
  page: Page,
  edge: "before" | "after",
  quote: string,
  scope?: Locator
): Promise<void> {
  return setEditorRange(documentEditor(page), { extent: edge, quote }, scope);
}

export function selectTextIn(page: Page, scope: Locator, quote: string): Promise<void> {
  return setEditorRange(documentEditor(page), { extent: "whole", quote }, scope);
}

export function placeCaretAtEnd(editor: Locator): Promise<void> {
  return setEditorRange(editor, { extent: "end" });
}

export function placeCaretIn(
  editor: Locator,
  edge: "before" | "after",
  quote: string
): Promise<void> {
  return setEditorRange(editor, { extent: edge, quote });
}

type EditorRange =
  | { anyText?: boolean; extent: "whole" | "before" | "after"; quote: string }
  | { extent: "end" };

async function setEditorRange(
  editor: Locator,
  target: EditorRange,
  scope?: Locator
): Promise<void> {
  await editor.waitFor();
  await editor.focus();
  await (scope ?? editor).evaluate((root, target) => {
    const range = document.createRange();
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    if (target.extent === "end") {
      let last: Node | null = null;
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        if (node.parentElement?.isContentEditable === true) last = node;
      }
      if (last === null) throw new Error("the editor holds no text a caret can enter");
      range.setStart(last, last.textContent?.length ?? 0);
    } else {
      const { anyText, extent, quote } = target;
      const runs: { node: Node; start: number; end: number }[] = [];
      let text = "";
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        if (anyText !== true && node.parentElement?.isContentEditable !== true) continue;
        const start = text.length;
        text += node.textContent ?? "";
        runs.push({ end: text.length, node, start });
      }
      const index = text.indexOf(quote);
      const first = runs.find((run) => run.start <= index && index < run.end);
      const last = runs.find(
        (run) => run.start < index + quote.length && index + quote.length <= run.end
      );
      if (index < 0 || first === undefined || last === undefined) {
        throw new Error(`quote is not in the editor: ${quote}`);
      }
      const startAt = { node: first.node, offset: index - first.start };
      const endAt = { node: last.node, offset: index + quote.length - last.start };
      const from = extent === "after" ? endAt : startAt;
      const to = extent === "before" ? startAt : endAt;
      range.setStart(from.node, from.offset);
      range.setEnd(to.node, to.offset);
    }
    const selection = window.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
  }, target);
}

export function tableCell(editor: Locator, text: string): Locator {
  return editor.locator("th, td").filter({ hasText: new RegExp(`^${text}$`) });
}

export async function dragAcrossCells(page: Page, from: Locator, to: Locator): Promise<void> {
  const middle = async (cell: Locator) => {
    await expect(cell).toBeVisible();
    const words = cell.locator("[data-markdown-table-header-text]");
    const box = await ((await words.count()) === 0 ? cell : words).boundingBox();
    if (box === null) throw new Error(`the cell ${cell} has no layout`);
    return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  };
  await from.scrollIntoViewIfNeeded();
  await to.scrollIntoViewIfNeeded();
  const start = await middle(from);
  const end = await middle(to);
  await page.mouse.move(start.x, start.y);
  await page.mouse.down();
  await page.mouse.move(end.x, end.y, { steps: 10 });
  await page.mouse.up();
}

export async function deleteEditorText(page: Page, quote: string): Promise<void> {
  await selectEditorText(page, quote);
  await page.keyboard.press("Backspace");
}

export async function typeAtEnd(page: Page, text: string): Promise<void> {
  await setEditorRange(documentEditor(page), { extent: "end" });
  await page.keyboard.press("Enter");
  await page.keyboard.type(text);
}

export function marginCard(page: Page, id: string): Locator {
  return page.locator(`[data-margin-item="${id}"]`);
}

export async function openMarginCard(page: Page, id: string): Promise<Locator> {
  await expect(page.getByRole("article", { exact: true, name: "Document" })).toHaveAttribute(
    "data-document-drawn",
    "true"
  );
  const card = marginCard(page, id);
  const toggle = card.getByRole("button", { expanded: false }).first();
  await setExpanded("the margin thread", toggle, "open", card);
  return card;
}

export function openedThreadCard(page: Page, project: string, rootId: string): Locator {
  return project === "iphone"
    ? page.getByRole("dialog", { name: "Thread" }).getByTestId(`margin-comment-${rootId}`)
    : marginCard(page, rootId);
}

export async function setSheet(page: Page, project: string, open: boolean): Promise<void> {
  if (project !== "iphone") {
    return;
  }
  const sheet = page.getByTestId("margin-sheet");
  const shown = await settledState("the margin sheet", [
    ["open", sheet.and(page.locator('[data-expanded="true"]'))],
    ["shut", sheet.and(page.locator('[data-expanded="false"]'))],
  ]);
  if (shown !== (open ? "open" : "shut")) {
    if (open) {
      await clickWithRendererDiagnosis(
        "the margin's review panel control",
        page.getByRole("button", { name: /Open review panel/ })
      );
    } else {
      await page.mouse.click(1, 1);
    }
  }
  await expect(sheet).toHaveAttribute("data-expanded", String(open));
}

export function threadCard(page: Page, rootId: string): Locator {
  return page.locator(`[data-turn="comment:${rootId}"]`).locator(`[data-margin-item="${rootId}"]`);
}

export async function openedTurnThread(page: Page, turn: Locator): Promise<Locator> {
  await clickWithRendererDiagnosis(
    "the turn's Expand thread",
    turn.getByRole("button", { exact: true, name: "Expand thread" })
  );
  const dialog = page.getByRole("dialog", { name: "Thread" });
  const opened = await settledState("the turn's opened thread", [
    ["dialog", dialog],
    ["in place", turn.getByRole("button", { exact: true, name: "Collapse thread" })],
  ]);
  return opened === "dialog" ? dialog : turn;
}
export type { ParagraphReading };

export async function expectParagraphReadings(
  view: Locator,
  reading: ParagraphReading[]
): Promise<void> {
  const rows = view.locator("p");
  await expect(rows).toHaveCount(reading.length);
  await expect
    .poll(() =>
      rows.evaluateAll((paragraphs) =>
        paragraphs.map((paragraph) => {
          const texts = (selector: string) =>
            [...paragraph.querySelectorAll(selector)].map((element) => element.textContent);
          return {
            emphasized: texts("em"),
            strong: texts("strong"),
            struck: texts("del"),
            text: paragraph.textContent?.replace(/\s+/g, " ").trim(),
          };
        })
      )
    )
    .toEqual(reading);
}

export function conversationFilter(page: Page, label: "All" | "Closed" | "Open"): Locator {
  return page
    .getByRole("group", { name: "Conversations" })
    .getByRole("button", { exact: true, name: label });
}

export function needsYouCards(page: Page): Locator {
  return page.locator('[data-margin-section="needs-you"]');
}

export function countDocumentSockets(page: Page, documentId?: string): () => number {
  let count = 0;
  page.on("websocket", (socket) => {
    const path = new URL(socket.url()).pathname;
    if (documentId === undefined ? path.startsWith("/ws/doc/") : path === `/ws/doc/${documentId}`) {
      count += 1;
    }
  });
  return () => count;
}

const PROBE = { intervals: [50, 50, 100, 200, 500] };

export async function reconnectedSockets(
  page: Page,
  sockets: () => number,
  count: number
): Promise<void> {
  await expect
    .poll(async () => {
      await page.clock.fastForward(RECONNECT_SPREAD_MS);
      return sockets();
    }, PROBE)
    .toBe(count);
}

export function openDocumentSockets(page: Page): () => number {
  let open = 0;
  page.on("websocket", (socket) => {
    if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
    open += 1;
    socket.on("close", () => {
      open -= 1;
    });
  });
  return () => open;
}

export async function mountedEditorHandle(page: Page): Promise<JSHandle<EditorHandle>> {
  await expect
    .poll(() =>
      documentEditor(page).evaluate((dom) => window.__dispatchEditorHandles?.has(dom) === true)
    )
    .toBe(true);
  return documentEditor(page).evaluateHandle((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the page's document editor has no handle");
    return handle;
  });
}

export interface EditorMemory {
  readonly clientID: number;
  readonly state: ReadonlyMap<number, number>;
  readonly pendingStructs: Uint8Array | null;
  readonly pendingDeletes: Uint8Array | null;
}

export async function editorMemory(page: Page): Promise<EditorMemory> {
  const read = await documentEditor(page).evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the page's document editor has no handle");
    const pluginStates = handle.view.state as unknown as Record<
      string,
      { doc?: Y.Doc } | undefined
    >;
    const doc = pluginStates["y-sync$"]?.doc;
    if (doc === undefined) throw new Error("the page's document editor holds no Yjs document");
    const encoded = (bytes: Uint8Array | null | undefined) => {
      if (bytes === null || bytes === undefined) return null;
      let binary = "";
      for (const byte of bytes) binary += String.fromCharCode(byte);
      return btoa(binary);
    };
    return {
      clientID: doc.clientID,
      pendingDeletes: encoded(doc.store.pendingDs),
      pendingStructs: encoded(doc.store.pendingStructs?.update),
      state: [...doc.store.clients].map(([client, structs]): [number, number] => {
        const last = structs.at(-1);
        return [client, last === undefined ? 0 : last.id.clock + last.length];
      }),
    };
  });
  const bytes = (text: string | null) =>
    text === null ? null : Uint8Array.from(Buffer.from(text, "base64"));
  return {
    clientID: read.clientID,
    pendingDeletes: bytes(read.pendingDeletes),
    pendingStructs: bytes(read.pendingStructs),
    state: new Map(read.state),
  };
}

export async function insertRefusedList(
  page: Page,
  into: "paragraph" | "requirement",
  words: string
): Promise<number> {
  return documentEditor(page).evaluate(
    (dom, { into, words }) => {
      const handle = window.__dispatchEditorHandles?.get(dom);
      const state = handle?.view.state as unknown as
        | Record<string, { doc: Y.Doc; type: Y.XmlFragment } | undefined>
        | undefined;
      const sync = state?.["y-sync$"];
      if (sync === undefined) throw new Error("no editor document");
      const holder = sync.type.toArray().find((node) => (node as Y.XmlElement).nodeName === into) as
        | Y.XmlElement
        | undefined;
      const paragraph =
        into === "paragraph" ? holder : (holder?.get(0) as Y.XmlElement | undefined);
      const text = paragraph?.get(0) as Y.XmlText | undefined;
      if (holder === undefined || paragraph === undefined || text === undefined) {
        throw new Error(`the document holds no ${into} with text`);
      }
      const Element = paragraph.constructor as new (name: string) => Y.XmlElement;
      const Text = text.constructor as new () => Y.XmlText;
      sync.doc.transact(() => {
        const list = new Element("bullet_list");
        holder.insert(holder.length, [list]);
        const item = new Element("list_item");
        list.insert(0, [item]);
        const line = new Element("paragraph");
        item.insert(0, [line]);
        const listed = new Text();
        line.insert(0, [listed]);
        listed.insert(0, words);
      });
      const last = (sync.doc.store.clients.get(sync.doc.clientID) ?? []).at(-1);
      return last === undefined ? 0 : last.id.clock + last.length;
    },
    { into, words }
  );
}

export function memoryHolds(memory: EditorMemory, range: ClientClockRange): boolean {
  if ((memory.state.get(range.client) ?? 0) > range.from) return true;
  if (memory.pendingStructs === null) return false;
  return Y.decodeUpdateV2(memory.pendingStructs).structs.some(
    (struct) =>
      !(struct instanceof Y.Skip) &&
      struct.id.client === range.client &&
      struct.id.clock < range.to &&
      range.from < struct.id.clock + struct.length
  );
}

export function updateHolds(update: Uint8Array, range: ClientClockRange): boolean {
  return carriesClocks(updateClocks(update), range);
}

export function lastFrameIndex(transport: DocumentTransport): number {
  return Math.max(
    -1,
    transport.clientFrames().at(-1)?.index ?? -1,
    transport.serverFrames().at(-1)?.index ?? -1
  );
}

export interface DocumentSocketClose {
  readonly socket: number;
  readonly by: "server" | "page" | "sever";
  readonly code?: number;
  readonly reason?: string;
}

export interface DocumentTransport {
  hold(): void;
  holdServerFrames(select?: (frame: DocumentFrame) => boolean): void;
  release(): Promise<number>;
  holdOpenings(): void;
  releaseOpenings(): void;
  releaseServerFrames(): Promise<void>;
  sever(): Promise<void>;
  severAfter(select: (frame: DocumentFrame) => boolean): void;
  closes(): readonly DocumentSocketClose[];
  clientFrames(): readonly DocumentFrame[];
  serverFrames(): readonly DocumentFrame[];
  holdClientFrames(select: (frame: DocumentFrame) => boolean): void;
  heldClientFrames(): readonly DocumentFrame[];
  releaseClientFrames(next?: (frame: DocumentFrame) => boolean): Promise<{
    readonly sent: readonly DocumentFrame[];
    readonly dropped: readonly DocumentFrame[];
  }>;
  sendHeldClientFrames(select: (frame: DocumentFrame) => boolean): Promise<{
    readonly sent: readonly DocumentFrame[];
    readonly dropped: readonly DocumentFrame[];
  }>;
  clientSendCounts(
    range: ClientClockRange,
    after?: number
  ): { readonly update: number; readonly step2: number };
}

export async function documentTransport(
  page: Page,
  { holding = false }: { holding?: boolean } = {}
): Promise<DocumentTransport> {
  interface Socket {
    readonly id: number;
    readonly route: WebSocketRoute;
    server?: WebSocketRoute;
    closed: boolean;
    closeForwarded: boolean;
    readonly pending: DocumentFrame[];
    readonly unanswered: DocumentFrame[];
    readonly forwarded: DocumentFrame[];
    readonly answers: Map<DocumentFrame, DocumentFrame>;
  }
  const connects: (() => void)[] = [];
  const heldServerFrames: { frame: DocumentFrame; route: WebSocketRoute }[] = [];
  const heldClientFrames: { frame: DocumentFrame; socket: Socket }[] = [];
  const clientFrames: DocumentFrame[] = [];
  const serverFrames: DocumentFrame[] = [];
  const live: Socket[] = [];
  const closes: DocumentSocketClose[] = [];
  let selectClientFrame: ((frame: DocumentFrame) => boolean) | undefined;
  let holdsServerFrame: ((frame: DocumentFrame) => boolean) | undefined;
  let severAfterFrame: ((frame: DocumentFrame) => boolean) | undefined;
  let releasing = !holding;
  let openings = Promise.resolve();
  let releaseOpenings = () => {};
  let nextSocket = 0;
  let nextFrame = 0;
  const send = (socket: Socket, frame: DocumentFrame): boolean => {
    if (socket.closed) return false;
    if (socket.server === undefined) {
      socket.pending.push(frame);
      return true;
    }
    if (frame.sync === "step2" || frame.sync === "update") socket.forwarded.push(frame);
    socket.server.send(frame.message);
    return true;
  };
  const deliver = (socket: Socket, frame: DocumentFrame) => {
    if (holdsServerFrame?.(frame) === true) {
      heldServerFrames.push({ frame, route: socket.route });
      return;
    }
    socket.route.send(frame.message);
  };
  const severSocket = async (socket: Socket) => {
    if (!socket.closed) {
      closes.push({ by: "sever", code: 1012, reason: "transport blip", socket: socket.id });
    }
    socket.closed = true;
    await socket.route.close({ code: 1012, reason: "transport blip" });
  };
  await page.routeWebSocket(/\/ws\/doc\//u, async (route) => {
    const id = nextSocket++;
    const socket: Socket = {
      answers: new Map(),
      closeForwarded: false,
      closed: false,
      forwarded: [],
      id,
      pending: [],
      route,
      unanswered: [],
    };
    const closedBy = (
      by: "page" | "server",
      code: number | undefined,
      reason: string | undefined
    ): boolean => {
      socket.closed = true;
      socket.pending.length = 0;
      if (socket.closeForwarded) return false;
      socket.closeForwarded = true;
      closes.push({ by, code, reason, socket: id });
      return true;
    };
    route.onClose((code, reason) => {
      if (closedBy("page", code, reason)) void (socket.server ?? route).close({ code, reason });
    });
    route.onMessage((message) => {
      const frame = documentFrame(message, "page", nextFrame++, id);
      clientFrames.push(frame);
      if (frame.sync === "step2" || frame.sync === "update") socket.unanswered.push(frame);
      if (selectClientFrame?.(frame) === true) heldClientFrames.push({ frame, socket });
      else send(socket, frame);
    });
    const connect = () => {
      if (socket.closed) return;
      const server = route.connectToServer();
      socket.server = server;
      live.push(socket);
      server.onClose((code, reason) => {
        closedBy("server", code, reason);
        void route.close({
          ...(code === undefined ? {} : { code }),
          ...(reason === undefined ? {} : { reason }),
        });
      });
      server.onMessage((message) => {
        if (socket.closed) return;
        const frame = documentFrame(message, "server", nextFrame++, id);
        serverFrames.push(frame);
        if (frame.type !== MessageType.SyncStatus) {
          deliver(socket, frame);
          if (severAfterFrame?.(frame) === true) {
            severAfterFrame = undefined;
            live.splice(live.indexOf(socket), 1);
            void severSocket(socket);
          }
          return;
        }
        const answered = socket.forwarded.shift();
        if (answered === undefined) {
          deliver(socket, frame);
          return;
        }
        socket.answers.set(answered, frame);
        for (let first = socket.unanswered[0]; first !== undefined; first = socket.unanswered[0]) {
          const answer = socket.answers.get(first);
          if (answer === undefined) break;
          socket.answers.delete(first);
          socket.unanswered.shift();
          deliver(socket, answer);
        }
      });
      for (const frame of socket.pending.splice(0)) send(socket, frame);
    };
    if (releasing) connect();
    else connects.push(connect);
    await openings;
  });
  return {
    clientFrames: () => clientFrames,
    serverFrames: () => serverFrames,
    closes: () => closes,
    holdClientFrames: (select) => {
      selectClientFrame = select;
    },
    heldClientFrames: () => heldClientFrames.map(({ frame }) => frame),
    releaseClientFrames: async (next) => {
      selectClientFrame = next;
      const sent: DocumentFrame[] = [];
      const dropped: DocumentFrame[] = [];
      for (const { frame, socket } of heldClientFrames.splice(0)) {
        (send(socket, frame) ? sent : dropped).push(frame);
      }
      return { dropped, sent };
    },
    sendHeldClientFrames: async (select) => {
      const sent: DocumentFrame[] = [];
      const dropped: DocumentFrame[] = [];
      const kept: typeof heldClientFrames = [];
      for (const held of heldClientFrames.splice(0)) {
        const { frame, socket } = held;
        if (select(frame)) (send(socket, frame) ? sent : dropped).push(frame);
        else kept.push(held);
      }
      heldClientFrames.push(...kept);
      return { dropped, sent };
    },
    clientSendCounts: (range, after = -1) => {
      let update = 0;
      let step2 = 0;
      for (const frame of clientFrames) {
        if (frame.index <= after) continue;
        if (frame.unreadable !== undefined) {
          throw new Error(`frame ${frame.index} cannot be read: ${frame.unreadable}`);
        }
        if (!carriesClocks(frame, range)) continue;
        if (frame.sync === "update") update++;
        if (frame.sync === "step2") step2++;
      }
      return { step2, update };
    },
    hold: () => {
      releasing = false;
    },
    holdOpenings: () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      openings = promise;
      releaseOpenings = resolve;
    },
    releaseOpenings: () => releaseOpenings(),
    holdServerFrames: (select = ({ type }) => type === MessageType.SyncStatus) => {
      holdsServerFrame = select;
    },
    release: async () => {
      releasing = true;
      const held = connects.splice(0);
      for (const connectHeld of held) {
        connectHeld();
      }
      return held.length;
    },
    releaseServerFrames: async () => {
      holdsServerFrame = undefined;
      for (const { frame, route } of heldServerFrames.splice(0)) {
        route.send(frame.message);
      }
    },
    sever: async () => {
      for (const socket of live.splice(0)) await severSocket(socket);
    },
    severAfter: (select) => {
      severAfterFrame = select;
    },
  };
}

export async function holdFirstRequest(
  page: Page,
  url: RegExp | ((url: URL) => boolean),
  options: { method?: string } = {}
): Promise<{ held: Promise<Route> }> {
  const first = Promise.withResolvers<Route>();
  let holding = false;
  await page.route(url, async (route) => {
    if (!holding && (options.method === undefined || route.request().method() === options.method)) {
      holding = true;
      first.resolve(route);
      return;
    }
    await route.continue();
  });
  // A loaded page can send its next request around a route that was just set. One that is not
  // loaded yet takes its routes with its first document.
  if (page.url() !== "about:blank") await untilRoutesSeeRequests(page);
  return { held: first.promise };
}

export interface Clipboard {
  html: string;
  text: string;
}

export async function copy(page: Page): Promise<Clipboard> {
  return documentEditor(page).evaluate((root) => {
    const data = new DataTransfer();
    root.dispatchEvent(
      new ClipboardEvent("copy", { bubbles: true, cancelable: true, clipboardData: data })
    );
    return { html: data.getData("text/html"), text: data.getData("text/plain") };
  });
}

export async function paste(page: Page, clipboard: Clipboard): Promise<void> {
  await documentEditor(page).evaluate((root, { html, text }) => {
    const data = new DataTransfer();
    data.setData("text/html", html);
    data.setData("text/plain", text);
    root.dispatchEvent(
      new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData: data })
    );
  }, clipboard);
}

export async function openIssue(browser: Browser, title: string, spec: string) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title });
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  await page.goto(`/issues/${issue.key}`);
  return { alice, issue, page };
}

export async function blockId(artifactId: string, text: string): Promise<string> {
  const { markdown } = await getArtifactText(artifactId);
  const blocks = await getArtifactBlocks(artifactId);
  const block = blocks.find((candidate) => markdown.slice(candidate.from, candidate.to) === text);
  if (block === undefined) {
    throw new Error(`no block of ${artifactId} reads ${JSON.stringify(text)}: ${markdown}`);
  }
  expect(block.id).toMatch(/^[A-Za-z0-9-]+$/);
  return block.id;
}

export async function indexedBlockAsk(issueKey: string, block: string): Promise<Ask> {
  let blockAsk: Ask | undefined;
  await expect
    .poll(
      async () => {
        blockAsk = ((await getIssue(issueKey)).open_asks ?? []).find(
          (candidate) => candidate.block_id === block
        );
        return blockAsk !== undefined;
      },
      { intervals: [50, 50, 100, 200, 500] }
    )
    .toBe(true);
  if (blockAsk === undefined) {
    throw new Error(`the ${block} decision was not indexed`);
  }
  return blockAsk;
}

export async function openWithCaret(
  browser: Browser,
  title: string,
  spec: string,
  quote: string,
  caret: "start" | "end"
) {
  const { alice, issue, page } = await openIssue(browser, title, spec);
  await selectEditorText(page, quote);
  await page.keyboard.press(caret === "start" ? "ArrowLeft" : "ArrowRight");
  await expect(actionBar(page)).toBeHidden();
  return { alice, issue, page };
}
