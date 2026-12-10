/**
 * The bodies of the rows of `e2e/list-delete-stays.e2e.ts`, on one Dispatch process, and of its
 * twin `e2e/list-delete-stays.multiprocess.e2e.ts`, whose pages are pinned to the two processes
 * (`TWO_PROCESSES`): a paragraph a page or an agent deletes in a list item beside an ordered list
 * stays deleted while the words other writers type survive, a page whose selected node another
 * page deletes takes the deletion and writes nothing back, and ordered lists draw as before.
 *
 * Writers cross the way `e2e/ask-concurrent-edit.e2e.ts` crosses them: each writer page's
 * document socket goes through `documentTransport` (`e2e/editor.ts`), which is held while the
 * writers make their steps and then released, so no step sees another before it is made. Each
 * row seeds its document as an agent, and reads every surface: each page's editor, the stored
 * Markdown of each process, a fresh reader's editor and each writer page reloaded. A row fails
 * on any uncaught error of its pages.
 *
 * The server stores every list item with the label `•` and the list type `bullet`, the items of
 * an ordered list too, and a page relabels each ordered item `1.`, `2.` and `ordered` with its
 * first edit (Milkdown's `syncListOrderPlugin`, which runs after a transaction that carries no
 * meta). So a page's first edit beside an ordered list holds labels that differ from the stored
 * ones: that is the state these rows delete in.
 */

import { writeFileSync } from "node:fs";

import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import { createDecoder, readVarString, readVarUint, readVarUint8Array } from "lib0/decoding";

import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import {
  baseUrl,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifactText,
  getIssue,
} from "./api";
import {
  connectedDot,
  type DocumentTransport,
  documentEditor,
  documentTexts,
  documentTransport,
  openSpec,
  placeCaret,
} from "./editor";
import { type DispatchProcess, processPinCookie } from "./harness-processes";
import { type Browser, type BrowserContext, expect, type Page, type TestInfo, test } from "./test";
import { keepDocumentView } from "./unread-caret";
import { asUser, signIn } from "./users";

/** The kinds of list item a row runs on: a plain item, a ticked task and an unticked one. */
export const ITEM_KINDS = ["plain", "checked", "unchecked"] as const;
export type ItemKind = (typeof ITEM_KINDS)[number];

const TASK_MARKERS: Record<ItemKind, string> = { checked: "[x] ", plain: "", unchecked: "[ ] " };

/** `Intro`, then one bullet item of the paragraphs ALPHA and BRAVO and a nested ordered list of
 *  one item, `CHARLIE **DELTA**`, the item a plain one or a task. */
function itemSeed(kind: ItemKind): string {
  return `Intro\n\n- ${TASK_MARKERS[kind]}ALPHA\n\n  BRAVO\n\n  1. CHARLIE **DELTA**\n`;
}

/** A document whose last block is a horizontal rule. */
const RULE_LAST = "Intro\n\n---\n";

/** A document whose rule stands between two paragraphs. */
const RULE_BETWEEN = "Intro\n\n---\n\nOutro\n";

/** The labels the server stores on every list item. */
const STORED_LABELS = { label: "•", listType: "bullet" };

/** The labels a page gives the first item of an ordered list that starts at 1. */
const PAGE_LABELS = { label: "1.", listType: "ordered" };

/** A writer's place in a row: pages A, B and C write, and a fresh reader reads. */
type Role = "A" | "B" | "C" | "reader";

const LOGINS: Record<Role, string> = { A: "alice", B: "bob", C: "alice", reader: "bob" };

/** Where a row's pages and its agent's writes go. */
export interface Placement {
  /** A context of its own for `role`'s page, signed in, its requests sent where the placement
   *  puts that page. A context of its own also holds no other page's pending edits. */
  readonly context: (browser: Browser, role: Role) => Promise<BrowserContext>;
  /** Each process whose stored Markdown a row reads; `undefined` is the one server. */
  readonly stores: readonly (DispatchProcess | undefined)[];
  /** The process an agent's write goes to; `undefined` is the one server. */
  readonly agent: DispatchProcess | undefined;
}

/** One Dispatch process serves every page and every call. */
export const ONE_PROCESS: Placement = {
  agent: undefined,
  context: (browser, role) => asUser(browser, LOGINS[role]),
  stores: [undefined],
};

/** Pages A and C on Dispatch A, page B, the fresh reader and the agent's writes on Dispatch B,
 *  so every crossing is between two processes on one Postgres. */
const PROCESSES: Record<Role, DispatchProcess> = { A: "a", B: "b", C: "a", reader: "b" };

/** Each page's context pinned to its process, as `e2e/coedit.multiprocess.e2e.ts` pins one: the
 *  pin is set before the sign-in, so the sign-in is that process's too. */
export const TWO_PROCESSES: Placement = {
  agent: "b",
  context: async (browser, role) => {
    const context = await browser.newContext();
    await context.addCookies([{ name: processPinCookie, url: baseUrl, value: PROCESSES[role] }]);
    await signIn(context, LOGINS[role]);
    return context;
  },
  stores: ["a", "b"],
};

/** What one row holds while it runs: its contexts, closed at its end, and its pages' errors. */
interface Row {
  readonly browser: Browser;
  readonly placement: Placement;
  readonly contexts: BrowserContext[];
  readonly errors: string[];
}

/** Runs `body`, fails it on any uncaught error of its pages, and closes every context it opened. */
async function withRow(
  browser: Browser,
  placement: Placement,
  body: (row: Row) => Promise<void>
): Promise<void> {
  const row: Row = { browser, contexts: [], errors: [], placement };
  try {
    await body(row);
    expect(row.errors, "the uncaught errors of the row's pages").toEqual([]);
  } finally {
    for (const context of row.contexts) await context.close();
  }
}

/** The issue a row seeds, and its spec's artifact. */
interface Seeded {
  readonly key: string;
  readonly artifactId: string;
}

/** Creates an issue whose spec is `markdown`, as an agent creates one. */
async function seed(markdown: string, title: string): Promise<Seeded> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue(
    { force: true, project: "CORE", spec: markdown, title },
    { as: "agent" }
  );
  return { artifactId: issue.primary_artifact_id, key: issue.key };
}

/** Opens the issue's spec in a page of its own for `role`, and waits until its editor shows
 *  `text` and is connected. */
async function openPage(row: Row, role: Role, issue: Seeded, text: string): Promise<Page> {
  const context = await row.placement.context(row.browser, role);
  row.contexts.push(context);
  const page = await context.newPage();
  page.on("pageerror", (error) => row.errors.push(`page ${role}: ${error.message}`));
  await openSpec(page, issue.key, text);
  return page;
}

/** One sync update a writer page's socket carried: one the page sent, or one the server sent it. */
interface WireUpdate {
  readonly direction: "in" | "out";
  readonly update: Uint8Array;
}

/** A page whose document socket a row holds and releases, with the sync updates it carried. */
interface Writer {
  readonly role: Role;
  readonly page: Page;
  readonly transport: DocumentTransport;
  readonly updates: WireUpdate[];
}

/** y-protocols' sync subtypes that carry an update: a sync reply, and an update. */
const SYNC_STEP_2 = 1;
const SYNC_UPDATE = 2;

/** The Yjs update a document frame carries, or `undefined` for a frame that carries none: a
 *  state vector, awareness, authentication. A frame is `<document name><message type><payload>`
 *  (Hocuspocus's framing, as `e2e/visual-guard.ts` reads it). */
function syncUpdateOf(message: string | Buffer): Uint8Array | undefined {
  if (typeof message === "string") return undefined;
  const decoder = createDecoder(new Uint8Array(message));
  readVarString(decoder);
  if (readVarUint(decoder) !== MessageType.Sync) return undefined;
  const subtype = readVarUint(decoder);
  return subtype === SYNC_STEP_2 || subtype === SYNC_UPDATE
    ? readVarUint8Array(decoder)
    : undefined;
}

/** Opens the issue's spec for `role` as `openPage` does, waiting for `text`, its document socket
 *  on a transport the row holds and releases, and every sync update the socket carries recorded.
 *  The page's clock is installed before it loads, so a row can spend the reconnect delay a held
 *  socket waits out. */
async function openWriter(row: Row, role: Role, issue: Seeded, text = "Intro"): Promise<Writer> {
  const context = await row.placement.context(row.browser, role);
  row.contexts.push(context);
  const page = await context.newPage();
  page.on("pageerror", (error) => row.errors.push(`page ${role}: ${error.message}`));
  await page.clock.install();
  const updates: WireUpdate[] = [];
  const transport = await documentTransport(page, {
    tap: (direction, message) => {
      try {
        const update = syncUpdateOf(message);
        if (update !== undefined) updates.push({ direction, update });
      } catch (error) {
        row.errors.push(`page ${role}'s socket carried a frame no reader reads: ${String(error)}`);
      }
    },
  });
  await openSpec(page, issue.key, text);
  return { page, role, transport, updates };
}

/** Holds each writer's document socket: the open one closes, as a network blip closes it, and
 *  the page's reconnect waits, so each step the writers make next stays on its own page. */
async function holdSockets(writers: readonly Writer[]): Promise<void> {
  for (const { transport } of writers) {
    transport.hold();
    await transport.sever();
  }
}

/** Lets every held socket through and waits until each page is connected again. The provider
 *  draws its reconnect delay from [0, RECONNECT_SPREAD_MS) (`createDocumentConnection`,
 *  `packages/proof-editor/src/transport.ts`), which each page's own clock spends. */
async function releaseSockets(writers: readonly Writer[]): Promise<void> {
  await Promise.all(writers.map(({ transport }) => transport.release()));
  await Promise.all(writers.map(({ page }) => page.clock.runFor(RECONNECT_SPREAD_MS)));
  for (const { page, role } of writers) {
    await expect(connectedDot(page), `page ${role}'s document connects again`).toHaveText(
      "connected"
    );
  }
}

/** Deletes the paragraph that reads `word` as a person does with the pointer: a Ctrl-click on its
 *  text selects the paragraph as a node (prosemirror-view's `selectClickedNode`), and Delete
 *  deletes the selection. The click's transaction carries the `pointer` meta, which
 *  `syncListOrderPlugin` skips, so on a page that made no edit before the delete is the first
 *  transaction that relabels the ordered list. */
async function deleteParagraph(page: Page, word: string): Promise<void> {
  const paragraph = documentEditor(page).getByText(word, { exact: true });
  await expect(paragraph).toHaveCount(1);
  await paragraph.click({ modifiers: ["ControlOrMeta"] });
  await page.keyboard.press("Delete");
  await expect(documentEditor(page)).not.toContainText(word);
}

/** Types `text` at the end of the first occurrence of `quote` in the page's editor. */
async function typeAfter(page: Page, quote: string, text: string): Promise<void> {
  await placeCaret(page, "after", quote);
  await page.keyboard.type(text);
  await expect(documentEditor(page)).toContainText(`${quote}${text}`);
}

/** The page's ProseMirror view, as far as these rows read and drive it (`keepDocumentView`). */
interface DocumentView {
  readonly state: {
    readonly doc: DocumentNode;
    readonly schema: { readonly marks: Readonly<Record<string, DocumentMarkType>> };
    readonly selection: DocumentSelection;
    readonly tr: DocumentTransaction;
  };
  dispatch(transaction: DocumentTransaction): void;
}

interface DocumentTransaction {
  setSelection(selection: DocumentSelection): DocumentTransaction;
  addMark(from: number, to: number, mark: unknown): DocumentTransaction;
}

interface DocumentMarkType {
  create(attrs: Readonly<Record<string, unknown>>): unknown;
}

interface DocumentNode {
  readonly attrs: Readonly<Record<string, unknown>>;
  readonly type: { readonly name: string };
  readonly isText: boolean;
  readonly text?: string;
  readonly marks: readonly {
    readonly type: { readonly name: string };
    readonly attrs: Readonly<Record<string, unknown>>;
  }[];
  readonly nodeSize: number;
  readonly textContent: string;
  descendants(
    visit: (node: DocumentNode, pos: number, parent: DocumentNode | null) => boolean
  ): void;
  forEach(visit: (node: DocumentNode, offset: number) => void): void;
  toJSON(): unknown;
}

interface DocumentSelection {
  readonly anchor: number;
  readonly node?: DocumentNode;
  readonly $from: { index(): number };
  toJSON(): { readonly type: string };
}

/** prosemirror-state's `Selection`, the base class: its `fromJSON` reads a selection's JSON with
 *  the subclass registered under its `type`, `NodeSelection` under `node`. */
interface SelectionClass {
  fromJSON(doc: DocumentNode, json: { readonly type: string; readonly anchor: number }): unknown;
}

/** The label and list type of each list item inside an ordered list of the page's document. */
function orderedItemLabels(page: Page): Promise<{ label: unknown; listType: unknown }[]> {
  return page.evaluate(() => {
    const view = window.__unreadCaretView as unknown as DocumentView | undefined;
    if (view === undefined) throw new Error("the document editor's view is not kept");
    const labels: { label: unknown; listType: unknown }[] = [];
    view.state.doc.descendants((node, _pos, parent) => {
      if (node.type.name === "list_item" && parent?.type.name === "ordered_list") {
        labels.push({ label: node.attrs.label, listType: node.attrs.listType });
      }
      return true;
    });
    return labels;
  });
}

/** Selects the document's horizontal rule as a node through the page's own view, with the page's
 *  own prosemirror-state classes. */
async function selectRule(page: Page): Promise<void> {
  await page.evaluate(() => {
    const view = window.__unreadCaretView as unknown as DocumentView | undefined;
    if (view === undefined) throw new Error("the document editor's view is not kept");
    let at = -1;
    view.state.doc.forEach((node, offset) => {
      if (node.type.name === "hr") at = offset;
    });
    if (at < 0) throw new Error("the page's document holds no rule");
    let base: unknown = view.state.selection.constructor;
    while (Object.getPrototypeOf(base) !== Function.prototype) base = Object.getPrototypeOf(base);
    const selection = (base as SelectionClass).fromJSON(view.state.doc, {
      anchor: at,
      type: "node",
    });
    view.dispatch(view.state.tr.setSelection(selection as DocumentSelection));
  });
}

/** The page's selection: its kind, its anchor, and the node it selects, with that node's index
 *  among its parent's children and its block ID. */
interface SelectionReading {
  readonly type: string;
  readonly anchor: number;
  readonly node: string | null;
  readonly index: number;
  readonly blockId: unknown;
}

function selectionOf(page: Page): Promise<SelectionReading> {
  return page.evaluate(() => {
    const view = window.__unreadCaretView as unknown as DocumentView | undefined;
    if (view === undefined) throw new Error("the document editor's view is not kept");
    const { selection } = view.state;
    return {
      anchor: selection.anchor,
      blockId: selection.node?.attrs.blockId ?? null,
      index: selection.$from.index(),
      node: selection.node?.type.name ?? null,
      type: selection.toJSON().type,
    };
  });
}

/** The page's whole document, as its view holds it. */
function documentTree(page: Page): Promise<unknown> {
  return page.evaluate(() => {
    const view = window.__unreadCaretView as unknown as DocumentView | undefined;
    if (view === undefined) throw new Error("the document editor's view is not kept");
    return view.state.doc.toJSON();
  });
}

/** Deletes the document's rule through the page, as a person does: a Ctrl-click on the rule
 *  selects it as a node, and Delete deletes it. */
async function deleteRule(page: Page): Promise<void> {
  const rule = documentEditor(page).locator("hr");
  await expect(rule).toHaveCount(1);
  await rule.click({ modifiers: ["ControlOrMeta"] });
  await expect
    .poll(() => selectionOf(page), { message: "the click selects the rule" })
    .toMatchObject({ node: "hr", type: "node" });
  await page.keyboard.press("Delete");
  await expect(rule).toHaveCount(0);
}

/** What a surface shows: its words, with no Markdown emphasis, and whether it holds a rule. */
interface Reading {
  readonly text: string;
  readonly rule: boolean;
}

/** What a row requires of every surface: the phrases each holds, the ones none holds, and, for a
 *  row whose rule another page deleted, that it holds no rule. */
interface Expected {
  readonly has: readonly string[];
  readonly lacks: readonly string[];
  readonly rule?: false;
}

/** The zero-width characters a collaborator's caret can leave in the text the editor draws. */
const INVISIBLE = /[\u200b\u2060\ufeff]/gu;

async function editorReading(page: Page): Promise<Reading> {
  const editor = documentEditor(page);
  const [texts, rules] = await Promise.all([documentTexts(editor), editor.locator("hr").count()]);
  return { rule: rules > 0, text: texts.join("").replace(INVISIBLE, "") };
}

/** A thematic break on a line of its own, as CommonMark reads one. */
const RULE_LINE = /^ {0,3}([-*_])(?: *\1){2,} *$/mu;

async function storedReading(
  artifactId: string,
  process: DispatchProcess | undefined
): Promise<Reading> {
  const { markdown } = await getArtifactText(artifactId, { process });
  return { rule: RULE_LINE.test(markdown), text: markdown.replaceAll("**", "") };
}

function verdictOf(reading: Reading, expected: Expected) {
  return {
    missing: expected.has.filter((phrase) => !reading.text.includes(phrase)),
    present: expected.lacks.filter((phrase) => reading.text.includes(phrase)),
    ...(expected.rule === false ? { rule: reading.rule } : {}),
  };
}

/** Waits until the surface `read` reads holds every phrase the row keeps, which the writers'
 *  updates bring each surface in their own time, then asserts all of `expected` of it. A surface
 *  that never holds them fails naming what it last read. */
async function expectSurface(
  what: string,
  read: () => Promise<Reading>,
  expected: Expected
): Promise<void> {
  let last = "";
  try {
    await expect
      .poll(
        async () => {
          const reading = await read();
          last = reading.text;
          return verdictOf(reading, expected).missing;
        },
        { message: `${what} holds ${expected.has.join(", ")}` }
      )
      .toEqual([]);
  } catch (error) {
    if (error instanceof Error) error.message += `\n${what} last read ${JSON.stringify(last)}`;
    throw error;
  }
  expect(verdictOf(await read(), expected), what).toEqual({
    missing: [],
    present: [],
    ...(expected.rule === false ? { rule: false } : {}),
  });
}

/** Asserts `expected` of every surface: each writer's editor, the stored Markdown of each
 *  process, a fresh reader's editor and each writer page reloaded. `atReader` reads the fresh
 *  reader's page before the writers reload. */
async function expectEverySurface(
  row: Row,
  issue: Seeded,
  writers: readonly { readonly role: Role; readonly page: Page }[],
  expected: Expected,
  atReader?: (reader: Page) => Promise<void>
): Promise<void> {
  for (const { page, role } of writers) {
    await expectSurface(`page ${role}'s editor`, () => editorReading(page), expected);
  }
  for (const process of row.placement.stores) {
    await expectSurface(
      process === undefined ? "the stored Markdown" : `the stored Markdown of Dispatch ${process}`,
      () => storedReading(issue.artifactId, process),
      expected
    );
  }
  const reader = await openPage(row, "reader", issue, "Intro");
  await expectSurface("a fresh reader's editor", () => editorReading(reader), expected);
  await atReader?.(reader);
  for (const { page, role } of writers) {
    await page.reload();
    await expect(connectedDot(page), `page ${role} reloaded connects`).toHaveText("connected");
    await expectSurface(`page ${role} reloaded`, () => editorReading(page), expected);
  }
}

/** The Yjs fragment Dispatch's editor binds. */
const FRAGMENT = "prosemirror";

/** One element of a Yjs document: its node name, its block ID and its own text, the text of the
 *  text children it holds directly. */
interface ElementReading {
  readonly element: string;
  readonly blockId: unknown;
  readonly text: string;
}

function elementReading(element: Y.XmlElement): ElementReading {
  let text = "";
  for (const child of element.toArray()) {
    if (!(child instanceof Y.XmlText)) continue;
    for (const { insert } of child.toDelta() as { insert: unknown }[]) {
      if (typeof insert === "string") text += insert;
    }
  }
  return { blockId: element.getAttributes().blockId, element: element.nodeName, text };
}

/** Every element `doc`'s fragment holds, each with what it reads now. */
function elementsOf(doc: Y.Doc): Map<Y.XmlElement, ElementReading> {
  const elements = new Map<Y.XmlElement, ElementReading>();
  const walk = (parent: Y.XmlFragment | Y.XmlElement): void => {
    for (const child of parent.toArray()) {
      if (!(child instanceof Y.XmlElement)) continue;
      elements.set(child, elementReading(child));
      walk(child);
    }
  };
  walk(doc.getXmlFragment(FRAGMENT));
  return elements;
}

/** The labels of each list item inside an ordered list of `doc`. */
function orderedItemAttributes(doc: Y.Doc): { label: unknown; listType: unknown }[] {
  const labels: { label: unknown; listType: unknown }[] = [];
  for (const [element] of elementsOf(doc)) {
    const parent = element.parent;
    if (element.nodeName !== "list_item" || !(parent instanceof Y.XmlElement)) continue;
    if (parent.nodeName !== "ordered_list") continue;
    const { label, listType } = element.getAttributes();
    labels.push({ label, listType });
  }
  return labels;
}

/** One item of a Yjs text, as a record shows it: a run of characters, a formatting mark Yjs keeps
 *  between runs, or another content by its kind, and whether it is deleted. */
function itemRecord(item: Y.Item): Record<string, unknown> {
  const { content, deleted } = item;
  if (content instanceof Y.ContentString) return { deleted, string: content.str };
  if (content instanceof Y.ContentFormat)
    return { deleted, format: { [content.key]: content.value } };
  return { content: content.constructor.name, deleted };
}

/** The items of each text `element` holds directly, in order, deleted ones included. */
function textItems(element: Y.XmlElement): Record<string, unknown>[][] {
  const texts: Record<string, unknown>[][] = [];
  for (const child of element.toArray()) {
    if (!(child instanceof Y.XmlText)) continue;
    const items: Record<string, unknown>[] = [];
    for (let item = child._start; item !== null; item = item.right) items.push(itemRecord(item));
    texts.push(items);
  }
  return texts;
}

/** Each element of `doc`'s fragment in document order, with every attribute it holds, each value
 *  with its JavaScript type, and the items of its texts: what a record of the server's update
 *  reads beside `elementChanges`. */
function elementAttributes(doc: Y.Doc): Record<string, unknown>[] {
  return Array.from(elementsOf(doc), ([element, { text }]) => ({
    attributes: Object.fromEntries(
      Object.entries(element.getAttributes()).map(([name, value]: [string, unknown]) => [
        name,
        { type: value === null ? "null" : typeof value, value },
      ])
    ),
    element: element.nodeName,
    text,
    texts: textItems(element),
  }));
}

/** A document of the updates a writer's socket carried, kept whole (`gc: false`). Before a hold,
 *  what the page sent and what the server sent it are both what the server holds. */
function shadowOf(updates: readonly WireUpdate[]): Y.Doc {
  const doc = new Y.Doc({ gc: false });
  for (const { update } of updates) Y.applyUpdate(doc, update);
  return doc;
}

/** What `updates` do to the elements `doc` holds when applied to it: each element they delete,
 *  and each other whose own text or block ID they change. */
function elementChanges(doc: Y.Doc, updates: readonly Uint8Array[]) {
  const before = elementsOf(doc);
  for (const update of updates) Y.applyUpdate(doc, update);
  const deleted: ElementReading[] = [];
  const changed: { before: ElementReading; after: ElementReading }[] = [];
  for (const [element, was] of before) {
    if (element._item?.deleted === true) {
      deleted.push(was);
      continue;
    }
    const now = elementReading(element);
    if (now.text !== was.text || now.blockId !== was.blockId)
      changed.push({ after: now, before: was });
  }
  return { changed, deleted };
}

/** The node name of each element `update` inserts. */
function insertedElements(update: Uint8Array): string[] {
  return Y.decodeUpdate(update).structs.flatMap((struct) =>
    struct instanceof Y.Item &&
    struct.content instanceof Y.ContentType &&
    struct.content.type instanceof Y.XmlElement
      ? [struct.content.type.nodeName]
      : []
  );
}

/** Pages A and B delete ALPHA and BRAVO by Ctrl-click and Delete while page C types ` KEPT` at
 *  the end of the nested item, all three before any sees another's step. */
export async function thirdPageWord(
  browser: Browser,
  placement: Placement,
  kind: ItemKind
): Promise<void> {
  await withRow(browser, placement, async (row) => {
    const issue = await seed(itemSeed(kind), `Three pages in a ${kind} item`);
    const a = await openWriter(row, "A", issue);
    const b = await openWriter(row, "B", issue);
    const c = await openWriter(row, "C", issue);
    for (const { page, role } of [a, b]) {
      await keepDocumentView(page);
      expect(await orderedItemLabels(page), `page ${role}'s nested item before its delete`).toEqual(
        [STORED_LABELS]
      );
    }
    await holdSockets([a, b, c]);
    await deleteParagraph(a.page, "ALPHA");
    await deleteParagraph(b.page, "BRAVO");
    await typeAfter(c.page, "DELTA", " KEPT");
    await releaseSockets([a, b, c]);
    await expectEverySurface(row, issue, [a, b, c], {
      has: ["CHARLIE DELTA KEPT"],
      lacks: ["ALPHA", "BRAVO"],
    });
  });
}

/** Page A deletes ALPHA by Ctrl-click and Delete while page B types ` KEPT` at the end of BRAVO,
 *  neither before it sees the other's step. Page A's delete is its first edit, so its labels
 *  differ from the stored ones as it deletes. */
export async function secondParagraphWord(
  browser: Browser,
  placement: Placement,
  kind: ItemKind
): Promise<void> {
  await withRow(browser, placement, async (row) => {
    const issue = await seed(itemSeed(kind), `A delete beside a word in a ${kind} item`);
    const a = await openWriter(row, "A", issue);
    const b = await openWriter(row, "B", issue);
    await keepDocumentView(a.page);
    expect(await orderedItemLabels(a.page), "page A's nested item before its delete").toEqual([
      STORED_LABELS,
    ]);
    await holdSockets([a, b]);
    await deleteParagraph(a.page, "ALPHA");
    await typeAfter(b.page, "BRAVO", " KEPT");
    await releaseSockets([a, b]);
    await expectEverySurface(row, issue, [a, b], {
      has: ["BRAVO KEPT", "CHARLIE DELTA"],
      lacks: ["ALPHA"],
    });
  });
}

/** Page B selects the document's last block, a rule, as a node through its view, and page A
 *  deletes the rule through its page, neither before it sees the other's step. After the
 *  release page B types a word, an update of its own that carries whatever page B holds and the
 *  shared document does not. */
export async function selectedRuleDeleted(browser: Browser, placement: Placement): Promise<void> {
  await withRow(browser, placement, async (row) => {
    const issue = await seed(RULE_LAST, "A rule a page selected");
    const a = await openWriter(row, "A", issue);
    const b = await openWriter(row, "B", issue);
    await keepDocumentView(a.page);
    await keepDocumentView(b.page);
    await holdSockets([a, b]);
    await selectRule(b.page);
    expect(await selectionOf(b.page), "page B's selection before the delete").toMatchObject({
      node: "hr",
      type: "node",
    });
    await deleteRule(a.page);
    const sentBefore = b.updates.length;
    await releaseSockets([a, b]);

    const soft = expect.configure({ soft: true });
    await soft
      .poll(async () => (await editorReading(b.page)).rule, {
        message: "page B's editor takes the deletion of the rule it had selected",
      })
      .toBe(false);
    await typeAfter(b.page, "Intro", " NOW");
    for (const process of placement.stores) {
      await expect
        .poll(async () => (await storedReading(issue.artifactId, process)).text, {
          message: "page B's word reaches the stored Markdown",
        })
        .toContain("Intro NOW");
    }
    const inserted = b.updates
      .slice(sentBefore)
      .filter(({ direction }) => direction === "out")
      .flatMap(({ update }) => insertedElements(update));
    soft(
      inserted.filter((element) => element === "hr"),
      "the rules page B's updates insert after the release"
    ).toEqual([]);
    await expectEverySurface(
      row,
      issue,
      [a, b],
      { has: ["Intro NOW"], lacks: [], rule: false },
      async (reader) => {
        await keepDocumentView(reader);
        soft(await documentTree(b.page), "page B's document, against a fresh reader's").toEqual(
          await documentTree(reader)
        );
      }
    );
  });
}

/** Page B selects a rule that stays, between two paragraphs, as a node through its view, and page
 *  A types into the paragraph before it. */
export async function nodeSelectionKept(browser: Browser, placement: Placement): Promise<void> {
  await withRow(browser, placement, async (row) => {
    const issue = await seed(RULE_BETWEEN, "A rule a page keeps selected");
    const a = await openPage(row, "A", issue, "Outro");
    const b = await openPage(row, "B", issue, "Outro");
    await keepDocumentView(b);
    await selectRule(b);
    const before = await selectionOf(b);
    expect(before, "page B's selection of the rule").toMatchObject({
      index: 1,
      node: "hr",
      type: "node",
    });
    await typeAfter(a, "Intro", " more");
    await expect(documentEditor(b)).toContainText("Intro more");
    expect(await selectionOf(b), "page B's selection after page A's edit").toEqual({
      ...before,
      anchor: before.anchor + " more".length,
    });
  });
}

/** How the page draws one list: the `start` of each `ol` in it, the list's own first, and for
 *  each item in document order the first word of its paragraph and its computed
 *  `list-style-type`. */
interface DrawnList {
  readonly starts: number[];
  readonly items: [word: string, listStyleType: string][];
}

/** One ordered list of one level and one of three levels, each with and without tasks, each list
 *  after a paragraph of its own so that no two lists join. */
const DRAWN_LISTS = [
  "Lists drawn.",
  "3. APPLE\n4. BANANA\n5. CHERRY",
  "Three levels.",
  "1. DAMSON\n   1. ELDER\n      1. FIG\n2. GRAPE\n   1. HAZEL",
  "Tasks.",
  "3. [ ] IRIS\n4. [x] JUNIPER\n5. [ ] KIWI",
  "Tasks at three levels.",
  "1. [ ] LEMON\n   1. [x] MANGO\n      1. [ ] NUTMEG\n2. [x] OLIVE\n   1. [ ] PEAR",
].join("\n\n");

/** Each list of `DRAWN_LISTS`: its name, its first item's word, its second item's, and how it
 *  draws. A task item draws no number (`.milkdown li.proof-task-item`, `lib.css`). */
const LISTS: readonly { name: string; first: string; second: string; drawn: DrawnList }[] = [
  {
    drawn: {
      items: [
        ["APPLE", "decimal"],
        ["BANANA", "decimal"],
        ["CHERRY", "decimal"],
      ],
      starts: [3],
    },
    first: "APPLE",
    name: "one-level",
    second: "BANANA",
  },
  {
    drawn: {
      items: [
        ["DAMSON", "decimal"],
        ["ELDER", "decimal"],
        ["FIG", "decimal"],
        ["GRAPE", "decimal"],
        ["HAZEL", "decimal"],
      ],
      starts: [1, 1, 1, 1],
    },
    first: "DAMSON",
    name: "three-levels",
    second: "GRAPE",
  },
  {
    drawn: {
      items: [
        ["IRIS", "none"],
        ["JUNIPER", "none"],
        ["KIWI", "none"],
      ],
      starts: [3],
    },
    first: "IRIS",
    name: "one-level-tasks",
    second: "JUNIPER",
  },
  {
    drawn: {
      items: [
        ["LEMON", "none"],
        ["MANGO", "none"],
        ["NUTMEG", "none"],
        ["OLIVE", "none"],
        ["PEAR", "none"],
      ],
      starts: [1, 1, 1, 1],
    },
    first: "LEMON",
    name: "three-levels-tasks",
    second: "OLIVE",
  },
];

/** How `page` draws each list of `LISTS`, by name, with an element screenshot of each attached to
 *  the row as `<list> <label>`. */
async function drawnLists(
  page: Page,
  testInfo: TestInfo,
  label: string
): Promise<Record<string, DrawnList>> {
  const drawn: Record<string, DrawnList> = {};
  for (const { first, name } of LISTS) {
    // A nested list does not hold its parent item's own words, so only the outermost list holds
    // the first item's.
    const list = documentEditor(page).locator("ol").filter({ hasText: first });
    await expect(list, `the ${name} list on ${label}`).toHaveCount(1);
    drawn[name] = await list.evaluate((top) => ({
      items: Array.from(top.querySelectorAll("li"), (item): [string, string] => [
        (item.querySelector(":scope > p")?.textContent ?? "").trim().split(/\s+/u)[0] ?? "",
        getComputedStyle(item).listStyleType,
      ]),
      starts: [top, ...Array.from(top.querySelectorAll("ol"))].map(
        (ol) => (ol as HTMLOListElement).start
      ),
    }));
    const path = testInfo.outputPath(`${name}-${label}.png`);
    await list.screenshot({ path });
    await testInfo.attach(`${name} ${label}`, { contentType: "image/png", path });
  }
  return drawn;
}

/** Page 1 opens the lists and types into the second item of each, its first edits, which relabel
 *  every ordered item and write the labels to the shared document; page 2 then opens the
 *  document and makes no edit. */
export async function orderedListsDrawn(
  browser: Browser,
  placement: Placement,
  testInfo: TestInfo
): Promise<void> {
  await withRow(browser, placement, async (row) => {
    const issue = await seed(DRAWN_LISTS, "Ordered lists drawn");
    const expected = Object.fromEntries(LISTS.map(({ drawn, name }) => [name, drawn]));
    const edited = LISTS.map(({ second }) => `${second} EDITED`);

    const first = await openPage(row, "A", issue, "PEAR");
    expect(
      await drawnLists(first, testInfo, "page-1-before"),
      "page 1's lists as it opens"
    ).toEqual(expected);
    for (const { second } of LISTS) await typeAfter(first, second, " EDITED");
    for (const process of placement.stores) {
      await expect
        .poll(
          async () => {
            const { text } = await storedReading(issue.artifactId, process);
            return edited.filter((phrase) => !text.includes(phrase));
          },
          { message: "page 1's edits reach the stored Markdown" }
        )
        .toEqual([]);
    }
    expect(
      await drawnLists(first, testInfo, "page-1-after"),
      "page 1's lists after its edits"
    ).toEqual(expected);

    const second = await openPage(row, "B", issue, "PEAR");
    for (const phrase of edited) await expect(documentEditor(second)).toContainText(phrase);
    expect(await drawnLists(second, testInfo, "page-2"), "page 2's lists").toEqual(expected);
  });
}

/** How an agent deletes ALPHA's paragraph: by uploading the document's Markdown without it,
 *  through the artifact upload route with the document's token, as `dispatch artifact --force`
 *  does; or by its block ID, as `dispatch doc-edit` does. */
export type AgentWrite = "markdown" | "block";

/** Uploads, as an agent on the placement's process, `change` of the document's Markdown as the
 *  agent reads it, under the spec's own name and with the token of the text it replaces, as
 *  `dispatch artifact --force` does. Answers what it uploaded. */
async function uploadDocument(
  issue: Seeded,
  placement: Placement,
  change: (markdown: string) => string
): Promise<string> {
  const options = { as: "agent", process: placement.agent } as const;
  const { markdown, token } = await getArtifactText(issue.artifactId, options);
  if (token === undefined) throw new Error("the document answers no document token");
  const spec = ((await getIssue(issue.key)).artifacts ?? []).find(
    ({ id }) => id === issue.artifactId
  );
  if (spec === undefined) throw new Error(`${issue.key} has no spec`);
  const content = change(markdown);
  await createIssueArtifact(
    issue.key,
    { content, name: spec.name, precondition: { document: token } },
    options
  );
  return content;
}

/** Writes `value` as JSON under the row's output and attaches it to the row as `name`. */
async function attachRecord(name: string, value: unknown): Promise<void> {
  const path = test.info().outputPath(name);
  writeFileSync(path, `${JSON.stringify(value, null, 2)}\n`);
  await test.info().attach(name, { contentType: "application/json", path });
}

/** A page types into the nested item, its first edit, which writes the ordered labels into the
 *  shared document. Its socket is then held both ways, it types ` KEPT` at the end of BRAVO, and
 *  an agent deletes ALPHA's paragraph (`write`) before the socket is released. */
export async function agentDeleteBesideWord(
  browser: Browser,
  placement: Placement,
  kind: ItemKind,
  write: AgentWrite
): Promise<void> {
  await withRow(browser, placement, async (row) => {
    const issue = await seed(itemSeed(kind), `An agent's delete beside a word in a ${kind} item`);
    const writer = await openWriter(row, "A", issue);
    await typeAfter(writer.page, "CHARLIE", " ECHO");
    for (const process of placement.stores) {
      await expect
        .poll(async () => (await storedReading(issue.artifactId, process)).text, {
          message: "page A's first edit reaches the stored Markdown",
        })
        .toContain("CHARLIE ECHO");
    }
    const seen = writer.updates.length;
    await holdSockets([writer]);

    const shadow = shadowOf(writer.updates.slice(0, seen));
    expect(
      orderedItemAttributes(shadow),
      "the labels page A wrote into the shared document"
    ).toEqual([PAGE_LABELS]);
    const alpha = [...elementsOf(shadow).values()].find(
      ({ element, text }) => element === "paragraph" && text === "ALPHA"
    );
    expect(alpha?.blockId, "ALPHA's block ID").toEqual(expect.any(String));
    if (alpha === undefined) throw new Error("the shared document holds no paragraph ALPHA");

    await typeAfter(writer.page, "BRAVO", " KEPT");
    if (write === "markdown") {
      await uploadDocument(issue, placement, (markdown) => {
        expect(markdown, "the document's Markdown as the agent reads it").toContain(
          "ALPHA\n\n  BRAVO"
        );
        return markdown.replace("ALPHA\n\n  BRAVO", "BRAVO");
      });
    } else {
      await editArtifact(
        issue.artifactId,
        { ops: [{ block: String(alpha.blockId), op: "delete" }] },
        { as: "agent", process: placement.agent }
      );
    }
    for (const process of placement.stores) {
      await expect
        .poll(async () => (await storedReading(issue.artifactId, process)).text, {
          message: "the agent's write reaches the stored Markdown",
        })
        .not.toContain("ALPHA");
    }
    await releaseSockets([writer]);

    // Page A held ALPHA until the server's update reached it.
    await expect(documentEditor(writer.page)).not.toContainText("ALPHA");
    const before = elementAttributes(shadow);
    const changes = elementChanges(shadow, serverUpdates(writer, seen));
    // The decoded update, kept with the row's results: each element's attributes as the server
    // stored the seed (what the server sent before the page wrote), as the page then wrote them,
    // and after the server's update, beside what the update deleted and changed.
    const stored = elementAttributes(
      shadowOf(writer.updates.slice(0, seen).filter(({ direction }) => direction === "in"))
    );
    await attachRecord("server-update.json", {
      after: elementAttributes(shadow),
      before,
      changes,
      stored,
    });
    expect
      .soft(changes, "what the server's updates do to the elements")
      .toEqual({ changed: [], deleted: [alpha] });
    await expectEverySurface(row, issue, [writer], {
      has: ["BRAVO KEPT", "CHARLIE ECHO DELTA"],
      lacks: ["ALPHA"],
    });
  });
}

/** Three paragraphs and a bullet list of one item. */
const MARKED_BLOCKS = "AMBER\n\nBERYL\n\nCORAL\n\n- DUSK\n";

/** The word page A types at the end of each block, so that each block's text carries the page's
 *  authorship mark. */
const TYPED_WORDS: readonly (readonly [block: string, typed: string])[] = [
  ["AMBER", " ONE"],
  ["BERYL", " TWO"],
  ["CORAL", " THREE"],
  ["DUSK", " FOUR"],
];

/** The marks an editor keeps on text that no Markdown holds, so no Markdown write carries them. */
const EDITOR_MARKS = ["proofApproved", "proofAuthored", "proofFlagged"];

/** The editor marks each block holds once page A has typed into every block and flagged and
 *  approved the second paragraph's text. */
const MARKS_BEFORE_UPLOAD = {
  AMBER: ["proofAuthored"],
  BERYL: ["proofApproved", "proofAuthored", "proofFlagged"],
  CORAL: ["proofAuthored"],
  DUSK: ["proofAuthored"],
};

/** One run of a block's text, with each mark it carries by type and attributes. */
interface Run {
  readonly text: string;
  readonly marks: Readonly<Record<string, unknown>>;
}

/** One top-level block: its first word, the block ID of each node in it in document order, and
 *  the runs of its text. */
interface BlockReading {
  readonly block: string;
  readonly blockIds: readonly unknown[];
  readonly runs: readonly Run[];
}

/** A top-level element of a Yjs document as a block reading: each text run with the formatting
 *  attributes Yjs keeps on it, which y-prosemirror writes for the run's marks. */
function yjsBlock(top: Y.XmlElement): BlockReading {
  const blockIds: unknown[] = [];
  const runs: Run[] = [];
  const walk = (element: Y.XmlElement): void => {
    blockIds.push(element.getAttributes().blockId);
    for (const child of element.toArray()) {
      if (child instanceof Y.XmlElement) walk(child);
      if (!(child instanceof Y.XmlText)) continue;
      const delta = child.toDelta() as { attributes?: Record<string, unknown>; insert: unknown }[];
      for (const { attributes, insert } of delta) {
        if (typeof insert === "string") runs.push({ marks: attributes ?? {}, text: insert });
      }
    }
  };
  walk(top);
  const block =
    runs
      .map(({ text }) => text)
      .join("")
      .split(" ")[0] ?? "";
  return { block, blockIds, runs };
}

function yjsBlocks(doc: Y.Doc): BlockReading[] {
  return doc
    .getXmlFragment(FRAGMENT)
    .toArray()
    .flatMap((top) => (top instanceof Y.XmlElement ? [yjsBlock(top)] : []));
}

/** The page's document as block readings, each text run with its marks, as its view holds it. */
function pageBlocks(page: Page): Promise<BlockReading[]> {
  return page.evaluate(() => {
    const view = window.__unreadCaretView as unknown as DocumentView | undefined;
    if (view === undefined) throw new Error("the document editor's view is not kept");
    const blocks: { block: string; blockIds: unknown[]; runs: Run[] }[] = [];
    view.state.doc.forEach((top) => {
      const blockIds: unknown[] = [top.attrs.blockId];
      const runs: Run[] = [];
      top.descendants((node) => {
        if (node.isText) {
          const marks = Object.fromEntries(node.marks.map(({ attrs, type }) => [type.name, attrs]));
          runs.push({ marks, text: node.text ?? "" });
        } else {
          blockIds.push(node.attrs.blockId);
        }
        return true;
      });
      const block =
        runs
          .map(({ text }) => text)
          .join("")
          .split(" ")[0] ?? "";
      blocks.push({ block, blockIds, runs });
    });
    return blocks;
  });
}

/** The block of `readings` whose first word is `block`. */
function blockOf(readings: readonly BlockReading[], block: string): BlockReading | undefined {
  return readings.find((reading) => reading.block === block);
}

/** The editor marks a block's text carries anywhere, by type. */
function editorMarksOf(reading: BlockReading | undefined): string[] {
  const names = new Set((reading?.runs ?? []).flatMap(({ marks }) => Object.keys(marks)));
  return EDITOR_MARKS.filter((name) => names.has(name));
}

function editorMarksByBlock(readings: readonly BlockReading[]): Record<string, string[]> {
  return Object.fromEntries(
    Object.keys(MARKS_BEFORE_UPLOAD).map((block) => [
      block,
      editorMarksOf(blockOf(readings, block)),
    ])
  );
}

/** Asserts what an upload that changes only the third paragraph leaves on a surface: the other
 *  blocks read `before` to the run, each mark and block ID included, and the third paragraph
 *  reads the upload's text and carries no editor mark. */
function expectUploadKept(
  what: string,
  before: readonly BlockReading[],
  after: readonly BlockReading[]
): void {
  for (const block of ["AMBER", "BERYL", "DUSK"]) {
    expect(blockOf(after, block), `${what}: ${block}, which the upload leaves unchanged`).toEqual(
      blockOf(before, block)
    );
  }
  const third = blockOf(after, "CORAL");
  expect(
    {
      marks: editorMarksOf(third),
      text: (third?.runs ?? []).map(({ text }) => text).join(""),
    },
    `${what}: the third paragraph, which the upload changes`
  ).toEqual({ marks: [], text: "CORAL UPLOADED" });
}

/** The first word of each block that `updates` write when applied to `doc`, sorted: a block one
 *  of whose Yjs types they change, a block they delete and a block they insert. */
function writtenBlocks(doc: Y.Doc, updates: readonly Uint8Array[]): string[] {
  const fragment = doc.getXmlFragment(FRAGMENT);
  const tops = new Map<Y.XmlElement, string>();
  for (const top of fragment.toArray()) {
    if (top instanceof Y.XmlElement) tops.set(top, yjsBlock(top).block);
  }
  const changed = new Set<unknown>();
  const record = (transaction: Y.Transaction): void => {
    for (const type of transaction.changed.keys()) changed.add(type);
  };
  doc.on("afterTransaction", record);
  try {
    for (const update of updates) Y.applyUpdate(doc, update);
  } finally {
    doc.off("afterTransaction", record);
  }
  const touched = (element: Y.XmlElement): boolean =>
    changed.has(element) ||
    element
      .toArray()
      .some((child) => changed.has(child) || (child instanceof Y.XmlElement && touched(child)));
  const written = new Set<string>();
  for (const [top, block] of tops) {
    if (top._item?.deleted === true || touched(top)) written.add(block);
  }
  for (const top of fragment.toArray()) {
    if (top instanceof Y.XmlElement && !tops.has(top)) written.add(yjsBlock(top).block);
  }
  return [...written].sort();
}

/** The updates the server sent `writer` from its `from`th recorded update on. */
function serverUpdates(writer: Writer, from: number): Uint8Array[] {
  return writer.updates
    .slice(from)
    .filter(({ direction }) => direction === "in")
    .map(({ update }) => update);
}

/** Reloads `reader`, waits until its editor shows `text`, and answers the document the server
 *  sent it on that load: what a fresh load of the stored state reads. */
async function freshLoad(reader: Writer, text: string): Promise<Y.Doc> {
  const from = reader.updates.length;
  await reader.page.reload();
  await expect(connectedDot(reader.page), "the reloaded reader connects").toHaveText("connected");
  await expect(documentEditor(reader.page)).toContainText(text);
  return shadowOf(reader.updates.slice(from).filter(({ direction }) => direction === "in"));
}

/** Flags and approves the whole text of the paragraph that starts with `word`, as one transaction
 *  of the page's own view, with the page's own mark types. */
async function flagAndApprove(page: Page, word: string): Promise<void> {
  await page.evaluate((word) => {
    const view = window.__unreadCaretView as unknown as DocumentView | undefined;
    if (view === undefined) throw new Error("the document editor's view is not kept");
    let range: { from: number; to: number } | undefined;
    view.state.doc.descendants((node, pos) => {
      if (
        range === undefined &&
        node.type.name === "paragraph" &&
        node.textContent.startsWith(word)
      ) {
        range = { from: pos + 1, to: pos + node.nodeSize - 1 };
      }
      return range === undefined;
    });
    if (range === undefined) throw new Error(`no paragraph starts with ${word}`);
    const { proofApproved, proofFlagged } = view.state.schema.marks;
    const by = { by: "human:alice", id: null };
    view.dispatch(
      view.state.tr
        .addMark(range.from, range.to, proofFlagged.create(by))
        .addMark(range.from, range.to, proofApproved.create(by))
    );
  }, word);
}

/** A page types a word into each of three paragraphs and a list item, so that each block's text
 *  carries the page's authorship, and flags and approves the second paragraph's text. An agent
 *  then uploads the document's Markdown with only the third paragraph changed, and uploads the
 *  same Markdown again. */
export async function uploadKeepsEditorMarks(
  browser: Browser,
  placement: Placement
): Promise<void> {
  await withRow(browser, placement, async (row) => {
    const issue = await seed(MARKED_BLOCKS, "An upload beside an editor's marks");
    const writer = await openWriter(row, "A", issue, "AMBER");
    for (const [block, typed] of TYPED_WORDS) await typeAfter(writer.page, block, typed);
    await keepDocumentView(writer.page);
    await flagAndApprove(writer.page, "BERYL");
    const typedText = TYPED_WORDS.map(([block, typed]) => `${block}${typed}`);
    for (const process of placement.stores) {
      await expect
        .poll(
          async () => {
            const { text } = await storedReading(issue.artifactId, process);
            return typedText.filter((phrase) => !text.includes(phrase));
          },
          { message: "page A's words reach the stored Markdown" }
        )
        .toEqual([]);
    }
    const pageBefore = await pageBlocks(writer.page);
    expect(editorMarksByBlock(pageBefore), "the marks page A's editor holds").toEqual(
      MARKS_BEFORE_UPLOAD
    );

    // A fresh load reads what the server stores, so the reader loads again until the page's
    // marks have reached the server.
    const reader = await openWriter(row, "reader", issue, "AMBER");
    let storedBefore: BlockReading[] = [];
    await expect
      .poll(
        async () => {
          storedBefore = yjsBlocks(await freshLoad(reader, "DUSK FOUR"));
          return editorMarksByBlock(storedBefore);
        },
        { message: "a fresh load of the document holds page A's marks" }
      )
      .toEqual(MARKS_BEFORE_UPLOAD);

    const seen = writer.updates.length;
    const shadow = shadowOf(writer.updates.slice(0, seen));
    const sentBefore = yjsBlocks(shadow);
    const uploaded = await uploadDocument(issue, placement, (markdown) => {
      expect(markdown, "the document's Markdown as the agent reads it").toContain("CORAL THREE");
      return markdown.replace("CORAL THREE", "CORAL UPLOADED");
    });
    for (const process of placement.stores) {
      await expect
        .poll(async () => (await storedReading(issue.artifactId, process)).text, {
          message: "the upload reaches the stored Markdown",
        })
        .toContain("CORAL UPLOADED");
    }
    await expect(documentEditor(writer.page)).toContainText("CORAL UPLOADED");
    const firstWritten = writtenBlocks(shadow, serverUpdates(writer, seen));
    const sentAfter = yjsBlocks(shadow);
    const pageAfter = await pageBlocks(writer.page);
    const storedAfter = yjsBlocks(await freshLoad(reader, "CORAL UPLOADED"));
    await keepDocumentView(reader.page);
    const readerAfter = await pageBlocks(reader.page);

    const secondSeen = writer.updates.length;
    const secondShadow = shadowOf(writer.updates.slice(0, secondSeen));
    await uploadDocument(issue, placement, () => uploaded);
    // The reader's load after the second upload is the server's state after it.
    const storedAfterSecond = yjsBlocks(await freshLoad(reader, "CORAL UPLOADED"));
    const secondWritten = writtenBlocks(secondShadow, serverUpdates(writer, secondSeen));
    await writer.page.reload();
    await expect(connectedDot(writer.page), "page A reloaded connects").toHaveText("connected");
    await expect(documentEditor(writer.page)).toContainText("CORAL UPLOADED");
    await keepDocumentView(writer.page);
    const reloadedAfter = await pageBlocks(writer.page);

    // The marks of each block before and after each upload, on each surface, and the blocks
    // each upload's update wrote, kept with the row's results.
    await attachRecord("upload-marks.json", {
      beforeUpload: { page: pageBefore, sent: sentBefore, stored: storedBefore },
      firstUpload: { page: pageAfter, reader: readerAfter, sent: sentAfter, stored: storedAfter },
      firstUploadWrote: firstWritten,
      secondUpload: { reloadedPage: reloadedAfter, stored: storedAfterSecond },
      secondUploadWrote: secondWritten,
    });

    expect(firstWritten, "the blocks the upload's update writes").toEqual(["CORAL"]);
    expectUploadKept("the server's state as page A's socket carried it", sentBefore, sentAfter);
    expectUploadKept("page A's editor", pageBefore, pageAfter);
    expectUploadKept("a fresh load of the stored state", storedBefore, storedAfter);
    expectUploadKept("a fresh reader's editor", pageBefore, readerAfter);
    for (const process of placement.stores) {
      await expectSurface(
        process === undefined
          ? "the stored Markdown"
          : `the stored Markdown of Dispatch ${process}`,
        () => storedReading(issue.artifactId, process),
        { has: ["AMBER ONE", "BERYL TWO", "CORAL UPLOADED", "DUSK FOUR"], lacks: ["CORAL THREE"] }
      );
    }
    expect(secondWritten, "the blocks the second upload's update writes").toEqual([]);
    expect(storedAfterSecond, "a fresh load after the second upload").toEqual(storedAfter);
    expectUploadKept("page A reloaded", pageBefore, reloadedAfter);
  });
}
