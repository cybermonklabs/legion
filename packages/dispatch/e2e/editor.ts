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
import type { Ask } from "../web/src/api/types";
import type { EditorHandle } from "../web/src/features/doc/editor";

import { createIssue, createProject, getArtifactBlocks, getArtifactText, getIssue } from "./api";
import {
  type ClientClockRange,
  carriesClocks,
  type DocumentFrame,
  documentFrame,
  updateClocks,
} from "./document-frames";
import { clickWithRendererDiagnosis, settledState } from "./settled";
import { asUser } from "./users";

export function documentEditor(page: Page): Locator {
  return page.getByRole("textbox", { name: "Document editor" });
}

/** The whole model a browser check reads on demand: serialized document text, with the model's
 *  selection beside it so a missing link can be told from a held or empty selection. */
export interface EditorModel {
  readonly markdown: string;
  readonly selection: { readonly from: number; readonly to: number; readonly empty: boolean };
}

/** Reads the whole editor model through its own Markdown serializer, and its selection from the
 *  editor's state, without moving the caret or copying a selection, which the outline's editor
 *  can hold to one block. It reads the handle the editor enters in `__dispatchEditorHandles` once
 *  it has finished binding, so it waits for that handle before sampling. The map is opt-in: a
 *  spec installs it with `installEditorHandles` before the page navigates, and a page without it
 *  fails here at once, since no handle can arrive there. */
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

/** Installs on `page` the map each editor enters its handle in once bound, which `editorDocument`
 *  reads: an init script, so the map stands before the page's own scripts on every document the
 *  page loads. Call it before the page's first navigation. */
export async function installEditorHandles(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.__dispatchEditorHandles = new WeakMap();
  });
}

/** Reads document text without non-editable chrome, such as a collaborator's cursor label. */
export function documentTexts(nodes: Locator): Promise<string[]> {
  return nodes.evaluateAll((elements) =>
    elements.map((element) => {
      const copy = element.cloneNode(true) as Element;
      for (const chrome of copy.querySelectorAll('[contenteditable="false"]')) chrome.remove();
      return copy.textContent ?? "";
    })
  );
}

/** The block's text a caret can enter, in runs, each with the person its authorship mark names
 *  (`data-by`), or null where no authorship mark covers it. The editor draws an authorship mark as
 *  `<span data-proof="authored" data-by="…">`, and the server's canonical Markdown holds none
 *  (e2e/authored-input-rules.e2e.ts), so a row reads authorship from the editor. */
export function authorship(block: Locator): Promise<[string, string | null][]> {
  return block.evaluate((root) => {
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

/** The document's connection dot once it is connected. Its accessible name is its `title`
 * (ConnectionDot.tsx), which reads "connected" only in that state, so this matches nothing while
 * the document connects and none of the shell skeleton's loading statuses. */
export function connectedDot(scope: Page | Locator): Locator {
  return scope.getByRole("status", { name: "connected" });
}

/** Opens an issue's spec and waits until its editor shows `text` and its document is connected,
 *  so a selection or a margin card the row reaches for next is live. */
export async function openSpec(page: Page, issueKey: string, text: string): Promise<void> {
  await page.goto(`/issues/${issueKey}/spec`);
  await expect(documentEditor(page)).toContainText(text);
  await expect(connectedDot(page)).toHaveText("connected");
}

/** Opens an issue's spec in page and waits for the update its editor makes on its own as it opens
 * the document: an id for each heading an agent wrote, which changes the document's full-state
 * token and none of its text. The spec needs a heading. Returns the token after that update. */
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

/** Opens the page's Version list - the issue Spec tab's, or a document page's header's - and
 *  answers the list, which its text box narrows: its options are the document's versions and
 *  its current text. */
export async function openVersions(page: Page): Promise<Locator> {
  await clickWithRendererDiagnosis(
    "the document's Version control",
    page.getByRole("button", { name: /^Version(?: |$)/ })
  );
  return page.getByRole("listbox", { name: "Version options" });
}

/** Picks `version` of the document from the page's Version list, or its current text for null,
 *  as a reader does: opens the list and presses that version's option, named by its number with
 *  a named version's summary after it. */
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

/** Presses one of the selection bar's actions, once the bar is where a press can reach it. The
 * bar is `position: fixed` and `dispatch-action-bar.ts` places it beside the selection, so a
 * selection outside the viewport puts the bar outside it too - and Playwright's "scroll into
 * view" moves nothing for a fixed element, so such a click only retries until the row's budget
 * ends and reports a button that would not take a press. The wait fails by naming the bar
 * instead, which is the thing that did not arrive. */
export async function barAction(page: Page, label: "Comment" | "Suggest" | "Ask"): Promise<void> {
  await expect(actionBar(page)).toBeInViewport();
  await actionBar(page).getByRole("button", { exact: true, name: label }).click();
}

/** Opens the Inbox or the Agents page by the sidebar's own link, and waits for the heading the
 *  application gives that page, so a navigation that did not happen fails by naming the page
 *  that never opened rather than by whatever the row reaches for next.
 *
 *  The link, not the `g i` and `g a` chords: the keymap drops a half-typed chord one second
 *  after its first key (`CHORD_TIMEOUT_MS`, `web/src/features/shell/keymap.ts`), and the two
 *  keys of a chord are two round trips to the engine — on the Agents page, measured in WebKit on
 *  an idle machine, 281-382 ms of that second passes between the `g` and the `i`. A loaded
 *  machine lands the second key after the chord is gone, where `i` on its own opens the inbox
 *  peek and the reader never leaves the page. A link carries no such deadline. */
export async function openFromSidebar(page: Page, name: "Agents" | "Inbox"): Promise<void> {
  await page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: new RegExp(`^${name}`) })
    .click();
  await expect(page.getByRole("heading", { exact: true, level: 1, name })).toBeVisible();
}

/** The comment composer: on a document page, the margin's, which a selection-bar action opens. */
export function composer(page: Page): Locator {
  return page.getByRole("form", { name: "Comment composer" });
}

export function markSpan(page: Page, markId: string): Locator {
  return documentEditor(page).locator(`[data-id="${markId}"]`);
}

/** The text of each mark among `spans`, keyed by mark id: a mark another mark nests inside renders
 *  as more than one span, and an outer span's text includes the spans inside it, so a mark's text
 *  is its own spans' text joined in document order. */
export function markTexts(spans: Locator): Promise<Record<string, string>> {
  return spans.evaluateAll((elements) => {
    const texts: Record<string, string> = {};
    for (const element of elements) {
      const id = element.getAttribute("data-id") ?? "";
      texts[id] = (texts[id] ?? "") + (element.textContent ?? "");
    }
    return texts;
  });
}

/** Waits until `page`'s editor shows the mark `markId` over exactly `quote`, whether it renders as
 *  one span or, with another mark nested inside it, as several. */
export async function expectMark(page: Page, markId: string, quote: string): Promise<void> {
  const spans = markSpan(page, markId);
  await expect(spans.first()).toBeVisible();
  await expect.poll(async () => (await markTexts(spans))[markId] ?? "").toBe(quote);
}

export function cursorLabel(page: Page, name: string): Locator {
  return page.locator(".proof-collab-cursor__label", { hasText: name });
}

/** Selects the first occurrence of `quote` inside the focused ProseMirror node the way a drag
 * does: a DOM Range plus the selectionchange ProseMirror's DOMObserver listens to. A quote no one
 * text node holds - text another mark's span splits - is found across the text nodes in order. */
export async function selectEditorText(page: Page, quote: string): Promise<void> {
  await setEditorRange(documentEditor(page), { extent: "whole", quote });
  await actionBar(page).waitFor({ state: "visible" });
}

/** Selects `quote` as `selectEditorText` does, without waiting for the selection bar: for a row
 *  whose assertion is the bar itself. It reads all of the editor's text, a read-only one's (a
 *  closed issue's document, where no caret can enter) included. `selectTextIn` is the same for a
 *  quote inside one element of an editable document. */
export function selectEditorQuote(page: Page, quote: string): Promise<void> {
  return setEditorRange(documentEditor(page), { anyText: true, extent: "whole", quote });
}

/** Puts the caret directly before or after the first occurrence of `quote` among the text a caret
 * can enter, the way a click there does: a quote that also stands in `contenteditable="false"`
 * chrome, such as a block's banner, or that a collaborator's cursor label splits, is found where
 * the caret can go. `scope`, an element inside the editor, limits the search to the text in it. */
export function placeCaret(
  page: Page,
  edge: "before" | "after",
  quote: string,
  scope?: Locator
): Promise<void> {
  return setEditorRange(documentEditor(page), { extent: edge, quote }, scope);
}

/** Selects the first occurrence of `quote` among the text a caret can enter inside `scope`, an
 * element inside the editor, as `selectEditorText` does but without waiting for the selection bar.
 * Its text nodes read as one text, so a quote may run from one paragraph into the next. */
export function selectTextIn(page: Page, scope: Locator, quote: string): Promise<void> {
  return setEditorRange(documentEditor(page), { extent: "whole", quote }, scope);
}

/** Puts the caret at the end of the last text a caret can enter in `editor`, a ProseMirror editor
 *  other than a document's own, such as a priority's description, so that ProseMirror holds the
 *  caret there before the next key (`setEditorRange`). A click and ControlOrMeta+End do not: the
 *  key's caret move reaches ProseMirror after the focus handler has put the click's caret back. */
export function placeCaretAtEnd(editor: Locator): Promise<void> {
  return setEditorRange(editor, { extent: "end" });
}

/** Places the caret beside a quote in any Proof textbox, including a priority description. */
export function placeCaretIn(
  editor: Locator,
  edge: "before" | "after",
  quote: string
): Promise<void> {
  return setEditorRange(editor, { extent: edge, quote });
}

/** Over, before or after the first occurrence of `quote`, or the end of the last text a caret can
 * enter: a collaborator's cursor label and an atom's text sit in `contenteditable="false"`. */
type EditorRange =
  | { anyText?: boolean; extent: "whole" | "before" | "after"; quote: string }
  | { extent: "end" };

/** Sets the page's selection in `editor` and dispatches the selectionchange ProseMirror's
 * DOMObserver reads, so the editor takes the selection before this returns. Every target is found
 * only in the text a caret can enter (any text, for `anyText`), inside `scope` when one is given,
 * else the whole editor. Without that read,
 * ProseMirror's focus handler (prosemirror-view `handlers.focus`) writes the editor's own selection
 * back to the page 20 ms after focus and undoes a caret placed in between. */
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
      // Reads the text nodes as one text, so a quote another mark's span splits is found as
      // readily as one a single node holds, and maps the quote's two ends back to their nodes.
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

export async function deleteEditorText(page: Page, quote: string): Promise<void> {
  await selectEditorText(page, quote);
  await page.keyboard.press("Backspace");
}

/** Presses Enter at the end of the document's last text, then types `text`: after a heading or a
 * paragraph, that is a paragraph of its own. */
export async function typeAtEnd(page: Page, text: string): Promise<void> {
  await setEditorRange(documentEditor(page), { extent: "end" });
  await page.keyboard.press("Enter");
  await page.keyboard.type(text);
}

export function marginCard(page: Page, id: string): Locator {
  return page.locator(`[data-margin-item="${id}"]`);
}

/** The card of a margin thread the reader opened: in the Thread dialog on the phone layout, in
 *  the margin beside the document everywhere else. */
export function openedThreadCard(page: Page, project: string, rootId: string): Locator {
  return project === "iphone"
    ? page.getByRole("dialog", { name: "Thread" }).getByTestId(`margin-comment-${rootId}`)
    : marginCard(page, rootId);
}

// On the phone layout the margin is a bottom sheet over the document. Acting on a selection
// opens it; close it again before selecting another range, as a person would. The sheet says
// whether it is open, and is read once the page has drawn it rather than at the instant it
// attaches.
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

/** The thread card rendered inside a Conversation turn (the margin renders the same thread as
 *  its own card, so a bare `[data-margin-item]` lookup would match both). */
export function threadCard(page: Page, rootId: string): Locator {
  return page.locator(`[data-turn="comment:${rootId}"]`).locator(`[data-margin-item="${rootId}"]`);
}

/** Where a Conversation turn's thread shows once the reader expands it: in place, in the turn,
 *  above the phone breakpoint; in the full-screen Thread dialog on the phone layout. */
export function conversationThreadScope(page: Page, project: string, turn: Locator): Locator {
  return project === "iphone" ? page.getByRole("dialog", { name: "Thread" }) : turn;
}

/** One paragraph of a reading, from the one definition (`@legion/proof-editor/reading`): the
 *  type a spec passes `expectParagraphReadings`, and the type the fixture table stores. */
export type { ParagraphReading };

/** Asserts the paragraphs `view` draws read as `reading`, the whole table at once, so a failure
 *  reports every row's reading. */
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

/** The Conversation's All / Open / Closed control, the one filter over its cards. It starts on
 *  All every visit and is not persisted. */
export function conversationFilter(page: Page, label: "All" | "Closed" | "Open"): Locator {
  return page
    .getByRole("group", { name: "Conversations" })
    .getByRole("button", { exact: true, name: label });
}

/** The margin's open asks waiting on the reader. Every margin ask card, open or decided, is in one
 *  keyed list - an answered ask moves to the decided ones in place - so the group is each card's
 *  own `data-margin-section`, and a card is found inside it by its `ask-<id>` test id. */
export function needsYouCards(page: Page): Locator {
  return page.locator('[data-margin-section="needs-you"]');
}

/** Document sockets the page has opened since the call, open or closed: every document's, or with
 *  `documentId` that document's alone, for a page that holds another document beside it. */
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

/** Every fact this poll waits on lands in milliseconds: Playwright's default 100/250/500/1000
 *  ladder would first see it a quarter-second late. */
const PROBE = { intervals: [50, 50, 100, 200, 500] };

/** Spends the document socket's reconnect draw - a uniform [0, RECONNECT_SPREAD_MS) set at the
 *  previous open (`packages/proof-editor/src/transport.ts`, `createDocumentConnection`) - on the
 *  page's own clock, until the page holds `count` document sockets, as `countDocumentSockets`
 *  counts them. What armed the draw may not have reached the page when the first jump lands, so
 *  the jump repeats. */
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

/** Document sockets the tab still holds open: one per live document, never one per visit. */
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

/** Has `page` keep each editor it builds where this suite reads it: an init script installs the
 *  map before each load, and the page's code (`createEditor`) hands each editor it builds to it,
 *  keyed by the editor's root element. A row reads the page's live editor through
 *  `documentEditor(page)`. A page without the map hands its editors to nothing. Install it before
 *  the page's first navigation. */
export async function exposeEditorHandles(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.__dispatchEditorHandles = new WeakMap();
  });
}

/** The editor mounted now on a page `exposeEditorHandles` set up, once there is one: the handle of
 *  the page's own editor, whose commands (`retypeBlock`, `blockMenuItems` and the rest) a row runs
 *  with `evaluate`. After a refusal the page mounts another editor, which a row takes by calling
 *  this again: `documentEditor(page)` resolves the editor mounted now. */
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

/** A row of the browser's store of unsent document edits (`dispatch-pending-edits`,
 *  `packages/proof-editor/src/pending-edits.ts`), as a row reads it: its key, the Yjs update it
 *  holds, when it was recorded, and `kind` for a recovery row. */
export interface PendingEditRow {
  readonly key: readonly [artifactId: string, clientId: number, seq: number];
  readonly update: Uint8Array;
  readonly at: number;
  readonly kind?: string;
}

/** Writes `rows` into the page's store of unsent document edits as the next rows of Yjs client
 *  `clientId` of document `artifactId`, in order and in the shape `pending-edits.ts` stores them,
 *  in one transaction, and answers their keys. It is the browser suite's test-only path to an
 *  earlier page's unsent edits: `clientId` names that page's document, never the page's own, and a
 *  writable admission of the document then restores each row and sends it in an Update frame of
 *  its own (`pending-sync.ts`, `admit`). `page` must be on the dashboard's origin, and its document
 *  not admitted yet: a page that has admitted restores nothing more until it opens the document
 *  again. */
export async function seedPendingEdits(
  page: Page,
  artifactId: string,
  clientId: number,
  rows: readonly Uint8Array[]
): Promise<PendingEditRow["key"][]> {
  const seqs = await page.evaluate(
    async ({ artifactId, clientId, rows }) => {
      const decoded = rows.map((row) => Uint8Array.from(atob(row), (char) => char.charCodeAt(0)));
      const open = indexedDB.open("dispatch-pending-edits", 1);
      // The store `pending-edits.ts` creates, for a browser that has not opened it yet.
      open.onupgradeneeded = () => {
        open.result.createObjectStore("edits", { keyPath: ["artifactId", "clientId", "seq"] });
      };
      const opened = Promise.withResolvers<IDBDatabase>();
      open.onsuccess = () => opened.resolve(open.result);
      open.onerror = () => opened.reject(open.error);
      const database = await opened.promise;
      try {
        const transaction = database.transaction("edits", "readwrite");
        const store = transaction.objectStore("edits");
        const committed = Promise.withResolvers<void>();
        transaction.oncomplete = () => committed.resolve();
        transaction.onerror = () => committed.reject(transaction.error);
        transaction.onabort = () =>
          committed.reject(transaction.error ?? new Error("the seed aborted"));
        const read = Promise.withResolvers<IDBCursor | null>();
        const request = store.openKeyCursor(
          IDBKeyRange.bound([artifactId, clientId, 0], [artifactId, clientId, Number.MAX_VALUE]),
          "prev"
        );
        request.onsuccess = () => read.resolve(request.result);
        request.onerror = () => read.reject(request.error);
        const last = await read.promise;
        const after = last === null ? 0 : (last.primaryKey as [string, number, number])[2];
        const seqs = decoded.map((update, index) => {
          const seq = after + index + 1;
          store.add({ artifactId, at: Date.now(), clientId, seq, update });
          return seq;
        });
        await committed.promise;
        return seqs;
      } finally {
        database.close();
      }
    },
    { artifactId, clientId, rows: rows.map((row) => Buffer.from(row).toString("base64")) }
  );
  return seqs.map((seq) => [artifactId, clientId, seq] as const);
}

/** Every row of the page's store of unsent document edits that document `artifactId` holds, from
 *  every client, in IndexedDB key order. */
export async function pendingEditRows(page: Page, artifactId: string): Promise<PendingEditRow[]> {
  const rows = await page.evaluate(async (artifactId) => {
    const open = indexedDB.open("dispatch-pending-edits", 1);
    open.onupgradeneeded = () => {
      open.result.createObjectStore("edits", { keyPath: ["artifactId", "clientId", "seq"] });
    };
    const opened = Promise.withResolvers<IDBDatabase>();
    open.onsuccess = () => opened.resolve(open.result);
    open.onerror = () => opened.reject(open.error);
    const database = await opened.promise;
    try {
      const read =
        Promise.withResolvers<
          {
            artifactId: string;
            at: number;
            clientId: number;
            kind?: string;
            seq: number;
            update: Uint8Array;
          }[]
        >();
      const request = database
        .transaction("edits", "readonly")
        .objectStore("edits")
        .getAll(IDBKeyRange.bound([artifactId], [artifactId, []]));
      request.onsuccess = () => read.resolve(request.result);
      request.onerror = () => read.reject(request.error);
      const stored = await read.promise;
      return stored.map(({ at, clientId, kind, seq, update }) => {
        let binary = "";
        for (const byte of update) binary += String.fromCharCode(byte);
        return { at, clientId, kind, seq, update: btoa(binary) };
      });
    } finally {
      database.close();
    }
  }, artifactId);
  return rows.map(({ at, clientId, kind, seq, update }) => ({
    at,
    key: [artifactId, clientId, seq] as const,
    update: Uint8Array.from(Buffer.from(update, "base64")),
    ...(kind === undefined ? {} : { kind }),
  }));
}

/** What the page's mounted editor holds in its Yjs document, its memory of the document: each
 *  client's next clock, the structs and deletions it parks (each a Yjs v2 update, or null), and its
 *  own client id. It reads the editor's sync plugin state (`y-sync$`), whose `doc` is the
 *  connection's document. */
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
    // EditorState keeps each plugin's state under its key, which its type does not name: the
    // sync plugin's is `y-sync$`, whose `doc` is the connection's document.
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

/** Whether `memory` holds any struct of `range`, integrated or parked. */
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

/** Whether the Yjs update `update` holds any struct of `range`. */
export function updateHolds(update: Uint8Array, range: ClientClockRange): boolean {
  return carriesClocks(updateClocks(update), range);
}

/** The greatest frame index `transport` has seen so far, or -1 before any: a row counts sends
 *  after it. Each side's frames are kept in the order their indexes were given, so the last of
 *  each is its greatest. */
export function lastFrameIndex(transport: DocumentTransport): number {
  return Math.max(
    -1,
    transport.clientFrames().at(-1)?.index ?? -1,
    transport.serverFrames().at(-1)?.index ?? -1
  );
}

/** One close of a routed document socket: who closed it (the server, the page, or the
 *  transport's `sever()`) with the code and reason it closed with. */
export interface DocumentSocketClose {
  readonly socket: number;
  readonly by: "server" | "page" | "sever";
  readonly code?: number;
  readonly reason?: string;
}

/** What `documentTransport` answers. */
export interface DocumentTransport {
  hold(): void;
  holdServerFrames(): void;
  release(): Promise<void>;
  releaseServerFrames(): Promise<void>;
  sever(): Promise<void>;
  /** Every close of a routed socket, in the order they happened, each recorded on the side that
   *  closed first: a server's close carries the code and reason the page is handed. */
  closes(): readonly DocumentSocketClose[];
  /** Every frame the page wrote on a routed socket, in order, across reconnects and reloads: a
   *  frame a hold keeps from the server included, since the page sent it. */
  clientFrames(): readonly DocumentFrame[];
  /** Every frame the server sent on a routed socket, in the order it sent them: an
   *  acknowledgement still kept from the page included. */
  serverFrames(): readonly DocumentFrame[];
  /** Holds from now each frame the page writes that `select` takes, on whichever socket, and
   *  forwards every other one as it comes. The page's pending sync matches the server's
   *  acknowledgements to its SyncStep2 and Update frames in the order it wrote them, so the
   *  server's acknowledgement of a frame that overtook a held one is kept from the page until
   *  the acknowledgement of every frame the page wrote before it on that socket has reached it:
   *  each acknowledgement reaches the page in the place of the frame it answers, and none is
   *  made up. A row that waits for a later frame while an earlier one is held reads the server's
   *  side (`serverFrames()`), since the page's waits for that acknowledgement. */
  holdClientFrames(select: (frame: DocumentFrame) => boolean): void;
  /** The frames held now, in the order the page wrote them. */
  heldClientFrames(): readonly DocumentFrame[];
  /** Stops holding and sends each held frame once, in the order the page wrote them, on the
   *  socket it came on. A frame whose socket has closed since is dropped, never sent on the
   *  socket that replaced it: the page sends what it holds again on its own after a reconnect.
   *  With `next`, holds from then on what `next` takes, as `holdClientFrames(next)` would, with
   *  no frame between the release and that hold. */
  releaseClientFrames(next?: (frame: DocumentFrame) => boolean): Promise<{
    readonly sent: readonly DocumentFrame[];
    readonly dropped: readonly DocumentFrame[];
  }>;
  /** Sends each held frame `select` takes once, in the order the page wrote them, on the socket
   *  it came on, and goes on holding every other one in that order; the hold itself stays as it
   *  is. A frame whose socket has closed since is dropped, as `releaseClientFrames` drops it. A
   *  frame it sends overtakes the held frames the page wrote before it on that socket, and its
   *  acknowledgement reaches the page only after theirs, as `holdClientFrames` says. */
  sendHeldClientFrames(select: (frame: DocumentFrame) => boolean): Promise<{
    readonly sent: readonly DocumentFrame[];
    readonly dropped: readonly DocumentFrame[];
  }>;
  /** How many SyncStep2 and Update frames the page wrote after the frame numbered `after` (all
   *  of them without it) carry a struct of `range`: each send of an edit, by the clocks its
   *  structs have. It throws for a frame among them it cannot read, which it cannot count. */
  clientSendCounts(
    range: ClientClockRange,
    after?: number
  ): { readonly update: number; readonly step2: number };
}

/**
 * Proxies the document transport so a test owns its connections. `sever()` closes the ones it
 * made, the way a network blip or a server restart does, and the client reconnects. With
 * `holding`, or after `hold()`, new connections are held rather than connected, so the editor
 * does not sync: the open document reports no layout and every anchored card is still stacked at
 * the top of the margin, which is the state the link's hold exists for, and a reconnect after
 * `sever()` waits. `release()` connects what is held and anything that arrives afterwards.
 * `holdServerFrames()` holds only tag-8 server acknowledgements on connected routes, while still
 * applying each client update to the server. `holdClientFrames()` holds the frames the page
 * writes that it selects and forwards the others, and the transport keeps every frame it saw in
 * either direction (`clientFrames()`, `serverFrames()`). Install it before the page's first
 * navigation: only sockets opened afterwards are routed, and Playwright has no fallthrough for
 * WebSocket routes.
 */
export async function documentTransport(
  page: Page,
  { holding = false }: { holding?: boolean } = {}
): Promise<DocumentTransport> {
  /** One routed socket. `closed` once either side closed it or `sever()` did, after which
   *  nothing more is sent on it. `pending` is what the page wrote before the socket connected;
   *  `unanswered` is each SyncStep2 and Update the page wrote on it, in that order, whose
   *  acknowledgement has not reached the page; `forwarded` is those of them the server has, in
   *  the order it got them, which is the order it answers them in; `answers` is each
   *  acknowledgement the server sent that waits for an earlier frame's to reach the page. */
  interface Socket {
    readonly id: number;
    readonly route: WebSocketRoute;
    server?: WebSocketRoute;
    closed: boolean;
    closeForwarded: boolean;
    readonly pending: DocumentFrame[];
    readonly unanswered: DocumentFrame[];
    readonly forwarded: DocumentFrame[];
    readonly answers: Map<DocumentFrame, string | Buffer>;
  }
  const connects: (() => void)[] = [];
  const heldServerFrames: { message: string | Buffer; route: WebSocketRoute }[] = [];
  const heldClientFrames: { frame: DocumentFrame; socket: Socket }[] = [];
  const clientFrames: DocumentFrame[] = [];
  const serverFrames: DocumentFrame[] = [];
  const live: Socket[] = [];
  const closes: DocumentSocketClose[] = [];
  let selectClientFrame: ((frame: DocumentFrame) => boolean) | undefined;
  let holdingServerFrames = false;
  let releasing = !holding;
  let nextSocket = 0;
  let nextFrame = 0;
  /** Sends a page frame to the server, or keeps it until `socket` connects; false for a closed
   *  socket. */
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
  /** Hands the page a frame the server sent, or keeps a held acknowledgement for later. */
  const deliver = (socket: Socket, message: string | Buffer, acknowledgement: boolean) => {
    if (acknowledgement && holdingServerFrames) {
      heldServerFrames.push({ message, route: socket.route });
      return;
    }
    socket.route.send(message);
  };
  await page.routeWebSocket(/\/ws\/doc\//u, (route) => {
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
    /** Marks the socket closed `by` one side with `code` and `reason`, and records the close
     *  unless the other side's came first: true when it is the close, which its caller then
     *  forwards to the other side. */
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
    // A close handler replaces Playwright's own forwarding of a close, so each side's handler
    // forwards the close to the other as Playwright would, with its code and reason, and records
    // it: whichever side closed first is the close, and the other side's handler then finds it
    // forwarded. A socket never connected is closed on the page's side alone.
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
        if (!closedBy("server", code, reason)) return;
        void route.close({
          ...(code === undefined ? {} : { code }),
          ...(reason === undefined ? {} : { reason }),
        });
      });
      server.onMessage((message) => {
        const frame = documentFrame(message, "server", nextFrame++, id);
        serverFrames.push(frame);
        if (frame.type !== MessageType.SyncStatus) {
          deliver(socket, message, false);
          return;
        }
        const answered = socket.forwarded.shift();
        if (answered === undefined) {
          deliver(socket, message, true);
          return;
        }
        socket.answers.set(answered, message);
        for (let first = socket.unanswered[0]; first !== undefined; first = socket.unanswered[0]) {
          const answer = socket.answers.get(first);
          if (answer === undefined) break;
          socket.answers.delete(first);
          socket.unanswered.shift();
          deliver(socket, answer, true);
        }
      });
      // The page's sync messages are buffered rather than dropped while its connection is held:
      // the provider sends its first one the moment the socket opens, and a connection that
      // misses it never syncs at all.
      for (const frame of socket.pending.splice(0)) send(socket, frame);
    };
    if (releasing) connect();
    else connects.push(connect);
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
        // `select` is the caller's predicate over a frame this transport already holds: it reads
        // no page, so its one answer is the whole answer.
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
    holdServerFrames: () => {
      holdingServerFrames = true;
    },
    release: async () => {
      releasing = true;
      for (const connectHeld of connects.splice(0)) {
        connectHeld();
      }
    },
    releaseServerFrames: async () => {
      holdingServerFrames = false;
      for (const { message, route } of heldServerFrames.splice(0)) {
        route.send(message);
      }
    },
    sever: async () => {
      for (const socket of live.splice(0)) {
        if (!socket.closed) {
          closes.push({ by: "sever", code: 1012, reason: "transport blip", socket: socket.id });
        }
        socket.closed = true;
        await socket.route.close({ code: 1012, reason: "transport blip" });
      }
    },
  };
}

/**
 * Holds the first request `page` makes for a URL matching `url` and lets every later one through,
 * so a test decides when that one download ends: `held` resolves with its route once the page has
 * made it, for the test to abort or continue. `method` narrows the request held to that method's
 * first, for a URL the page also reaches with another: every request of another method goes
 * through, before and after it. Install it before the navigation that makes the request. The
 * route stays installed for the page's life on purpose. A `{ times: 1 }` route does not stay:
 * Playwright removes an expiring route from the page before its handler runs, and a page left
 * with no route stops intercepting while that request is still held (playwright-core 1.63,
 * `Page._onRoute`). In Chromium the reload a failed chunk starts then got no response in 12 of 40
 * runs.
 */
export async function holdFirstRequest(
  page: Page,
  url: RegExp,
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
  return { held: first.promise };
}

export interface Clipboard {
  html: string;
  text: string;
}

/** Copies the selection through the editor's own copy handler: ProseMirror serializes it into the
 * copy event's clipboardData, which is what a browser's clipboard receives. */
export async function copy(page: Page): Promise<Clipboard> {
  return documentEditor(page).evaluate((root) => {
    const data = new DataTransfer();
    root.dispatchEvent(
      new ClipboardEvent("copy", { bubbles: true, cancelable: true, clipboardData: data })
    );
    return { html: data.getData("text/html"), text: data.getData("text/plain") };
  });
}

/** Pastes clipboard contents at the caret, through the editor's own paste handler. */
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

/** Creates an issue whose spec is `spec` and opens it as alice. */
export async function openIssue(browser: Browser, title: string, spec: string) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title });
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  await page.goto(`/issues/${issue.key}`);
  return { alice, issue, page };
}

/** The id of the block of `artifactId` whose markdown is exactly `text`. A paragraph's id is a
 *  minted UUID, which `encodeBlockId` writes unchanged, so the id is also its `#b-` fragment. */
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

/** Waits until the issue's spec block has been indexed into an open ask and returns it. The
 *  index lands inside the first step of Playwright's own 100/250/500 ladder, which would then
 *  not look again until a quarter-second after it was there, so this reads it on a closer one. */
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

/** Opens `spec` as alice, with the caret collapsed at the start or the end of the text `quote`:
 * the selection bar is gone once the selection collapses, and a paste before that replaces the
 * selected text. */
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
