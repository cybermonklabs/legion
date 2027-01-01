/**
 *
 */
import { setTimeout as sleep } from "node:timers/promises";

import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import {
  type APIResponse,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type Response,
  type Route,
} from "@playwright/test";

import { baseUrl, createIssue, createIssueArtifact, createProject, userHeaders } from "./api";
import { type ClientClockRange, updateClocks } from "./document-frames";
import {
  connectedDot,
  type DocumentTransport,
  documentEditor,
  documentTransport,
  holdFirstRequest,
  typeAtEnd,
} from "./editor";
import { expectTimeout } from "./expect-timeout";
import { type HeldRequests, holdRequests } from "./held-press";
import { sql } from "./psql";
import type { IssueDocument } from "./safe-delete";
import { textInUpdate, textItemsInUpdate } from "./witness/doc-wire";
import { clocksIn, documentText, readStored } from "./witness/shadow";

export const SHOWS = "Written before the edits.";

export interface StoredEditRow {
  readonly artifactId: string;
  readonly clientId: number;
  readonly seq: number;
  readonly at: number;
  readonly update: readonly number[];
  readonly kind?: "recovery";
  readonly login?: string;
  readonly parked?: boolean;
}

const pendingDatabase = "dispatch-pending-edits";
const editsStore = "edits";
const keptPrefix = "\u0001";

export function keptKey(id: string): string {
  return `${keptPrefix}${id}`;
}

export function rowName(row: Pick<StoredEditRow, "clientId" | "seq">): string {
  return `${row.clientId}:${row.seq}`;
}

const ORIGIN_PAGE_PATH = "/__e2e-origin-page";

const originPages = new WeakMap<BrowserContext, Map<string, Promise<Page>>>();

/**
 */
export function originPage(page: Page): Promise<Page> {
  const origin = new URL(page.url()).origin;
  const context = page.context();
  let pages = originPages.get(context);
  if (pages === undefined) {
    pages = new Map();
    originPages.set(context, pages);
  }
  let opened = pages.get(origin);
  if (opened === undefined) {
    opened = (async () => {
      const reader = await context.newPage();
      const url = `${origin}${ORIGIN_PAGE_PATH}`;
      await reader.route(url, (route) =>
        route.fulfill({ body: "<!doctype html><title>origin</title>", contentType: "text/html" })
      );
      await reader.goto(url, { timeout: expectTimeout });
      return reader;
    })();
    pages.set(origin, opened);
  }
  return opened;
}

/**
 *  wrote leaves no database a page cannot open. */
async function inStore(
  page: Page,
  writes: readonly StoredEditRow[]
): Promise<(Omit<StoredEditRow, "update"> & { update: number[] })[]> {
  return (await originPage(page)).evaluate(
    async ({ databaseName, storeName, writes }) => {
      const opened = Promise.withResolvers<IDBDatabase>();
      const request = indexedDB.open(databaseName, 1);
      request.onupgradeneeded = () => {
        request.result.createObjectStore(storeName, { keyPath: ["artifactId", "clientId", "seq"] });
      };
      request.onsuccess = () => opened.resolve(request.result);
      request.onerror = () => opened.reject(request.error);
      const database = await opened.promise;
      try {
        const transaction = database.transaction(storeName, "readwrite");
        const store = transaction.objectStore(storeName);
        for (const row of writes) store.put({ ...row, update: new Uint8Array(row.update) });
        const read = store.getAll();
        const done = Promise.withResolvers<void>();
        transaction.oncomplete = () => done.resolve();
        transaction.onerror = () => done.reject(transaction.error);
        await done.promise;
        return (read.result as (StoredEditRow & { update: Uint8Array })[]).map((row) => ({
          ...row,
          update: [...row.update],
        }));
      } finally {
        database.close();
      }
    },
    { databaseName: pendingDatabase, storeName: editsStore, writes }
  );
}

export async function storedRows(page: Page, id: string): Promise<StoredEditRow[]> {
  return (await inStore(page, [])).filter(
    (row) => row.artifactId === id || row.artifactId === keptKey(id)
  );
}

type StoredEditKey = readonly [artifactId: string, clientId: number, seq: number];

type CommittedEdit =
  | { readonly operation: "add"; readonly transaction: number; readonly row: StoredEditRow }
  | { readonly operation: "delete"; readonly transaction: number; readonly key: StoredEditKey };

declare global {
  interface Window {
    __committedKeptEdits?: CommittedEdit[];
  }
}

export async function observeKeptEdits(page: Page, id: string): Promise<void> {
  await page.addInitScript(
    ({ artifacts, databaseName, storeName }) => {
      const committed: CommittedEdit[] = [];
      window.__committedKeptEdits = committed;
      const transactions = new WeakMap<IDBTransaction, number>();
      let next = 0;
      const transactionOf = (transaction: IDBTransaction): number => {
        const known = transactions.get(transaction);
        if (known !== undefined) return known;
        const identity = ++next;
        transactions.set(transaction, identity);
        return identity;
      };
      const isKeptStore = (store: IDBObjectStore) =>
        store.name === storeName && store.transaction.db.name === databaseName;

      const add = IDBObjectStore.prototype.add;
      IDBObjectStore.prototype.add = function (value, key) {
        const request = add.call(this, value, key);
        if (isKeptStore(this) && artifacts.includes(value.artifactId)) {
          const row = { ...value, update: [...value.update] } as StoredEditRow;
          const transaction = transactionOf(this.transaction);
          this.transaction.addEventListener(
            "complete",
            () => committed.push({ operation: "add", row, transaction }),
            { once: true }
          );
        }
        return request;
      };
      const remove = IDBObjectStore.prototype.delete;
      IDBObjectStore.prototype.delete = function (keyOrRange) {
        const request = remove.call(this, keyOrRange);
        if (isKeptStore(this) && Array.isArray(keyOrRange)) {
          const [artifactId, clientId, seq] = keyOrRange;
          if (
            typeof artifactId === "string" &&
            artifacts.includes(artifactId) &&
            typeof clientId === "number" &&
            typeof seq === "number"
          ) {
            const transaction = transactionOf(this.transaction);
            const key: StoredEditKey = [artifactId, clientId, seq];
            this.transaction.addEventListener(
              "complete",
              () => committed.push({ key, operation: "delete", transaction }),
              { once: true }
            );
          }
        }
        return request;
      };
    },
    { artifacts: [id, keptKey(id)], databaseName: pendingDatabase, storeName: editsStore }
  );
}

export async function committedKeptEdits(page: Page): Promise<CommittedEdit[]> {
  return page.evaluate(() => {
    if (window.__committedKeptEdits === undefined) {
      throw new Error("no IndexedDB edit observer was installed before loading this page");
    }
    return window.__committedKeptEdits;
  });
}

export async function seedRows(page: Page, rows: readonly StoredEditRow[]): Promise<void> {
  await inStore(page, rows);
}

export interface PendingEditRow {
  readonly key: readonly [artifactId: string, clientId: number, seq: number];
  readonly update: Uint8Array;
  readonly at: number;
  readonly kind?: string;
  readonly parked?: true;
}

/**
 *  (`originPage`). */
export async function seedPendingEdits(
  page: Page,
  artifactId: string,
  clientId: number,
  rows: readonly Uint8Array[]
): Promise<PendingEditRow["key"][]> {
  const storedId = keptKey(artifactId);
  const seqs = await (await originPage(page)).evaluate(
    async ({ clientId, rows, storedId }) => {
      const decoded = rows.map((row) => Uint8Array.from(atob(row), (char) => char.charCodeAt(0)));
      const open = indexedDB.open("dispatch-pending-edits", 1);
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
          IDBKeyRange.bound([storedId, clientId, 0], [storedId, clientId, Number.MAX_VALUE]),
          "prev"
        );
        request.onsuccess = () => read.resolve(request.result);
        request.onerror = () => read.reject(request.error);
        const last = await read.promise;
        const after = last === null ? 0 : (last.primaryKey as [string, number, number])[2];
        const seqs = decoded.map((update, index) => {
          const seq = after + index + 1;
          store.add({ artifactId: storedId, at: Date.now(), clientId, seq, update });
          return seq;
        });
        await committed.promise;
        return seqs;
      } finally {
        database.close();
      }
    },
    { clientId, rows: rows.map((row) => Buffer.from(row).toString("base64")), storedId }
  );
  return seqs.map((seq) => [storedId, clientId, seq] as const);
}

/**
 *  (`originPage`). */
export async function pendingEditRows(page: Page, artifactId: string): Promise<PendingEditRow[]> {
  const rows = await (await originPage(page)).evaluate(
    async (storedIds) => {
      const open = indexedDB.open("dispatch-pending-edits", 1);
      open.onupgradeneeded = () => {
        open.result.createObjectStore("edits", { keyPath: ["artifactId", "clientId", "seq"] });
      };
      const opened = Promise.withResolvers<IDBDatabase>();
      open.onsuccess = () => opened.resolve(open.result);
      open.onerror = () => opened.reject(open.error);
      const database = await opened.promise;
      try {
        const store = database.transaction("edits", "readonly").objectStore("edits");
        const forms = await Promise.all(
          storedIds.map((storedId) => {
            const read =
              Promise.withResolvers<
                {
                  artifactId: string;
                  at: number;
                  clientId: number;
                  kind?: string;
                  parked?: true;
                  seq: number;
                  update: Uint8Array;
                }[]
              >();
            const request = store.getAll(IDBKeyRange.bound([storedId], [storedId, []]));
            request.onsuccess = () => read.resolve(request.result);
            request.onerror = () => read.reject(request.error);
            return read.promise;
          })
        );
        return forms.flat().map(({ artifactId, at, clientId, kind, parked, seq, update }) => {
          let binary = "";
          for (const byte of update) binary += String.fromCharCode(byte);
          return { artifactId, at, clientId, kind, parked, seq, update: btoa(binary) };
        });
      } finally {
        database.close();
      }
    },
    [keptKey(artifactId), artifactId]
  );
  return rows.map(({ artifactId: storedId, at, clientId, kind, parked, seq, update }) => ({
    at,
    key: [storedId, clientId, seq] as const,
    update: Uint8Array.from(Buffer.from(update, "base64")),
    ...(kind === undefined ? {} : { kind }),
    ...(parked === true ? { parked } : {}),
  }));
}

export function rowsOnALostHistory(id: string, texts: readonly string[]): StoredEditRow[] {
  const doc = new Y.Doc();
  doc.clientID = 4_000_000_011;
  const paragraph = new Y.XmlElement("paragraph");
  doc.getXmlFragment("prosemirror").insert(0, [paragraph]);
  const line = new Y.XmlText();
  paragraph.insert(0, [line]);
  line.insert(0, "A history no store holds. ");
  return texts.map((text, index) => {
    const before = Y.encodeStateVector(doc);
    line.insert(line.length, text);
    return {
      artifactId: keptKey(id),
      at: Date.now(),
      clientId: doc.clientID,
      login: "alice",
      seq: index + 1,
      update: [...Y.encodeStateAsUpdate(doc, before)],
    };
  });
}

export function olderBuildCopies(
  id: string,
  rows: readonly StoredEditRow[],
  clientId: number
): StoredEditRow[] {
  return rows.map(({ at, seq, update }) => ({ artifactId: id, at, clientId, seq, update }));
}

/**
 *  Discard of them would, in the origin's page (`originPage`). */
export async function deleteRows(page: Page, rows: readonly StoredEditRow[]): Promise<void> {
  await (await originPage(page)).evaluate(
    async (keys) => {
      const opened = Promise.withResolvers<IDBDatabase>();
      const request = indexedDB.open("dispatch-pending-edits", 1);
      request.onsuccess = () => opened.resolve(request.result);
      request.onerror = () => opened.reject(request.error);
      const database = await opened.promise;
      try {
        const transaction = database.transaction("edits", "readwrite");
        for (const key of keys) transaction.objectStore("edits").delete(key);
        const done = Promise.withResolvers<void>();
        transaction.oncomplete = () => done.resolve();
        transaction.onerror = () => done.reject(transaction.error);
        await done.promise;
      } finally {
        database.close();
      }
    },
    rows.map((row) => [row.artifactId, row.clientId, row.seq])
  );
}

export function hasSavedEdit(held: readonly StoredEditRow[], original: StoredEditRow): boolean {
  const keptId = original.artifactId.startsWith(keptPrefix)
    ? original.artifactId
    : keptKey(original.artifactId);
  return held.some(
    (row) =>
      (row.artifactId === original.artifactId || row.artifactId === keptId) &&
      row.clientId === original.clientId &&
      row.seq === original.seq &&
      row.update.length === original.update.length &&
      row.update.every((byte, index) => byte === original.update[index])
  );
}

export async function missingSavedEdits(
  page: Page,
  id: string,
  rows: readonly StoredEditRow[]
): Promise<string[]> {
  const held = await storedRows(page, id);
  return rows.filter((row) => !hasSavedEdit(held, row)).map(rowName);
}

export async function missingRows(
  page: Page,
  id: string,
  rows: readonly StoredEditRow[]
): Promise<string[]> {
  const held = new Set((await storedRows(page, id)).map(rowName));
  return rows.map(rowName).filter((name) => !held.has(name));
}

const MISSING_WAIT_MS = 15_000;

export async function missingCount(
  page: Page,
  id: string,
  rows: readonly StoredEditRow[]
): Promise<number> {
  try {
    await expect
      .poll(async () => (await missingRows(page, id, rows)).length, {
        timeout: MISSING_WAIT_MS,
      })
      .toBe(rows.length);
  } catch {}
  return (await missingRows(page, id, rows)).length;
}

const ROWS_WATCH_MS = 3000;

export async function rowsStay(
  page: Page,
  id: string,
  rows: readonly StoredEditRow[],
  why: string
): Promise<void> {
  for (const deadline = Date.now() + ROWS_WATCH_MS; Date.now() < deadline; ) {
    expect(await missingSavedEdits(page, id, rows), why).toEqual([]);
    await sleep(100);
  }
}

export interface SavedEditDocument {
  readonly id: string;
  readonly path: string;
  readonly shows: string;
}

export async function savedEditDocument(
  name: string,
  project = "KEPT"
): Promise<SavedEditDocument & IssueDocument> {
  await createProject({ key: project, name: "Kept edits" });
  const issue = await createIssue({ project, title: "Kept edits" });
  const { artifact } = await createIssueArtifact(issue.key, {
    content: `# ${name}\n\n${SHOWS}\n`,
    name,
  });
  return {
    artifact,
    id: artifact.id,
    key: issue.key,
    path: `/issues/${issue.key}/artifacts/${artifact.slug}`,
    shows: SHOWS,
  };
}

export async function unparked(
  page: Page,
  id: string,
  rows: readonly StoredEditRow[]
): Promise<{ missing: string[]; notParked: string[] }> {
  const held = await storedRows(page, id);
  const names = new Set(rows.map(rowName));
  return {
    missing: rows.filter((row) => !hasSavedEdit(held, row)).map(rowName),
    notParked: held.filter((row) => names.has(rowName(row)) && row.parked !== true).map(rowName),
  };
}

export async function openWritable(page: Page, document: SavedEditDocument): Promise<void> {
  await page.goto(document.path, { timeout: expectTimeout });
  await expect(documentEditor(page)).toContainText(document.shows);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
}

export async function captureTypedRows(
  page: Page,
  id: string,
  text: string
): Promise<() => Promise<StoredEditRow[]>> {
  const before = new Set((await storedRows(page, id)).map(rowName));
  await typeAtEnd(page, text);
  return async () => (await storedRows(page, id)).filter((row) => !before.has(rowName(row)));
}

export async function typeRows(page: Page, id: string, text: string): Promise<StoredEditRow[]> {
  const typed = await captureTypedRows(page, id, text);
  let rows: StoredEditRow[] = [];
  await expect
    .poll(
      async () => {
        rows = await typed();
        return rows.length;
      },
      {
        intervals: [50, 50, 100, 200, 500],
        message: "the store holds a row of the tab's for each character typed",
      }
    )
    .toBeGreaterThanOrEqual(text.length);
  return rows;
}

/**
 *  so tabs whose rows must stay unsent each open before any of them types. */
export async function openedOffline(
  context: BrowserContext,
  document: SavedEditDocument
): Promise<{
  page: Page;
  transport: DocumentTransport;
  type: (text: string) => Promise<StoredEditRow[]>;
}> {
  const page = await context.newPage();
  const transport = await documentTransport(page);
  await openWritable(page, document);
  transport.hold();
  await transport.sever();
  return { page, transport, type: (text) => typeRows(page, document.id, text) };
}

export async function typedOffline(
  context: BrowserContext,
  document: SavedEditDocument,
  text: string
): Promise<{ page: Page; rows: StoredEditRow[] }> {
  const { page, type } = await openedOffline(context, document);
  return { page, rows: await type(text) };
}

export async function removeDocumentRow(id: string): Promise<void> {
  if (!/^[0-9a-f-]{36}$/u.test(id)) throw new Error(`${id} is not a document id`);
  const removed = await sql(`
    with versions as (delete from artifact_versions where artifact_id = '${id}' returning id),
         forms as (delete from artifact_version_forms f using versions where f.version_id = versions.id),
         owed as (delete from artifact_version_pass_owed where artifact_id = '${id}'),
         updates as (delete from doc_updates where artifact_id = '${id}'),
         snapshots as (delete from doc_snapshots where artifact_id = '${id}'),
         checkpoints as (delete from doc_checkpoints where artifact_id = '${id}'),
         search as (delete from document_search where artifact_id = '${id}'),
         compaction as (delete from doc_compaction_owed where artifact_id = '${id}'),
         terms as (delete from search_term_queue where artifact_id = '${id}'),
         threads as (delete from user_threads where artifact_id = '${id}'),
         gone as (delete from artifacts where id = '${id}' returning id)
    select id from gone`);
  if (removed !== id) throw new Error(`the removal of ${id} removed ${JSON.stringify(removed)}`);
}

/**
 *
 */
export async function admissionMeets(
  page: Page,
  id: string,
  navigate: () => Promise<unknown>,
  meet: () => Promise<unknown>
): Promise<APIResponse> {
  const path = `/api/v1/artifacts/${id}/text`;
  const { held } = await holdFirstRequest(page, new RegExp(`${path}(\\?|$)`, "u"), {
    method: "GET",
  });
  await navigate();
  const route: Route = await held;
  await meet();
  const answer = await route.fetch();
  await route.fulfill({ response: answer });
  return answer;
}

export function admissionMeetsRemoval(
  page: Page,
  id: string,
  navigate: () => Promise<unknown>
): Promise<APIResponse> {
  return admissionMeets(page, id, navigate, () => removeDocumentRow(id));
}

function textField(body: unknown, name: "code" | "error"): string {
  if (body === null || typeof body !== "object" || !(name in body)) return "";
  const value: unknown = Reflect.get(body, name);
  return typeof value === "string" ? value : "";
}

export async function answerOf(
  response: Pick<Response, "json" | "status">
): Promise<{ code: string; said: string }> {
  const body: unknown = await response.json().catch(() => undefined);
  const code = textField(body, "code");
  return {
    code: `${response.status()} ${code === "" ? "(no code)" : code}`,
    said: textField(body, "error"),
  };
}

export function keptEditsLine(page: Page): Locator {
  return page.getByTestId("kept-edits-line");
}

export function keptEditsPanel(scope: Page | Locator): Locator {
  return scope.locator('section[data-testid="kept-edits"]');
}

export function keptEditEntry(panel: Locator, text: string): Locator {
  return panel.getByTestId("kept-edit").filter({ hasText: `Position unknown: “${text}”` });
}

export async function openKeptEditsFromInbox(page: Page, id: string): Promise<Locator> {
  await page.goto("/", { timeout: expectTimeout });
  await keptEditsLine(page).click({ timeout: expectTimeout });
  await expect(page).toHaveURL(/\/unsent-edits$/u);
  await expect(
    page.getByRole("heading", { level: 1, name: "Unsent edits that could not be sent" })
  ).toBeVisible();
  const link = page.locator(`a[href^="/unsent-edits/"][href*="${id}"]`);
  await expect(link).toHaveCount(1);
  await link.click({ timeout: expectTimeout });
  const panel = keptEditsPanel(page);
  await expect(panel).toBeVisible();
  return panel;
}

export function removedDocument(page: Page): Locator {
  return page.getByTestId("removed-document");
}

export const REMOVED_TEXT =
  "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them.";

async function testHook(
  method: "POST" | "PUT",
  path: string,
  body: object,
  answers = 204
): Promise<void> {
  const response = await fetch(new URL(path, baseUrl), {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json", ...(await userHeaders("alice")) },
    method,
  });
  if (response.status !== answers) {
    throw new Error(`${method} ${path} answered ${response.status}: ${await response.text()}`);
  }
}

export function holdPersistence(id: string, ms: number): Promise<void> {
  return testHook("POST", `/api/v1/artifacts/${id}/_test/hold-persistence`, {
    duration: `${ms}ms`,
  });
}

export function releasePersistenceHold(id: string): Promise<void> {
  return testHook("POST", `/api/v1/artifacts/${id}/_test/hold-persistence`, {
    release: true,
  });
}

function itemClocks(update: Uint8Array): string[] {
  const clocks: string[] = [];
  for (const struct of Y.decodeUpdate(update).structs) {
    if (!(struct instanceof Y.Item)) continue;
    for (let offset = 0; offset < struct.length; offset += 1) {
      clocks.push(`${struct.id.client}:${struct.id.clock + offset}`);
    }
  }
  return clocks;
}

async function storedUpdates(id: string): Promise<Uint8Array[]> {
  if (!/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u.test(id)) {
    throw new Error(`storedUpdates reads a document by its id, a uuid, not ${JSON.stringify(id)}`);
  }
  const lines = await sql(
    `select encode(update, 'hex') from doc_updates where artifact_id = '${id}' order by version`
  );
  return lines
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => Uint8Array.from(Buffer.from(line, "hex")));
}

function rowClocks(rows: readonly Pick<StoredEditRow, "update">[]): string[] {
  const clocks = rows.map((row) => itemClocks(Uint8Array.from(row.update)));
  if (clocks.length === 0 || clocks.some((held) => held.length === 0)) {
    throw new Error("a row to look for holds no item, so no answer could fail");
  }
  return clocks.flat();
}

export async function clocksNotStored(
  id: string,
  rows: readonly Pick<StoredEditRow, "update">[]
): Promise<string[]> {
  const wanted = rowClocks(rows);
  const stored = new Set((await storedUpdates(id)).flatMap(itemClocks));
  return wanted.filter((clock) => !stored.has(clock));
}

export async function rowsNotStored<Row extends Pick<StoredEditRow, "update">>(
  id: string,
  rows: readonly Row[]
): Promise<Row[]> {
  const stored = new Set((await storedUpdates(id)).flatMap(itemClocks));
  return rows.filter((row) =>
    itemClocks(Uint8Array.from(row.update)).some((clock) => !stored.has(clock))
  );
}

export async function clocksNotKept(
  page: Page,
  id: string,
  rows: readonly StoredEditRow[]
): Promise<string[]> {
  if (rows.length === 0) throw new Error("no original saved rows to look for");
  const held = await storedRows(page, id);
  const stored = new Set((await storedUpdates(id)).flatMap(itemClocks));
  return rows.flatMap((row) => {
    const clocks = rowClocks([row]);
    return hasSavedEdit(held, row) ? [] : clocks.filter((clock) => !stored.has(clock));
  });
}

export function holdDocumentInventory(
  page: Page,
  { id, key }: { id: string; key: string }
): Promise<HeldRequests> {
  return holdRequests(
    page,
    "GET",
    new RegExp(`/api/v1/(?:issues/${key}(?:/artifacts(?:/[^/?]+)?)?|artifacts/${id})(?:\\?|$)`, "u")
  );
}

export async function holdTextReads(
  page: Page,
  id: string
): Promise<{ held: () => number; release: () => Promise<void> }> {
  const pattern = new RegExp(`/api/v1/artifacts/${id}/text(\\?|$)`, "u");
  const held: Route[] = [];
  let releasing = false;
  const handler = async (route: Route) => {
    if (releasing || route.request().method() !== "GET") await route.continue();
    else held.push(route);
  };
  await page.route(pattern, handler);
  return {
    held: () => held.length,
    release: async () => {
      releasing = true;
      for (const route of held.splice(0)) await route.continue();
      await page.unroute(pattern, handler);
    },
  };
}

export async function storedDocument(id: string): Promise<Y.Doc> {
  const doc = new Y.Doc();
  for (const update of await storedUpdates(id)) Y.applyUpdate(doc, update);
  return doc;
}

export async function storedTree(id: string): Promise<string> {
  return (await storedDocument(id)).getXmlFragment("prosemirror").toString();
}

export async function storedEditSample(
  id: string,
  rows: readonly StoredEditRow[],
  marker: string | undefined
): Promise<{ above: number; text: string; overlapping: ClientClockRange[]; tracked: boolean }> {
  const wanted =
    marker === undefined
      ? rows.flatMap(({ update }) => updateClocks(Uint8Array.from(update)).clocks)
      : (savedTextClocks(rows, marker) ?? []);
  const { above, doc } = await readStored(id);
  try {
    return {
      above,
      overlapping: clocksIn(doc, wanted),
      tracked: wanted.length > 0,
      text: documentText(doc),
    };
  } finally {
    doc.destroy();
  }
}

export function insertedText(rows: readonly Pick<StoredEditRow, "update">[]): string {
  return rows.map(({ update }) => textInUpdate(Uint8Array.from(update))).join("");
}

export function savedTextClocks(
  rows: readonly Pick<StoredEditRow, "update">[],
  text: string
): ClientClockRange[] | undefined {
  if (text.length === 0) return undefined;
  const items = rows.flatMap(({ update }) => textItemsInUpdate(Uint8Array.from(update)));
  const start = items
    .map((item) => item.text)
    .join("")
    .indexOf(text);
  if (start < 0) return undefined;
  let offset = 0;
  return items.flatMap((item) => {
    const from = Math.max(0, start - offset);
    const to = Math.min(item.text.length, start + text.length - offset);
    offset += item.text.length;
    return from < to ? [{ client: item.client, from: item.clock + from, to: item.clock + to }] : [];
  });
}

export interface DocumentSocketRecord {
  readonly url: string;
  readonly sentUpdates: readonly string[];
  readonly statuses: readonly number[];
  readonly closedWith: number | null;
}

declare global {
  interface Window {
    __documentSocketRecords?: DocumentSocketRecord[];
    __typeOnDocumentSocketClose?: string;
    __typeOnDocumentRemovedEvent?: string;
  }
}

const SYNC_UPDATE = 2;

export type DocumentSocketReader = () => Promise<DocumentSocketRecord[]>;

/**
 */
export async function recordDocumentSockets(page: Page): Promise<DocumentSocketReader> {
  await page.addInitScript(
    (types: { sync: number; syncStatus: number; update: number }) => {
      type Record = {
        closedWith: number | null;
        sentUpdates: string[];
        statuses: number[];
        url: string;
      };
      const records: Record[] = [];
      window.__documentSocketRecords = records;
      const reader = (bytes: Uint8Array) => {
        let at = 0;
        const varUint = (): number => {
          let value = 0;
          for (let shift = 0; ; shift += 7) {
            const byte = bytes[at] ?? 0;
            at += 1;
            value += (byte & 0x7f) * 2 ** shift;
            if (byte < 0x80) return value;
          }
        };
        const field = (): Uint8Array => {
          const length = varUint();
          at += length;
          return bytes.subarray(at - length, at);
        };
        return { field, varUint };
      };
      const hex = (bytes: Uint8Array) =>
        Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
      const Native = window.WebSocket;
      window.WebSocket = class extends Native {
        readonly record: Record | undefined;
        constructor(url: string | URL, protocols?: string | string[]) {
          super(url, protocols);
          if (new URL(String(url), location.href).pathname === "/ws/live") {
            this.addEventListener("message", (event: MessageEvent) => {
              const typed = window.__typeOnDocumentRemovedEvent;
              if (typed === undefined || !String(event.data).includes('"artifact.removed"')) return;
              window.__typeOnDocumentRemovedEvent = undefined;
              document.execCommand("insertText", false, typed);
            });
          }
          if (!new URL(String(url), location.href).pathname.startsWith("/ws/doc/")) return;
          const record: Record = {
            closedWith: null,
            sentUpdates: [],
            statuses: [],
            url: String(url),
          };
          this.record = record;
          records.push(record);
          this.addEventListener("message", (event: MessageEvent) => {
            if (!(event.data instanceof ArrayBuffer)) return;
            const frame = reader(new Uint8Array(event.data));
            frame.field();
            if (frame.varUint() === types.syncStatus) record.statuses.push(frame.varUint());
          });
          this.addEventListener("close", (event: CloseEvent) => {
            record.closedWith = event.code;
            const typed = window.__typeOnDocumentSocketClose;
            if (typed === undefined) return;
            window.__typeOnDocumentSocketClose = undefined;
            document.execCommand("insertText", false, typed);
          });
        }

        override send(data: Parameters<WebSocket["send"]>[0]): void {
          super.send(data);
          if (this.record === undefined || !(data instanceof Uint8Array)) return;
          const frame = reader(data);
          frame.field();
          if (frame.varUint() === types.sync && frame.varUint() === types.update) {
            this.record.sentUpdates.push(hex(frame.field()));
          }
        }
      };
    },
    { sync: MessageType.Sync, syncStatus: MessageType.SyncStatus, update: SYNC_UPDATE }
  );
  return () => page.evaluate(() => window.__documentSocketRecords ?? []);
}
