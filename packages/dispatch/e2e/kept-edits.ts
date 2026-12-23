import { setTimeout as sleep } from "node:timers/promises";

import {
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type Response,
  type Route,
} from "@playwright/test";

import {
  connectedDot,
  documentEditor,
  documentTransport,
  holdFirstRequest,
  typeAtEnd,
} from "./editor";
import { sql } from "./psql";

/** The database this tree's pages write their rows to. */
const ROWS_DATABASE = "dispatch-pending-rows";

/** The database the builds before this one keep their rows in, which this tree's pages read and
 *  send too: a row of a build before the kept rows, keyed by the document's id, is seeded here. */
const PREVIOUS_DATABASE = "dispatch-pending-edits";

export interface StoredEditRow {
  readonly artifactId: string;
  readonly clientId: number;
  readonly seq: number;
  readonly at: number;
  readonly update: readonly number[];
  readonly login?: string;
  readonly deletes?: number;
  readonly document?: {
    readonly issue: string | null;
    readonly slug: string;
    readonly name: string;
  };
  readonly parked?: boolean;
}

export function keptKey(id: string): string {
  return `\u0001${id}`;
}

export function rowName(row: Pick<StoredEditRow, "clientId" | "seq">): string {
  return `${row.clientId}:${row.seq}`;
}

function inStore(
  page: Page,
  writes: readonly StoredEditRow[],
  allPrevious = false
): Promise<(Omit<StoredEditRow, "update"> & { update: number[] })[]> {
  return page.evaluate(
    async ({ allPrevious, databases, previousDatabase, writes }) => {
      const read: (StoredEditRow & { update: Uint8Array })[] = [];
      for (const name of databases) {
        const opened = Promise.withResolvers<IDBDatabase>();
        const request = indexedDB.open(name, 1);
        request.onupgradeneeded = () => {
          request.result.createObjectStore("edits", { keyPath: ["artifactId", "clientId", "seq"] });
        };
        request.onsuccess = () => opened.resolve(request.result);
        request.onerror = () => opened.reject(request.error);
        const database = await opened.promise;
        try {
          const transaction = database.transaction("edits", "readwrite");
          const store = transaction.objectStore("edits");
          for (const row of writes) {
            const previous = allPrevious || !row.artifactId.startsWith("\u0001");
            if (previous === (name === previousDatabase)) {
              store.put({ ...row, update: new Uint8Array(row.update) });
            }
          }
          const all = store.getAll();
          const done = Promise.withResolvers<void>();
          transaction.oncomplete = () => done.resolve();
          transaction.onerror = () => done.reject(transaction.error);
          await done.promise;
          read.push(...(all.result as (StoredEditRow & { update: Uint8Array })[]));
        } finally {
          database.close();
        }
      }
      return read
        .sort((left, right) =>
          indexedDB.cmp(
            [left.artifactId, left.clientId, left.seq],
            [right.artifactId, right.clientId, right.seq]
          )
        )
        .map((row) => ({ ...row, update: [...row.update] }));
    },
    {
      allPrevious,
      databases: [ROWS_DATABASE, PREVIOUS_DATABASE],
      previousDatabase: PREVIOUS_DATABASE,
      writes,
    }
  );
}

export async function storedRows(page: Page, id: string): Promise<StoredEditRow[]> {
  return (await inStore(page, [])).filter(
    (row) => row.artifactId === id || row.artifactId === keptKey(id)
  );
}

export async function seedRows(page: Page, rows: readonly StoredEditRow[]): Promise<void> {
  await inStore(page, rows);
}

export async function seedPreviousReleaseRows(
  page: Page,
  rows: readonly StoredEditRow[]
): Promise<void> {
  await inStore(page, rows, true);
}

export interface PendingEditRow {
  readonly key: readonly [artifactId: string, clientId: number, seq: number];
  readonly update: Uint8Array;
  readonly at: number;
  readonly kind?: string;
  readonly parked?: true;
}

export async function seedPendingEdits(
  page: Page,
  artifactId: string,
  clientId: number,
  rows: readonly Uint8Array[]
): Promise<PendingEditRow["key"][]> {
  const storedId = keptKey(artifactId);
  const seqs = await page.evaluate(
    async ({ clientId, rows, rowsDatabase, storedId }) => {
      const decoded = rows.map((row) => Uint8Array.from(atob(row), (char) => char.charCodeAt(0)));
      const open = indexedDB.open(rowsDatabase, 1);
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
    {
      clientId,
      rows: rows.map((row) => Buffer.from(row).toString("base64")),
      rowsDatabase: ROWS_DATABASE,
      storedId,
    }
  );
  return seqs.map((seq) => [storedId, clientId, seq] as const);
}

export async function pendingEditRows(page: Page, artifactId: string): Promise<PendingEditRow[]> {
  const rows = await page.evaluate(
    async ({ databases, storedIds }) => {
      type Read = {
        artifactId: string;
        at: number;
        clientId: number;
        kind?: string;
        parked?: true;
        seq: number;
        update: Uint8Array;
      };
      const found: Read[] = [];
      for (const name of databases) {
        const open = indexedDB.open(name, 1);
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
              const read = Promise.withResolvers<Read[]>();
              const request = store.getAll(IDBKeyRange.bound([storedId], [storedId, []]));
              request.onsuccess = () => read.resolve(request.result);
              request.onerror = () => read.reject(request.error);
              return read.promise;
            })
          );
          found.push(...forms.flat());
        } finally {
          database.close();
        }
      }
      return found
        .sort((left, right) =>
          indexedDB.cmp(
            [left.artifactId, left.clientId, left.seq],
            [right.artifactId, right.clientId, right.seq]
          )
        )
        .map(({ artifactId, at, clientId, kind, parked, seq, update }) => {
          let binary = "";
          for (const byte of update) binary += String.fromCharCode(byte);
          return { artifactId, at, clientId, kind, parked, seq, update: btoa(binary) };
        });
    },
    { databases: [ROWS_DATABASE, PREVIOUS_DATABASE], storedIds: [keptKey(artifactId), artifactId] }
  );
  return rows.map(({ artifactId: storedId, at, clientId, kind, parked, seq, update }) => ({
    at,
    key: [storedId, clientId, seq] as const,
    update: Uint8Array.from(Buffer.from(update, "base64")),
    ...(kind === undefined ? {} : { kind }),
    ...(parked === true ? { parked } : {}),
  }));
}

export function olderBuildCopies(
  id: string,
  rows: readonly StoredEditRow[],
  clientId: number
): StoredEditRow[] {
  return rows.map(({ at, seq, update }) => ({ artifactId: id, at, clientId, seq, update }));
}

export async function deleteRows(page: Page, rows: readonly StoredEditRow[]): Promise<void> {
  await page.evaluate(
    async ({ databases, keys }) => {
      for (const name of databases) {
        const opened = Promise.withResolvers<IDBDatabase>();
        const request = indexedDB.open(name, 1);
        request.onupgradeneeded = () => {
          request.result.createObjectStore("edits", { keyPath: ["artifactId", "clientId", "seq"] });
        };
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
      }
    },
    {
      databases: [ROWS_DATABASE, PREVIOUS_DATABASE],
      keys: rows.map((row) => [row.artifactId, row.clientId, row.seq]),
    }
  );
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
    expect(await missingRows(page, id, rows), why).toEqual([]);
    await sleep(100);
  }
}

export interface SavedEditDocument {
  readonly id: string;
  readonly path: string;
  readonly shows: string;
}

export async function openedOffline(
  context: BrowserContext,
  document: SavedEditDocument,
  online: (page: Page) => Promise<void> = async () => {}
): Promise<{ page: Page; type: (text: string) => Promise<StoredEditRow[]> }> {
  const page = await context.newPage();
  const transport = await documentTransport(page);
  await page.goto(document.path);
  await expect(documentEditor(page)).toContainText(document.shows);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
  await online(page);
  transport.hold();
  await transport.sever();
  return {
    page,
    async type(text) {
      const before = new Set((await storedRows(page, document.id)).map(rowName));
      const typed = async () =>
        (await storedRows(page, document.id)).filter((row) => !before.has(rowName(row)));
      await typeAtEnd(page, text);
      await expect
        .poll(async () => (await typed()).length, {
          intervals: [50, 50, 100, 200, 500],
          message: "the store holds a row of the tab's for each character typed",
        })
        .toBeGreaterThanOrEqual(text.length);
      return typed();
    },
  };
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
    with versions as (delete from artifact_versions where artifact_id = '${id}'),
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

export async function admissionMeets(
  page: Page,
  id: string,
  navigate: () => Promise<unknown>,
  meet: () => Promise<unknown>
): Promise<Response> {
  const path = `/api/v1/artifacts/${id}/text`;
  const { held } = await holdFirstRequest(page, new RegExp(`${path}(\\?|$)`, "u"), {
    method: "GET",
  });
  const answered = page.waitForResponse(
    (response) => response.request().method() === "GET" && new URL(response.url()).pathname === path
  );
  await navigate();
  const route: Route = await held;
  await meet();
  await route.continue();
  return answered;
}

export function admissionMeetsRemoval(
  page: Page,
  id: string,
  navigate: () => Promise<unknown>
): Promise<Response> {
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
  await page.goto("/");
  await keptEditsLine(page).click();
  await expect(page).toHaveURL(/\/unsent-edits$/u);
  await expect(
    page.getByRole("heading", { level: 1, name: "Unsent edits that could not be sent" })
  ).toBeVisible();
  const link = page.locator(`a[href^="/unsent-edits/"][href*="${id}"]`);
  await expect(link).toHaveCount(1);
  await link.click();
  const panel = keptEditsPanel(page);
  await expect(panel).toBeVisible();
  return panel;
}

export function removedDocument(page: Page): Locator {
  return page.getByTestId("removed-document");
}

export const REMOVED_TEXT =
  "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them.";
