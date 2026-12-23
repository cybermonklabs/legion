/**
 * What the rows of a document's saved edits share: the browser's stores of them, read and written
 * raw, the removal of a document in SQL, the page's admission read held across that removal or
 * another change, and the panel and the lines that show the rows a page keeps.
 *
 * The stores are the ones `packages/proof-editor/src/pending-edits.ts` keeps, each with object
 * store `edits` at version 1, keyed `[artifactId, clientId, seq]`: this tree's pages write their
 * rows to IndexedDB database `dispatch-pending-rows`, and read and send the rows of the builds
 * before it from `dispatch-pending-edits` too. A build before the kept rows keys a row by the
 * document's id, and the pages of the releases that keep them key their own by `"\u0001"` and the
 * id, a key `IDBKeyRange.bound([id], [id, []])`, the range an older page deletes, never holds. A
 * row read here is either form, from either database, so a row is known by its client and its
 * sequence number (`rowName`), whichever key the page that wrote it chose.
 */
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

/** One row of the store, its update as its bytes. */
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

/** The key a row of the release that keeps rows names its document by. */
export function keptKey(id: string): string {
  return `\u0001${id}`;
}

/** A row's own name, whichever key it is stored under: the client that wrote it and its place in
 *  that client's rows. */
export function rowName(row: Pick<StoredEditRow, "clientId" | "seq">): string {
  return `${row.clientId}:${row.seq}`;
}

/** Reads every row of the stores of `page`'s origin, after writing `writes` into them (each update
 *  given as its bytes), in one page script, in IndexedDB key order across both databases: a row in
 *  this tree's key form is written to `ROWS_DATABASE`, unless `allPrevious`, and a row keyed by the
 *  document's id to `PREVIOUS_DATABASE`, where a build before the kept rows writes it. Each store
 *  is opened at version 1 and made where it does not exist, as the page makes it, so a read before
 *  any page wrote leaves no database a page cannot open. */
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

/** Every row of the document `id` the stores of `page`'s origin hold, in either key form and
 *  either database, in key order. */
export async function storedRows(page: Page, id: string): Promise<StoredEditRow[]> {
  return (await inStore(page, [])).filter(
    (row) => row.artifactId === id || row.artifactId === keptKey(id)
  );
}

/** Writes `rows` into the stores of `page`'s origin as they are, each with its update's bytes,
 *  each in the database its key form belongs to (`inStore`). */
export async function seedRows(page: Page, rows: readonly StoredEditRow[]): Promise<void> {
  await inStore(page, rows);
}

/** Writes `rows` into `PREVIOUS_DATABASE` as they are, each with its update's bytes, whatever its
 *  key form: the rows the previous release's page keeps there, which this tree's pages read and
 *  send. */
export async function seedPreviousReleaseRows(
  page: Page,
  rows: readonly StoredEditRow[]
): Promise<void> {
  await inStore(page, rows, true);
}

/** A row of the browser's stores of unsent document edits (`dispatch-pending-rows`, and
 *  `dispatch-pending-edits` of the builds before, `packages/proof-editor/src/pending-edits.ts`),
 *  as a row reads it: its key, in whichever key form it is stored, the Yjs update it holds, when
 *  it was recorded, `kind` for a recovery row and `parked` for a row that parks, which no page
 *  sends. */
export interface PendingEditRow {
  readonly key: readonly [artifactId: string, clientId: number, seq: number];
  readonly update: Uint8Array;
  readonly at: number;
  readonly kind?: string;
  readonly parked?: true;
}

/** Writes `rows` into the page's store of unsent document edits as the next rows of Yjs client
 *  `clientId` of document `artifactId`, in order and in the shape `pending-edits.ts` stores them,
 *  in this build's key form (`keptKey`) and database (`ROWS_DATABASE`), in one transaction, and
 *  answers their keys. It is the browser suite's test-only path to an earlier page's unsent edits:
 *  `clientId` names that page's document, never the page's own, and a writable admission of the
 *  document then restores each row and sends it in an Update frame of its own (`pending-sync.ts`,
 *  `admit`). `page` must be on the dashboard's origin, and its document not admitted yet: a page
 *  that has admitted restores nothing more until it opens the document again. */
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

/** Every row of the page's stores of unsent document edits that document `artifactId` holds, from
 *  every client, in either key form and either database, in IndexedDB key order. */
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

/** The rows `rows` copied as a build before the kept rows writes them: keyed by the document's id
 *  under the client `clientId`, with only the members that build writes (`artifactId`, `clientId`,
 *  `seq`, `update`, `at`), so no login and no other member. The copies hold the same updates, so a
 *  page that sends them sends what the originals hold. */
export function olderBuildCopies(
  id: string,
  rows: readonly StoredEditRow[],
  clientId: number
): StoredEditRow[] {
  return rows.map(({ at, seq, update }) => ({ artifactId: id, at, clientId, seq, update }));
}

/** Deletes `rows` from the stores of `page`'s origin, each by its exact key in either database, as
 *  the person's Discard of them would. */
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

/** Which of `rows` the store of `page`'s origin no longer holds, by name. */
export async function missingRows(
  page: Page,
  id: string,
  rows: readonly StoredEditRow[]
): Promise<string[]> {
  const held = new Set((await storedRows(page, id)).map(rowName));
  return rows.map(rowName).filter((name) => !held.has(name));
}

/** How long `missingCount` waits for every one of its rows to go: longer than a page's admission,
 *  its restore and its writes, so a deletion that lands late is counted. */
const MISSING_WAIT_MS = 15_000;

/**
 * How many of `rows` the store of `page`'s origin no longer holds, read once all of them have gone
 * or once MISSING_WAIT_MS has passed, whichever is first: a count that only reports, so it fails
 * on neither, but a deletion landing late is counted rather than read as fewer rows.
 */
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
  } catch {
    // Not every row went within the wait: the count read below reports how many did.
  }
  return (await missingRows(page, id, rows)).length;
}

/** How long `rowsStay` reads the store: longer than a page's admission, its restore and its
 *  answer to a read the server refused, so a row the page deletes has gone by its end. */
const ROWS_WATCH_MS = 3000;

/** Reads the store of `page`'s origin for ROWS_WATCH_MS, and fails the moment one of `rows` of the
 *  document `id` is gone: a page deletes a row within its admission with nothing on the page to
 *  say it has, so the rows are read for a time rather than once. */
export async function rowsStay(
  page: Page,
  id: string,
  rows: readonly StoredEditRow[],
  why: string
): Promise<void> {
  for (const deadline = Date.now() + ROWS_WATCH_MS; Date.now() < deadline; ) {
    expect(await missingRows(page, id, rows), why).toEqual([]);
    // A page deletes a saved row with nothing on the page to say so, so the store is read again
    // and again for ROWS_WATCH_MS; a tenth of a second between reads catches a deletion early.
    await sleep(100);
  }
}

/** A document a row types into: its id, its address, and a text it shows before anything is
 *  typed into it. */
export interface SavedEditDocument {
  readonly id: string;
  readonly path: string;
  readonly shows: string;
}

/** Opens `document` in a new tab of `context`, admitted writable and connected, runs `online` -
 *  where the row has the tab take something over its socket first - and then cuts its document
 *  socket and holds every reconnect. Answers the tab and a `type` that types `text` into it and
 *  answers once the browser's store holds a row of the tab's own for each character typed, with
 *  the rows the store did not hold just before the typing. A tab's writable admission restores
 *  every other tab's row it finds and sends it, so tabs whose rows must stay unsent each open
 *  before any of them types. */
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

/** `openedOffline` and its `type` of `text` in one: the tab, and the rows it saved. */
export async function typedOffline(
  context: BrowserContext,
  document: SavedEditDocument,
  text: string
): Promise<{ page: Page; rows: StoredEditRow[] }> {
  const { page, type } = await openedOffline(context, document);
  return { page, rows: await type(text) };
}

/** Removes the document `id` in the database itself, as a removal of it leaves the database: the
 *  rows whose key to `artifacts (id)` does not cascade (its versions, its stored updates, its
 *  snapshots and checkpoints), the rows of it no key reaches (its search rows, the compaction and
 *  search-term work owed on it, the Inbox threads on it), and its own row, which takes every
 *  cascading row with it. One statement, so the removal is whole or nothing: a `no action` key is
 *  checked at the statement's end, after every delete of it. A route that removes or marks is not
 *  used, so the document is gone the same way under every build of the server, the ones that mark
 *  a document deleted rather than remove it included. */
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

/**
 * Opens the document `id` in `page` with `navigate` (a `goto` of its address or a reload) before
 * `meet` has run, and runs `meet` while the page's admission read of it - the first by-id text
 * read, `GET /api/v1/artifacts/{id}/text`, which the page makes once its address has found the
 * document - is held in the browser; that read then goes on to the server and meets what `meet`
 * changed. Answers the server's answer to that read. This is how a page meets a change at its
 * admission: one between the page's read of the document's address and its read of the text.
 */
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

/** `admissionMeets` with the removal of the document (`removeDocumentRow`): how a page meets a
 *  removal at its admission, the document standing while the page reads its address and gone when
 *  the page reads its text. */
export function admissionMeetsRemoval(
  page: Page,
  id: string,
  navigate: () => Promise<unknown>
): Promise<Response> {
  return admissionMeets(page, id, navigate, () => removeDocumentRow(id));
}

/** The string `name` of a JSON body, or "" where the body holds none. */
function textField(body: unknown, name: "code" | "error"): string {
  if (body === null || typeof body !== "object" || !(name in body)) return "";
  const value: unknown = Reflect.get(body, name);
  return typeof value === "string" ? value : "";
}

/** An answer's status with its error code (`404 ARTIFACT_NOT_FOUND`, or the status and
 *  `(no code)` where its body names none), and its sentence (`error`, or ""). */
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

/** The line the Inbox, a document's not-found page and a document's connection dot show while
 *  this browser keeps rows a page cannot send: a link to `/unsent-edits`. */
export function keptEditsLine(page: Page): Locator {
  return page.getByTestId("kept-edits-line");
}

/** The panel of one document's kept rows. */
export function keptEditsPanel(scope: Page | Locator): Locator {
  return scope.locator('section[data-testid="kept-edits"]');
}

/** The panel's entry that shows `text` as its "Position unknown" text. */
export function keptEditEntry(panel: Locator, text: string): Locator {
  return panel.getByTestId("kept-edit").filter({ hasText: `Position unknown: “${text}”` });
}

/** Opens `/unsent-edits` through the line the Inbox draws, and from its list the kept edits of the
 *  document `id`. Answers that document's panel. */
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

/** What a document page shows in the editor's place for a document that has gone: the server's
 *  sentence and the panel of the edits this browser kept of it. */
export function removedDocument(page: Page): Locator {
  return page.getByTestId("removed-document");
}

/** What the by-id text read answers a removed document with, which tells a tab of a build before
 *  the kept rows where its saved edits are. */
export const REMOVED_TEXT =
  "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them.";
